package provision

// pack.go is the pure-Go port of modpacks.js + exporter.js: read a .mrpack,
// download every listed file hash-verified, apply overrides/, and build a new
// .mrpack from an installed instance.

import (
	"archive/zip"
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"treeclient/internal/fsx"
)

// PackFile is one entry of modrinth.index.json's files array.
type PackFile struct {
	Path      string            `json:"path"`
	Hashes    map[string]string `json:"hashes"`
	Env       map[string]string `json:"env"`
	Downloads []string          `json:"downloads"`
	FileSize  int64             `json:"fileSize"`
}

// PackIndex is the modrinth.index.json body.
type PackIndex struct {
	FormatVersion int               `json:"formatVersion"`
	Game          string            `json:"game"`
	VersionID     string            `json:"versionId"`
	Name          string            `json:"name"`
	Summary       string            `json:"summary,omitempty"`
	Files         []PackFile        `json:"files"`
	Dependencies  map[string]string `json:"dependencies"`
}

// PackInfo is what PreparePack hands the caller.
type PackInfo struct {
	Index       PackIndex
	StagingDir  string
	Cleanup     func()
	SourcePath  string
	OverrideDir string
}

// PreparePack extracts a .mrpack into a staging folder and parses its index.
func PreparePack(ctx context.Context, packPath, workDir string, ch Channels) (*PackInfo, error) {
	staging := filepath.Join(workDir, "pack-stage-"+filepath.Base(packPath))
	_ = os.RemoveAll(staging)
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return nil, err
	}
	if _, err := fsx.ExtractZip(packPath, staging); err != nil {
		_ = os.RemoveAll(staging)
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(staging, "modrinth.index.json"))
	if err != nil {
		_ = os.RemoveAll(staging)
		return nil, fmt.Errorf("this pack has no modrinth.index.json: %w", err)
	}
	var idx PackIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		_ = os.RemoveAll(staging)
		return nil, errors.New("this pack's modrinth.index.json is unreadable")
	}
	if idx.Dependencies == nil {
		idx.Dependencies = map[string]string{}
	}
	ch.log("Pack : "+idx.Name+" ("+strconvI(len(idx.Files))+" files) prepared.", "sys")
	return &PackInfo{
		Index:       idx,
		StagingDir:  staging,
		SourcePath:  packPath,
		OverrideDir: filepath.Join(staging, "overrides"),
		Cleanup:     func() { _ = os.RemoveAll(staging) },
	}, nil
}

func strconvI(n int) string { return fmt.Sprintf("%d", n) }

// DetectedLoader is what detectLoader reports about a pack index.
type DetectedLoader struct {
	Loader        string
	LoaderVersion string
	MC            string
}

// DetectLoader reads the dependencies map.
func DetectLoader(idx PackIndex) DetectedLoader {
	out := DetectedLoader{MC: idx.Dependencies["minecraft"]}
	switch {
	case idx.Dependencies["fabric-loader"] != "":
		out.Loader, out.LoaderVersion = "fabric", idx.Dependencies["fabric-loader"]
	case idx.Dependencies["quilt-loader"] != "":
		out.Loader, out.LoaderVersion = "quilt", idx.Dependencies["quilt-loader"]
	case idx.Dependencies["forge"] != "":
		out.Loader, out.LoaderVersion = "forge", idx.Dependencies["forge"]
	case idx.Dependencies["neoforge"] != "":
		out.Loader, out.LoaderVersion = "neoforge", idx.Dependencies["neoforge"]
	}
	return out
}

// PackInstallResult counts what landed.
type PackInstallResult struct {
	Installed int `json:"installed"`
	Total     int `json:"total"`
	Overrides int `json:"overrides"`
}

// InstallPackFiles downloads every client file of a prepared pack and applies
// its overrides over the game folder.
func InstallPackFiles(ctx context.Context, minecraftDir, stagingDir string, idx PackIndex, ch Channels) (*PackInstallResult, error) {
	ch.Ctx = ctx
	if err := ch.err(); err != nil {
		return nil, err
	}
	total := 0
	for _, f := range idx.Files {
		if strings.EqualFold(f.Env["client"], "unsupported") {
			continue
		}
		total++
	}
	res := &PackInstallResult{Total: total}
	done := 0
	for _, f := range idx.Files {
		if strings.EqualFold(f.Env["client"], "unsupported") {
			continue
		}
		if err := ch.err(); err != nil {
			return nil, err
		}
		if len(f.Downloads) == 0 || f.Path == "" {
			continue
		}
		dest := filepath.Join(minecraftDir, filepath.FromSlash(f.Path))
		if fileMatchesHashes(dest, f.Hashes) {
			res.Installed++
			continue
		}
		ch.note(Progress{
			"phase": "mods", "current": done, "total": total,
			"file": filepath.Base(f.Path), "note": "pack file",
		})
		var lastErr error
		ok := false
		for _, u := range f.Downloads {
			if err := downloadHashed(ctx, u, dest, f.Hashes); err != nil {
				lastErr = err
				if errors.Is(err, ErrCancelled) {
					return nil, err
				}
				continue
			}
			ok = true
			break
		}
		if !ok {
			if lastErr == nil {
				lastErr = errors.New("no download URL")
			}
			return nil, fmt.Errorf("pack file %s failed: %w", f.Path, lastErr)
		}
		res.Installed++
		done++
	}
	overrides, err := applyOverrides(minecraftDir, filepath.Join(stagingDir, "overrides"))
	if err != nil {
		return nil, err
	}
	res.Overrides = overrides
	return res, nil
}

// applyOverrides copies overrides/ over the game folder.
func applyOverrides(minecraftDir, overrideDir string) (int, error) {
	count := 0
	err := filepath.Walk(overrideDir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		rel, rerr := filepath.Rel(overrideDir, p)
		if rerr != nil {
			return nil
		}
		if rel == "." {
			return nil
		}
		dest := filepath.Join(minecraftDir, rel)
		if info.IsDir() {
			return os.MkdirAll(dest, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return nil
		}
		if err := copyFile(p, dest); err == nil {
			count++
		}
		return nil
	})
	if os.IsNotExist(err) {
		return count, nil
	}
	return count, nil
}

func fileMatchesHashes(path string, hashes map[string]string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	if len(hashes) == 0 {
		return st.Size() > 0
	}
	if want := hashes["sha512"]; want != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		sum := sha512.Sum512(data)
		return strings.EqualFold(hex.EncodeToString(sum[:]), want)
	}
	if want := hashes["sha1"]; want != "" {
		got, err := sha1File(path)
		return err == nil && strings.EqualFold(got, want)
	}
	return st.Size() > 0
}

// downloadHashed fetches one URL to dest and fails on a checksum mismatch.
func downloadHashed(ctx context.Context, rawURL, dest string, hashes map[string]string) error {
	data, err := fetchBytes(ctx, rawURL)
	if err != nil {
		return err
	}
	if want := hashes["sha512"]; want != "" {
		sum := sha512.Sum512(data)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), want) {
			return errors.New("checksum mismatch (sha512)")
		}
	} else if want := hashes["sha1"]; want != "" {
		sum := sha1.Sum(data)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), want) {
			return errors.New("checksum mismatch (sha1)")
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".part"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

/* --------------------------------- export -------------------------------- */

// ExportRequest is everything the exporter needs about one instance.
type ExportRequest struct {
	Meta      map[string]any
	MCDir     string
	BaseMC    string
	DestPath  string
	Loader    string
	LoadersVer string
	Mods      []map[string]any // registry rows: filename, slug, title, version_number, version_id, source
	PackDirs  []PackEntry      // extra content folders: type + registry rows
}

// PackEntry is one non-mod content folder to export.
type PackEntry struct {
	Type  string // texture | shader | datapack
	Dir   string
	Files []map[string]any
}

// ExportInstanceModpack writes a .mrpack and reports how many files it packed.
func ExportInstanceModpack(ctx context.Context, req ExportRequest) (string, int, error) {
	idx := PackIndex{
		FormatVersion: 1,
		Game:          "minecraft",
		VersionID:     "treeclient-export",
		Name:          toStr(req.Meta["name"]),
		Files:         []PackFile{},
		Dependencies:  map[string]string{"minecraft": req.BaseMC},
	}
	switch req.Loader {
	case "fabric":
		if req.LoadersVer != "" {
			idx.Dependencies["fabric-loader"] = req.LoadersVer
		}
	case "quilt":
		if req.LoadersVer != "" {
			idx.Dependencies["quilt-loader"] = req.LoadersVer
		}
	case "forge":
		if req.LoadersVer != "" {
			idx.Dependencies["forge"] = req.LoadersVer
		}
	case "neoforge":
		if req.LoadersVer != "" {
			idx.Dependencies["neoforge"] = req.LoadersVer
		}
	}

	overrides := []string{}
	addRegistry := func(relDir string, rows []map[string]any) {
		for _, row := range rows {
			name := toStr(row["filename"])
			if name == "" {
				continue
			}
			full := filepath.Join(req.MCDir, relDir, name)
			st, err := os.Stat(full)
			if err != nil || st.IsDir() {
				continue
			}
			verID := toStr(row["version_id"])
			if strings.EqualFold(toStr(row["source"]), "release") || verID == "" || strings.HasPrefix(toStr(row["slug"]), "file-") {
				overrides = append(overrides, filepath.Join(relDir, name))
				continue
			}
			ver, err := fetchVersionForExport(ctx, verID)
			if err != nil {
				overrides = append(overrides, filepath.Join(relDir, name))
				continue
			}
			file := pickPackFile(ver, name)
			if file == nil {
				overrides = append(overrides, filepath.Join(relDir, name))
				continue
			}
			idx.Files = append(idx.Files, *file)
		}
	}
	addRegistry("mods", req.Mods)
	for _, pe := range req.PackDirs {
		addRegistry(pe.Dir, pe.Files)
	}

	if err := os.MkdirAll(filepath.Dir(req.DestPath), 0o755); err != nil {
		return "", 0, err
	}
	f, err := os.Create(req.DestPath)
	if err != nil {
		return "", 0, err
	}
	zw := zip.NewWriter(f)
	indexJSON, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		zw.Close()
		f.Close()
		return "", 0, err
	}
	w, err := zw.Create("modrinth.index.json")
	if err != nil {
		zw.Close()
		f.Close()
		return "", 0, err
	}
	if _, err := w.Write(indexJSON); err != nil {
		zw.Close()
		f.Close()
		return "", 0, err
	}

	count := 0
	for _, rel := range overrides {
		src := filepath.Join(req.MCDir, filepath.FromSlash(rel))
		if _, err := os.Stat(src); err != nil {
			continue
		}
		entry, err := zw.Create("overrides/" + filepath.ToSlash(rel))
		if err != nil {
			continue
		}
		in, err := os.Open(src)
		if err != nil {
			continue
		}
		if _, err := io.Copy(entry, in); err == nil {
			count++
		}
		in.Close()
	}
	// config folder and options.txt ride along, never worlds.
	for _, rel := range []string{"config", "options.txt", "servers.dat"} {
		src := filepath.Join(req.MCDir, rel)
		st, err := os.Stat(src)
		if err != nil {
			continue
		}
		if st.IsDir() {
			n := addDirToZip(zw, src, "overrides/"+rel)
			count += n
			continue
		}
		entry, err := zw.Create("overrides/" + rel)
		if err != nil {
			continue
		}
		in, err := os.Open(src)
		if err != nil {
			continue
		}
		if _, err := io.Copy(entry, in); err == nil {
			count++
		}
		in.Close()
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return "", 0, err
	}
	if err := f.Close(); err != nil {
		return "", 0, err
	}
	return req.DestPath, count, nil
}

func addDirToZip(zw *zip.Writer, dir, prefix string) int {
	count := 0
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return nil
		}
		entry, cerr := zw.Create(prefix + "/" + filepath.ToSlash(rel))
		if cerr != nil {
			return nil
		}
		in, oerr := os.Open(p)
		if oerr != nil {
			return nil
		}
		if _, err := io.Copy(entry, in); err == nil {
			count++
		}
		in.Close()
		return nil
	})
	return count
}

func fetchVersionForExport(ctx context.Context, versionID string) (map[string]any, error) {
	return getJSONObject(ctx, "https://api.modrinth.com/v2/version/"+versionID, 20*time.Second)
}

func pickPackFile(ver map[string]any, wantName string) *PackFile {
	files := toList(ver["files"])
	var chosen map[string]any
	for _, raw := range files {
		f, _ := raw.(map[string]any)
		if f == nil {
			continue
		}
		if toStr(f["filename"]) == wantName {
			chosen = f
			break
		}
	}
	if chosen == nil && len(files) > 0 {
		for _, raw := range files {
			f, _ := raw.(map[string]any)
			if f != nil && f["primary"] == true {
				chosen = f
				break
			}
		}
	}
	if chosen == nil {
		return nil
	}
	url := toStr(chosen["url"])
	if url == "" {
		return nil
	}
	hashes := map[string]string{}
	if hm, ok := chosen["hashes"].(map[string]any); ok {
		for _, k := range []string{"sha1", "sha512"} {
			if v := toStr(hm[k]); v != "" {
				hashes[k] = v
			}
		}
	}
	size := int64(0)
	switch v := chosen["size"].(type) {
	case float64:
		size = int64(v)
	}
	path := "mods/" + toStr(chosen["filename"])
	return &PackFile{
		Path:      path,
		Hashes:    hashes,
		Env:       map[string]string{"client": "required", "server": "optional"},
		Downloads: []string{url},
		FileSize:  size,
	}
}

// sortedKeys is used by the exporters that need deterministic ordering.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
