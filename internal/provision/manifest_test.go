package provision

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeModJar(t *testing.T, dir, name, id string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	w, err := zw.Create("fabric.mod.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(`{"schemaVersion":1,"id":"` + id + `","version":"1.0.0"}`)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

// Duplicates are a warning (medium), not a launch block: two cloth-config
// jars on disk must not stop a launch whose dependencies all resolve.
func TestVerifyDuplicateIsMediumNotBlocking(t *testing.T) {
	dir := t.TempDir()
	mods := filepath.Join(dir, "mods")
	writeModJar(t, mods, "dupmod-a.jar", "dupmod")
	writeModJar(t, mods, "dupmod-b.jar", "dupmod")

	report := Verify(dir, 21)
	if !report.OK {
		t.Fatalf("duplicate-only problems must not fail verification: %+v", report.Problems)
	}
	found := false
	for _, p := range report.Problems {
		if p.Kind == "duplicate" && p.Level == "medium" && strings.Contains(p.Text, "dupmod") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no medium duplicate problem in %+v", report.Problems)
	}

	// Removing one copy clears the warning too (fingerprint cache must not
	// go stale).
	if err := os.Remove(filepath.Join(mods, "dupmod-b.jar")); err != nil {
		t.Fatal(err)
	}
	if again := Verify(dir, 21); len(again.Problems) != 0 {
		t.Fatalf("expected clean verify after removing duplicate, got %+v", again.Problems)
	}
}

// A dependency satisfied only by a jar nested inside another jar (the
// Fabric API module pattern) must not read as missing.
func TestVerifyNestedJarSatisfiesDependency(t *testing.T) {
	dir := t.TempDir()
	mods := filepath.Join(dir, "mods")
	if err := os.MkdirAll(mods, 0o755); err != nil {
		t.Fatal(err)
	}

	// Inner jar bytes: the would-be module.
	var inner bytes.Buffer
	izw := zip.NewWriter(&inner)
	iw, err := izw.Create("fabric.mod.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := iw.Write([]byte(`{"schemaVersion":1,"id":"depmod","version":"1.0.0"}`)); err != nil {
		t.Fatal(err)
	}
	if err := izw.Close(); err != nil {
		t.Fatal(err)
	}

	// Parent jar bundling it under META-INF/jars.
	f, err := os.Create(filepath.Join(mods, "parentmod.jar"))
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	pw, err := zw.Create("fabric.mod.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pw.Write([]byte(`{"schemaVersion":1,"id":"parentmod","version":"1.0.0","jars":[{"file":"META-INF/jars/depmod-1.0.jar"}]}`)); err != nil {
		t.Fatal(err)
	}
	nw, err := zw.Create("META-INF/jars/depmod-1.0.jar")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nw.Write(inner.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Child depends on the nested-only id.
	writeModJarWithDepends(t, mods, "childmod.jar", "childmod", "depmod")

	report := Verify(dir, 21)
	for _, p := range report.Problems {
		if p.Kind == "missing-dependency" {
			t.Fatalf("nested-provided dependency reported missing: %+v", report.Problems)
		}
	}
	if !report.OK {
		t.Fatalf("expected clean verify, got %+v", report.Problems)
	}
}

func writeModJarWithDepends(t *testing.T, dir, name, id, dep string) {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	w, err := zw.Create("fabric.mod.json")
	if err != nil {
		t.Fatal(err)
	}
	body := `{"schemaVersion":1,"id":"` + id + `","version":"1.0.0","depends":{"` + dep + `":">=1"}}`
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}
