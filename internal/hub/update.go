package hub

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"treeclient/internal/updater"
	"treeclient/internal/util"
)

// The updater keeps one manager for the life of the process: a check result
// is cached there, so pressing "Check for updates" twice does not cost two
// lookups, and the download always acts on the manifest that was verified.
//
// Updates are automatic now: the boot sequence checks (autoUpdateBoot) during
// the loading screen, downloads in the background, and installs either right
// away (still on the loading screen) or during the next launch's loading
// screen — never as a mid-session restart. Nothing here decides whether bytes
// are safe; that stays with the signed manifest + hash checks in updater.
var (
	updInit      sync.Once
	updMgr       *updater.Manager
	updMu        sync.Mutex
	updCancel    context.CancelFunc
	updOpSeq     int
	updPhase     = "idle" // idle|checking|uptodate|available|downloading|ready|applying|error
	updLatest    = ""
	updErrMsg    = ""
	updPct       float64
	updReceived  int64
	updTotal     int64
	updSpeed     float64
	updMainReady bool
)

func (h *Hub) updateManager() *updater.Manager {
	updInit.Do(func() {
		updMgr = &updater.Manager{
			Current: appVersion,
			Dir:     filepath.Join(h.userData, "updates"),
		}
	})
	return updMgr
}

func updF64(v any) float64 {
	f, _ := v.(float64)
	return f
}

func updI64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	case int:
		return int64(n)
	}
	return 0
}

func updSetPhase(p string) {
	updMu.Lock()
	updPhase = p
	if p != "error" {
		updErrMsg = ""
	}
	updMu.Unlock()
}

func updSetErr(p, msg string) {
	updMu.Lock()
	updPhase = p
	updErrMsg = msg
	updMu.Unlock()
}

// updNoteProgress folds one download progress map into the shared boot state
// the loading screen and the Updates page poll via update:info.
func updNoteProgress(p map[string]any) {
	if p == nil {
		return
	}
	updMu.Lock()
	defer updMu.Unlock()
	switch s(p, "phase") {
	case "start":
		updPhase = "downloading"
		updPct = 0
		updErrMsg = ""
	case "download":
		updPhase = "downloading"
		updPct = updF64(p["percent"])
		updReceived = updI64(p["received"])
		updTotal = updI64(p["total"])
		updSpeed = updF64(p["speed"])
	case "verify":
		if updPhase == "downloading" {
			updPct = 100
		}
	case "done":
		updPhase = "ready"
		updPct = 100
		updErrMsg = ""
	case "error":
		updPhase = "error"
		updErrMsg = s(p, "error")
	case "cancelled":
		if updPhase == "downloading" {
			updPhase = "idle"
		}
	}
	if v := s(p, "version"); v != "" {
		updLatest = v
	}
}

func (h *Hub) addUpdateRoutes() {
	r := h.routes

	r["update:info"] = func(args []any) any {
		m := h.updateManager()
		updMu.Lock()
		phase, latest, errMsg := updPhase, updLatest, updErrMsg
		pct, recv, tot, spd, ready := updPct, updReceived, updTotal, updSpeed, updMainReady
		updMu.Unlock()
		staged := m.StagedVersion()
		if latest == "" {
			latest = staged
		}
		return map[string]any{
			"ok": true, "current": appVersion,
			"repo":      updater.RepoOwner + "/" + updater.RepoName,
			"staged":    staged,
			"dataDir":   m.Dir,
			"phase":     phase,
			"latest":    latest,
			"percent":   pct,
			"received":  recv,
			"total":     tot,
			"speed":     spd,
			"error":     errMsg,
			"mainReady": ready,
		}
	}

	// update:check resolves the latest signed release (web redirect +
	// manifest; no API quota) and answers before the page paints.
	r["update:check"] = func(args []any) any {
		o := argMap(args, 0)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res := h.updateManager().Check(ctx, b(o, "force"))
		updMu.Lock()
		if updPhase != "downloading" && updPhase != "applying" && updPhase != "checking" {
			if b(res, "ok") {
				if s(res, "latest") != "" {
					updLatest = s(res, "latest")
				}
				if b(res, "hasUpdate") {
					updPhase = "available"
				} else {
					updPhase = "uptodate"
				}
				updErrMsg = ""
			} else {
				updPhase = "error"
				updErrMsg = s(res, "error")
			}
		}
		updMu.Unlock()
		return res
	}

	// update:download answers immediately with an op id and streams its work
	// over the existing `progress` event, the same way installs do.
	r["update:download"] = func(args []any) any {
		updMu.Lock()
		if updCancel != nil {
			updMu.Unlock()
			return map[string]any{"ok": false, "error": "A download is already running."}
		}
		ctx, cancel := context.WithCancel(context.Background())
		updCancel = cancel
		updOpSeq++
		op := "launcher-update-" + itoa(int64(updOpSeq))
		updPhase = "downloading"
		updErrMsg = ""
		updMu.Unlock()

		m := h.updateManager()
		go func() {
			defer func() {
				updMu.Lock()
				updCancel = nil
				updMu.Unlock()
				cancel()
			}()
			res := m.Download(ctx, op, func(p map[string]any) {
				updNoteProgress(p)
				h.progress(op, p)
			})
			if res != nil {
				updNoteProgress(res)
				h.progress(op, res)
			}
		}()
		return map[string]any{"ok": true, "op": op}
	}

	r["update:cancel"] = func(args []any) any {
		updMu.Lock()
		c := updCancel
		updMu.Unlock()
		if c == nil {
			return map[string]any{"ok": true, "cancelled": false}
		}
		c()
		return map[string]any{"ok": true, "cancelled": true}
	}

	// update:apply hands the swap to the detached helper and then quits. The
	// delay lets this reply reach the page so it can say "Restarting"
	// instead of disappearing mid-invoke.
	r["update:apply"] = func(args []any) any {
		res, err := h.updateManager().Apply()
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		updSetPhase("applying")
		time.AfterFunc(1200*time.Millisecond, func() { h.Quit() })
		return res
	}

	// update:mainReady tells the boot sequence the loading screen is done:
	// from here on a finished download is staged for the next launch instead
	// of restarting the launcher under the user.
	r["update:mainReady"] = func(args []any) any {
		updMu.Lock()
		updMainReady = true
		updMu.Unlock()
		return map[string]any{"ok": true}
	}

	r["update:later"] = func(args []any) any {
		v := s(argMap(args, 0), "version")
		if v == "" {
			return map[string]any{"ok": false, "error": "no version given"}
		}
		h.updateManager().Skip(v)
		return map[string]any{"ok": true, "version": v}
	}

	// update:openData opens the folder the update log lives in, so a failed
	// install has a visible trail instead of a dead button.
	r["update:openData"] = func(args []any) any {
		return h.openPath(h.updateManager().Dir)
	}
}

// updApplySoon marks the applying phase and quits shortly after, giving the
// page one beat to paint "installing" before the helper takes over.
func (h *Hub) updApplySoon() {
	updSetPhase("applying")
	time.AfterFunc(900*time.Millisecond, func() { h.Quit() })
}

// autoUpdateBoot runs once per launch, in parallel with the window coming
// up: apply anything already staged, otherwise check fast and download in
// the background. Applying while the loading screen is still up is the only
// automatic install moment; once the main UI is ready a finished download
// simply waits for the next launch (step 1).
func (h *Hub) autoUpdateBoot() {
	m := h.updateManager()

	// 1) A verified download staged by an earlier run installs now.
	if v := m.StagedVersion(); v != "" && util.CompareDotted(v, appVersion) > 0 {
		updMu.Lock()
		updLatest = v
		updMu.Unlock()
		if _, err := m.Apply(); err == nil {
			h.updApplySoon()
			return
		} else {
			// Staged bytes no longer verify: drop them so the same broken
			// staging is not retried (and failing) on every launch.
			m.ClearStaged()
			updSetErr("error", err.Error())
		}
	}

	// 2) Fast check (web redirect + signed manifest).
	updSetPhase("checking")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	res := m.Check(ctx, false)
	cancel()
	if !b(res, "ok") {
		updSetErr("error", s(res, "error"))
		return
	}
	updMu.Lock()
	updLatest = s(res, "latest")
	updMu.Unlock()
	if !b(res, "hasUpdate") {
		updSetPhase("uptodate")
		return
	}
	if b(res, "manualInstall") {
		updSetPhase("available")
		return
	}

	// 3) Download now. A manual download may already be running; then the
	// boot flow simply leaves the staging to it.
	updMu.Lock()
	if updCancel != nil {
		updMu.Unlock()
		updSetPhase("available")
		return
	}
	dctx, dcancel := context.WithCancel(context.Background())
	updCancel = dcancel
	updOpSeq++
	op := "launcher-update-" + itoa(int64(updOpSeq))
	updMu.Unlock()
	defer func() {
		updMu.Lock()
		updCancel = nil
		updMu.Unlock()
		dcancel()
	}()

	updSetPhase("downloading")
	dres := m.Download(dctx, op, func(p map[string]any) {
		updNoteProgress(p)
		h.progress(op, p)
	})
	if dres == nil || !b(dres, "ok") {
		updNoteProgress(dres)
		return
	}
	updNoteProgress(dres)
	updMu.Lock()
	ready := updMainReady
	updMu.Unlock()
	if !ready {
		if _, err := m.Apply(); err == nil {
			h.updApplySoon()
		}
	}
}
