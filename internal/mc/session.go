package mc

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"treeclient/internal/fsx"
	"treeclient/internal/util"
)

// Sink is where a running game's output goes. The hub implements it on top of
// the Wails event bus, so the renderer's existing mc:log / mc:status
// subscriptions keep working untouched.
type Sink interface {
	Log(sessionID, kind, line string)
	Status(sessionID, value string, code *int)
}

// NativeMarker records a completed natives extraction so repeat launches skip
// the unpack.
const NativeMarker = ".ws-natives-ok"

// ExtractNatives unpacks every native jar into dir once, guarded by a marker.
// Returns the number of files now present.
func ExtractNatives(nativeJars []string, dir string) int {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0
	}
	if len(nativeJars) == 0 {
		return 0
	}
	marker := filepath.Join(dir, NativeMarker)
	if util.FileExists(marker) {
		// Already unpacked by an earlier launch: report what is on disk so
		// the caller does not warn about an empty extraction.
		entries, err := os.ReadDir(dir)
		if err != nil {
			return 0
		}
		count := 0
		for _, e := range entries {
			if e.Name() != NativeMarker {
				count++
			}
		}
		return count
	}
	anyOK := false
	for _, jar := range nativeJars {
		if _, err := fsx.ExtractZip(jar, dir); err == nil {
			anyOK = true
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	count := 0
	for _, e := range entries {
		if e.Name() != NativeMarker {
			count++
		}
	}
	if anyOK && len(entries) > 1 {
		_ = os.WriteFile(marker, []byte("ok"), 0o644)
	}
	return count
}

type session struct {
	sessionID  string
	instanceID string
	cmd        *exec.Cmd
	exited     bool
	exitCode   int
}

// Manager owns the launcher's live game processes.
type Manager struct {
	mu           sync.Mutex
	sessions     map[string]*session
	flights      map[string]bool // single-flight key -> in progress
	stoppedByUser map[string]bool
}

// NewManager returns an empty process table.
func NewManager() *Manager {
	return &Manager{
		sessions:      map[string]*session{},
		flights:       map[string]bool{},
		stoppedByUser: map[string]bool{},
	}
}

// ErrAlreadyLaunching is the single-flight refusal.
var ErrAlreadyLaunching = errors.New("this instance is already launching - please wait")

// LaunchResult mirrors the renderer's {ok, sessionId, pid} / {ok:false, error}.
type LaunchResult struct {
	OK        bool   `json:"ok"`
	SessionID string `json:"sessionId"`
	PID       int    `json:"pid,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Launch builds and spawns the game. The child is detached so it survives the
// launcher closing, and its output is streamed to sink line by line.
func (m *Manager) Launch(opts Settings, sessionID string, sink Sink) LaunchResult {
	flightKey := opts.McDir + "|" + opts.VersionID
	m.mu.Lock()
	if m.flights[flightKey] {
		m.mu.Unlock()
		return LaunchResult{OK: false, SessionID: sessionID, Error: ErrAlreadyLaunching.Error()}
	}
	m.flights[flightKey] = true
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.flights, flightKey)
		m.mu.Unlock()
	}()

	sink.Status(sessionID, "launching", nil)

	cmd := BuildCommand(opts)
	if len(cmd.Errors) > 0 {
		msg := "Cannot start Minecraft:\n  - " + joinErrors(cmd.Errors)
		sink.Log(sessionID, "err", msg)
		sink.Status(sessionID, "errored", nil)
		return LaunchResult{OK: false, SessionID: sessionID, Error: msg}
	}

	javaExe := opts.JavaPath
	if javaExe == "" {
		sink.Log(sessionID, "err", "No Java installation was found. Install Java 17 or later, or choose a Java path in Settings.")
		sink.Status(sessionID, "errored", nil)
		return LaunchResult{OK: false, SessionID: sessionID, Error: "no Java installation was found"}
	}

	_ = os.MkdirAll(cmd.Cwd, 0o755)
	sink.Log(sessionID, "sys", "Tree Client :: starting Minecraft")
	sink.Log(sessionID, "sys", "Java    : "+javaExe)
	sink.Log(sessionID, "sys", "Version : "+opts.VersionID)
	sink.Log(sessionID, "sys", "Folder  : "+opts.McDir)
	sink.Log(sessionID, "sys", "CWD     : "+cmd.Cwd)
	if len(cmd.Warnings) > 0 {
		sink.Log(sessionID, "warn", itoa(len(cmd.Warnings))+" library JAR(s) were not found locally. The game may fail if they are required.")
		example := ""
		limit := len(cmd.Warnings)
		if limit > 3 {
			limit = 3
		}
		for i := 0; i < limit; i++ {
			if i > 0 {
				example += "\n  "
			}
			example += cmd.Warnings[i]
		}
		sink.Log(sessionID, "warn", "  Missing example: "+example)
	}
	if len(cmd.NativeJars) > 0 {
		sink.Log(sessionID, "sys", "Extracting "+itoa(len(cmd.NativeJars))+" native library jar(s)...")
		n := ExtractNatives(cmd.NativeJars, cmd.NativesDir)
		if n > 0 {
			sink.Log(sessionID, "sys", "Extracted "+itoa(n)+" native file(s).")
		} else {
			sink.Log(sessionID, "warn", "Warning: natives extraction produced no files - the game may fail to find lwjgl/openal.")
		}
	}
	sink.Log(sessionID, "sys", "Starting Java process...")

	child := exec.Command(javaExe, cmd.Args...)
	child.Dir = cmd.Cwd
	detach(child)

	stdout, err := child.StdoutPipe()
	if err != nil {
		sink.Log(sessionID, "err", "Failed to start Java: "+err.Error())
		sink.Status(sessionID, "errored", nil)
		return LaunchResult{OK: false, SessionID: sessionID, Error: err.Error()}
	}
	stderr, err := child.StderrPipe()
	if err != nil {
		sink.Log(sessionID, "err", "Failed to start Java: "+err.Error())
		sink.Status(sessionID, "errored", nil)
		return LaunchResult{OK: false, SessionID: sessionID, Error: err.Error()}
	}
	if err := child.Start(); err != nil {
		sink.Log(sessionID, "err", "Failed to start Java: "+err.Error())
		sink.Status(sessionID, "errored", nil)
		return LaunchResult{OK: false, SessionID: sessionID, Error: err.Error()}
	}

	s := &session{sessionID: sessionID, instanceID: opts.InstanceID, cmd: child}
	m.mu.Lock()
	m.sessions[sessionID] = s
	m.mu.Unlock()

	pump := func(r io.Reader, kind string) {
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if line != "" {
				sink.Log(sessionID, kind, line)
			}
		}
	}
	sink.Status(sessionID, "running", nil)
	go pump(stdout, "out")
	go pump(stderr, "err")

	go func() {
		err := child.Wait()
		code := 0
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		m.mu.Lock()
		s.exited = true
		s.exitCode = code
		stopped := s.instanceID != "" && m.stoppedByUser[sessionID]
		m.mu.Unlock()

		sink.Log(sessionID, "sys", "Minecraft process ended. Exit code: "+itoa(code))
		value := "crashed"
		if stopped {
			value = "exited"
		} else if code == 0 {
			value = "exited"
		}
		sink.Status(sessionID, value, &code)
		// Self-cleanup: the hub must not Forget() us at kill time — that
		// deleted the stoppedByUser mark before we read it above and turned
		// deliberate stops into "crashed".
		m.mu.Lock()
		delete(m.sessions, sessionID)
		delete(m.stoppedByUser, sessionID)
		m.mu.Unlock()
	}()

	return LaunchResult{OK: true, SessionID: sessionID, PID: child.Process.Pid}
}

func joinErrors(list []string) string {
	out := ""
	for i, e := range list {
		if i > 0 {
			out += "\n  - "
		}
		out += e
	}
	return out
}

// Running lists live sessions as {instanceId, sessionId}.
func (m *Manager) Running() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]map[string]any, 0, len(m.sessions))
	keys := make([]string, 0, len(m.sessions))
	for k := range m.sessions {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := m.sessions[k]
		if s.exited {
			continue
		}
		out = append(out, map[string]any{"instanceId": s.instanceID, "sessionId": s.sessionID})
	}
	return out
}

// Kill stops one session and marks it as a deliberate stop so the exit reports
// "exited", not "crashed".
func (m *Manager) Kill(sessionID string) bool {
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	if ok {
		if m.stoppedByUser == nil {
			m.stoppedByUser = map[string]bool{}
		}
		m.stoppedByUser[sessionID] = true
	}
	m.mu.Unlock()
	if !ok || s.cmd == nil || s.cmd.Process == nil {
		return false
	}
	_ = killTree(s.cmd)
	return true
}

// Forget drops a finished session record.
func (m *Manager) Forget(sessionID string) {
	m.mu.Lock()
	delete(m.sessions, sessionID)
	delete(m.stoppedByUser, sessionID)
	m.mu.Unlock()
}

// SessionID mints a fresh id in the same shape crypto.randomUUID produced.
func SessionID() string {
	return uuidV4()
}

// Preflight describes a version for the Play button: jar present, libraries
// resolved, asset index on disk.
func Preflight(mcDir, versionID, assetIndexID string) map[string]any {
	v, err := ResolveVersion(mcDir, versionID)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	jar := GameJarPath(mcDir, v)
	libs := CollectLibraries(mcDir, v)
	indexID := assetIndexID
	if indexID == "" && v.AssetIndex != nil {
		indexID = v.AssetIndex.ID
	}
	hasAssets := true
	if indexID != "" {
		hasAssets = util.FileExists(filepath.Join(mcDir, "assets", "indexes", indexID+".json"))
	}
	javaMajor := 0
	if v.JavaVersion != nil {
		javaMajor = v.JavaVersion.MajorVersion
	}
	return map[string]any{
		"ok":          true,
		"resolvedId":  v.ID,
		"mainClass":   v.MainClass,
		"type":        v.Type,
		"jarFile":     jar,
		"hasJar":      util.FileExists(jar),
		"assetIndex":  indexID,
		"hasAssets":   hasAssets,
		"javaMajor":   javaMajor,
		"libraries":   len(libs.CP),
		"nativeJars":  len(libs.NativeJars),
		"missing":     len(libs.Missing),
		"missingList": libs.Missing,
	}
}

// NowMillis is a small helper for callers that timestamp session data.
func NowMillis() int64 { return time.Now().UnixMilli() }
