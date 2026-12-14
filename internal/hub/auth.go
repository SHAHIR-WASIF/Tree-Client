package hub

import (
	"crypto/md5"
	"encoding/hex"
	"os"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"treeclient/internal/nostr"
	"treeclient/internal/theme"
)

// maxAccounts caps the remembered-account list, same as auth.js.
const maxAccounts = 10

func (h *Hub) addAuthRoutes() {
	r := h.routes

	r["auth:session"] = func(args []any) any { return h.authSession() }
	r["auth:offline"] = func(args []any) any { return h.authOffline(argStr(args, 0)) }
	r["auth:accounts"] = func(args []any) any { return h.loadAccounts() }
	r["auth:switchAccount"] = func(args []any) any { return h.switchAccount(argStr(args, 0)) }
	r["auth:removeAccount"] = func(args []any) any { return h.removeAccount(argStr(args, 0)) }
	r["auth:signOut"] = func(args []any) any { return h.signOut() }
	r["auth:config"] = func(args []any) any { return h.loadConfig() }
	r["auth:configSave"] = func(args []any) any { return h.configSave(argMap(args, 0)) }

	// Microsoft and Ely.by sign-in open provider web pages and run their own
	// token exchanges; they land in a later phase. The renderer shows the error
	// string it gets back, so the sign-in button reports the gap instead of
	// hanging on a promise nobody resolves.
	notReady := func(feature string) func([]any) any {
		return func(args []any) any {
			return map[string]any{"error": feature + " sign-in is not available in this build yet."}
		}
	}
	r["auth:msStart"] = notReady("Microsoft")
	r["auth:msRefresh"] = notReady("Microsoft")
	r["auth:msCancel"] = func(args []any) any { return map[string]any{"ok": true} }
	r["auth:msStatus"] = func(args []any) any { return map[string]any{"text": "", "active": false} }
	r["auth:elybyPassword"] = notReady("Ely.by")
	r["auth:elybyStart"] = notReady("Ely.by")
	r["auth:elybyStatus"] = func(args []any) any { return map[string]any{"state": "idle"} }
	r["auth:elybyCancel"] = func(args []any) any { return map[string]any{"ok": true} }
}

/* ------------------------------- session files ------------------------------ */

// loadSession reads session.json as a map so fields this build does not know
// about (skin, expiresAt, refreshToken) survive a read/write round-trip.
func (h *Hub) loadSession() map[string]any {
	var m map[string]any
	if !readJSON(h.sessionFile(), &m) || m == nil {
		return nil
	}
	return m
}

func (h *Hub) saveSession(session map[string]any) error {
	return writeJSON(h.sessionFile(), session)
}

func (h *Hub) authSession() any {
	if sess := h.loadSession(); sess != nil {
		return sess
	}
	return nil
}

func (h *Hub) loadAccounts() []map[string]any {
	var list []map[string]any
	if !readJSON(h.accountsFile(), &list) {
		// A file holding a single object instead of an array is still readable.
		var one map[string]any
		if readJSON(h.accountsFile(), &one) && one != nil {
			return []map[string]any{one}
		}
	}
	if list == nil {
		return []map[string]any{}
	}
	return list
}

func (h *Hub) saveAccounts(list []map[string]any) error {
	if list == nil {
		list = []map[string]any{}
	}
	return writeJSON(h.accountsFile(), list)
}

// upsertAccount dedupes by uuid, keeps the most recent first, preserves the
// chat identity fields when the entry already had them, and trims to ten.
func (h *Hub) upsertAccount(session map[string]any) []map[string]any {
	uuid := s(session, "uuid")
	if uuid == "" {
		return h.loadAccounts()
	}
	list := h.loadAccounts()

	uid, nsec := "", ""
	for _, acc := range list {
		if s(acc, "uuid") != uuid {
			continue
		}
		uid = s(acc, "uid")
		nsec = s(acc, "nsec")
		break
	}

	username := s(session, "username")
	if username == "" {
		username = s(session, "name")
	}
	if username == "" {
		username = "Player"
	}
	accessToken := s(session, "accessToken")
	if accessToken == "" {
		accessToken = "0"
	}
	typ := s(session, "type")
	if typ == "" {
		typ = "offline"
	}

	entry := map[string]any{
		"type":        typ,
		"username":    username,
		"uuid":        uuid,
		"accessToken": accessToken,
		"clientToken": s(session, "clientToken"),
		"userType":    s(session, "userType"),
		"uid":         uid,
		"nsec":        nsec,
		"createdAt":   nowMillis(),
	}

	out := make([]map[string]any, 0, len(list)+1)
	out = append(out, entry)
	for _, acc := range list {
		if s(acc, "uuid") == uuid {
			continue
		}
		out = append(out, acc)
	}
	if len(out) > maxAccounts {
		out = out[:maxAccounts]
	}
	_ = h.saveAccounts(out)
	return out
}

// chatIdentity guarantees an account has a Nostr keypair and returns it,
// including the secret: this never crosses the IPC seam, only npub does.
// The npub is the UID a player shares; the nsec never leaves the process.
func (h *Hub) chatIdentity(uuid string) map[string]any {
	uuid = strings.TrimSpace(uuid)
	if uuid == "" {
		return nil
	}
	list := h.loadAccounts()
	for i := range list {
		if s(list[i], "uuid") != uuid {
			continue
		}
		uid, nsec := s(list[i], "uid"), s(list[i], "nsec")
		if uid != "" && nsec != "" {
			return map[string]any{
				"uid": uid, "nsec": nsec, "username": s(list[i], "username"),
			}
		}
		// Mint once and persist: a reinstall keeps the same UID, so friends do
		// not have to be re-added.
		sk, err := nostr.GenerateSecretKey()
		if err != nil {
			return nil
		}
		hexKey, err := nostr.PublicKeyHex(sk)
		if err != nil {
			return nil
		}
		uid = nostr.NpubEncode(hexKey)
		nsec = nostr.NsecEncode(sk)
		if uid == "" || nsec == "" {
			return nil
		}
		list[i]["uid"] = uid
		list[i]["nsec"] = nsec
		_ = h.saveAccounts(list)
		return map[string]any{
			"uid": uid, "nsec": nsec, "username": s(list[i], "username"),
		}
	}
	return nil
}

// offlineUUID is auth.js: md5(lowercased username) laid out 8-4-4-4-12.
func offlineUUID(username string) string {
	sum := md5.Sum([]byte(strings.ToLower(username)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func (h *Hub) authOffline(rawUsername string) map[string]any {
	username := strings.TrimSpace(rawUsername)
	if username == "" {
		username = "Player"
	}
	session := map[string]any{
		"type":        "offline",
		"username":    username,
		"uuid":        offlineUUID(username),
		"accessToken": "0",
		"userType":    "mojang",
		"createdAt":   nowMillis(),
	}
	_ = h.saveSession(session)
	h.upsertAccount(session)
	return session
}

func (h *Hub) switchAccount(uuid string) map[string]any {
	for _, acc := range h.loadAccounts() {
		if s(acc, "uuid") != uuid {
			continue
		}
		session := map[string]any{}
		for k, v := range acc {
			session[k] = v
		}
		session["createdAt"] = nowMillis()
		_ = h.saveSession(session)
		h.upsertAccount(session)
		return session
	}
	return map[string]any{"error": "Account not found."}
}

func (h *Hub) removeAccount(uuid string) map[string]any {
	list := make([]map[string]any, 0, len(h.loadAccounts()))
	for _, acc := range h.loadAccounts() {
		if s(acc, "uuid") == uuid {
			continue
		}
		list = append(list, acc)
	}
	_ = h.saveAccounts(list)
	if cur := h.loadSession(); cur != nil && s(cur, "uuid") == uuid {
		_ = os.Remove(h.sessionFile())
	}
	return map[string]any{"ok": true, "accounts": list}
}

func (h *Hub) signOut() map[string]any {
	_ = os.Remove(h.sessionFile())
	return map[string]any{"ok": true}
}

/* ---------------------------------- config ---------------------------------- */

// configSave merges the renderer's object over the stored config. Electron wrote
// the object wholesale; merging keeps keys the page did not send (dataRoot,
// pendingDataRootDelete) from being silently dropped.
func (h *Hub) configSave(cfg map[string]any) map[string]any {
	cur := h.loadConfig()
	for k, v := range cfg {
		cur[k] = v
	}
	if err := h.saveConfig(cur); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	if cfg != nil {
		if _, ok := cfg["themeColor"]; ok && h.win != nil {
			r, g, b := theme.RGB(theme.CanvasColor(s(cur, "themeColor")))
			h.win.SetBackgroundColour(application.NewRGBA(r, g, b, 255))
		}
	}
	return map[string]any{"ok": true}
}

// nowMillis mirrors Date.now().
func nowMillis() int64 { return time.Now().UnixMilli() }
