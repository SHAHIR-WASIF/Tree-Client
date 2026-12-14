// Package provision is the pure-Go port of versioninstaller.js + provision.js:
// the Minecraft version installer (client jar, libraries, natives, assets), the
// shared download cache, the installation manifest, and the jar verifier the
// launch gate runs.
//
// Output shapes are field-for-field identical to the Electron modules because
// the renderer's progress panel, manifest view and verify sheet were written
// against them.
package provision

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func atomicLoad(p *int64) int64         { return atomic.LoadInt64(p) }
func atomicAdd(p *int64, d int64) int64 { return atomic.AddInt64(p, d) }

// UserAgent identifies the launcher to Mojang, Fabric, Quilt and Forge.
const UserAgent = "TreeClient/1.0"

// ManifestURLs is versioninstaller.js's MANIFEST_URLS order.
var ManifestURLs = []string{
	"https://piston-meta.mojang.com/mc/game/version_manifest_v2.json",
	"https://launchermeta.mojang.com/mc/game/version_manifest_v2.json",
}

// ErrCancelled is the sentinel every long path returns when the caller's
// context goes away. Handlers map it onto {cancelled:true}.
var ErrCancelled = errors.New("Download cancelled.")

// Progress is one renderer progress frame. It is a map rather than a struct
// because the phases carry different keys (done carries jar/libraries/assets/
// bytes) and the renderer reads whichever of them it needs.
type Progress map[string]any

// Channels carries the renderer sinks plus the cancel signal.
type Channels struct {
	Progress func(Progress)
	Log      func(line, kind string)
	Ctx      context.Context
}

func (c Channels) note(p Progress) {
	if c.Progress != nil {
		c.Progress(p)
	}
}

func (c Channels) log(line, kind string) {
	if c.Log != nil {
		if kind == "" {
			kind = "sys"
		}
		c.Log(line, kind)
	}
}

func (c Channels) err() error {
	if c.Ctx != nil && c.Ctx.Err() != nil {
		return ErrCancelled
	}
	return nil
}

// OSName is process.platform mapped onto Mojang's rule vocabulary.
func OSName() string {
	switch runtime.GOOS {
	case "windows":
		return "windows"
	case "darwin":
		return "osx"
	}
	return "linux"
}

// ArchBits is "64" or "32", the ${arch} substitution Mojang uses.
func ArchBits() string {
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		return "64"
	}
	return "32"
}

var httpClient = &http.Client{}

// getJSON fetches one URL and decodes it into any (object or array). A hard
// timeout keeps a blackholed network from hanging an install step forever.
func getJSON(ctx context.Context, url string, timeout time.Duration) (any, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ErrCancelled
		}
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		return nil, fmt.Errorf("GET %s -> %d", url, res.StatusCode)
	}
	var out any
	dec := json.NewDecoder(io.LimitReader(res.Body, 64<<20))
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// getJSONObject is getJSON for the endpoints whose shape is an object.
func getJSONObject(ctx context.Context, url string, timeout time.Duration) (map[string]any, error) {
	v, err := getJSON(ctx, url, timeout)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("unexpected response shape from " + url)
	}
	return m, nil
}

// getJSONArray is getJSON for endpoints whose shape is an array.
func getJSONArray(ctx context.Context, url string, timeout time.Duration) ([]any, error) {
	v, err := getJSON(ctx, url, timeout)
	if err != nil {
		return nil, err
	}
	a, ok := v.([]any)
	if !ok {
		return nil, errors.New("unexpected response shape from " + url)
	}
	return a, nil
}

// getText fetches a plain-text body (Forge maven metadata).
func getText(ctx context.Context, url string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ErrCancelled
		}
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return "", fmt.Errorf("GET %s -> %d", url, res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Expected is the {size, sha1} pair a cached file is validated against. A zero
// field is simply not checked.
type Expected struct {
	Size   int64
	SHA1   string
	HasAlt bool
}

func expectedFrom(m map[string]any) Expected {
	var e Expected
	if m == nil {
		return e
	}
	switch v := m["size"].(type) {
	case float64:
		e.Size = int64(v)
	case int64:
		e.Size = v
	case json.Number:
		n, _ := v.Int64()
		e.Size = n
	}
	if s, ok := m["sha1"].(string); ok {
		e.SHA1 = strings.ToLower(s)
	}
	return e
}

// sha1File streams a file through SHA-1: the shared cache is checked on every
// install and a 40 MB client jar must not be pulled into memory to prove it.
func sha1File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	buf := make([]byte, 1<<20)
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// downloadToFile streams a download straight to disk while hashing it, and
// fails on a size or checksum mismatch.
func downloadToFile(ctx context.Context, url, dest string, exp Expected) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ErrCancelled
		}
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return 0, fmt.Errorf("GET %s -> %d", url, res.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return 0, err
	}
	f, err := os.Create(dest)
	if err != nil {
		return 0, err
	}
	h := sha1.New()
	buf := make([]byte, 256*1024)
	var size int64
	for {
		if ctx.Err() != nil {
			f.Close()
			os.Remove(dest)
			return 0, ErrCancelled
		}
		n, rerr := res.Body.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				os.Remove(dest)
				return 0, werr
			}
			size += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(dest)
			return 0, rerr
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(dest)
		return 0, err
	}
	if exp.Size > 0 && size != exp.Size {
		os.Remove(dest)
		return 0, fmt.Errorf("size mismatch for %s", url)
	}
	if exp.SHA1 != "" {
		if got := hex.EncodeToString(h.Sum(nil)); got != exp.SHA1 {
			os.Remove(dest)
			return 0, fmt.Errorf("checksum mismatch for %s", url)
		}
	}
	return size, nil
}

// ensureCached validates the shared-cache copy and downloads it on a miss.
// Returns "hit" or "miss".
func ensureCached(ctx context.Context, url, cachePath string, exp Expected) (string, error) {
	if st, err := os.Stat(cachePath); err == nil {
		valid := true
		if exp.Size > 0 && st.Size() != exp.Size {
			valid = false
		}
		if valid && exp.SHA1 != "" {
			if got, herr := sha1File(cachePath); herr != nil || got != exp.SHA1 {
				valid = false
			}
		}
		if valid {
			return "hit", nil
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return "", ErrCancelled
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		return "", err
	}
	tmp := fmt.Sprintf("%s.tmp-%d-%d", cachePath, os.Getpid(), time.Now().UnixMilli())
	if _, err := downloadToFile(ctx, url, tmp, exp); err != nil {
		os.Remove(tmp)
		return "", err
	}
	os.Remove(cachePath)
	if err := os.Rename(tmp, cachePath); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return "miss", nil
}

// placeFile hard-links the cached copy into the instance (instant, deletion
// safe) or copies it when the link crosses volumes.
func placeFile(cachePath, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	os.Remove(dest)
	if err := os.Link(cachePath, dest); err == nil {
		return nil
	}
	return copyFile(cachePath, dest)
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// cachedDownload downloads through the shared cache. cacheRoot "" disables the
// cache and writes straight to dest.
func cachedDownload(ctx context.Context, url, rel, dest string, exp Expected, cacheRoot string) (string, error) {
	if cacheRoot == "" {
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return "", err
		}
		if _, err := downloadToFile(ctx, url, dest, exp); err != nil {
			return "", err
		}
		return "miss", nil
	}
	rel = strings.TrimLeft(strings.ReplaceAll(rel, "\\", "/"), "/")
	cachePath := filepath.Join(cacheRoot, filepath.FromSlash(rel))
	how, err := ensureCached(ctx, url, cachePath, exp)
	if err != nil {
		return "", err
	}
	if err := placeFile(cachePath, dest); err != nil {
		return "", err
	}
	return how, nil
}

// mapPool runs worker over indexes [0,n) with at most limit lanes, stopping at
// the first error.
func mapPool(ctx context.Context, n, limit int, worker func(i int) error) error {
	if n == 0 {
		return nil
	}
	if limit <= 0 || limit > n {
		limit = n
	}
	var next int64
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	for w := 0; w < limit; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := int(next)
				next++
				stop := firstErr != nil || i >= n || (ctx != nil && ctx.Err() != nil)
				mu.Unlock()
				if stop {
					return
				}
				if err := worker(i); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if ctx != nil && ctx.Err() != nil {
		return ErrCancelled
	}
	return nil
}

/* ------------------------------ version rules ------------------------------ */

// rulesAllow is versioninstaller.rulesAllow: a rule list gates the library on
// the running OS/arch, and any `features` rule can never match here.
func rulesAllow(rules any) bool {
	list, ok := rules.([]any)
	if !ok || len(list) == 0 {
		return true
	}
	allowed := false
	os_ := OSName()
	for _, raw := range list {
		rule, _ := raw.(map[string]any)
		if rule == nil {
			continue
		}
		match := true
		if o, ok := rule["os"].(map[string]any); ok {
			if n, ok := o["name"].(string); ok && n != "" && n != os_ {
				match = false
			}
			if match {
				if a, ok := o["arch"].(string); ok && a != "" && a != runtime.GOARCH {
					match = false
				}
			}
		}
		if _, hasFeatures := rule["features"]; hasFeatures {
			match = false
		}
		if match {
			action, _ := rule["action"].(string)
			allowed = action == "allow"
		}
	}
	return allowed
}

// needsNatives lists the native classifiers one library asks for.
func needsNatives(lib map[string]any) []string {
	out := []string{}
	if natives, ok := lib["natives"].(map[string]any); ok {
		if suffix, ok := natives[OSName()].(string); ok && suffix != "" {
			out = append(out, strings.ReplaceAll(suffix, "${arch}", ArchBits()))
		}
	}
	if classifiers, ok := lib["classifiers"].(map[string]any); ok {
		keys := make([]string, 0, len(classifiers))
		for k := range classifiers {
			keys = append(keys, k)
		}
		// Stable order so two runs build the task list identically.
		sortStrings(keys)
		for _, k := range keys {
			if strings.HasPrefix(k, "natives-"+OSName()) {
				out = append(out, k)
			}
		}
	}
	return out
}

func sortStrings(list []string) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j] < list[j-1]; j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
}

// artifactInfo resolves one downloadable artefact (main or classifier).
func artifactInfo(lib map[string]any, classifier string) (url, path string, exp Expected, ok bool) {
	dl, _ := lib["downloads"].(map[string]any)
	if dl == nil {
		return "", "", exp, false
	}
	key := classifier
	if key != "" {
		key = strings.ReplaceAll(key, "${arch}", ArchBits())
	}
	var target map[string]any
	if key != "" {
		if classifiers, ok := dl["classifiers"].(map[string]any); ok {
			target, _ = classifiers[key].(map[string]any)
		}
	} else {
		target, _ = dl["artifact"].(map[string]any)
	}
	if target == nil {
		return "", "", exp, false
	}
	url, _ = target["url"].(string)
	if p, ok := target["path"].(string); ok {
		path = strings.ReplaceAll(p, "${arch}", ArchBits())
	}
	if url == "" {
		return "", "", exp, false
	}
	return url, path, expectedFrom(target), true
}

// ManifestEntry is one row of the formatted Mojang manifest.
type ManifestEntry struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	ReleaseTime string `json:"releaseTime"`
	URL         string `json:"url"`
}

// InstallResult is what installVersion resolves with.
type InstallResult struct {
	VersionID string `json:"versionId"`
	Jar       bool   `json:"jar"`
	Libraries int    `json:"libraries"`
	Assets    int    `json:"assets"`
	Bytes     int64  `json:"bytes"`
	Cached    int    `json:"cached"`
	JavaMajor int    `json:"javaMajor"`
}

type installTask struct {
	url        string
	path       string
	exp        Expected
	classifier string
}

// InstallVersion installs one Minecraft version into gameRoot, reusing the
// shared cache when cacheRoot is set.
func InstallVersion(ctx context.Context, gameRoot, versionID string, entry ManifestEntry, ch Channels, cacheRoot string) (*InstallResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ch.Ctx = ctx
	if err := ch.err(); err != nil {
		return nil, err
	}
	versionDir := filepath.Join(gameRoot, "versions", versionID)
	if err := os.MkdirAll(versionDir, 0o755); err != nil {
		return nil, err
	}

	jsonDest := filepath.Join(versionDir, versionID+".json")
	jsonRel := "versions/" + versionID + "/" + versionID + ".json"
	var vj map[string]any

	if cacheRoot != "" {
		jsonCache := filepath.Join(cacheRoot, filepath.FromSlash(jsonRel))
		if raw, err := os.ReadFile(jsonCache); err == nil {
			var cached map[string]any
			if json.Unmarshal(raw, &cached) == nil && cached != nil {
				if err := placeFile(jsonCache, jsonDest); err == nil {
					vj = cached
					ch.log("Version metadata (cached).", "sys")
				}
			}
		}
	}
	if vj == nil {
		if entry.URL == "" {
			return nil, errors.New("No version metadata URL for " + versionID + ".")
		}
		fetched, err := getJSONObject(ctx, entry.URL, 30*time.Second)
		if err != nil {
			return nil, err
		}
		vj = fetched
		pretty, _ := json.MarshalIndent(vj, "", "  ")
		if err := os.WriteFile(jsonDest, pretty, 0o644); err != nil {
			return nil, err
		}
		if cacheRoot != "" {
			jsonCache := filepath.Join(cacheRoot, filepath.FromSlash(jsonRel))
			if err := os.MkdirAll(filepath.Dir(jsonCache), 0o755); err == nil {
				compact, _ := json.Marshal(vj)
				_ = os.WriteFile(jsonCache, compact, 0o644)
			}
		}
	}

	res := &InstallResult{VersionID: versionID}
	var cachedMu sync.Mutex
	cachedN := 0

	jarOK := false
	downloads, _ := vj["downloads"].(map[string]any)
	client, _ := downloads["client"].(map[string]any)
	if url, _ := client["url"].(string); url != "" {
		ch.note(Progress{"phase": "version", "file": versionID + ".jar", "note": "client jar"})
		how, err := cachedDownload(ctx, url, "versions/"+versionID+"/"+versionID+".jar",
			filepath.Join(versionDir, versionID+".jar"), expectedFrom(client), cacheRoot)
		if err != nil {
			return nil, err
		}
		if how == "hit" {
			cachedN++
		}
		jarOK = true
		line := "Installed version JSON + client JAR for " + versionID
		if how == "hit" {
			line += " (cached)."
		} else {
			line += "."
		}
		ch.log(line, "sys")
	} else {
		ch.log("Warning: no client downloads for "+versionID+" — metadata installed only.", "warn")
	}
	res.Jar = jarOK

	librariesRoot := filepath.Join(gameRoot, "libraries")
	tasks := []installTask{}
	if libs, ok := vj["libraries"].([]any); ok {
		for _, raw := range libs {
			lib, _ := raw.(map[string]any)
			if lib == nil || !rulesAllow(lib["rules"]) {
				continue
			}
			if url, path, exp, ok := artifactInfo(lib, ""); ok {
				tasks = append(tasks, installTask{url: url, path: path, exp: exp})
			}
			for _, classifier := range needsNatives(lib) {
				if url, path, exp, ok := artifactInfo(lib, classifier); ok {
					tasks = append(tasks, installTask{url: url, path: path, exp: exp, classifier: classifier})
				}
			}
		}
	}
	ch.note(Progress{"phase": "libraries", "current": 0, "total": len(tasks), "note": "starting"})
	var libCount int64
	err := mapPool(ctx, len(tasks), 12, func(i int) error {
		t := tasks[i]
		rel := "libraries/" + strings.TrimLeft(t.path, "/")
		if rel == "libraries/" || t.path == "" {
			return nil
		}
		rel = strings.ReplaceAll(rel, "\\", "/")
		dest := filepath.Join(librariesRoot, filepath.FromSlash(strings.TrimLeft(t.path, "/")))
		note := t.classifier
		if note == "" {
			note = "artifact"
		}
		ch.note(Progress{
			"phase": "libraries", "current": atomicLoad(&libCount), "total": len(tasks),
			"file": filepath.Base(dest), "note": note,
		})
		how, derr := cachedDownload(ctx, t.url, rel, dest, t.exp, cacheRoot)
		if derr != nil {
			return derr
		}
		if how == "hit" {
			cachedMu.Lock()
			cachedN++
			cachedMu.Unlock()
		}
		atomicAdd(&libCount, 1)
		return nil
	})
	if err != nil {
		return nil, err
	}
	res.Libraries = int(libCount)

	var assetCount int
	var assetBytes int64
	if assetIndex, ok := vj["assetIndex"].(map[string]any); ok {
		indexID, _ := assetIndex["id"].(string)
		indexURL, _ := assetIndex["url"].(string)
		if indexID != "" && indexURL != "" {
			indexDest := filepath.Join(gameRoot, "assets", "indexes", indexID+".json")
			var indexBuf []byte
			if cacheRoot != "" {
				indexCache := filepath.Join(cacheRoot, "assets", "indexes", indexID+".json")
				if raw, err := os.ReadFile(indexCache); err == nil {
					if perr := placeFile(indexCache, indexDest); perr == nil {
						indexBuf = raw
					}
				}
			}
			if indexBuf == nil {
				indexBuf, err = fetchBytes(ctx, indexURL)
				if err != nil {
					return nil, err
				}
				if err := os.MkdirAll(filepath.Dir(indexDest), 0o755); err != nil {
					return nil, err
				}
				if err := os.WriteFile(indexDest, indexBuf, 0o644); err != nil {
					return nil, err
				}
				if cacheRoot != "" {
					indexCache := filepath.Join(cacheRoot, "assets", "indexes", indexID+".json")
					if err := os.MkdirAll(filepath.Dir(indexCache), 0o755); err == nil {
						_ = os.WriteFile(indexCache, indexBuf, 0o644)
					}
				}
			}
			var indexJSON struct {
				Objects map[string]struct {
					Hash string `json:"hash"`
					Size int64  `json:"size"`
				} `json:"objects"`
			}
			_ = json.Unmarshal(indexBuf, &indexJSON)
			objects := indexJSON.Objects
			if len(objects) > 0 {
				keys := make([]string, 0, len(objects))
				for k := range objects {
					keys = append(keys, k)
				}
				sortStrings(keys)
				ch.note(Progress{"phase": "assets", "current": 0, "total": len(keys), "note": "starting"})
				type assetTask struct {
					key  string
					hash string
					size int64
				}
				atasks := make([]assetTask, 0, len(keys))
				for _, k := range keys {
					o := objects[k]
					if o.Hash == "" {
						continue
					}
					atasks = append(atasks, assetTask{key: k, hash: o.Hash, size: o.Size})
				}
				var acount int64
				var abytes int64
				err = mapPool(ctx, len(atasks), 16, func(i int) error {
					t := atasks[i]
					rel := "assets/objects/" + t.hash[:2] + "/" + t.hash
					dest := filepath.Join(gameRoot, "assets", "objects", t.hash[:2], t.hash)
					if _, serr := os.Stat(dest); serr == nil {
						return nil
					}
					ch.note(Progress{
						"phase": "assets", "current": atomicLoad(&acount), "total": len(atasks),
						"file": t.key, "note": "asset object",
					})
					how, derr := cachedDownload(ctx,
						"https://resources.download.minecraft.net/"+t.hash[:2]+"/"+t.hash,
						rel, dest, Expected{Size: t.size}, cacheRoot)
					if derr != nil {
						return derr
					}
					if how == "hit" {
						cachedMu.Lock()
						cachedN++
						cachedMu.Unlock()
					}
					atomicAdd(&acount, 1)
					atomicAdd(&abytes, t.size)
					return nil
				})
				if err != nil {
					return nil, err
				}
				assetCount = int(acount)
				assetBytes = abytes
			}
		}
	}
	res.Assets = assetCount
	res.Bytes = assetBytes
	res.Cached = cachedN

	if jv, ok := vj["javaVersion"].(map[string]any); ok {
		if n, ok := jv["majorVersion"].(float64); ok {
			res.JavaMajor = int(n)
		}
	}

	ch.note(Progress{
		"phase": "done", "jar": jarOK, "libraries": res.Libraries,
		"assets": assetCount, "bytes": assetBytes,
	})
	if cachedN > 0 {
		ch.log(fmt.Sprintf("%d file(s) reused from the shared cache — install was fast.", cachedN), "sys")
	}
	return res, nil
}

func fetchBytes(ctx context.Context, url string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ErrCancelled
		}
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, fmt.Errorf("GET %s -> %d", url, res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, 128<<20))
}
