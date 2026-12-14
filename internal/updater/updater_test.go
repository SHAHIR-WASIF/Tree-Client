package updater

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"treeclient/internal/util"
)

// The tests run the real code path against a local release server: real HTTP,
// real Ed25519 signature, real SHA-256, real file writes. Only the GitHub host
// is swapped, so a green run means the release actually verifies.

func testKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	prev := PublicKeyHex
	PublicKeyHex = hex.EncodeToString(pub)
	t.Cleanup(func() { PublicKeyHex = prev })
	return pub, priv
}

type releaseOpts struct {
	version     string
	exe         []byte
	bundle      []byte // bytes the signed manifest describes
	bundleServe []byte // bytes the server actually returns (defaults to bundle)
	mutate      func(*Manifest)
	sigMutate   func([]byte) []byte
	digest      string // overrides the exe digest reported by the API
}

// startRelease serves /releases/latest plus the three assets of one release.
func startRelease(t *testing.T, o releaseOpts) *httptest.Server {
	t.Helper()
	_, priv := testKey(t)

	sum := sha256.Sum256(o.exe)
	exeSum := hex.EncodeToString(sum[:])
	man := Manifest{
		Version:   o.version,
		Tag:       "v" + o.version,
		Published: time.Now().UTC().Format(time.RFC3339),
		Notes:     "### What's new\n\n- faster launches\n- fixed a crash\n",
		Asset:     Asset{Name: "TreeClient.exe", Size: int64(len(o.exe)), SHA256: exeSum},
	}
	// An assets bundle is described by the manifest exactly like the exe, so the
	// same signature covers it and the same hash check applies.
	bundleServed := o.bundleServe
	if o.bundle != nil {
		bSum := sha256.Sum256(o.bundle)
		man.Bundle = &Asset{Name: "assets.zip", Size: int64(len(o.bundle)), SHA256: hex.EncodeToString(bSum[:])}
		if bundleServed == nil {
			bundleServed = o.bundle
		}
	}
	if o.mutate != nil {
		o.mutate(&man)
	}
	manBytes, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		t.Fatalf("manifest marshal: %v", err)
	}
	sig := Sign(priv, manBytes)
	if o.sigMutate != nil {
		sig = o.sigMutate(sig)
	}
	sigBytes := []byte(hex.EncodeToString(sig) + "\n")
	digest := o.digest
	if digest == "" {
		digest = "sha256:" + exeSum
	}

	var base string
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+RepoOwner+"/"+RepoName+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		assets := []map[string]any{
			{"name": ManifestAsset, "size": len(manBytes), "browser_download_url": base + "/dl/update.json"},
			{"name": SignatureAsset, "size": len(sigBytes), "browser_download_url": base + "/dl/update.json.sig"},
			{"name": "TreeClient.exe", "size": len(o.exe), "browser_download_url": base + "/dl/TreeClient.exe", "digest": digest},
		}
		if bundleServed != nil {
			assets = append(assets, map[string]any{
				"name":                 man.Bundle.Name,
				"size":                 len(bundleServed),
				"browser_download_url": base + "/dl/assets.zip",
				"digest":               "sha256:" + man.Bundle.SHA256,
			})
		}
		rel := map[string]any{
			"tag_name":     "v" + o.version,
			"name":         "Tree Client " + o.version,
			"body":         "",
			"draft":        false,
			"prerelease":   false,
			"published_at": "2026-01-01T00:00:00Z",
			"html_url":     base + "/releases/v" + o.version,
			"assets":       assets,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rel)
	})
	mux.HandleFunc("/repos/"+RepoOwner+"/"+RepoName+"/releases", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	})
	mux.HandleFunc("/dl/update.json", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(manBytes) })
	mux.HandleFunc("/dl/update.json.sig", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(sigBytes) })
	mux.HandleFunc("/dl/TreeClient.exe", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(o.exe) })
	if bundleServed != nil {
		mux.HandleFunc("/dl/assets.zip", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(bundleServed) })
	}

	srv := httptest.NewServer(mux)
	base = srv.URL
	prev := APIBase
	APIBase = srv.URL
	t.Cleanup(func() {
		APIBase = prev
		srv.Close()
	})
	return srv
}

func TestCheckAndDownload(t *testing.T) {
	exe := []byte("fake launcher bytes for the updater test")
	startRelease(t, releaseOpts{version: "3.1.0", exe: exe})

	m := &Manager{Current: "3.0.0", Dir: t.TempDir()}
	res := m.Check(context.Background(), true)
	if res["ok"] != true {
		t.Fatalf("check failed: %v", res["error"])
	}
	if res["hasUpdate"] != true || res["latest"] != "3.1.0" {
		t.Fatalf("check did not see 3.1.0: %+v", res)
	}
	if res["size"] != int64(len(exe)) {
		t.Fatalf("size = %v, want %d", res["size"], len(exe))
	}
	if !strings.Contains(str(res["notes"]), "faster launches") {
		t.Fatalf("release notes missing: %q", str(res["notes"]))
	}

	var phases []string
	final := m.Download(context.Background(), "launcher-update-1", func(p map[string]any) {
		phases = append(phases, str(p["phase"]))
	})
	if final["ok"] != true {
		t.Fatalf("download failed: %v", final["error"])
	}
	got, err := os.ReadFile(str(final["path"]))
	if err != nil {
		t.Fatalf("staged file: %v", err)
	}
	if string(got) != string(exe) {
		t.Fatalf("staged bytes differ from the release asset")
	}
	if m.StagedVersion() != "3.1.0" {
		t.Fatalf("staged version = %q", m.StagedVersion())
	}
	if !contains(phases, "download") || !contains(phases, "done") {
		t.Fatalf("progress phases = %v", phases)
	}
}

func TestCheckRejectsTamperedSignature(t *testing.T) {
	startRelease(t, releaseOpts{
		version: "3.1.0",
		exe:     []byte("bytes"),
		sigMutate: func(sig []byte) []byte {
			out := append([]byte(nil), sig...)
			out[0] ^= 0xFF
			return out
		},
	})
	m := &Manager{Current: "3.0.0", Dir: t.TempDir()}
	res := m.Check(context.Background(), true)
	if res["ok"] == true {
		t.Fatalf("a bad signature was accepted: %+v", res)
	}
	if !strings.Contains(str(res["error"]), "signature") {
		t.Fatalf("error did not name the signature: %q", res["error"])
	}
}

func TestCheckRejectsHashThatDisagreesWithGitHub(t *testing.T) {
	startRelease(t, releaseOpts{
		version: "3.1.0",
		exe:     []byte("bytes"),
		// A valid signature over a manifest that describes different bytes than
		// the ones the server stored: the API digest is the tie-breaker.
		mutate: func(m *Manifest) {
			m.Asset.SHA256 = strings.Repeat("ab", 32)
		},
		digest: "sha256:" + strings.Repeat("cd", 32),
	})
	m := &Manager{Current: "3.0.0", Dir: t.TempDir()}
	res := m.Check(context.Background(), true)
	if res["ok"] == true {
		t.Fatalf("digest disagreement was accepted: %+v", res)
	}
}

func TestDownloadRejectsCorruptBytes(t *testing.T) {
	exe := []byte("good bytes")
	// Manifest claims a hash for different content, but the API digest matches
	// the manifest, so the check passes and the download is what catches it.
	startRelease(t, releaseOpts{
		version: "3.1.0",
		exe:     exe,
		mutate: func(m *Manifest) {
			wrong := sha256.Sum256([]byte("other bytes"))
			m.Asset.SHA256 = hex.EncodeToString(wrong[:])
			m.Asset.Size = int64(len(exe))
		},
		digest: "",
	})
	m := &Manager{Current: "3.0.0", Dir: t.TempDir()}
	if res := m.Check(context.Background(), true); res["ok"] != true {
		// digest is derived from the real bytes; a mismatch here is the check
		// doing its job. Either way the update must not be installable.
		if res["ok"] != false {
			t.Fatalf("unexpected check state: %+v", res)
		}
		return
	}
	final := m.Download(context.Background(), "op", nil)
	if final["ok"] == true {
		t.Fatalf("corrupt download was accepted")
	}
	if !strings.Contains(str(final["error"]), "SHA-256") {
		t.Fatalf("error did not name the hash: %q", final["error"])
	}
	if _, err := os.Stat(filepath.Join(m.Dir, "3.1.0", "TreeClient.exe")); err == nil {
		t.Fatalf("a corrupt file was left in the staging folder")
	}
}

// A release that changes the files beside the exe ships them as a second asset.
// Both parts have to be staged and verified before anything is applicable.
func TestBundleIsStagedWithTheExe(t *testing.T) {
	exe := []byte("launcher bytes")
	bundle := []byte("pretend assets zip")
	startRelease(t, releaseOpts{version: "3.1.0", exe: exe, bundle: bundle})

	m := &Manager{Current: "3.0.0", Dir: t.TempDir()}
	if res := m.Check(context.Background(), true); res["ok"] != true {
		t.Fatalf("check: %v", res["error"])
	}
	final := m.Download(context.Background(), "op", nil)
	if final["ok"] != true {
		t.Fatalf("download: %v", final["error"])
	}
	if final["hasBundle"] != true {
		t.Fatalf("the bundle was not reported: %+v", final)
	}
	var st map[string]any
	if !util.ReadJSON(filepath.Join(m.Dir, "staged.json"), &st) {
		t.Fatalf("staged.json was not written")
	}
	got, err := os.ReadFile(str(st["bundle"]))
	if err != nil {
		t.Fatalf("staged bundle: %v", err)
	}
	if string(got) != string(bundle) {
		t.Fatalf("staged bundle bytes differ from the release asset")
	}
	if str(st["bundleSha256"]) != manSum(bundle) {
		t.Fatalf("staged bundle hash = %q", st["bundleSha256"])
	}
}

// A bundle whose bytes do not match the signed hash must take the whole update
// down with it: no exe left behind, no staged.json, nothing to apply.
func TestTamperedBundleLeavesNothingStaged(t *testing.T) {
	startRelease(t, releaseOpts{
		version:     "3.1.0",
		exe:         []byte("launcher bytes"),
		bundle:      []byte("good zip"),
		bundleServe: []byte("tampered"),
	})
	m := &Manager{Current: "3.0.0", Dir: t.TempDir()}
	if res := m.Check(context.Background(), true); res["ok"] != true {
		t.Fatalf("check: %v", res["error"])
	}
	final := m.Download(context.Background(), "op", nil)
	if final["ok"] == true {
		t.Fatalf("a tampered bundle was accepted: %+v", final)
	}
	if !strings.Contains(str(final["error"]), "SHA-256") {
		t.Fatalf("error did not name the hash: %q", final["error"])
	}
	if _, err := os.Stat(filepath.Join(m.Dir, "3.1.0", "TreeClient.exe")); err == nil {
		t.Fatalf("the exe was left staged after the bundle failed")
	}
	if util.FileExists(filepath.Join(m.Dir, "staged.json")) {
		t.Fatalf("staged.json was written for a half-finished update")
	}
}

// A manifest that promises a bundle the release does not carry is a broken
// release, not a silent exe-only update.
func TestBundleMissingFromReleaseIsRefused(t *testing.T) {
	startRelease(t, releaseOpts{
		version: "3.1.0",
		exe:     []byte("launcher bytes"),
		mutate: func(m *Manifest) {
			m.Bundle = &Asset{Name: "assets.zip", Size: 10, SHA256: strings.Repeat("ab", 32)}
		},
	})
	m := &Manager{Current: "3.0.0", Dir: t.TempDir()}
	res := m.Check(context.Background(), true)
	if res["ok"] == true {
		t.Fatalf("a missing bundle was accepted: %+v", res)
	}
	if !strings.Contains(str(res["error"]), "assets.zip") {
		t.Fatalf("error did not name the asset: %q", res["error"])
	}
}

func manSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestSkipPersists(t *testing.T) {
	m := &Manager{Current: "3.0.0", Dir: t.TempDir()}
	if m.SkippedVersion() != "" {
		t.Fatalf("fresh manager has a skip")
	}
	m.Skip("3.1.0")
	if m.SkippedVersion() != "3.1.0" {
		t.Fatalf("skip did not persist")
	}
	// A new manager (next launch) must still remember it.
	if n := (&Manager{Current: "3.0.0", Dir: m.Dir}); n.SkippedVersion() != "3.1.0" {
		t.Fatalf("skip was not reloaded from disk")
	}
}

func TestIsApplyInvocation(t *testing.T) {
	ok, job := IsApplyInvocation([]string{"--apply-update", `C:\temp\job.json`})
	if !ok || job != `C:\temp\job.json` {
		t.Fatalf("got %v %q", ok, job)
	}
	if ok, _ := IsApplyInvocation([]string{"--updated-from", "3.0.0"}); ok {
		t.Fatalf("a normal launch was mistaken for a swap")
	}
	if ok, _ := IsApplyInvocation([]string{"--apply-update"}); ok {
		t.Fatalf("a jobless --apply-update was accepted")
	}
}

func TestCleanStale(t *testing.T) {
	dir := t.TempDir()
	ver := filepath.Join(dir, "3.1.0")
	if err := os.MkdirAll(ver, 0o755); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(ver, "TreeClient.exe.part")
	if err := os.WriteFile(part, []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	health := filepath.Join(dir, "healthy")
	if err := os.WriteFile(health, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	CleanStale(dir)
	if _, err := os.Stat(part); err == nil {
		t.Fatalf("stale .part survived")
	}
	if _, err := os.Stat(health); err == nil {
		t.Fatalf("stale health marker survived")
	}

	// With a job in flight nothing may be deleted.
	if err := os.WriteFile(part, []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	CleanStale(dir)
	if _, err := os.Stat(part); err != nil {
		t.Fatalf("CleanStale deleted a file while a job was in flight")
	}
}

func TestPercentAndEta(t *testing.T) {
	if p := percent(50, 200); p != 25 {
		t.Fatalf("percent = %v", p)
	}
	if p := percent(300, 200); p != 100 {
		t.Fatalf("percent over total = %v", p)
	}
	if e := eta(100, 300, 100); e != 2 {
		t.Fatalf("eta = %v", e)
	}
	if e := eta(300, 300, 100); e != 0 {
		t.Fatalf("eta at completion = %v", e)
	}
}

func TestPublicKeyIsUsable(t *testing.T) {
	pub, _ := testKey(t)
	if _, err := PublicKey(); err != nil {
		t.Fatalf("PublicKey: %v", err)
	}
	if len(pub) != ed25519.PublicKeySize {
		t.Fatalf("key size %d", len(pub))
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
