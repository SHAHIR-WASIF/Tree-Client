package modrinth

// install.go is modrinth.js's installProject: one project plus its required
// dependencies, with exact pins honoured, the jar's own Java floor checked
// before a build is accepted, and one shared session so a pack run can never
// put two builds of the same project on disk.
//
// Every row here is a map because the renderer reads Modrinth's own field names
// (version_number, project_id, version_id) straight off it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"treeclient/internal/fsx"
)

// ErrCancelled is the sentinel every cancellable download path reports.
var ErrCancelled = errors.New("Cancelled.")

// ErrHashMismatch marks a download whose bytes did not match the published
// checksum. The installer never retries those — it walks to the next build.
var ErrHashMismatch = errors.New("checksum mismatch")

// InstallHook is what the installer streams back to the caller.
type InstallHook struct {
	Progress func(map[string]any)
	Log      func(line, kind string)
}

func (h InstallHook) note(p map[string]any) {
	if h.Progress != nil {
		h.Progress(p)
	}
}

func (h InstallHook) say(line, kind string) {
	if h.Log != nil {
		h.Log(line, kind)
	}
}

// DepOptions is the instance context a project install runs against.
type DepOptions struct {
	DestDir     string
	Type        string // mod | resourcepack | shader | datapack | modpack
	GameVersion string
	Loader      string
	TargetJava  int // 0 means "no Java floor known"
	AnyGame     bool
	// Session maps project id -> installed record and may be shared across
	// every InstallResolved call of one pack run.
	Session map[string]map[string]any
}

// InstallSummary is the answer: the main row, its dependencies, every file
// written and every build that replaced an older one.
type InstallSummary struct {
	Main     map[string]any   `json:"main"`
	Deps     []map[string]any `json:"deps"`
	Files    []map[string]any `json:"files"`
	Replaced []map[string]any `json:"replaced"`
}

type installer struct {
	ctx   context.Context
	o     DepOptions
	hook  InstallHook
	sum   *InstallSummary
	stack []string
}

// ------------------------------------------------------------------ helpers

var predicateRe = regexp.MustCompile(`^(>=|<=|>|<|=)?\s*([0-9]+(?:\.[0-9]+)*)`)

// javaOK evaluates a fabric.mod.json depends.java predicate. Unknown shapes
// fail open: a wrong guess here must never block a good mod.
func javaOK(predicate string, major int) bool {
	pred := strings.TrimSpace(predicate)
	if pred == "" || pred == "*" {
		return true
	}
	for _, term := range strings.Fields(pred) {
		m := predicateRe.FindStringSubmatch(term)
		if m == nil {
			return true
		}
		op := m[1]
		if op == "" {
			op = "="
		}
		c := cmpDotted(major, m[2])
		ok := false
		switch op {
		case "=":
			ok = c == 0
		case ">":
			ok = c > 0
		case ">=":
			ok = c >= 0
		case "<":
			ok = c < 0
		case "<=":
			ok = c <= 0
		}
		if !ok {
			return false
		}
	}
	return true
}

func dotted(v string) []int {
	parts := strings.Split(strings.TrimSpace(v), ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, _ := strconv.Atoi(strings.TrimSpace(p))
		out = append(out, n)
	}
	return out
}

func cmpDotted(a int, b string) int {
	pa := []int{a}
	pb := dotted(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

// jarJavaRequires is the mod's own declared Java floor, read out of its jar.
// An unreadable or Forge-only jar reports "" and passes.
func jarJavaRequires(jarPath string) string {
	if st, err := os.Stat(jarPath); err != nil || st.IsDir() || st.Size() > 300*1024*1024 {
		return ""
	}
	raw := fsx.ZipReadEntry(jarPath, "fabric.mod.json", 1<<20)
	if len(raw) == 0 {
		return ""
	}
	var fmj map[string]any
	if json.Unmarshal(raw, &fmj) != nil {
		return ""
	}
	deps, _ := fmj["depends"].(map[string]any)
	if deps == nil {
		return ""
	}
	return str(deps["java"])
}

func (in *installer) aborted() error {
	if in.ctx != nil && in.ctx.Err() != nil {
		return ErrCancelled
	}
	return nil
}

func (in *installer) push(key string) { in.stack = append(in.stack, key) }

func (in *installer) pop(key string) {
	for i := len(in.stack) - 1; i >= 0; i-- {
		if in.stack[i] == key {
			in.stack = append(in.stack[:i], in.stack[i+1:]...)
			return
		}
	}
}

func (in *installer) onStack(key string) bool {
	for _, s := range in.stack {
		if s == key {
			return true
		}
	}
	return false
}

// permission returns the pinned build when it still fits this instance.
func (in *installer) pinnedVersion(p map[string]any) map[string]any {
	versionID := str(p["version_id"])
	if versionID == "" {
		return nil
	}
	v, err := FetchVersionRaw(in.ctx, versionID)
	if err == nil && v != nil {
		if in.o.AnyGame || VersionFitsQuery(v, in.o.GameVersion, in.o.Loader) {
			return v
		}
		in.hook.say("Pinned build of \""+label(p)+"\" does not match "+in.o.GameVersion+" — newest compatible build used instead.", "warn")
	}
	return nil
}

func label(p map[string]any) string {
	if t := str(p["title"]); t != "" {
		return t
	}
	if s := str(p["slug"]); s != "" {
		return s
	}
	return str(p["id"])
}

// candidates is versionsFor + orderCandidates, including the unfiltered path
// for a mod whose author stopped tagging game versions.
func (in *installer) candidates(p map[string]any) ([]map[string]any, error) {
	id := str(p["id"])
	if id == "" {
		id = str(p["slug"])
	}
	if id == "" {
		return nil, errors.New("No project to install.")
	}
	if in.o.AnyGame {
		open, err := AllVersions(in.ctx, id)
		if err != nil {
			return nil, err
		}
		kept := []map[string]any{}
		for _, v := range open {
			if in.o.Loader == "" || contains(strList(v["loaders"]), in.o.Loader) {
				kept = append(kept, v)
			}
		}
		return OrderCandidates(kept), nil
	}
	rows, err := RawVersions(in.ctx, id, in.o.GameVersion, in.o.Loader)
	if err != nil {
		return nil, err
	}
	return OrderCandidates(rows), nil
}

// downloadCandidate pulls one build into the destination folder, checking its
// own Java floor before it is allowed to stay there.
func (in *installer) downloadCandidate(p map[string]any, version map[string]any) (string, int64, error) {
	file := PrimaryFileRaw(version)
	if file == nil || str(file["url"]) == "" {
		return "", 0, errors.New("No downloadable file for " + label(p))
	}
	filename := path.Base(strings.ReplaceAll(str(file["filename"]), "\\", "/"))
	if filename == "" || filename == "." || filename == "/" {
		return "", 0, errors.New("Modrinth returned an unusable filename.")
	}
	dest := filepath.Join(in.o.DestDir, filename)
	tmp := filepath.Join(in.o.DestDir, fmt.Sprintf(".tmp-%d-%s-%d",
		os.Getpid(), strconv.FormatInt(time.Now().UnixNano(), 36), rand.Intn(1000000)))
	bytes, err := DownloadURL(in.ctx, str(file["url"]), tmp, HashesOf(file), nil)
	if err != nil {
		RemoveQuiet(tmp)
		if errors.Is(err, ErrHashMismatch) {
			return "", 0, err
		}
		if in.ctx != nil && in.ctx.Err() != nil {
			return "", 0, ErrCancelled
		}
		return "", 0, err
	}
	if in.o.TargetJava > 0 {
		if need := jarJavaRequires(tmp); need != "" && !javaOK(need, in.o.TargetJava) {
			RemoveQuiet(tmp)
			return "", 0, &javaFloorError{need: need}
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		RemoveQuiet(tmp)
		return "", 0, err
	}
	return filename, bytes, nil
}

type javaFloorError struct{ need string }

func (e *javaFloorError) Error() string { return "needs Java " + e.need }

// RemoveQuiet deletes a path and ignores every failure.
func RemoveQuiet(p string) { _ = os.Remove(p) }

// installOne walks one project: pinned build first, else newest-first, trying
// at most eight builds before it gives up on this entry.
func (in *installer) installOne(p map[string]any, root string) (map[string]any, error) {
	if err := in.aborted(); err != nil {
		return nil, err
	}
	key0 := str(p["id"])
	if key0 == "" {
		key0 = str(p["slug"])
	}
	if key0 != "" && in.onStack(key0) {
		return nil, nil // dependency cycle
	}
	if slug := str(p["slug"]); slug != "" && in.onStack(slug) {
		return nil, nil
	}

	var cands []map[string]any
	if pin := in.pinnedVersion(p); pin != nil {
		cands = []map[string]any{pin}
	} else {
		list, err := in.candidates(p)
		if err != nil {
			return nil, err
		}
		if len(list) == 0 {
			in.hook.say("No usable build of \""+label(p)+"\" for "+in.o.GameVersion, "warn")
			return nil, nil
		}
		cands = list
	}

	tried := map[string]bool{}
	limit := len(cands)
	if limit > 8 {
		limit = 8
	}
	for i := 0; i < limit; i++ {
		if err := in.aborted(); err != nil {
			return nil, err
		}
		version := cands[i]
		vid := str(version["id"])
		if vid == "" || tried[vid] {
			continue
		}
		tried[vid] = true
		key := str(version["project_id"])
		if key == "" {
			key = key0
		}
		prev := in.o.Session[key]
		if prev != nil && str(prev["version_id"]) == vid {
			return prev, nil // exact build already on disk
		}
		filename, bytes, err := in.downloadCandidate(p, version)
		if err != nil {
			if errors.Is(err, ErrCancelled) {
				return nil, err
			}
			var floor *javaFloorError
			if errors.As(err, &floor) {
				in.hook.say("Skipping "+str(version["version_number"])+" of \""+label(p)+"\" (needs Java "+
					floor.need+", instance runs Java "+strconv.Itoa(in.o.TargetJava)+") — trying older build.", "warn")
				continue
			}
			if errors.Is(err, ErrHashMismatch) {
				in.hook.say("Skipping "+str(version["version_number"])+" of \""+label(p)+
					"\" (download did not match its published checksum) — trying another build.", "warn")
				continue
			}
			return nil, err
		}
		if prev != nil && str(prev["name"]) != filename {
			RemoveQuiet(filepath.Join(in.o.DestDir, str(prev["name"])))
			in.sum.Replaced = append(in.sum.Replaced, map[string]any{"oldName": str(prev["name"]), "project": key})
			in.hook.say("Compat fix: replaced "+str(prev["name"])+" with "+filename+" (required by "+label(p)+").", "sys")
		}
		rec := map[string]any{
			"name": filename, "bytes": bytes, "root": root,
			"slug": str(p["slug"]), "title": str(p["title"]),
			"version_number": str(version["version_number"]),
			"version_id":     vid,
			"project_id":     key,
		}
		in.o.Session[key] = rec
		in.sum.Files = append(in.sum.Files, rec)
		note := str(p["title"])
		if root != "" {
			note = "dependency of " + root
		}
		in.hook.note(map[string]any{"phase": "content", "file": filename, "note": note, "bytes": bytes})

		in.push(key)
		for _, d := range RequiredDeps(version) {
			depID := str(d["project_id"])
			if depID == "" || depID == key {
				continue
			}
			if in.onStack(depID) {
				continue
			}
			already := in.o.Session[depID]
			want := str(d["version_id"])
			if already != nil && (want == "" || str(already["version_id"]) == want) {
				continue
			}
			dep := ProjectBrief(in.ctx, depID)
			if want != "" {
				dep["version_id"] = want
			}
			in.hook.say("Resolving dependency: "+str(dep["title"]), "sys")
			if _, derr := in.installOne(dep, label(p)); derr != nil {
				if errors.Is(derr, ErrCancelled) {
					in.pop(key)
					return nil, derr
				}
			}
		}
		in.pop(key)
		return rec, nil
	}
	in.hook.say("No usable build of \""+label(p)+"\" for "+in.o.GameVersion+javaTag(in.o.TargetJava)+" — skipped.", "warn")
	return nil, nil
}

func javaTag(major int) string {
	if major > 0 {
		return " on Java " + strconv.Itoa(major)
	}
	return ""
}

// InstallResolved installs one project and everything it requires. The project
// may carry id, slug, title and an optional version_id pin.
func InstallResolved(ctx context.Context, project map[string]any, o DepOptions, hook InstallHook) (*InstallSummary, error) {
	if o.DestDir == "" {
		return nil, errors.New("No destination folder.")
	}
	if o.Session == nil {
		o.Session = map[string]map[string]any{}
	}
	if err := os.MkdirAll(o.DestDir, 0o755); err != nil {
		return nil, err
	}
	in := &installer{ctx: ctx, o: o, hook: hook, sum: &InstallSummary{}}
	if _, err := in.installOne(project, ""); err != nil {
		return nil, err
	}
	if len(in.sum.Files) > 0 {
		in.sum.Main = in.sum.Files[0]
		in.sum.Deps = in.sum.Files[1:]
	}
	return in.sum, nil
}
