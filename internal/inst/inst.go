// Package inst owns the instance registry: the folder layout under the data
// root, instance.json metadata, and the installed-content registry that drives
// the Downloaded tab and the update check.
package inst

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"treeclient/internal/util"
)

// ContentTypes is the fixed set the registry tracks.
var ContentTypes = []string{"mods", "texture", "shader", "datapack"}

const heldTTL = 7 * 24 * 60 * 60 * 1000 // ms

// Store is the instance registry bound to one data root.
type Store struct {
	root string
}

// New returns a store rooted at root (the folder that holds instances/).
func New(root string) *Store { return &Store{root: root} }

// Root is the configured data root.
func (s *Store) Root() string { return s.root }

// SetRoot re-points the store after a migration or a folder change.
func (s *Store) SetRoot(root string) { s.root = root }

// InstancesDir is <root>/instances.
func (s *Store) InstancesDir() string { return filepath.Join(s.root, "instances") }

// InstanceDir is <root>/instances/<id>.
func (s *Store) InstanceDir(id string) string { return filepath.Join(s.InstancesDir(), id) }

// MetaFile is <root>/instances/<id>/instance.json.
func (s *Store) MetaFile(id string) string { return filepath.Join(s.InstanceDir(id), "instance.json") }

// MinecraftDir is <root>/instances/<id>/minecraft — the game directory.
func (s *Store) MinecraftDir(id string) string { return filepath.Join(s.InstanceDir(id), "minecraft") }

// ContentDir maps a content type onto its game subfolder.
func (s *Store) ContentDir(id, contentType string) string {
	sub := "mods"
	switch contentType {
	case "mods":
		sub = "mods"
	case "texture":
		sub = "resourcepacks"
	case "shader":
		sub = "shaderpacks"
	case "datapack":
		sub = "datapacks"
	}
	return filepath.Join(s.MinecraftDir(id), sub)
}

// Slugify is the JS rule: keep [a-zA-Z0-9._-], collapse the rest to "_",
// cap at 40 runes, fall back to "instance".
func Slugify(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
		if b.Len() >= 40 {
			break
		}
	}
	out := b.String()
	if out == "" {
		return "instance"
	}
	return out
}

// ReadMeta returns the instance metadata map, or nil when it is absent or
// unreadable. A map (not a struct) so fields this build does not know about —
// mode, foundation, modsInstalled, installStatus — survive an update round-trip.
func (s *Store) ReadMeta(id string) map[string]any {
	var m map[string]any
	if !util.ReadJSON(s.MetaFile(id), &m) {
		return nil
	}
	return m
}

// WriteMeta persists metadata, preserving the writer's two-space formatting.
func (s *Store) WriteMeta(meta map[string]any) error {
	id, _ := meta["id"].(string)
	if id == "" {
		return errors.New("instance metadata has no id")
	}
	return util.WriteJSON(s.MetaFile(id), meta)
}

// List returns every instance card, newest first (created desc), exactly as the
// picker expects.
func (s *Store) List() []map[string]any {
	out := make([]map[string]any, 0, 8)
	entries, err := os.ReadDir(s.InstancesDir())
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if meta := s.ReadMeta(e.Name()); meta != nil {
			out = append(out, meta)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return num(out[i]["created"]) > num(out[j]["created"])
	})
	return out
}

func num(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	}
	return 0
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// NameTaken reports a duplicate display name (case-insensitive, trimmed).
// ignoreID lets a rename keep its own card.
func (s *Store) NameTaken(name, ignoreID string) bool {
	want := strings.ToLower(strings.TrimSpace(name))
	if want == "" {
		return false
	}
	entries, err := os.ReadDir(s.InstancesDir())
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if ignoreID != "" && e.Name() == ignoreID {
			continue
		}
		if meta := s.ReadMeta(e.Name()); meta != nil {
			if strings.ToLower(strings.TrimSpace(str(meta["name"]))) == want {
				return true
			}
		}
	}
	return false
}

// CreateOptions is the renderer's create payload.
type CreateOptions struct {
	Name          string
	Version       string
	BaseVersion   string
	Loader        string
	LoaderVersion string
	JavaMajor     int
	JavaPath      string
	Icon          any
	Mode          string
}

// Create writes a new instance folder and returns its metadata.
func (s *Store) Create(o CreateOptions) (map[string]any, error) {
	if err := os.MkdirAll(s.InstancesDir(), 0o755); err != nil {
		return nil, err
	}
	want := strings.TrimSpace(o.Name)
	if want == "" {
		want = "Instance"
	}
	if s.NameTaken(want, "") {
		shown := want
		if len(shown) > 48 {
			shown = shown[:48]
		}
		return nil, errors.New(`an instance named "` + shown + `" already exists`)
	}

	var salt [2]byte
	_, _ = rand.Read(salt[:])
	id := Slugify(o.Name) + "-" + hex.EncodeToString(salt[:])

	base := o.BaseVersion
	if base == "" {
		base = o.Version
	}
	loader := o.Loader
	if loader == "" {
		loader = "vanilla"
	}

	meta := map[string]any{
		"id":            id,
		"name":          strings.TrimSpace(firstNonEmpty(o.Name, "My Instance")),
		"version":       o.Version,
		"baseVersion":   base,
		"loader":        loader,
		"loaderVersion": o.LoaderVersion,
		"javaMajor":     o.JavaMajor,
		"javaPath":      o.JavaPath,
		"memory":        nil,
		"resolution":    "",
		"jvmArgs":       "",
		"icon":          nil,
		"created":       float64(time.Now().UnixMilli()),
	}
	if o.Icon != nil {
		if f, ok := o.Icon.(float64); ok {
			meta["icon"] = float64(int(f))
		}
	}
	if o.Mode != "" {
		meta["mode"] = o.Mode
	}

	if err := os.MkdirAll(s.InstanceDir(id), 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.MinecraftDir(id), 0o755); err != nil {
		return nil, err
	}
	if err := s.WriteMeta(meta); err != nil {
		return nil, err
	}
	return meta, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// Remove stages the folder aside (instant on one volume) so the UI unlocks at
// once, then wipes it in the background. A crash mid-wipe leaves the staged
// folder for SweepTrash to finish.
func (s *Store) Remove(id string) {
	dir := s.InstanceDir(id)
	trash := filepath.Join(s.root, ".trash")
	staged := filepath.Join(trash, id+"-"+time.Now().Format("150405"))
	if err := os.MkdirAll(trash, 0o755); err != nil {
		_ = os.RemoveAll(dir)
		return
	}
	if err := os.Rename(dir, staged); err != nil {
		_ = os.RemoveAll(dir)
		return
	}
	go func() {
		for i := 0; i < 5; i++ {
			if err := os.RemoveAll(staged); err == nil {
				return
			}
			time.Sleep(400 * time.Millisecond)
		}
	}()
}

// SweepTrash finishes any staged deletion left behind by a crash.
func (s *Store) SweepTrash() {
	trash := filepath.Join(s.root, ".trash")
	entries, err := os.ReadDir(trash)
	if err != nil {
		return
	}
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(trash, e.Name()))
	}
}

// ScreenshotsDir is <minecraft>/screenshots.
func (s *Store) ScreenshotsDir(id string) string {
	return filepath.Join(s.MinecraftDir(id), "screenshots")
}

/* ------------------------- installed-content registry ------------------------ */

// Registry is the per-instance list of downloaded content.
type Registry struct {
	Mods    []map[string]any `json:"mods"`
	Texture []map[string]any `json:"texture"`
	Shader  []map[string]any `json:"shader"`
	Data    []map[string]any `json:"datapack"`
}

// NewRegistry returns an empty registry with every bucket allocated, so JSON
// always carries four arrays.
func NewRegistry() *Registry {
	return &Registry{
		Mods:    []map[string]any{},
		Texture: []map[string]any{},
		Shader:  []map[string]any{},
		Data:    []map[string]any{},
	}
}

func registryFile(minecraftRoot string) string { return filepath.Join(minecraftRoot, "ws-content.json") }

// ReadRegistry loads <minecraft>/ws-content.json, tolerating a missing file.
func ReadRegistry(minecraftRoot string) *Registry {
	reg := NewRegistry()
	var raw map[string]any
	if !util.ReadJSON(registryFile(minecraftRoot), &raw) {
		return reg
	}
	for _, t := range ContentTypes {
		arr, ok := raw[t].([]any)
		if !ok {
			continue
		}
		bucket := make([]map[string]any, 0, len(arr))
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				bucket = append(bucket, m)
			}
		}
		switch t {
		case "mods":
			reg.Mods = bucket
		case "texture":
			reg.Texture = bucket
		case "shader":
			reg.Shader = bucket
		case "datapack":
			reg.Data = bucket
		}
	}
	return reg
}

// WriteRegistry persists the registry.
func WriteRegistry(minecraftRoot string, reg *Registry) error {
	if reg == nil {
		reg = NewRegistry()
	}
	out := map[string]any{
		"mods":     reg.Mods,
		"texture":  reg.Texture,
		"shader":   reg.Shader,
		"datapack": reg.Data,
	}
	return util.WriteJSON(registryFile(minecraftRoot), out)
}

func bucket(reg *Registry, contentType string) []map[string]any {
	switch contentType {
	case "mods":
		return reg.Mods
	case "texture":
		return reg.Texture
	case "shader":
		return reg.Shader
	case "datapack":
		return reg.Data
	}
	return nil
}

func setBucket(reg *Registry, contentType string, items []map[string]any) {
	switch contentType {
	case "mods":
		reg.Mods = items
	case "texture":
		reg.Texture = items
	case "shader":
		reg.Shader = items
	case "datapack":
		reg.Data = items
	}
}

func validContentType(t string) bool {
	for _, v := range ContentTypes {
		if v == t {
			return true
		}
	}
	return false
}

// RecordContent adds (or replaces) one installed entry at the top of its bucket.
func RecordContent(minecraftRoot, contentType string, entry map[string]any) {
	if !validContentType(contentType) || entry == nil {
		return
	}
	filename := str(entry["filename"])
	if filename == "" {
		return
	}
	slug := str(entry["slug"])
	reg := ReadRegistry(minecraftRoot)
	src := bucket(reg, contentType)
	kept := make([]map[string]any, 0, len(src)+1)
	for _, e := range src {
		if str(e["filename"]) == filename || (slug != "" && str(e["slug"]) == slug) {
			continue
		}
		kept = append(kept, e)
	}
	entry["addedAt"] = float64(time.Now().UnixMilli())
	setBucket(reg, contentType, append([]map[string]any{entry}, kept...))
	_ = WriteRegistry(minecraftRoot, reg)
}

// RemoveContentByFile drops a registry entry by filename.
func RemoveContentByFile(minecraftRoot, contentType, filename string) {
	if !validContentType(contentType) {
		return
	}
	reg := ReadRegistry(minecraftRoot)
	src := bucket(reg, contentType)
	kept := make([]map[string]any, 0, len(src))
	for _, e := range src {
		if str(e["filename"]) == filename {
			continue
		}
		kept = append(kept, e)
	}
	setBucket(reg, contentType, kept)
	_ = WriteRegistry(minecraftRoot, reg)
}

// RenameContentFile keeps the registry pointing at a renamed jar.
func RenameContentFile(minecraftRoot, contentType, oldName, newName string) {
	if !validContentType(contentType) {
		return
	}
	reg := ReadRegistry(minecraftRoot)
	for _, e := range bucket(reg, contentType) {
		if str(e["filename"]) == oldName {
			e["filename"] = newName
		}
	}
	_ = WriteRegistry(minecraftRoot, reg)
}

/* ------------------------------ held updates -------------------------------- */

func heldFile(minecraftRoot string) string {
	return filepath.Join(minecraftRoot, "ws-held-updates.json")
}

func heldKey(slug, to string) string { return slug + "|" + to }

// HeldKey is the exported form the hub needs to look a refusal up before it
// offers an update the player already turned down.
func HeldKey(slug, to string) string { return heldKey(slug, to) }

// ReadHeldUpdates returns refusals newer than a week, dropping expired keys.
func ReadHeldUpdates(minecraftRoot string) map[string]any {
	out := map[string]any{}
	var raw map[string]any
	if !util.ReadJSON(heldFile(minecraftRoot), &raw) {
		return out
	}
	now := float64(time.Now().UnixMilli())
	for k, v := range raw {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if now-num(m["at"]) < heldTTL {
			out[k] = m
		}
	}
	return out
}

// RecordHeldUpdates remembers updates this instance deliberately skipped.
func RecordHeldUpdates(minecraftRoot string, items []map[string]any) {
	m := ReadHeldUpdates(minecraftRoot)
	for _, it := range items {
		slug := str(it["slug"])
		to := str(it["to"])
		if slug == "" || to == "" {
			continue
		}
		m[heldKey(slug, to)] = map[string]any{
			"slug":   slug,
			"title":  str(it["title"]),
			"to":     to,
			"reason": str(it["reason"]),
			"at":     float64(time.Now().UnixMilli()),
		}
	}
	_ = util.WriteJSON(heldFile(minecraftRoot), m)
}

// ClearHeldUpdate drops a refusal once the update actually lands.
func ClearHeldUpdate(minecraftRoot, slug, to string) {
	m := ReadHeldUpdates(minecraftRoot)
	if _, ok := m[heldKey(slug, to)]; !ok {
		return
	}
	delete(m, heldKey(slug, to))
	_ = util.WriteJSON(heldFile(minecraftRoot), m)
}
