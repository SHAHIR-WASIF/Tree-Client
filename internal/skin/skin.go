// Package skin is the player skin + cape store: custom uploads live in
// <root>/skins with skins.json holding the slim/classic choice, and account
// skins are fetched live from Microsoft / Mojang session / Ely.by / Minotar and
// never written to disk.
//
// It is a straight port of skins.js: same on-disk layout, same source order,
// same 10-minute live cache, so an existing data folder keeps working.
package skin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// UserAgent identifies the launcher to the upstream skin APIs.
const UserAgent = "TreeClient/1.0"

// MHFSteve is the default skin Minotar serves, used so the 3D preview never
// sits blank for an offline account.
const MHFSteve = "MHF_Steve"

/* ---------------------------------- layout --------------------------------- */

// Dir is <root>/skins.
func Dir(root string) string { return filepath.Join(root, "skins") }

func indexFile(root string) string { return filepath.Join(Dir(root), "skins.json") }

// Index is skins.json: account key -> {file, model, updatedAt}. Values stay
// maps so a field this build does not know survives a rewrite.
func ReadIndex(root string) map[string]map[string]any {
	out := map[string]map[string]any{}
	raw, err := os.ReadFile(indexFile(root))
	if err != nil {
		return out
	}
	var anyMap map[string]any
	if err := json.Unmarshal(raw, &anyMap); err != nil {
		return out
	}
	for k, v := range anyMap {
		if m, ok := v.(map[string]any); ok {
			out[k] = m
		}
	}
	return out
}

func writeIndex(root string, idx map[string]map[string]any) error {
	if err := os.MkdirAll(Dir(root), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(indexFile(root), b, 0o644)
}

// Key is the account identity used in skins.json: uuid, else username.
func Key(account map[string]any) string {
	if account == nil {
		return ""
	}
	if k := strings.TrimSpace(str(account, "uuid")); k != "" {
		return k
	}
	return strings.TrimSpace(str(account, "username"))
}

var unsafeKey = regexp.MustCompile(`[^a-zA-Z0-9-]`)

func safeKey(account map[string]any) string {
	k := unsafeKey.ReplaceAllString(Key(account), "_")
	if len(k) > 40 {
		k = k[:40]
	}
	return k
}

/* ----------------------------------- png ----------------------------------- */

// Size validates the PNG signature and returns the pixel dimensions. 64x64 is
// the modern skin grid, 64x32 the legacy one.
func Size(buf []byte) (int, int, error) {
	if len(buf) < 33 {
		return 0, 0, errors.New("Not a valid PNG file.")
	}
	sig := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	if !bytes.Equal(buf[:8], sig) {
		return 0, 0, errors.New("Not a valid PNG file.")
	}
	w := int(binary.BigEndian.Uint32(buf[16:20]))
	h := int(binary.BigEndian.Uint32(buf[20:24]))
	if w != 64 || (h != 64 && h != 32) {
		return w, h, fmt.Errorf("Skin must be 64×64 pixels (64×32 legacy also works). Got %d×%d.", w, h)
	}
	return w, h, nil
}

// CapeSize validates a cape PNG: exactly 64x32 pixels.
func CapeSize(buf []byte) (int, int, error) {
	if _, _, err := pngHeader(buf); err != nil {
		return 0, 0, err
	}
	w := int(binary.BigEndian.Uint32(buf[16:20]))
	h := int(binary.BigEndian.Uint32(buf[20:24]))
	if w != 64 || h != 32 {
		return w, h, fmt.Errorf("Cape must be 64×32 pixels. Got %d×%d.", w, h)
	}
	return w, h, nil
}

// pngHeader only checks the signature, for callers that validate size after.
func pngHeader(buf []byte) (int, int, error) {
	if len(buf) < 33 {
		return 0, 0, errors.New("Not a valid PNG file.")
	}
	sig := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	if !bytes.Equal(buf[:8], sig) {
		return 0, 0, errors.New("Not a valid PNG file.")
	}
	return int(binary.BigEndian.Uint32(buf[16:20])), int(binary.BigEndian.Uint32(buf[20:24])), nil
}

// DataURL wraps a PNG as a data: URL for the renderer's img/3D texture path.
func DataURL(buf []byte) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf)
}

// DecodeDataURL pulls the bytes back out of a data:image/png;base64 URL.
func DecodeDataURL(raw string) ([]byte, error) {
	m := regexp.MustCompile(`^data:image\/png;base64,(.+)$`).FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return nil, errors.New("Upload a PNG file.")
	}
	buf, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		return nil, errors.New("Not a valid PNG file.")
	}
	return buf, nil
}

/* --------------------------------- custom ---------------------------------- */

// Custom is a stored upload.
type Custom struct {
	DataURL string `json:"dataUrl"`
	Model   string `json:"model"`
}

// CurrentCustom returns the stored upload for one account, or nil.
func CurrentCustom(root string, account map[string]any) *Custom {
	key := Key(account)
	if key == "" {
		return nil
	}
	entry, ok := ReadIndex(root)[key]
	if !ok || entry == nil {
		return nil
	}
	file := str(entry, "file")
	if file == "" {
		return nil
	}
	buf, err := os.ReadFile(filepath.Join(Dir(root), filepath.Base(file)))
	if err != nil {
		return nil
	}
	if _, _, err := Size(buf); err != nil {
		return nil
	}
	model := "classic"
	if str(entry, "model") == "slim" {
		model = "slim"
	}
	return &Custom{DataURL: DataURL(buf), Model: model}
}

// SaveCustom writes the upload and records the model choice.
func SaveCustom(root string, account map[string]any, buf []byte, model string) (string, error) {
	key := Key(account)
	if key == "" {
		return "", errors.New("Sign in first.")
	}
	if _, _, err := Size(buf); err != nil {
		return "", err
	}
	name := unsafeKey.ReplaceAllString(key, "_")
	if len(name) > 40 {
		name = name[:40]
	}
	name += ".png"
	if err := os.MkdirAll(Dir(root), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(Dir(root), name), buf, 0o644); err != nil {
		return "", err
	}
	idx := ReadIndex(root)
	if idx[key] == nil {
		idx[key] = map[string]any{}
	}
	m := "classic"
	if model == "slim" {
		m = "slim"
	}
	idx[key]["file"] = name
	idx[key]["model"] = m
	idx[key]["updatedAt"] = time.Now().UnixMilli()
	if err := writeIndex(root, idx); err != nil {
		return "", err
	}
	return name, nil
}

// SetModel flips slim/classic for an account that already has an upload.
func SetModel(root string, account map[string]any, model string) error {
	key := Key(account)
	if key == "" {
		return errors.New("Sign in first.")
	}
	idx := ReadIndex(root)
	if idx[key] == nil {
		return errors.New("Upload a skin first.")
	}
	if idx[key]["file"] == nil || str(idx[key], "file") == "" {
		return errors.New("Upload a skin first.")
	}
	if model == "slim" {
		idx[key]["model"] = "slim"
	} else {
		idx[key]["model"] = "classic"
	}
	return writeIndex(root, idx)
}

/* ---------------------------------- capes ---------------------------------- */

func capePath(root string, account map[string]any) string {
	safe := safeKey(account)
	if safe == "" {
		return ""
	}
	return filepath.Join(Dir(root), safe+"-cape.png")
}

// CurrentCape is the stored cape upload as a data URL, or "".
func CurrentCape(root string, account map[string]any) string {
	full := capePath(root, account)
	if full == "" {
		return ""
	}
	buf, err := os.ReadFile(full)
	if err != nil {
		return ""
	}
	if _, _, err := CapeSize(buf); err != nil {
		return ""
	}
	return DataURL(buf)
}

// SaveCape stores a 64x32 cape upload.
func SaveCape(root string, account map[string]any, buf []byte) (string, error) {
	full := capePath(root, account)
	if full == "" {
		return "", errors.New("Sign in first.")
	}
	if _, _, err := CapeSize(buf); err != nil {
		return "", err
	}
	if err := os.MkdirAll(Dir(root), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(full, buf, 0o644); err != nil {
		return "", err
	}
	return filepath.Base(full), nil
}

// RemoveCape deletes the stored cape; false when there was nothing to remove.
func RemoveCape(root string, account map[string]any) bool {
	full := capePath(root, account)
	if full == "" {
		return false
	}
	return os.Remove(full) == nil
}

/* ---------------------------------- live ----------------------------------- */

type cacheHit struct {
	at     time.Time
	result *Live
}

// Live is an account skin resolved from upstream.
type Live struct {
	DataURL string `json:"dataUrl"`
	Model   string `json:"model"`
	Source  string `json:"source,omitempty"`
}

var (
	liveMu    sync.Mutex
	liveCache = map[string]cacheHit{}
)

const liveTTL = 10 * time.Minute

func cacheGet(key string) *Live {
	liveMu.Lock()
	defer liveMu.Unlock()
	hit, ok := liveCache[key]
	if !ok || time.Since(hit.at) >= liveTTL {
		return nil
	}
	return hit.result
}

func cachePut(key string, v *Live) *Live {
	liveMu.Lock()
	defer liveMu.Unlock()
	if len(liveCache) > 50 {
		liveCache = map[string]cacheHit{}
	}
	liveCache[key] = cacheHit{at: time.Now(), result: v}
	return v
}

var httpClient = &http.Client{Timeout: 20 * time.Second}

func downloadBuffer(rawURL string, ms int) []byte {
	if ms <= 0 {
		ms = 15000
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(ms)*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := httpClient.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil
	}
	buf, err := io.ReadAll(io.LimitReader(res.Body, 2*1048576+1))
	if err != nil || len(buf) == 0 || len(buf) > 2*1048576 {
		return nil
	}
	return buf
}

func fetchPNG(url string, ms int) []byte {
	buf := downloadBuffer(url, ms)
	if buf == nil {
		return nil
	}
	if _, _, err := pngHeader(buf); err != nil {
		return nil
	}
	return buf
}

func fetchJSON(url, bearer string, dst any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(dst)
}

var undashRe = regexp.MustCompile(`[^0-9a-fA-F]`)

// mojangSessionSkin is the authoritative skin for a premium UUID. It needs no
// access token: the session server publishes the signed texture property.
func mojangSessionSkin(uuid string) *Live {
	id := undashRe.ReplaceAllString(str0(uuid), "")
	if len(id) != 32 {
		return nil
	}
	var me struct {
		Properties []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"properties"`
	}
	if err := fetchJSON("https://sessionserver.mojang.com/session/minecraft/profile/"+id, "", &me); err != nil {
		return nil
	}
	value := ""
	for _, p := range me.Properties {
		if p.Name == "textures" && p.Value != "" {
			value = p.Value
			break
		}
	}
	if value == "" {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil
	}
	var tex struct {
		Textures struct {
			Skin struct {
				URL string `json:"url"`
			} `json:"SKIN"`
			Metadata struct {
				Model string `json:"model"`
			} `json:"metadata"`
		} `json:"textures"`
	}
	if err := json.Unmarshal(raw, &tex); err != nil {
		return nil
	}
	if tex.Textures.Skin.URL == "" {
		return nil
	}
	buf := fetchPNG(tex.Textures.Skin.URL, 15000)
	if buf == nil {
		return nil
	}
	model := "classic"
	if tex.Textures.Metadata.Model == "slim" {
		model = "slim"
	}
	return &Live{DataURL: DataURL(buf), Model: model, Source: "Mojang"}
}

var userRe = regexp.MustCompile(`^[a-zA-Z0-9_]{1,16}$`)

func minotarSkin(username, source string) *Live {
	if !userRe.MatchString(username) {
		return nil
	}
	buf := fetchPNG("https://minotar.net/skin/"+username+".png", 15000)
	if buf == nil {
		return nil
	}
	return &Live{DataURL: DataURL(buf), Model: "classic", Source: source}
}

func modeOf(account map[string]any) string {
	switch str(account, "type") {
	case "microsoft":
		return "microsoft"
	case "elyby":
		return "elyby"
	}
	return "offline"
}

// AccountSkin resolves the live skin for an account. Offline names get Minotar
// immediately so the 3D preview and the head chips never sit blank.
func AccountSkin(account map[string]any) *Live {
	if account == nil {
		return nil
	}
	key := Key(account)
	if hit := cacheGet(key); hit != nil {
		return hit
	}
	mode := modeOf(account)
	username := str(account, "username")

	if mode == "offline" {
		if username != "" {
			if named := minotarSkin(username, "Minotar"); named != nil {
				return cachePut(key, named)
			}
		}
		if dflt := minotarSkin(MHFSteve, "default"); dflt != nil {
			return cachePut(key, dflt)
		}
		return cachePut(key, nil)
	}

	if mode == "microsoft" {
		if token := str(account, "accessToken"); token != "" {
			var me struct {
				Skins []struct {
					URL     string `json:"url"`
					Variant string `json:"variant"`
				} `json:"skins"`
			}
			if err := fetchJSON("https://api.minecraftservices.com/minecraft/profile", token, &me); err == nil {
				if len(me.Skins) > 0 && me.Skins[0].URL != "" {
					if buf := downloadBuffer(me.Skins[0].URL, 15000); buf != nil {
						if _, _, err := pngHeader(buf); err == nil {
							model := "classic"
							if strings.EqualFold(me.Skins[0].Variant, "SLIM") {
								model = "slim"
							}
							return cachePut(key, &Live{DataURL: DataURL(buf), Model: model, Source: "Microsoft"})
						}
					}
				}
			}
		}
		if uuid := str(account, "uuid"); uuid != "" {
			if got := mojangSessionSkin(uuid); got != nil {
				return cachePut(key, got)
			}
		}
	}

	if mode == "elyby" && username != "" {
		for _, base := range []string{
			"https://skinsystem.ely.by/skins/",
			"http://skinsystem.ely.by/skins/",
		} {
			if buf := downloadBuffer(base+strings.TrimSpace(username)+".png", 15000); buf != nil {
				if _, _, err := pngHeader(buf); err == nil {
					return cachePut(key, &Live{DataURL: DataURL(buf), Model: "classic", Source: "Ely.by"})
				}
			}
		}
	}

	if username != "" {
		source := "Minotar"
		if mode == "microsoft" {
			source = "Mojang"
		}
		if got := minotarSkin(username, source); got != nil {
			return cachePut(key, got)
		}
	}
	// Honest last resort: the default Steve, so the preview never breaks.
	if dflt := minotarSkin(MHFSteve, "default"); dflt != nil {
		return cachePut(key, dflt)
	}
	return cachePut(key, nil)
}

// AccountCape resolves the account's own cape: Ely.by capesystem, then the
// active cape on the Mojang profile.
func AccountCape(account map[string]any) *Live {
	if account == nil {
		return nil
	}
	ck := "cape:" + Key(account)
	if hit := cacheGet(ck); hit != nil {
		return hit
	}
	mode := modeOf(account)
	username := str(account, "username")

	if mode == "elyby" && username != "" {
		for _, base := range []string{
			"https://skinsystem.ely.by/capes/",
			"http://skinsystem.ely.by/capes/",
		} {
			if buf := downloadBuffer(base+strings.TrimSpace(username)+".png", 15000); buf != nil {
				if _, _, err := CapeSize(buf); err == nil {
					return cachePut(ck, &Live{DataURL: DataURL(buf), Source: "Ely.by"})
				}
			}
		}
	}

	if mode == "microsoft" {
		if token := str(account, "accessToken"); token != "" {
			var me struct {
				Capes []struct {
					URL   string `json:"url"`
					State string `json:"state"`
				} `json:"capes"`
			}
			if err := fetchJSON("https://api.minecraftservices.com/minecraft/profile", token, &me); err == nil {
				target := ""
				for _, c := range me.Capes {
					if strings.EqualFold(c.State, "ACTIVE") && c.URL != "" {
						target = c.URL
						break
					}
				}
				if target == "" {
					for _, c := range me.Capes {
						if c.URL != "" {
							target = c.URL
							break
						}
					}
				}
				if target != "" {
					if buf := downloadBuffer(target, 15000); buf != nil {
						if _, _, err := CapeSize(buf); err == nil {
							return cachePut(ck, &Live{DataURL: DataURL(buf), Source: "Microsoft"})
						}
					}
				}
			}
		}
	}
	return cachePut(ck, nil)
}

/* --------------------------------- helpers --------------------------------- */

func str(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func str0(s string) string { return strings.TrimSpace(s) }
