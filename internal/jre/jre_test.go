package jre

import "testing"

func TestParseVersionStillWorks(t *testing.T) {
	major, label, ok := ParseVersion("openjdk version \"21.0.12\" 2025-07-15 LTS\nOpenJDK Runtime")
	if !ok || major != 21 || label == "" {
		t.Fatalf("ParseVersion = %d %q %v", major, label, ok)
	}
	major, _, ok = ParseVersion("java version \"1.8.0_392\"")
	if !ok || major != 8 {
		t.Fatalf("legacy ParseVersion = %d %v, want 8", major, ok)
	}
}

func TestParseReleaseFile(t *testing.T) {
	content := "IMPLEMENTOR=\"Eclipse Adoptium\"\nJAVA_VERSION=\"25.0.5\"\nJAVA_VERSION_DATE=\"2025-10-21\"\n"
	major, label, ok := parseReleaseFile(content)
	if !ok || major != 25 {
		t.Fatalf("parseReleaseFile = %d %q %v", major, label, ok)
	}
	if label != "Eclipse Adoptium 25.0.5" {
		t.Fatalf("label = %q", label)
	}
	if _, _, ok := parseReleaseFile("IMPLEMENTOR=\"Nobody\"\n"); ok {
		t.Fatal("release file without JAVA_VERSION must not parse")
	}
}
