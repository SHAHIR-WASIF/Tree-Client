package hub

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"treeclient/internal/util"
)

// errAborted is the internal signal a cancelled copy returns.
var errAborted = errors.New("cancelled")

// appVersion is what the About panel and the updater compare against.
const appVersion = "4.0.0"

func (h *Hub) addAppRoutes() {
	r := h.routes

	r["app:info"] = func(args []any) any { return h.appInfo() }
	r["app:backend"] = func(args []any) any { return h.backend() }
	r["app:openExternal"] = func(args []any) any { return h.openExternal(argStr(args, 0)) }
	r["app:copy"] = func(args []any) any { return h.copyText(argStr(args, 0)) }

	r["app:win-min"] = func(args []any) any { return h.winMin() }
	r["app:win-maxtoggle"] = func(args []any) any { return h.winMaxToggle() }
	r["app:win-ismax"] = func(args []any) any { return h.winIsMax() }
	r["app:win-quit"] = func(args []any) any { return h.winQuit() }
	r["app:win-close"] = func(args []any) any { return h.winClose() }

	r["app:dataRoot"] = func(args []any) any { return map[string]any{"root": h.store.Root()} }
	r["app:sysinfo"] = func(args []any) any { return map[string]any{"totalMemMB": totalMemMB()} }
	r["app:openData"] = func(args []any) any { return h.openPath(h.store.Root()) }

	r["app:pickJava"] = func(args []any) any { return h.pickJava() }
	r["app:chooseDataRoot"] = func(args []any) any { return h.chooseDataRoot() }
	r["app:useDataRoot"] = func(args []any) any { return h.useDataRoot(argStr(args, 0)) }
	r["app:migrateDataRoot"] = func(args []any) any { return h.migrateDataRoot(s(argMap(args, 0), "dest")) }
	r["app:cancelMigration"] = func(args []any) any { return h.cancelMigration() }
	r["app:resetAllData"] = func(args []any) any { return h.resetAllData() }

	r["app:launchTarget"] = func(args []any) any {
		h.mu.Lock()
		id := h.launchID
		h.launchID = ""
		h.mu.Unlock()
		return map[string]any{"ok": true, "id": id}
	}
}

func (h *Hub) appInfo() map[string]any {
	return map[string]any{
		"platform":   "win32",
		"arch":       archName(),
		"appVersion": appVersion,
	}
}

// backend replaces the .NET sidecar report: the native engine is now the same
// process, so there is no separate binary that can be missing or dead.
func (h *Hub) backend() map[string]any {
	return map[string]any{
		"available": true,
		"version":   "1.0",
		"cores":     runtime.NumCPU(),
		"runtime":   "go",
		"dead":      false,
	}
}

func (h *Hub) openExternal(url string) map[string]any {
	if h.app != nil && url != "" {
		_ = h.app.Browser.OpenURL(url)
	}
	return map[string]any{"ok": true}
}

func (h *Hub) copyText(text string) map[string]any {
	if h.app != nil {
		h.app.Clipboard.SetText(text)
	}
	return map[string]any{"ok": true}
}

/* ------------------------------ window chrome ------------------------------- */

func (h *Hub) winMin() map[string]any {
	if h.win != nil {
		h.win.Minimise()
	}
	return map[string]any{"ok": true}
}

func (h *Hub) winMaxToggle() map[string]any {
	if h.win == nil {
		return map[string]any{"ok": false, "maximized": false}
	}
	if h.win.IsMaximised() {
		h.win.UnMaximise()
	} else {
		h.win.Maximise()
	}
	return map[string]any{"ok": true, "maximized": h.win.IsMaximised()}
}

func (h *Hub) winIsMax() map[string]any {
	if h.win == nil {
		return map[string]any{"ok": false, "maximized": false}
	}
	return map[string]any{"ok": true, "maximized": h.win.IsMaximised()}
}

func (h *Hub) winQuit() map[string]any {
	h.mu.Lock()
	h.quitting = true
	h.mu.Unlock()
	if h.app != nil {
		h.app.Quit()
	}
	return map[string]any{"ok": true}
}

// winClose honours the "keep chat alive" background setting: with a tray icon
// present the window hides instead of quitting, exactly as Electron did.
func (h *Hub) winClose() map[string]any {
	h.mu.Lock()
	quitting := h.quitting
	h.mu.Unlock()
	if quitting || h.app == nil {
		return map[string]any{"ok": true, "hidden": false}
	}
	if h.hideOnClose() {
		if h.win != nil {
			h.win.Hide()
		}
		return map[string]any{"ok": true, "hidden": true}
	}
	h.app.Quit()
	return map[string]any{"ok": true, "hidden": false}
}

// hideOnClose reports whether closing should hide to the tray. Background mode
// defaults to on (Electron: cfg.background !== false).
func (h *Hub) hideOnClose() bool {
	cfg := h.loadConfig()
	if has(cfg, "background") {
		if v, ok := cfg["background"].(bool); ok && !v {
			return false
		}
	}
	h.mu.Lock()
	ready := h.trayReady
	h.mu.Unlock()
	return ready
}

func (h *Hub) showWindow() {
	if h.win == nil {
		return
	}
	if h.win.IsMinimised() {
		h.win.Restore()
	}
	h.win.Show()
	h.win.Focus()
}

/* --------------------------------- dialogs ---------------------------------- */

func (h *Hub) pickJava() map[string]any {
	if h.app == nil {
		return map[string]any{"canceled": true}
	}
	d := h.app.Dialog.OpenFile()
	d.SetTitle("Pick java.exe for this instance")
	d.SetButtonText("Use this Java")
	d.CanChooseFiles(true)
	d.CanChooseDirectories(false)
	d.AddFilter("Java", "*.exe")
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

func (h *Hub) chooseDataRoot() map[string]any {
	if h.app == nil {
		return map[string]any{"canceled": true}
	}
	d := h.app.Dialog.OpenFile()
	d.SetTitle("Choose a folder for Tree Client game files")
	d.SetButtonText("Use this folder")
	d.CanChooseFiles(false)
	d.CanChooseDirectories(true)
	d.CanCreateDirectories(true)
	if h.win != nil {
		d.AttachToWindow(h.win)
	}
	path, err := d.PromptForSingleSelection()
	if err != nil || path == "" {
		return map[string]any{"canceled": true}
	}
	return map[string]any{"canceled": false, "path": path}
}

/* --------------------------------- storage ---------------------------------- */

// samePath compares two absolute paths the way the Electron checks did.
func samePath(a, b string) bool {
	return strings.EqualFold(cleanPath(a), cleanPath(b))
}

func cleanPath(p string) string {
	if p == "" {
		return p
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	return strings.TrimRight(abs, `\/`)
}

func (h *Hub) openPath(path string) map[string]any {
	if path == "" {
		return map[string]any{"ok": false, "error": "empty path"}
	}
	var err error
	if h.app != nil {
		err = h.app.Browser.OpenFile(path)
	}
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true}
}

// revealNotepad walks up from a file and asks Explorer to select it.
func revealInExplorer(path string) error {
	if path == "" {
		return errors.New("empty path")
	}
	cmd := exec.Command("explorer.exe", "/select,"+path)
	return cmd.Start()
}

// dirHasData reports whether a folder holds real files. Empty scaffolding
// folders do not count, so a bare servers/ created at boot never blocks setup.
func dirHasData(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if name == ".trash" || name == ".mp-work" || strings.HasPrefix(name, ".deleting-") {
			continue
		}
		if e.IsDir() {
			if dirHasData(filepath.Join(dir, name)) {
				return true
			}
			continue
		}
		return true
	}
	return false
}

func (h *Hub) useDataRoot(rawRoot string) map[string]any {
	if h.migrating() {
		return map[string]any{"ok": false, "error": "A migration is already running."}
	}
	if len(h.games.Running()) > 0 {
		return map[string]any{"ok": false, "error": "Close Minecraft and finish installs before changing folders."}
	}
	raw := strings.TrimSpace(rawRoot)
	if raw == "" {
		return map[string]any{"ok": false, "error": "Choose a folder."}
	}
	cur := h.store.Root()
	if samePath(raw, cur) {
		return map[string]any{"ok": true, "root": cur}
	}
	if dirHasData(cur) {
		return map[string]any{"ok": false, "error": "The current data folder already has files. Use Settings -> Storage -> Game files migration to move them."}
	}
	if err := os.MkdirAll(raw, 0o755); err != nil {
		return map[string]any{"ok": false, "error": "Cannot create that folder: " + err.Error()}
	}
	cfg := h.loadConfig()
	cfg["dataRoot"] = cleanPath(raw)
	_ = h.saveConfig(cfg)
	h.store.SetRoot(cleanPath(raw))
	// The empty default folder is removed so it is never recreated later.
	if !dirHasData(cur) && filepath.Dir(cleanPath(cur)) != cleanPath(cur) {
		_ = os.RemoveAll(cur)
	}
	return map[string]any{"ok": true, "root": h.store.Root()}
}

func (h *Hub) migrating() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.migrateOn
}

func (h *Hub) cancelMigration() map[string]any {
	h.mu.Lock()
	ch := h.migrateAb
	h.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
	return map[string]any{"ok": true}
}

// migrateDataRoot copies every entry to an empty folder, verifies the copy by
// file count and byte total, switches the configured root, then removes the old
// tree. A cancelled or failed run leaves the destination reusable.
func (h *Hub) migrateDataRoot(rawDest string) map[string]any {
	if h.migrating() {
		return map[string]any{"ok": false, "error": "A migration is already running."}
	}
	src := h.store.Root()
	dest := strings.TrimSpace(rawDest)
	copied := []string{}
	switched := false

	log := func(line, kind string) {
		h.progress("migrate", map[string]any{"phase": "log", "kind": kind, "file": line})
	}

	abort := make(chan struct{})
	h.mu.Lock()
	h.migrateOn = true
	h.migrateAb = abort
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.migrateOn = false
		h.migrateAb = nil
		h.mu.Unlock()
	}()

	aborted := func() bool {
		select {
		case <-abort:
			return true
		default:
			return false
		}
	}

	fail := func(msg string, cancelled bool) map[string]any {
		out := map[string]any{"ok": false, "error": msg, "cancelled": cancelled}
		if !switched {
			for _, name := range copied {
				_ = os.RemoveAll(filepath.Join(dest, name))
			}
		}
		return out
	}

	if dest == "" {
		return fail("Choose a destination folder.", false)
	}
	dest = cleanPath(dest)
	ns := cleanPath(src)
	nd := dest
	if samePath(ns, nd) {
		return fail("Destination is the current data folder.", false)
	}
	if strings.HasPrefix(strings.ToLower(nd), strings.ToLower(ns)+string(filepath.Separator)) {
		return fail("Destination cannot be inside the current data folder.", false)
	}
	if strings.HasPrefix(strings.ToLower(ns), strings.ToLower(nd)+string(filepath.Separator)) {
		return fail("Destination cannot contain the current data folder.", false)
	}
	if len(h.games.Running()) > 0 {
		return fail("Close Minecraft, stop servers and finish installs before migrating.", false)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return fail("Cannot create that folder: "+err.Error(), false)
	}
	if entries, err := os.ReadDir(dest); err == nil && len(entries) > 0 {
		return fail("Choose an empty folder - the destination already has files.", false)
	}

	h.progress("migrate", map[string]any{"phase": "migrate", "current": 0, "total": 0, "note": "scanning", "file": ""})
	log("Scanning "+src+"...", "sys")

	srcEntries, err := os.ReadDir(src)
	if err != nil && !os.IsNotExist(err) {
		return fail("Cannot read the current data folder: "+err.Error(), false)
	}
	names := make([]string, 0, len(srcEntries))
	for _, e := range srcEntries {
		if e.Name() == ".trash" || e.Name() == ".mp-work" || strings.HasPrefix(e.Name(), ".deleting-") {
			continue
		}
		names = append(names, e.Name())
	}

	files, bytes := measureTrees(src, names)
	if aborted() {
		return fail("Migration cancelled.", true)
	}
	if free := freeSpace(dest); free > 0 && free < bytes+32*1024*1024 {
		return fail("Not enough free space at the destination ("+itoa(bytes/(1024*1024))+" MB needed).", false)
	}
	log("Copying "+itoa(files)+" file(s), "+oneDecimal(bytes)+" MB...", "sys")

	var done int64
	for _, name := range names {
		if aborted() {
			return fail("Migration cancelled.", true)
		}
		srcPath := filepath.Join(src, name)
		dstPath := filepath.Join(dest, name)
		info, err := os.Lstat(srcPath)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		copied = append(copied, name)
		if info.IsDir() {
			err = copyTree(srcPath, dstPath, func(size int64, file string) {
				done += size
				h.progress("migrate", map[string]any{
					"phase": "migrate", "current": done, "total": bytes,
					"note": "copying", "file": name + " / " + file,
				})
			}, aborted)
		} else {
			err = copyOne(srcPath, dstPath)
			done += info.Size()
			h.progress("migrate", map[string]any{
				"phase": "migrate", "current": done, "total": bytes,
				"note": "copying", "file": name,
			})
		}
		if err != nil {
			if aborted() {
				return fail("Migration cancelled.", true)
			}
			return fail("Copy failed on "+name+": "+err.Error(), false)
		}
	}

	h.progress("migrate", map[string]any{"phase": "migrate", "current": bytes, "total": bytes, "note": "verifying", "file": ""})
	log("Verifying the copy...", "sys")
	checkFiles, checkBytes := measureTrees(dest, copied)
	if checkFiles != files || checkBytes != bytes {
		return fail("Verification failed ("+itoa(checkFiles)+" of "+itoa(files)+" files copied). Nothing was switched.", false)
	}

	cfg := h.loadConfig()
	cfg["dataRoot"] = dest
	_ = h.saveConfig(cfg)
	h.store.SetRoot(dest)
	switched = true

	log("Removing the old folder completely...", "sys")
	oldRemoved := removeWithRetry(src)
	if !oldRemoved {
		cfg2 := h.loadConfig()
		cfg2["pendingDataRootDelete"] = src
		_ = h.saveConfig(cfg2)
		log("The old folder is still locked - deletion will be retried on the next launch.", "warn")
	}
	log("Migration complete. Data folder: "+dest, "sys")
	return map[string]any{"ok": true, "root": dest, "files": files, "bytes": bytes, "oldRemoved": oldRemoved}
}

func oneDecimal(n int64) string {
	whole := n / (1024 * 1024)
	frac := (n % (1024 * 1024)) * 10 / (1024 * 1024)
	return itoa(whole) + "." + itoa(frac)
}

// measureTrees totals files and bytes for the named children of dir.
func measureTrees(dir string, names []string) (int64, int64) {
	var files, bytes int64
	for _, n := range names {
		_ = filepath.WalkDir(filepath.Join(dir, n), func(_ string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if info, err := d.Info(); err == nil {
				files++
				bytes += info.Size()
			}
			return nil
		})
	}
	return files, bytes
}

// copyTree copies one directory recursively, reporting each file's size.
func copyTree(src, dst string, onFile func(size int64, name string), aborted func() bool) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if aborted() {
			return errAborted
		}
		srcPath := filepath.Join(src, e.Name())
		dstPath := filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := copyTree(srcPath, dstPath, onFile, aborted); err != nil {
				return err
			}
			continue
		}
		if err := copyOne(srcPath, dstPath); err != nil {
			return err
		}
		var size int64
		if info, err := os.Stat(dstPath); err == nil {
			size = info.Size()
		}
		onFile(size, e.Name())
	}
	return nil
}

func copyOne(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func removeWithRetry(dir string) bool {
	if cleanPath(dir) == "" || filepath.Dir(cleanPath(dir)) == cleanPath(dir) {
		return false // never wipe a drive root
	}
	for attempt := 0; attempt < 3; attempt++ {
		if err := os.RemoveAll(dir); err == nil {
			if !util.FileExists(dir) {
				return true
			}
		}
		time.Sleep(450 * time.Millisecond)
	}
	return !util.FileExists(dir)
}

func freeSpace(dir string) int64 { return freeSpaceAt(dir) }

// resetAllData clears the user profile and stages the data root aside so the UI
// unlocks immediately while the tree is deleted in the background.
func (h *Hub) resetAllData() map[string]any {
	for _, sess := range h.games.Running() {
		if id, ok := sess["sessionId"].(string); ok {
			h.games.Kill(id)
		}
	}
	for _, name := range []string{"session.json", "accounts.json", "config.json", "running-games.json", "update-state.json", "pending-update", "ws-backups"} {
		_ = os.RemoveAll(filepath.Join(h.userData, name))
	}
	root := h.store.Root()
	staged := root + ".deleting-" + itoa(time.Now().UnixNano()/1e6)
	if err := os.Rename(root, staged); err == nil {
		go func() {
			for i := 0; i < 5; i++ {
				if err := os.RemoveAll(staged); err == nil {
					return
				}
				time.Sleep(400 * time.Millisecond)
			}
		}()
	} else {
		_ = os.RemoveAll(root)
	}
	return map[string]any{"ok": true}
}

// cleanupObsoleteDataRoot finishes a migration whose old folder was locked at
// the time. Runs once at startup, never recreating the stale folder.
func (h *Hub) cleanupObsoleteDataRoot() {
	pending := strings.TrimSpace(s(h.loadConfig(), "pendingDataRootDelete"))
	if pending == "" || !filepath.IsAbs(pending) {
		return
	}
	current := cleanPath(h.store.Root())
	target := cleanPath(pending)
	if samePath(target, current) {
		return
	}
	if filepath.Dir(target) == target {
		return
	}
	if strings.HasPrefix(strings.ToLower(current), strings.ToLower(target)+string(filepath.Separator)) {
		return
	}
	go func() {
		time.Sleep(2500 * time.Millisecond)
		if err := os.RemoveAll(target); err != nil {
			return
		}
		cfg := h.loadConfig()
		if strings.TrimSpace(s(cfg, "pendingDataRootDelete")) == pending {
			delete(cfg, "pendingDataRootDelete")
			_ = h.saveConfig(cfg)
		}
	}()
}

func archName() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "arm64":
		return "arm64"
	case "386":
		return "ia32"
	}
	return runtime.GOARCH
}

/* --------------------------- main-package surface --------------------------- */
//
// main.go builds the application around this service, so a handful of the
// internals have to be reachable from package main: the tray and the second
// instance both surface the window, the titlebar listens for maximise changes,
// and the window's own close button has to ask whether closing means hiding.

// ShowWindow brings the launcher back to the front.
func (h *Hub) ShowWindow() { h.showWindow() }

// SetTrayReady records that a tray icon exists. Without one, closing the window
// has to really quit or the launcher becomes unreachable.
func (h *Hub) SetTrayReady(ready bool) {
	h.mu.Lock()
	h.trayReady = ready
	h.mu.Unlock()
}

// Quitting reports whether Quit has already been chosen, so the native close
// path stops intercepting.
func (h *Hub) Quitting() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.quitting
}

// HideOnClose is the native-close counterpart of app:win-close.
func (h *Hub) HideOnClose() bool { return h.hideOnClose() }

// WinState publishes the maximise flag the custom titlebar paints from.
func (h *Hub) WinState(maximized bool) {
	h.emit("app:win-state", map[string]any{"maximized": maximized})
}

// Quit exits the application even while background mode would otherwise keep it
// in the tray.
func (h *Hub) Quit() { h.winQuit() }

// Startup runs the boot-time housekeeping Electron did before the window
// painted: finish staged instance deletions, and delete a previous data folder
// whose removal was blocked at migration time.
func (h *Hub) Startup() {
	go h.store.SweepTrash()
	h.cleanupObsoleteDataRoot()
	// Signed-update check starts with the process, in parallel with the
	// window: by the time the loading screen paints, the answer is usually
	// already on its way.
	go h.autoUpdateBoot()
}
