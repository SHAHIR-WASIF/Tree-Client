// Package updater is Tree Client's self-updater.
//
// The launcher never talks to the GitHub API with a credential: the release
// lookup, the manifest fetch and the exe download are all anonymous requests,
// so nothing has to be embedded in the binary that could leak. Trust comes
// from the signature instead — every release carries update.json plus
// update.json.sig, and the Ed25519 public key in verify.go is the only thing
// that can validate them. A signed manifest names the exact asset and its
// SHA-256, so the download is checked twice: once as a signature over the
// claim, once as a hash over the bytes.
//
// Three steps, each safe to abort:
//
//	Check    -> read the newest release that actually carries a manifest
//	Download -> stream to <userData>/updates/<version>/TreeClient.exe + hash it
//	Apply    -> hand the swap to a detached copy of this exe (--apply-update)
//
// The swap is the only irreversible part, and it is why Apply never touches the
// running process: it writes a job file and starts the same binary with
// --apply-update, which waits for this process to exit, keeps a .bak of the old
// exe, and puts it back if the new exe does not reach its health marker.
package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"treeclient/internal/util"
)

const (
	// RepoOwner / RepoName are the release source. Changing the fork means
	// changing these two and re-running `cmd/sign keygen`.
	RepoOwner = "SHAHIR-WASIF"
	RepoName  = "Tree-Client"

	// ManifestAsset and SignatureAsset must be uploaded to every release by
	// the release workflow; the updater looks for them by name.
	ManifestAsset  = "update.json"
	SignatureAsset = "update.json.sig"

	// A manifest is a few hundred bytes. These caps stop a hostile or broken
	// response from being buffered into memory at all.
	maxManifestBytes  = 512 << 10
	maxSignatureBytes = 8 << 10

	// checkTTL keeps a manual "Check for updates" click from burning the
	// anonymous API budget (60 requests/hour/IP) when nothing changed.
	checkTTL = 5 * time.Minute
)

// APIBase is a variable, not a constant, so the tests can point the whole
// updater at a local release server and exercise signature verification,
// manifest resolution and download hashing end to end.
var APIBase = "https://api.github.com"

// Asset is one downloadable file inside a release.
type Asset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest is the signed payload. Its bytes are what the signature covers —
// always the exact file shipped in the release, never a re-serialisation.
type Manifest struct {
	Version    string `json:"version"`
	Tag        string `json:"tag,omitempty"`
	Published  string `json:"published,omitempty"`
	Notes      string `json:"notes,omitempty"`
	Channel    string `json:"channel,omitempty"`
	MinVersion string `json:"minVersion,omitempty"`
	Asset      Asset  `json:"asset"`
	Installer  *Asset `json:"installer,omitempty"`
	// Bundle is an optional zip of the assets/ folder beside the exe (fonts,
	// the bundled mod jar, icons). An exe-only update leaves that folder alone;
	// a release that changes it ships the zip and the swap helper replaces the
	// folder after the new build is already healthy.
	Bundle *Asset `json:"bundle,omitempty"`
}

/* ------------------------------- github api -------------------------------- */

type ghAsset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"` // "sha256:<hex>" on newer API versions
}

type ghRelease struct {
	Tag         string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt string    `json:"published_at"`
	HTMLURL     string    `json:"html_url"`
	Assets      []ghAsset `json:"assets"`
}

func (rel *ghRelease) asset(name string) (ghAsset, bool) {
	for _, a := range rel.Assets {
		if strings.EqualFold(a.Name, name) {
			return a, true
		}
	}
	return ghAsset{}, false
}

/* -------------------------------- manager ---------------------------------- */

// Sink receives download progress. The hub adapts it onto the existing
// `progress` event channel, so the renderer needs no new transport.
type Sink func(map[string]any)

// Manager holds the per-process updater state. One instance per launcher.
type Manager struct {
	Current string // running version, e.g. "3.0.0"
	Dir     string // <userData>/updates
	Client  *http.Client

	mu        sync.Mutex
	last      map[string]any // result of the last successful check
	lastAt    time.Time
	manifest  *Manifest
	assetURL  string
	bundleURL string
	release   *ghRelease
}

func (m *Manager) client() *http.Client {
	if m.Client != nil {
		return m.Client
	}
	return &http.Client{Timeout: 90 * time.Second}
}

// get is the only place a GitHub request is built, so the headers (and the
// deliberate absence of an Authorization header) live in one spot.
func (m *Manager) get(ctx context.Context, url string, limit int64) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", "TreeClient/"+m.Current)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := m.client().Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 403 here is the anonymous rate limit, not a missing repo. Say which.
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			return nil, resp.Header, fmt.Errorf("GitHub is rate-limiting this PC right now — try again later")
		}
		return nil, resp.Header, fmt.Errorf("GitHub answered %d for %s", resp.StatusCode, url)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, resp.Header, err
	}
	if int64(len(body)) > limit {
		return nil, resp.Header, fmt.Errorf("response from %s is larger than expected", url)
	}
	return body, resp.Header, nil
}

func (m *Manager) releases(ctx context.Context, path string) ([]ghRelease, error) {
	body, _, err := m.get(ctx, APIBase+"/repos/"+RepoOwner+"/"+RepoName+path, 4<<20)
	if err != nil {
		return nil, err
	}
	var one ghRelease
	if json.Unmarshal(body, &one) == nil && one.Tag != "" {
		return []ghRelease{one}, nil
	}
	var many []ghRelease
	if err := json.Unmarshal(body, &many); err != nil {
		return nil, err
	}
	return many, nil
}

/* --------------------------------- check ----------------------------------- */

// Check looks for a newer release. It is deliberately chatty on failure: the
// Settings card and the update sheet both print whatever comes back.
func (m *Manager) Check(ctx context.Context, force bool) map[string]any {
	m.mu.Lock()
	if !force && m.last != nil && time.Since(m.lastAt) < checkTTL {
		cached := m.last
		m.mu.Unlock()
		return cached
	}
	m.mu.Unlock()

	res := map[string]any{
		"ok":        false,
		"current":   m.Current,
		"hasUpdate": false,
		"repo":      RepoOwner + "/" + RepoName,
	}

	rel, man, asset, err := m.resolve(ctx)
	if err != nil {
		res["error"] = err.Error()
		m.noteError(err)
		return res
	}

	newer := util.CompareDotted(man.Version, m.Current) > 0
	skipped := m.SkippedVersion() == man.Version
	manual := man.MinVersion != "" && util.CompareDotted(m.Current, man.MinVersion) < 0

	res["ok"] = true
	res["latest"] = man.Version
	res["tag"] = rel.Tag
	res["hasUpdate"] = newer
	res["skipped"] = skipped
	res["notes"] = man.Notes
	res["publishedAt"] = man.Published
	res["size"] = man.Asset.Size
	res["sha256"] = man.Asset.SHA256
	res["asset"] = asset.Name
	res["releaseUrl"] = rel.HTMLURL
	res["manualInstall"] = manual
	if manual {
		res["error"] = "This release needs a manual install — too many versions were skipped for a safe in-place update."
	}
	if man.Installer != nil {
		res["installer"] = map[string]any{"name": man.Installer.Name, "size": man.Installer.Size}
	}

	m.mu.Lock()
	m.last = res
	m.lastAt = time.Now()
	m.manifest = man
	m.assetURL = asset.URL
	m.bundleURL = ""
	if man.Bundle != nil {
		if b, ok := rel.asset(man.Bundle.Name); ok {
			m.bundleURL = b.URL
		}
	}
	m.release = rel
	m.mu.Unlock()
	return res
}

// resolve finds the newest release that carries a signed manifest. The very
// first public releases of this repo predate the updater and have no manifest,
// so a bare /releases/latest is not enough: /releases/latest can point at one
// of those. Fall back to scanning the recent list for the first release that
// actually has both files.
func (m *Manager) resolve(ctx context.Context) (*ghRelease, *Manifest, ghAsset, error) {
	var candidates []ghRelease
	latest, err := m.releases(ctx, "/releases/latest")
	if err == nil {
		candidates = append(candidates, latest...)
	}
	if list, err2 := m.releases(ctx, "/releases?per_page=15"); err2 == nil {
		candidates = append(candidates, list...)
	}
	if len(candidates) == 0 {
		if err != nil {
			return nil, nil, ghAsset{}, err
		}
		return nil, nil, ghAsset{}, errors.New("no releases found")
	}

	var lastErr error
	for i := range candidates {
		rel := &candidates[i]
		if rel.Draft {
			continue
		}
		manAsset, ok := rel.asset(ManifestAsset)
		if !ok {
			continue
		}
		sigAsset, ok := rel.asset(SignatureAsset)
		if !ok {
			lastErr = errors.New("release " + rel.Tag + " has a manifest but no signature — refusing to use it")
			continue
		}
		man, asset, err := m.loadManifest(ctx, rel, manAsset, sigAsset)
		if err != nil {
			lastErr = err
			continue
		}
		return rel, man, asset, nil
	}
	if lastErr != nil {
		return nil, nil, ghAsset{}, lastErr
	}
	return nil, nil, ghAsset{}, errors.New("no release carries a signed update manifest yet")
}

// loadManifest downloads the two small assets, verifies the signature over the
// exact bytes, then validates every field the download step will rely on.
func (m *Manager) loadManifest(ctx context.Context, rel *ghRelease, manAsset, sigAsset ghAsset) (*Manifest, ghAsset, error) {
	manBytes, _, err := m.get(ctx, manAsset.URL, maxManifestBytes)
	if err != nil {
		return nil, ghAsset{}, err
	}
	sigBytes, _, err := m.get(ctx, sigAsset.URL, maxSignatureBytes)
	if err != nil {
		return nil, ghAsset{}, err
	}
	if err := VerifySignature(manBytes, sigBytes); err != nil {
		return nil, ghAsset{}, fmt.Errorf("release %s: %w", rel.Tag, err)
	}

	var man Manifest
	if err := json.Unmarshal(manBytes, &man); err != nil {
		return nil, ghAsset{}, fmt.Errorf("release %s: manifest is not valid JSON", rel.Tag)
	}
	if man.Version == "" || len(strings.Split(man.Version, ".")) < 2 {
		return nil, ghAsset{}, fmt.Errorf("release %s: manifest has no usable version", rel.Tag)
	}
	if man.Asset.Name == "" || man.Asset.Size <= 0 || len(man.Asset.SHA256) != 64 {
		return nil, ghAsset{}, fmt.Errorf("release %s: manifest does not describe a verifiable exe", rel.Tag)
	}
	if _, err := hex.DecodeString(man.Asset.SHA256); err != nil {
		return nil, ghAsset{}, fmt.Errorf("release %s: manifest SHA-256 is not hex", rel.Tag)
	}
	// The signed tag and the release it arrived in have to agree, or a manifest
	// could be lifted from one release into another.
	if man.Tag != "" && rel.Tag != "" && !strings.EqualFold(man.Tag, rel.Tag) {
		return nil, ghAsset{}, fmt.Errorf("release %s: manifest is for %s", rel.Tag, man.Tag)
	}

	asset, ok := rel.asset(man.Asset.Name)
	if !ok {
		return nil, ghAsset{}, fmt.Errorf("release %s does not contain %s", rel.Tag, man.Asset.Name)
	}
	if asset.Size > 0 && man.Asset.Size != asset.Size {
		return nil, ghAsset{}, fmt.Errorf("release %s: %s is %d bytes, manifest says %d", rel.Tag, man.Asset.Name, asset.Size, man.Asset.Size)
	}
	// GitHub computes the digest server-side; when the API exposes it, the
	// signed claim must match what the server actually stored.
	if d := strings.TrimSpace(asset.Digest); strings.HasPrefix(d, "sha256:") {
		if !strings.EqualFold(strings.TrimPrefix(d, "sha256:"), man.Asset.SHA256) {
			return nil, ghAsset{}, fmt.Errorf("release %s: manifest SHA-256 does not match GitHub's digest", rel.Tag)
		}
	}
	// The optional assets bundle gets the same treatment: it is only usable if
	// the release really carries it and its bytes are the ones the signature
	// covers. A bundle the release forgot to upload is a hard error rather than
	// a silently skipped folder.
	if man.Bundle != nil {
		b := *man.Bundle
		if b.Name == "" || b.Size <= 0 || len(b.SHA256) != 64 {
			return nil, ghAsset{}, fmt.Errorf("release %s: the manifest's assets bundle is not verifiable", rel.Tag)
		}
		if _, err := hex.DecodeString(b.SHA256); err != nil {
			return nil, ghAsset{}, fmt.Errorf("release %s: the bundle SHA-256 is not hex", rel.Tag)
		}
		gh, ok := rel.asset(b.Name)
		if !ok {
			return nil, ghAsset{}, fmt.Errorf("release %s does not contain the bundle %s", rel.Tag, b.Name)
		}
		if gh.Size > 0 && b.Size != gh.Size {
			return nil, ghAsset{}, fmt.Errorf("release %s: %s is %d bytes, manifest says %d", rel.Tag, b.Name, gh.Size, b.Size)
		}
		if d := strings.TrimSpace(gh.Digest); strings.HasPrefix(d, "sha256:") {
			if !strings.EqualFold(strings.TrimPrefix(d, "sha256:"), b.SHA256) {
				return nil, ghAsset{}, fmt.Errorf("release %s: the bundle SHA-256 does not match GitHub's digest", rel.Tag)
			}
		}
	}
	return &man, asset, nil
}

func (m *Manager) noteError(err error) {
	if err == nil {
		return
	}
	st := m.state()
	st["lastError"] = err.Error()
	st["checkedAt"] = time.Now().UTC().Format(time.RFC3339)
	_ = util.WriteJSON(filepath.Join(m.Dir, "state.json"), st)
}

/* -------------------------------- download --------------------------------- */

// Download streams the release exe into Dir/<version>/ and verifies it. The
// progress sink is called with phase/received/total/percent/speed/eta so the
// sheet can show a real number instead of a spinner.
func (m *Manager) Download(ctx context.Context, op string, sink Sink) map[string]any {
	m.mu.Lock()
	man, url, bundleURL := m.manifest, m.assetURL, m.bundleURL
	m.mu.Unlock()

	if man == nil || url == "" {
		// No cached check (fresh process, or the sheet opened from Settings):
		// run one now so Download can never act on a stale manifest.
		if res := m.Check(ctx, true); !b2(res["ok"]) {
			return map[string]any{"ok": false, "phase": "error", "op": op, "error": str(res["error"])}
		}
		m.mu.Lock()
		man, url, bundleURL = m.manifest, m.assetURL, m.bundleURL
		m.mu.Unlock()
		if man == nil {
			return map[string]any{"ok": false, "phase": "error", "op": op, "error": "no update is staged"}
		}
	}

	dir := filepath.Join(m.Dir, man.Version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return map[string]any{"ok": false, "phase": "error", "op": op, "error": err.Error()}
	}
	dest := filepath.Join(dir, filepath.Base(man.Asset.Name))

	emit := func(p map[string]any) {
		if sink != nil {
			p["op"] = op
			sink(p)
		}
	}
	emit(map[string]any{"phase": "start", "version": man.Version, "part": "exe", "total": man.Asset.Size})

	// The exe is the part that must land. The assets bundle is optional: a
	// release only carries one when the files beside the exe changed.
	if bad := m.fetchVerified(ctx, op, "exe", url, dest, man.Asset, emit); bad != nil {
		return bad
	}
	staged := map[string]any{
		"version": man.Version, "path": dest, "sha256": man.Asset.SHA256,
		"size": man.Asset.Size, "at": time.Now().Unix(),
	}
	if man.Bundle != nil {
		bundleDest := filepath.Join(dir, filepath.Base(man.Bundle.Name))
		if bad := m.fetchVerified(ctx, op, "assets", bundleURL, bundleDest, *man.Bundle, emit); bad != nil {
			// Half an update is not an update: unless both parts are staged and
			// verified, staged.json is never written and nothing can be applied.
			_ = os.Remove(dest)
			return bad
		}
		staged["bundle"] = bundleDest
		staged["bundleSha256"] = man.Bundle.SHA256
		staged["bundleSize"] = man.Bundle.Size
	}
	_ = util.WriteJSON(filepath.Join(m.Dir, "staged.json"), staged)

	emit(map[string]any{"phase": "done", "version": man.Version, "received": man.Asset.Size,
		"total": man.Asset.Size, "percent": 100, "sha256": man.Asset.SHA256})
	return map[string]any{"ok": true, "phase": "done", "op": op, "version": man.Version,
		"size": man.Asset.Size, "sha256": man.Asset.SHA256, "path": dest,
		"hasBundle": man.Bundle != nil}
}

// fetchVerified streams one release asset into dest and refuses to leave
// anything behind unless the bytes match the manifest. Both the exe and the
// optional assets zip go through this one path, so a partial transfer, a
// truncated response or a tampered body can never reach staged.json.
//
// It returns nil on success, or a finished result map the caller can hand
// straight back to the renderer.
func (m *Manager) fetchVerified(ctx context.Context, op, part, url, dest string, want Asset, emit func(map[string]any)) map[string]any {
	fail := func(msg string) map[string]any {
		return map[string]any{"ok": false, "phase": "error", "op": op, "part": part, "error": msg}
	}
	if url == "" {
		return fail(want.Name + " is not downloadable from this release")
	}
	staging := dest + ".part"
	_ = os.Remove(staging)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fail(err.Error())
	}
	req.Header.Set("User-Agent", "TreeClient/"+m.Current)
	resp, err := m.client().Do(req)
	if err != nil {
		return fail(err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail(fmt.Sprintf("%s answered %d", want.Name, resp.StatusCode))
	}

	f, err := os.Create(staging)
	if err != nil {
		return fail(err.Error())
	}
	total := want.Size
	if resp.ContentLength > 0 {
		total = resp.ContentLength
	}
	// A zeroed sample before the first byte lands, so the bar appears with a
	// real total instead of an empty track while the socket warms up.
	emit(map[string]any{"phase": "download", "part": part,
		"received": int64(0), "total": total, "percent": 0.0, "speed": 0.0, "eta": 0.0})

	h := sha256.New()
	buf := make([]byte, 512<<10)
	var got int64
	speed := 0.0
	lastT := time.Now()
	var lastBytes int64

	for {
		if ctx.Err() != nil {
			f.Close()
			_ = os.Remove(staging)
			return map[string]any{"ok": false, "phase": "cancelled", "op": op, "part": part, "error": "cancelled"}
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				_ = os.Remove(staging)
				return fail(werr.Error())
			}
			h.Write(buf[:n])
			got += int64(n)
			now := time.Now()
			if d := now.Sub(lastT).Seconds(); d >= 0.2 {
				inst := float64(got-lastBytes) / d
				if speed == 0 {
					speed = inst
				} else {
					speed = speed*0.72 + inst*0.28
				}
				lastT, lastBytes = now, got
				emit(map[string]any{
					"phase": "download", "part": part,
					"received": got, "total": total,
					"percent": percent(got, total), "speed": speed,
					"eta": eta(got, total, speed),
				})
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			_ = os.Remove(staging)
			return fail(rerr.Error())
		}
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = os.Remove(staging)
		return fail(err.Error())
	}
	f.Close()

	emit(map[string]any{"phase": "verify", "part": part, "received": got, "total": got, "percent": 100})

	sum := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(sum, want.SHA256) {
		_ = os.Remove(staging)
		return fail("SHA-256 mismatch on " + want.Name + " - the download is corrupt or was tampered with; nothing was installed")
	}
	if total > 0 && got != total {
		_ = os.Remove(staging)
		return fail(fmt.Sprintf("%s: expected %d bytes, received %d", want.Name, total, got))
	}
	// The verified bytes only take their real name once the hash agrees, so a
	// half-written .part can never be picked up by Apply.
	if err := os.Rename(staging, dest); err != nil {
		_ = os.Remove(staging)
		return fail(err.Error())
	}
	return nil
}

/* --------------------------------- staged ---------------------------------- */

// StagedVersion reports the version already downloaded and verified, or "".
func (m *Manager) StagedVersion() string {
	var st map[string]any
	if !util.ReadJSON(filepath.Join(m.Dir, "staged.json"), &st) {
		return ""
	}
	if !util.FileExists(str(st["path"])) {
		return ""
	}
	return str(st["version"])
}

/* ---------------------------------- apply ---------------------------------- */

// Apply writes the swap job and starts a detached copy of this exe. It does not
// touch the running file: Windows lets a running image be renamed, but the
// cleanest path is to let a second process own the whole operation.
func (m *Manager) Apply() (map[string]any, error) {
	var st map[string]any
	if !util.ReadJSON(filepath.Join(m.Dir, "staged.json"), &st) {
		return nil, errors.New("nothing has been downloaded yet")
	}
	staged, version := str(st["path"]), str(st["version"])
	if staged == "" || !util.FileExists(staged) {
		return nil, errors.New("the downloaded update is missing — download it again")
	}
	if Sum(staged) != strings.ToLower(str(st["sha256"])) {
		return nil, errors.New("the downloaded update no longer matches its hash — download it again")
	}

	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if err := writable(filepath.Dir(exe)); err != nil {
		return nil, fmt.Errorf("Tree Client cannot replace itself in %s — install it somewhere this user can write, or run the new installer", filepath.Dir(exe))
	}

	job := Job{
		ParentPID: os.Getpid(),
		Exe:       exe,
		Staged:    staged,
		Backup:    exe + ".bak",
		Health:    filepath.Join(m.Dir, "healthy"),
		Log:       filepath.Join(m.Dir, "apply.log"),
		Version:   version,
	}
	// The optional assets bundle lands in the assets folder beside the exe,
	// which is exactly where the installer puts it.
	if b := str(st["bundle"]); b != "" {
		if !util.FileExists(b) || !strings.EqualFold(Sum(b), str(st["bundleSha256"])) {
			return nil, errors.New("the bundled assets no longer match their hash - download the update again")
		}
		job.Bundle = b
		job.AssetsDir = filepath.Join(filepath.Dir(exe), "assets")
	}
	jobPath := filepath.Join(m.Dir, "job.json")
	if err := util.WriteJSON(jobPath, job); err != nil {
		return nil, err
	}
	_ = os.Remove(job.Health)

	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if err := spawnDetached(self, "--apply-update", jobPath); err != nil {
		return nil, fmt.Errorf("could not start the installer helper: %w", err)
	}
	return map[string]any{"ok": true, "version": version}, nil
}

// writable proves the directory accepts a file before the swap relies on it.
func writable(dir string) error {
	f, err := os.CreateTemp(dir, ".tc-write-*.tmp")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

/* ---------------------------------- state ---------------------------------- */

func (m *Manager) state() map[string]any {
	st := map[string]any{}
	_ = util.ReadJSON(filepath.Join(m.Dir, "state.json"), &st)
	if st == nil {
		st = map[string]any{}
	}
	return st
}

// SkippedVersion is the version the user pressed "Later" on. It persists so the
// same release does not reopen the sheet on every start; a newer release clears
// it by simply being different.
func (m *Manager) SkippedVersion() string {
	return str(m.state()["skippedVersion"])
}

// Skip records "Later" for one version.
func (m *Manager) Skip(version string) {
	st := m.state()
	st["skippedVersion"] = version
	st["skippedAt"] = time.Now().UTC().Format(time.RFC3339)
	_ = util.WriteJSON(filepath.Join(m.Dir, "state.json"), st)
}

/* --------------------------------- cleanup --------------------------------- */

// CleanStale removes what an interrupted update leaves behind — half-written
// .part files, a pre-staged .new next to the exe, a stale health marker.
//
// It refuses to touch anything while job.json exists: that file only exists
// between "the helper was started" and "the helper finished", so its presence
// means a swap may still be in flight and every one of those files is in use.
func CleanStale(dir string) {
	if dir == "" || util.FileExists(filepath.Join(dir, "job.json")) {
		return
	}
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".new")
		// A .bak with a working exe beside it is only ever left over: the
		// helper deletes it on success, and on failure it renames it back.
		if util.FileExists(exe) && util.FileExists(exe+".bak") {
			_ = os.Remove(exe + ".bak")
		}
		// Same rule for the assets folder: a .bak beside a live assets\ is a
		// leftover from a build that booted but timed out on its health marker.
		assets := filepath.Join(filepath.Dir(exe), "assets")
		if util.FileExists(assets) && util.FileExists(assets+".bak") {
			_ = os.RemoveAll(assets + ".bak")
		}
		_ = os.RemoveAll(assets + ".new")
	}
	_ = os.Remove(filepath.Join(dir, "healthy"))
	versions, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, v := range versions {
		if !v.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(dir, v.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if strings.HasSuffix(f.Name(), ".part") {
				_ = os.Remove(filepath.Join(dir, v.Name(), f.Name()))
			}
		}
	}
}

/* --------------------------------- helpers --------------------------------- */

func percent(got, total int64) float64 {
	if total <= 0 {
		return 0
	}
	p := float64(got) / float64(total) * 100
	if p > 100 {
		p = 100
	}
	return float64(int(p*10)) / 10
}

func eta(got, total int64, speed float64) float64 {
	if speed <= 0 || total <= 0 || got >= total {
		return 0
	}
	return float64(total-got) / speed
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func b2(v any) bool {
	b, _ := v.(bool)
	return b
}

// Sum is the lowercase hex SHA-256 of a file.
func Sum(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}
