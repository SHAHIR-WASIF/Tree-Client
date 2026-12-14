package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"treeclient/internal/inst"
	"treeclient/internal/modrinth"
	"treeclient/internal/skin"
)

// currentAccount is the signed-in account the skin page acts on: the session
// row when it names a uuid, else the first stored account.
func (h *Hub) currentAccount() map[string]any {
	sess := h.loadSession()
	if sess != nil && (s(sess, "uuid") != "" || s(sess, "username") != "") {
		return sess
	}
	if list := h.loadAccounts(); len(list) > 0 {
		return list[0]
	}
	return nil
}

// accountByUUID finds a stored account, falling back to the session row.
func (h *Hub) accountByUUID(uuid string) map[string]any {
	uuid = strings.TrimSpace(uuid)
	for _, a := range h.loadAccounts() {
		if s(a, "uuid") == uuid {
			return a
		}
	}
	if sess := h.loadSession(); sess != nil && s(sess, "uuid") == uuid {
		return sess
	}
	return nil
}

func (h *Hub) addSkinRoutes() {
	r := h.routes

	// skin:account feeds the account dropdown's head chip: stored upload first,
	// then the live account skin.
	r["skin:account"] = func(args []any) any {
		acc := h.accountByUUID(argStr(args, 0))
		if acc == nil {
			return map[string]any{"ok": false, "error": "Account not found."}
		}
		root := h.store.Root()
		if custom := skin.CurrentCustom(root, acc); custom != nil {
			return map[string]any{"ok": true, "dataUrl": custom.DataURL, "model": custom.Model, "source": ""}
		}
		if live := skin.AccountSkin(acc); live != nil && live.DataURL != "" {
			return map[string]any{"ok": true, "dataUrl": live.DataURL, "model": live.Model, "source": live.Source}
		}
		return map[string]any{"ok": false, "error": "No skin found."}
	}

	r["skin:current"] = func(args []any) any {
		acc := h.currentAccount()
		if acc == nil {
			return map[string]any{"hasCustom": false}
		}
		root := h.store.Root()
		out := map[string]any{}
		if custom := skin.CurrentCustom(root, acc); custom != nil {
			out["hasCustom"] = true
			out["dataUrl"] = custom.DataURL
			out["model"] = custom.Model
			out["source"] = "Your upload"
		} else if live := skin.AccountSkin(acc); live != nil && live.DataURL != "" {
			out["hasCustom"] = false
			out["dataUrl"] = live.DataURL
			out["model"] = live.Model
			out["source"] = live.Source
		} else {
			return map[string]any{"hasCustom": false}
		}
		if cape := skin.CurrentCape(root, acc); cape != "" {
			out["cape"] = cape
			out["capeSource"] = "upload"
		} else if ac := skin.AccountCape(acc); ac != nil && ac.DataURL != "" {
			out["cape"] = ac.DataURL
			out["capeSource"] = ac.Source
		}
		return out
	}

	r["skin:upload"] = func(args []any) any {
		acc := h.currentAccount()
		if acc == nil {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		o := argMap(args, 0)
		buf, err := skin.DecodeDataURL(s(o, "dataUrl"))
		if err != nil {
			return errReply(err)
		}
		if _, err := skin.SaveCustom(h.store.Root(), acc, buf, defaultStr(s(o, "model"), "classic")); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["skin:model"] = func(args []any) any {
		acc := h.currentAccount()
		if acc == nil {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		if err := skin.SetModel(h.store.Root(), acc, argStr(args, 0)); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["skin:uploadCape"] = func(args []any) any {
		acc := h.currentAccount()
		if acc == nil {
			return map[string]any{"ok": false, "error": "Sign in first."}
		}
		buf, err := skin.DecodeDataURL(s(argMap(args, 0), "dataUrl"))
		if err != nil {
			return errReply(err)
		}
		if _, err := skin.SaveCape(h.store.Root(), acc, buf); err != nil {
			return errReply(err)
		}
		return okReply()
	}

	r["skin:removeCape"] = func(args []any) any {
		removed := skin.RemoveCape(h.store.Root(), h.currentAccount())
		return map[string]any{"ok": true, "removed": removed}
	}

	r["skin:sync"] = func(args []any) any {
		if err := h.syncSkin(argStr(args, 0)); err != nil {
			return map[string]any{"ok": false, "skipped": true}
		}
		return okReply()
	}

	r["skin:apply"] = func(args []any) any { return h.skinApply(argMap(args, 0)) }
}

var moddedLoaders = map[string]bool{
	"fabric": true, "forge": true, "neoforge": true, "quilt": true,
}

const customSkinLoaderConfig = `{
  "enable": true,
  "loadlist": [
    {
      "name": "LocalSkin",
      "type": "Legacy",
      "root": "LocalSkin/"
    },
    {
      "name": "Mojang",
      "type": "MojangAPI"
    }
  ]
}`

// skinBytes is the PNG the instance should show: the stored upload, else the
// account's live skin.
func (h *Hub) skinBytes(acc map[string]any) []byte {
	root := h.store.Root()
	if custom := skin.CurrentCustom(root, acc); custom != nil {
		if buf, err := skin.DecodeDataURL(custom.DataURL); err == nil {
			return buf
		}
	}
	if live := skin.AccountSkin(acc); live != nil && live.DataURL != "" {
		if buf, err := skin.DecodeDataURL(live.DataURL); err == nil {
			return buf
		}
	}
	return nil
}

// capeBytes prefers the cape upload, then the account's own cape.
func (h *Hub) capeBytes(acc map[string]any) []byte {
	root := h.store.Root()
	if raw := skin.CurrentCape(root, acc); raw != "" {
		if buf, err := skin.DecodeDataURL(raw); err == nil {
			return buf
		}
	}
	if ac := skin.AccountCape(acc); ac != nil && ac.DataURL != "" {
		if buf, err := skin.DecodeDataURL(ac.DataURL); err == nil {
			return buf
		}
	}
	return nil
}

// writeLocalSkin drops the PNG into CustomSkinLoader/LocalSkin/<kind>/ and
// removes stale files for other usernames so only the current one shows.
func writeLocalSkin(mcRoot, kind, username string, buf []byte) error {
	dir := filepath.Join(mcRoot, "CustomSkinLoader", "LocalSkin", kind)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := username + ".png"
	if err := os.WriteFile(filepath.Join(dir, name), buf, 0o644); err != nil {
		return err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".png") {
			continue
		}
		if e.Name() != name {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return nil
}

// syncSkin is the launch-time refresh: it only touches instances whose loader
// is modded AND that already have CustomSkinLoader installed.
func (h *Hub) syncSkin(instanceID string) error {
	meta := h.store.ReadMeta(instanceID)
	if meta == nil {
		return errors.New("no instance")
	}
	if !moddedLoaders[strings.ToLower(s(meta, "loader"))] {
		return errors.New("not modded")
	}
	acc := h.currentAccount()
	if acc == nil {
		return errors.New("no account")
	}
	username := s(acc, "username")
	if username == "" {
		username = s(acc, "name")
	}
	if username == "" {
		return errors.New("no username")
	}
	mcRoot := h.store.MinecraftDir(instanceID)
	if st, err := os.Stat(filepath.Join(mcRoot, "mods")); err != nil || !st.IsDir() {
		return errors.New("no mods folder")
	}
	if !hasCustomSkinLoader(filepath.Join(mcRoot, "mods")) {
		return errors.New("loader absent")
	}
	buf := h.skinBytes(acc)
	if len(buf) == 0 {
		return errors.New("no skin")
	}
	if err := writeLocalSkin(mcRoot, "skins", username, buf); err != nil {
		return err
	}
	if cape := h.capeBytes(acc); len(cape) > 0 {
		_ = writeLocalSkin(mcRoot, "capes", username, cape)
	}
	return nil
}

var cslRe = regexp.MustCompile(`(?i)customskinloader`)

func hasCustomSkinLoader(modsDir string) bool {
	ents, err := os.ReadDir(modsDir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if !e.IsDir() && cslRe.MatchString(e.Name()) {
			return true
		}
	}
	return false
}

// skinApply installs CustomSkinLoader into the instance (idempotent), drops the
// skin and cape into LocalSkin, and writes the loader config when absent.
func (h *Hub) skinApply(o map[string]any) any {
	id := s(o, "instanceId")
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	loader := strings.ToLower(s(meta, "loader"))
	if loader == "" {
		loader = "vanilla"
	}
	if !moddedLoaders[loader] {
		return map[string]any{"ok": false, "error": "Skin apply needs a modded instance (Fabric, Forge, NeoForge or Quilt)."}
	}
	acc := h.currentAccount()
	username := s(acc, "username")
	if username == "" {
		username = s(acc, "name")
	}
	if username == "" {
		return map[string]any{"ok": false, "error": "Sign in first."}
	}
	buf := h.skinBytes(acc)
	if len(buf) == 0 {
		return map[string]any{"ok": false, "error": "No skin found — upload one on the Player page."}
	}

	base := s(meta, "baseVersion")
	if base == "" {
		base = s(meta, "version")
	}
	mcRoot := h.store.MinecraftDir(id)
	destDir := h.store.ContentDir(id, "mods")

	summary, err := modrinth.InstallProject(context.Background(),
		modrinth.Project{ID: "customskinloader", Slug: "customskinloader", Title: "CustomSkinLoader"},
		modrinth.Options{Type: "mod", DestDir: destDir, GameVersion: base, Loader: loader},
	)
	if err != nil {
		return errReply(err)
	}
	for _, f := range summary.Files {
		inst.RecordContent(mcRoot, "mods", map[string]any{
			"slug":           f.Slug,
			"title":          f.Title,
			"filename":       f.Name,
			"version_number": f.VersionNumber,
			"version_id":     f.VersionID,
			"gameVersion":    base,
			"loader":         loader,
		})
	}

	if err := writeLocalSkin(mcRoot, "skins", username, buf); err != nil {
		return errReply(err)
	}
	capeFile := ""
	if cape := h.capeBytes(acc); len(cape) > 0 {
		if err := writeLocalSkin(mcRoot, "capes", username, cape); err == nil {
			capeFile = username + ".png"
		}
	}

	cfgPath := filepath.Join(mcRoot, "CustomSkinLoader", "CustomSkinLoader.json")
	if _, statErr := os.Stat(cfgPath); statErr != nil {
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err == nil {
			_ = os.WriteFile(cfgPath, []byte(customSkinLoaderConfig), 0o644)
		}
	}

	// Keep the JSON valid even if the constant ever drifts.
	if raw, rerr := os.ReadFile(cfgPath); rerr == nil {
		var probe map[string]any
		if json.Unmarshal(raw, &probe) != nil {
			_ = os.WriteFile(cfgPath, []byte(customSkinLoaderConfig), 0o644)
		}
	}

	return map[string]any{
		"ok":   true,
		"mod":  "CustomSkinLoader",
		"skin": username + ".png",
		"cape": capeFile,
	}
}
