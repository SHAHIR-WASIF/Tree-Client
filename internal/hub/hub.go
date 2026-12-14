// Package hub is the Wails service that replaces Electron's ipcMain.
//
// The renderer talks to Electron through window.ws (contextBridge -> ipcRenderer
// .invoke(channel, ...args)). This package keeps that exact contract: one
// Invoke(channel, argsJSON) method where argsJSON is a JSON array of the
// arguments the renderer passed, and the reply is a JSON string of the value the
// Electron handler would have resolved with.
//
// Args travel as a JSON string rather than a Go `any` slice on purpose: Wails
// binds methods through reflection, and `any` parameters lose their concrete
// type on the way in. One string in, one string out, decode on both ends.
package hub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"

	"treeclient/internal/inst"
	"treeclient/internal/mc"
	"treeclient/internal/social"
	"treeclient/internal/srv"
	"treeclient/internal/util"
)

func readJSON(path string, dst any) bool  { return util.ReadJSON(path, dst) }
func writeJSON(path string, v any) error  { return util.WriteJSON(path, v) }

// Hub is the single bound service. Every channel lives on it.
type Hub struct {
	app   *application.App
	win   *application.WebviewWindow
	store *inst.Store
	games *mc.Manager
	srv   *srv.Manager
	soc   *social.Manager

	outMu    sync.Mutex
	outFiles map[string]*social.OutInfo

	presenceOnce sync.Once

	userData string // %APPDATA%\tree-client
	assets   string // assets/ next to the exe (fonts, icon, Tree.Client.jar)

	trayReady bool

	routes map[string]func(args []any) any

	mu        sync.Mutex
	quitting  bool
	launchID  string
	javaBusy  bool
	migrateOn bool
	migrateAb chan struct{}

	manifestMu   sync.Mutex
	manifestAt   int64
	manifestData map[string]any

	shotMu    sync.Mutex
	shotCache map[string][]byte

	// createMu guards the single install slot. Electron kept one AbortController
	// for creation and every update path; a second install answers
	// "Another install is already running." instead of racing the first.
	createMu    sync.Mutex
	createAbort context.CancelFunc
}

// New builds the hub. app and win are attached later because application.New
// needs the service instance before it can hand back an *App.
func New(store *inst.Store, userData, assetsDir string) *Hub {
	h := &Hub{
		store:     store,
		games:     mc.NewManager(),
		srv:       srv.New(),
		soc:       social.New(userData),
		userData:  userData,
		assets:    assetsDir,
		shotCache: map[string][]byte{},
	}
	h.routes = map[string]func([]any) any{}
	h.addAppRoutes()
	h.addInstanceRoutes()
	h.addInstExtraRoutes()
	h.addContentRoutes()
	h.addModpackRoutes()
	h.addCrashRoutes()
	h.addJavaRoutes()
	h.addLaunchRoutes()
	h.addAuthRoutes()
	h.addManifestRoutes()
	h.addSkinRoutes()
	h.addServerRoutes()
	h.addSocialRoutes()
	h.addDiscordRoutes()
	h.addUpdateRoutes()
	return h
}

// Attach wires the live application and window once they exist.
func (h *Hub) Attach(app *application.App, win *application.WebviewWindow) {
	h.app = app
	h.win = win
	h.srv.SetRoot(h.store.Root())
	h.srv.SetEmitter(h.emit)
	h.soc.SetRoot(h.store.Root())
	h.soc.SetEmitter(func(v map[string]any) { h.emit("social:dm", v) })
	go h.bootSocial()
}

// ServiceName is used by Wails for logging and debugging.
func (h *Hub) ServiceName() string { return "Hub" }

// Invoke is the single bound method the JS bridge calls.
func (h *Hub) Invoke(channel string, argsJSON string) (string, error) {
	args := parseArgs(argsJSON)

	var out any
	if fn, ok := h.routes[channel]; ok {
		func() {
			defer func() {
				if r := recover(); r != nil {
					// A panicking channel must not take the launcher down; report
					// it the way a rejected invoke() would have.
					out = map[string]any{"ok": false, "error": toText(r)}
				}
			}()
			out = fn(args)
		}()
	} else {
		// Not ported yet: answer with a shape the renderer degrades on instead
		// of rejecting the promise and stalling a boot binder.
		out = map[string]any{"ok": false, "error": "channel not available in this build: " + channel}
	}

	b, err := json.Marshal(out)
	if err != nil {
		return "null", nil
	}
	return string(b), nil
}

func toText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if e, ok := v.(error); ok {
		return e.Error()
	}
	b, _ := json.Marshal(v)
	return string(b)
}

/* --------------------------------- helpers --------------------------------- */

// parseArgs decodes the JSON array the bridge sends. A malformed payload is an
// empty argument list, never an error: the handler decides what a missing
// argument means.
func parseArgs(argsJSON string) []any {
	if argsJSON == "" || argsJSON == "null" {
		return nil
	}
	var args []any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return nil
	}
	return args
}

func arg(args []any, i int) any {
	if i < 0 || i >= len(args) {
		return nil
	}
	return args[i]
}

func argMap(args []any, i int) map[string]any {
	m, _ := arg(args, i).(map[string]any)
	return m
}

func argStr(args []any, i int) string {
	switch v := arg(args, i).(type) {
	case string:
		return v
	case float64:
		return json.Number(trimFloat(v)).String()
	case bool:
		if v {
			return "true"
		}
		return "false"
	case nil:
		return ""
	default:
		return toText(v)
	}
}

func argStrDefault(args []any, i int, def string) string {
	s := argStr(args, i)
	if s == "" {
		return def
	}
	return s
}

func argInt(args []any, i int) int {
	switch v := arg(args, i).(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n := 0
		for _, r := range v {
			if r < '0' || r > '9' {
				break
			}
			n = n*10 + int(r-'0')
		}
		return n
	}
	return 0
}

func argBool(args []any, i int) bool {
	switch v := arg(args, i).(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v == "true" || v == "1"
	}
	return false
}

func trimFloat(f float64) string {
	if f == float64(int64(f)) {
		return itoa(int64(f))
	}
	b, _ := json.Marshal(f)
	return string(b)
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// s reads a string field out of a decoded JSON object.
func s(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if str, ok := v.(string); ok {
		return str
	}
	return toText(v)
}

// f reads a numeric field out of a decoded JSON object.
func f(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case string:
		var out float64
		_ = json.Unmarshal([]byte(v), &out)
		return out
	}
	return 0
}

// b reads a boolean field out of a decoded JSON object.
func b(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	switch v := m[key].(type) {
	case bool:
		return v
	case float64:
		return v != 0
	}
	return false
}

// has reports whether a key was present (so "" and null stay distinguishable).
func has(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	_, ok := m[key]
	return ok
}

/* --------------------------------- events ---------------------------------- */

// emit publishes a backend event to the page. The bridge listens for the same
// name prefixed with tc:, so Electron's channel names stay untouched.
func (h *Hub) emit(channel string, payload any) {
	if h.app == nil {
		return
	}
	defer func() { _ = recover() }()
	h.app.Event.Emit("tc:"+channel, payload)
}

// progress mirrors the Electron `progress(op, sender, payload)` helper.
func (h *Hub) progress(op string, payload map[string]any) {
	if payload == nil {
		payload = map[string]any{}
	}
	payload["op"] = op
	h.emit("progress", payload)
}

// logLine mirrors the `mc:log` lines the install/repair paths stream.
func (h *Hub) logLine(sessionID, kind, line string) {
	h.emit("mc:log", map[string]any{
		"sessionId": sessionID,
		"kind":      kind,
		"line":      line,
		"time":      mc.NowMillis(),
	})
}

/* ------------------------------ user data files ----------------------------- */

func (h *Hub) configFile() string   { return filepath.Join(h.userData, "config.json") }
func (h *Hub) sessionFile() string  { return filepath.Join(h.userData, "session.json") }
func (h *Hub) accountsFile() string { return filepath.Join(h.userData, "accounts.json") }

// loadConfig returns config.json as a map, preserving every key this build does
// not itself write.
func (h *Hub) loadConfig() map[string]any {
	var m map[string]any
	if !readJSON(h.configFile(), &m) || m == nil {
		return map[string]any{}
	}
	return m
}

func (h *Hub) saveConfig(cfg map[string]any) error {
	if cfg == nil {
		cfg = map[string]any{}
	}
	return writeJSON(h.configFile(), cfg)
}

// defaultDataRoot is Electron's path.join(app.getPath('appData'), 'treeclient').
func (h *Hub) defaultDataRoot() string {
	return filepath.Join(os.Getenv("APPDATA"), "treeclient")
}

// configuredDataRoot is the config value when it is absolute, else the default.
func (h *Hub) configuredDataRoot() string {
	if p := s(h.loadConfig(), "dataRoot"); p != "" && filepath.IsAbs(p) {
		return p
	}
	return h.defaultDataRoot()
}
