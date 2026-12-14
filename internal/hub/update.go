package hub

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"treeclient/internal/updater"
)

// The updater keeps one manager for the life of the process: a check result is
// cached there, so pressing "Check for updates" twice in Settings does not cost
// two anonymous GitHub API calls, and the download always acts on the manifest
// that was actually verified.
var (
	updInit   sync.Once
	updMgr    *updater.Manager
	updMu     sync.Mutex
	updCancel context.CancelFunc
	updOpSeq  int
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

func (h *Hub) addUpdateRoutes() {
	r := h.routes

	r["update:info"] = func(args []any) any {
		m := h.updateManager()
		return map[string]any{
			"ok":      true,
			"current": appVersion,
			"repo":    updater.RepoOwner + "/" + updater.RepoName,
			"staged":  m.StagedVersion(),
			"dataDir": m.Dir,
		}
	}

	// update:check is synchronous on purpose: it is two small GETs with a
	// 40-second ceiling, and the sheet needs the answer before it can paint.
	r["update:check"] = func(args []any) any {
		o := argMap(args, 0)
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		return h.updateManager().Check(ctx, b(o, "force"))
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
		updMu.Unlock()

		m := h.updateManager()
		go func() {
			defer func() {
				updMu.Lock()
				updCancel = nil
				updMu.Unlock()
				cancel()
			}()
			res := m.Download(ctx, op, func(p map[string]any) { h.progress(op, p) })
			if res != nil {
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
	// delay lets this reply reach the page so the sheet can say "Restarting"
	// instead of disappearing mid-invoke.
	r["update:apply"] = func(args []any) any {
		res, err := h.updateManager().Apply()
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		time.AfterFunc(1200*time.Millisecond, func() { h.Quit() })
		return res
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
