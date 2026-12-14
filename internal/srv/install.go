package srv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"treeclient/internal/jre"
)

/* ------------------------------------------------------------------------- */
/* java provisioning                                                          */
/* ------------------------------------------------------------------------- */

func guessJavaMajor(mc string) int { return jre.GuessMajor(mc) }

// ensureJava makes sure a runtime of the right major exists under
// <root>/runtimes and returns its java binary. Progress rides the same
// callback the installer uses so the wizard bar never goes silent.
func (m *Manager) ensureJava(major int, onProgress func(jre.Progress)) (string, error) {
	if major <= 0 {
		major = 21
	}
	ch := jre.Channels{
		Progress: onProgress,
		Ctx:      context.Background(),
	}
	path, err := jre.Ensure(m.Root(), major, ch)
	if err != nil {
		return "", err
	}
	return path, nil
}

/* ------------------------------------------------------------------------- */
/* install op guard                                                           */
/* ------------------------------------------------------------------------- */

// BeginOp claims the single install slot. Only one server install runs at a
// time, exactly like main.js's activeServerOp.
func (m *Manager) BeginOp() (context.Context, bool) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if m.opCtx != nil {
		return nil, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.opCtx = ctx
	m.opCancel = cancel
	return ctx, true
}

// CancelOp aborts the running install and wipes the partial server dir.
func (m *Manager) CancelOp() {
	m.opMu.Lock()
	cancel := m.opCancel
	m.opMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// EndOp releases the slot.
func (m *Manager) EndOp() {
	m.opMu.Lock()
	if m.opCancel != nil {
		m.opCancel()
	}
	m.opCtx = nil
	m.opCancel = nil
	m.opMu.Unlock()
}

func cancelled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	return ctx.Err() != nil
}

/* ------------------------------------------------------------------------- */
/* version sources                                                            */
/* ------------------------------------------------------------------------- */

// SoftwareVersions is the wizard's per-software version index. Paper and
// Purpur answer live; the loaders show versions the loader path already knows.
func (m *Manager) SoftwareVersions(ctx context.Context) map[string]any {
	out := map[string]any{
		"vanilla":  nil,
		"fabric":   nil,
		"paper":    []string{},
		"purpur":   []string{},
		"forge":    nil,
		"neoforge": nil,
	}
	paperCh := make(chan []string, 1)
	purpurCh := make(chan []string, 1)

	go func() {
		var doc struct {
			Versions []string `json:"versions"`
		}
		if err := m.GetJSON(ctx, "https://api.papermc.io/v2/projects/paper", &doc, 15000); err != nil {
			paperCh <- []string{}
			return
		}
		dead := map[string]bool{}
		for _, v := range m.PaperDead() {
			dead[v] = true
		}
		list := make([]string, 0, len(doc.Versions))
		for _, v := range doc.Versions {
			if !dead[v] {
				list = append(list, v)
			}
		}
		paperCh <- list
	}()
	go func() {
		var doc struct {
			Versions []string `json:"versions"`
		}
		if err := m.GetJSON(ctx, "https://api.purpurmc.org/v2/purpur", &doc, 15000); err != nil {
			purpurCh <- []string{}
			return
		}
		purpurCh <- doc.Versions
	}()

	out["paper"] = <-paperCh
	out["purpur"] = <-purpurCh
	return out
}

// PaperBuild resolves the newest default-channel build for one MC version and
// the download URL for it. A 404/410 means Paper deleted the version: it is
// persisted so the wizard never offers that combo twice.
func (m *Manager) PaperBuild(ctx context.Context, mc string) (map[string]any, error) {
	key := strings.TrimSpace(mc)
	m.paperMu.Lock()
	if hit, ok := m.paperCache[key]; ok && time.Since(hit.at) < 10*time.Minute {
		m.paperMu.Unlock()
		return hit.data, nil
	}
	m.paperMu.Unlock()

	base := "https://api.papermc.io/v2/projects/paper/versions/" + url.PathEscape(key)
	var list struct {
		Builds []struct {
			Build   int    `json:"build"`
			Channel string `json:"channel"`
		} `json:"builds"`
	}
	if err := m.GetJSON(ctx, base+"/builds", &list, 20000); err != nil {
		code := HTTPCode(err)
		if code == 404 || code == 410 {
			m.AddPaperDead(key)
			return nil, errors.New("Paper has no " + key + " build (removed upstream). Pick another version, or Vanilla/Fabric.")
		}
		return nil, err
	}
	pick := 0
	for _, b := range list.Builds {
		if b.Channel == "default" {
			pick = b.Build
		}
	}
	if pick == 0 && len(list.Builds) > 0 {
		pick = list.Builds[len(list.Builds)-1].Build
	}
	if pick == 0 {
		return nil, errors.New("No Paper build for " + key + ".")
	}
	var det struct {
		Downloads struct {
			Application struct {
				Name   string `json:"name"`
				SHA256 string `json:"sha256"`
			} `json:"application"`
		} `json:"downloads"`
	}
	buildURL := base + "/builds/" + strconv.Itoa(pick)
	if err := m.GetJSON(ctx, buildURL, &det, 20000); err != nil {
		return nil, err
	}
	app := det.Downloads.Application
	if app.Name == "" {
		return nil, errors.New("Paper build has no download.")
	}
	data := map[string]any{
		"build":  pick,
		"file":   app.Name,
		"url":    buildURL + "/downloads/" + app.Name,
		"sha256": app.SHA256,
	}

	m.paperMu.Lock()
	if len(m.paperCache) > 20 {
		for k := range m.paperCache {
			delete(m.paperCache, k)
			if len(m.paperCache) <= 15 {
				break
			}
		}
	}
	m.paperCache[key] = paperHit{at: time.Now(), data: data}
	m.paperMu.Unlock()
	return data, nil
}

// VanillaServerURL resolves the official server jar through the Mojang
// manifest, plus the Java major Mojang says that version needs.
func (m *Manager) VanillaServerURL(ctx context.Context, versionID string) (map[string]any, error) {
	var manifest struct {
		Versions []struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"versions"`
	}
	if err := m.GetJSON(ctx, "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json", &manifest, 20000); err != nil {
		return nil, err
	}
	detailURL := ""
	for _, v := range manifest.Versions {
		if v.ID == versionID {
			detailURL = v.URL
			break
		}
	}
	if detailURL == "" {
		return nil, errors.New("Minecraft " + versionID + " is not in the Mojang manifest.")
	}
	var detail struct {
		Downloads struct {
			Server struct {
				URL  string `json:"url"`
				SHA1 string `json:"sha1"`
				Size int64  `json:"size"`
			} `json:"server"`
		} `json:"downloads"`
		JavaVersion struct {
			MajorVersion int `json:"majorVersion"`
		} `json:"javaVersion"`
	}
	if err := m.GetJSON(ctx, detailURL, &detail, 20000); err != nil {
		return nil, err
	}
	if detail.Downloads.Server.URL == "" {
		return nil, errors.New("No vanilla server jar for " + versionID + ".")
	}
	return map[string]any{
		"url":       detail.Downloads.Server.URL,
		"sha1":      detail.Downloads.Server.SHA1,
		"size":      detail.Downloads.Server.Size,
		"javaMajor": detail.JavaVersion.MajorVersion,
	}, nil
}

// mapNeoVersion turns a NeoForge build number into the MC version it targets.
func mapNeoVersion(v string) string {
	re := regexp.MustCompile(`^(\d+)\.(\d+)(?:\.(\d+))?`)
	mt := re.FindStringSubmatch(strings.TrimSpace(v))
	if mt == nil {
		return ""
	}
	major, _ := strconv.Atoi(mt[1])
	minor := mt[2]
	patch := mt[3]
	if major >= 26 {
		if patch != "" {
			if p, err := strconv.Atoi(patch); err == nil && p > 0 {
				return mt[1] + "." + minor + "." + patch
			}
		}
		return mt[1] + "." + minor
	}
	return "1." + mt[1] + "." + minor
}

// LoaderVersions lists installable loader builds for one MC version, newest
// first: fabric/quilt from their meta APIs, forge from maven metadata,
// neoforge from the NeoForged maven API.
func (m *Manager) LoaderVersions(ctx context.Context, software, mc string) ([]map[string]any, error) {
	sw := strings.ToLower(strings.TrimSpace(software))
	out := []map[string]any{}
	switch sw {
	case "fabric":
		var list []struct {
			Loader struct {
				Version string `json:"version"`
				Stable  *bool  `json:"stable"`
			} `json:"loader"`
		}
		u := "https://meta.fabricmc.net/v2/versions/loader/" + url.PathEscape(mc)
		if err := m.GetJSON(ctx, u, &list, 20000); err != nil {
			return nil, err
		}
		for _, e := range list {
			if e.Loader.Version == "" {
				continue
			}
			stable := e.Loader.Stable == nil || *e.Loader.Stable
			out = append(out, map[string]any{"version": e.Loader.Version, "stable": stable})
		}
	case "quilt":
		var list []struct {
			Loader struct {
				Version string `json:"version"`
			} `json:"loader"`
		}
		u := "https://meta.quiltmc.org/v3/versions/loader/" + url.PathEscape(mc)
		if err := m.GetJSON(ctx, u, &list, 20000); err != nil {
			return nil, err
		}
		for _, e := range list {
			if e.Loader.Version == "" {
				continue
			}
			stable := !regexp.MustCompile(`(?i)beta|alpha|rc`).MatchString(e.Loader.Version)
			out = append(out, map[string]any{"version": e.Loader.Version, "stable": stable})
		}
	case "forge":
		xml, err := m.FetchText(ctx, "https://maven.minecraftforge.net/net/minecraftforge/forge/maven-metadata.xml", 20000)
		if err != nil {
			return nil, err
		}
		re := regexp.MustCompile(`<version>([^<]+)</version>`)
		seen := map[string]bool{}
		vals := []string{}
		for _, mt := range re.FindAllStringSubmatch(xml, -1) {
			full := strings.TrimSpace(mt[1])
			if !strings.HasPrefix(full, mc+"-") {
				continue
			}
			v := full[len(mc)+1:]
			if !seen[v] {
				seen[v] = true
				vals = append(vals, v)
			}
		}
		sort.SliceStable(vals, func(i, j int) bool { return compareLoose(vals[i], vals[j]) > 0 })
		if len(vals) > 60 {
			vals = vals[:60]
		}
		for _, v := range vals {
			out = append(out, map[string]any{"version": v})
		}
	case "neoforge":
		var doc struct {
			Versions []string `json:"versions"`
		}
		if err := m.GetJSON(ctx, "https://maven.neoforged.net/api/maven/versions/releases/net%2Fneoforged%2Fneoforge", &doc, 20000); err != nil {
			return nil, err
		}
		suit := []string{}
		for _, v := range doc.Versions {
			if mapNeoVersion(v) == mc {
				suit = append(suit, v)
			}
		}
		sort.SliceStable(suit, func(i, j int) bool { return compareDottedNum(suit[i], suit[j]) > 0 })
		if len(suit) > 60 {
			suit = suit[:60]
		}
		for _, v := range suit {
			out = append(out, map[string]any{"version": v})
		}
	}
	return out, nil
}

func compareLoose(a, b string) int {
	pa := splitVersion(a)
	pb := splitVersion(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		x, y := -1, -1
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func compareDottedNum(a, b string) int {
	pa := splitVersion(a)
	pb := splitVersion(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		x, y := 0, 0
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func splitVersion(v string) []int {
	parts := strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '-' || r == '_' })
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			out = append(out, -1)
			continue
		}
		out = append(out, n)
	}
	return out
}

// PickNeoStable prefers the newest non-beta NeoForge build for a version.
func PickNeoStable(suit []string, want string) string {
	if want != "" {
		for _, v := range suit {
			if v == want {
				return want
			}
		}
	}
	stable := []string{}
	for _, v := range suit {
		if !strings.HasSuffix(strings.ToLower(v), "-beta") {
			stable = append(stable, v)
		}
	}
	if len(stable) > 0 {
		return stable[len(stable)-1]
	}
	if len(suit) > 0 {
		return suit[len(suit)-1]
	}
	return ""
}

// DefaultOnlineMode follows the host account: Ely.by/offline hosts cannot
// authenticate joiners through Mojang, so their servers must run offline.
// An explicit choice always wins.
func DefaultOnlineMode(explicit any, accountType string) bool {
	if explicit != nil {
		if b, ok := explicit.(bool); ok {
			return b
		}
	}
	t := strings.ToLower(strings.TrimSpace(accountType))
	if t == "elyby" || t == "offline" {
		return false
	}
	return true
}

// preflightVerdict is true when the error is definitive and must surface.
func preflightVerdict(msg string) bool {
	re := regexp.MustCompile(`(?i)Pick another|not in the Mojang|has no|No .* (build|loader)|removed`)
	return re.MatchString(msg)
}

// PreflightSoftware verifies the exact build exists before anything downloads,
// so dead combos die in seconds with an actionable message. Network errors fail
// open — the installer surfaces the real error.
func (m *Manager) PreflightSoftware(ctx context.Context, version, software string) error {
	mc := strings.TrimSpace(version)
	sw := strings.ToLower(strings.TrimSpace(software))
	if mc == "" {
		return errors.New("Pick a Minecraft version.")
	}
	switch sw {
	case "vanilla":
		var manifest struct {
			Versions []struct {
				ID string `json:"id"`
			} `json:"versions"`
		}
		if err := m.GetJSON(ctx, "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json", &manifest, 20000); err != nil {
			if preflightVerdict(err.Error()) {
				return err
			}
			return nil
		}
		for _, v := range manifest.Versions {
			if v.ID == mc {
				return nil
			}
		}
		return errors.New("Minecraft " + mc + " is not in the Mojang manifest.")
	case "paper":
		if _, err := m.PaperBuild(ctx, mc); err != nil {
			if preflightVerdict(err.Error()) {
				return err
			}
			return nil
		}
		return nil
	case "purpur":
		var doc struct {
			Versions []string `json:"versions"`
		}
		if err := m.GetJSON(ctx, "https://api.purpurmc.org/v2/purpur", &doc, 15000); err != nil {
			if preflightVerdict(err.Error()) {
				return err
			}
			return nil
		}
		for _, v := range doc.Versions {
			if v == mc {
				return nil
			}
		}
		return errors.New("Purpur has no " + mc + " build. Pick another version, or Vanilla/Paper.")
	case "fabric", "quilt":
		list, err := m.LoaderVersions(ctx, sw, mc)
		if err != nil {
			if preflightVerdict(err.Error()) {
				return err
			}
			return nil
		}
		if len(list) == 0 {
			return errors.New("No " + sw + " loader for Minecraft " + mc + ". Pick another version, or Vanilla.")
		}
		return nil
	case "forge":
		if _, err := m.ResolveForgeVersion(ctx, mc); err != nil {
			if preflightVerdict(err.Error()) {
				return err
			}
			return nil
		}
		return nil
	case "neoforge":
		var doc struct {
			Versions []string `json:"versions"`
		}
		if err := m.GetJSON(ctx, "https://maven.neoforged.net/api/maven/versions/releases/net%2Fneoforged%2Fneoforge", &doc, 20000); err != nil {
			if preflightVerdict(err.Error()) {
				return err
			}
			return nil
		}
		for _, v := range doc.Versions {
			if mapNeoVersion(v) == mc {
				return nil
			}
		}
		return errors.New("No NeoForge build for Minecraft " + mc + ". Pick another version, or Vanilla/Forge.")
	}
	return errors.New("Unknown server software: " + software)
}

// ResolveForgeVersion is the Forge promotions lookup (recommended, then latest).
func (m *Manager) ResolveForgeVersion(ctx context.Context, mc string) (string, error) {
	var doc struct {
		Promos map[string]string `json:"promos"`
	}
	if err := m.GetJSON(ctx, "https://files.minecraftforge.net/net/minecraftforge/forge/promotions_slim.json", &doc, 20000); err != nil {
		return "", err
	}
	if v := doc.Promos[mc+"-recommended"]; v != "" {
		return v, nil
	}
	if v := doc.Promos[mc+"-latest"]; v != "" {
		return v, nil
	}
	return "", errors.New("No Forge build for Minecraft " + mc + " (pick another version or loader).")
}

// BuildForgeInstallerURL is the modern maven path for a Forge installer.
func BuildForgeInstallerURL(mc, forge string) string {
	id := url.PathEscape(mc + "-" + forge)
	return "https://maven.minecraftforge.net/net/minecraftforge/forge/" + id +
		"/forge-" + id + "-installer.jar"
}

// LatestRelease is the newest Mojang release.
func (m *Manager) LatestRelease(ctx context.Context) (string, error) {
	var manifest struct {
		Latest struct {
			Release string `json:"release"`
		} `json:"latest"`
	}
	if err := m.GetJSON(ctx, "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json", &manifest, 20000); err != nil {
		return "", err
	}
	if manifest.Latest.Release == "" {
		return "", errors.New("Mojang version list unreachable.")
	}
	return manifest.Latest.Release, nil
}

// RecentReleases is the newest N Mojang releases, newest first.
func (m *Manager) RecentReleases(ctx context.Context, n int) ([]string, error) {
	if n <= 0 {
		n = 12
	}
	var manifest struct {
		Versions []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"versions"`
	}
	if err := m.GetJSON(ctx, "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json", &manifest, 20000); err != nil {
		return nil, err
	}
	out := []string{}
	for _, v := range manifest.Versions {
		if v.Type != "release" {
			continue
		}
		out = append(out, v.ID)
		if len(out) >= n {
			break
		}
	}
	return out, nil
}

// ResolveServerTarget is the one-click default: newest Paper release that has
// ViaVersion + ViaBackwards, then newest with a real Paper build, then vanilla.
func (m *Manager) ResolveServerTarget(ctx context.Context, o map[string]any) (map[string]any, error) {
	explicitVersion := strings.TrimSpace(ms(o, "version"))
	explicitSoftware := strings.ToLower(strings.TrimSpace(ms(o, "software")))
	if explicitSoftware != "" {
		version := explicitVersion
		if version == "" {
			v, err := m.LatestRelease(ctx)
			if err != nil {
				return nil, err
			}
			version = v
		}
		return map[string]any{"version": version, "software": explicitSoftware}, nil
	}
	if explicitVersion != "" {
		if err := m.PreflightSoftware(ctx, explicitVersion, "paper"); err == nil {
			return map[string]any{"version": explicitVersion, "software": "paper", "fellBack": false}, nil
		} else if preflightVerdict(err.Error()) {
			return map[string]any{"version": explicitVersion, "software": "vanilla", "fellBack": true, "reason": err.Error()}, nil
		} else {
			return nil, err
		}
	}
	rel, err := m.RecentReleases(ctx, 12)
	if err != nil {
		return nil, err
	}
	if len(rel) == 0 {
		return nil, errors.New("Mojang version list unreachable.")
	}
	paperIdx := []string{}
	var pdoc struct {
		Versions []string `json:"versions"`
	}
	if err := m.GetJSON(ctx, "https://api.papermc.io/v2/projects/paper", &pdoc, 15000); err == nil {
		paperIdx = pdoc.Versions
	}
	hasPaper := func(mc string) bool {
		if len(paperIdx) == 0 {
			return true
		}
		for _, v := range paperIdx {
			if v == mc {
				return true
			}
		}
		return false
	}

	// pass 1: Paper + full Via coverage, build verified
	for _, mc := range rel {
		if !hasPaper(mc) {
			continue
		}
		via := m.ResolveViaFiles(ctx, mc)
		if via["viaversion"] == nil || via["viabackwards"] == nil {
			continue
		}
		if _, err := m.PaperBuild(ctx, mc); err != nil {
			continue
		}
		return map[string]any{"version": mc, "software": "paper", "fellBack": false, "via": via}, nil
	}
	// pass 2: newest with a real Paper build
	for _, mc := range rel {
		if !hasPaper(mc) {
			continue
		}
		if _, err := m.PaperBuild(ctx, mc); err == nil {
			return map[string]any{"version": mc, "software": "paper", "fellBack": false, "via": nil, "partial": true}, nil
		}
	}
	// pass 3: vanilla latest always exists
	return map[string]any{"version": rel[0], "software": "vanilla", "fellBack": true, "reason": "no fully-covered Paper release found"}, nil
}

// ModrinthLatestFile picks the newest release file for a project on one MC
// version + loader (plugins use this).
func (m *Manager) ModrinthLatestFile(ctx context.Context, slug, mc, loader string) (map[string]any, error) {
	gv, _ := json.Marshal([]string{mc})
	ld, _ := json.Marshal([]string{loader})
	u := "https://api.modrinth.com/v2/project/" + url.PathEscape(slug) + "/version?game_versions=" +
		url.QueryEscape(string(gv)) + "&loaders=" + url.QueryEscape(string(ld))
	var list []struct {
		VersionType string `json:"version_type"`
		VersionNo   string `json:"version_number"`
		Featured    bool   `json:"featured"`
		Files       []struct {
			URL      string `json:"url"`
			Filename string `json:"filename"`
			Primary  bool   `json:"primary"`
		} `json:"files"`
	}
	if err := m.GetJSON(ctx, u, &list, 20000); err != nil {
		return nil, err
	}
	pool := []int{}
	for i, v := range list {
		if strings.EqualFold(v.VersionType, "release") {
			pool = append(pool, i)
		}
	}
	if len(pool) == 0 {
		for i := range list {
			pool = append(pool, i)
		}
	}
	if len(pool) == 0 {
		return nil, nil
	}
	pick := pool[0]
	for _, i := range pool {
		if list[i].Featured {
			pick = i
			break
		}
	}
	v := list[pick]
	var file struct {
		URL      string `json:"url"`
		Filename string `json:"filename"`
		Primary  bool   `json:"primary"`
	}
	if len(v.Files) == 0 {
		return nil, nil
	}
	file = v.Files[0]
	for _, f := range v.Files {
		if f.Primary {
			file = f
			break
		}
	}
	if file.URL == "" {
		return nil, nil
	}
	return map[string]any{
		"url":      file.URL,
		"filename": filepath.Base(file.Filename),
		"version":  v.VersionNo,
	}, nil
}

/* ------------------------------------------------------------------------- */
/* plugins                                                                    */
/* ------------------------------------------------------------------------- */

// HasVoicePlugin reports whether Simple Voice Chat is installed, which decides
// whether UDP 24454 needs forwarding.
func (m *Manager) HasVoicePlugin(id string) bool {
	ents, err := os.ReadDir(filepath.Join(m.ServerDir(id), "plugins"))
	if err != nil {
		return false
	}
	re := regexp.MustCompile(`(?i)voicechat`)
	for _, e := range ents {
		name := e.Name()
		if re.MatchString(name) && strings.HasSuffix(strings.ToLower(name), ".jar") {
			return true
		}
	}
	return false
}

// InstallVoicePlugin drops Simple Voice Chat into plugins/. Best effort — a
// missing build never fails server creation.
func (m *Manager) InstallVoicePlugin(ctx context.Context, destPlugins, mc string, log func(line, kind string)) map[string]any {
	say := func(line, kind string) {
		if log != nil {
			log(line, kind)
		}
	}
	f, err := m.ModrinthLatestFile(ctx, "simple-voice-chat", mc, "paper")
	if err != nil || f == nil {
		say("Voice: no voice-chat build for "+mc+" — text chat only.", "warn")
		return map[string]any{"installed": false}
	}
	if err := os.MkdirAll(destPlugins, 0o755); err != nil {
		say("Voice: skipped ("+err.Error()+").", "warn")
		return map[string]any{"installed": false}
	}
	name := ms(f, "filename")
	dest := filepath.Join(destPlugins, name)
	if _, statErr := os.Stat(dest); statErr != nil {
		if err := m.DownloadFile(ctx, ms(f, "url"), dest, nil); err != nil {
			say("Voice: skipped ("+err.Error()+").", "warn")
			return map[string]any{"installed": false}
		}
	}
	say("Voice: "+name+" installed — players talk automatically (voice port UDP "+strconv.Itoa(VoiceUDPPort)+").", "sys")
	return map[string]any{"installed": true, "filename": name}
}

// ResolveViaFiles looks up the cross-version join plugins.
func (m *Manager) ResolveViaFiles(ctx context.Context, mc string) map[string]any {
	out := map[string]any{}
	for _, slug := range []string{"viaversion", "viabackwards", "viarewind"} {
		f, err := m.ModrinthLatestFile(ctx, slug, mc, "paper")
		if err != nil {
			out[slug] = nil
			continue
		}
		if f == nil {
			out[slug] = nil
			continue
		}
		out[slug] = f
	}
	return out
}

// DownloadViaFiles installs whichever Via plugins are present in the map.
// A slug missing from the map was not requested; a nil value is a real miss.
func (m *Manager) DownloadViaFiles(ctx context.Context, destPlugins string, via map[string]any, mc string, log func(line, kind string)) []string {
	say := func(line, kind string) {
		if log != nil {
			log(line, kind)
		}
	}
	installed := []string{}
	order := []struct {
		slug     string
		required bool
	}{{"viaversion", true}, {"viabackwards", true}, {"viarewind", false}}
	for _, o := range order {
		if via == nil {
			continue
		}
		raw, present := via[o.slug]
		if !present {
			continue
		}
		if raw == nil {
			if o.required {
				say("Plugins: no "+o.slug+" build for "+mc+" — single-version joins only.", "warn")
			}
			continue
		}
		f, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := ms(f, "filename")
		if name == "" {
			continue
		}
		if err := os.MkdirAll(destPlugins, 0o755); err != nil {
			say("Plugins: "+o.slug+" skipped ("+err.Error()+").", "warn")
			continue
		}
		dest := filepath.Join(destPlugins, name)
		isNew := false
		if _, statErr := os.Stat(dest); statErr != nil {
			isNew = true
			if err := m.DownloadFile(ctx, ms(f, "url"), dest, nil); err != nil {
				say("Plugins: "+o.slug+" skipped ("+err.Error()+").", "warn")
				continue
			}
		}
		say("Plugins: "+name+" installed (any client version can join).", "sys")
		if isNew {
			installed = append(installed, name)
		}
	}
	return installed
}

// InstallProxyPlugins resolves and installs the Via family in one call.
func (m *Manager) InstallProxyPlugins(ctx context.Context, destPlugins, mc string, log func(line, kind string)) {
	via := m.ResolveViaFiles(ctx, mc)
	if log != nil && via["viaversion"] == nil {
		log("Plugins: version check unreachable — single-version joins only.", "warn")
	}
	m.DownloadViaFiles(ctx, destPlugins, via, mc, log)
}

// EnsureProxyPlugins is the repair path for existing Paper servers.
func (m *Manager) EnsureProxyPlugins(id string) (map[string]any, error) {
	meta := m.Get(id)
	if meta == nil {
		return nil, errors.New("Server not found.")
	}
	if strings.ToLower(ms(meta, "software")) != "paper" {
		return nil, errors.New("Cross-version plugins need a Paper server.")
	}
	mc := ms(meta, "version")
	dir := filepath.Join(m.ServerDir(id), "plugins")
	have, _ := os.ReadDir(dir)
	names := make([]string, 0, len(have))
	for _, e := range have {
		names = append(names, strings.ToLower(e.Name()))
	}
	missing := []string{}
	for _, slug := range []string{"viaversion", "viabackwards", "viarewind"} {
		found := false
		for _, n := range names {
			if strings.Contains(n, slug) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, slug)
		}
	}
	if len(missing) == 0 {
		return map[string]any{"ok": true, "already": true, "installed": []string{}}, nil
	}
	via := m.ResolveViaFiles(context.Background(), mc)
	partial := map[string]any{}
	for _, slug := range missing {
		partial[slug] = via[slug]
	}
	installed := m.DownloadViaFiles(context.Background(), dir, partial, mc, nil)
	return map[string]any{"ok": true, "installed": installed, "already": len(installed) == 0}, nil
}

/* ------------------------------------------------------------------------- */
/* installer runner                                                           */
/* ------------------------------------------------------------------------- */

// runJar runs a loader installer headlessly and keeps the tail of its output
// for the error message.
func runJar(ctx context.Context, javaPath string, args []string, cwd string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, javaPath, args...)
	cmd.Dir = cwd
	cmd.SysProcAttr = hiddenProcAttr()
	var buf strings.Builder
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return ErrCancelled
	}
	if runCtx.Err() == context.DeadlineExceeded {
		return errors.New("Installer timed out.")
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		lines := []string{}
		for _, ln := range strings.Split(strings.ReplaceAll(buf.String(), "\r\n", "\n"), "\n") {
			if strings.TrimSpace(ln) != "" {
				lines = append(lines, ln)
			}
		}
		if len(lines) > 4 {
			lines = lines[len(lines)-4:]
		}
		tail := strings.Join(lines, " | ")
		if len(tail) > 300 {
			tail = tail[:300]
		}
		return fmt.Errorf("Installer failed (exit %d). %s", ee.ExitCode(), tail)
	}
	return fmt.Errorf("Installer failed to run (%s).", err.Error())
}

/* ------------------------------------------------------------------------- */
/* install                                                                    */
/* ------------------------------------------------------------------------- */

// Install materialises one server: folders, java, jar (or loader install),
// plugin set, server.properties and eula. Progress rides cb; ctx cancels.
func (m *Manager) Install(ctx context.Context, meta map[string]any, via map[string]any, cb func(map[string]any)) (map[string]any, error) {
	rep := func(phase string, current, total int64, note string) {
		if cb == nil {
			return
		}
		cb(map[string]any{"phase": phase, "current": current, "total": total, "file": ms(meta, "name"), "note": note})
	}
	log := func(line, kind string) {
		if cb == nil {
			return
		}
		if kind == "" {
			kind = "sys"
		}
		cb(map[string]any{"phase": "log", "kind": kind, "file": line})
	}
	throwIfAborted := func() error {
		if cancelled(ctx) {
			return ErrCancelled
		}
		return nil
	}

	id := ms(meta, "id")
	dir := m.ServerDir(id)
	mc := ms(meta, "version")
	sw := strings.ToLower(ms(meta, "software"))
	if sw == "" {
		sw = "vanilla"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for _, sub := range []string{"world", "logs", "mods", "plugins", "backups", "config"} {
		_ = os.MkdirAll(filepath.Join(dir, sub), 0o755)
	}

	needJava := func(major int) (string, error) {
		rep("java", 0, 0, "Java "+strconv.Itoa(major))
		return m.ensureJava(major, func(p jre.Progress) {
			if cb != nil {
				cb(map[string]any{"phase": "java", "current": p.Current, "total": p.Total, "file": ms(meta, "name"), "note": p.Note})
			}
		})
	}
	javaPath := ms(meta, "javaPath")
	if javaPath != "" && !fileExists(javaPath) {
		javaPath = ""
	}
	jarName := "server.jar"
	var launch any

	switch sw {
	case "vanilla":
		rep("server", 0, 0, "vanilla "+mc)
		info, err := m.VanillaServerURL(ctx, mc)
		if err != nil {
			return nil, err
		}
		if err := throwIfAborted(); err != nil {
			return nil, err
		}
		jm := int(mi(info, "javaMajor"))
		if jm == 0 {
			jm = guessJavaMajor(mc)
		}
		meta["javaMajor"] = jm
		if javaPath == "" {
			if javaPath, err = needJava(jm); err != nil {
				return nil, err
			}
		}
		dest := filepath.Join(dir, "server.jar")
		if _, statErr := os.Stat(dest); statErr != nil {
			if err := m.DownloadFile(ctx, ms(info, "url"), dest, nil); err != nil {
				return nil, err
			}
		}
		jarName = "server.jar"
		launch = map[string]any{"jar": jarName}

	case "paper":
		rep("server", 0, 0, "paper "+mc)
		b, err := m.PaperBuild(ctx, mc)
		if err != nil {
			return nil, err
		}
		if err := throwIfAborted(); err != nil {
			return nil, err
		}
		jm := guessJavaMajor(mc)
		meta["javaMajor"] = jm
		if javaPath == "" {
			if javaPath, err = needJava(jm); err != nil {
				return nil, err
			}
		}
		jarName = "paper.jar"
		if err := m.DownloadFile(ctx, ms(b, "url"), filepath.Join(dir, jarName), nil); err != nil {
			return nil, err
		}
		launch = map[string]any{"jar": jarName, "build": b["build"]}
		if via == nil {
			via = m.ResolveViaFiles(ctx, mc)
		}
		m.DownloadViaFiles(ctx, filepath.Join(dir, "plugins"), via, mc, log)
		m.InstallVoicePlugin(ctx, filepath.Join(dir, "plugins"), mc, log)

	case "purpur":
		rep("server", 0, 0, "purpur "+mc)
		jm := guessJavaMajor(mc)
		meta["javaMajor"] = jm
		var err error
		if javaPath == "" {
			if javaPath, err = needJava(jm); err != nil {
				return nil, err
			}
		}
		jarName = "purpur.jar"
		u := "https://api.purpurmc.org/v2/purpur/" + url.PathEscape(mc) + "/latest/download"
		if err := m.DownloadFile(ctx, u, filepath.Join(dir, jarName), nil); err != nil {
			return nil, err
		}
		launch = map[string]any{"jar": jarName}

	case "fabric":
		rep("server", 0, 0, "fabric installer")
		var ilist []struct {
			Version string `json:"version"`
			Stable  *bool  `json:"stable"`
		}
		if err := m.GetJSON(ctx, "https://meta.fabricmc.net/v2/versions/installer", &ilist, 20000); err != nil {
			return nil, err
		}
		iver := ""
		for _, e := range ilist {
			if e.Version == "" {
				continue
			}
			if e.Stable == nil || *e.Stable {
				iver = e.Version
				break
			}
			if iver == "" {
				iver = e.Version
			}
		}
		if iver == "" {
			return nil, errors.New("No Fabric installer available.")
		}
		jm := guessJavaMajor(mc)
		meta["javaMajor"] = jm
		var err error
		if javaPath == "" {
			if javaPath, err = needJava(jm); err != nil {
				return nil, err
			}
		}
		ijar := filepath.Join(dir, ".fabric-installer.jar")
		iu := "https://maven.fabricmc.net/net/fabricmc/fabric-installer/" + iver + "/fabric-installer-" + iver + ".jar"
		if err := m.DownloadFile(ctx, iu, ijar, nil); err != nil {
			return nil, err
		}
		if err := throwIfAborted(); err != nil {
			return nil, err
		}
		rep("server", 0, 0, "installing fabric")
		if err := runJar(ctx, javaPath, []string{"-jar", ijar, "server", "-mcversion", mc, "-downloadMinecraft"}, dir, 10*time.Minute); err != nil {
			return nil, err
		}
		_ = os.Remove(ijar)
		if _, statErr := os.Stat(filepath.Join(dir, "fabric-server-launch.jar")); statErr != nil {
			return nil, errors.New("Fabric installer produced no server jar.")
		}
		jarName = "fabric-server-launch.jar"
		launch = map[string]any{"jar": jarName}

	case "forge", "neoforge":
		jm := guessJavaMajor(mc)
		if sw == "forge" && regexp.MustCompile(`^1\.([0-9]|1[0-6])($|\.)`).MatchString(mc) {
			jm = 8
		}
		meta["javaMajor"] = jm
		var err error
		if javaPath == "" {
			if javaPath, err = needJava(jm); err != nil {
				return nil, err
			}
		}
		versionID := ""
		if sw == "forge" {
			fv := ms(meta, "loaderVersion")
			if fv == "" || !regexp.MustCompile(`^[\w][\w.+-]*$`).MatchString(fv) {
				fv, err = m.ResolveForgeVersion(ctx, mc)
				if err != nil {
					return nil, err
				}
			}
			ijar := filepath.Join(dir, ".forge-installer.jar")
			rep("server", 0, 0, "forge installer")
			if err := m.DownloadFile(ctx, BuildForgeInstallerURL(mc, fv), ijar, nil); err != nil {
				return nil, err
			}
			if err := throwIfAborted(); err != nil {
				return nil, err
			}
			rep("server", 0, 0, "installing forge")
			if err := runJar(ctx, javaPath, []string{"-jar", ijar, "--installServer", dir}, dir, 10*time.Minute); err != nil {
				return nil, err
			}
			_ = os.Remove(ijar)
			want := mc + "-forge-" + fv
			vdir := filepath.Join(dir, "versions")
			if _, statErr := os.Stat(filepath.Join(vdir, want, want+".json")); statErr == nil {
				versionID = want
			} else {
				if ents, derr := os.ReadDir(vdir); derr == nil {
					cands := []string{}
					for _, e := range ents {
						name := e.Name()
						if strings.HasPrefix(name, mc) && strings.Contains(strings.ToLower(name), "forge") {
							cands = append(cands, name)
						}
					}
					sort.Strings(cands)
					if len(cands) > 0 {
						versionID = cands[len(cands)-1]
					}
				}
			}
			meta["loaderVersion"] = fv
		} else {
			var doc struct {
				Versions []string `json:"versions"`
			}
			if err := m.GetJSON(ctx, "https://maven.neoforged.net/api/maven/versions/releases/net%2Fneoforged%2Fneoforge", &doc, 20000); err != nil {
				return nil, err
			}
			suit := []string{}
			for _, v := range doc.Versions {
				if mapNeoVersion(v) == mc {
					suit = append(suit, v)
				}
			}
			sort.SliceStable(suit, func(i, j int) bool { return compareDottedNum(suit[i], suit[j]) < 0 })
			want := ""
			if lv := ms(meta, "loaderVersion"); lv != "" {
				for _, v := range suit {
					if v == lv {
						want = lv
						break
					}
				}
			}
			nv := PickNeoStable(suit, want)
			if nv == "" {
				return nil, errors.New("No NeoForge build for Minecraft " + mc + ".")
			}
			ijar := filepath.Join(dir, ".neoforge-installer.jar")
			iu := "https://maven.neoforged.net/releases/net/neoforged/neoforge/" + nv + "/neoforge-" + nv + "-installer.jar"
			rep("server", 0, 0, "neoforge installer")
			if err := m.DownloadFile(ctx, iu, ijar, nil); err != nil {
				return nil, err
			}
			if err := throwIfAborted(); err != nil {
				return nil, err
			}
			rep("server", 0, 0, "installing neoforge")
			if err := runJar(ctx, javaPath, []string{"-jar", ijar, "--install-server", dir}, dir, 10*time.Minute); err != nil {
				return nil, err
			}
			_ = os.Remove(ijar)
			runs := []string{}
			if ents, derr := os.ReadDir(dir); derr == nil {
				for _, e := range ents {
					name := e.Name()
					if regexp.MustCompile(`(?i)^run\.(bat|sh)$`).MatchString(name) {
						runs = append(runs, name)
					}
				}
			}
			if len(runs) == 0 {
				return nil, errors.New("NeoForge installer produced no runnable server.")
			}
			script := runs[0]
			for _, r := range runs {
				if r == "run.bat" {
					script = r
					break
				}
			}
			versionID = "neoforge:" + nv
			launch = map[string]any{"runScript": script, "neoVersion": nv}
			meta["loaderVersion"] = nv
		}
		if sw == "forge" && versionID == "" {
			return nil, errors.New("Forge installer produced no game version.")
		}
		jarName = versionID
		meta["versionId"] = versionID
		if launch == nil {
			launch = map[string]any{"forge": true}
		}

	default:
		return nil, errors.New("Unknown server software: " + ms(meta, "software"))
	}

	meta["javaPath"] = javaPath
	meta["jar"] = jarName
	meta["launch"] = launch

	rep("config", 0, 0, "configuration")
	opts := map[string]any{
		"port":            mi(meta, "port"),
		"maxPlayers":      mi(meta, "maxPlayers"),
		"viewDistance":    mi(meta, "viewDistance"),
		"simDistance":     mi(meta, "simDistance"),
		"motd":            ms(meta, "motd"),
		"gamemode":        ms(meta, "gamemode"),
		"difficulty":      ms(meta, "difficulty"),
		"pvp":             BoolDefault(meta, "pvp", true),
		"onlineMode":      BoolDefault(meta, "onlineMode", true),
		"whitelist":       BoolDefault(meta, "whitelist", false),
		"spawnProtection": mi(meta, "spawnProtection"),
		"allowNether":     BoolDefault(meta, "allowNether", true),
	}
	props := DefaultProperties(opts)
	if err := m.WriteProps(id, props); err != nil {
		return nil, err
	}
	if err := m.WriteEula(id, BoolDefault(meta, "eula", false)); err != nil {
		return nil, err
	}
	m.Save(meta)
	rep("done", 1, 1, "ready")
	return meta, nil
}
