package fsx

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// nowMs is the millisecond clock the scan result reports elapsed time with.
func nowMs() int64 { return time.Now().UnixMilli() }

// ZipEntry mirrors ZipOps.Entry.
type ZipEntry struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	Compressed int64  `json:"compressed"`
}

// ZipList lists a jar/zip central directory. nil means "not a zip" (the caller
// falls back), never an error the UI has to explain.
func ZipList(zipPath string) []ZipEntry {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil
	}
	defer zr.Close()
	out := make([]ZipEntry, 0, len(zr.File))
	for _, f := range zr.File {
		out = append(out, ZipEntry{
			Name:       f.Name,
			Size:       int64(f.UncompressedSize64),
			Compressed: int64(f.CompressedSize64),
		})
	}
	return out
}

// ZipReadEntry reads one entry, refusing anything above maxBytes. A cap keeps a
// hostile 2 GB "fabric.mod.json" from being decompressed into RAM.
func ZipReadEntry(zipPath, entryName string, maxBytes int64) []byte {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != entryName {
			continue
		}
		if int64(f.UncompressedSize64) > maxBytes {
			return nil
		}
		rc, err := f.Open()
		if err != nil {
			return nil
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, maxBytes))
		if err != nil {
			return nil
		}
		return b
	}
	return nil
}

// ExtractZip unpacks zipPath into dest, skipping META-INF the way the vanilla
// launcher does, and refuses any entry that would escape dest (zip-slip).
// Returns the number of files written.
func ExtractZip(zipPath, dest string) (int, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, err
	}
	defer zr.Close()

	root, err := filepath.Abs(dest)
	if err != nil {
		return 0, err
	}
	rootWithSep := root + string(os.PathSeparator)
	written := 0

	for _, f := range zr.File {
		name := f.Name
		if name == "" || strings.HasSuffix(name, "/") {
			continue
		}
		if strings.HasPrefix(strings.ToUpper(name), "META-INF/") {
			continue
		}
		target := filepath.Join(root, filepath.FromSlash(name))
		abs, err := filepath.Abs(target)
		if err != nil {
			continue
		}
		if abs != root && !strings.HasPrefix(abs, rootWithSep) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		out, err := os.Create(abs)
		if err != nil {
			rc.Close()
			continue
		}
		if _, err := io.Copy(out, rc); err != nil {
			out.Close()
			rc.Close()
			continue
		}
		out.Close()
		rc.Close()
		written++
	}
	if written == 0 {
		return 0, fmt.Errorf("nothing extracted from %s", zipPath)
	}
	return written, nil
}

/* ------------------------------- mod metadata ------------------------------ */

const (
	maxJarBytes          = 400 << 20
	maxMetadataBytes     = 4 << 20
	maxNestedEntryBytes  = 60 << 20
	maxNestedEntries     = 200
)

var (
	reNestedJar     = regexp.MustCompile(`(?i)^META-INF/jars/.+\.jar$`)
	reLoaderKey     = regexp.MustCompile(`(?i)^(fabric|quilt)[-_]?(loader|api|base|config|crash)?$`)
	reQuiltedAPI    = regexp.MustCompile(`(?i)^quilted_fabric_api$`)
	reQSLKey        = regexp.MustCompile(`(?i)^qsl(-.+)?$`)
	reTomlModID     = regexp.MustCompile(`modId\s*=\s*"([^"]+)"`)
	reTomlVersion   = regexp.MustCompile(`version\s*=\s*"([^"]+)"`)
)

// Rule is a break/conflict entry.
type Rule struct {
	ID   string `json:"id"`
	When string `json:"when"`
}

// Nested is a jar bundled inside META-INF/jars/.
type Nested struct {
	ID       string   `json:"id"`
	Version  string   `json:"version"`
	File     string   `json:"file"`
	Provides []string `json:"provides,omitempty"`
}

// ModEntry is the identity a mod declares about itself. Field names are the
// contract the dependency resolver upstairs reads.
type ModEntry struct {
	File             string          `json:"file"`
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Version          string          `json:"version"`
	Loader           string          `json:"loader"`
	Java             string          `json:"java"`
	Depends          []string        `json:"depends"`
	Breaks           []Rule          `json:"breaks"`
	Conflicts        []Rule          `json:"conflicts"`
	Provides         []string        `json:"provides"`
	RequiredVersions json.RawMessage `json:"requiredVersions"`
	Nested           []Nested        `json:"nested"`
	NestedCount      int             `json:"nestedCount"`
}

// ScanResult is the mods-folder answer.
type ScanResult struct {
	MS           int64      `json:"ms"`
	JarCount     int        `json:"jarCount"`
	Mods         []ModEntry `json:"mods"`
	Unreadable   []string   `json:"unreadable"`
	MetadataLess []string   `json:"metadataless"`
}

// ScanMods reads every jar in dir and reports what it declares. Order is
// stable (ordinal by filename) so the verify cache key never churns.
func ScanMods(dir string) ScanResult {
	start := nowMs()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ScanResult{Mods: []ModEntry{}, Unreadable: []string{}, MetadataLess: []string{}}
	}
	jars := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".jar") {
			continue
		}
		jars = append(jars, filepath.Join(dir, name))
	}
	sort.Slice(jars, func(i, j int) bool {
		return strings.ToLower(jars[i]) < strings.ToLower(jars[j])
	})

	mods := make([]ModEntry, 0, len(jars))
	unreadable := make([]string, 0)
	metadataless := make([]string, 0)
	var mu sync.Mutex
	workers := dop(16)
	var wg sync.WaitGroup
	var next int64

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := int(next)
				next++
				mu.Unlock()
				if i >= len(jars) {
					return
				}
				full := jars[i]
				name := filepath.Base(full)
				info, err := os.Stat(full)
				if err != nil || info.Size() > maxJarBytes {
					return
				}
				mod, entryCount, readable := inspectJar(full, name)
				mu.Lock()
				switch {
				case !readable:
					unreadable = append(unreadable, name)
				case mod != nil:
					mods = append(mods, *mod)
				case entryCount == 0:
					unreadable = append(unreadable, name)
				default:
					metadataless = append(metadataless, name)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	sort.Slice(mods, func(i, j int) bool { return mods[i].File < mods[j].File })
	sort.Strings(unreadable)
	sort.Strings(metadataless)

	return ScanResult{
		MS:           nowMs() - start,
		JarCount:     len(mods),
		Mods:         mods,
		Unreadable:   unreadable,
		MetadataLess: metadataless,
	}
}

// ScanModsFile is the single-jar equivalent of ScanMods: the identity one jar
// declares about itself, or nil when it cannot be read. Used wherever a file is
// re-checked straight from disk before it is deleted or replaced.
func ScanModsFile(full, name string) *ModEntry {
	mod, _, readable := inspectJar(full, name)
	if !readable {
		return nil
	}
	return mod
}

func inspectJar(full, name string) (*ModEntry, int, bool) {
	zr, err := zip.OpenReader(full)
	if err != nil {
		return nil, 0, false
	}
	defer zr.Close()
	count := len(zr.File)
	if count == 0 {
		return nil, 0, true
	}
	// zip.ReadCloser embeds zip.Reader; the metadata readers take the embedded
	// value so they work for both the file reader and an in-memory archive.
	r := &zr.Reader
	mod := fromFabric(r, name)
	if mod == nil {
		mod = fromQuilt(r, name)
	}
	if mod == nil {
		mod = fromForgeToml(r, name)
	}
	if mod == nil {
		mod = fromMcmodInfo(r, name)
	}
	if mod != nil {
		nested := 0
		for _, f := range zr.File {
			if reNestedJar.MatchString(f.Name) && int64(f.CompressedSize64) <= maxNestedEntryBytes {
				nested++
			}
		}
		mod.NestedCount = nested
	}
	return mod, count, true
}

func newMod(file, id, loader string) *ModEntry {
	return &ModEntry{
		File:             file,
		ID:               id,
		Loader:           loader,
		Depends:          []string{},
		Breaks:           []Rule{},
		Conflicts:        []Rule{},
		Provides:         []string{},
		RequiredVersions: json.RawMessage("{}"),
		Nested:           []Nested{},
	}
}

func readEntryBytes(zr *zip.Reader, name string) []byte {
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		if int64(f.UncompressedSize64) > maxMetadataBytes || int64(f.CompressedSize64) > maxMetadataBytes {
			return nil
		}
		rc, err := f.Open()
		if err != nil {
			return nil
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, maxMetadataBytes))
		if err != nil {
			return nil
		}
		return b
	}
	return nil
}

func readEntryJSON(zr *zip.Reader, name string) map[string]any {
	b := readEntryBytes(zr, name)
	if b == nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil
	}
	return m
}

// scalar mirrors the C# Scalar(): JSON numbers/booleans become their text form
// because real mods ship versions as numbers.
func scalar(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return trimFloat(t)
	case bool:
		if t {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, 0, len(t))
		for _, e := range t {
			parts = append(parts, scalar(e))
		}
		return strings.Join(parts, ",")
	case map[string]any:
		b, _ := json.Marshal(t)
		return string(b)
	}
	return ""
}

func trimFloat(f float64) string {
	if f == float64(int64(f)) {
		return fmt.Sprintf("%d", int64(f))
	}
	return fmt.Sprintf("%v", f)
}

func isLoaderOrGameKey(k string) bool {
	if k == "" {
		return false
	}
	switch k {
	case "java", "minecraft", "forge", "neoforge":
		return true
	}
	return reLoaderKey.MatchString(k) || reQuiltedAPI.MatchString(k) || reQSLKey.MatchString(k)
}

func fromFabric(zr *zip.Reader, file string) *ModEntry {
	root := readEntryJSON(zr, "fabric.mod.json")
	if root == nil {
		return nil
	}
	id := scalar(root["id"])
	if id == "" {
		return nil
	}
	mod := newMod(file, id, "fabric")

	if depends, ok := root["depends"].(map[string]any); ok {
		if raw, err := json.Marshal(depends); err == nil {
			mod.RequiredVersions = raw
		}
		for k, v := range depends {
			if isLoaderOrGameKey(k) {
				continue
			}
			mod.Depends = append(mod.Depends, k)
			_ = v
		}
		if jv, ok := depends["java"]; ok {
			mod.Java = scalar(jv)
		}
	}
	sort.Strings(mod.Depends)

	if breaks, ok := root["breaks"].(map[string]any); ok {
		keys := sortedKeys(breaks)
		for _, k := range keys {
			mod.Breaks = append(mod.Breaks, Rule{ID: k, When: scalar(breaks[k])})
		}
	}
	if conflicts, ok := root["conflicts"].(map[string]any); ok {
		keys := sortedKeys(conflicts)
		for _, k := range keys {
			mod.Conflicts = append(mod.Conflicts, Rule{ID: k, When: scalar(conflicts[k])})
		}
	}
	switch provides := root["provides"].(type) {
	case []any:
		for _, p := range provides {
			if s, ok := p.(string); ok && s != "" {
				mod.Provides = append(mod.Provides, s)
			} else if m, ok := p.(map[string]any); ok {
				if s := scalar(m["id"]); s != "" {
					mod.Provides = append(mod.Provides, s)
				}
			}
		}
	case string:
		if provides != "" {
			mod.Provides = append(mod.Provides, provides)
		}
	}

	metaName := ""
	if meta, ok := root["metadata"].(map[string]any); ok {
		metaName = scalar(meta["name"])
	}
	title := ""
	if t, ok := root["title"].(string); ok {
		title = t
	}
	switch {
	case metaName != "":
		mod.Name = metaName
	case title != "":
		mod.Name = title
	default:
		mod.Name = id
	}
	mod.Version = scalar(root["version"])
	return mod
}

func fromQuilt(zr *zip.Reader, file string) *ModEntry {
	root := readEntryJSON(zr, "quilt.mod.json")
	if root == nil {
		return nil
	}
	meta, ok := root["quilt_metadata"].(map[string]any)
	if !ok {
		meta, ok = root["metadata"].(map[string]any)
	}
	if !ok {
		return nil
	}
	id := scalar(meta["id"])
	if id == "" {
		return nil
	}
	mod := newMod(file, id, "quilt")

	entries, ok := meta["intermediate_entries"].(map[string]any)
	if !ok {
		entries, ok = meta["depends"].(map[string]any)
	}
	if ok {
		if raw, err := json.Marshal(entries); err == nil {
			mod.RequiredVersions = raw
		}
		for k := range entries {
			if isLoaderOrGameKey(k) {
				continue
			}
			mod.Depends = append(mod.Depends, k)
		}
		sort.Strings(mod.Depends)
	}
	if title, ok := meta["title"].(string); ok && title != "" {
		mod.Name = title
	} else {
		mod.Name = id
	}
	mod.Version = scalar(meta["version"])
	return mod
}

func fromForgeToml(zr *zip.Reader, file string) *ModEntry {
	b := readEntryBytes(zr, "META-INF/mods.toml")
	if b == nil {
		return nil
	}
	text := string(b)
	idm := reTomlModID.FindStringSubmatch(text)
	if idm == nil {
		return nil
	}
	vm := reTomlVersion.FindStringSubmatch(text)
	version := ""
	if vm != nil {
		version = vm[1]
	}
	mod := newMod(file, idm[1], "forge")
	mod.Name = idm[1]
	mod.Version = version
	return mod
}

func fromMcmodInfo(zr *zip.Reader, file string) *ModEntry {
	b := readEntryBytes(zr, "mcmod.info")
	if b == nil {
		return nil
	}
	var first map[string]any
	var arr []any
	if err := json.Unmarshal(b, &arr); err == nil {
		if len(arr) == 0 {
			return nil
		}
		m, ok := arr[0].(map[string]any)
		if !ok {
			return nil
		}
		first = m
	} else {
		var root map[string]any
		if err := json.Unmarshal(b, &root); err != nil {
			return nil
		}
		if list, ok := root["modList"].([]any); ok {
			if len(list) == 0 {
				return nil
			}
			m, ok := list[0].(map[string]any)
			if !ok {
				return nil
			}
			first = m
		} else {
			first = root
		}
	}
	if first == nil {
		return nil
	}
	id := scalar(first["modid"])
	if id == "" {
		return nil
	}
	mod := newMod(file, id, "forge")
	mod.Name = id
	mod.Version = scalar(first["version"])
	return mod
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// RemoveSameModID deletes every jar in dir (other than keepFile) whose mod
// id matches keepFile's own id — or that provides it — returning the removed
// filenames. Installers call this after landing a newer build so an updated
// mod never sits beside its previous copy as a duplicate.
func RemoveSameModID(dir, keepFile string) []string {
	if dir == "" || keepFile == "" {
		return nil
	}
	entry := ScanModsFile(filepath.Join(dir, keepFile), keepFile)
	if entry == nil || entry.ID == "" {
		return nil
	}
	removed := []string{}
	for _, m := range ScanMods(dir).Mods {
		if m.File == keepFile {
			continue
		}
		dup := m.ID == entry.ID
		if !dup {
			for _, p := range m.Provides {
				if p == entry.ID {
					dup = true
					break
				}
			}
		}
		if dup && os.Remove(filepath.Join(dir, m.File)) == nil {
			removed = append(removed, m.File)
		}
	}
	return removed
}

// ScanNested opens only the jars the caller flagged and reports the ids their
// META-INF/jars/*.jar entries declare. Fabric API and friends ship their modules
// this way, so a mod asking for fabric-resource-loader-v0 is satisfied here.
func ScanNested(dir string, files []string) map[string][]Nested {
	out := make(map[string][]Nested, len(files))
	if len(files) == 0 {
		return out
	}
	var mu sync.Mutex
	workers := dop(8)
	var wg sync.WaitGroup
	var next int64

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := int(next)
				next++
				mu.Unlock()
				if i >= len(files) {
					return
				}
				file := files[i]
				list := nestedFor(filepath.Join(dir, file))
				mu.Lock()
				out[file] = list
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out
}

func nestedFor(full string) []Nested {
	list := make([]Nested, 0)
	zr, err := zip.OpenReader(full)
	if err != nil {
		return list
	}
	defer zr.Close()
	for _, f := range zr.File {
		if len(list) >= maxNestedEntries {
			break
		}
		if !reNestedJar.MatchString(f.Name) {
			continue
		}
		if int64(f.CompressedSize64) > maxNestedEntryBytes {
			continue
		}
		inner, err := readZipMember(f)
		if err != nil || len(inner) < 4 || inner[0] != 0x50 || inner[1] != 0x4B {
			continue
		}
		if n := nestedIdentity(inner, path.Base(f.Name)); n != nil {
			list = append(list, *n)
		}
	}
	return list
}

func readZipMember(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, maxNestedEntryBytes))
}

func nestedIdentity(data []byte, entryFile string) *Nested {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil
	}
	var raw []byte
	for _, name := range []string{"fabric.mod.json", "quilt.mod.json"} {
		for _, f := range r.File {
			if f.Name != name {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				continue
			}
			raw, _ = io.ReadAll(io.LimitReader(rc, maxMetadataBytes))
			rc.Close()
			break
		}
		if raw != nil {
			break
		}
	}
	if raw == nil {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil
	}
	id := scalar(root["id"])
	if id == "" {
		if qm, ok := root["quilt_metadata"].(map[string]any); ok {
			id = scalar(qm["id"])
		}
	}
	if id == "" {
		return nil
	}
	provides := []string{}
	if rawProv, ok := root["provides"].([]any); ok {
		for _, p := range rawProv {
			if s := scalar(p); s != "" {
				provides = append(provides, s)
			}
		}
	}
	return &Nested{ID: id, Version: scalar(root["version"]), File: entryFile, Provides: provides}
}

var errNoZip = errors.New("not a zip")

// IsZip reports whether path opens as a zip archive.
func IsZip(path string) bool {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return false
	}
	zr.Close()
	return true
}
