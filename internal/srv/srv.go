// Package srv is Tree Client's self-hosted Minecraft server engine.
//
// The operator's own PC is the host. Everything lives under <root>/servers:
// a registry (servers.json), one directory per server (server.jar,
// server.properties, eula.txt, world/, logs/, mods/, plugins/, backups/).
// No cloud, nothing uploaded anywhere. Every value this package reports —
// status, players, RAM, TPS, disk — is read from the real local process,
// the real log file or the real filesystem. Nothing is faked.
package srv

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// UserAgent identifies us to the upstream APIs the way servers.js did.
const UserAgent = "TreeClient/1.0"

// VoiceUDPPort is Simple Voice Chat's default UDP port.
const VoiceUDPPort = 24454

// maxRing is how many console lines stay in memory per server.
const maxRing = 600

// ErrCancelled is returned when the operator stops an operation.
var ErrCancelled = errors.New("Cancelled.")

// Manager owns the registry, the live process table and the emitter.
type Manager struct {
	mu   sync.Mutex
	root string
	emit func(channel string, payload any)

	liveMu sync.Mutex
	live   map[string]*liveServer

	// hwCache mirrors servers.js: the wmic/network probe is expensive and
	// several pages ask for it at once, so it is held for 60 s.
	hwMu    sync.Mutex
	hwAt    time.Time
	hwData  map[string]any
	hwValid bool

	opMu     sync.Mutex
	opCtx    context.Context
	opCancel context.CancelFunc

	paperMu    sync.Mutex
	paperCache map[string]paperHit

	// lan holds the running multicast announcers (one per online server).
	lanMu sync.Mutex
	lan   map[string]*lanCaster
}

type paperHit struct {
	at   time.Time
	data map[string]any
}

// New builds a manager rooted at root. The emitter is attached separately so
// main can wire the window before anything fires.
func New() *Manager {
	return &Manager{
		live:       map[string]*liveServer{},
		paperCache: map[string]paperHit{},
		lan:        map[string]*lanCaster{},
	}
}

// SetRoot points the manager at the data root (where servers/ lives).
func (m *Manager) SetRoot(root string) {
	m.mu.Lock()
	m.root = strings.TrimSpace(root)
	m.mu.Unlock()
}

// SetEmitter installs the backend-event sink.
func (m *Manager) SetEmitter(fn func(channel string, payload any)) {
	m.mu.Lock()
	if fn == nil {
		m.emit = func(string, any) {}
	} else {
		m.emit = fn
	}
	m.mu.Unlock()
}

// Root returns the current data root.
func (m *Manager) Root() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.root
}

func (m *Manager) fire(channel string, payload any) {
	m.mu.Lock()
	emit := m.emit
	m.mu.Unlock()
	if emit == nil {
		return
	}
	defer func() { _ = recover() }()
	emit(channel, payload)
}

/* --------------------------------- layout --------------------------------- */

// ServersDir is <root>/servers.
func (m *Manager) ServersDir() string { return filepath.Join(m.Root(), "servers") }

// TrashDir is <root>/.trash (staged deletions).
func (m *Manager) TrashDir() string { return filepath.Join(m.Root(), ".trash") }

// ServerDir is <root>/servers/<id>.
func (m *Manager) ServerDir(id string) string {
	return filepath.Join(m.ServersDir(), strings.TrimSpace(id))
}

func (m *Manager) serversFile() string {
	return filepath.Join(m.ServersDir(), "servers.json")
}

// AssertInside resolves rel under the server directory and refuses escapes.
func (m *Manager) AssertInside(id, rel string) (string, error) {
	base, err := filepath.Abs(m.ServerDir(id))
	if err != nil {
		return "", err
	}
	clean := strings.TrimLeft(strings.ReplaceAll(rel, "\\", "/"), "/")
	target, err := filepath.Abs(filepath.Join(base, filepath.FromSlash(clean)))
	if err != nil {
		return "", err
	}
	if target != base && !strings.HasPrefix(strings.ToLower(target), strings.ToLower(base)+string(filepath.Separator)) {
		return "", errors.New("Path escapes the server folder.")
	}
	return target, nil
}

var slugStrip = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// Slugify turns a display name into a folder-safe id stem.
func Slugify(name string) string {
	s := slugStrip.ReplaceAllString(strings.TrimSpace(name), "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = s[:40]
	}
	if s == "" {
		s = "server"
	}
	return s
}

func readJSONFile(path string, dst any) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return json.Unmarshal(b, dst) == nil
}

func writeJSONFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

/* -------------------------------- registry -------------------------------- */

// List returns every registered server whose folder still exists. Rows with a
// hand-deleted folder are dropped and the registry is rewritten so the state
// stays consistent.
func (m *Manager) List() []map[string]any {
	_ = os.MkdirAll(m.ServersDir(), 0o755)
	var doc struct {
		Servers []map[string]any `json:"servers"`
	}
	if !readJSONFile(m.serversFile(), &doc) {
		return []map[string]any{}
	}
	kept := make([]map[string]any, 0, len(doc.Servers))
	for _, s := range doc.Servers {
		if s == nil {
			continue
		}
		id := ms(s, "id")
		if id == "" {
			continue
		}
		if _, err := os.Stat(m.ServerDir(id)); err != nil {
			continue
		}
		// Live status rides along so the cards are right at first paint —
		// a server left running in the background must not render Offline
		// (with an enabled Start) until the first status event lands. Copy
		// the row so the transient field never persists to the registry.
		row := make(map[string]any, len(s)+1)
		for k, v := range s {
			row[k] = v
		}
		row["status"] = m.statusOf(id)
		kept = append(kept, row)
	}
	if len(kept) != len(doc.Servers) {
		_ = writeJSONFile(m.serversFile(), map[string]any{"servers": kept})
	}
	return kept
}

// Get returns one server row or nil.
func (m *Manager) Get(id string) map[string]any {
	for _, s := range m.List() {
		if ms(s, "id") == id {
			return s
		}
	}
	return nil
}

// Save upserts a server row at the front of the registry.
func (m *Manager) Save(meta map[string]any) map[string]any {
	id := ms(meta, "id")
	out := []map[string]any{meta}
	for _, s := range m.List() {
		if ms(s, "id") == id {
			continue
		}
		out = append(out, s)
	}
	_ = writeJSONFile(m.serversFile(), map[string]any{"servers": out})
	return meta
}

// Forget removes a server row.
func (m *Manager) Forget(id string) {
	out := []map[string]any{}
	for _, s := range m.List() {
		if ms(s, "id") == id {
			continue
		}
		out = append(out, s)
	}
	_ = writeJSONFile(m.serversFile(), map[string]any{"servers": out})
}

/* ------------------------------ map helpers -------------------------------- */

func ms(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func mi(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	}
	return 0
}

func mb(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	switch v := m[key].(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v == "true"
	}
	return false
}

func mhas(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	_, ok := m[key]
	return ok
}

// BoolDefault returns the value of key when present, else def (JS `!== false`).
func BoolDefault(m map[string]any, key string, def bool) bool {
	if m == nil {
		return def
	}
	if v, ok := m[key]; ok {
		if bv, ok := v.(bool); ok {
			return bv
		}
	}
	return def
}

/* -------------------------------- downloads -------------------------------- */

func httpClient(ms int) *http.Client {
	if ms <= 0 {
		ms = 20000
	}
	return &http.Client{Timeout: time.Duration(ms) * time.Millisecond}
}

// DownloadFile fetches url to dest with three attempts and growing backoff.
// Large server jars fail far more often than small metadata, so the retry is
// load-bearing rather than cosmetic.
func (m *Manager) DownloadFile(ctx context.Context, url, dest string, onBytes func(int64)) error {
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return ErrCancelled
		}
		err := m.downloadOnce(ctx, url, dest, onBytes)
		if err == nil {
			return nil
		}
		if errors.Is(err, ErrCancelled) {
			return err
		}
		lastErr = err
		if attempt < 3 {
			select {
			case <-ctx.Done():
				return ErrCancelled
			case <-time.After(time.Duration(1500*attempt) * time.Millisecond):
			}
		}
	}
	return lastErr
}

func (m *Manager) downloadOnce(ctx context.Context, url, dest string, onBytes func(int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := httpClient(0).Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ErrCancelled
		}
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("Download failed (%d) for %s", res.StatusCode, url)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".tmp-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	var got int64
	buf := make([]byte, 256*1024)
	for {
		if ctx.Err() != nil {
			f.Close()
			_ = os.Remove(tmp)
			return ErrCancelled
		}
		n, rerr := res.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				_ = os.Remove(tmp)
				return werr
			}
			got += int64(n)
			if onBytes != nil {
				onBytes(got)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			_ = os.Remove(tmp)
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}

// GetJSON fetches and decodes a JSON document with retries. A 404/410 is
// permanent — the caller gets the error instead of three identical attempts.
func (m *Manager) GetJSON(ctx context.Context, url string, dst any, timeoutMS int) error {
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return ErrCancelled
		}
		err := m.getJSONOnce(ctx, url, dst, timeoutMS)
		if err == nil {
			return nil
		}
		if errors.Is(err, ErrCancelled) {
			return err
		}
		lastErr = err
		var he *httpError
		if errors.As(err, &he) && (he.code == 404 || he.code == 410) {
			return err
		}
		if attempt < 3 {
			select {
			case <-ctx.Done():
				return ErrCancelled
			case <-time.After(time.Duration(1000*attempt) * time.Millisecond):
			}
		}
	}
	return lastErr
}

type httpError struct {
	code int
	url  string
}

func (e *httpError) Error() string { return fmt.Sprintf("HTTP %d for %s", e.code, e.url) }

// HTTPCode exposes the status of an httpError so callers can branch on 410.
func HTTPCode(err error) int {
	var he *httpError
	if errors.As(err, &he) {
		return he.code
	}
	return 0
}

func (m *Manager) getJSONOnce(ctx context.Context, url string, dst any, timeoutMS int) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := httpClient(timeoutMS).Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ErrCancelled
		}
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return &httpError{code: res.StatusCode, url: url}
	}
	return json.NewDecoder(res.Body).Decode(dst)
}

// FetchText returns a small text body (maven-metadata.xml and friends).
func (m *Manager) FetchText(ctx context.Context, url string, timeoutMS int) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := httpClient(timeoutMS).Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return "", &httpError{code: res.StatusCode, url: url}
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	return string(b), err
}

/* ------------------------------ server-icon -------------------------------- */

func (m *Manager) iconPath(id string) string {
	return filepath.Join(m.ServerDir(id), "server-icon.png")
}

// pngDims validates the PNG signature and reads the IHDR dimensions.
func pngDims(buf []byte) (uint32, uint32, error) {
	sig := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	if len(buf) < 24 {
		return 0, 0, errors.New("Not a valid PNG file.")
	}
	for i := range sig {
		if buf[i] != sig[i] {
			return 0, 0, errors.New("Not a valid PNG file.")
		}
	}
	w := uint32(buf[16])<<24 | uint32(buf[17])<<16 | uint32(buf[18])<<8 | uint32(buf[19])
	h := uint32(buf[20])<<24 | uint32(buf[21])<<16 | uint32(buf[22])<<8 | uint32(buf[23])
	return w, h, nil
}

// IconGet returns the 64x64 server icon as a data URL, or "".
func (m *Manager) IconGet(id string) string {
	buf, err := os.ReadFile(m.iconPath(id))
	if err != nil {
		return ""
	}
	w, h, err := pngDims(buf)
	if err != nil || w != 64 || h != 64 {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf)
}

var dataURLPNG = regexp.MustCompile(`^data:image/png;base64,(.+)$`)

// IconSave validates and stores a 64x64 PNG logo.
func (m *Manager) IconSave(id, dataURL string) error {
	mt := dataURLPNG.FindStringSubmatch(strings.TrimSpace(dataURL))
	if mt == nil {
		return errors.New("Upload a PNG file.")
	}
	buf, err := base64.StdEncoding.DecodeString(mt[1])
	if err != nil {
		return errors.New("Upload a PNG file.")
	}
	w, h, err := pngDims(buf)
	if err != nil {
		return err
	}
	if w != 64 || h != 64 {
		return fmt.Errorf("Server logo must be 64×64 pixels. Got %d×%d.", w, h)
	}
	if err := os.MkdirAll(m.ServerDir(id), 0o755); err != nil {
		return err
	}
	return os.WriteFile(m.iconPath(id), buf, 0o644)
}

// IconRemove deletes the logo.
func (m *Manager) IconRemove(id string) error {
	_ = os.Remove(m.iconPath(id))
	return nil
}

/* --------------------------- server.properties ----------------------------- */

// PropEntry is one line of server.properties: either key/value or raw text
// (comments and blank lines survive a round-trip untouched).
type PropEntry struct {
	T string `json:"t"`
	K string `json:"k"`
	V string `json:"v"`
}

var propLine = regexp.MustCompile(`^([^#\s!][^=]*?)\s*=\s*(.*)$`)

// ParseProperties splits a properties file into entries.
func ParseProperties(text string) []PropEntry {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	out := make([]PropEntry, 0, len(lines))
	for _, ln := range lines {
		if mt := propLine.FindStringSubmatch(ln); mt != nil {
			out = append(out, PropEntry{T: "kv", K: strings.TrimSpace(mt[1]), V: mt[2]})
		} else {
			out = append(out, PropEntry{T: "raw", V: ln})
		}
	}
	return out
}

// SerializeProperties writes entries back, ending in exactly one newline.
func SerializeProperties(entries []PropEntry) string {
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.T == "kv" {
			parts = append(parts, e.K+"="+e.V)
		} else {
			parts = append(parts, e.V)
		}
	}
	s := strings.Join(parts, "\n")
	for strings.HasSuffix(s, "\n\n") {
		s = strings.TrimSuffix(s, "\n")
	}
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s
}

// ReadProps returns the ordered entries and the key/value map.
func (m *Manager) ReadProps(id string) ([]PropEntry, map[string]string) {
	file := filepath.Join(m.ServerDir(id), "server.properties")
	text := ""
	if b, err := os.ReadFile(file); err == nil {
		text = string(b)
	}
	entries := ParseProperties(text)
	kv := map[string]string{}
	for _, e := range entries {
		if e.T == "kv" {
			kv[e.K] = e.V
		}
	}
	return entries, kv
}

// WriteProps patches the file in place, appending keys it did not have.
func (m *Manager) WriteProps(id string, patch map[string]any) error {
	entries, _ := m.ReadProps(id)
	seen := map[string]bool{}
	for i := range entries {
		if entries[i].T != "kv" {
			continue
		}
		if v, ok := patch[entries[i].K]; ok {
			entries[i].V = fmt.Sprint(v)
			seen[entries[i].K] = true
		}
	}
	keys := make([]string, 0, len(patch))
	for k := range patch {
		keys = append(keys, k)
	}
	sort.Strings(keys) // deterministic order for new keys
	for _, k := range keys {
		if !seen[k] {
			entries = append(entries, PropEntry{T: "kv", K: k, V: fmt.Sprint(patch[k])})
		}
	}
	return os.WriteFile(filepath.Join(m.ServerDir(id), "server.properties"), []byte(SerializeProperties(entries)), 0o644)
}

// DefaultProperties mirrors vanilla's server.properties defaults.
func DefaultProperties(o map[string]any) map[string]any {
	str := func(key, def string) string {
		if v := ms(o, key); v != "" {
			return v
		}
		return def
	}
	num := func(key string, def int64) string {
		if n := mi(o, key); n != 0 {
			return strconv.FormatInt(n, 10)
		}
		return strconv.FormatInt(def, 10)
	}
	flag := func(key string, def bool) string {
		if BoolDefault(o, key, def) {
			return "true"
		}
		return "false"
	}
	port := num("port", 25565)
	spawn := "16"
	if mhas(o, "spawnProtection") {
		spawn = strconv.FormatInt(mi(o, "spawnProtection"), 10)
	}
	return map[string]any{
		"enable-jmx-monitoring":             "false",
		"rcon.port":                         "25575",
		"level-seed":                        "",
		"gamemode":                          str("gamemode", "survival"),
		"enable-command-block":              "false",
		"enable-query":                      "false",
		"generator-settings":                "{}",
		"enforce-secure-profile":            "true",
		"levelName":                         "world",
		"motd":                              str("motd", "Tree Client Server"),
		"query.port":                        port,
		"pvp":                               flag("pvp", true),
		"generate-structures":               "true",
		"max-chained-neighbor-updates":      "1000000",
		"difficulty":                        str("difficulty", "normal"),
		"network-compression-threshold":     "256",
		"max-tick-time":                     "60000",
		"require-resource-pack":             "false",
		"use-native-transport":              "true",
		"max-players":                       num("maxPlayers", 10),
		"online-mode":                       flag("onlineMode", true),
		"enable-status":                     "true",
		"allow-flight":                      "false",
		"broadcast-rcon-to-ops":             "true",
		"view-distance":                     num("viewDistance", 8),
		"server-ip":                         "",
		"resource-pack-prompt":              "",
		"allow-nether":                      flag("allowNether", true),
		"server-port":                       port,
		"enable-rcon":                       "false",
		"sync-chunk-writes":                 "true",
		"op-permission-level":               "4",
		"prevent-proxy-connections":         "false",
		"hide-online-players":               "false",
		"resource-pack":                     "",
		"entity-broadcast-range-percentage": "100",
		"simulation-distance":               num("simDistance", 6),
		"player-idle-timeout":               "0",
		"force-gamemode":                    "false",
		"rate-limit":                        "0",
		"hardcore":                          "false",
		"white-list":                        flag("whitelist", false),
		"broadcast-console-to-ops":          "true",
		"spawn-npcs":                        "true",
		"spawn-animals":                     "true",
		"function-permission-level":         "2",
		"initial-enabled-packs":             "vanilla",
		"levelType":                         `minecraft\:normal`,
		"text-filtering-config":             "",
		"spawn-monsters":                    "true",
		"enforce-whitelist":                 "false",
		"spawn-protection":                  spawn,
		"resource-pack-sha1":                "",
		"max-world-size":                    "29999984",
	}
}

/* ---------------------------------- eula ----------------------------------- */

var eulaTrue = regexp.MustCompile(`(?i)eula\s*=\s*true`)

// ReadEula reports whether eula.txt has been accepted.
func (m *Manager) ReadEula(id string) bool {
	b, err := os.ReadFile(filepath.Join(m.ServerDir(id), "eula.txt"))
	return err == nil && eulaTrue.Match(b)
}

// WriteEula records the operator's EULA decision.
func (m *Manager) WriteEula(id string, agree bool) error {
	val := "false"
	if agree {
		val = "true"
	}
	return os.WriteFile(filepath.Join(m.ServerDir(id), "eula.txt"),
		[]byte("# Mojang EULA: https://aka.ms/MinecraftEULA\n# Set to TRUE from the Tree Client server wizard.\neula="+val+"\n"), 0o644)
}

/* ---------------------------------- files ---------------------------------- */

var textExt = map[string]bool{
	".txt": true, ".properties": true, ".json": true, ".yml": true, ".yaml": true,
	".log": true, ".mcfunction": true, ".cfg": true, ".toml": true, ".conf": true,
	".ini": true, ".sh": true, ".bat": true, ".csv": true, ".md": true,
}

// FileEntry is one row of the server file manager.
type FileEntry struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size"`
}

// FilesList lists one directory inside the server folder.
func (m *Manager) FilesList(id, rel string) (map[string]any, error) {
	base, err := m.AssertInside(id, rel)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(base)
	if err != nil {
		return nil, errors.New("Not found.")
	}
	dir := base
	if !st.IsDir() {
		dir = filepath.Dir(base)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	entries := make([]FileEntry, 0, len(ents))
	for _, e := range ents {
		var size int64
		if info, err := e.Info(); err == nil && !e.IsDir() {
			size = info.Size()
		}
		entries = append(entries, FileEntry{Name: e.Name(), Dir: e.IsDir(), Size: size})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Dir != entries[j].Dir {
			return entries[i].Dir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	if len(entries) > 500 {
		entries = entries[:500]
	}
	relDir, err := filepath.Rel(m.ServerDir(id), dir)
	if err != nil || relDir == "" {
		relDir = "."
	}
	relDir = filepath.ToSlash(relDir)
	return map[string]any{"dir": relDir, "entries": entries}, nil
}

// FileRead returns a text file's contents (1 MB cap, text extensions only).
func (m *Manager) FileRead(id, rel string) (string, error) {
	full, err := m.AssertInside(id, rel)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(full)
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("Not a file.")
	}
	if st.Size() > 1<<20 {
		return "", errors.New("File is too large to edit (1 MB max).")
	}
	if ext := strings.ToLower(filepath.Ext(full)); ext != "" && !textExt[ext] {
		return "", errors.New("Only text files can be edited.")
	}
	b, err := os.ReadFile(full)
	return string(b), err
}

// FileSave overwrites an existing text file.
func (m *Manager) FileSave(id, rel, text string) error {
	full, err := m.AssertInside(id, rel)
	if err != nil {
		return err
	}
	st, err := os.Stat(full)
	if err != nil || !st.Mode().IsRegular() {
		return errors.New("Not a file.")
	}
	if ext := strings.ToLower(filepath.Ext(full)); ext != "" && !textExt[ext] {
		return errors.New("Only text files can be edited.")
	}
	if len(text) > 1<<20 {
		return errors.New("File is too large (1 MB max).")
	}
	return os.WriteFile(full, []byte(text), 0o644)
}

var managedJars = map[string]bool{
	"server.jar": true, "paper.jar": true, "purpur.jar": true, "fabric-server-launch.jar": true,
}

// FileDelete removes a file or directory, refusing the root and the jars the
// launcher itself manages.
func (m *Manager) FileDelete(id, rel string) error {
	full, err := m.AssertInside(id, rel)
	if err != nil {
		return err
	}
	base, _ := filepath.Abs(m.ServerDir(id))
	if full == base {
		return errors.New("Refusing to delete the server root.")
	}
	st, err := os.Stat(full)
	if err != nil {
		return err
	}
	if !st.IsDir() && managedJars[strings.ToLower(filepath.Base(full))] {
		return errors.New("Refusing to delete the server jar while managed.")
	}
	return os.RemoveAll(full)
}

/* ------------------------------- zip helpers ------------------------------- */

// ZipCreate deflates srcDir into outFile. A top-level "backups" folder is
// skipped so a backup never contains older backups.
func ZipCreate(ctx context.Context, srcDir, outFile string, log func(string)) (int, error) {
	if err := os.MkdirAll(filepath.Dir(outFile), 0o755); err != nil {
		return 0, err
	}
	tmp := outFile + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	zw := zip.NewWriter(f)
	count := 0
	base := filepath.Clean(srcDir)
	walkErr := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ErrCancelled
		}
		rel, rerr := filepath.Rel(base, path)
		if rerr != nil || rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "backups" {
				return filepath.SkipDir
			}
			_, werr := zw.Create(rel + "/")
			return werr
		}
		if !d.Type().IsRegular() {
			return nil
		}
		src, oerr := os.Open(path)
		if oerr != nil {
			return nil
		}
		defer src.Close()
		w, werr := zw.Create(rel)
		if werr != nil {
			return werr
		}
		if _, cerr := io.Copy(w, src); cerr != nil {
			return cerr
		}
		count++
		if log != nil && count%200 == 0 {
			log(fmt.Sprintf("Backup: %d files…", count))
		}
		return nil
	})
	if walkErr != nil {
		zw.Close()
		f.Close()
		_ = os.Remove(tmp)
		return 0, walkErr
	}
	if err := zw.Close(); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return 0, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	if err := os.Rename(tmp, outFile); err != nil {
		return 0, err
	}
	return count, nil
}

// ZipExtract unpacks a zip into destDir, refusing entries that escape it.
func ZipExtract(zipFile, destDir string) error {
	zr, err := zip.OpenReader(zipFile)
	if err != nil {
		return errors.New("Not a zip file.")
	}
	defer zr.Close()
	destAbs, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(destAbs, 0o755); err != nil {
		return err
	}
	for _, zf := range zr.File {
		target, err := filepath.Abs(filepath.Join(destAbs, filepath.FromSlash(zf.Name)))
		if err != nil {
			continue
		}
		if target != destAbs && !strings.HasPrefix(strings.ToLower(target), strings.ToLower(destAbs)+string(filepath.Separator)) {
			return errors.New("Unsafe zip entry: " + zf.Name)
		}
		if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") {
			_ = os.MkdirAll(target, 0o755)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		out, err := os.Create(target)
		if err != nil {
			rc.Close()
			return err
		}
		if _, err := io.Copy(out, rc); err != nil {
			out.Close()
			rc.Close()
			return err
		}
		out.Close()
		rc.Close()
	}
	return nil
}

/* -------------------------------- backups ---------------------------------- */

func backupName() string {
	now := time.Now()
	return fmt.Sprintf("backup-%04d-%02d-%02d-%02d%02d.zip",
		now.Year(), int(now.Month()), now.Day(), now.Hour(), now.Minute())
}

// BackupCreate packs the whole server folder into backups/.
func (m *Manager) BackupCreate(ctx context.Context, id string, log func(string)) (map[string]any, error) {
	dir := m.ServerDir(id)
	file := filepath.Join(dir, "backups", backupName())
	say := func(s string) {
		if log != nil {
			log(s)
		}
	}
	say("Backup: packing world…")
	n, err := ZipCreate(ctx, dir, file, say)
	if err != nil {
		return nil, err
	}
	say(fmt.Sprintf("Backup: saved %s (%d files).", filepath.Base(file), n))
	return map[string]any{"file": filepath.Base(file), "files": n}, nil
}

// BackupRow is one row in the backup list.
type BackupRow struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

// BackupList returns the server's zips, newest first.
func (m *Manager) BackupList(id string) []BackupRow {
	out := []BackupRow{}
	ents, err := os.ReadDir(filepath.Join(m.ServerDir(id), "backups"))
	if err != nil {
		return out
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".zip") {
			continue
		}
		row := BackupRow{Name: e.Name()}
		if info, err := e.Info(); err == nil {
			row.Size = info.Size()
			row.Mtime = info.ModTime().UnixMilli()
		}
		out = append(out, row)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Mtime > out[j].Mtime })
	return out
}

// BackupRestore unpacks a backup over the server folder.
func (m *Manager) BackupRestore(id, name string) error {
	if m.running(id) {
		return errors.New("Stop the server before restoring.")
	}
	base := filepath.Base(strings.TrimSpace(name))
	if !strings.HasSuffix(strings.ToLower(base), ".zip") {
		return errors.New("Not a backup file.")
	}
	file := filepath.Join(m.ServerDir(id), "backups", base)
	if _, err := os.Stat(file); err != nil {
		return errors.New("Backup not found.")
	}
	return ZipExtract(file, m.ServerDir(id))
}

// BackupDelete removes one backup zip.
func (m *Manager) BackupDelete(id, name string) error {
	base := filepath.Base(strings.TrimSpace(name))
	if !strings.HasSuffix(strings.ToLower(base), ".zip") {
		return errors.New("Not a backup file.")
	}
	return os.Remove(filepath.Join(m.ServerDir(id), "backups", base))
}

/* --------------------------------- worlds ---------------------------------- */

// WorldReset deletes every world* folder (offline only).
func (m *Manager) WorldReset(id string) (map[string]any, error) {
	if m.running(id) {
		return nil, errors.New("Stop the server before resetting the world.")
	}
	dir := m.ServerDir(id)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	n := 0
	for _, e := range ents {
		if !strings.HasPrefix(strings.ToLower(e.Name()), "world") || !e.IsDir() {
			continue
		}
		full := filepath.Join(dir, e.Name())
		for attempt := 0; attempt < 3; attempt++ {
			if rerr := os.RemoveAll(full); rerr == nil {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		n++
	}
	return map[string]any{"ok": true, "removed": n}, nil
}

// WorldImport copies a level.dat folder in as the world.
func (m *Manager) WorldImport(id, srcDir string) error {
	if m.running(id) {
		return errors.New("Stop the server before importing.")
	}
	src, err := filepath.Abs(strings.TrimSpace(srcDir))
	if err != nil {
		return errors.New("Import folder not found.")
	}
	if st, err := os.Stat(src); err != nil || !st.IsDir() {
		return errors.New("Import folder not found.")
	}
	if _, err := os.Stat(filepath.Join(src, "level.dat")); err != nil {
		return errors.New("Not a world folder (no level.dat).")
	}
	dest := filepath.Join(m.ServerDir(id), "world")
	_ = os.RemoveAll(dest)
	return copyDir(src, dest)
}

// WorldImportZip unpacks a downloaded/shared world zip, locating level.dat at
// the archive root or one folder down.
func (m *Manager) WorldImportZip(id, zipPath string) error {
	if m.running(id) {
		return errors.New("Stop the server before importing.")
	}
	src, err := filepath.Abs(strings.TrimSpace(zipPath))
	if err != nil {
		return errors.New("Zip file not found.")
	}
	if st, err := os.Stat(src); err != nil || st.IsDir() {
		return errors.New("Zip file not found.")
	}
	tmp, err := os.MkdirTemp("", "wimp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := ZipExtract(src, tmp); err != nil {
		return err
	}
	wroot := tmp
	if _, err := os.Stat(filepath.Join(tmp, "level.dat")); err != nil {
		ents, _ := os.ReadDir(tmp)
		found := ""
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			if _, err := os.Stat(filepath.Join(tmp, e.Name(), "level.dat")); err == nil {
				found = e.Name()
				break
			}
		}
		if found == "" {
			return errors.New("No world found in the zip (missing level.dat).")
		}
		wroot = filepath.Join(tmp, found)
	}
	dest := filepath.Join(m.ServerDir(id), "world")
	_ = os.RemoveAll(dest)
	return copyDir(wroot, dest)
}

// WorldExport zips the current world into backups/.
func (m *Manager) WorldExport(ctx context.Context, id string) (map[string]any, error) {
	dir := m.ServerDir(id)
	wdir := filepath.Join(dir, "world")
	if _, err := os.Stat(wdir); err != nil {
		return nil, errors.New("No world folder yet — start the server once.")
	}
	file := filepath.Join(dir, "backups", "world-export-"+strconv.FormatInt(time.Now().UnixNano(), 36)+".zip")
	tmp, err := os.MkdirTemp("", "wexp-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err := copyDir(wdir, filepath.Join(tmp, "world")); err != nil {
		return nil, err
	}
	if _, err := ZipCreate(ctx, tmp, file, nil); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "file": filepath.Base(file)}, nil
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(src, path)
		if rerr != nil {
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		in, oerr := os.Open(path)
		if oerr != nil {
			return nil
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		out, cerr := os.Create(target)
		if cerr != nil {
			return cerr
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

/* ------------------------- ops / whitelist / bans --------------------------- */

// ReadJSONList reads one of the vanilla JSON lists (ops.json etc.).
func (m *Manager) ReadJSONList(id, name string) []any {
	var arr []any
	if !readJSONFile(filepath.Join(m.ServerDir(id), name), &arr) {
		return []any{}
	}
	return arr
}

/* --------------------------- paper dead-version list ------------------------ */

func (m *Manager) paperDeadFile() string {
	return filepath.Join(m.ServersDir(), ".paper-dead.json")
}

// PaperDead returns the Paper versions the wizard must not offer again.
func (m *Manager) PaperDead() []string {
	var arr []string
	if !readJSONFile(m.paperDeadFile(), &arr) {
		return []string{}
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// AddPaperDead records a version Paper deleted upstream.
func (m *Manager) AddPaperDead(mc string) {
	if mc == "" {
		return
	}
	dead := m.PaperDead()
	for _, v := range dead {
		if v == mc {
			return
		}
	}
	dead = append(dead, mc)
	if len(dead) > 50 {
		dead = dead[len(dead)-50:]
	}
	_ = writeJSONFile(m.paperDeadFile(), dead)
}

/* ------------------------------ misc helpers ------------------------------- */

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func bytesEq(a, b []byte) bool { return bytes.Equal(a, b) }
