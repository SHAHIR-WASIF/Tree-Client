package hub

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"treeclient/internal/mc"
	"treeclient/internal/provision"
)

// defaultJVM is the G1 set the Electron handler substituted for a blank
// jvmArgs. It is measurably faster on a modded boot and throws fewer pauses.
const defaultJVM = "-XX:+UseG1GC -XX:+ParallelRefProcEnabled -XX:MaxGCPauseMillis=200 -Djava.net.preferIPv4Stack=true"

// resRe pulls "854x480" (any spacing, either case) out of a resolution string.
var resRe = regexp.MustCompile(`(?i)(\d+)\s*x\s*(\d+)`)

func (h *Hub) addLaunchRoutes() {
	h.routes["mc:launch"] = func(args []any) any { return h.launch(argMap(args, 0)) }
}

// launchSink forwards the process manager's output onto the renderer's existing
// mc:log / mc:status subscriptions, and brings the launcher back when the game
// window goes away.
type launchSink struct {
	h *Hub
	// errored records that the manager already reported a failed start, so the
	// handler does not emit the same status a second time.
	errored *bool
}

func (s launchSink) Log(sessionID, kind, line string) { s.h.logLine(sessionID, kind, line) }

func (s launchSink) Status(sessionID, value string, code *int) {
	if value == "errored" && s.errored != nil {
		*s.errored = true
	}
	var codeVal any
	if code != nil {
		codeVal = *code
	}
	s.h.emit("mc:status", map[string]any{
		"sessionId": sessionID,
		"value":     value,
		"code":      codeVal,
	})
	if value == "exited" || value == "crashed" || value == "errored" {
		s.h.restoreAfterGame()
	}
}

// restoreAfterGame mirrors the Electron close handler: restore if minimised,
// show, focus, then flash the taskbar if the operator moved on to something
// else in the meantime.
func (h *Hub) restoreAfterGame() {
	go func() {
		time.Sleep(250 * time.Millisecond)
		h.mu.Lock()
		quitting := h.quitting
		h.mu.Unlock()
		if quitting {
			return
		}
		h.showWindow()
		time.Sleep(600 * time.Millisecond)
		if h.win != nil && !h.win.IsFocused() {
			h.win.Flash(true)
		}
	}()
}

// primaryWorkArea is Electron's screen.getPrimaryDisplay().workAreaSize.
func (h *Hub) primaryWorkArea() (int, int) {
	if h.app != nil && h.app.Screen != nil {
		if scr := h.app.Screen.GetPrimary(); scr != nil && scr.WorkArea.Width > 0 && scr.WorkArea.Height > 0 {
			return scr.WorkArea.Width, scr.WorkArea.Height
		}
	}
	return 1920, 1080
}

// launch normalises the renderer's option object onto mc.Settings and starts the
// game. The names it accepts are the ones renderer.js actually sends: memory,
// jvmArgs and resolution are the wire names; memMB/extraJvm/width/height are the
// internal ones the Electron handler rewrote them into.
func (h *Hub) launch(opts map[string]any) map[string]any {
	sessionID := mc.SessionID()
	if opts == nil {
		opts = map[string]any{}
	}

	mcDir := strings.TrimSpace(s(opts, "mcDir"))
	versionID := strings.TrimSpace(s(opts, "versionId"))
	if mcDir == "" {
		// The Play path passes only instanceId now; resolve the folder here
		// instead of making the renderer spend a round-trip on inst:paths.
		if id := strings.TrimSpace(s(opts, "instanceId")); id != "" {
			mcDir = h.store.MinecraftDir(id)
		}
	}
	if mcDir == "" || versionID == "" {
		msg := "No game folder or version was given."
		h.logLine(sessionID, "err", msg)
		h.emit("mc:status", map[string]any{"sessionId": sessionID, "value": "errored"})
		return map[string]any{"ok": false, "error": msg, "sessionId": sessionID}
	}

	// memory: the renderer sends `memory`, older callers send `memMB`.
	memMB := int(f(opts, "memMB"))
	if !has(opts, "memMB") && has(opts, "memory") {
		memMB = int(f(opts, "memory"))
	}
	if memMB < 0 {
		memMB = 0
	}

	// JVM extras: `jvmArgs` is the wire name, `extraJvm` the internal one.
	jvm := s(opts, "extraJvm")
	if jvm == "" {
		jvm = s(opts, "jvmArgs")
	}
	if strings.TrimSpace(jvm) == "" {
		jvm = defaultJVM
	}

	// resolution: only re-derived when width/height were not supplied.
	width := int(f(opts, "width"))
	height := int(f(opts, "height"))
	if res := strings.TrimSpace(s(opts, "resolution")); res != "" && (width <= 0 || height <= 0) {
		if m := resRe.FindStringSubmatch(res); m != nil {
			width, _ = strconv.Atoi(m[1])
			height, _ = strconv.Atoi(m[2])
		} else if strings.Contains(strings.ToLower(res), "fullscreen") {
			width, height = h.primaryWorkArea()
		}
	}

	javaPath := s(opts, "javaPath")
	if javaPath == "" {
		javaPath = s(opts, "java")
	}

	settings := mc.Settings{
		McDir:         mcDir,
		VersionID:     versionID,
		GameDirectory: s(opts, "gameDirectory"),
		Username:      s(opts, "username"),
		UUID:          s(opts, "uuid"),
		Token:         s(opts, "token"),
		UserType:      s(opts, "userType"),
		ClientID:      s(opts, "clientId"),
		MemMB:         memMB,
		ExtraJVM:      jvm,
		JavaPath:      javaPath,
		Width:         width,
		Height:        height,
		InstanceID:    s(opts, "instanceId"),
	}
	if settings.Token == "" {
		settings.Token = s(opts, "accessToken")
	}

	// Launch gate: the mods on disk must be able to start together. This
	// runs at Play time (never as a boot-time scan); the verify report is
	// fingerprint-cached, so repeat launches pay ~nothing and a changed
	// mods folder pays one honest scan before Java spawns. Safe Mode skips
	// it — bypassing mods is the point of that mode. The renderer answers
	// a block with its confirm dialog and retries with allowUnsafe.
	if !b(opts, "allowUnsafe") && !b(opts, "safeMode") && settings.InstanceID != "" {
		if meta := h.store.ReadMeta(settings.InstanceID); meta != nil {
			rep := provision.Verify(mcDir, int(f(meta, "javaMajor")))
			problems := []map[string]any{}
			for _, p := range rep.Problems {
				if p.Level == "high" {
					problems = append(problems, map[string]any{"kind": p.Kind, "text": p.Text})
				}
			}
			if len(problems) > 0 {
				h.logLine(sessionID, "err", "Launch blocked - "+itoa(int64(len(problems)))+" compatibility problem(s).")
				return map[string]any{"ok": false, "blocked": true, "problems": problems, "sessionId": sessionID}
			}
		}
	}

	var errored bool
	res := h.games.Launch(settings, sessionID, launchSink{h: h, errored: &errored})
	if !res.OK {
		if res.Error != "" {
			h.logLine(sessionID, "err", res.Error)
		}
		// The paths that reach Java report "errored" through the sink; the early
		// refusals (already launching) arrive here with nothing emitted yet.
		if !errored {
			h.emit("mc:status", map[string]any{"sessionId": sessionID, "value": "errored"})
		}
		return map[string]any{"ok": false, "error": res.Error, "sessionId": sessionID}
	}

	h.logLine(sessionID, "sys", "Tree Client :: launch complete")
	return map[string]any{"ok": true, "sessionId": sessionID, "pid": res.PID}
}
