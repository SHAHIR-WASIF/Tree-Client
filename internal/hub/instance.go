package hub

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

/* ShotPath is the same-origin prefix the bridge rewrites tcshot:// URLs to. The
   window's CSP already allows img-src 'self', so no policy change is needed. */
const ShotPath = "/__tcshot"

func (h *Hub) addInstanceRoutes() {
	r := h.routes

	r["inst:list"] = func(args []any) any { return h.store.List() }
	r["inst:paths"] = func(args []any) any { return h.instPaths(argStr(args, 0)) }
	r["inst:update"] = func(args []any) any { return h.instUpdate(argStr(args, 0), argMap(args, 1)) }
	r["inst:setJava"] = func(args []any) any { return h.instSetJava(argStr(args, 0), argStr(args, 1)) }
	r["inst:delete"] = func(args []any) any { return h.instDelete(argStr(args, 0)) }

	r["inst:open"] = func(args []any) any { return h.openPath(h.store.InstanceDir(argStr(args, 0))) }
	r["inst:openMinecraft"] = func(args []any) any { return h.openPath(h.store.MinecraftDir(argStr(args, 0))) }
	r["inst:openScreenshots"] = func(args []any) any { return h.instOpenScreenshots(argStr(args, 0)) }
	r["inst:revealScreenshot"] = func(args []any) any { return h.instRevealScreenshot(argMap(args, 0)) }

	r["inst:screenshots"] = func(args []any) any { return h.instScreenshots(argMap(args, 0)) }
	r["inst:deleteScreenshots"] = func(args []any) any { return h.instDeleteScreenshots(argMap(args, 0)) }
}

func (h *Hub) instPaths(id string) map[string]any {
	return map[string]any{
		"instance":  h.store.InstanceDir(id),
		"minecraft": h.store.MinecraftDir(id),
	}
}

// instUpdate is the instance card's save path: name, memory, resolution, JVM
// arguments and icon all round-trip through instance.json untouched otherwise.
func (h *Hub) instUpdate(id string, patch map[string]any) map[string]any {
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	if has(patch, "name") && patch["name"] != nil {
		name := strings.TrimSpace(s(patch, "name"))
		if len(name) > 48 {
			name = name[:48]
		}
		if name == "" {
			return map[string]any{"ok": false, "error": "Name cannot be empty."}
		}
		if h.store.NameTaken(name, id) {
			return map[string]any{"ok": false, "error": `An instance named "` + name + `" already exists.`}
		}
		meta["name"] = name
	}
	if has(patch, "memory") {
		if patch["memory"] == nil {
			meta["memory"] = nil
		} else {
			m := f(patch, "memory")
			if m == 0 {
				meta["memory"] = nil
			} else {
				if m < 512 {
					m = 512
				}
				if m > 32768 {
					m = 32768
				}
				meta["memory"] = float64(int(m + 0.5))
			}
		}
	}
	if has(patch, "resolution") {
		meta["resolution"] = s(patch, "resolution")
	}
	if has(patch, "jvmArgs") {
		args := s(patch, "jvmArgs")
		if len(args) > 2000 {
			args = args[:2000]
		}
		meta["jvmArgs"] = args
	}
	if has(patch, "icon") {
		if patch["icon"] == nil || s(patch, "icon") == "" {
			meta["icon"] = nil
		} else {
			ic := f(patch, "icon")
			if ic < 0 {
				ic = 0
			}
			meta["icon"] = float64(int(ic))
		}
	}
	if err := h.store.WriteMeta(meta); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "instance": meta}
}

func (h *Hub) instSetJava(id, javaPath string) map[string]any {
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false}
	}
	meta["javaPath"] = javaPath
	if err := h.store.WriteMeta(meta); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true}
}

// instDelete stops any game running from this instance first: deleting while
// Java holds file locks is what made deletes fail with EPERM on Windows.
func (h *Hub) instDelete(id string) map[string]any {
	for _, sess := range h.games.Running() {
		if s(sess, "instanceId") == id {
			if sid := s(sess, "sessionId"); sid != "" {
				h.games.Kill(sid)
			}
		}
	}
	h.store.Remove(id)
	return map[string]any{"ok": true}
}

/* -------------------------------- screenshots ------------------------------- */

func isShot(name string) bool {
	low := strings.ToLower(name)
	return strings.HasSuffix(low, ".png") || strings.HasSuffix(low, ".jpg") || strings.HasSuffix(low, ".jpeg")
}

func (h *Hub) instScreenshots(opts map[string]any) map[string]any {
	id := s(opts, "instanceId")
	if id == "" {
		return map[string]any{"ok": false, "error": "No instance."}
	}
	dir := h.store.ScreenshotsDir(id)
	type shot struct {
		Name  string  `json:"name"`
		Size  int64   `json:"size"`
		Mtime float64 `json:"mtime"`
	}
	items := []shot{}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !isShot(e.Name()) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			items = append(items, shot{Name: e.Name(), Size: info.Size(), Mtime: float64(info.ModTime().UnixMilli())})
		}
	}
	// Newest first: the shot you just took is the one you came to look at.
	sort.SliceStable(items, func(i, j int) bool { return items[i].Mtime > items[j].Mtime })
	return map[string]any{"ok": true, "dir": dir, "items": items}
}

func (h *Hub) instDeleteScreenshots(opts map[string]any) map[string]any {
	id := s(opts, "instanceId")
	raw, _ := opts["names"].([]any)
	names := make([]string, 0, len(raw))
	for _, v := range raw {
		if str, ok := v.(string); ok {
			names = append(names, str)
		}
	}
	if id == "" || len(names) == 0 {
		return map[string]any{"ok": false, "error": "Nothing selected.", "removed": []string{}, "failed": []string{}}
	}
	dir := h.store.ScreenshotsDir(id)
	removed := []string{}
	failed := []string{}
	for _, name := range names {
		base := filepath.Base(name)
		if base == "" || base != name || !isShot(base) {
			failed = append(failed, name)
			continue
		}
		if err := os.Remove(filepath.Join(dir, base)); err != nil && !os.IsNotExist(err) {
			failed = append(failed, base)
			continue
		}
		removed = append(removed, base)
	}
	h.shotMu.Lock()
	for key := range h.shotCache {
		if strings.HasPrefix(key, dir+string(filepath.Separator)) {
			delete(h.shotCache, key)
		}
	}
	h.shotMu.Unlock()
	return map[string]any{"ok": len(failed) == 0, "removed": removed, "failed": failed}
}

func (h *Hub) instOpenScreenshots(id string) map[string]any {
	dir := h.store.ScreenshotsDir(id)
	_ = os.MkdirAll(dir, 0o755)
	return h.openPath(dir)
}

func (h *Hub) instRevealScreenshot(opts map[string]any) map[string]any {
	id := s(opts, "instanceId")
	name := filepath.Base(s(opts, "name"))
	if id == "" || name == "" || name == "." {
		return map[string]any{"ok": false, "error": "Nothing to open."}
	}
	if err := revealInExplorer(filepath.Join(h.store.ScreenshotsDir(id), name)); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true}
}

/* ------------------------------ shot delivery ------------------------------- */

// ServeShot answers /__tcshot?id=<instance>&n=<file>&t=1. It stands in for the
// tcshot:// scheme Electron registered, on a path the page's CSP already trusts.
func (h *Hub) ServeShot(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, ShotPath) {
		return false
	}
	q := r.URL.Query()
	id := q.Get("id")
	name := filepath.Base(q.Get("n"))
	if id == "" || name == "" || name == "." || !isShot(name) {
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	dir := h.store.ScreenshotsDir(id)
	full := filepath.Join(dir, name)
	if filepath.Dir(full) != dir {
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	info, err := os.Stat(full)
	if err != nil || info.IsDir() {
		w.WriteHeader(http.StatusNotFound)
		return true
	}

	if q.Get("t") == "1" {
		key := full + "|" + strconv.FormatInt(info.Size(), 10) + "|" + strconv.FormatInt(info.ModTime().UnixMilli(), 10)
		h.shotMu.Lock()
		cached, ok := h.shotCache[key]
		h.shotMu.Unlock()
		if ok && len(cached) > 0 {
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Cache-Control", "max-age=3600")
			_, _ = w.Write(cached)
			return true
		}
		if data, err := os.ReadFile(full); err == nil {
			if thumb := thumbnailJPEG(data, 512, 288); len(thumb) > 0 {
				h.shotMu.Lock()
				if len(h.shotCache) > 240 {
					h.shotCache = map[string][]byte{}
				}
				h.shotCache[key] = thumb
				h.shotMu.Unlock()
				w.Header().Set("Content-Type", "image/jpeg")
				w.Header().Set("Cache-Control", "max-age=3600")
				_, _ = w.Write(thumb)
				return true
			}
		}
		// Fall through: serve the original rather than a broken tile.
	}

	if info.Size() > 32*1024*1024 {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return true
	}
	data, err := os.ReadFile(full)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return true
	}
	if strings.HasSuffix(strings.ToLower(name), ".png") {
		w.Header().Set("Content-Type", "image/png")
	} else {
		w.Header().Set("Content-Type", "image/jpeg")
	}
	_, _ = w.Write(data)
	return true
}

// thumbnailJPEG scales to fit inside maxW x maxH with nearest-neighbour
// sampling and re-encodes as JPEG. Native decoding off the UI thread was the
// point in Electron; here it costs a few milliseconds on the handler goroutine.
func thumbnailJPEG(data []byte, maxW, maxH int) []byte {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil
	}
	dstW, dstH := srcW, srcH
	if srcW > maxW || srcH > maxH {
		scaleW := float64(maxW) / float64(srcW)
		scaleH := float64(maxH) / float64(srcH)
		scale := scaleW
		if scaleH < scale {
			scale = scaleH
		}
		dstW = int(float64(srcW) * scale)
		dstH = int(float64(srcH) * scale)
		if dstW < 1 {
			dstW = 1
		}
		if dstH < 1 {
			dstH = 1
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		sy := b.Min.Y + y*srcH/dstH
		for x := 0; x < dstW; x++ {
			sx := b.Min.X + x*srcW/dstW
			dst.Set(x, y, img.At(sx, sy))
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 82}); err != nil {
		return nil
	}
	return out.Bytes()
}

// keep image/png linked: Decode needs the format registered even for JPEG-only
// galleries, because Minecraft screenshots are PNGs.
var _ = png.Decode
