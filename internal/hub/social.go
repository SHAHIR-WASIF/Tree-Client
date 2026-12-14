package hub

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"time"

	"treeclient/internal/nostr"
	"treeclient/internal/social"
)

// socialUuid is the account the Tree House acts for: the signed-in session.
func (h *Hub) socialUuid() string {
	acc := h.currentAccount()
	if acc == nil {
		return ""
	}
	return s(acc, "uuid")
}

func (h *Hub) addSocialRoutes() {
	r := h.routes

	// social:me is the handshake the chat page runs on open: it proves the
	// identity, brings the relay subscription up and reports the badge count.
	r["social:me"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		id := h.chatIdentity(uuid)
		if id == nil || s(id, "uid") == "" || s(id, "nsec") == "" {
			return map[string]any{"ok": false, "error": "No chat identity."}
		}
		h.soc.SetAccount(uuid)
		online := true
		relayError := ""
		hexKey := ""
		username := s(id, "username")
		if acc := h.currentAccount(); acc != nil {
			if name := s(acc, "username"); name != "" {
				username = name
			} else if name := s(acc, "name"); name != "" {
				username = name
			}
		}
		if res, err := h.soc.EnsureOnline(s(id, "nsec"), username); err != nil {
			online = false
			relayError = err.Error()
		} else if res != nil {
			hexKey, _ = res["hex"].(string)
		}
		go func() { _ = h.soc.RefreshHandle(uuid) }()
		return map[string]any{
			"ok":         true,
			"uid":        s(id, "uid"),
			"username":   username,
			"hex":        hexKey,
			"online":     online,
			"relayError": relayError,
			"unread":     h.soc.TotalUnread(uuid),
		}
	}

	r["social:friends"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		return map[string]any{
			"ok":      true,
			"friends": h.soc.ListFriends(uuid),
			"unread":  h.soc.TotalUnread(uuid),
			"relays":  h.soc.RelayStatus(),
		}
	}

	r["social:add"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		f, err := h.soc.AddFriend(uuid, s(argMap(args, 0), "npub"))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "friend": f}
	}

	r["social:remove"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		res := h.soc.RemoveFriend(uuid, s(argMap(args, 0), "npub"))
		return map[string]any{"ok": true, "removed": res["removed"]}
	}

	r["social:groups"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		return map[string]any{"ok": true, "groups": h.soc.ListGroups(uuid)}
	}

	r["social:groupCreate"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		group, err := h.soc.CreateGroup(uuid, s(o, "name"), argStrings(o, "members"))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "group": group}
	}

	r["social:policy"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		out := map[string]any{"ok": true}
		for k, v := range h.soc.DMPolicy(uuid) {
			out[k] = v
		}
		return out
	}

	r["social:policySet"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		out := map[string]any{"ok": true}
		for k, v := range h.soc.SetDMPolicy(uuid, s(argMap(args, 0), "policy")) {
			out[k] = v
		}
		return out
	}

	r["social:block"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		res, err := h.soc.Block(uuid, s(argMap(args, 0), "npub"))
		if err != nil {
			return errReply(err)
		}
		res["ok"] = true
		return res
	}

	r["social:unblock"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		h.soc.Unblock(uuid, s(argMap(args, 0), "hex"))
		return map[string]any{"ok": true}
	}

	r["social:archive"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		res, err := h.soc.SetArchived(uuid, s(o, "peer"), truthy(o["on"]))
		if err != nil {
			return errReply(err)
		}
		res["ok"] = true
		return res
	}

	r["social:typing"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		return h.soc.SendTyping(uuid, s(argMap(args, 0), "peer"))
	}

	/* ---------------------------- file transfer ---------------------------- */

	r["social:filePick"] = func(args []any) any {
		if h.app == nil {
			return map[string]any{"ok": false, "error": "No window."}
		}
		d := h.app.Dialog.OpenFile()
		d.SetTitle("Send a file")
		d.SetButtonText("Send this file")
		d.CanChooseFiles(true)
		d.CanChooseDirectories(false)
		if h.win != nil {
			d.AttachToWindow(h.win)
		}
		path, err := d.PromptForSingleSelection()
		if err != nil || path == "" {
			return map[string]any{"ok": false, "cancelled": true}
		}
		tf := h.soc.Transfer()
		info, err := tf.DescribeOutgoing(path)
		if err != nil {
			return errReply(err)
		}
		hash, err := social.HashFile(info.Path)
		if err != nil {
			return errReply(err)
		}
		info.Hash = hash
		info.ID = nostr.RandHex(8)
		h.rememberOutFile(info)
		return map[string]any{"ok": true, "info": info}
	}

	r["social:fileInfo"] = func(args []any) any {
		info := h.outFile(s(argMap(args, 0), "id"))
		if info == nil {
			return map[string]any{"ok": false, "error": "Unknown transfer."}
		}
		return map[string]any{"ok": true, "info": info}
	}

	r["social:fileChunk"] = func(args []any) any {
		o := argMap(args, 0)
		info := h.outFile(s(o, "id"))
		if info == nil {
			return map[string]any{"ok": false, "error": "Unknown transfer."}
		}
		offset := int64(argIntDefault(o, "offset", 0))
		length := int64(argIntDefault(o, "length", social.ChunkBytes))
		chunk, err := h.soc.Transfer().ReadChunk(info, offset, length)
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "chunk": chunk}
	}

	r["social:fileOffer"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		info := h.outFile(s(o, "id"))
		if info == nil {
			return map[string]any{"ok": false, "error": "Unknown transfer."}
		}
		res, err := h.soc.SendFileInfo(uuid, s(o, "peer"), info)
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "await": res}
	}

	r["social:fileState"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		if err := h.soc.SendFileState(uuid, s(o, "peer"), s(o, "id"), s(o, "state"), s(o, "reason")); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["social:fileSignal"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		var candidate any
		if v, ok := o["candidate"]; ok {
			candidate = v
		}
		if err := h.soc.SendFileSignal(uuid, s(o, "peer"), s(o, "id"), s(o, "kind"), s(o, "sdp"), candidate); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["social:fileSendInline"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		info := h.outFile(s(o, "id"))
		if info == nil {
			return map[string]any{"ok": false, "error": "Unknown transfer."}
		}
		chunk, err := h.soc.Transfer().ReadChunk(info, 0, social.InlineMaxBytes+1)
		if err != nil {
			return errReply(err)
		}
		if chunk.Done && chunk.Base64 == "" {
			return map[string]any{"ok": false, "error": "Empty file."}
		}
		if err := h.soc.SendFileInline(uuid, s(o, "peer"), info, chunk.Base64); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["social:fileBegin"] = func(args []any) any {
		o := argMap(args, 0)
		info := &social.OutInfo{
			ID:   s(o, "id"),
			Name: s(o, "name"),
			Size: int64(argIntDefault(o, "size", 0)),
			Hash: s(o, "hash"),
			Mime: s(o, "mime"),
			From: s(o, "from"),
		}
		st, err := h.soc.Transfer().BeginIncoming(info)
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "state": st}
	}

	r["social:fileAppend"] = func(args []any) any {
		o := argMap(args, 0)
		st, err := h.soc.Transfer().AppendChunk(s(o, "id"), s(o, "b64"))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "state": st}
	}

	r["social:fileFinalize"] = func(args []any) any {
		id := s(argMap(args, 0), "id")
		saved, err := h.soc.Transfer().Finalize(id)
		if err != nil {
			return errReply(err)
		}
		h.forgetOutFile(id)
		return map[string]any{"ok": true, "saved": saved}
	}

	r["social:fileDrop"] = func(args []any) any {
		h.soc.Transfer().RemovePart(s(argMap(args, 0), "id"))
		return okReply()
	}

	r["social:fileOpen"] = func(args []any) any {
		p := s(argMap(args, 0), "path")
		if !h.soc.Transfer().InsideInbox(p) {
			return map[string]any{"ok": false, "error": "That file is not in the Tree House folder."}
		}
		res := h.openPath(p)
		if ok, _ := res["ok"].(bool); !ok {
			return res
		}
		return okReply()
	}

	r["social:fileShow"] = func(args []any) any {
		p := s(argMap(args, 0), "path")
		if !h.soc.Transfer().InsideInbox(p) {
			return map[string]any{"ok": false}
		}
		_ = revealInExplorer(p)
		return okReply()
	}

	r["social:fileOpenInbox"] = func(args []any) any {
		dir := h.soc.Transfer().InboxDir()
		_ = os.MkdirAll(dir, 0o755)
		res := h.openPath(dir)
		if ok, _ := res["ok"].(bool); !ok {
			return res
		}
		return map[string]any{"ok": true, "dir": dir}
	}

	// Preview images straight from the inbox: the renderer passes a name, we
	// resolve inside the folder, and cap the read so a huge video never gets
	// base64'd into memory.
	r["social:fileStat"] = func(args []any) any {
		o := argMap(args, 0)
		path, size, mime, ok := h.soc.Transfer().StatPath(s(o, "name"))
		if !ok {
			return map[string]any{"ok": false}
		}
		out := map[string]any{
			"ok":   true,
			"file": map[string]any{"name": filepath.Base(path), "size": size, "mime": mime},
		}
		const previewMax = 6 * 1024 * 1024
		if truthy(o["wantData"]) && size > 0 && size <= previewMax && previewableMime(mime) {
			if raw, err := os.ReadFile(path); err == nil {
				out["dataUrl"] = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw)
			}
		}
		return out
	}

	/* ------------------------------- handles ------------------------------- */

	r["social:handleGet"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		return h.soc.GetHandle(uuid)
	}

	r["social:handleClaim"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		handle, err := h.soc.ClaimHandle(uuid, s(argMap(args, 0), "name"))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "handle": handle}
	}

	r["social:handleLookup"] = func(args []any) any {
		found, err := h.soc.LookupHandle(s(argMap(args, 0), "name"))
		if err != nil {
			// an unanswered check is never reported as "available"
			return map[string]any{"ok": false, "checked": false, "error": err.Error()}
		}
		return map[string]any{"ok": true, "checked": true, "found": found}
	}

	/* -------------------------------- chat --------------------------------- */

	r["social:history"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		msgs, err := h.soc.History(uuid, s(o, "peer"), argIntDefault(o, "limit", 100))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "messages": msgs}
	}

	r["social:send"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		msg, err := h.soc.SendTo(uuid, s(o, "peer"), s(o, "text"))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "message": msg}
	}

	r["social:react"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		res, err := h.soc.SendReaction(uuid, s(o, "peer"), s(o, "msgId"), s(o, "emoji"))
		if err != nil {
			return errReply(err)
		}
		return res
	}

	r["social:clear"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		cleared, err := h.soc.ClearChat(uuid, s(argMap(args, 0), "peer"))
		if err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "unread": h.soc.TotalUnread(uuid), "cleared": cleared}
	}

	r["social:delete"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		if err := h.soc.SendDelete(uuid, s(o, "peer"), s(o, "msgId"), truthy(o["everyone"])); err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "unread": h.soc.TotalUnread(uuid)}
	}

	r["social:read"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		h.soc.MarkRead(uuid, s(argMap(args, 0), "peer"))
		return map[string]any{"ok": true, "unread": h.soc.TotalUnread(uuid)}
	}

	r["social:status"] = func(args []any) any {
		uuid := h.socialUuid()
		if uuid == "" {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		return map[string]any{
			"ok": true, "relays": h.soc.RelayStatus(), "unread": h.soc.TotalUnread(uuid),
		}
	}

	r["social:bg-get"] = func(args []any) any {
		return map[string]any{"ok": true, "on": h.hideOnClose()}
	}

	r["social:bg-set"] = func(args []any) any {
		on := truthy(argMap(args, 0)["on"])
		cfg := h.loadConfig()
		if cfg == nil {
			cfg = map[string]any{}
		}
		cfg["background"] = on
		if err := h.saveConfig(cfg); err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "on": on}
	}

	r["social:autostart-get"] = func(args []any) any {
		return map[string]any{"ok": true, "on": autostartOn()}
	}

	r["social:autostart-set"] = func(args []any) any {
		on := truthy(argMap(args, 0)["on"])
		if err := setAutostart(on); err != nil {
			return errReply(err)
		}
		return map[string]any{"ok": true, "on": on}
	}
}

/* -------------------------------- helpers -------------------------------- */

// bootSocial warms the chat identity so DMs arrive (and offline catch-up runs)
// before the Tree House tab is ever opened, then keeps the presence dot fresh.
// It never throws and never blocks boot.
func (h *Hub) bootSocial() {
	defer func() { _ = recover() }()
	time.Sleep(2500 * time.Millisecond)
	uuid := h.socialUuid()
	if uuid == "" {
		return
	}
	id := h.chatIdentity(uuid)
	if id == nil || s(id, "nsec") == "" {
		return
	}
	h.soc.SetAccount(uuid)
	username := s(id, "username")
	if acc := h.currentAccount(); acc != nil {
		if name := s(acc, "username"); name != "" {
			username = name
		}
	}
	if _, err := h.soc.Warmup(s(id, "nsec"), username); err != nil {
		return
	}
	h.soc.PublishPresence(uuid, s(id, "nsec"), true)

	h.presenceOnce.Do(func() {
		go func() {
			t := time.NewTicker(60 * time.Second)
			for range t.C {
				u := h.socialUuid()
				if u == "" {
					continue
				}
				ident := h.chatIdentity(u)
				if ident == nil || s(ident, "nsec") == "" {
					continue
				}
				h.soc.PublishPresence(u, s(ident, "nsec"), true)
			}
		}()
	})
}

func previewableMime(mime string) bool {
	for _, p := range []string{"image/", "video/", "audio/", "text/"} {
		if strings.HasPrefix(mime, p) {
			return true
		}
	}
	return false
}

func argStrings(m map[string]any, key string) []string {
	out := []string{}
	if m == nil {
		return out
	}
	raw, ok := m[key]
	if !ok {
		return out
	}
	switch t := raw.(type) {
	case []any:
		for _, v := range t {
			if str, ok := v.(string); ok {
				out = append(out, str)
			}
		}
	case []string:
		out = append(out, t...)
	case string:
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

func (h *Hub) rememberOutFile(info *social.OutInfo) {
	if info == nil || info.ID == "" {
		return
	}
	h.outMu.Lock()
	if h.outFiles == nil {
		h.outFiles = map[string]*social.OutInfo{}
	}
	h.outFiles[info.ID] = info
	h.outMu.Unlock()
}

func (h *Hub) outFile(id string) *social.OutInfo {
	h.outMu.Lock()
	defer h.outMu.Unlock()
	return h.outFiles[id]
}

func (h *Hub) forgetOutFile(id string) {
	h.outMu.Lock()
	delete(h.outFiles, id)
	h.outMu.Unlock()
}
