package updater

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// buildZip writes a real zip so the extraction path is exercised by the same
// stdlib that will read it in production.
func buildZip(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	for name, body := range files {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatalf("zip entry %s: %v", name, err)
		}
		if _, err := entry.Write([]byte(body)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
}

func TestExtractZipWritesEveryEntry(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "assets.zip")
	buildZip(t, src, map[string]string{
		"icon.png":          "png bytes",
		"fonts/inter.woff2": "font bytes",
	})

	out := filepath.Join(dir, "assets")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractZip(src, out); err != nil {
		t.Fatalf("extract: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(out, "icon.png"))
	if err != nil || string(b) != "png bytes" {
		t.Fatalf("icon.png = %q, %v", b, err)
	}
	b, err = os.ReadFile(filepath.Join(out, "fonts", "inter.woff2"))
	if err != nil || string(b) != "font bytes" {
		t.Fatalf("nested file = %q, %v", b, err)
	}
}

// A zip that tries to climb out of the assets folder must be refused outright,
// not partially applied with the escape silently skipped.
func TestExtractZipRefusesTraversal(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "evil.zip")
	buildZip(t, src, map[string]string{
		"../escaped.txt": "should never land",
		"ok.txt":         "fine",
	})
	out := filepath.Join(dir, "assets")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractZip(src, out); err == nil {
		t.Fatalf("a traversal entry was accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "escaped.txt")); err == nil {
		t.Fatalf("a traversal entry was written outside the assets folder")
	}
}

// Some Windows archivers write backslashes into the entry names. They still
// have to unpack into the right nested folder.
func TestExtractZipAcceptsBackslashEntries(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "assets.zip")
	buildZip(t, src, map[string]string{
		`fonts\inter.woff2`: "font bytes",
	})
	out := filepath.Join(dir, "assets")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractZip(src, out); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "fonts", "inter.woff2")); err != nil || string(b) != "font bytes" {
		t.Fatalf("backslash entry = %q, %v", b, err)
	}
}

func TestExtractZipRejectsNonZip(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "assets.zip")
	if err := os.WriteFile(src, []byte("this is not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := extractZip(src, filepath.Join(dir, "assets")); err == nil {
		t.Fatalf("a non-zip was accepted")
	}
}
