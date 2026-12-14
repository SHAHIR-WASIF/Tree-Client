package mc

import (
	"os"
	"path/filepath"
	"testing"
)

// Mojang writes plain arguments as bare strings ("--username") and gated ones
// as objects. A string entry failing to decode once made every version look
// missing at preflight even though the file was on disk.
func TestResolveVersionStringAndObjectArgs(t *testing.T) {
	dir := t.TempDir()
	write := func(id, body string) {
		p := VersionPath(dir, id)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("1.0", `{
		"id": "1.0",
		"mainClass": "net.minecraft.client.main.Main",
		"type": "release",
		"assetIndex": {"id": "5"},
		"javaVersion": {"majorVersion": 21},
		"libraries": [],
		"arguments": {
			"game": ["--username", {"rules": [{"action": "allow"}], "value": ["--demo"]}],
			"jvm": ["-Xss1M", {"rules": [{"action": "allow", "os": {"name": "windows"}}], "value": "-Djava.library.path=${natives_directory}"}]
		}
	}`)
	write("1.0-fab", `{
		"id": "1.0-fab",
		"inheritsFrom": "1.0",
		"mainClass": "net.fabricmc.loader.impl.launch.knot.KnotClient",
		"type": "release",
		"libraries": [],
		"arguments": {"game": [], "jvm": ["-DFabricMcEmu= net.minecraft.client.main.Main "]}
	}`)

	v, err := ResolveVersion(dir, "1.0-fab")
	if err != nil {
		t.Fatalf("ResolveVersion: %v", err)
	}
	if v.MainClass != "net.fabricmc.loader.impl.launch.knot.KnotClient" {
		t.Errorf("mainClass = %q, want KnotClient", v.MainClass)
	}
	if v.Jar != "1.0" {
		t.Errorf("jar = %q, want inherited folder 1.0", v.Jar)
	}
	if len(v.Arguments.Game) != 2 || len(v.Arguments.JVM) != 3 {
		t.Fatalf("args game=%d jvm=%d, want 2 and 3", len(v.Arguments.Game), len(v.Arguments.JVM))
	}
	if got := v.Arguments.Game[0].Value; got != "--username" {
		t.Errorf("string arg decoded as %#v, want --username", got)
	}
	if len(v.Arguments.Game[1].Rules) != 1 {
		t.Errorf("object arg rules = %v, want 1 rule", v.Arguments.Game[1].Rules)
	}
	if got := ExpandEntryList(v.Arguments.Game); len(got) != 2 || got[0] != "--username" || got[1] != "--demo" {
		t.Errorf("expanded game args = %v", got)
	}
}
