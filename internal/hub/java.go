package hub

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"treeclient/internal/jre"
	"treeclient/internal/mc"
)

func (h *Hub) addJavaRoutes() {
	r := h.routes

	r["java:list"] = func(args []any) any { return jre.List(h.store.Root()) }
	r["java:available"] = func(args []any) any { return h.javaAvailable() }
	r["java:ensure"] = func(args []any) any { return h.javaEnsure(argInt(args, 0)) }
	r["java:download"] = func(args []any) any { return h.javaDownload(javaMajorArg(args)) }

	r["mc:detectJava"] = func(args []any) any { return jre.Detect(argStr(args, 0)) }
	r["mc:chooseJava"] = func(args []any) any { return h.chooseJava() }
	r["mc:openPath"] = func(args []any) any { return h.openPath(argStr(args, 0)) }
	r["mc:preflight"] = func(args []any) any { return h.preflight(argMap(args, 0)) }
	r["mc:hsErr"] = func(args []any) any { return newestLog(argStr(args, 0), "hs_err") }
	r["mc:crashReport"] = func(args []any) any { return newestLog(argStr(args, 0), "crash-report") }
	r["mc:running"] = func(args []any) any { return h.games.Running() }
	r["mc:kill"] = func(args []any) any { return h.killSession(argStr(args, 0)) }
}

// javaMajorArg accepts both java.download(17) and java.download({major:17}).
// The renderer sends the object form from the instance sheet; the settings page
// sends the number.
func javaMajorArg(args []any) int {
	if m := argMap(args, 0); m != nil {
		return int(f(m, "major"))
	}
	return argInt(args, 0)
}

func (h *Hub) chooseJava() map[string]any {
	if h.app == nil {
		return map[string]any{"canceled": true}
	}
	d := h.app.Dialog.OpenFile()
	d.SetTitle("Select java.exe")
	d.CanChooseFiles(true)
	d.CanChooseDirectories(false)
	d.AddFilter("Java executable", "*.exe")
	d.SetDirectory("C:\\Program Files\\Java")
	if h.win != nil {
		d.AttachToWindow(h.win)
	}
	path, err := d.PromptForSingleSelection()
	if err != nil || path == "" {
		return map[string]any{"canceled": true}
	}
	return map[string]any{"canceled": false, "path": path}
}

// channels routes jre download progress onto the renderer's progress stream.
func (h *Hub) channels(op string) jre.Channels {
	return jre.Channels{
		Progress: func(p jre.Progress) {
			h.progress(op, map[string]any{
				"phase":   p.Phase,
				"current": p.Current,
				"total":   p.Total,
				"file":    p.File,
				"note":    p.Note,
				"kind":    p.Kind,
			})
		},
		Log: func(line, kind string) {
			if kind == "" {
				kind = "sys"
			}
			h.progress(op, map[string]any{"phase": "log", "kind": kind, "file": line})
		},
	}
}

// javaEnsure provisions the runtime an instance needs: private copy, then a
// compatible system install, then a Temurin download.
func (h *Hub) javaEnsure(major int) map[string]any {
	if major <= 0 {
		major = 17
	}
	path, err := jre.Ensure(h.store.Root(), major, h.channels("java-ensure"))
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "javaPath": path}
}

func (h *Hub) javaAvailable() map[string]any {
	releases, lts := jre.AvailableReleases()
	isLTS := make(map[int]bool, len(lts))
	for _, v := range lts {
		isLTS[v] = true
	}
	out := make([]map[string]any, 0, len(releases))
	for _, major := range releases {
		out = append(out, map[string]any{"major": major, "lts": isLTS[major]})
	}
	installed := jre.InstalledMajors(h.store.Root())
	sort.Ints(installed)
	return map[string]any{"ok": true, "releases": out, "installed": installed}
}

// javaDownload installs one exact major (no automatic LTS fallback) and is
// single-flight, matching the Electron guard.
func (h *Hub) javaDownload(major int) map[string]any {
	if major < 6 || major > 60 {
		return map[string]any{"ok": false, "error": "Pick a valid Java version."}
	}
	h.mu.Lock()
	if h.javaBusy {
		h.mu.Unlock()
		return map[string]any{"ok": false, "error": "A Java download is already running."}
	}
	h.javaBusy = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.javaBusy = false
		h.mu.Unlock()
	}()

	ch := h.channels("java-manual")
	h.progress("java-manual", map[string]any{
		"phase": "java", "current": 0, "total": 0,
		"note": "preparing", "file": "Java " + itoa(int64(major)),
	})
	path, err := jre.InstallMajor(h.store.Root(), major, ch)
	if err != nil {
		ch.Log(err.Error(), "warn")
		return map[string]any{"ok": false, "error": err.Error()}
	}
	h.progress("java-manual", map[string]any{
		"phase": "done", "current": 1, "total": 1,
		"note": "installed", "file": "Java " + itoa(int64(major)),
	})
	jre.InvalidateDetect()
	return map[string]any{"ok": true, "javaPath": path}
}

// preflight is what the Play button asks before it starts Java.
func (h *Hub) preflight(opts map[string]any) map[string]any {
	mcDir := s(opts, "mcDir")
	instanceID := s(opts, "instanceId")
	if mcDir == "" && instanceID != "" {
		// The Play path passes only the instance: resolving the folder here
		// saves a separate inst:paths round-trip before every launch.
		mcDir = h.store.MinecraftDir(instanceID)
	}
	versionID := s(opts, "versionId")
	out := mc.Preflight(mcDir, versionID, "")
	if ok, _ := out["ok"].(bool); !ok {
		return out
	}
	return out
}

func (h *Hub) killSession(sessionID string) map[string]any {
	if sessionID == "" {
		return map[string]any{"ok": false}
	}
	if !h.games.Kill(sessionID) {
		return map[string]any{"ok": false}
	}
	// No Forget() here: the watcher goroutine owns session cleanup after it
	// has read the stoppedByUser mark and reported the final status.
	return map[string]any{"ok": true}
}

// newestLog reads the newest crash report or hs_err log, capped at 40000 runes
// so the dialog stays responsive.
func newestLog(dir, kind string) map[string]any {
	if dir == "" {
		return map[string]any{"ok": false}
	}
	type entry struct {
		name string
		mod  int64
	}
	found := []entry{}
	scan := func(folder string, match func(string) bool) {
		entries, err := os.ReadDir(folder)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir() || !match(e.Name()) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			found = append(found, entry{name: filepath.Join(folder, e.Name()), mod: info.ModTime().UnixMilli()})
		}
	}
	if kind == "hs_err" {
		scan(dir, func(name string) bool { return strings.HasPrefix(name, "hs_err_pid") })
	} else {
		scan(filepath.Join(dir, "crash-reports"), func(name string) bool { return strings.HasSuffix(name, ".txt") })
	}
	if len(found) == 0 {
		return map[string]any{"ok": false}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].mod > found[j].mod })
	raw, err := os.ReadFile(found[0].name)
	if err != nil {
		return map[string]any{"ok": false}
	}
	text := string(raw)
	if len(text) > 40000 {
		text = text[:40000]
	}
	return map[string]any{"ok": true, "file": filepath.Base(found[0].name), "text": text, "mtime": found[0].mod}
}
