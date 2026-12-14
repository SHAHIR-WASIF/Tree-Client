package provision

// loaders.go is the pure-Go port of loaders.js: Fabric and Quilt through their
// profile JSON, Forge and NeoForge through their own headless installers, plus
// the per-loader Minecraft support maps the version picker uses.

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// LoaderResult is what every loader install resolves with.
type LoaderResult struct {
	VersionID     string `json:"versionId"`
	LoaderVersion string `json:"loaderVersion"`
}

/* ------------------------------ maven helpers ------------------------------ */

// MavenPath turns "net.fabricmc:tiny-remapper:0.8.0" into the relative jar path.
// A 4th component is the classifier.
func MavenPath(name string) string {
	parts := strings.Split(strings.TrimSpace(name), ":")
	if len(parts) < 3 {
		return ""
	}
	group := strings.ReplaceAll(parts[0], ".", "/")
	artifact := parts[1]
	version := parts[2]
	classifier := ""
	if len(parts) > 3 {
		classifier = parts[3]
	}
	file := artifact + "-" + version
	if classifier != "" {
		file += "-" + classifier
	}
	file += ".jar"
	return group + "/" + artifact + "/" + version + "/" + file
}

// libTarget resolves one library entry to its relative path and URL.
func libTarget(lib map[string]any, defaultMaven string) (string, string) {
	if dl, ok := lib["downloads"].(map[string]any); ok {
		if art, ok := dl["artifact"].(map[string]any); ok {
			p, _ := art["path"].(string)
			u, _ := art["url"].(string)
			if p != "" && u != "" {
				return p, u
			}
		}
	}
	rel := MavenPath(toStr(lib["name"]))
	if rel == "" {
		return "", ""
	}
	base := toStr(lib["url"])
	if base == "" {
		base = defaultMaven
	}
	if base == "" {
		return rel, ""
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return rel, base + rel
}

func toStr(v any) string {
	s, _ := v.(string)
	return s
}

func toList(v any) []any {
	a, _ := v.([]any)
	return a
}

/* ------------------------------ profile flow ------------------------------ */

func installProfile(ctx context.Context, gameRoot, mcVersion, loaderName, profileURL, loaderVersion, defaultMaven string, ch Channels) (*LoaderResult, error) {
	ch.Ctx = ctx
	if err := ch.err(); err != nil {
		return nil, err
	}
	ch.log("Installing "+loaderName+" "+loaderVersion+" for "+mcVersion+"…", "sys")

	profile, err := getJSONObject(ctx, profileURL, 30*time.Second)
	if err != nil {
		return nil, err
	}
	versionID := mcVersion + "-" + loaderName + "-" + loaderVersion
	profile["id"] = versionID
	profile["inheritsFrom"] = mcVersion
	if mainClass, _ := profile["mainClass"].(string); mainClass == "" {
		return nil, errors.New(loaderName + " profile has no main class.")
	}

	versionDir := filepath.Join(gameRoot, "versions", versionID)
	if err := os.MkdirAll(versionDir, 0o755); err != nil {
		return nil, err
	}
	pretty, _ := json.MarshalIndent(profile, "", "  ")
	if err := os.WriteFile(filepath.Join(versionDir, versionID+".json"), pretty, 0o644); err != nil {
		return nil, err
	}

	libs := toList(profile["libraries"])
	total := len(libs)
	done := 0
	for _, raw := range libs {
		if err := ch.err(); err != nil {
			return nil, err
		}
		lib, _ := raw.(map[string]any)
		if lib == nil {
			continue
		}
		rel, dlURL := libTarget(lib, defaultMaven)
		if rel == "" || dlURL == "" {
			continue
		}
		dest := filepath.Join(gameRoot, "libraries", filepath.FromSlash(strings.TrimLeft(rel, "/")))
		if _, statErr := os.Stat(dest); statErr != nil {
			ch.note(Progress{
				"phase": "loader", "current": done, "total": total,
				"file": filepath.Base(dest), "note": loaderName + " library",
			})
			if err := downloadBufferTo(ctx, dlURL, dest); err != nil {
				return nil, err
			}
		}
		done++
	}
	ch.note(Progress{"phase": "loader", "current": total, "total": total, "file": versionID + ".json", "note": "done"})
	ch.log(loaderName+" "+loaderVersion+" installed as \""+versionID+"\".", "sys")
	return &LoaderResult{VersionID: versionID, LoaderVersion: loaderVersion}, nil
}

// downloadBufferTo is loaders.js's downloadTo: whole body into a buffer, then
// one write. Loader libraries are small and this keeps partial files off disk.
func downloadBufferTo(ctx context.Context, rawURL, dest string) error {
	buf, err := fetchBytes(ctx, rawURL)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dest, buf, 0o644)
}

// InstallFabric installs the newest (or requested) Fabric loader for mcVersion.
func InstallFabric(ctx context.Context, gameRoot, mcVersion string, ch Channels, wantedVersion string) (*LoaderResult, error) {
	ch.Ctx = ctx
	if err := ch.err(); err != nil {
		return nil, err
	}
	raw, err := getJSON(ctx, "https://meta.fabricmc.net/v2/versions/loader/"+url.PathEscape(mcVersion), 30*time.Second)
	if err != nil {
		return nil, err
	}
	list := toList(raw)
	loaderVersion := strings.TrimSpace(wantedVersion)
	if loaderVersion != "" {
		found := false
		for _, rawEntry := range list {
			e, _ := rawEntry.(map[string]any)
			if e == nil {
				continue
			}
			l, _ := e["loader"].(map[string]any)
			if l != nil && toStr(l["version"]) == loaderVersion {
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("Fabric loader " + loaderVersion + " does not support Minecraft " + mcVersion + ".")
		}
	} else {
		loaderVersion = ""
		for _, rawEntry := range list {
			e, _ := rawEntry.(map[string]any)
			if e == nil {
				continue
			}
			l, _ := e["loader"].(map[string]any)
			if l == nil {
				continue
			}
			if stable, ok := l["stable"].(bool); !ok || stable {
				loaderVersion = toStr(l["version"])
				if loaderVersion != "" {
					break
				}
			}
		}
		if loaderVersion == "" && len(list) > 0 {
			e, _ := list[0].(map[string]any)
			if l, _ := e["loader"].(map[string]any); l != nil {
				loaderVersion = toStr(l["version"])
			}
		}
		if loaderVersion == "" {
			return nil, errors.New("No Fabric loader for Minecraft " + mcVersion + ".")
		}
	}
	return installProfile(ctx, gameRoot, mcVersion, "fabric",
		"https://meta.fabricmc.net/v2/versions/loader/"+url.PathEscape(mcVersion)+"/"+url.PathEscape(loaderVersion)+"/profile/json",
		loaderVersion, "https://maven.fabricmc.net/", ch)
}

// InstallQuilt installs the newest (or requested) Quilt loader for mcVersion.
func InstallQuilt(ctx context.Context, gameRoot, mcVersion string, ch Channels, wantedVersion string) (*LoaderResult, error) {
	ch.Ctx = ctx
	if err := ch.err(); err != nil {
		return nil, err
	}
	raw, err := getJSON(ctx, "https://meta.quiltmc.org/v3/versions/loader/"+url.PathEscape(mcVersion), 30*time.Second)
	if err != nil {
		return nil, err
	}
	list := toList(raw)
	loaderVersion := strings.TrimSpace(wantedVersion)
	if loaderVersion != "" {
		found := false
		for _, rawEntry := range list {
			e, _ := rawEntry.(map[string]any)
			if e == nil {
				continue
			}
			l, _ := e["loader"].(map[string]any)
			if l != nil && toStr(l["version"]) == loaderVersion {
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("Quilt loader " + loaderVersion + " does not support Minecraft " + mcVersion + ".")
		}
	} else {
		if len(list) > 0 {
			e, _ := list[0].(map[string]any)
			if l, _ := e["loader"].(map[string]any); l != nil {
				loaderVersion = toStr(l["version"])
			}
		}
		if loaderVersion == "" {
			return nil, errors.New("No Quilt loader for Minecraft " + mcVersion + ".")
		}
	}
	return installProfile(ctx, gameRoot, mcVersion, "quilt",
		"https://meta.quiltmc.org/v3/versions/loader/"+url.PathEscape(mcVersion)+"/"+url.PathEscape(loaderVersion)+"/profile/json",
		loaderVersion, "https://maven.quiltmc.org/repository/release/", ch)
}

// Install is loaders.install: the dispatcher every creation mode calls.
func Install(ctx context.Context, gameRoot, mcVersion, loader string, ch Channels, loaderVersion, javaPath string) (*LoaderResult, error) {
	switch strings.ToLower(strings.TrimSpace(loader)) {
	case "fabric":
		return InstallFabric(ctx, gameRoot, mcVersion, ch, loaderVersion)
	case "quilt":
		return InstallQuilt(ctx, gameRoot, mcVersion, ch, loaderVersion)
	case "forge":
		return InstallForge(ctx, gameRoot, mcVersion, ch, loaderVersion, javaPath)
	case "neoforge":
		return InstallNeoForge(ctx, gameRoot, mcVersion, ch, loaderVersion, javaPath)
	case "", "vanilla":
		return nil, nil
	}
	return nil, errors.New("Automatic " + loader + " install is not supported yet.")
}

/* --------------------------------- Forge ---------------------------------- */

// ResolveForgeVersion is the recommended (else latest) build for one MC version.
func ResolveForgeVersion(ctx context.Context, mcVersion string) (string, error) {
	doc, err := getJSONObject(ctx, "https://files.minecraftforge.net/net/minecraftforge/forge/promotions_slim.json", 20*time.Second)
	if err != nil {
		return "", err
	}
	promos, _ := doc["promos"].(map[string]any)
	if promos == nil {
		return "", errors.New("No Forge build for Minecraft " + mcVersion + " (pick another version or loader).")
	}
	for _, key := range []string{mcVersion + "-recommended", mcVersion + "-latest"} {
		if v := toStr(promos[key]); v != "" {
			return v, nil
		}
	}
	return "", errors.New("No Forge build for Minecraft " + mcVersion + " (pick another version or loader).")
}

// BuildForgeInstallerURL is the modern maven path for one installer.
func BuildForgeInstallerURL(mcVersion, forgeVersion string) string {
	co := mcVersion + "-" + forgeVersion
	return "https://maven.minecraftforge.net/net/minecraftforge/forge/" + url.PathEscape(co) + "/forge-" + url.PathEscape(co) + "-installer.jar"
}

// ForgeInstallerMirrors tries the modern short path, then the pre-1.13 long
// path, on both Forge mirrors.
func ForgeInstallerMirrors(mcVersion, forgeVersion string) []string {
	shortDir := url.PathEscape(mcVersion + "-" + forgeVersion)
	shortFile := "forge-" + url.PathEscape(mcVersion+"-"+forgeVersion) + "-installer.jar"
	longDir := url.PathEscape(mcVersion + "-" + forgeVersion + "-" + mcVersion)
	longFile := "forge-" + url.PathEscape(mcVersion+"-"+forgeVersion+"-"+mcVersion) + "-installer.jar"
	base := "net/minecraftforge/forge/"
	return []string{
		"https://maven.minecraftforge.net/" + base + shortDir + "/" + shortFile,
		"https://maven.minecraftforge.net/" + base + longDir + "/" + longFile,
		"https://files.minecraftforge.net/maven/" + base + longDir + "/" + longFile,
		"https://files.minecraftforge.net/maven/" + base + shortDir + "/" + shortFile,
	}
}

// DownloadFirstOk writes the first mirror that answers to dest.
func DownloadFirstOk(ctx context.Context, urls []string, dest string) (string, error) {
	var lastErr error
	for _, u := range urls {
		if ctx != nil && ctx.Err() != nil {
			return "", ErrCancelled
		}
		if err := downloadBufferTo(ctx, u, dest); err != nil {
			if errors.Is(err, ErrCancelled) {
				return "", err
			}
			lastErr = err
			continue
		}
		return u, nil
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", errors.New("Download failed.")
}

// ForgeInstallerJava is the runtime that can actually run the installer: the
// 1.7–1.16 installers predate modern class files and need Java 8.
func ForgeInstallerJava(mcVersion string, gameMajor int) int {
	re := regexp.MustCompile(`^(\d+)\.(\d+)`)
	if m := re.FindStringSubmatch(strings.TrimSpace(mcVersion)); m != nil {
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		if major == 1 && minor <= 16 {
			return 8
		}
	}
	if gameMajor > 0 {
		return gameMajor
	}
	return 17
}

// forgeLegacyPack is the old-format install_profile.json payload.
type forgeLegacyPack struct {
	versionInfo map[string]any
	universal   []byte
}

// readOldInstallProfile returns the bundled profile for installers that predate
// --installClient, or nil to keep the modern headless flow.
func readOldInstallProfile(jarPath string) *forgeLegacyPack {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil
	}
	defer zr.Close()
	var profileJSON []byte
	for _, f := range zr.File {
		if f.Name != "install_profile.json" {
			continue
		}
		rc, rerr := f.Open()
		if rerr != nil {
			return nil
		}
		profileJSON, _ = io.ReadAll(io.LimitReader(rc, 8<<20))
		rc.Close()
		break
	}
	if len(profileJSON) == 0 {
		return nil
	}
	var profile map[string]any
	if json.Unmarshal(profileJSON, &profile) != nil || profile == nil {
		return nil
	}
	if procs := toList(profile["processors"]); len(procs) > 0 {
		return nil
	}
	vi, _ := profile["versionInfo"].(map[string]any)
	if vi == nil || toStr(vi["id"]) == "" {
		return nil
	}
	// The universal jar lives beside install_profile.json in the installer.
	var universal []byte
	for _, f := range zr.File {
		if !strings.HasSuffix(strings.ToLower(f.Name), "-universal.jar") {
			continue
		}
		rc, rerr := f.Open()
		if rerr != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(rc, 64<<20))
		rc.Close()
		if len(b) > 0 {
			universal = b
			if strings.Contains(f.Name, vi["id"].(string)) {
				break
			}
		}
	}
	if len(universal) == 0 {
		return nil
	}
	return &forgeLegacyPack{versionInfo: vi, universal: universal}
}

// installForgeFromProfile is the legacy path: version JSON + universal jar into
// its library slot + the remaining libraries listed by the profile.
func installForgeFromProfile(ctx context.Context, gameRoot, mcVersion, forgeVer string, pack *forgeLegacyPack, ch Channels) (*LoaderResult, error) {
	ch.Ctx = ctx
	if err := ch.err(); err != nil {
		return nil, err
	}
	vi := pack.versionInfo
	versionID := toStr(vi["id"])
	ch.log("Forge : old installer without headless client support — installing "+forgeVer+" from its bundled profile.", "sys")

	libs := toList(vi["libraries"])
	var forgeLib map[string]any
	for _, raw := range libs {
		lib, _ := raw.(map[string]any)
		if lib == nil {
			continue
		}
		if strings.HasPrefix(toStr(lib["name"]), "net.minecraftforge:forge:") {
			forgeLib = lib
			break
		}
	}
	if forgeLib == nil {
		return nil, errors.New("Forge profile has no forge library entry.")
	}
	rel := MavenPath(toStr(forgeLib["name"]))
	if rel == "" {
		return nil, errors.New("Bad forge coordinate: " + toStr(forgeLib["name"]))
	}
	forgeDest := filepath.Join(gameRoot, "libraries", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(forgeDest), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(forgeDest, pack.universal, 0o644); err != nil {
		return nil, err
	}
	ch.log(fmt.Sprintf("Forge : universal jar placed (%.1f MB).", float64(len(pack.universal))/1048576.0), "sys")

	versionDir := filepath.Join(gameRoot, "versions", versionID)
	if err := os.MkdirAll(versionDir, 0o755); err != nil {
		return nil, err
	}
	pretty, _ := json.MarshalIndent(vi, "", "  ")
	if err := os.WriteFile(filepath.Join(versionDir, versionID+".json"), pretty, 0o644); err != nil {
		return nil, err
	}

	rest := make([]map[string]any, 0, len(libs))
	for _, raw := range libs {
		lib, _ := raw.(map[string]any)
		if lib == nil || toStr(lib["name"]) == "" {
			continue
		}
		if toStr(lib["name"]) == toStr(forgeLib["name"]) {
			continue
		}
		rest = append(rest, lib)
	}
	done := 0
	for _, lib := range rest {
		if err := ch.err(); err != nil {
			return nil, err
		}
		lrel := MavenPath(toStr(lib["name"]))
		if lrel == "" {
			continue
		}
		dest := filepath.Join(gameRoot, "libraries", filepath.FromSlash(lrel))
		if _, statErr := os.Stat(dest); statErr != nil {
			ch.note(Progress{
				"phase": "loader", "current": done, "total": len(rest),
				"file": filepath.Base(dest), "note": "Forge library",
			})
			urls := []string{"https://maven.minecraftforge.net/" + lrel, "https://libraries.minecraft.net/" + lrel}
			if _, err := DownloadFirstOk(ctx, urls, dest); err != nil {
				return nil, fmt.Errorf("Library download failed: %s (%v).", toStr(lib["name"]), err)
			}
		}
		done++
	}
	ch.note(Progress{"phase": "loader", "current": len(rest), "total": len(rest), "file": versionID + ".json", "note": "done"})
	ch.log("Forge : "+forgeVer+" installed as \""+versionID+"\".", "sys")
	return &LoaderResult{VersionID: versionID, LoaderVersion: forgeVer}, nil
}

// runInstaller spawns `java -jar <jar> --installClient <gameRoot>` and waits,
// mapping cancellation and the 10-minute ceiling onto errors.
func runInstaller(ctx context.Context, javaPath, jar, gameRoot, label string) error {
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(runCtx, javaPath, "-jar", jar, "--installClient", gameRoot)
	cmd.Dir = gameRoot
	hideWindow(cmd)
	var tail bytes.Buffer
	cmd.Stdout = &tail
	cmd.Stderr = &tail
	if err := cmd.Start(); err != nil {
		return errors.New("Could not run the " + label + " installer (" + err.Error() + ").")
	}
	waitErr := cmd.Wait()
	if ctx != nil && ctx.Err() != nil {
		return ErrCancelled
	}
	if runCtx.Err() == context.DeadlineExceeded {
		return errors.New(label + " installer timed out after 10 minutes.")
	}
	if waitErr != nil {
		out := tail.String()
		if len(out) > 20000 {
			out = out[len(out)-20000:]
		}
		lines := []string{}
		for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
			if strings.TrimSpace(line) != "" {
				lines = append(lines, line)
			}
		}
		if len(lines) > 4 {
			lines = lines[len(lines)-4:]
		}
		note := strings.Join(lines, " | ")
		if len(note) > 300 {
			note = note[:300]
		}
		msg := label + " installer failed (" + waitErr.Error() + ")."
		if note != "" {
			msg += " " + note
		}
		return errors.New(msg)
	}
	return nil
}

// InstallForge runs Forge's own installer headless and discovers the version id
// it actually created. Old-era installers are detected and installed from their
// bundled profile instead.
func InstallForge(ctx context.Context, gameRoot, mcVersion string, ch Channels, wantedVersion, javaPath string) (*LoaderResult, error) {
	ch.Ctx = ctx
	if err := ch.err(); err != nil {
		return nil, err
	}
	forgeVer := strings.TrimSpace(wantedVersion)
	if forgeVer == "" {
		v, err := ResolveForgeVersion(ctx, mcVersion)
		if err != nil {
			return nil, err
		}
		forgeVer = v
	}
	workDir := filepath.Join(gameRoot, ".forge-installer")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, err
	}
	jar := filepath.Join(workDir, "forge-installer.jar")
	ch.log("Forge : downloading installer "+forgeVer+" for "+mcVersion+"…", "sys")
	if _, err := DownloadFirstOk(ctx, ForgeInstallerMirrors(mcVersion, forgeVer), jar); err != nil {
		return nil, errors.New("Forge installer download failed (" + err.Error() + ").")
	}

	if pack := readOldInstallProfile(jar); pack != nil {
		out, err := installForgeFromProfile(ctx, gameRoot, mcVersion, forgeVer, pack, ch)
		os.Remove(jar)
		if err != nil {
			if errors.Is(err, ErrCancelled) {
				return nil, err
			}
			return nil, errors.New("Forge legacy install failed (" + err.Error() + ").")
		}
		return out, nil
	}

	if javaPath == "" {
		return nil, errors.New("No Java available to run the Forge installer.")
	}
	if _, err := os.Stat(javaPath); err != nil {
		return nil, errors.New("No Java available to run the Forge installer.")
	}
	ch.log("Forge : running installer headless (can take a few minutes)…", "sys")
	ch.note(Progress{"phase": "loader", "current": 0, "total": 0, "file": "forge-installer.jar", "note": "installing Forge"})
	if err := runInstaller(ctx, javaPath, jar, gameRoot, "Forge"); err != nil {
		os.Remove(jar)
		return nil, err
	}

	versionID := discoverVersion(gameRoot, mcVersion+"-forge-"+forgeVer, mcVersion, "forge")
	os.Remove(jar)
	if versionID == "" {
		return nil, errors.New("Forge installer finished but produced no game version.")
	}
	ch.note(Progress{"phase": "loader", "current": 1, "total": 1, "file": versionID + ".json", "note": "done"})
	ch.log("Forge : "+forgeVer+" installed as \""+versionID+"\".", "sys")
	return &LoaderResult{VersionID: versionID, LoaderVersion: forgeVer}, nil
}

// discoverVersion finds what the installer actually wrote: the expected id
// first, then the newest folder that mentions the loader and has a JSON.
func discoverVersion(gameRoot, want, mcVersion, loaderTag string) string {
	vdir := filepath.Join(gameRoot, "versions")
	if _, err := os.Stat(filepath.Join(vdir, want, want+".json")); err == nil {
		return want
	}
	entries, err := os.ReadDir(vdir)
	if err != nil {
		return ""
	}
	cands := []string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if mcVersion != "" && !strings.HasPrefix(name, mcVersion) {
			continue
		}
		if !strings.Contains(strings.ToLower(name), strings.ToLower(loaderTag)) {
			continue
		}
		if _, err := os.Stat(filepath.Join(vdir, name, name+".json")); err != nil {
			continue
		}
		cands = append(cands, name)
	}
	if len(cands) == 0 {
		return ""
	}
	sort.Strings(cands)
	return cands[len(cands)-1]
}

/* -------------------------------- NeoForge -------------------------------- */

const (
	neoAPI   = "https://maven.neoforged.net/api/maven/versions/releases/net%2Fneoforged%2Fneoforge"
	neoMaven = "https://maven.neoforged.net/releases/net/neoforged/neoforge"
)

// CmpNumericVersion compares dotted/dashed versions numerically.
func CmpNumericVersion(a, b string) int {
	split := func(s string) []int {
		out := []int{}
		for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == '-' }) {
			n, _ := strconv.Atoi(part)
			out = append(out, n)
		}
		return out
	}
	pa, pb := split(a), split(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			return x - y
		}
	}
	return 0
}

// ResolveNeoVersion picks the newest NeoForge build for one MC version.
func ResolveNeoVersion(ctx context.Context, mcVersion, wanted string) (string, error) {
	if wanted != "" {
		return wanted, nil
	}
	doc, err := getJSONObject(ctx, neoAPI, 20*time.Second)
	if err != nil {
		return "", err
	}
	all := []string{}
	for _, raw := range toList(doc["versions"]) {
		if s := toStr(raw); s != "" {
			all = append(all, s)
		}
	}
	mine := []string{}
	for _, v := range all {
		if MapNeoVersion(v) == mcVersion {
			mine = append(mine, v)
		}
	}
	if len(mine) == 0 {
		return "", errors.New("NeoForge has no build for " + mcVersion + ".")
	}
	sort.Slice(mine, func(i, j int) bool { return CmpNumericVersion(mine[i], mine[j]) < 0 })
	return mine[len(mine)-1], nil
}

// InstallNeoForge is the Forge flow with NeoForge's coordinates, plus the
// launcher_profiles.json stub its installer insists on.
func InstallNeoForge(ctx context.Context, gameRoot, mcVersion string, ch Channels, wantedVersion, javaPath string) (*LoaderResult, error) {
	ch.Ctx = ctx
	if err := ch.err(); err != nil {
		return nil, err
	}
	ver, err := ResolveNeoVersion(ctx, mcVersion, strings.TrimSpace(wantedVersion))
	if err != nil {
		return nil, err
	}
	workDir := filepath.Join(gameRoot, ".neoforge-installer")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, err
	}
	jar := filepath.Join(workDir, "neoforge-installer.jar")
	dlURL := neoMaven + "/" + url.PathEscape(ver) + "/neoforge-" + url.PathEscape(ver) + "-installer.jar"
	ch.log("NeoForge : downloading installer "+ver+" for "+mcVersion+"…", "sys")
	if err := downloadBufferTo(ctx, dlURL, jar); err != nil {
		return nil, errors.New("NeoForge installer download failed (" + err.Error() + ").")
	}
	if javaPath == "" {
		return nil, errors.New("No Java available to run the NeoForge installer.")
	}
	if _, err := os.Stat(javaPath); err != nil {
		return nil, errors.New("No Java available to run the NeoForge installer.")
	}

	profileFile := filepath.Join(gameRoot, "launcher_profiles.json")
	hadProfile := false
	if _, err := os.Stat(profileFile); err == nil {
		hadProfile = true
	} else {
		stub := `{"profiles":{},"settings":{},"version":3}`
		_ = os.WriteFile(profileFile, []byte(stub), 0o644)
	}
	ch.log("NeoForge : running installer headless (can take a few minutes)…", "sys")
	ch.note(Progress{"phase": "loader", "current": 0, "total": 0, "file": "neoforge-installer.jar", "note": "installing NeoForge"})
	runErr := runInstaller(ctx, javaPath, jar, gameRoot, "NeoForge")
	if !hadProfile {
		os.Remove(profileFile)
	}
	os.Remove(jar)
	if runErr != nil {
		return nil, runErr
	}

	versionID := ""
	for _, want := range []string{"neoforge-" + ver, mcVersion + "-neoforge-" + ver} {
		if _, err := os.Stat(filepath.Join(gameRoot, "versions", want, want+".json")); err == nil {
			versionID = want
			break
		}
	}
	if versionID == "" {
		versionID = discoverVersion(gameRoot, "", "", "neoforge")
	}
	if versionID == "" {
		return nil, errors.New("NeoForge installer finished but produced no game version.")
	}
	ch.note(Progress{"phase": "loader", "current": 1, "total": 1, "file": versionID + ".json", "note": "done"})
	ch.log("NeoForge : "+ver+" installed as \""+versionID+"\".", "sys")
	return &LoaderResult{VersionID: versionID, LoaderVersion: ver}, nil
}

/* --------------------------- versions per loader -------------------------- */

// LoaderVersionRow is one pickable loader build.
type LoaderVersionRow struct {
	Version string `json:"version"`
	Stable  bool   `json:"stable"`
}

// ListForMc lists the loader builds available for one MC version.
func ListForMc(ctx context.Context, mcVersion, loader string) ([]LoaderVersionRow, error) {
	switch strings.ToLower(strings.TrimSpace(loader)) {
	case "fabric":
		raw, err := getJSON(ctx, "https://meta.fabricmc.net/v2/versions/loader/"+url.PathEscape(mcVersion), 30*time.Second)
		if err != nil {
			return nil, err
		}
		out := []LoaderVersionRow{}
		for _, rawEntry := range toList(raw) {
			e, _ := rawEntry.(map[string]any)
			if e == nil {
				continue
			}
			l, _ := e["loader"].(map[string]any)
			if l == nil {
				continue
			}
			v := toStr(l["version"])
			if v == "" {
				continue
			}
			stable := true
			if s, ok := l["stable"].(bool); ok {
				stable = s
			}
			out = append(out, LoaderVersionRow{Version: v, Stable: stable})
		}
		return out, nil
	case "quilt":
		raw, err := getJSON(ctx, "https://meta.quiltmc.org/v3/versions/loader/"+url.PathEscape(mcVersion), 30*time.Second)
		if err != nil {
			return nil, err
		}
		out := []LoaderVersionRow{}
		pre := regexp.MustCompile(`(?i)beta|alpha|rc`)
		for _, rawEntry := range toList(raw) {
			e, _ := rawEntry.(map[string]any)
			if e == nil {
				continue
			}
			l, _ := e["loader"].(map[string]any)
			if l == nil {
				continue
			}
			v := toStr(l["version"])
			if v == "" {
				continue
			}
			out = append(out, LoaderVersionRow{Version: v, Stable: !pre.MatchString(v)})
		}
		return out, nil
	}
	return []LoaderVersionRow{}, nil
}

// ParseVersionID is loaders.parseVersionId: "1.21.11-fabric-0.19.5" ->
// {mc, loader, loaderVersion}.
func ParseVersionID(versionID string) (mc, loader, loaderVersion string) {
	re := regexp.MustCompile(`(?i)^(.+)-(fabric|quilt|forge|neoforge)-(.+)$`)
	if m := re.FindStringSubmatch(strings.TrimSpace(versionID)); m != nil {
		return m[1], strings.ToLower(m[2]), m[3]
	}
	return versionID, "vanilla", ""
}

// LoaderDepKey is the Modrinth dependency key for a loader.
func LoaderDepKey(loader string) string {
	switch strings.ToLower(strings.TrimSpace(loader)) {
	case "fabric":
		return "fabric-loader"
	case "quilt":
		return "quilt-loader"
	case "forge":
		return "forge"
	case "neoforge":
		return "neoforge"
	}
	return ""
}

/* ------------------------- support-map parsing ---------------------------- */

var gameVersionRe = regexp.MustCompile(`^\d+\.\d+(\.\d+)?`)

// NormGameVersions parses the game-version list Fabric and Quilt publish.
func NormGameVersions(v any) []string {
	list := toList(v)
	if list == nil {
		if m, ok := v.(map[string]any); ok {
			list = toList(m["versions"])
		}
	}
	out := []string{}
	for _, raw := range list {
		var s string
		switch e := raw.(type) {
		case string:
			s = e
		case map[string]any:
			s = toStr(e["version"])
			if s == "" {
				s = toStr(e["id"])
			}
		}
		s = strings.TrimSpace(s)
		if gameVersionRe.MatchString(s) {
			out = append(out, s)
		}
	}
	return dedupe(out)
}

// ParseForgePromos reads promotions_slim.json keys.
func ParseForgePromos(v any) []string {
	m, _ := v.(map[string]any)
	if m == nil {
		return []string{}
	}
	promos, _ := m["promos"].(map[string]any)
	out := []string{}
	re := regexp.MustCompile(`^(\d+\.\d+(?:\.\d+)?)-(latest|recommended)$`)
	for k := range promos {
		if hit := re.FindStringSubmatch(strings.TrimSpace(k)); hit != nil {
			out = append(out, hit[1])
		}
	}
	sort.Strings(out)
	return dedupe(out)
}

// ParseForgeMavenVersions reads the complete Forge maven-metadata.xml list.
func ParseForgeMavenVersions(xml string) []string {
	re := regexp.MustCompile(`<version>\s*([^<]+?)\s*</version>`)
	gameRe := regexp.MustCompile(`^\d+(\.\d+)+$`)
	out := []string{}
	for _, m := range re.FindAllStringSubmatch(xml, -1) {
		v := m[1]
		dash := strings.Index(v, "-")
		if dash <= 0 {
			continue
		}
		mc := v[:dash]
		if !gameRe.MatchString(mc) {
			continue
		}
		if !strings.HasPrefix(v[dash+1:], "1") && !regexp.MustCompile(`^\d`).MatchString(v[dash+1:]) {
			continue
		}
		out = append(out, mc)
	}
	sort.Strings(out)
	return dedupe(out)
}

// MapNeoVersion maps a NeoForge version onto the MC version it builds for.
func MapNeoVersion(v string) string {
	re := regexp.MustCompile(`^(\d+)\.(\d+)(?:\.(\d+))?`)
	m := re.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return ""
	}
	major, _ := strconv.Atoi(m[1])
	minor := m[2]
	patch := ""
	if len(m) > 3 {
		patch = m[3]
	}
	if major >= 26 {
		if patch != "" {
			if n, _ := strconv.Atoi(patch); n > 0 {
				return m[1] + "." + minor + "." + patch
			}
		}
		return m[1] + "." + minor
	}
	return "1." + m[1] + "." + minor
}

// ParseNeoVersions reads the NeoForge versions JSON.
func ParseNeoVersions(v any) []string {
	list := toList(v)
	if list == nil {
		if m, ok := v.(map[string]any); ok {
			list = toList(m["versions"])
		}
	}
	out := []string{}
	for _, raw := range list {
		var s string
		switch e := raw.(type) {
		case string:
			s = e
		case map[string]any:
			s = toStr(e["version"])
			if s == "" {
				s = toStr(e["id"])
			}
		}
		if mc := MapNeoVersion(s); mc != "" {
			out = append(out, mc)
		}
	}
	return dedupe(out)
}

// ParseNeoMetadataXML reads the NeoForge maven-metadata.xml fallback.
func ParseNeoMetadataXML(text string) []string {
	re := regexp.MustCompile(`<version>([^<]+)</version>`)
	out := []string{}
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		if mc := MapNeoVersion(m[1]); mc != "" {
			out = append(out, mc)
		}
	}
	return dedupe(out)
}

func dedupe(list []string) []string {
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, s := range list {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

/* ------------------------------ support cache ----------------------------- */

const supportTTL = 24 * time.Hour

type supportSource struct {
	Key    string
	URL    string
	Text   bool
	Parse  func(any) []string
	ParseT func(string) []string
	MS     int
}

var supportSources = []supportSource{
	{Key: "fabric", URL: "https://meta.fabricmc.net/v2/versions/game", Parse: NormGameVersions},
	{Key: "quilt", URL: "https://meta.quiltmc.org/v3/versions/game", Parse: NormGameVersions},
	{Key: "forge", URL: "https://maven.minecraftforge.net/net/minecraftforge/forge/maven-metadata.xml", Text: true, ParseT: ParseForgeMavenVersions, MS: 30000},
	{Key: "neoforge", URL: neoAPI, Parse: ParseNeoVersions},
}

type supportCacheFile struct {
	At   int64               `json:"at"`
	Data map[string][]string `json:"data"`
}

// Support returns the per-loader MC support lists. A fresh cache wins; every
// source is otherwise fetched independently so one dead mirror cannot sink the
// rest, and the stale cache is the per-source fallback. Always resolves.
func Support(ctx context.Context, cacheDir string, fresh bool) map[string][]string {
	empty := map[string][]string{"fabric": {}, "quilt": {}, "forge": {}, "neoforge": {}}
	file := ""
	if cacheDir != "" {
		file = filepath.Join(cacheDir, "loader-support.json")
	}
	var cached supportCacheFile
	if file != "" {
		if raw, err := os.ReadFile(file); err == nil {
			_ = json.Unmarshal(raw, &cached)
		}
	}
	if !fresh && cached.At > 0 && cached.Data != nil && time.Since(time.UnixMilli(cached.At)) < supportTTL {
		out := map[string][]string{}
		for k, v := range empty {
			out[k] = v
		}
		for k, v := range cached.Data {
			out[k] = v
		}
		return out
	}

	prev := cached.Data
	if prev == nil {
		prev = map[string][]string{}
	}

	type result struct {
		key   string
		value []string
	}
	results := make(chan result, len(supportSources))
	for _, src := range supportSources {
		src := src
		go func() {
			if ctx != nil && ctx.Err() != nil {
				results <- result{key: src.Key, value: prev[src.Key]}
				return
			}
			ms := src.MS
			if ms <= 0 {
				ms = 15000
			}
			if src.Text {
				text, err := getText(ctx, src.URL, time.Duration(ms)*time.Millisecond)
				if err == nil {
					if parsed := src.ParseT(text); len(parsed) > 0 {
						results <- result{key: src.Key, value: parsed}
						return
					}
				}
			} else {
				v, err := getJSON(ctx, src.URL, time.Duration(ms)*time.Millisecond)
				if err == nil {
					if parsed := src.Parse(v); len(parsed) > 0 {
						results <- result{key: src.Key, value: parsed}
						return
					}
				}
				if src.Key == "neoforge" {
					text, terr := getText(ctx, "https://maven.neoforged.net/releases/net/neoforged/neoforge/maven-metadata.xml", 15*time.Second)
					if terr == nil {
						if parsed := ParseNeoMetadataXML(text); len(parsed) > 0 {
							results <- result{key: src.Key, value: parsed}
							return
						}
					}
				}
			}
			results <- result{key: src.Key, value: prev[src.Key]}
		}()
	}

	out := map[string][]string{"fabric": {}, "quilt": {}, "forge": {}, "neoforge": {}}
	for i := 0; i < len(supportSources); i++ {
		r := <-results
		if r.value == nil {
			r.value = []string{}
		}
		out[r.key] = r.value
	}

	if file != "" {
		// Never persist an empty list: a cached empty key made the picker fail
		// open and offer versions with no build at all.
		keep := map[string][]string{}
		for k, v := range out {
			if len(v) > 0 {
				keep[k] = v
			}
		}
		if len(keep) > 0 {
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err == nil {
				payload, _ := json.Marshal(supportCacheFile{At: time.Now().UnixMilli(), Data: keep})
				_ = os.WriteFile(file, payload, 0o644)
			}
		}
	}
	return out
}

// pathBase is kept local so the loader code never depends on hub helpers.
func pathBase(p string) string { return path.Base(p) }
