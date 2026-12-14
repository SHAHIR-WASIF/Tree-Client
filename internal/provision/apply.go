package provision

// apply.go is the pure-Go port of provision.js's pipeline half: the switch that
// turns a freshly installed game folder into an Optimized or Tree Client
// instance.
//
// Order matters and is the same as the Electron build: foundation (Fabulously
// Optimized), e4mc removal, retired-mod removal, extras, Tree Client's bundled
// jar, then the on-disk reconciliation that records what is ACTUALLY in mods/,
// then one verify pass. The manifest written at the end is what update, verify
// and rollback all read.
//
// Nothing here imports resolver: the compatibility plan is resolved upstairs in
// the hub and handed in, which keeps this package free of a cycle and lets a
// caller retry a plan without re-entering the pipeline.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"treeclient/internal/fsx"
	"treeclient/internal/modrinth"
)

// FoundationCandidate is one Fabulously Optimized release the pipeline may try.
// The hub builds this list from resolver.FoReleases, newest first.
type FoundationCandidate struct {
	VersionID string
	Number    string
	URL       string
	Filename  string
	Size      int64
	SHA512    string
}

// ApplyOptions is everything the pipeline needs about one instance. The mod
// lists come from resolver through the hub so this package stays cycle-free.
type ApplyOptions struct {
	InstanceID    string
	Mode          string // optimized | treeclient | scratch
	MCVersion     string
	Loader        string
	LoaderVersion string
	JavaMajor     int
	MCDir         string // instance game folder
	Root          string // data root (temp work lives here)
	Flashback     bool

	// Extras are resolver installable entries for this mode.
	Extras []map[string]any
	// Skipped are entries the plan already knows cannot be installed.
	Skipped []map[string]any
	// Foundations are FO releases that declare this MC version, newest first.
	Foundations []FoundationCandidate
	// ProfileMods is the size of the profile the plan resolved from.
	ProfileMods int

	// E4MCIDs / RetiredIDs / E4MCConfigs come from resolver's tables.
	E4MCIDs     []string
	RetiredIDs  []string
	E4MCConfigs []string

	// ClientJars are the launcher's own bundled jars (assets/<file>).
	ClientJars []ClientJar
	AssetsDir  string
}

// ClientJar is one jar that ships inside the launcher itself.
type ClientJar struct {
	Title string
	Slug  string
	File  string
}

// RemovalReport is what removeE4mc / removeRetired return.
type RemovalReport struct {
	Removed []string `json:"removed"`
	Kept    int      `json:"kept"`
	Scanned int      `json:"scanned"`
	Configs []string `json:"configs,omitempty"`
}

// ApplyReport is the pipeline's step-by-step record.
type ApplyReport struct {
	Mode         string            `json:"mode"`
	Foundation   map[string]any    `json:"foundation"`
	E4MC         *RemovalReport    `json:"e4mc"`
	Retired      *RemovalReport    `json:"retired"`
	Extras       map[string]any    `json:"extras"`
	Client       map[string]any    `json:"client"`
	Verification Report            `json:"verification"`
	Extra        map[string]any    `json:"-"`
}

const fFoundationAttempts = 3

/* ------------------------------ safe writes ------------------------------- */

func forceRemove(file string) {
	if err := os.Remove(file); err == nil {
		return
	}
	_ = os.Chmod(file, 0o666)
	_ = os.Remove(file)
}

// writeBufferLocked writes a jar that was read out of the launcher archive,
// retrying while Windows reports the target locked by another process (the
// game, a scanner, Explorer previewing the folder).
func writeBufferLocked(buf []byte, dest string) error {
	var last error
	for i := 0; i < 6; i++ {
		forceRemove(dest)
		err := os.WriteFile(dest, buf, 0o644)
		if err == nil {
			return nil
		}
		last = err
		if !isLockError(err) {
			return err
		}
		time.Sleep(time.Duration(120*(i+1)) * time.Millisecond)
	}
	code := "locked"
	if last != nil {
		code = last.Error()
	}
	return errors.New("cannot write " + filepath.Base(dest) + " — another program is holding it (" + code + ")")
}

func isLockError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{"being used by another process", "access is denied", "permission denied", "sharing violation", "locked"} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

/* ----------------------------- e4mc + retired ---------------------------- */

func isRemovalTarget(id string, list []string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" {
		return false
	}
	for _, want := range list {
		if strings.EqualFold(id, want) {
			return true
		}
	}
	return false
}

// RemoveE4mc deletes e4mc by the id inside its own jar, never by filename, and
// cleans the config leftovers. A survivor after the delete is fatal: something
// depended on it being gone.
func RemoveE4mc(modsDir string, ids, configs []string, ch Channels) (*RemovalReport, error) {
	rep := &RemovalReport{}
	scan := fsx.ScanMods(modsDir)
	rep.Scanned = len(scan.Mods) + len(scan.Unreadable) + len(scan.MetadataLess)
	doomed := []fsx.ModEntry{}
	for _, m := range scan.Mods {
		if isRemovalTarget(m.ID, ids) {
			doomed = append(doomed, m)
		}
	}
	if len(doomed) == 0 {
		ch.log("e4mc : not present — nothing to remove.", "sys")
		return rep, nil
	}
	gameDir := filepath.Dir(modsDir)
	for _, m := range doomed {
		full := filepath.Join(modsDir, m.File)
		// Second confirmation straight from the jar before anything is deleted.
		again := fsx.ScanModsFile(full, m.File)
		if again == nil || !isRemovalTarget(again.ID, ids) {
			ch.log("e4mc : skipped \""+m.File+"\" — metadata no longer matches, leaving it alone.", "warn")
			continue
		}
		if err := os.Remove(full); err != nil {
			ch.log("e4mc : could not remove "+m.File+" — "+err.Error(), "warn")
			continue
		}
		rep.Removed = append(rep.Removed, m.File)
		ch.log("e4mc : removed "+m.File+" (mod id "+again.ID+").", "sys")
	}
	for _, cfg := range configs {
		p := filepath.Join(gameDir, filepath.FromSlash(cfg))
		if _, err := os.Stat(p); err == nil {
			RemoveFileQuiet(p)
			rep.Configs = append(rep.Configs, cfg)
			ch.log("e4mc : cleaned leftover config "+cfg, "sys")
		}
	}
	after := fsx.ScanMods(modsDir)
	for _, m := range after.Mods {
		if isRemovalTarget(m.ID, ids) {
			return rep, errors.New("e4mc removal verification failed — the jar is still installed.")
		}
	}
	rep.Kept = len(after.Mods)
	return rep, nil
}

// RemoveRetired deletes mods this profile no longer ships. A survivor is not
// fatal — nothing depends on them — so it reports instead of throwing.
func RemoveRetired(modsDir string, ids []string, ch Channels) *RemovalReport {
	rep := &RemovalReport{}
	scan := fsx.ScanMods(modsDir)
	rep.Scanned = len(scan.Mods) + len(scan.Unreadable) + len(scan.MetadataLess)
	doomed := []fsx.ModEntry{}
	for _, m := range scan.Mods {
		if isRemovalTarget(m.ID, ids) {
			doomed = append(doomed, m)
		}
	}
	if len(doomed) == 0 {
		ch.log("Profile : nothing retired to remove.", "sys")
		return rep
	}
	for _, m := range doomed {
		full := filepath.Join(modsDir, m.File)
		again := fsx.ScanModsFile(full, m.File)
		if again == nil || !isRemovalTarget(again.ID, ids) {
			ch.log("Profile : skipped \""+m.File+"\" — metadata no longer matches, leaving it alone.", "warn")
			continue
		}
		if err := os.Remove(full); err != nil {
			ch.log("Profile : could not remove "+m.File+" — "+err.Error(), "warn")
			continue
		}
		rep.Removed = append(rep.Removed, m.File)
		ch.log("Profile : removed retired "+m.File+" (mod id "+again.ID+").", "sys")
	}
	rep.Kept = len(fsx.ScanMods(modsDir).Mods)
	return rep
}

/* ------------------------------ foundation ------------------------------- */

// tryFoundationCandidate downloads one .mrpack, proves it really is this
// Minecraft version and really is Fabric, then installs its files. Returns nil
// (never an error) so the caller can fall through to the previous release.
func tryFoundationCandidate(ctx context.Context, cand FoundationCandidate, o ApplyOptions, mcDir, workDir string, ch Channels) map[string]any {
	packPath := filepath.Join(workDir, "fo-"+cand.VersionID+".mrpack")
	defer RemoveFileQuiet(packPath)

	ch.note(Progress{"phase": "pack", "current": 0, "total": 1, "file": cand.Number, "note": "downloading foundation"})
	got, err := modrinth.DownloadURL(ctx, cand.URL, packPath, modrinth.Hashes{SHA512: cand.SHA512}, nil)
	if err != nil {
		if errors.Is(err, ErrCancelled) || errors.Is(err, modrinth.ErrCancelled) || (ctx != nil && ctx.Err() != nil) {
			return nil
		}
		reason := err.Error()
		if errors.Is(err, modrinth.ErrHashMismatch) {
			reason = "pack checksum mismatch"
		}
		ch.log("Foundation "+cand.Number+" failed ("+reason+") — trying the previous release.", "warn")
		return nil
	}
	if cand.Size > 0 && got > 0 && abs64(cand.Size-got) > 4096 {
		ch.log("Foundation "+cand.Number+" failed (pack size does not match its listing) — trying the previous release.", "warn")
		return nil
	}

	prep, perr := PreparePack(ctx, packPath, workDir, ch)
	if perr != nil {
		ch.log("Foundation "+cand.Number+" failed ("+perr.Error()+") — trying the previous release.", "warn")
		return nil
	}
	defer prep.Cleanup()

	declared := prep.Index.Dependencies["minecraft"]
	if declared != "" && declared != o.MCVersion {
		ch.log("Foundation "+cand.Number+" targets Minecraft "+declared+", not "+o.MCVersion+" — rejected.", "warn")
		return nil
	}
	det := DetectLoader(prep.Index)
	if det.Loader != "" && det.Loader != "fabric" && det.Loader != "quilt" {
		ch.log("Foundation "+cand.Number+" needs "+det.Loader+" — rejected.", "warn")
		return nil
	}
	res, ierr := InstallPackFiles(ctx, mcDir, prep.StagingDir, prep.Index, ch)
	if ierr != nil {
		if errors.Is(ierr, ErrCancelled) {
			return nil
		}
		ch.log("Foundation "+cand.Number+" failed ("+ierr.Error()+") — trying the previous release.", "warn")
		return nil
	}
	return map[string]any{
		"project":       "fabulously-optimized",
		"title":         "Fabulously Optimized",
		"number":        cand.Number,
		"versionId":     cand.VersionID,
		"url":           cand.URL,
		"filename":      cand.Filename,
		"bytes":         got,
		"sha512":        cand.SHA512,
		"files":         res.Installed,
		"overrides":     res.Overrides,
		"loaderVersion": det.LoaderVersion,
	}
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// InstallFoundation walks the release candidates newest-first and stops at the
// first one that installs.
func InstallFoundation(ctx context.Context, o ApplyOptions, mcDir, workDir string, ch Channels) map[string]any {
	if len(o.Foundations) == 0 {
		ch.log("No Fabulously Optimized release exists for Minecraft "+o.MCVersion+" — installing verified compatible components only.", "warn")
		return nil
	}
	limit := len(o.Foundations)
	if limit > fFoundationAttempts {
		limit = fFoundationAttempts
	}
	for _, cand := range o.Foundations[:limit] {
		if err := ch.err(); err != nil {
			return nil
		}
		ch.log("Foundation: trying Fabulously Optimized "+cand.Number+" for "+o.MCVersion, "sys")
		if got := tryFoundationCandidate(ctx, cand, o, mcDir, workDir, ch); got != nil {
			ch.log(fmt.Sprintf("Foundation: Fabulously Optimized %s installed (%d files).", cand.Number, toInt(got["files"])), "sys")
			return got
		}
	}
	ch.log("Foundation unavailable for "+o.MCVersion+" — continuing without it.", "warn")
	return nil
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

/* -------------------------------- extras -------------------------------- */

// InstallExtras installs the entries the foundation does not already provide.
// One shared session keeps a project to exactly one build even when several
// mods depend on it, and every jar that lands is recorded in the manifest.
func InstallExtras(ctx context.Context, modsDir string, manifest *Manifest, extras []map[string]any, mcVersion string, javaMajor int, ch Channels) map[string]any {
	installed := []map[string]any{}
	skipped := []map[string]any{}
	already := []map[string]any{}

	session := map[string]map[string]any{}
	present := fsx.ScanMods(modsDir)
	presentIDs := map[string]bool{}
	for _, m := range present.Mods {
		presentIDs[strings.ToLower(m.ID)] = true
		for _, p := range m.Provides {
			presentIDs[strings.ToLower(p)] = true
		}
	}

	for i, extra := range extras {
		if ch.err() != nil {
			break
		}
		title := toStr(extra["title"])
		if title == "" {
			title = toStr(extra["slug"])
		}
		ch.note(Progress{
			"phase": "mods", "current": i + 1, "total": len(extras),
			"file": title, "note": "compatibility check",
		})
		version, _ := extra["version"].(map[string]any)
		if version == nil {
			reason := toStr(extra["reason"])
			if reason == "" {
				reason = "no compatible build"
			}
			skipped = append(skipped, map[string]any{"slug": toStr(extra["slug"]), "title": title, "reason": reason})
			ch.log("Mods : "+title+" skipped — "+reason+".", "warn")
			continue
		}
		projectID := toStr(version["projectId"])
		// Anything already on disk (from the foundation) counts as satisfied,
		// so a required extra the foundation ships is never downloaded twice.
		// The slug is checked too: a Modrinth project id never matches a mod
		// id, so projectId alone missed foundation copies (fabric-api the
		// mod vs its unrelated project id) and downloaded a second one.
		if (projectID != "" && presentIDs[strings.ToLower(projectID)]) || presentIDs[strings.ToLower(toStr(extra["slug"]))] {
			already = append(already, map[string]any{"slug": toStr(extra["slug"]), "title": title})
			continue
		}
		if summary, ok := session[projectID]; ok && projectID != "" {
			_ = summary
			already = append(already, map[string]any{"slug": toStr(extra["slug"]), "title": title})
			continue
		}

		slug := toStr(extra["slug"])
		project := map[string]any{"id": slug, "slug": slug, "title": title}
		if id := toStr(version["projectId"]); id != "" {
			project["id"] = id
		}
		sum, err := modrinth.InstallResolved(ctx, project, modrinth.DepOptions{
			DestDir:     modsDir,
			Type:        "mod",
			GameVersion: mcVersion,
			Loader:      "fabric",
			TargetJava:  javaMajor,
			AnyGame:     boolOf(extra["anyGame"]),
			Session:     session,
		}, modrinth.InstallHook{
			Progress: func(p map[string]any) { ch.note(Progress(p)) },
			Log:      func(line, kind string) { ch.log(line, kind) },
		})
		if err != nil {
			if errors.Is(err, modrinth.ErrCancelled) {
				break
			}
			skipped = append(skipped, map[string]any{
				"slug": slug, "title": title, "reason": "download failed: " + err.Error(),
			})
			ch.log("Mods : "+title+" failed ("+err.Error()+") — skipped.", "warn")
			continue
		}
		if sum == nil || len(sum.Files) == 0 {
			skipped = append(skipped, map[string]any{
				"slug": slug, "title": title, "reason": "no compatible build could be installed",
			})
			continue
		}
		for _, rec := range sum.Files {
			recSlug := toStr(rec["slug"])
			if recSlug == "" {
				recSlug = slug
			}
			isMain := recSlug == slug
			installed = append(installed, map[string]any{
				"slug": recSlug, "title": toStr(rec["title"]), "file": toStr(rec["name"]),
				"version": toStr(rec["version_number"]), "versionId": toStr(rec["version_id"]),
				"projectId": toStr(rec["project_id"]), "bytes": rec["bytes"],
				"required": !isMain, "of": pickIf(!isMain, title, ""),
			})
			manifest.Mods = append(manifest.Mods, map[string]any{
				"slug": recSlug, "title": toStr(rec["title"]), "file": toStr(rec["name"]),
				"version": toStr(rec["version_number"]), "versionId": toStr(rec["version_id"]),
				"projectId": toStr(rec["project_id"]), "bytes": rec["bytes"],
				"source": "modrinth", "addedAt": time.Now().UnixMilli(),
				"as": pickIf(isMain, "extra", "dependency"), "reason": "", "state": "installed",
			})
		}
		// A fresh copy replaces any older file providing the same mod id
		// (two fabric-api jars is the classic case) instead of coexisting
		// as a duplicate the loader then has to arbitrate.
		for _, rec := range sum.Files {
			name := toStr(rec["name"])
			entry := fsx.ScanModsFile(filepath.Join(modsDir, name), name)
			if entry == nil || entry.ID == "" {
				continue
			}
			remaining := make([]fsx.ModEntry, 0, len(present.Mods))
			for _, old := range present.Mods {
				dup := old.File != name && old.ID == entry.ID
				if !dup {
					for _, p := range old.Provides {
						if p == entry.ID {
							dup = true
							break
						}
					}
				}
				if dup && old.File != name {
					if err := os.Remove(filepath.Join(modsDir, old.File)); err == nil {
						ch.log("Mods : removed older duplicate "+old.File+" (same mod id "+entry.ID+").", "sys")
						continue
					}
				}
				remaining = append(remaining, old)
			}
			present.Mods = remaining
			presentIDs[strings.ToLower(entry.ID)] = true
			for _, p := range entry.Provides {
				presentIDs[strings.ToLower(p)] = true
			}
		}
		mainVersion := ""
		if sum.Main != nil {
			mainVersion = toStr(sum.Main["version_number"])
		}
		n := len(sum.Files)
		plural := "s"
		if n == 1 {
			plural = ""
		}
		ch.log(fmt.Sprintf("Mods : %s %s installed (%d jar%s).", title, mainVersion, n, plural), "sys")
	}
	return map[string]any{
		"installed": installed, "skipped": skipped, "already": already, "updated": []any{},
	}
}

func pickIf(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func boolOf(v any) bool {
	b, _ := v.(bool)
	return b
}

/* ----------------------------- client jars ------------------------------ */

// UpsertManifestJar records the bundled client jar. source stays "release" so
// the update gate and the content registry keep skipping it: this jar is not on
// Modrinth and must never be offered as an update.
func UpsertManifestJar(m *Manifest, row map[string]any) {
	file := toStr(row["file"])
	entry := map[string]any{
		"slug": toStr(row["slug"]), "title": toStr(row["title"]), "file": file,
		"version": toStr(row["version"]), "modId": toStr(row["id"]),
		"versionId": "", "projectId": "", "bytes": row["bytes"],
		"source": "release", "addedAt": time.Now().UnixMilli(), "as": "client",
		"state": "installed", "reason": "",
	}
	for i, existing := range m.Mods {
		if toStr(existing["file"]) == file {
			if prev, ok := existing["addedAt"]; ok {
				entry["addedAt"] = prev
			}
			m.Mods[i] = entry
			return
		}
	}
	m.Mods = append(m.Mods, entry)
}

// InstallClientJars copies the launcher's own bundled jars into mods/. This is
// a local read and write: no download, no cache, no network, works offline. A
// jar that cannot be read or written is reported and skipped — the instance is
// still created, because a missing extra mod is recoverable.
func InstallClientJars(o ApplyOptions, modsDir string, manifest *Manifest, ch Channels) map[string]any {
	out := map[string]any{"installed": []map[string]any{}, "skipped": []map[string]any{}}
	installedRows := []map[string]any{}
	skippedRows := []map[string]any{}

	for _, spec := range o.ClientJars {
		if ch.err() != nil {
			break
		}
		src := filepath.Join(o.AssetsDir, spec.File)
		buf, err := os.ReadFile(src)
		if err != nil {
			skippedRows = append(skippedRows, map[string]any{
				"title": spec.Title, "file": spec.File,
				"reason": "the bundled jar is missing from the launcher (" + err.Error() + ")",
			})
			ch.log("Mods : "+spec.Title+" was NOT installed — the launcher is missing its bundled "+spec.File+".", "warn")
			continue
		}
		entry := fsx.ScanModsFile(src, spec.File)
		if entry == nil || entry.ID == "" {
			skippedRows = append(skippedRows, map[string]any{
				"title": spec.Title, "file": spec.File, "reason": "the bundled jar is not a readable mod",
			})
			ch.log("Mods : "+spec.Title+" was NOT installed — the bundled "+spec.File+" is not a readable mod jar.", "warn")
			continue
		}
		if entry.Java != "" && o.JavaMajor > 0 && !JavaSatisfies(entry.Java, o.JavaMajor) {
			skippedRows = append(skippedRows, map[string]any{
				"title": spec.Title, "file": spec.File,
				"reason": "needs Java " + entry.Java + ", this instance runs Java " + strconv.Itoa(o.JavaMajor),
			})
			ch.log("Mods : "+spec.Title+" needs Java "+entry.Java+" but this instance runs Java "+
				strconv.Itoa(o.JavaMajor)+" — not installed.", "warn")
			continue
		}
		ch.note(Progress{"phase": "mods", "current": 0, "total": 1, "file": spec.File, "note": spec.Title})
		dest := filepath.Join(modsDir, spec.File)
		if err := writeBufferLocked(buf, dest); err != nil {
			skippedRows = append(skippedRows, map[string]any{"title": spec.Title, "file": spec.File, "reason": err.Error()})
			ch.log("Mods : "+spec.Title+" was NOT installed — "+err.Error()+".", "warn")
			continue
		}
		installedRows = append(installedRows, map[string]any{
			"file": spec.File, "title": spec.Title, "version": entry.Version, "id": entry.ID,
		})
		UpsertManifestJar(manifest, map[string]any{
			"slug": spec.Slug, "title": spec.Title, "file": spec.File,
			"version": entry.Version, "id": entry.ID, "bytes": len(buf),
		})
		suffix := ""
		if entry.Version != "" {
			suffix = " (v" + entry.Version + ")"
		}
		ch.log(fmt.Sprintf("Mods : %s installed → %s%s (%s, bundled).", spec.Title, spec.File, suffix, kb(len(buf))), "sys")
	}
	out["installed"] = installedRows
	out["skipped"] = skippedRows
	return out
}

func kb(bytes int) string {
	if bytes < 0 {
		return "absent"
	}
	n := (bytes + 512) / 1024
	if n < 1 {
		n = 1
	}
	return strconv.Itoa(n) + " KB"
}

/* ------------------------------ the pipeline ---------------------------- */

// Apply runs the whole pipeline and writes the manifest. It is called after the
// game files and the loader exist, before Java is bound.
func Apply(ctx context.Context, o ApplyOptions, ch Channels) (*Manifest, *ApplyReport, error) {
	ch.Ctx = ctx
	modsDir := filepath.Join(o.MCDir, "mods")
	workDir := filepath.Join(o.Root, ".fo-work")
	if err := os.MkdirAll(modsDir, 0o755); err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(workDir)

	manifest := BlankManifest(ManifestContext{
		InstanceID:    o.InstanceID,
		Mode:          o.Mode,
		MCVersion:     o.MCVersion,
		Loader:        o.Loader,
		LoaderVersion: o.LoaderVersion,
		JavaMajor:     o.JavaMajor,
	})
	for _, s := range o.Skipped {
		manifest.Skipped = append(manifest.Skipped, s)
	}
	// The JS pipeline stamps these on the manifest for a Tree Client install so
	// the profile size and the optional-pack choice survive into the file.
	if o.Mode == "treeclient" {
		manifest.Profile = o.ProfileMods
		manifest.Flashback = o.Flashback
	}
	report := &ApplyReport{Mode: o.Mode}

	fail := func(err error) (*Manifest, *ApplyReport, error) {
		if errors.Is(err, ErrCancelled) || (ctx != nil && ctx.Err() != nil) {
			manifest.Status = "cancelled"
			manifest.Error = "Download cancelled."
		} else {
			manifest.Status = "failed"
			manifest.Error = err.Error()
		}
		if _, werr := WriteManifest(o.MCDir, manifest); werr != nil {
			_ = werr
		}
		return manifest, report, err
	}

	if o.Mode == "optimized" || o.Mode == "treeclient" {
		ch.note(Progress{"phase": "pack", "current": 0, "total": 0, "file": "", "note": "resolving compatibility"})

		if o.Mode == "optimized" {
			manifest.FoundationName = "Fabulously Optimized"
			report.Foundation = InstallFoundation(ctx, o, o.MCDir, workDir, ch)
			manifest.Steps = append(manifest.Steps, map[string]any{
				"step": "foundation", "ok": report.Foundation != nil,
				"release": pickIf(report.Foundation != nil, toStr(report.Foundation["number"]), ""),
			})
			if report.Foundation != nil {
				manifest.Foundation = report.Foundation
			}
		}

		if err := ch.err(); err != nil {
			return fail(err)
		}
		e4, err := RemoveE4mc(modsDir, o.E4MCIDs, o.E4MCConfigs, ch)
		report.E4MC = e4
		if err != nil {
			return fail(err)
		}
		manifest.Steps = append(manifest.Steps, map[string]any{
			"step": "e4mc-removal", "ok": true, "removed": len(e4.Removed),
		})
		ret := RemoveRetired(modsDir, o.RetiredIDs, ch)
		report.Retired = ret
		manifest.Steps = append(manifest.Steps, map[string]any{
			"step": "retired-mods", "ok": true, "removed": len(ret.Removed),
		})

		if err := ch.err(); err != nil {
			return fail(err)
		}
		note := "additional mods"
		if o.Mode == "treeclient" {
			note = "Tree Client mods"
		}
		ch.note(Progress{"phase": "mods", "current": 0, "total": len(o.Extras), "file": "", "note": note})
		report.Extras = InstallExtras(ctx, modsDir, manifest, o.Extras, o.MCVersion, o.JavaMajor, ch)
		manifest.Steps = append(manifest.Steps, map[string]any{
			"step": "extras", "ok": true,
			"installed": len(toMapList(report.Extras["installed"])),
			"skipped":   len(toMapList(report.Extras["skipped"])),
		})
		for _, s := range toMapList(report.Extras["skipped"]) {
			manifest.Skipped = append(manifest.Skipped, s)
		}
		if err := ch.err(); err != nil {
			return fail(err)
		}
	}

	if o.Mode == "treeclient" {
		report.Client = InstallClientJars(o, modsDir, manifest, ch)
		installed := toMapList(report.Client["installed"])
		files := []string{}
		for _, row := range installed {
			files = append(files, toStr(row["file"]))
		}
		manifest.Steps = append(manifest.Steps, map[string]any{
			"step": "client-jars", "ok": len(installed) > 0,
			"installed": files, "skipped": toMapList(report.Client["skipped"]),
		})
	}

	// Record what is actually on disk, not just what this function asked for:
	// the foundation's ~50 jars have to appear in the manifest or update, verify
	// and rollback would be working blind.
	onDisk := fsx.ScanMods(modsDir)
	known := map[string]int{}
	for i, rec := range manifest.Mods {
		known[toStr(rec["file"])] = i
	}
	present := map[string]bool{}
	for _, m := range onDisk.Mods {
		present[m.File] = true
		if at, ok := known[m.File]; ok {
			rec := manifest.Mods[at]
			rec["modId"] = m.ID
			rec["modVersion"] = m.Version
			rec["java"] = m.Java
			continue
		}
		size := int64(0)
		if st, err := os.Stat(filepath.Join(modsDir, m.File)); err == nil {
			size = st.Size()
		}
		title := m.Name
		if title == "" {
			title = m.ID
		}
		manifest.Mods = append(manifest.Mods, map[string]any{
			"slug": "", "title": title, "file": m.File, "version": m.Version,
			"modId": m.ID, "versionId": "", "projectId": "", "bytes": size,
			"source": "foundation", "addedAt": time.Now().UnixMilli(),
			"as": "foundation", "state": "installed", "reason": "",
		})
	}
	for _, rec := range manifest.Mods {
		if !present[toStr(rec["file"])] && toStr(rec["state"]) == "installed" {
			rec["state"] = "absent"
		}
	}
	for _, u := range onDisk.Unreadable {
		manifest.Mods = append(manifest.Mods, map[string]any{
			"slug": "", "title": u, "file": u, "version": "", "modId": "",
			"versionId": "", "projectId": "", "bytes": 0, "source": "unknown",
			"addedAt": time.Now().UnixMilli(), "as": "corrupt", "state": "unreadable",
			"reason": "jar could not be parsed",
		})
	}

	report.Verification = Verify(o.MCDir, o.JavaMajor)
	if report.Verification.OK {
		manifest.Status = "verified"
	} else {
		manifest.Status = "installed-with-warnings"
	}
	manifest.ModsInstalled = report.Verification.JarCount
	manifest.Verification = map[string]any{
		"ok":       report.Verification.OK,
		"problems": report.Verification.Problems,
	}
	if _, err := WriteManifest(o.MCDir, manifest); err != nil {
		return manifest, report, err
	}
	return manifest, report, nil
}

func toMapList(v any) []map[string]any {
	if v == nil {
		return nil
	}
	if rows, ok := v.([]map[string]any); ok {
		return rows
	}
	return nil
}

/* -------------------------------- updates ------------------------------- */

// ApplyUpdates takes the newest compatible build for every mod the manifest
// knows, then swaps it transactionally: verify the new jar in temp, back up the
// old one, rename, restore the backup if the new jar fails its metadata checks.
func ApplyUpdates(ctx context.Context, mcDir string, manifest *Manifest, mcVersion string, javaMajor int, ch Channels) map[string]any {
	ch.Ctx = ctx
	modsDir := filepath.Join(mcDir, "mods")
	out := map[string]any{
		"checked": 0, "updated": []map[string]any{}, "unchanged": []string{}, "rolledBack": []string{},
	}
	updated := []map[string]any{}
	unchanged := []string{}
	rolledBack := []string{}
	checked := 0

	for _, entry := range manifest.Mods {
		if err := ch.err(); err != nil {
			break
		}
		slug := toStr(entry["slug"])
		if slug == "" || toStr(entry["as"]) == "dependency" {
			continue
		}
		checked++
		rows, err := modrinth.RawVersions(ctx, slug, mcVersion, "fabric")
		if err != nil {
			ch.log("Update : "+toStr(entry["title"])+" lookup failed ("+err.Error()+") — keeping "+
				toStr(entry["version"])+".", "warn")
			continue
		}
		picked := modrinth.Installable(rows, modrinth.FitOptions{
			GameVersion:      mcVersion,
			Loader:           "fabric",
			JavaMajor:        javaMajor,
			InstalledID:      toStr(entry["versionId"]),
			InstalledVersion: toStr(entry["version"]),
			InstalledFile:    toStr(entry["file"]),
		})
		if picked == nil || modrinth.PrimaryFileRaw(picked) == nil {
			unchanged = append(unchanged, slug)
			continue
		}
		file := modrinth.PrimaryFileRaw(picked)
		tmp := filepath.Join(modsDir, ".tmp-update-"+strconv.FormatInt(time.Now().UnixMilli(), 36))
		if _, err := modrinth.DownloadURL(ctx, toStr(file["url"]), tmp, modrinth.HashesOf(file), nil); err != nil {
			RemoveFileQuiet(tmp)
			ch.log("Update : "+toStr(entry["title"])+" download failed ("+err.Error()+") — keeping "+
				toStr(entry["version"])+".", "warn")
			continue
		}
		newName := filepath.Base(strings.ReplaceAll(toStr(file["filename"]), "\\", "/"))
		meta := fsx.ScanModsFile(tmp, newName)
		if meta == nil {
			RemoveFileQuiet(tmp)
			ch.log("Update : "+toStr(entry["title"])+" skipped (updated jar has no readable mod metadata).", "warn")
			continue
		}
		if meta.Java != "" && !JavaSatisfies(meta.Java, javaMajor) {
			RemoveFileQuiet(tmp)
			ch.log("Update : "+toStr(entry["title"])+" skipped (needs Java "+meta.Java+").", "warn")
			continue
		}
		backupName := ""
		oldPath := filepath.Join(modsDir, toStr(entry["file"]))
		if _, err := os.Stat(oldPath); err == nil {
			backupDir := filepath.Join(modsDir, BackupDir)
			if err := os.MkdirAll(backupDir, 0o755); err != nil {
				RemoveFileQuiet(tmp)
				continue
			}
			backupName = toStr(entry["file"]) + "." + strconv.FormatInt(time.Now().UnixMilli(), 36) + ".bak"
			if err := copyFile(oldPath, filepath.Join(backupDir, backupName)); err != nil {
				RemoveFileQuiet(tmp)
				continue
			}
			manifest.Backups[toStr(entry["file"])] = backupName
		}
		if err := os.Rename(tmp, filepath.Join(modsDir, newName)); err != nil {
			RemoveFileQuiet(tmp)
			ch.log("Update : "+toStr(entry["title"])+" skipped ("+err.Error()+").", "warn")
			continue
		}
		if newName != toStr(entry["file"]) {
			RemoveFileQuiet(oldPath)
		}
		manifest.Backups[newName] = backupName
		entry["file"] = newName
		entry["version"] = toStr(picked["version_number"])
		entry["versionId"] = toStr(picked["id"])
		if size, ok := file["size"]; ok {
			entry["bytes"] = size
		}
		entry["state"] = "updated"
		entry["source"] = "modrinth"
		updated = append(updated, map[string]any{
			"slug": slug, "from": toStr(picked["version_number"]), "title": toStr(entry["title"]),
		})
		ch.log("Update : "+toStr(entry["title"])+" → "+toStr(picked["version_number"]), "sys")
	}
	if checked >= 0 {
		out["checked"] = checked
		out["updated"] = updated
		out["unchanged"] = unchanged
		out["rolledBack"] = rolledBack
	}
	if _, err := WriteManifest(mcDir, manifest); err != nil {
		_ = err
	}
	return out
}

// Rollback restores every mod the manifest has a backup for. Used by the
// recovery action after a crash blamed on a recent change.
func Rollback(mcDir string, manifest *Manifest, ch Channels) []string {
	modsDir := filepath.Join(mcDir, "mods")
	restored := []string{}
	for name, bak := range manifest.Backups {
		if name == "" || strings.HasPrefix(name, "#") || bak == "" {
			continue
		}
		src := filepath.Join(modsDir, BackupDir, bak)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err := copyFile(src, filepath.Join(modsDir, name)); err == nil {
			restored = append(restored, name)
		}
	}
	if len(restored) > 0 {
		ch.log("Recovery : restored "+strconv.Itoa(len(restored))+" previous mod file(s).", "sys")
	}
	return restored
}

// manifestJSON is used by the hub's manifest channel to hand the raw record on
// without a second marshal round-trip through a typed struct.
func manifestJSON(m *Manifest) map[string]any {
	raw, err := json.Marshal(m)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return map[string]any{}
	}
	return out
}
