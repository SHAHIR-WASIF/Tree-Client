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

// WebBase is a variable, not a constant, so the tests can point the whole
// updater at a local release server and exercise signature verification,
// manifest resolution and download hashing end to end.
//
// The web host (github.com), not the API host: resolving "the latest release"
// through the anonymous API burned the shared 60-requests/hour/IP quota and
// made checks slow or outright refused on busy networks. The /releases/latest
// web redirect answers the same question with no quota at all, and the signed
// manifest — fetched from the redirect target — remains the trust root.
var WebBase = "https://github.com"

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

/* ------------------------------ release lookup ------------------------------ */

// tagFromPath pulls the tag out of a release URL path
// (/OWNER/REPO/releases/tag/vX.Y.Z/...). The /releases/latest/download redirect
// lands there, which is how the newest tag is learned without the API.
func tagFromPath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if s == "tag" && i+1 < len(parts) && parts[i+1] != "" {
			return parts[i+1]
		}
	}
	return ""
}

// downloadTagFromPath pulls the tag out of a download URL path
// (/OWNER/REPO/releases/download/<tag>/<asset>) — the hop the latest-download
// redirect actually passes through on GitHub.
func downloadTagFromPath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if s == "download" && i+1 < len(parts) && parts[i+1] != "" {
			return parts[i+1]
		}
	}
	return ""
}

func downloadURL(tag, name string) string {
	return WebBase + "/" + RepoOwner + "/" + RepoName + "/releases/download/" + tag + "/" + name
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
}

func (m *Manager) client() *http.Client {
	if m.Client != nil {
		return m.Client
	}
	return &http.Client{Timeout: 90 * time.Second}
}

// downloadClient streams release assets. It deliberately has no total
// timeout: a 16 MB exe on a slow link takes longer than any sane request
// budget, and the caller's context is what bounds the transfer.
func (m *Manager) downloadClient() *http.Client {
	if m.Client != nil {
		return m.Client
	}
	return &http.Client{}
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

	tag, man, assetURL, bundleURL, err := m.resolve(ctx)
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
	res["tag"] = tag
	res["hasUpdate"] = newer
	res["skipped"] = skipped
	res["notes"] = man.Notes
	res["publishedAt"] = man.Published
	res["size"] = man.Asset.Size
	res["sha256"] = man.Asset.SHA256
	res["asset"] = man.Asset.Name
	res["releaseUrl"] = WebBase + "/" + RepoOwner + "/" + RepoName + "/releases/tag/" + tag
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
	m.assetURL = assetURL
	m.bundleURL = bundleURL
	m.mu.Unlock()
	return res
}

// resolve finds the newest release that carries a signed manifest without
// touching the GitHub API. /releases/latest/download/update.json redirects to
// the newest release's asset (or 404s when that release predates the updater),
// and the redirect target names the tag. The manifest bytes come straight from
// that response; the signature is fetched from the same tag. Two small
// requests, no anonymous-API quota, nothing to rate-limit.
func (m *Manager) resolve(ctx context.Context) (string, *Manifest, string, string, error) {
	repoPath := "/" + RepoOwner + "/" + RepoName
	manURL := WebBase + repoPath + "/releases/latest/download/" + ManifestAsset

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manURL, nil)
	if err != nil {
		return "", nil, "", "", err
	}
	req.Header.Set("User-Agent", "TreeClient/"+m.Current)
	// The tag rides the first redirect, not the final CDN URL: capture it hop
	// by hop (/releases/download/<tag>/... on real GitHub; signed CDN URLs
	// carry neither /tag/ nor /download/).
	tag := ""
	client := *m.client()
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if tag == "" {
			tag = tagFromPath(r.URL.Path)
		}
		if tag == "" {
			tag = downloadTagFromPath(r.URL.Path)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil, "", "", errors.New("the latest release carries no signed update manifest yet")
	}
	if resp.StatusCode != http.StatusOK {
		return "", nil, "", "", fmt.Errorf("GitHub answered %d while looking for the latest release", resp.StatusCode)
	}
	if tag == "" && resp.Request != nil {
		tag = tagFromPath(resp.Request.URL.Path)
	}
	if tag == "" && resp.Request != nil {
		tag = downloadTagFromPath(resp.Request.URL.Path)
	}
	if tag == "" {
		return "", nil, "", "", errors.New("could not tell which release is the latest one")
	}
	manBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return "", nil, "", "", err
	}
	if int64(len(manBytes)) > maxManifestBytes {
		return "", nil, "", "", errors.New("the update manifest is larger than expected")
	}

	sigBytes, _, err := m.get(ctx, downloadURL(tag, SignatureAsset), maxSignatureBytes)
	if err != nil {
		return "", nil, "", "", err
	}
	if err := VerifySignature(manBytes, sigBytes); err != nil {
		return "", nil, "", "", fmt.Errorf("release %s: %w", tag, err)
	}

	var man Manifest
	if err := json.Unmarshal(manBytes, &man); err != nil {
		return "", nil, "", "", fmt.Errorf("release %s: manifest is not valid JSON", tag)
	}
	if man.Version == "" || len(strings.Split(man.Version, ".")) < 2 {
		return "", nil, "", "", fmt.Errorf("release %s: manifest has no usable version", tag)
	}
	if man.Asset.Name == "" || man.Asset.Size <= 0 || len(man.Asset.SHA256) != 64 {
		return "", nil, "", "", fmt.Errorf("release %s: manifest does not describe a verifiable exe", tag)
	}
	if _, err := hex.DecodeString(man.Asset.SHA256); err != nil {
		return "", nil, "", "", fmt.Errorf("release %s: manifest SHA-256 is not hex", tag)
	}
	// The signed tag and the release it arrived in have to agree, or a manifest
	// could be lifted from one release into another.
	if man.Tag != "" && !strings.EqualFold(man.Tag, tag) {
		return "", nil, "", "", fmt.Errorf("release %s: manifest is for %s", tag, man.Tag)
	}
	assetURL := downloadURL(tag, man.Asset.Name)
	bundleURL := ""
	if man.Bundle != nil {
		b := *man.Bundle
		if b.Name == "" || b.Size <= 0 || len(b.SHA256) != 64 {
			return "", nil, "", "", fmt.Errorf("release %s: the manifest's assets bundle is not verifiable", tag)
		}
		if _, err := hex.DecodeString(b.SHA256); err != nil {
			return "", nil, "", "", fmt.Errorf("release %s: the bundle SHA-256 is not hex", tag)
		}
		bundleURL = downloadURL(tag, b.Name)
	}
	return tag, &man, assetURL, bundleURL, nil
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
	resp, err := m.downloadClient().Do(req)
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

// ClearStaged drops a staged download and its record. The boot path uses it
// when staged bytes no longer verify, so the same broken staging is not
// retried on every launch.
func (m *Manager) ClearStaged() {
	var st map[string]any
	if util.ReadJSON(filepath.Join(m.Dir, "staged.json"), &st) {
		if p := str(st["path"]); p != "" {
			_ = os.Remove(p)
			_ = os.Remove(filepath.Dir(p)) // only succeeds when empty
		}
		if b := str(st["bundle"]); b != "" {
			_ = os.Remove(b)
		}
	}
	_ = os.Remove(filepath.Join(m.Dir, "staged.json"))
}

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
	// A staged.json whose exe is gone points at nothing (the helper removes
	// both on success; this covers a crash between the two).
	var staged map[string]any
	if util.ReadJSON(filepath.Join(dir, "staged.json"), &staged) {
		if p := str(staged["path"]); p == "" || !util.FileExists(p) {
			_ = os.Remove(filepath.Join(dir, "staged.json"))
		}
	}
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
		_ = os.Remove(filepath.Join(dir, v.Name())) // only succeeds when empty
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
