// Package lowspec is the pure-Go port of lowspec.js.
//
// These are performance switches only. Nothing here touches what the player
// sees: no render distance, no graphics mode, no particles, no clouds, no
// smooth-lighting or shader overrides. A fresh instance opens on Minecraft's
// own Video Settings defaults, and whatever the player changes is theirs.
//
// Two safety rules carried over verbatim:
//   - options.txt / .properties files are MERGED. Only the keys in the preset
//     are written; keybinds, chat, video settings and pack overrides are kept
//     exactly as the game or pack left them.
//   - JSON configs are deep-merged the same way. Every mod here parses with
//     Gson/Properties and silently ignores unknown keys, so a preset key that
//     does not exist in the installed mod version is a harmless no-op.
package lowspec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SODIUM_LOW leaves the quality block alone on purpose: clouds, leaves,
// vignette and smooth lighting stay wherever the player leaves them.
var SODIUM_LOW = map[string]any{
	"advanced": map[string]any{
		"use_persistent_mapping": true,
	},
	"performance": map[string]any{
		"always_defer_chunk_updates":   true,
		"animate_only_visible_textures": true,
		"use_entity_culling":            true,
		"use_fog_occlusion":             true,
		"use_block_face_culling":        true,
	},
}

// IMMEDIATELY_FAST_LOW is the whole file, so it is merged key by key.
var IMMEDIATELY_FAST_LOW = map[string]any{
	"enabled":         true,
	"hud_batching":    true,
	"entity_batching": true,
	"text_batching":   true,
	"map_atlas":       true,
}

// MODERNFIX_LOW is a .properties file, merged by key.
var MODERNFIX_LOW = map[string]string{
	"mixin.perf.dedupe_multipart_models": "true",
	"mixin.perf.faster_texture_stitching": "true",
	"mixin.perf.thread_priorities":        "true",
	"mixin.perf.cache_model_materials":    "true",
}

// MORE_CULLING_LOW_TOML is seeded only when the pack did not ship its own
// config, so pack overrides always win.
const MORE_CULLING_LOW_TOML = "[config]\nentityCulling = true\nblockEntityCulling = true\n"

// TREECLIENT_DEFAULTS forces the heavy/annoying features off for every fresh
// instance. Merged, never overwritten: pack-shipped values for anything else
// survive, and the mod ignores unknown keys.
var TREECLIENT_DEFAULTS = map[string]any{
	"client": map[string]any{
		"menuBlur": false,
	},
	"mods": map[string]any{
		// damage tint (red armor flash)
		"armortint": map[string]any{"enabled": false},
		// music player off + no autoplay
		"music": map[string]any{"enabled": false, "settings": map[string]any{"autoplay": false}},
		// destruction/explosion particles stay hidden, crits stay visible
		"particles": map[string]any{
			"enabled":  true,
			"settings": map[string]any{"show_crits": true, "show_sweep": true, "hide_explosions": true, "hide_other": true},
		},
	},
}

// Options is the optional input to Apply.
type Options struct {
	Log  func(line, kind string)
	Lang string
}

var reLang = regexp.MustCompile(`^[a-z]{2,3}_[a-z]{2}$`)

// rePropLine matches options.txt / .properties "key:value" only when the key
// cannot start with a comment character or whitespace and holds no colon.
var rePropLine = regexp.MustCompile(`^([^:#=\s][^:]*):(.*)$`)

// Apply writes the presets under mcRoot and returns the relative paths it
// touched. A file that cannot be written is a warn line, never a failure —
// instance creation continues with whatever the game ships.
func Apply(mcRoot string, opt Options) []string {
	logw := func(line, kind string) {
		if opt.Log != nil {
			opt.Log(line, kind)
		}
	}
	written := []string{}
	put := func(rel string, fn func(string) error) {
		full := filepath.Join(mcRoot, filepath.FromSlash(rel))
		if err := fn(full); err != nil {
			logw("Perf defaults: could not write "+rel+" ("+err.Error()+").", "warn")
			return
		}
		written = append(written, rel)
	}

	/* The only game option the launcher sets is the language the player chose
	   during first-run setup. Everything else in options.txt is left for
	   Minecraft to create with its own defaults. */
	lang := strings.TrimSpace(opt.Lang)
	if reLang.MatchString(lang) {
		put("options.txt", func(f string) error {
			return mergePropsFile(f, map[string]string{"lang": lang})
		})
	}

	put("config/sodium/options.json", func(f string) error { return mergeJSONFile(f, SODIUM_LOW) })
	put("config/sodium-options.json", func(f string) error { return mergeJSONFile(f, SODIUM_LOW) })
	put("config/immediatelyfast/config.json", func(f string) error { return mergeJSONFile(f, IMMEDIATELY_FAST_LOW) })
	put("config/immediatelyfast.json", func(f string) error { return mergeJSONFile(f, IMMEDIATELY_FAST_LOW) })
	put("config/modernfix-mixins.properties", func(f string) error { return mergePropsFile(f, MODERNFIX_LOW) })

	put("config/treeclient/treeclient.json", func(f string) error {
		cur := readJSONObject(f)
		return writeJSONFile(f, MergeDeep(cur, TREECLIENT_DEFAULTS))
	})

	put("config/moreculling.toml", func(f string) error {
		if _, err := os.Stat(f); err == nil {
			return nil // pack shipped its own config — leave it alone
		}
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return err
		}
		return os.WriteFile(f, []byte(MORE_CULLING_LOW_TOML), 0o644)
	})

	line := "nothing"
	if len(written) > 0 {
		line = strings.Join(written, ", ")
	}
	logw("Perf defaults: "+line+" — performance toggles only, video settings stay at Minecraft defaults.", "sys")
	return written
}

// MergeDeep merges preset into base with the preset winning. Objects merge
// recursively; everything else (scalars, arrays, nil) replaces.
func MergeDeep(base, preset map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range preset {
		if pk, ok := v.(map[string]any); ok {
			if bk, ok := out[k].(map[string]any); ok {
				out[k] = MergeDeep(bk, pk)
				continue
			}
		}
		out[k] = v
	}
	return out
}

func readJSONObject(file string) map[string]any {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(data, &out) != nil {
		return nil
	}
	return out
}

// writeJSONFile mirrors JSON.stringify(obj, null, 2): two-space indent, no
// trailing newline, keys in the order encoding/json emits (sorted).
func writeJSONFile(file string, obj map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o644)
}

func mergeJSONFile(file string, preset map[string]any) error {
	return writeJSONFile(file, MergeDeep(readJSONObject(file), preset))
}

// mergePropsFile keeps every existing line, rewrites the value of each key the
// preset forces (dropping later duplicates of those keys), then appends the
// preset keys the file never had. Final newline is normalized exactly like the
// JS: trailing blank lines collapse to one.
func mergePropsFile(file string, preset map[string]string) error {
	var lines []string
	if data, err := os.ReadFile(file); err == nil {
		text := strings.ReplaceAll(string(data), "\r\n", "\n")
		lines = strings.Split(text, "\n")
	}
	keys := make([]string, 0, len(preset))
	for k := range preset {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	seen := map[string]bool{}
	out := make([]string, 0, len(lines)+len(keys))
	for _, ln := range lines {
		m := rePropLine.FindStringSubmatch(ln)
		if m != nil {
			if _, forced := preset[m[1]]; forced {
				if !seen[m[1]] {
					out = append(out, m[1]+":"+preset[m[1]])
					seen[m[1]] = true
				}
				continue // drop duplicates of forced keys
			}
		}
		out = append(out, ln)
	}
	for _, k := range keys {
		if seen[k] {
			continue
		}
		present := false
		for _, ln := range out {
			if strings.HasPrefix(ln, k+":") {
				present = true
				break
			}
		}
		if !present {
			out = append(out, k+":"+preset[k])
		}
	}

	text := strings.Join(out, "\n")
	text = strings.TrimRight(text, "\n") + "\n"
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(text), 0o644)
}
