package provision

// manifest.go is the pure-Go port of provision.js's record-keeping half: the
// installation manifest (ws-install.json), the mods-folder fingerprint, the
// dependency/conflict verifier and its on-disk cache (ws-verify.json).
//
// Every shape here is the one the renderer's manifest view and verify sheet
// were written against.

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"treeclient/internal/fsx"
)

const (
	// ManifestFile is provision.js's MANIFEST_FILE.
	ManifestFile = "ws-install.json"
	// BackupDir holds the previous jar of every replaced file.
	BackupDir = ".ws-backup"
	// VerifyCacheFile caches the last verify report next to the instance.
	VerifyCacheFile = ".ws-verify.json"
	// VerifyCacheSchema bumps whenever the report shape changes.
	VerifyCacheSchema = 3
	// VerifyTTL is the in-memory reuse window for one fingerprint.
	VerifyTTL = 15 * time.Second
)

// Manifest is one instance's installation record.
type Manifest struct {
	Version       int               `json:"version"`
	InstanceID    string            `json:"instanceId"`
	Mode          string            `json:"mode"`
	MCVersion     string            `json:"mcVersion"`
	Loader        string            `json:"loader"`
	LoaderVersion string            `json:"loaderVersion,omitempty"`
	JavaMajor     *int              `json:"javaMajor"`
	CreatedAt     int64             `json:"createdAt"`
	UpdatedAt     int64             `json:"updatedAt"`
	Foundation    map[string]any    `json:"foundation"`
	Mods          []map[string]any  `json:"mods"`
	Skipped       []map[string]any  `json:"skipped"`
	Steps         []map[string]any  `json:"steps"`
	Status        string            `json:"status"`
	Backups       map[string]string `json:"backups"`

	// Written by the apply pipeline; the manifest sheet reads them back.
	FoundationName string         `json:"foundationName,omitempty"`
	Profile        any            `json:"profile,omitempty"`
	Flashback      bool           `json:"flashback,omitempty"`
	ModsInstalled  int            `json:"modsInstalled,omitempty"`
	Verification   map[string]any `json:"verification,omitempty"`
	Error          string         `json:"error,omitempty"`
}

// ManifestContext is what blankManifest needs to seed a new record.
type ManifestContext struct {
	InstanceID    string
	Mode          string
	MCVersion     string
	Loader        string
	LoaderVersion string
	JavaMajor     int
}

// ManifestPath is <minecraftDir>/ws-install.json.
func ManifestPath(minecraftDir string) string {
	return filepath.Join(minecraftDir, ManifestFile)
}

// ReadManifest returns the manifest, or nil when it is absent or unreadable.
func ReadManifest(minecraftDir string) *Manifest {
	raw, err := os.ReadFile(ManifestPath(minecraftDir))
	if err != nil {
		return nil
	}
	var m Manifest
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	if m.Mods == nil {
		m.Mods = []map[string]any{}
	}
	return &m
}

// WriteManifest stamps updatedAt and writes atomically through a temp file.
func WriteManifest(minecraftDir string, m *Manifest) (*Manifest, error) {
	m.UpdatedAt = time.Now().UnixMilli()
	if err := os.MkdirAll(minecraftDir, 0o755); err != nil {
		return m, err
	}
	dest := ManifestPath(minecraftDir)
	tmp := dest + ".tmp"
	payload, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return m, err
	}
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		return m, err
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return m, err
	}
	return m, nil
}

// BlankManifest is blankManifest: the in-progress skeleton a new install fills.
func BlankManifest(ctx ManifestContext) *Manifest {
	now := time.Now().UnixMilli()
	m := &Manifest{
		Version:       1,
		InstanceID:    ctx.InstanceID,
		Mode:          ctx.Mode,
		MCVersion:     ctx.MCVersion,
		Loader:        ctx.Loader,
		LoaderVersion: ctx.LoaderVersion,
		CreatedAt:     now,
		UpdatedAt:     now,
		Foundation:    nil,
		Mods:          []map[string]any{},
		Skipped:       []map[string]any{},
		Steps:         []map[string]any{},
		Status:        "in-progress",
		Backups:       map[string]string{},
	}
	if ctx.JavaMajor > 0 {
		major := ctx.JavaMajor
		m.JavaMajor = &major
	}
	return m
}

/* -------------------------------- versioning ------------------------------- */

func parseVer(v string) []int {
	s := strings.TrimLeft(strings.TrimSpace(v), "v=")
	if idx := strings.IndexAny(s, "+-"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, _ := strconv.Atoi(strings.TrimSpace(p))
		out = append(out, n)
	}
	return out
}

// CmpVersion is cmpVersion: numeric dotted compare, -1 | 0 | 1.
func CmpVersion(a, b string) int {
	pa, pb := parseVer(a), parseVer(b)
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
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

// CmpDotted is the Modrinth-style dotted comparator (same grammar, no ops).
func CmpDotted(a, b string) int { return CmpVersion(a, b) }

var wildcardRe = regexp.MustCompile(`^([\d.]+?)\.(?:[xX*])(?:\.(?:[xX*]))*$`)
var termRe = regexp.MustCompile(`^(>=|<=|~>|\^|~|>|<|=)?\s*(.+)$`)

// MatchTerm evaluates one term of a Fabric-style version predicate.
func MatchTerm(term, version string) bool {
	t := strings.TrimSpace(term)
	if t == "" || t == "*" {
		return true
	}
	if m := wildcardRe.FindStringSubmatch(t); m != nil {
		want := parseVer(m[1])
		have := parseVer(version)
		for i := range want {
			var h int
			if i < len(have) {
				h = have[i]
			}
			if want[i] != h {
				return false
			}
		}
		return true
	}
	m := termRe.FindStringSubmatch(t)
	if m == nil {
		return false
	}
	op := m[1]
	base := strings.TrimSpace(m[2])
	c := CmpVersion(version, base)
	switch op {
	case ">=":
		return c >= 0
	case "<=":
		return c <= 0
	case ">":
		return c > 0
	case "<":
		return c < 0
	case "", "=":
		return c == 0
	}
	parts := parseVer(base)
	if op == "~" || op == "~>" {
		if c < 0 {
			return false
		}
		var upper string
		if len(parts) >= 3 {
			upper = strconv.Itoa(parts[0]) + "." + strconv.Itoa(parts[1]+1)
		} else {
			upper = strconv.Itoa(parts[0] + 1)
		}
		return CmpVersion(version, upper) < 0
	}
	if op == "^" {
		if c < 0 {
			return false
		}
		return CmpVersion(version, strconv.Itoa(parts[0]+1)) < 0
	}
	return false
}

// VersionMatches is versionMatches: `||` groups, whitespace/comma terms, all
// terms inside a group must hold.
func VersionMatches(predicate, version string) bool {
	pred := strings.TrimSpace(predicate)
	if pred == "" || pred == "*" {
		return true
	}
	if version == "" {
		return false
	}
	for _, group := range strings.Split(pred, "||") {
		terms := strings.FieldsFunc(group, func(r rune) bool {
			return r == ' ' || r == '\t' || r == ',' || r == '\n'
		})
		if len(terms) == 0 {
			continue
		}
		all := true
		for _, t := range terms {
			if !MatchTerm(t, version) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

// JavaSatisfies evaluates a Modrinth Java predicate (">=17 <30") against a major.
func JavaSatisfies(predicate string, major int) bool {
	pred := strings.TrimSpace(predicate)
	if pred == "" || pred == "*" {
		return true
	}
	re := regexp.MustCompile(`^(>=|<=|>|<|=)?\s*([0-9]+(?:\.[0-9]+)*)`)
	for _, t := range strings.Fields(pred) {
		m := re.FindStringSubmatch(t)
		if m == nil {
			continue
		}
		op := m[1]
		if op == "" {
			op = "="
		}
		c := CmpVersion(strconv.Itoa(major), m[2])
		ok := false
		switch op {
		case "=":
			ok = c == 0
		case ">":
			ok = c > 0
		case ">=":
			ok = c >= 0
		case "<":
			ok = c < 0
		case "<=":
			ok = c <= 0
		}
		if !ok {
			return false
		}
	}
	return true
}

/* ------------------------------- verification ------------------------------ */

// Problem is one verifier finding.
type Problem struct {
	Kind     string   `json:"kind"`
	ID       string   `json:"id,omitempty"`
	Files    []string `json:"files,omitempty"`
	Requires string   `json:"requires,omitempty"`
	Breaks   string   `json:"breaks,omitempty"`
	Level    string   `json:"level"`
	Text     string   `json:"text"`
}

// Report is the verify answer the launch gate and the verify sheet read.
type Report struct {
	OK           bool      `json:"ok"`
	JarCount     int       `json:"jarCount"`
	Metadataless []string  `json:"metadataless"`
	Problems     []Problem `json:"problems"`
}

var implicitConflicts = [][2]string{
	{"memoryleakfix", "moreculling"},
}

type idIndex struct {
	ids      map[string]bool
	alias    map[string]string
	versions map[string]string
}

func buildIDIndex(mods []fsx.ModEntry) idIndex {
	idx := idIndex{ids: map[string]bool{}, alias: map[string]string{}, versions: map[string]string{}}
	put := func(id, file, version string) {
		if id == "" {
			return
		}
		idx.ids[id] = true
		if _, ok := idx.alias[id]; !ok {
			idx.alias[id] = file
		}
		if _, ok := idx.versions[id]; !ok {
			idx.versions[id] = version
		}
	}
	for _, m := range mods {
		put(m.ID, m.File, m.Version)
		for _, p := range m.Provides {
			put(p, m.File, m.Version)
		}
		for _, n := range m.Nested {
			put(n.ID, m.File, n.Version)
			for _, p := range n.Provides {
				put(p, m.File, n.Version)
			}
		}
	}
	return idx
}

// FindDuplicates reports ids declared by more than one jar.
func FindDuplicates(mods []fsx.ModEntry) []map[string]any {
	byID := map[string][]string{}
	order := []string{}
	for _, m := range mods {
		if _, seen := byID[m.ID]; !seen {
			order = append(order, m.ID)
		}
		byID[m.ID] = append(byID[m.ID], m.File)
	}
	out := []map[string]any{}
	for _, id := range order {
		files := byID[id]
		if len(files) > 1 {
			out = append(out, map[string]any{"id": id, "files": files})
		}
	}
	sort.Slice(out, func(i, j int) bool { return toStr(out[i]["id"]) < toStr(out[j]["id"]) })
	return out
}

type conflictRow struct {
	ID         string
	Breaks     string
	Reason     string
	Level      string
	When       string
	File       string
	VictimFile string
}

// FindConflicts is findConflicts: hard "breaks" plus the known fatal pairs.
// "conflicts" is an author warning and only reported at info level.
func FindConflicts(mods []fsx.ModEntry) []map[string]any {
	idx := buildIDIndex(mods)
	out := []conflictRow{}
	seen := map[string]bool{}
	add := func(a, b, reason, sev, when string) {
		key := a + "|" + b
		if b < a {
			key = b + "|" + a
		}
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, conflictRow{
			ID: a, Breaks: b, Reason: reason, Level: sev, When: when,
			File: idx.alias[a], VictimFile: idx.alias[b],
		})
	}
	collect := func(rules []fsx.Rule, sev, label string, m fsx.ModEntry) {
		for _, b := range rules {
			if b.ID == "" || b.ID == m.ID || !idx.ids[b.ID] {
				continue
			}
			if !VersionMatches(b.When, idx.versions[b.ID]) {
				continue
			}
			reason := label + " " + m.File
			if b.When != "" {
				reason += " (matches " + b.When + ")"
			}
			add(m.ID, b.ID, reason, sev, b.When)
		}
	}
	for _, m := range mods {
		collect(m.Breaks, "high", "declared by", m)
	}
	for _, m := range mods {
		collect(m.Conflicts, "info", "author warning in", m)
	}
	for _, pair := range implicitConflicts {
		if idx.ids[pair[0]] && idx.ids[pair[1]] {
			add(pair[0], pair[1], "known incompatibility", "high", "")
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	res := make([]map[string]any, 0, len(out))
	for _, c := range out {
		res = append(res, map[string]any{
			"id": c.ID, "breaks": c.Breaks, "reason": c.Reason, "level": c.Level,
			"when": c.When, "file": c.File, "victimFile": c.VictimFile,
		})
	}
	return res
}

// FindMissingDependencies reports required ids that no jar provides.
func FindMissingDependencies(mods []fsx.ModEntry) []map[string]any {
	idx := buildIDIndex(mods)
	out := []map[string]any{}
	for _, m := range mods {
		for _, d := range m.Depends {
			if d == "" || d == m.ID || idx.ids[d] {
				continue
			}
			out = append(out, map[string]any{"file": m.File, "id": m.ID, "requires": d})
		}
	}
	return out
}

// FindJavaMismatches reports jars whose Java predicate the runtime fails.
func FindJavaMismatches(mods []fsx.ModEntry, major int) []map[string]any {
	if major == 0 {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, m := range mods {
		if m.Java == "" {
			continue
		}
		if !JavaSatisfies(m.Java, major) {
			out = append(out, map[string]any{"file": m.File, "id": m.ID, "requires": m.Java})
		}
	}
	return out
}

// FindGameMismatches reports jars pinned to a different Minecraft version.
func FindGameMismatches(mods []fsx.ModEntry, mcVersion string) []map[string]any {
	if mcVersion == "" {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, m := range mods {
		req := requiredVersion(m, "minecraft")
		if req == "" || req == "*" {
			continue
		}
		if !VersionMatches(req, mcVersion) {
			out = append(out, map[string]any{"file": m.File, "id": m.ID, "requires": req})
		}
	}
	return out
}

var loaderGroups = map[string][]string{
	"fabric":   {"fabric", "quilt"},
	"quilt":    {"fabric", "quilt"},
	"forge":    {"forge", "neoforge"},
	"neoforge": {"forge", "neoforge"},
	"vanilla":  {},
}

// FindLoaderMismatches reports a Forge jar in a Fabric instance and the reverse.
func FindLoaderMismatches(mods []fsx.ModEntry, loader string) []map[string]any {
	ok, exists := loaderGroups[strings.ToLower(loader)]
	if !exists || len(ok) == 0 {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, m := range mods {
		got := strings.ToLower(m.Loader)
		if got == "" {
			continue
		}
		found := false
		for _, g := range ok {
			if g == got {
				found = true
				break
			}
		}
		if !found {
			out = append(out, map[string]any{"file": m.File, "id": m.ID, "requires": got})
		}
	}
	return out
}

// FindDependencyBounds reports installed deps that fall outside a jar's bound.
func FindDependencyBounds(mods []fsx.ModEntry) []map[string]any {
	idx := buildIDIndex(mods)
	out := []map[string]any{}
	for _, m := range mods {
		for key, pred := range requiredVersions(m) {
			if key == m.ID || isLoaderOrGameKey(key) || !idx.ids[key] {
				continue
			}
			have := idx.versions[key]
			if pred == "" || pred == "*" || !strings.ContainsAny(have, "0123456789") {
				continue
			}
			if !VersionMatches(pred, have) {
				out = append(out, map[string]any{
					"file": m.File, "id": m.ID, "requires": key + " " + pred,
					"victim": key, "has": have,
				})
			}
		}
	}
	return out
}

var loaderVersionKeys = map[string][]string{
	"fabric": {"fabricloader", "fabric-loader"},
	"quilt":  {"quilt_loader", "quilt-loader", "fabricloader"},
}

// FindLoaderVersionMismatches reports a jar that needs a newer loader.
func FindLoaderVersionMismatches(mods []fsx.ModEntry, loader, loaderVersion string) []map[string]any {
	keys, ok := loaderVersionKeys[strings.ToLower(loader)]
	if !ok || !strings.ContainsAny(loaderVersion, "0123456789") {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, m := range mods {
		reqs := requiredVersions(m)
		for _, k := range keys {
			pred := reqs[k]
			if pred == "" || pred == "*" {
				continue
			}
			if !VersionMatches(pred, loaderVersion) {
				out = append(out, map[string]any{"file": m.File, "id": m.ID, "requires": pred})
			}
			break
		}
	}
	return out
}

// requiredVersions decodes the per-key version bounds a jar declares.
func requiredVersions(m fsx.ModEntry) map[string]string {
	out := map[string]string{}
	if len(m.RequiredVersions) == 0 {
		return out
	}
	var raw map[string]any
	if json.Unmarshal(m.RequiredVersions, &raw) != nil {
		return out
	}
	for k, v := range raw {
		switch x := v.(type) {
		case string:
			out[k] = x
		default:
			out[k] = toStr(x)
		}
	}
	return out
}

func requiredVersion(m fsx.ModEntry, key string) string {
	return requiredVersions(m)[key]
}

func isLoaderOrGameKey(k string) bool {
	switch strings.ToLower(k) {
	case "minecraft", "fabricloader", "fabric-loader", "quilt_loader", "quilt-loader",
		"forge", "neoforge", "fabric", "quilt", "java":
		return true
	}
	return false
}

// ReportFromScan turns one jar scan into the verifier's report.
func ReportFromScan(scan fsx.ScanResult, javaMajor int) Report {
	problems := []Problem{}
	for _, d := range FindDuplicates(scan.Mods) {
		files := []string{}
		for _, f := range toList(d["files"]) {
			files = append(files, toStr(f))
		}
		problems = append(problems, Problem{
			// Duplicates are a warning, not a launch block: the loader
			// arbitrates same-id jars at runtime (and library mods ship
			// nested copies by design), while a missing dependency or a
			// conflict is fatal before the game even starts. Install paths
			// dedupe eagerly so new duplicates should not appear at all.
			Kind: "duplicate", ID: toStr(d["id"]), Files: files, Level: "medium",
			Text: `Two jars provide mod "` + toStr(d["id"]) + `": ` + strings.Join(files, ", "),
		})
	}
	for _, c := range FindConflicts(scan.Mods) {
		files := []string{}
		if f := toStr(c["file"]); f != "" {
			files = append(files, f)
		}
		if f := toStr(c["victimFile"]); f != "" {
			files = append(files, f)
		}
		level := "info"
		if toStr(c["level"]) == "high" {
			level = "high"
		}
		problems = append(problems, Problem{
			Kind: "conflict", ID: toStr(c["id"]), Breaks: toStr(c["breaks"]),
			Files: files, Level: level,
			Text: `"` + toStr(c["id"]) + `" vs "` + toStr(c["breaks"]) + `" — ` + toStr(c["reason"]),
		})
	}
	for _, m := range FindMissingDependencies(scan.Mods) {
		problems = append(problems, Problem{
			Kind: "missing-dependency", ID: toStr(m["id"]), Requires: toStr(m["requires"]),
			Files: []string{toStr(m["file"])}, Level: "high",
			Text: toStr(m["file"]) + ` requires "` + toStr(m["requires"]) + `", which is not installed`,
		})
	}
	for _, u := range scan.Unreadable {
		problems = append(problems, Problem{
			Kind: "corrupt", Files: []string{u}, Level: "high",
			Text: u + " is not a readable jar — the download is incomplete or corrupted",
		})
	}
	for _, j := range FindJavaMismatches(scan.Mods, javaMajor) {
		problems = append(problems, Problem{
			Kind: "java", ID: toStr(j["id"]), Files: []string{toStr(j["file"])}, Level: "medium",
			Text: toStr(j["file"]) + " needs Java " + toStr(j["requires"]) + " but this instance runs Java " + strconv.Itoa(javaMajor),
		})
	}
	ok := true
	for _, p := range problems {
		if p.Level == "high" {
			ok = false
			break
		}
	}
	metadataless := scan.MetadataLess
	if metadataless == nil {
		metadataless = []string{}
	}
	return Report{OK: ok, JarCount: len(scan.Mods), Metadataless: metadataless, Problems: problems}
}

// ModsFingerprint hashes name|size|mtime of every jar in mods/: any real change
// produces a new key, so a cached report can never go stale.
func ModsFingerprint(minecraftDir string) string {
	dir := filepath.Join(minecraftDir, "mods")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "empty"
	}
	names := []string{}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".jar") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha1.New()
	for _, name := range names {
		size := int64(-1)
		mtime := int64(-1)
		if st, err := os.Stat(filepath.Join(dir, name)); err == nil {
			size = st.Size()
			mtime = st.ModTime().UnixMilli()
		}
		h.Write([]byte(name + "|" + strconv.FormatInt(size, 10) + "|" + strconv.FormatInt(mtime, 10) + ";"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

/* ------------------------------ verify cache ------------------------------ */

var (
	verifyMu       sync.Mutex
	verifyCache    = map[string]verifyEntry{}
	verifyInflight = map[string]*sync.WaitGroup{}
)

type verifyEntry struct {
	at     time.Time
	report Report
}

type verifyCacheDoc struct {
	Schema int    `json:"schema"`
	Key    string `json:"key"`
	At     int64  `json:"at"`
	Report Report `json:"report"`
}

func readVerifyCache(minecraftDir, key string) *Report {
	raw, err := os.ReadFile(filepath.Join(minecraftDir, VerifyCacheFile))
	if err != nil {
		return nil
	}
	var doc verifyCacheDoc
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	if doc.Schema != VerifyCacheSchema || doc.Key != key || len(doc.Report.Problems) < 0 {
		return nil
	}
	return &doc.Report
}

func storeVerifyCache(minecraftDir, key string, report Report) {
	file := filepath.Join(minecraftDir, VerifyCacheFile)
	tmp := file + ".tmp"
	payload, err := json.Marshal(verifyCacheDoc{Schema: VerifyCacheSchema, Key: key, At: time.Now().UnixMilli(), Report: report})
	if err != nil {
		return
	}
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, file); err != nil {
		os.Remove(tmp)
	}
}

func rememberVerify(key string, report Report) Report {
	verifyMu.Lock()
	defer verifyMu.Unlock()
	verifyCache[key] = verifyEntry{at: time.Now(), report: report}
	if len(verifyCache) > 12 {
		var oldestKey string
		var oldest time.Time
		for k, v := range verifyCache {
			if oldestKey == "" || v.at.Before(oldest) {
				oldestKey, oldest = k, v.at
			}
		}
		if oldestKey != "" {
			delete(verifyCache, oldestKey)
		}
	}
	return report
}

// VerifyUncached reads the mods folder fresh and reports every reason this
// instance might not start.
func VerifyUncached(minecraftDir string, javaMajor int) Report {
	scan := fsx.ScanMods(filepath.Join(minecraftDir, "mods"))
	attachNested(minecraftDir, &scan)
	return ReportFromScan(scan, javaMajor)
}

// attachNested fills in jar-in-jar identities for entries that bundle nested
// jars (Fabric API's module jars are the famous case: dozens of mods depend
// on fabric-resource-loader-v0 & friends, which exist ONLY as nested jars
// inside fabric-api.jar). ScanMods leaves Nested empty for speed, so without
// this pass every module dependency reads as "not installed". Lazy: nested
// jars are opened only when a dependency actually looks missing without
// them, so packs whose deps are all top-level never pay for the extra pass.
func attachNested(minecraftDir string, scan *fsx.ScanResult) {
	anyNested := false
	for _, m := range scan.Mods {
		if m.NestedCount > 0 {
			anyNested = true
			break
		}
	}
	if !anyNested {
		return
	}
	idx := buildIDIndex(scan.Mods)
	missing := false
	for _, m := range scan.Mods {
		for _, d := range m.Depends {
			if d != "" && d != m.ID && !idx.ids[d] {
				missing = true
				break
			}
		}
		if missing {
			break
		}
	}
	if !missing {
		return
	}
	files := []string{}
	for _, m := range scan.Mods {
		if m.NestedCount > 0 {
			files = append(files, m.File)
		}
	}
	nested := fsx.ScanNested(filepath.Join(minecraftDir, "mods"), files)
	for i := range scan.Mods {
		if list, ok := nested[scan.Mods[i].File]; ok {
			scan.Mods[i].Nested = list
		}
	}
}

// Verify is the cached answer the launch gate uses: 15 s of memory, then the
// per-instance disk cache keyed by the mods fingerprint.
// verifyCacheVersion busts every cached report (memory + disk) whenever the
// verifier's rules change — a fingerprint-only key happily serves a report
// computed by older, wronger logic until a jar file happens to change.
const verifyCacheVersion = "v2:"

func Verify(minecraftDir string, javaMajor int) Report {
	key := verifyCacheVersion + ModsFingerprint(minecraftDir) + "|" + strconv.Itoa(javaMajor)
	verifyMu.Lock()
	if hit, ok := verifyCache[key]; ok && time.Since(hit.at) < VerifyTTL {
		verifyMu.Unlock()
		return hit.report
	}
	verifyMu.Unlock()
	if disk := readVerifyCache(minecraftDir, key); disk != nil {
		return rememberVerify(key, *disk)
	}
	report := rememberVerify(key, VerifyUncached(minecraftDir, javaMajor))
	storeVerifyCache(minecraftDir, key, report)
	return report
}

// VerifyWithScan is the async path's equivalent: a caller that already scanned
// the folder hands its scan in instead of paying for a second pass.
func VerifyWithScan(minecraftDir string, javaMajor int, scan fsx.ScanResult) Report {
	key := verifyCacheVersion + ModsFingerprint(minecraftDir) + "|" + strconv.Itoa(javaMajor)
	verifyMu.Lock()
	if hit, ok := verifyCache[key]; ok && time.Since(hit.at) < VerifyTTL {
		verifyMu.Unlock()
		return hit.report
	}
	verifyMu.Unlock()
	if disk := readVerifyCache(minecraftDir, key); disk != nil {
		return rememberVerify(key, *disk)
	}
	attachNested(minecraftDir, &scan)
	report := rememberVerify(key, ReportFromScan(scan, javaMajor))
	storeVerifyCache(minecraftDir, key, report)
	return report
}

/* ------------------------------- primitives ------------------------------- */

// BackupThenReplace copies the current file into .ws-backup, then moves the
// temporary download into place and records both in the manifest.
func BackupThenReplace(modsDir, sourceTmp, finalName string, manifest *Manifest, label string) (string, error) {
	dest := filepath.Join(modsDir, finalName)
	backupDir := filepath.Join(modsDir, BackupDir)
	backupName := ""
	if _, err := os.Stat(dest); err == nil {
		if err := os.MkdirAll(backupDir, 0o755); err != nil {
			return "", err
		}
		backupName = finalName + "." + strconv.FormatInt(time.Now().UnixMilli(), 36) + ".bak"
		if err := copyFile(dest, filepath.Join(backupDir, backupName)); err != nil {
			return "", err
		}
		manifest.Backups[finalName] = backupName
	}
	os.Remove(dest)
	if err := os.Rename(sourceTmp, dest); err != nil {
		return "", err
	}
	manifest.Backups["#"+finalName] = label
	return dest, nil
}

// RemoveFileQuiet deletes a path and ignores every failure.
func RemoveFileQuiet(p string) { _ = os.Remove(p) }
