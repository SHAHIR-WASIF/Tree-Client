// Package mc is the Minecraft side of the launcher: version metadata
// resolution (with inheritsFrom merging), library rule evaluation, the JVM and
// game argument mapping, natives extraction, and the spawn/log/status loop.
package mc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"treeclient/internal/util"
)

// OS is the Mojang platform token for this build.
func OS() string {
	switch runtime.GOOS {
	case "windows":
		return "windows"
	case "darwin":
		return "osx"
	}
	return "linux"
}

// Arch is the Mojang arch token (process.arch in the JS build).
func Arch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "arm64":
		return "arm64"
	case "386":
		return "ia32"
	}
	return runtime.GOARCH
}

// PathSep is the classpath separator.
func PathSep() string { return string(os.PathListSeparator) }

// Rule is one entry in a library's or argument's rules array.
type Rule struct {
	Action   string `json:"action"`
	OS       *RuleOS `json:"os,omitempty"`
	Features map[string]bool `json:"features,omitempty"`
}

// RuleOS is the os predicate inside a rule.
type RuleOS struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
	Arch    string `json:"arch,omitempty"`
}

// RulesAllow evaluates a Mojang rules array. No rules means allowed. The
// os.version predicate is treated as satisfied: every supported client is
// Windows 10/11, where the only shipped patterns (`^10\.`) match.
func RulesAllow(rules []Rule) bool {
	if len(rules) == 0 {
		return true
	}
	allowed := false
	for _, rule := range rules {
		match := true
		if rule.OS != nil {
			if rule.OS.Name != "" && rule.OS.Name != OS() {
				match = false
			}
			if match && rule.OS.Arch != "" && rule.OS.Arch != Arch() {
				match = false
			}
		}
		// features are never present in a launcher-driven launch
		if len(rule.Features) > 0 {
			match = false
		}
		if match {
			allowed = rule.Action == "allow"
		}
	}
	return allowed
}

// AssetIndex is the asset manifest pointer.
type AssetIndex struct {
	ID string `json:"id"`
}

// JavaVersion is the runtime hint Mojang records.
type JavaVersion struct {
	MajorVersion int `json:"majorVersion"`
}

// ArgEntry is a string or a {rules, value} object in arguments.game/jvm.
type ArgEntry struct {
	Rules []Rule `json:"rules,omitempty"`
	Value any    `json:"value,omitempty"`
}

// UnmarshalJSON accepts both Mojang shapes: a bare string ("--username",
// "-Xss1M") or a {"rules":[...],"value":...} object. Without this every
// version document fails to decode — the first game argument is a plain
// string in vanilla metadata — and ReadJSON reports it as a missing file.
func (a *ArgEntry) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		a.Rules = nil
		a.Value = s
		return nil
	}
	type alias ArgEntry
	var obj alias
	if err := json.Unmarshal(b, &obj); err != nil {
		return err
	}
	*a = ArgEntry(obj)
	return nil
}

// MarshalJSON writes a bare string back out when the entry carries no rules,
// so a resolved document round-trips the way Mojang wrote it.
func (a ArgEntry) MarshalJSON() ([]byte, error) {
	if len(a.Rules) == 0 {
		if s, ok := a.Value.(string); ok {
			return json.Marshal(s)
		}
	}
	type alias ArgEntry
	return json.Marshal(alias(a))
}

// Arguments holds the two argument lists.
type Arguments struct {
	Game []ArgEntry `json:"game"`
	JVM  []ArgEntry `json:"jvm"`
}

// Artifact is one downloadable library file.
type Artifact struct {
	Path string `json:"path"`
	URL  string `json:"url"`
}

// Library is one metadata library entry, modern or legacy shaped.
type Library struct {
	Name       string              `json:"name"`
	Downloads  *LibraryDownloads   `json:"downloads,omitempty"`
	Natives    map[string]string   `json:"natives,omitempty"`
	Classifiers map[string]string  `json:"classifiers,omitempty"`
	Rules      []Rule              `json:"rules,omitempty"`
}

// LibraryDownloads is the downloads block.
type LibraryDownloads struct {
	Artifact    *Artifact           `json:"artifact,omitempty"`
	Classifiers map[string]*Artifact `json:"classifiers,omitempty"`
}

// VersionJSON is the raw metadata document.
type VersionJSON struct {
	ID                 string           `json:"id"`
	Type               string           `json:"type"`
	MainClass          string           `json:"mainClass"`
	InheritsFrom       string           `json:"inheritsFrom"`
	Jar                string           `json:"jar"`
	MinecraftArguments string           `json:"minecraftArguments"`
	AssetIndex         *AssetIndex      `json:"assetIndex"`
	JavaVersion        *JavaVersion     `json:"javaVersion"`
	Libraries          []Library        `json:"libraries"`
	Arguments          *Arguments       `json:"arguments"`

	// filled during resolution
	Folder        string `json:"-"`
	SourceVersion string `json:"-"`
}

// Resolved is a flattened version with its parent chain merged in.
type Resolved struct {
	VersionJSON
}

// VersionPath is <mcDir>/versions/<id>/<id>.json.
func VersionPath(mcDir, id string) string {
	return filepath.Join(mcDir, "versions", id, id+".json")
}

// ResolveVersion loads metadata and merges inheritsFrom parents, mirroring
// launcher.resolveVersion (parent libraries first, parent args first).
func ResolveVersion(mcDir, versionID string) (*Resolved, error) {
	return resolve(mcDir, versionID, map[string]bool{})
}

func resolve(mcDir, versionID string, seen map[string]bool) (*Resolved, error) {
	if seen[versionID] {
		return nil, &resolveError{"inheritance loop at " + versionID}
	}
	seen[versionID] = true

	path := VersionPath(mcDir, versionID)
	data, derr := loadVersionDoc(path)
	if derr != nil {
		if os.IsNotExist(derr) {
			return nil, &resolveError{`no version metadata for "` + versionID + `" (expected ` + path + ")"}
		}
		return nil, &resolveError{`version metadata for "` + versionID + `" at ` + path + " could not be read: " + derr.Error()}
	}

	out := &Resolved{VersionJSON: data}
	if out.Libraries == nil {
		out.Libraries = []Library{}
	}
	if out.Arguments == nil {
		out.Arguments = &Arguments{}
	}
	out.Folder = versionID
	out.SourceVersion = versionID

	if data.InheritsFrom != "" && data.InheritsFrom != versionID {
		parent, err := resolve(mcDir, data.InheritsFrom, seen)
		if err != nil {
			return nil, err
		}
		merged := &Resolved{VersionJSON: out.VersionJSON}
		merged.Libraries = append(append([]Library{}, parent.Libraries...), out.Libraries...)
		merged.Arguments = &Arguments{
			Game: append(append([]ArgEntry{}, parent.Arguments.Game...), out.Arguments.Game...),
			JVM:  append(append([]ArgEntry{}, parent.Arguments.JVM...), out.Arguments.JVM...),
		}
		if out.AssetIndex == nil {
			merged.AssetIndex = parent.AssetIndex
		}
		if out.JavaVersion == nil {
			merged.JavaVersion = parent.JavaVersion
		}
		if out.Jar == "" {
			merged.Jar = parent.Jar
			if merged.Jar == "" {
				merged.Jar = parent.Folder
			}
		}
		if out.MainClass == "" {
			merged.MainClass = parent.MainClass
		}
		if out.Type == "" {
			merged.Type = parent.Type
		}
		merged.InheritsFrom = parent.SourceVersion
		return merged, nil
	}
	return out, nil
}

type resolveError struct{ msg string }

func (e *resolveError) Error() string { return e.msg }

// Parsed version documents are cached by (path, mtime, size): every Play
// press re-resolves the same one or two JSON files, and re-reading +
// re-decoding them from a cold disk was measurable preflight cost. A file
// whose mtime or size moved is re-read, so reinstalls and loader switches
// never serve stale metadata.
var versionDocMu sync.Mutex
var versionDocCache = map[string]versionDocEntry{}

type versionDocEntry struct {
	mtime time.Time
	size  int64
	doc   VersionJSON
}

func loadVersionDoc(path string) (VersionJSON, error) {
	info, err := os.Stat(path)
	if err != nil {
		return VersionJSON{}, err
	}
	versionDocMu.Lock()
	if hit, ok := versionDocCache[path]; ok && hit.size == info.Size() && hit.mtime.Equal(info.ModTime()) {
		doc := hit.doc
		versionDocMu.Unlock()
		return doc, nil
	}
	versionDocMu.Unlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return VersionJSON{}, err
	}
	var doc VersionJSON
	if uerr := json.Unmarshal(raw, &doc); uerr != nil {
		return VersionJSON{}, uerr
	}
	versionDocMu.Lock()
	versionDocCache[path] = versionDocEntry{mtime: info.ModTime(), size: info.Size(), doc: doc}
	versionDocMu.Unlock()
	return doc, nil
}

// LibraryArtifactPath resolves a library (or one classifier) onto disk.
// A classifier of "" means the main artifact.
func LibraryArtifactPath(mcDir string, lib Library, classifier string) string {
	archSuffix := "32"
	if Arch() == "x64" || Arch() == "arm64" {
		archSuffix = "64"
	}
	if classifier != "" {
		key := strings.ReplaceAll(classifier, "${arch}", archSuffix)
		// downloads.classifiers first (modern metadata)
		if lib.Downloads != nil && lib.Downloads.Classifiers != nil {
			if a, ok := lib.Downloads.Classifiers[key]; ok && a != nil && a.Path != "" {
				return filepath.Join(mcDir, "libraries", filepath.FromSlash(strings.ReplaceAll(a.Path, "${arch}", archSuffix)))
			}
		}
		// legacy top-level classifiers map name -> file name
		if lib.Classifiers != nil {
			if file, ok := lib.Classifiers[key]; ok && file != "" {
				parts := strings.Split(lib.Name, ":")
				if len(parts) < 2 {
					return ""
				}
				group := strings.Split(parts[0], ".")
				artifact := parts[1]
				version := ""
				if len(parts) > 2 {
					version = parts[2]
				}
				full := artifact + "-" + version + "-" + file
				segs := append([]string{mcDir, "libraries"}, group...)
				segs = append(segs, artifact, version, full)
				return filepath.Join(segs...)
			}
		}
		return ""
	}
	if lib.Downloads != nil && lib.Downloads.Artifact != nil && lib.Downloads.Artifact.Path != "" {
		return filepath.Join(mcDir, "libraries", filepath.FromSlash(lib.Downloads.Artifact.Path))
	}
	parts := strings.Split(lib.Name, ":")
	if len(parts) < 3 {
		return ""
	}
	group := strings.Split(parts[0], ".")
	artifact := parts[1]
	version := parts[2]
	classifierPart := ""
	if len(parts) > 3 {
		classifierPart = parts[3]
	}
	file := artifact + "-" + version
	if classifierPart != "" {
		file += "-" + classifierPart
	}
	file += ".jar"
	segs := append([]string{mcDir, "libraries"}, group...)
	segs = append(segs, artifact, version, file)
	return filepath.Join(segs...)
}

// Libraries is the classpath/natives/missing split.
type Libraries struct {
	CP        []string `json:"cp"`
	NativeJars []string `json:"nativeJars"`
	Missing   []string `json:"missing"`
}

// CollectLibraries walks the library list, applying rules, natives and
// classifier resolution. A main jar is only required when the metadata declares
// one or the entry is a bare coordinate — the false-miss rule that used to make
// every old version fail preflight.
func CollectLibraries(mcDir string, v *Resolved) Libraries {
	cp := make([]string, 0, len(v.Libraries))
	nativeJars := make([]string, 0, 4)
	missing := make([]string, 0)
	osSuffix := "natives-" + OS()

	for _, lib := range v.Libraries {
		if !RulesAllow(lib.Rules) {
			continue
		}
		if lib.Natives != nil {
			if suffix, ok := lib.Natives[OS()]; ok && suffix != "" {
				p := LibraryArtifactPath(mcDir, lib, suffix)
				if p != "" {
					if util.FileExists(p) {
						nativeJars = append(nativeJars, p)
					} else {
						missing = append(missing, p)
					}
				}
			}
		}
		if lib.Classifiers != nil {
			for key := range lib.Classifiers {
				if !strings.HasPrefix(key, osSuffix) {
					continue
				}
				p := LibraryArtifactPath(mcDir, lib, key)
				if p == "" {
					continue
				}
				if util.FileExists(p) {
					nativeJars = append(nativeJars, p)
				} else {
					missing = append(missing, p)
				}
			}
		}
		main := LibraryArtifactPath(mcDir, lib, "")
		if main == "" {
			continue
		}
		// Modern metadata carries natives as their own library entries
		// ("org.lwjgl:lwjgl:3.3.3:natives-windows") instead of the legacy
		// natives/classifiers fields above. Those jars are extracted into the
		// natives directory, not put on the classpath where the game would
		// also trip over wrong-arch variants shipped in the same list.
		if isNativeLibrary(lib) {
			if util.FileExists(main) {
				nativeJars = append(nativeJars, main)
			} else {
				missing = append(missing, main)
			}
			continue
		}
		declaresMain := lib.Downloads != nil && lib.Downloads.Artifact != nil && lib.Downloads.Artifact.Path != ""
		coordinateOnly := lib.Downloads == nil
		if declaresMain || coordinateOnly {
			if util.FileExists(main) {
				cp = append(cp, main)
			} else {
				missing = append(missing, main)
			}
		}
	}
	return Libraries{CP: dedupe(cp), NativeJars: dedupe(nativeJars), Missing: dedupe(missing)}
}

// isNativeLibrary reports whether a library entry is a modern natives jar for
// this OS/arch. Mojang's rules for these entries carry no arch predicate —
// natives-windows, natives-windows-arm64 and natives-windows-x86 all allow
// windows — so the arch pick happens here: arm64 takes the -arm64 jar, ia32
// the -x86 jar, everything else the plain natives-<os> jar.
func isNativeLibrary(lib Library) bool {
	parts := strings.Split(lib.Name, ":")
	if len(parts) < 4 {
		return false
	}
	base := "natives-" + OS()
	switch Arch() {
	case "arm64":
		return parts[3] == base+"-arm64"
	case "ia32":
		return parts[3] == base+"-x86"
	default:
		return parts[3] == base
	}
}

func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

// GameJarPath is <mcDir>/versions/<jar|folder>/<same>.jar.
func GameJarPath(mcDir string, v *Resolved) string {
	folder := v.Jar
	if folder == "" {
		folder = v.Folder
	}
	if folder == "" {
		folder = v.SourceVersion
	}
	return filepath.Join(mcDir, "versions", folder, folder+".jar")
}

// TokenizeArgs splits a command string honouring single and double quotes.
func TokenizeArgs(s string) []string {
	out := make([]string, 0, 8)
	var cur strings.Builder
	var quote rune
	inToken := false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			inToken = true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if inToken {
				out = append(out, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if inToken {
		out = append(out, cur.String())
	}
	return out
}

// ExpandEntryList flattens an arguments array into plain strings.
func ExpandEntryList(list []ArgEntry) []string {
	out := make([]string, 0, len(list))
	for _, item := range list {
		if !RulesAllow(item.Rules) {
			continue
		}
		switch v := item.Value.(type) {
		case string:
			out = append(out, v)
		case []any:
			for _, e := range v {
				if s, ok := e.(string); ok {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

// Substitute replaces ${key} tokens with ctx values; unknown keys become "".
func Substitute(s string, ctx map[string]string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '{' {
			end := strings.IndexByte(s[i+2:], '}')
			if end >= 0 {
				key := s[i+2 : i+2+end]
				b.WriteString(ctx[key])
				i = i + 2 + end + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// Settings is the launch request the renderer sends.
type Settings struct {
	McDir        string
	VersionID    string
	GameDirectory string
	Username     string
	UUID         string
	Token        string
	UserType     string
	ClientID     string
	MemMB        int
	ExtraJVM     string
	JavaPath     string
	Width        int
	Height       int
	InstanceID   string
}

// Command is a fully mapped launch.
type Command struct {
	Java    string   `json:"java"`
	Args    []string `json:"args"`
	Cwd     string   `json:"cwd"`
	NativesDir string `json:"nativesDir"`
	NativeJars []string `json:"nativeJars"`
	Warnings []string `json:"warnings"`
	JarFile string   `json:"jarFile"`
	MainClass string `json:"mainClass"`
	Errors  []string `json:"errors"`
}

// BuildCommand maps version metadata onto a concrete java invocation.
func BuildCommand(s Settings) *Command {
	v, err := ResolveVersion(s.McDir, s.VersionID)
	if err != nil {
		return &Command{Errors: []string{err.Error()}}
	}
	jarFile := GameJarPath(s.McDir, v)
	libs := CollectLibraries(s.McDir, v)

	errorsOut := make([]string, 0, 2)
	if !util.FileExists(jarFile) {
		errorsOut = append(errorsOut, "Game JAR file is missing: "+jarFile)
	}
	if v.MainClass == "" {
		errorsOut = append(errorsOut, `no mainClass found for "`+s.VersionID+`"`)
	}
	if len(errorsOut) > 0 {
		return &Command{Errors: errorsOut}
	}

	gameDir := s.GameDirectory
	if gameDir == "" {
		gameDir = s.McDir
	}
	nativesDir := filepath.Join(s.McDir, "versions", s.VersionID, "natives")
	classpath := strings.Join(append([]string{jarFile}, libs.CP...), PathSep())

	jvmArgs := make([]string, 0, 16)
	if len(v.Arguments.JVM) > 0 {
		jvmArgs = append(jvmArgs, ExpandEntryList(v.Arguments.JVM)...)
	} else {
		jvmArgs = append(jvmArgs, "-Xss1M", "-Djava.library.path=${natives_directory}", "-cp", "${classpath}")
	}

	var gameArgs []string
	if len(v.Arguments.Game) > 0 {
		gameArgs = ExpandEntryList(v.Arguments.Game)
	} else if v.MinecraftArguments != "" {
		gameArgs = TokenizeArgs(v.MinecraftArguments)
	}

	uuid := s.UUID
	if uuid == "" {
		uuid = "00000000-0000-0000-0000-000000000000"
	}
	token := s.Token
	if token == "" {
		token = "0"
	}
	username := s.Username
	if username == "" {
		username = "Player"
	}
	userType := s.UserType
	if userType == "" {
		userType = "mojang"
	}
	clientID := s.ClientID
	if clientID == "" {
		clientID = "treeclient"
	}
	versionType := v.Type
	if versionType == "" {
		versionType = "release"
	}
	versionName := v.ID
	if versionName == "" {
		versionName = s.VersionID
	}
	assetIndex := "legacy"
	if v.AssetIndex != nil && v.AssetIndex.ID != "" {
		assetIndex = v.AssetIndex.ID
	}
	width := s.Width
	if width == 0 {
		width = 1280
	}
	height := s.Height
	if height == 0 {
		height = 720
	}

	ctx := map[string]string{
		"auth_player_name":    username,
		"version_name":        versionName,
		"game_directory":      gameDir,
		"assets_root":         filepath.Join(s.McDir, "assets"),
		"assets_index_name":   assetIndex,
		"auth_uuid":           uuid,
		"auth_access_token":   token,
		"auth_xuid":           "0",
		"user_type":           userType,
		"version_type":        versionType,
		"user_properties":     "{}",
		"clientid":            clientID,
		"resolution_width":    itoa(width),
		"resolution_height":   itoa(height),
		"natives_directory":   nativesDir,
		"classpath":           classpath,
		"classpath_separator": PathSep(),
		"launcher_name":       "Tree Client",
		"launcher_version":    "3.0.0",
	}

	mappedJVM := make([]string, 0, len(jvmArgs))
	for _, a := range jvmArgs {
		mappedJVM = append(mappedJVM, Substitute(a, ctx))
	}
	mappedGame := make([]string, 0, len(gameArgs))
	for _, a := range gameArgs {
		mappedGame = append(mappedGame, Substitute(a, ctx))
	}

	all := make([]string, 0, len(mappedJVM)+len(mappedGame)+8)
	all = append(all, TokenizeArgs(s.ExtraJVM)...)
	if s.MemMB > 0 {
		all = append(all, "-Xmx"+itoa(s.MemMB)+"M")
	}
	all = append(all, mappedJVM...)
	all = append(all, v.MainClass)
	all = append(all, mappedGame...)

	return &Command{
		Java:       s.JavaPath,
		Args:       all,
		Cwd:        gameDir,
		NativesDir: nativesDir,
		NativeJars: libs.NativeJars,
		Warnings:   libs.Missing,
		JarFile:    jarFile,
		MainClass:  v.MainClass,
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
