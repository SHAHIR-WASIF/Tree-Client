package hub

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"treeclient/internal/fsx"
	"treeclient/internal/inst"
	"treeclient/internal/jre"
	"treeclient/internal/modrinth"
)

/* ------------------------------ content routes ------------------------------ */

func (h *Hub) addContentRoutes() {
	r := h.routes

	r["content:list"] = func(args []any) any {
		o := argMap(args, 0)
		return h.contentList(s(o, "instanceId"), s(o, "type"))
	}
	r["content:openFolder"] = func(args []any) any {
		o := argMap(args, 0)
		return h.openPath(h.store.ContentDir(s(o, "instanceId"), s(o, "type")))
	}
	r["content:registry"] = func(args []any) any {
		o := argMap(args, 0)
		return h.contentRegistry(s(o, "instanceId"))
	}
	r["content:installed"] = func(args []any) any {
		o := argMap(args, 0)
		return h.contentInstalled(s(o, "instanceId"), s(o, "type"))
	}
	r["content:icons"] = func(args []any) any {
		o := argMap(args, 0)
		var only []string
		if arr, ok := o["only"].([]any); ok {
			for _, v := range arr {
				only = append(only, filepath.Base(toText(v)))
			}
		}
		return h.contentIcons(s(o, "instanceId"), only)
	}
	r["content:briefs"] = func(args []any) any {
		o := argMap(args, 0)
		var slugs []string
		if arr, ok := o["slugs"].([]any); ok {
			for _, v := range arr {
				if len(slugs) >= 100 {
					break
				}
				if t := strings.TrimSpace(toText(v)); t != "" {
					slugs = append(slugs, t)
				}
			}
		}
		return h.contentBriefs(slugs)
	}
	r["content:checkUpdates"] = func(args []any) any {
		o := argMap(args, 0)
		return h.checkContentUpdates(context.Background(), s(o, "instanceId"), nil)
	}
	r["content:search"] = func(args []any) any {
		o := argMap(args, 0)
		items, err := modrinth.SearchProjects(context.Background(), modrinth.SearchOptions{
			Query:       s(o, "query"),
			Type:        s(o, "type"),
			GameVersion: s(o, "gameVersion"),
			Loader:      s(o, "loader"),
			Offset:      int(f(o, "offset")),
			Limit:       int(f(o, "limit")),
		})
		if err != nil {
			return map[string]any{"ok": false, "items": []any{}, "error": err.Error()}
		}
		return map[string]any{"ok": true, "items": items}
	}
	r["content:install"] = func(args []any) any { return h.contentInstall(argMap(args, 0)) }
	r["content:updateMod"] = func(args []any) any {
		o := argMap(args, 0)
		return h.updateOneContent(s(o, "instanceId"), s(o, "type"), s(o, "filename"))
	}
	r["content:toggleMod"] = func(args []any) any { return h.contentToggle(argMap(args, 0)) }
	r["content:removeMod"] = func(args []any) any { return h.contentRemove(argMap(args, 0)) }
}

/* ------------------------------- file listing ------------------------------- */

var reContentFile = regexp.MustCompile(`(?i)\.(jar|zip)(\.disabled)?$`)
var reAnyContent = regexp.MustCompile(`(?i)\.(jar|zip)$`)

// contentList is the Downloaded tab's folder read: bare filenames, enabled only.
func (h *Hub) contentList(id, contentType string) []string {
	out := []string{}
	entries, err := os.ReadDir(h.store.ContentDir(id, contentType))
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".jar") || strings.HasSuffix(name, ".zip") {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// contentFolders is every folder that can hold this tab's content (datapacks
// also see saves/, where worlds live).
func (h *Hub) contentFolders(id, contentType string) []string {
	out := []string{h.store.ContentDir(id, contentType)}
	if contentType == "datapack" {
		out = append(out, filepath.Join(h.store.MinecraftDir(id), "saves"))
	}
	return out
}

func (h *Hub) contentRegistry(id string) any {
	mcRoot := h.store.MinecraftDir(id)
	reg := inst.ReadRegistry(mcRoot)
	disk := map[string][]string{}
	for _, t := range inst.ContentTypes {
		found := []string{}
		seen := map[string]bool{}
		for _, dir := range h.contentFolders(id, t) {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := e.Name()
				if reContentFile.MatchString(name) && !seen[name] {
					seen[name] = true
					found = append(found, name)
				}
			}
		}
		sort.Strings(found)
		disk[t] = found
	}
	pruned := false
	for _, t := range inst.ContentTypes {
		onDisk := map[string]bool{}
		for _, f := range disk[t] {
			onDisk[f] = true
		}
		src := contentBucket(reg, t)
		kept := make([]map[string]any, 0, len(src))
		for _, e := range src {
			if e == nil {
				continue
			}
			if fn := toString(e["filename"]); fn != "" && onDisk[fn] {
				kept = append(kept, e)
			}
		}
		if len(kept) != len(src) {
			setContentBucket(reg, t, kept)
			pruned = true
		}
	}
	if pruned {
		_ = inst.WriteRegistry(mcRoot, reg)
	}
	return map[string]any{"registry": registryMap(reg), "disk": disk}
}

func contentBucket(reg *inst.Registry, t string) []map[string]any {
	switch t {
	case "mods":
		return reg.Mods
	case "texture":
		return reg.Texture
	case "shader":
		return reg.Shader
	case "datapack":
		return reg.Data
	}
	return nil
}

func setContentBucket(reg *inst.Registry, t string, rows []map[string]any) {
	switch t {
	case "mods":
		reg.Mods = rows
	case "texture":
		reg.Texture = rows
	case "shader":
		reg.Shader = rows
	case "datapack":
		reg.Data = rows
	}
}

// registryMap mirrors the on-disk JSON: four arrays, never null.
func registryMap(reg *inst.Registry) map[string]any {
	return map[string]any{
		"mods":     reg.Mods,
		"texture":  reg.Texture,
		"shader":   reg.Shader,
		"datapack": reg.Data,
	}
}

func toString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return toText(v)
}

/* --------------------------- per-instance index ---------------------------- */

const indexName = ".tc-index.json"

// idRetryMs is how long an unidentified file is left alone before the launcher
// asks Modrinth about it again.
const idRetryMs = int64(24 * 60 * 60 * 1000)

type tcIndex struct {
	V     int                       `json:"v"`
	Files map[string]map[string]any `json:"files"`
	Icons map[string]map[string]any `json:"icons"`
}

var (
	idxMu    sync.Mutex
	idxCache = map[string]*tcIdxEntry{}
)

type tcIdxEntry struct {
	mtime int64
	data  *tcIndex
}

func emptyIndex() *tcIndex {
	return &tcIndex{V: 1, Files: map[string]map[string]any{}, Icons: map[string]map[string]any{}}
}

func readIndex(mcRoot string) *tcIndex {
	file := filepath.Join(mcRoot, indexName)
	mtime := int64(-1)
	if st, err := os.Stat(file); err == nil {
		mtime = st.ModTime().UnixMilli()
	}
	idxMu.Lock()
	hit, ok := idxCache[mcRoot]
	idxMu.Unlock()
	if ok && hit.mtime == mtime {
		return hit.data
	}
	data := emptyIndex()
	if mtime >= 0 {
		if raw, err := os.ReadFile(file); err == nil {
			var parsed tcIndex
			if json.Unmarshal(raw, &parsed) == nil {
				if parsed.Files == nil {
					parsed.Files = map[string]map[string]any{}
				}
				if parsed.Icons == nil {
					parsed.Icons = map[string]map[string]any{}
				}
				parsed.V = 1
				data = &parsed
			}
		}
	}
	idxMu.Lock()
	idxCache[mcRoot] = &tcIdxEntry{mtime: mtime, data: data}
	idxMu.Unlock()
	return data
}

// writeIndex persists the index immediately. The Electron build debounced this
// by 1.2 s; writing inline is a few hundred KB and keeps a crash from losing
// the hashes that cost a full file read.
func writeIndex(mcRoot string, data *tcIndex) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	// Icons are the only bulky part: drop them rather than let the index grow
	// into a multi-megabyte read.
	if len(raw) > 6*1048576 {
		data.Icons = map[string]map[string]any{}
		raw, err = json.Marshal(data)
		if err != nil {
			return
		}
	}
	file := filepath.Join(mcRoot, indexName)
	if err := os.MkdirAll(mcRoot, 0o755); err != nil {
		return
	}
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		return
	}
	mtime := int64(-1)
	if st, err := os.Stat(file); err == nil {
		mtime = st.ModTime().UnixMilli()
	}
	idxMu.Lock()
	idxCache[mcRoot] = &tcIdxEntry{mtime: mtime, data: data}
	idxMu.Unlock()
}

/* --------------------------- content:installed ----------------------------- */

func sha512File(full string) (string, bool) {
	f, err := os.Open(full)
	if err != nil {
		return "", false
	}
	defer f.Close()
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// contentInstalled answers "which project is this file?" — hash identified, with
// the registry as the authoritative fallback so an offline launch still shows
// Installed instead of Install.
func (h *Hub) contentInstalled(id, contentType string) any {
	dir := h.store.ContentDir(id, contentType)
	mcRoot := h.store.MinecraftDir(id)
	meta := h.store.ReadMeta(id)
	if meta == nil {
		meta = map[string]any{}
	}
	baseVersion := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
	loader := firstNonEmpty(toString(meta["loader"]), "vanilla")

	files := []string{}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if reContentFile.MatchString(e.Name()) {
				files = append(files, e.Name())
			}
		}
	}
	reg := inst.ReadRegistry(mcRoot)
	known := map[string]bool{}
	for _, e := range contentBucket(reg, contentType) {
		known[toString(e["filename"])] = true
	}

	idx := readIndex(mcRoot)
	out := map[string]any{}
	pending := []map[string]any{}
	recheck := []map[string]any{}
	dirty := false
	now := time.Now().UnixMilli()

	for _, f := range files {
		if known[f] {
			continue
		}
		if strings.HasSuffix(strings.ToLower(f), ".disabled") {
			continue
		}
		full := filepath.Join(dir, f)
		st, err := os.Stat(full)
		if err != nil {
			continue
		}
		key := contentType + "/" + f
		rec := idx.Files[key]
		same := rec != nil && toInt64(rec["s"]) == st.Size() && toInt64(rec["m"]) == st.ModTime().UnixMilli() && toString(rec["h"]) != ""
		if !same {
			pending = append(pending, map[string]any{"f": f, "full": full, "size": st.Size(), "m": st.ModTime().UnixMilli(), "key": key})
			continue
		}
		if slug := toString(rec["slug"]); slug != "" {
			out[f] = map[string]any{"slug": slug, "title": toString(rec["title"]), "version": toString(rec["ver"])}
		} else if at := toInt64(rec["idAt"]); at == 0 || now-at > idRetryMs {
			recheck = append(recheck, map[string]any{"f": f, "hash": toString(rec["h"]), "key": key})
		}
	}

	// Unknown files hash concurrently in four lanes instead of one by one.
	hashResults := make([]map[string]any, len(pending))
	var wg sync.WaitGroup
	var cursorMu sync.Mutex
	cursor := 0
	lanes := 4
	if len(pending) < lanes {
		lanes = len(pending)
	}
	for i := 0; i < lanes; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				cursorMu.Lock()
				if cursor >= len(pending) {
					cursorMu.Unlock()
					return
				}
				at := cursor
				cursor++
				cursorMu.Unlock()
				p := pending[at]
				digest, ok := sha512File(toString(p["full"]))
				if !ok {
					continue
				}
				hashResults[at] = map[string]any{"filename": p["f"], "hash": digest, "_key": p["key"], "_size": p["size"], "_m": p["m"]}
			}
		}()
	}
	wg.Wait()

	toIdentify := []map[string]any{}
	for _, r := range hashResults {
		if r == nil {
			continue
		}
		toIdentify = append(toIdentify, map[string]any{"filename": r["filename"], "hash": r["hash"]})
		idx.Files[toString(r["_key"])] = map[string]any{"s": r["_size"], "m": r["_m"], "h": r["hash"]}
		dirty = true
	}
	for _, r := range recheck {
		toIdentify = append(toIdentify, map[string]any{"filename": r["f"], "hash": r["hash"]})
	}

	var identified map[string]map[string]any
	if len(toIdentify) > 0 {
		if got, err := modrinth.IdentifyFiles(context.Background(), toIdentify); err == nil {
			identified = got
		}
	}

	for _, e := range toIdentify {
		name := toString(e["filename"])
		key := contentType + "/" + name
		rec := idx.Files[key]
		if rec == nil {
			rec = map[string]any{}
			idx.Files[key] = rec
		}
		hit := identified[name]
		if hit != nil && toString(hit["slug"]) != "" {
			rec["slug"] = toString(hit["slug"])
			rec["title"] = firstNonEmpty(toString(hit["title"]), name)
			rec["ver"] = toString(hit["version_number"])
			rec["idAt"] = now
			dirty = true
			out[name] = map[string]any{
				"slug":    toString(hit["slug"]),
				"title":   toString(hit["title"]),
				"version": toString(hit["version_number"]),
			}
		} else {
			rec["idAt"] = now // don't ask again until tomorrow
			dirty = true
		}
	}

	for _, r := range hashResults {
		if r == nil {
			continue
		}
		name := toString(r["filename"])
		hit := identified[name]
		if hit == nil || toString(hit["slug"]) == "" || known[name] {
			continue
		}
		inst.RecordContent(mcRoot, contentType, map[string]any{
			"slug":           toString(hit["slug"]),
			"title":          firstNonEmpty(toString(hit["title"]), name),
			"filename":       name,
			"version_number": toString(hit["version_number"]),
			"version_id":     toString(hit["version_id"]),
			"gameVersion":    baseVersion,
			"loader":         loader,
		})
	}
	if dirty {
		writeIndex(mcRoot, idx)
	}

	// Registry fallback: a file on disk that hash identification could not name
	// still belongs to the project it was installed from.
	onDisk := map[string]bool{}
	for _, f := range files {
		onDisk[f] = true
	}
	for _, e := range contentBucket(reg, contentType) {
		if e == nil {
			continue
		}
		name := toString(e["filename"])
		slug := toString(e["slug"])
		if name == "" || slug == "" || out[name] != nil || !onDisk[name] {
			continue
		}
		out[name] = map[string]any{"slug": slug, "title": toString(e["title"]), "version": toString(e["version_number"])}
	}
	return out
}

/* ------------------------------ content:icons ------------------------------ */

// iconScore ranks artwork inside an archive: root-level icon.png beats a nested
// one, then pack.png, then logo.
func iconScore(name string) float64 {
	n := strings.ToLower(strings.ReplaceAll(name, "\\", "/"))
	base := n
	if i := strings.LastIndex(n, "/"); i >= 0 {
		base = n[i+1:]
	}
	stem := base
	score := float64(100)
	switch {
	case strings.HasSuffix(base, ".png"):
		stem = strings.TrimSuffix(base, ".png")
	case strings.HasSuffix(base, ".jpg"):
		stem = strings.TrimSuffix(base, ".jpg")
	case strings.HasSuffix(base, ".jpeg"):
		stem = strings.TrimSuffix(base, ".jpeg")
	default:
		return -1
	}
	switch stem {
	case "icon":
		score = 0
	case "pack":
		score = 1
	case "logo":
		score = 2
	default:
		return -1
	}
	if strings.Contains(n, "/") {
		score += 10 // prefer root-level artwork
	}
	if strings.HasSuffix(base, ".jpg") || strings.HasSuffix(base, ".jpeg") {
		score += 0.5
	}
	return score
}

// contentIcons pulls icon.png / pack.png / logo straight out of the archive so
// hand-made packs show real art even for content Modrinth never heard of.
func (h *Hub) contentIcons(id string, only []string) any {
	mcRoot := h.store.MinecraftDir(id)
	idx := readIndex(mcRoot)
	out := map[string]string{}
	changed := false
	onlySet := map[string]bool{}
	for _, f := range only {
		onlySet[filepath.Base(f)] = true
	}

	for _, t := range inst.ContentTypes {
		dir := h.store.ContentDir(id, t)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		names := []string{}
		for _, e := range entries {
			if !e.IsDir() && reContentFile.MatchString(e.Name()) {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		if len(names) > 300 {
			names = names[:300]
		}
		for _, f := range names {
			if len(onlySet) > 0 && !onlySet[f] {
				continue
			}
			full := filepath.Join(dir, f)
			st, err := os.Stat(full)
			if err != nil {
				continue
			}
			key := t + "/" + f
			rec := idx.Icons[key]
			if rec != nil && toInt64(rec["s"]) == st.Size() && toInt64(rec["m"]) == st.ModTime().UnixMilli() {
				if d := toString(rec["d"]); d != "" {
					out[f] = d
				}
				continue
			}
			icon := extractPackIcon(full)
			entry := map[string]any{"s": st.Size(), "m": st.ModTime().UnixMilli(), "d": nil}
			// 120 KB per icon keeps a 200-mod folder inside a sane index size.
			if icon != "" && len(icon) <= 120000 {
				entry["d"] = icon
			}
			idx.Icons[key] = entry
			changed = true
			if icon != "" {
				out[f] = icon
			}
		}
	}
	if changed {
		writeIndex(mcRoot, idx)
	}
	return out
}

// extractPackIcon opens the archive and returns a data URL, or "".
func extractPackIcon(full string) string {
	st, err := os.Stat(full)
	if err != nil || st.IsDir() || st.Size() > 300*1048576 {
		return ""
	}
	list := fsx.ZipList(full)
	if len(list) == 0 {
		return ""
	}
	type cand struct {
		name  string
		score float64
	}
	cands := []cand{}
	for _, e := range list {
		if sc := iconScore(e.Name); sc >= 0 {
			cands = append(cands, cand{name: e.Name, score: sc})
		}
	}
	if len(cands) == 0 {
		return ""
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score < cands[j].score })
	if len(cands) > 6 {
		cands = cands[:6]
	}
	for _, c := range cands {
		data := fsx.ZipReadEntry(full, c.name, 3*1048576)
		if len(data) < 100 || len(data) > 3*1048576 {
			continue
		}
		isPNG := len(data) > 8 && data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4e && data[3] == 0x47
		isJPG := len(data) > 2 && data[0] == 0xff && data[1] == 0xd8
		if !isPNG && !isJPG {
			continue
		}
		kind := "jpeg"
		if isPNG {
			kind = "png"
		}
		return "data:image/" + kind + ";base64," + base64.StdEncoding.EncodeToString(data)
	}
	return ""
}

/* ------------------------------ content:briefs ----------------------------- */

const briefTTL = 6 * 60 * 60 * 1000 // ms

type briefEntry struct {
	data map[string]any
	at   int64
}

var (
	briefMu    sync.Mutex
	briefCache = map[string]briefEntry{}
)

func (h *Hub) contentBriefs(slugs []string) any {
	out := map[string]any{}
	if len(slugs) == 0 {
		return out
	}
	need := []string{}
	now := time.Now().UnixMilli()
	briefMu.Lock()
	for _, slug := range slugs {
		if hit, ok := briefCache[slug]; ok && now-hit.at < briefTTL {
			out[slug] = hit.data
		} else {
			need = append(need, slug)
		}
	}
	briefMu.Unlock()
	if len(need) > 0 {
		fresh := modrinth.BulkBrief(context.Background(), need)
		briefMu.Lock()
		for slug, data := range fresh {
			briefCache[slug] = briefEntry{data: data, at: now}
			out[slug] = data
		}
		briefMu.Unlock()
	}
	return out
}

/* --------------------------- update check engine --------------------------- */

// updateScope is everything the updater needs for one instance, read from disk:
// the tracked rows across mods, textures, shaders and datapacks.
func (h *Hub) updateScope(id string) map[string]any {
	mcRoot := h.store.MinecraftDir(id)
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return nil
	}
	base := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
	reg := inst.ReadRegistry(mcRoot)
	entries := []map[string]any{}
	for _, t := range inst.ContentTypes {
		for _, e := range contentBucket(reg, t) {
			if e == nil || toString(e["slug"]) == "" {
				continue
			}
			// Tree Client's own jars are re-checked against their GitHub
			// release, and locally-installed files have no project to ask.
			if toString(e["source"]) == "release" || strings.HasPrefix(toString(e["slug"]), "file-") {
				continue
			}
			name := toString(e["filename"])
			if t == "mods" {
				if !strings.HasSuffix(strings.ToLower(name), ".jar") {
					continue
				}
			} else if !reAnyContent.MatchString(name) {
				continue
			}
			row := map[string]any{}
			for k, v := range e {
				row[k] = v
			}
			row["type"] = t
			entries = append(entries, row)
		}
	}
	javaMajor := int(f(meta, "javaMajor"))
	if javaMajor == 0 {
		javaMajor = jre.GuessMajor(base)
	}
	return map[string]any{
		"id": id, "mcRoot": mcRoot, "meta": meta, "entries": entries,
		"baseVersion": base, "javaMajor": javaMajor, "loader": toString(meta["loader"]),
	}
}

const contentCheckTTL = 120 * 1000 // ms

// checkContentUpdates asks the catalog what has a newer build. No downloads: it
// only decides whether the player should be interrupted at all.
func (h *Hub) checkContentUpdates(ctx context.Context, instanceID string, onProgress func(done, total int)) map[string]any {
	mcRoot := h.store.MinecraftDir(instanceID)
	reg := inst.ReadRegistry(mcRoot)
	meta := h.store.ReadMeta(instanceID)
	if meta == nil {
		meta = map[string]any{}
	}
	base := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
	instLoader := toString(meta["loader"])
	javaMajor := int(f(meta, "javaMajor"))
	if javaMajor == 0 {
		javaMajor = jre.GuessMajor(base)
	}

	out := map[string]any{}
	total := 0
	for _, t := range inst.ContentTypes {
		out[t] = map[string]any{}
		for _, e := range contentBucket(reg, t) {
			if e == nil {
				continue
			}
			slug := toString(e["slug"])
			if slug == "" || strings.HasPrefix(slug, "file-") || toString(e["source"]) == "release" {
				continue
			}
			total++
		}
	}
	done := 0
	tick := func() {
		done++
		if onProgress != nil {
			onProgress(done, total)
		}
	}

	type job struct {
		typ string
		row map[string]any
	}
	jobs := []job{}
	for _, t := range inst.ContentTypes {
		for _, e := range contentBucket(reg, t) {
			if e == nil {
				continue
			}
			slug := toString(e["slug"])
			if slug == "" || strings.HasPrefix(slug, "file-") || toString(e["source"]) == "release" {
				continue
			}
			jobs = append(jobs, job{typ: t, row: e})
		}
	}

	// Eight at a time, like the Electron batch loop.
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	var outMu sync.Mutex
	for _, j := range jobs {
		j := j
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem; tick() }()
			t := j.typ
			e := j.row
			filename := toString(e["filename"])
			rowOut := map[string]any{"hasUpdate": false}
			gameVersion := firstNonEmpty(base, toString(e["gameVersion"]))
			loader := ""
			if t == "mods" {
				loader = firstNonEmpty(instLoader, toString(e["loader"]))
			}
			var list []map[string]any
			var err error
			if gameVersion != "" {
				list, err = modrinth.RawVersions(ctx, toString(e["slug"]), gameVersion, loader)
			} else {
				list, err = modrinth.AllVersions(ctx, toString(e["slug"]))
			}
			if err == nil {
				next := modrinth.Installable(list, modrinth.FitOptions{
					GameVersion:      gameVersion,
					Loader:           loader,
					JavaMajor:        javaMajor,
					InstalledID:      toString(e["version_id"]),
					InstalledVersion: toString(e["version_number"]),
					InstalledFile:    filename,
				})
				if next != nil {
					f := modrinth.PrimaryFileRaw(next)
					latestFile := ""
					if f != nil {
						latestFile = toString(f["filename"])
					}
					rowOut = map[string]any{
						"hasUpdate":      true,
						"latest_version": toString(next["version_number"]),
						"latest_file":    latestFile,
						"version_id":     toString(next["id"]),
					}
				}
			}
			outMu.Lock()
			m, _ := out[t].(map[string]any)
			if m == nil {
				m = map[string]any{}
				out[t] = m
			}
			m[filename] = rowOut
			outMu.Unlock()
		}()
	}
	wg.Wait()

	return out
}

/* ------------------------------- content:install --------------------------- */

func (h *Hub) contentInstall(o map[string]any) any {
	instanceID := s(o, "instanceId")
	contentType := s(o, "type")
	project := map[string]any{}
	if raw, ok := o["project"].(map[string]any); ok {
		project = raw
	}
	destDir := h.store.ContentDir(instanceID, contentType)
	meta := h.store.ReadMeta(instanceID)
	if meta == nil {
		meta = map[string]any{}
	}
	targetJava := int(f(meta, "javaMajor"))
	if targetJava == 0 {
		targetJava = jre.GuessMajor(firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]), s(o, "gameVersion")))
	}
	mcRoot := h.store.MinecraftDir(instanceID)
	gameVersion := s(o, "gameVersion")
	loader := s(o, "loader")

	summary, err := modrinth.InstallResolved(context.Background(), project, modrinth.DepOptions{
		DestDir:     destDir,
		Type:        contentType,
		GameVersion: gameVersion,
		Loader:      loader,
		TargetJava:  targetJava,
	}, modrinth.InstallHook{
		Progress: func(p map[string]any) { h.progress("content-install", p) },
		Log: func(line, kind string) {
			h.progress("content-install", map[string]any{"phase": "log", "kind": orKind(kind), "file": line})
		},
	})
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}

	// Remember installs for the Downloaded tab and the update check.
	for _, rep := range summary.Replaced {
		inst.RemoveContentByFile(mcRoot, contentType, toString(rep["oldName"]))
	}
	for _, file := range summary.Files {
		inst.RecordContent(mcRoot, contentType, map[string]any{
			"slug":           firstNonEmpty(toString(file["slug"]), s(project, "slug")),
			"title":          firstNonEmpty(toString(file["title"]), s(project, "title")),
			"filename":       toString(file["name"]),
			"version_number": toString(file["version_number"]),
			"version_id":     toString(file["version_id"]),
			"gameVersion":    gameVersion,
			"loader":         loader,
		})
	}

	// A newer build of a mod already on disk replaces the older file instead
	// of sitting beside it as a duplicate (the classic two-fabric-api case).
	for _, file := range summary.Files {
		for _, gone := range fsx.RemoveSameModID(destDir, toString(file["name"])) {
			inst.RemoveContentByFile(mcRoot, contentType, gone)
			h.progress("content-install", map[string]any{"phase": "log", "kind": "sys", "file": "Replaced older duplicate " + gone + "."})
		}
	}

	out := map[string]any{
		"ok":       true,
		"main":     summary.Main,
		"deps":     summary.Deps,
		"files":    summary.Files,
		"replaced": summary.Replaced,
		"count":    len(summary.Files),
	}
	return out
}

func orKind(kind string) string {
	if kind == "" {
		return "sys"
	}
	return kind
}

/* ------------------------------ content:update ----------------------------- */

// updateOneContent updates one installed file in place: same game version and
// loader, checksum verified, the old copy kept in .ws-backup.
func (h *Hub) updateOneContent(instanceID, contentType, filename string) map[string]any {
	mcRoot := h.store.MinecraftDir(instanceID)
	reg := inst.ReadRegistry(mcRoot)
	var entry map[string]any
	for _, e := range contentBucket(reg, contentType) {
		if e != nil && toString(e["filename"]) == filename {
			entry = e
			break
		}
	}
	instMeta := h.store.ReadMeta(instanceID)
	if instMeta == nil {
		instMeta = map[string]any{}
	}

	if entry == nil || toString(entry["slug"]) == "" {
		return map[string]any{"ok": false, "error": "Unknown file."}
	}

	base := firstNonEmpty(toString(instMeta["baseVersion"]), toString(instMeta["version"]), toString(entry["gameVersion"]))
	loaderForQuery := ""
	if contentType == "mods" {
		loaderForQuery = firstNonEmpty(toString(instMeta["loader"]), toString(entry["loader"]))
	}
	targetJava := int(f(instMeta, "javaMajor"))
	if targetJava == 0 {
		targetJava = jre.GuessMajor(base)
	}

	list, err := modrinth.RawVersions(context.Background(), toString(entry["slug"]), base, loaderForQuery)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	cands := modrinth.InstallableList(list, modrinth.FitOptions{
		GameVersion:      base,
		Loader:           loaderForQuery,
		JavaMajor:        targetJava,
		InstalledID:      toString(entry["version_id"]),
		InstalledVersion: toString(entry["version_number"]),
		InstalledFile:    toString(entry["filename"]),
	})
	if len(cands) > 8 {
		cands = cands[:8]
	}
	if len(cands) == 0 {
		if len(modrinth.OrderCandidates(list)) == 0 {
			return map[string]any{"ok": false, "error": "No build for this version."}
		}
		return map[string]any{"ok": true, "upToDate": true}
	}

	dir := h.store.ContentDir(instanceID, contentType)
	oldName := filepath.Base(toString(entry["filename"]))
	disabled := strings.HasSuffix(strings.ToLower(oldName), ".disabled")
	backupDir := filepath.Join(dir, ".ws-backup")

	lastSkip := ""
	for _, cand := range cands {
		f := modrinth.PrimaryFileRaw(cand)
		if f == nil || toString(f["url"]) == "" {
			continue
		}
		tmp := filepath.Join(dir, ".tmp-update-"+strings.ReplaceAll(toString(cand["id"]), "/", "_"))
		modrinth.RemoveQuiet(tmp)
		if _, derr := modrinth.DownloadURL(context.Background(), toString(f["url"]), tmp, modrinth.HashesOf(f), nil); derr != nil {
			modrinth.RemoveQuiet(tmp)
			if derr.Error() != "" {
				lastSkip = derr.Error()
			}
			continue
		}
		need := modrinth.MinJava(cand)
		if need != 0 && targetJava != 0 && !provisionJavaSatisfies(need, targetJava) {
			modrinth.RemoveQuiet(tmp)
			lastSkip = toString(cand["version_number"]) + " needs Java " + itoa(int64(need))
			continue
		}
		newName := filepath.Base(strings.ReplaceAll(toString(f["filename"]), "\\", "/"))
		if disabled {
			newName += ".disabled"
		}
		dest := filepath.Join(dir, newName)
		// Keep the old copy before it is replaced.
		if _, err := os.Stat(filepath.Join(dir, oldName)); err == nil {
			_ = os.MkdirAll(backupDir, 0o755)
			_ = copyPath(filepath.Join(dir, oldName), filepath.Join(backupDir, oldName+".bak"))
			_ = os.Remove(filepath.Join(dir, oldName))
		}
		if err := os.Rename(tmp, dest); err != nil {
			modrinth.RemoveQuiet(tmp)
			return map[string]any{"ok": false, "error": err.Error()}
		}
		inst.RemoveContentByFile(mcRoot, contentType, toString(entry["filename"]))
		inst.RecordContent(mcRoot, contentType, map[string]any{
			"slug":           toString(entry["slug"]),
			"title":          toString(entry["title"]),
			"filename":       newName,
			"version_number": toString(cand["version_number"]),
			"version_id":     toString(cand["id"]),
			"gameVersion":    toString(entry["gameVersion"]),
			"loader":         toString(entry["loader"]),
		})
		return map[string]any{"ok": true, "filename": newName, "version": toString(cand["version_number"])}
	}
	if lastSkip != "" {
		return map[string]any{"ok": false, "error": "No compatible update (" + lastSkip + ")."}
	}
	return map[string]any{"ok": false, "error": "No build for this version."}
}

// provisionJavaSatisfies is the Java predicate without importing provision's
// unexported helper: a bare major number must be <= the instance runtime.
func provisionJavaSatisfies(need, have int) bool { return need <= have }

func copyPath(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

/* --------------------------- toggle / remove ------------------------------- */

func (h *Hub) contentToggle(o map[string]any) any {
	mcRoot := h.store.MinecraftDir(s(o, "instanceId"))
	contentType := s(o, "type")
	cur := filepath.Base(s(o, "filename"))
	dir := h.store.ContentDir(s(o, "instanceId"), contentType)
	next := cur + ".disabled"
	if strings.HasSuffix(strings.ToLower(cur), ".disabled") {
		next = cur[:len(cur)-len(".disabled")]
	}
	if err := os.Rename(filepath.Join(dir, cur), filepath.Join(dir, next)); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	inst.RenameContentFile(mcRoot, contentType, cur, next)
	return map[string]any{"ok": true, "filename": next, "enabled": !strings.HasSuffix(strings.ToLower(next), ".disabled")}
}

func (h *Hub) contentRemove(o map[string]any) any {
	mcRoot := h.store.MinecraftDir(s(o, "instanceId"))
	contentType := s(o, "type")
	cur := filepath.Base(s(o, "filename"))
	if err := os.Remove(filepath.Join(h.store.ContentDir(s(o, "instanceId"), contentType), cur)); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	inst.RemoveContentByFile(mcRoot, contentType, cur)
	return map[string]any{"ok": true}
}

/* --------------------------------- helpers --------------------------------- */

func firstNonEmpty(list ...string) string {
	for _, v := range list {
		if v != "" {
			return v
		}
	}
	return ""
}
