package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"treeclient/internal/srv"
)

// sv points the server engine at the current data root before every call.
// The root can change mid-session (useDataRoot / migrateDataRoot), so reading
// it from the store each time is cheaper than keeping two copies in sync.
func (h *Hub) sv() *srv.Manager {
	h.srv.SetRoot(h.store.Root())
	return h.srv
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case string:
		var out int64
		for _, r := range n {
			if r < '0' || r > '9' {
				break
			}
			out = out*10 + int64(r-'0')
		}
		return out
	}
	return 0
}

func errReply(err error) map[string]any {
	msg := "Unknown error."
	if err != nil {
		msg = err.Error()
		if msg == "" {
			msg = "Unknown error."
		}
	}
	return map[string]any{"ok": false, "error": msg}
}

func okReply() map[string]any { return map[string]any{"ok": true} }

// accountType is what defaultOnlineMode keys off (session type/mode).
func (h *Hub) accountType() string {
	sess := h.loadSession()
	if sess == nil {
		return ""
	}
	if t := s(sess, "type"); t != "" {
		return t
	}
	return s(sess, "mode")
}

func (h *Hub) addServerRoutes() {
	r := h.routes

	r["srv:list"] = func(args []any) any { return h.sv().List() }

	r["srv:hardware"] = func(args []any) any { return h.sv().DetectHardware(false) }

	r["srv:recommend"] = func(args []any) any {
		hw := h.sv().DetectHardware(false)
		total := int64(0)
		if mem, ok := hw["mem"].(map[string]any); ok {
			total = toInt64(mem["totalMB"])
		}
		return srv.RecommendResources(total)
	}

	r["srv:softversions"] = func(args []any) any {
		return h.sv().SoftwareVersions(context.Background())
	}

	r["srv:loadervers"] = func(args []any) any {
		o := argMap(args, 0)
		list, err := h.sv().LoaderVersions(context.Background(), s(o, "software"), s(o, "mc"))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "versions": list}
	}

	r["srv:upnp"] = func(args []any) any {
		o := argMap(args, 0)
		op := s(o, "op")
		if op == "" {
			op = "status"
		}
		port := argIntDefault(o, "port", 25565)
		m := h.sv()
		switch op {
		case "map":
			res, err := m.UpnpMap(port, s(o, "id"))
			if err != nil {
				return errReply(err)
			}
			res["ok"] = true
			return res
		case "unmap":
			return m.UpnpUnmap(port)
		default:
			status := m.UpnpStatus(port)
			status["ok"] = true
			return status
		}
	}

	r["srv:icon-get"] = func(args []any) any {
		return map[string]any{"ok": true, "dataUrl": h.sv().IconGet(argStr(args, 0))}
	}

	r["srv:icon-save"] = func(args []any) any {
		o := argMap(args, 0)
		if err := h.sv().IconSave(s(o, "id"), s(o, "dataUrl")); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["srv:icon-remove"] = func(args []any) any {
		if err := h.sv().IconRemove(argStr(args, 0)); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["srv:net"] = func(args []any) any {
		o := argMap(args, 0)
		return h.sv().NetInfo(argIntDefault(o, "port", 25565), s(o, "id"))
	}

	r["srv:portfree"] = func(args []any) any {
		o := argMap(args, 0)
		return srv.PortFree(argIntDefault(o, "port", 25565))
	}

	r["srv:firewall-add"] = func(args []any) any {
		o := argMap(args, 0)
		res, err := srv.FirewallAdd(argIntDefault(o, "port", 25565), b(o, "voice"))
		if err != nil {
			return errReply(err)
		}
		return res
	}

	r["srv:choose-folder"] = func(args []any) any {
		if h.app == nil {
			return map[string]any{"canceled": true}
		}
		d := h.app.Dialog.OpenFile()
		d.SetTitle("Pick a world folder (must contain level.dat)")
		d.CanChooseFiles(false)
		d.CanChooseDirectories(true)
		if h.win != nil {
			d.AttachToWindow(h.win)
		}
		p, err := d.PromptForSingleSelection()
		if err != nil || p == "" {
			return map[string]any{"canceled": true}
		}
		return map[string]any{"canceled": false, "path": p}
	}

	r["srv:choose-zip"] = func(args []any) any {
		if h.app == nil {
			return map[string]any{"canceled": true}
		}
		d := h.app.Dialog.OpenFile()
		d.SetTitle("Pick a world .zip (must contain level.dat)")
		d.CanChooseFiles(true)
		d.CanChooseDirectories(false)
		d.AddFilter("ZIP archive", "*.zip")
		if h.win != nil {
			d.AttachToWindow(h.win)
		}
		p, err := d.PromptForSingleSelection()
		if err != nil || p == "" {
			return map[string]any{"canceled": true}
		}
		return map[string]any{"canceled": false, "path": p}
	}

	r["srv:create"] = func(args []any) any { return h.srvCreate(argMap(args, 0)) }

	r["srv:cancel-create"] = func(args []any) any {
		h.sv().CancelOp()
		return okReply()
	}

	r["srv:remove"] = func(args []any) any { return h.srvRemove(argStr(args, 0)) }

	r["srv:start"] = func(args []any) any {
		res, err := h.sv().Start(argStr(args, 0))
		if err != nil {
			return errReply(err)
		}
		return res
	}

	r["srv:stop"] = func(args []any) any {
		res, err := h.sv().Stop(argStr(args, 0), false)
		if err != nil {
			return errReply(err)
		}
		return res
	}

	r["srv:restart"] = func(args []any) any {
		res, err := h.sv().Restart(argStr(args, 0))
		if err != nil {
			return errReply(err)
		}
		return res
	}

	r["srv:kill"] = func(args []any) any {
		res, err := h.sv().Kill(argStr(args, 0))
		if err != nil {
			return errReply(err)
		}
		return res
	}

	r["srv:command"] = func(args []any) any {
		o := argMap(args, 0)
		res, err := h.sv().SendLine(s(o, "id"), s(o, "command"))
		if err != nil {
			return errReply(err)
		}
		return res
	}

	r["srv:stats"] = func(args []any) any {
		st, err := h.sv().Stats(argStr(args, 0))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "stats": st}
	}

	r["srv:diag"] = func(args []any) any {
		d, err := h.sv().Diag(argStr(args, 0))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "diag": d}
	}

	r["srv:tps"] = func(args []any) any {
		tps, err := h.sv().RequestTps(argStr(args, 0))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "tps": tps}
	}

	r["srv:proxy"] = func(args []any) any {
		res, err := h.sv().EnsureProxyPlugins(argStr(args, 0))
		if err != nil {
			return errReply(err)
		}
		return res
	}

	r["srv:history"] = func(args []any) any {
		return map[string]any{"ok": true, "lines": h.sv().ConsoleHistory(argStr(args, 0), 65536)}
	}

	r["srv:save-log"] = func(args []any) any { return h.srvSaveLog(argStr(args, 0)) }

	r["srv:files"] = func(args []any) any {
		o := argMap(args, 0)
		dir := s(o, "dir")
		if dir == "" {
			dir = "."
		}
		res, err := h.sv().FilesList(s(o, "id"), dir)
		if err != nil {
			return errReply(err)
		}
		out := map[string]any{"ok": true}
		for k, v := range res {
			out[k] = v
		}
		return out
	}

	r["srv:file-read"] = func(args []any) any {
		o := argMap(args, 0)
		text, err := h.sv().FileRead(s(o, "id"), s(o, "path"))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "text": text}
	}

	r["srv:file-save"] = func(args []any) any {
		o := argMap(args, 0)
		if err := h.sv().FileSave(s(o, "id"), s(o, "path"), s(o, "text")); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["srv:file-delete"] = func(args []any) any {
		o := argMap(args, 0)
		if err := h.sv().FileDelete(s(o, "id"), s(o, "path")); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["srv:open-folder"] = func(args []any) any {
		o := argMap(args, 0)
		dir := s(o, "dir")
		if dir == "" {
			dir = "."
		}
		full, err := h.sv().AssertInside(s(o, "id"), dir)
		if err != nil {
			return errReply(err)
		}
		return h.openPath(full)
	}

	r["srv:props-get"] = func(args []any) any {
		_, kv := h.sv().ReadProps(argStr(args, 0))
		return map[string]any{"ok": true, "props": kv}
	}

	r["srv:props-save"] = func(args []any) any {
		o := argMap(args, 0)
		id := s(o, "id")
		raw, _ := o["patch"].(map[string]any)
		clean := map[string]any{}
		for k, v := range raw {
			if !validPropKey(k) {
				continue
			}
			text := toText(v)
			if len(text) > 500 {
				text = text[:500]
			}
			clean[k] = text
		}
		if err := h.sv().WriteProps(id, clean); err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "restart": h.sv().StatusOf(id) != "offline"}
	}

	r["srv:eula"] = func(args []any) any {
		o := argMap(args, 0)
		id := s(o, "id")
		if h.sv().Get(id) == nil {
			return errReply(errors.New("Server not found."))
		}
		agree := b(o, "agree")
		if err := h.sv().WriteEula(id, agree); err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "eula": agree}
	}

	r["srv:lists"] = func(args []any) any {
		id := argStr(args, 0)
		m := h.sv()
		return map[string]any{
			"ok":            true,
			"ops":           m.ReadJSONList(id, "ops.json"),
			"whitelist":     m.ReadJSONList(id, "whitelist.json"),
			"bannedPlayers": m.ReadJSONList(id, "banned-players.json"),
			"bannedIps":     m.ReadJSONList(id, "banned-ips.json"),
		}
	}

	r["srv:backup-create"] = func(args []any) any {
		id := argStr(args, 0)
		res, err := h.sv().BackupCreate(context.Background(), id, func(line string) {
			h.progress("srv-backup", map[string]any{"phase": "backup", "file": line})
		})
		if err != nil {
			return errReply(err)
		}
		res["ok"] = true
		return res
	}

	r["srv:backup-list"] = func(args []any) any {
		return map[string]any{"ok": true, "backups": h.sv().BackupList(argStr(args, 0))}
	}

	r["srv:backup-restore"] = func(args []any) any {
		o := argMap(args, 0)
		if err := h.sv().BackupRestore(s(o, "id"), s(o, "name")); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["srv:backup-delete"] = func(args []any) any {
		o := argMap(args, 0)
		if err := h.sv().BackupDelete(s(o, "id"), s(o, "name")); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["srv:world-reset"] = func(args []any) any {
		res, err := h.sv().WorldReset(argStr(args, 0))
		if err != nil {
			return errReply(err)
		}
		return res
	}

	r["srv:world-import"] = func(args []any) any {
		o := argMap(args, 0)
		if err := h.sv().WorldImport(s(o, "id"), s(o, "path")); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["srv:world-import-zip"] = func(args []any) any {
		o := argMap(args, 0)
		if err := h.sv().WorldImportZip(s(o, "id"), s(o, "path")); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["srv:world-export"] = func(args []any) any {
		res, err := h.sv().WorldExport(context.Background(), argStr(args, 0))
		if err != nil {
			return errReply(err)
		}
		return res
	}

	r["srv:update"] = func(args []any) any { return h.srvUpdate(args) }
}

/* ------------------------------------------------------------------------- */
/* create / remove / update                                                   */
/* ------------------------------------------------------------------------- */

func randomTag() string {
	buf := make([]byte, 2)
	if _, err := rand.Read(buf); err != nil {
		return "0000"
	}
	return hex.EncodeToString(buf)
}

func (h *Hub) srvCreate(o map[string]any) any {
	m := h.sv()
	ctx, ok := m.BeginOp()
	if !ok {
		return map[string]any{"ok": false, "error": "Another server task is already running."}
	}
	defer m.EndOp()
	if o == nil {
		o = map[string]any{}
	}

	name := strings.TrimSpace(s(o, "name"))
	if name == "" {
		name = "My Server"
	}
	if len(name) > 48 {
		name = name[:48]
	}
	id := srv.Slugify(name) + ".treeclient-" + randomTag()

	prog := func(p map[string]any) { h.progress("srv-create", p) }
	logTo := func(line, kind string) {
		if kind == "" {
			kind = "sys"
		}
		h.progress("srv-create", map[string]any{"phase": "log", "kind": kind, "file": line})
	}

	cleanup := func() {
		_, _ = m.Stop(id, true)
		_, _ = m.Kill(id)
		_ = os.RemoveAll(m.ServerDir(id))
		m.Forget(id)
	}

	hw := m.DetectHardware(false)
	total := int64(0)
	if mem, ok := hw["mem"].(map[string]any); ok {
		total = toInt64(mem["totalMB"])
	}
	rec := srv.RecommendResources(total)

	port := argIntDefault(o, "port", 25565)
	if pf := srv.PortFree(port); !b(pf, "free") {
		reason := s(pf, "reason")
		if reason == "" {
			reason = "in use"
		}
		return map[string]any{"ok": false, "error": "Port " + itoa(int64(port)) + " is busy (" + reason + "). Pick another port."}
	}

	target, err := m.ResolveServerTarget(ctx, map[string]any{
		"version":  s(o, "version"),
		"software": s(o, "software"),
	})
	if err != nil {
		return errReply(err)
	}

	clamp := func(v, def, lo, hi int64) int64 {
		if v == 0 {
			v = def
		}
		if v < lo {
			v = lo
		}
		if v > hi {
			v = hi
		}
		return v
	}
	ramMB := clamp(toInt64(o["ramMB"]), toInt64(rec["ramMB"]), 512, 32768)
	maxPlayers := clamp(toInt64(o["maxPlayers"]), toInt64(rec["maxPlayers"]), 1, 100)
	viewDistance := clamp(toInt64(o["viewDistance"]), toInt64(rec["viewDistance"]), 2, 32)
	simDistance := clamp(toInt64(o["simDistance"]), toInt64(rec["simulationDistance"]), 2, 16)

	explicitOnline := any(nil)
	if has(o, "onlineMode") {
		explicitOnline = o["onlineMode"]
	}
	spawnProtection := int64(16)
	if has(o, "spawnProtection") {
		spawnProtection = toInt64(o["spawnProtection"])
	}

	motd := s(o, "motd")
	if motd == "" {
		motd = name + " — Tree Client"
	}
	if len(motd) > 80 {
		motd = motd[:80]
	}

	meta := map[string]any{
		"id":              id,
		"name":            name,
		"version":         s(target, "version"),
		"software":        s(target, "software"),
		"loaderVersion":   s(o, "loaderVersion"),
		"port":            port,
		"region":          s(o, "region"),
		"ramMB":           ramMB,
		"maxPlayers":      maxPlayers,
		"viewDistance":    viewDistance,
		"simDistance":     simDistance,
		"gamemode":        defaultStr(s(o, "gamemode"), "survival"),
		"difficulty":      defaultStr(s(o, "difficulty"), "normal"),
		"pvp":             !has(o, "pvp") || b(o, "pvp"),
		"onlineMode":      srv.DefaultOnlineMode(explicitOnline, h.accountType()),
		"whitelist":       b(o, "whitelist"),
		"spawnProtection": spawnProtection,
		"allowNether":     !has(o, "allowNether") || b(o, "allowNether"),
		"motd":            motd,
		"eula":            b(o, "eula"),
		"stopOnClose":     !has(o, "stopOnClose") || b(o, "stopOnClose"),
		"javaMajor":       0,
		"javaPath":        "",
		"jar":             "",
		"launch":          nil,
		"created":         time.Now().UnixMilli(),
	}

	if s(meta, "version") == "" {
		return map[string]any{"ok": false, "error": "Pick a Minecraft version."}
	}
	if !b(meta, "eula") {
		return map[string]any{"ok": false, "error": "Accept the Mojang EULA to create the server."}
	}
	if b(target, "fellBack") {
		logTo("Paper has no "+s(target, "version")+" build — Vanilla server instead ("+defaultStr(s(target, "reason"), "fallback")+").", "warn")
	}

	prog(map[string]any{"phase": "server", "current": 0, "total": 0, "file": name, "note": "checking builds"})
	if err := m.PreflightSoftware(ctx, s(meta, "version"), s(meta, "software")); err != nil {
		cleanup()
		return errReply(err)
	}
	m.Save(meta)
	prog(map[string]any{"phase": "server", "current": 0, "total": 0, "file": name, "note": "creating"})

	via := map[string]any(nil)
	if raw, ok := target["via"].(map[string]any); ok {
		via = raw
	}
	if _, err := m.Install(ctx, meta, via, func(p map[string]any) { h.progress("srv-create", p) }); err != nil {
		cleanup()
		if errors.Is(err, srv.ErrCancelled) || ctx.Err() != nil {
			return map[string]any{"ok": false, "cancelled": true, "error": "Cancelled."}
		}
		return map[string]any{"ok": false, "cancelled": false, "error": err.Error()}
	}
	prog(map[string]any{"phase": "done", "current": 1, "total": 1, "file": name, "note": "online-ready"})
	return map[string]any{"ok": true, "server": m.Get(id)}
}

func (h *Hub) srvRemove(id string) any {
	m := h.sv()
	_, _ = m.Stop(id, false)
	_, _ = m.Kill(id)
	dir := m.ServerDir(id)
	staged := filepath.Join(m.TrashDir(), id+"-"+time.Now().Format("20060102150405"))
	if err := os.MkdirAll(m.TrashDir(), 0o755); err != nil {
		_ = os.RemoveAll(dir)
		return okReply()
	}
	if err := os.Rename(dir, staged); err != nil {
		_ = os.RemoveAll(dir)
		return okReply()
	}
	go func() { _ = os.RemoveAll(staged) }()
	m.Forget(id)
	return okReply()
}

func (h *Hub) srvUpdate(args []any) any {
	first := arg(args, 0)
	o := map[string]any{}
	if m, ok := first.(map[string]any); ok {
		o = m
	} else {
		o = map[string]any{"id": argStr(args, 0), "patch": argMap(args, 1)}
	}
	id := s(o, "id")
	m := h.sv()
	meta := m.Get(id)
	if meta == nil {
		return errReply(errors.New("Server not found."))
	}
	patch, _ := o["patch"].(map[string]any)
	if patch == nil {
		patch = map[string]any{}
	}
	if v, ok := patch["name"]; ok {
		n := strings.TrimSpace(toText(v))
		if len(n) > 48 {
			n = n[:48]
		}
		if n == "" {
			return errReply(errors.New("Name cannot be empty."))
		}
		meta["name"] = n
	}
	if v, ok := patch["stopOnClose"]; ok {
		meta["stopOnClose"] = truthy(v)
	}
	if v, ok := patch["lanBroadcast"]; ok {
		on := truthy(v)
		meta["lanBroadcast"] = on
		if on && m.StatusOf(id) == "online" {
			m.LanBroadcastStart(id)
		}
		if !on {
			m.LanBroadcastStop(id)
		}
	}
	needRestart := false
	if v, ok := patch["port"]; ok {
		np := int(toInt64(v))
		if np < 1024 || np > 65535 {
			return errReply(errors.New("Port must be 1024-65535."))
		}
		if np != int(toInt64(meta["port"])) {
			if pf := srv.PortFree(np); !b(pf, "free") {
				reason := s(pf, "reason")
				if reason == "" {
					reason = "in use"
				}
				return errReply(errors.New("Port " + itoa(int64(np)) + " is busy (" + reason + ")."))
			}
			meta["port"] = np
			_ = m.WriteProps(id, map[string]any{
				"server-port": itoa(int64(np)),
				"query.port":  itoa(int64(np)),
			})
			needRestart = true
		}
	}
	m.Save(meta)
	return map[string]any{"ok": true, "server": meta, "restart": needRestart && m.StatusOf(id) != "offline"}
}

func (h *Hub) srvSaveLog(id string) any {
	if h.app == nil {
		return map[string]any{"ok": false, "error": "No window."}
	}
	lines := h.sv().ConsoleHistory(id, 262144)
	d := h.app.Dialog.SaveFile()
	d.SetOptions(&application.SaveFileDialogOptions{
		Title:    "Save server log",
		Filename: "server-" + id + ".log",
		Filters: []application.FileFilter{
			{DisplayName: "Log", Pattern: "*.log"},
			{DisplayName: "Text", Pattern: "*.txt"},
		},
	})
	if h.win != nil {
		d.AttachToWindow(h.win)
	}
	target, err := d.PromptForSingleSelection()
	if err != nil || target == "" {
		return map[string]any{"ok": false, "cancelled": true}
	}
	buf := make([]string, 0, len(lines))
	for _, ln := range lines {
		buf = append(buf, ln.Line)
	}
	if err := os.WriteFile(target, []byte(strings.Join(buf, "\n")), 0o644); err != nil {
		return errReply(err)
	}
	_ = revealInExplorer(target)
	return okReply()
}

/* ------------------------------------------------------------------------- */
/* helpers                                                                    */
/* ------------------------------------------------------------------------- */

func argIntDefault(m map[string]any, key string, def int) int {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	n := int(toInt64(v))
	if n == 0 {
		return def
	}
	return n
}

func defaultStr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		return t == "true" || t == "1"
	case nil:
		return false
	}
	return false
}

func validPropKey(k string) bool {
	if k == "" {
		return false
	}
	for _, r := range k {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

// addDiscordRoutes keeps the settings toggle honest: the preference persists,
// the presence itself is not implemented in this build.
func (h *Hub) addDiscordRoutes() {
	r := h.routes
	status := func() map[string]any {
		cfg := h.loadConfig()
		return map[string]any{
			"enabled":     BoolDefaultMap(cfg, "discordEnabled", true),
			"hasClientId": false,
			"connected":   false,
			"lib":         false,
		}
	}
	r["discord:status"] = func(args []any) any { return status() }
	r["discord:save"] = func(args []any) any {
		o := argMap(args, 0)
		cfg := h.loadConfig()
		cfg["discordEnabled"] = b(o, "enabled")
		delete(cfg, "discordClientId")
		_ = h.saveConfig(cfg)
		return map[string]any{"ok": true, "status": status()}
	}
}

// BoolDefaultMap is the config-file twin of srv.BoolDefault.
func BoolDefaultMap(m map[string]any, key string, def bool) bool {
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
