package hub

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/wailsapp/wails/v3/pkg/application"

	"treeclient/internal/inst"
	"treeclient/internal/jre"
	"treeclient/internal/lowspec"
	"treeclient/internal/mc"
	"treeclient/internal/modrinth"
	"treeclient/internal/provision"
	"treeclient/internal/resolver"
)

/* --------------------------------- routes ---------------------------------- */

func (h *Hub) addInstExtraRoutes() {
	r := h.routes

	r["inst:create"] = func(args []any) any { return h.instCreate(argMap(args, 0)) }
	r["inst:cancelCreate"] = func(args []any) any { h.cancelCreate(); return map[string]any{"ok": true} }
	r["inst:plan"] = func(args []any) any { return h.instPlan(argMap(args, 0)) }
	r["inst:optimizable"] = func(args []any) any { return h.instOptimizable() }
	r["inst:manifest"] = func(args []any) any { return h.instManifest(argMap(args, 0)) }
	r["inst:verify"] = func(args []any) any { return h.instVerify(argMap(args, 0)) }
	r["inst:prewarmVerify"] = func(args []any) any { return h.instPrewarmVerify(argMap(args, 0)) }
	r["inst:updateMods"] = func(args []any) any { return h.instUpdateMods(argMap(args, 0)) }
	r["inst:autoUpdateMods"] = func(args []any) any { return h.instAutoUpdateMods(argMap(args, 0)) }
	r["inst:pendingUpdates"] = func(args []any) any { return h.instPendingUpdates(argMap(args, 0)) }
	r["inst:rollback"] = func(args []any) any { return h.instRollback(argMap(args, 0)) }
	r["inst:repair"] = func(args []any) any { return h.repairInstance(argStr(args, 0)) }
	r["inst:verifyFiles"] = func(args []any) any { return h.instVerifyFiles(argMap(args, 0)) }
	r["inst:reset"] = func(args []any) any { return h.instReset(argMap(args, 0)) }
	r["inst:loaderOptions"] = func(args []any) any { return h.instLoaderOptions(argMap(args, 0)) }
	r["inst:setLoader"] = func(args []any) any { return h.instSetLoader(argMap(args, 0)) }
	r["inst:exportModpack"] = func(args []any) any { return h.instExportModpack(argStr(args, 0)) }
	r["inst:createModpack"] = func(args []any) any { return h.instCreateModpack(argMap(args, 0)) }
	r["inst:shortcut"] = func(args []any) any { return h.instShortcut(argMap(args, 0)) }
	r["inst:shortcutStatus"] = func(args []any) any { return h.instShortcutStatus(argMap(args, 0)) }

	r["loaders:versions"] = func(args []any) any {
		o := argMap(args, 0)
		rows, err := provision.ListForMc(context.Background(), s(o, "mcVersion"), s(o, "loader"))
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return rows
	}
	r["loaders:support"] = func(args []any) any {
		o := argMap(args, 0)
		return provision.Support(context.Background(), h.store.Root(), b(o, "fresh"))
	}}

/* ---------------------------- install slot -------------------------------- */

// ctxBegin claims the one install slot and returns its cancel function. A
// second caller gets nil, which every pipeline answers with
// "Another install is already running."
func (h *Hub) ctxBegin() (context.Context, context.CancelFunc, bool) {
	h.createMu.Lock()
	defer h.createMu.Unlock()
	if h.createAbort != nil {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.createAbort = cancel
	return ctx, cancel, true
}

func (h *Hub) ctxEnd(cancel context.CancelFunc) {
	h.createMu.Lock()
	h.createAbort = nil
	h.createMu.Unlock()
	cancel()
}

func (h *Hub) cancelCreate() {
	h.createMu.Lock()
	cancel := h.createAbort
	h.createMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// sharedCache is <root>/shared: the cross-instance download cache.
func (h *Hub) sharedCache() string { return filepath.Join(h.store.Root(), "shared") }

// provChannels routes provision progress onto the renderer's stream and carries
// the install's cancel context.
func (h *Hub) provChannels(op string, ctx context.Context) provision.Channels {
	return provision.Channels{
		Progress: func(p provision.Progress) { h.progress(op, map[string]any(p)) },
		Log: func(line, kind string) {
			h.progress(op, map[string]any{"phase": "log", "kind": orKind(kind), "file": line})
		},
		Ctx: ctx,
	}
}

// jreChannels is the same mapping for the runtime provisioner.
func (h *Hub) jreChannels(op string, ctx context.Context) jre.Channels {
	ch := h.channels(op)
	ch.Ctx = ctx
	return ch
}

/* ------------------------------ inst:create ------------------------------- */

// createModes are the three the sheet offers. "scratch" is the default so an
// instance is never given mods it did not ask for.
var createModes = map[string]bool{"scratch": true, "optimized": true, "treeclient": true}

func (h *Hub) instCreate(options map[string]any) any {
	ctx, cancel, ok := h.ctxBegin()
	if !ok {
		return map[string]any{"ok": false, "error": "Another install is already running."}
	}
	defer h.ctxEnd(cancel)

	mode := "scratch"
	if m := s(options, "mode"); createModes[m] {
		mode = m
	}
	version := s(options, "version")
	/* Tree Client's profile is built for exactly one game version on Fabric, so
	   the backend refuses anything else rather than creating an instance whose
	   mods cannot load. */
	if mode == "treeclient" {
		if version != resolver.TreeMCVersion {
			return map[string]any{"ok": false, "error": "Tree Client only supports Minecraft " +
				resolver.TreeMCVersion + " — pick the Tree Client version in the sheet."}
		}
		if l := s(options, "loader"); l != "" && l != "fabric" {
			return map[string]any{"ok": false, "error": "Tree Client runs on Fabric only."}
		}
	}
	if h.store.NameTaken(s(options, "name"), "") {
		shown := strings.TrimSpace(s(options, "name"))
		if len(shown) > 48 {
			shown = shown[:48]
		}
		return map[string]any{"ok": false, "error": "An instance named \"" + shown + "\" already exists."}
	}

	meta, err := h.store.Create(inst.CreateOptions{
		Name:    s(options, "name"),
		Version: version,
		Loader:  s(options, "loader"),
		Icon:    options["icon"],
	})
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	id := toString(meta["id"])
	meta["mode"] = mode

	// The optimization pipeline is Fabric-only (Fabulously Optimized ships
	// Fabric), so a mode that needs it never silently runs on another loader.
	loaderNow := toString(meta["loader"])
	if (mode == "optimized" || mode == "treeclient") && loaderNow != "fabric" && loaderNow != "quilt" {
		meta["loader"] = "fabric"
		loaderNow = "fabric"
	}

	op := "inst-create"
	mcDir := h.store.MinecraftDir(id)
	entry := manifestEntryFrom(options["entry"])

	result, err := provision.InstallVersion(ctx, mcDir, toString(meta["version"]), entry, h.provChannels(op, ctx), h.sharedCache())
	if err == nil && ctx.Err() != nil {
		err = errCancelled
	}
	if err != nil {
		h.store.Remove(id)
		return map[string]any{"ok": false, "cancelled": errors.Is(err, errCancelled), "error": cancelMessage(err)}
	}

	mcVersion := toString(meta["version"])
	meta["baseVersion"] = mcVersion

	// Install the real mod loader so Fabric/Quilt instances don't run vanilla.
	switch loaderNow {
	case "fabric", "quilt":
		lr, lerr := provision.Install(ctx, mcDir, mcVersion, loaderNow, h.provChannels(op, ctx), s(options, "loaderVersion"), "")
		if lerr != nil {
			if ctx.Err() != nil {
				h.store.Remove(id)
				return map[string]any{"ok": false, "cancelled": true, "error": "Cancelled."}
			}
			h.progress(op, map[string]any{"phase": "log", "kind": "warn",
				"file": "Loader install failed (" + lerr.Error() + ") — continuing with the vanilla client."})
		} else {
			meta["version"] = lr.VersionID
			meta["loaderVersion"] = lr.LoaderVersion
		}
	case "forge":
		lr, lerr := h.installForge(ctx, op, mcDir, mcVersion, s(options, "loaderVersion"), "")
		if lerr != nil {
			h.store.Remove(id)
			return map[string]any{"ok": false, "cancelled": errors.Is(lerr, errCancelled),
				"error": "Forge install failed (" + lerr.Error() + ")."}
		}
		meta["version"] = lr.VersionID
		meta["loaderVersion"] = lr.LoaderVersion
	case "neoforge":
		lr, lerr := h.installNeoForge(ctx, op, mcDir, mcVersion, s(options, "loaderVersion"))
		if lerr != nil {
			h.store.Remove(id)
			return map[string]any{"ok": false, "cancelled": errors.Is(lerr, errCancelled),
				"error": "NeoForge install failed (" + lerr.Error() + ")."}
		}
		meta["version"] = lr.VersionID
		meta["loaderVersion"] = lr.LoaderVersion
	}

	if ctx.Err() != nil {
		h.store.Remove(id)
		return map[string]any{"ok": false, "cancelled": true, "error": "Cancelled."}
	}

	// Java first: the optimization pipeline needs to know which runtime the mods
	// will actually run on so it can reject jars that need another one.
	baselineMajor := result.JavaMajor
	if baselineMajor == 0 {
		baselineMajor = jre.GuessMajor(toString(meta["version"]))
	}
	wantedMajor := baselineMajor
	if mode != "scratch" {
		wantedMajor = resolver.PlanJava(mcVersion, nil).Chosen
	}
	actualMajor := wantedMajor
	javaPath, jerr := jre.Ensure(h.store.Root(), wantedMajor, h.jreChannels(op, ctx))
	if jerr == nil {
		meta["javaPath"] = javaPath
		if m := reJavaMajor.FindStringSubmatch(javaPath); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				actualMajor = n
			}
		}
		if actualMajor != wantedMajor {
			h.progress(op, map[string]any{"phase": "log", "kind": "warn", "file": "Java " +
				strconv.Itoa(wantedMajor) + " was not available — this instance runs Java " + strconv.Itoa(actualMajor) + "."})
		}
	} else {
		if ctx.Err() != nil {
			h.store.Remove(id)
			return map[string]any{"ok": false, "cancelled": true, "error": "Cancelled."}
		}
		h.progress(op, map[string]any{"phase": "log", "kind": "warn", "file": "Java provisioning skipped: " + jerr.Error()})
		meta["javaPath"] = ""
		actualMajor = baselineMajor
	}
	meta["javaMajor"] = actualMajor
	meta["javaBaseline"] = baselineMajor

	// Optimization pipeline (foundation, e4mc removal, extras, verification).
	var manifest *provision.Manifest
	if mode != "scratch" {
		// Tree Client has its own pinned 1.21.11 Fabric list with no foundation;
		// optimized resolves through the FO catalog instead.
		var plan map[string]any
		if mode == "treeclient" {
			plan = resolver.ResolveTree(mcVersion, resolver.TreeOptions{
				Flashback: b(options, "flashback"),
				JavaMajor: actualMajor,
				Ctx:       ctx,
			})
		} else {
			plan = resolver.Resolve(ctx, mcVersion, "fabric")
		}
		applyOpts := h.applyOptions(id, mode, mcVersion, toString(meta["loaderVersion"]), actualMajor, plan, b(options, "flashback"))
		m, report, aerr := provision.Apply(ctx, applyOpts, h.provChannels(op, ctx))
		if aerr != nil {
			if ctx.Err() != nil || errors.Is(aerr, provision.ErrCancelled) || errors.Is(aerr, errCancelled) {
				h.store.Remove(id)
				return map[string]any{"ok": false, "cancelled": true, "error": "Cancelled."}
			}
			h.store.Remove(id)
			return map[string]any{"ok": false, "error": "Optimization install failed: " + aerr.Error()}
		}
		manifest = m
		if f := m.Foundation; f != nil {
			meta["foundation"] = toString(f["number"])
		} else {
			meta["foundation"] = ""
		}
		meta["modsInstalled"] = m.ModsInstalled
		meta["installStatus"] = m.Status
		for _, rec := range m.Mods {
			file := toString(rec["file"])
			if file == "" {
				continue
			}
			inst.RecordContent(mcDir, "mods", map[string]any{
				"slug":           firstNonEmpty(toString(rec["slug"]), toString(rec["modId"]), file),
				"title":          firstNonEmpty(toString(rec["title"]), file),
				"filename":       file,
				"version_number": toString(rec["version"]),
				"version_id":     toString(rec["versionId"]),
				"gameVersion":    mcVersion,
				"loader":         "fabric",
				"source":         firstNonEmpty(toString(rec["source"]), "modrinth"),
			})
		}
		high := []provision.Problem{}
		if report != nil {
			for _, p := range report.Verification.Problems {
				if p.Level == "high" {
					high = append(high, p)
				}
			}
		}
		if len(high) > 0 {
			h.progress(op, map[string]any{"phase": "log", "kind": "warn",
				"file": "Verify : " + strconv.Itoa(len(high)) + " incompatibility problem(s) found — see the instance manifest."})
			for i, p := range high {
				if i >= 6 {
					break
				}
				h.progress(op, map[string]any{"phase": "log", "kind": "warn", "file": "Verify : " + p.Text})
			}
		} else {
			jars := 0
			if report != nil {
				jars = report.Verification.JarCount
			}
			h.progress(op, map[string]any{"phase": "log", "kind": "sys",
				"file": "Verify : " + strconv.Itoa(jars) + " jars checked, no blocking incompatibilities."})
		}
	} else {
		blank := h.blankManifest(id, "scratch", mcVersion, loaderNow, toString(meta["loaderVersion"]), actualMajor)
		blank.Status = "clean"
		blank.ModsInstalled = 0
		manifest, _ = provision.WriteManifest(mcDir, blank)
	}

	// Performance toggles only — video settings stay at Minecraft's defaults.
	h.applyPerf(op, mcDir)
	_ = h.store.WriteMeta(meta)

	return map[string]any{
		"ok":       true,
		"instance": meta,
		"summary":  result,
		"manifest": manifest,
	}
}

// reJavaMajor reads the runtime folder name the provisioner writes
// (…/runtimes/java-21…), which is how the actual major is proved.
var reJavaMajor = regexp.MustCompile(`java-(\d+)`)

var errCancelled = errors.New("Cancelled.")

func cancelMessage(err error) string {
	if err == nil {
		return "Cancelled."
	}
	if errors.Is(err, errCancelled) || errors.Is(err, provision.ErrCancelled) || errors.Is(err, context.Canceled) {
		return "Cancelled."
	}
	return err.Error()
}

func manifestEntryFrom(v any) provision.ManifestEntry {
	m, _ := v.(map[string]any)
	return provision.ManifestEntry{
		ID:          s(m, "id"),
		Type:        s(m, "type"),
		ReleaseTime: s(m, "releaseTime"),
		URL:         s(m, "url"),
	}
}

// blankManifest builds the empty record a scratch instance carries.
func (h *Hub) blankManifest(id, mode, mcVersion, loader, loaderVersion string, javaMajor int) *provision.Manifest {
	return provision.BlankManifest(provision.ManifestContext{
		InstanceID:    id,
		Mode:          mode,
		MCVersion:     mcVersion,
		Loader:        loader,
		LoaderVersion: loaderVersion,
		JavaMajor:     javaMajor,
	})
}

// applyOptions assembles the pipeline input from a resolver plan. provision
// cannot import resolver (that would cycle), so the hub does the translation.
func (h *Hub) applyOptions(id, mode, mcVersion, loaderVersion string, javaMajor int, plan map[string]any, flashback bool) provision.ApplyOptions {
	o := provision.ApplyOptions{
		InstanceID:    id,
		Mode:          mode,
		MCVersion:     mcVersion,
		Loader:        "fabric",
		LoaderVersion: loaderVersion,
		JavaMajor:     javaMajor,
		MCDir:         h.store.MinecraftDir(id),
		Root:          h.store.Root(),
		Flashback:     flashback,
		E4MCIDs:       resolver.E4MCIDs,
		RetiredIDs:    resolver.RetiredIDs,
		E4MCConfigs:   resolver.E4MCConfigs,
		AssetsDir:     h.assets,
	}
	// The JS pipeline installs installable.concat(covered): a mod the FO
	// foundation may already ship is still resolved, and InstallExtras skips it
	// against what is on disk a moment later.
	if list, ok := plan["installable"].([]map[string]any); ok {
		o.Extras = append(o.Extras, list...)
	}
	if list, ok := plan["covered"].([]map[string]any); ok {
		o.Extras = append(o.Extras, list...)
	}
	if list, ok := plan["skipped"].([]map[string]any); ok {
		o.Skipped = list
	}
	if plan["fo"] != nil {
		if rel, ok := plan["fo"].(*resolver.Release); ok && rel != nil {
			o.Foundations = h.foundationsFor(mcVersion, rel)
			o.ProfileMods = len(resolver.ExtraMods)
		}
	}
	if mode == "treeclient" {
		o.ClientJars = []provision.ClientJar{
			{Title: "Tree Client", Slug: "tree-client", File: "Tree.Client.jar"},
		}
		o.ProfileMods = len(resolver.TreeClientMods)
	}
	if n := int(f(plan, "mods")); n > 0 {
		o.ProfileMods = n
	}
	return o
}

// foundationsFor builds the candidate list newest-first: the release the plan
// already picked, then any other release that declares the same game version.
func (h *Hub) foundationsFor(mcVersion string, picked *resolver.Release) []provision.FoundationCandidate {
	out := []provision.FoundationCandidate{candidateOf(*picked)}
	rest, err := resolver.FoReleases(context.Background())
	if err != nil {
		return out
	}
	for _, rel := range rest {
		if rel.VersionID == picked.VersionID {
			continue
		}
		if !containsStr(rel.GameVersions, mcVersion) {
			continue
		}
		out = append(out, candidateOf(rel))
	}
	return out
}

func candidateOf(rel resolver.Release) provision.FoundationCandidate {
	cand := provision.FoundationCandidate{
		VersionID: rel.VersionID,
		Number:    rel.Number,
		URL:       toString(rel.File["url"]),
		Filename:  toString(rel.File["filename"]),
		Size:      toInt64(rel.File["size"]),
	}
	if hashes, ok := rel.File["hashes"].(map[string]any); ok {
		cand.SHA512 = toString(hashes["sha512"])
	}
	return cand
}

func containsStr(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// installForge runs the official installer with a Java it accepts. An installer
// that cannot be fetched is fatal — a Forge instance silently downgraded to
// vanilla would start and then crash on every mod.
func (h *Hub) installForge(ctx context.Context, op, mcDir, mcVersion, wanted, javaPath string) (*provision.LoaderResult, error) {
	gameMajor := jre.GuessMajor(mcVersion)
	ijMajor := provision.ForgeInstallerJava(mcVersion, gameMajor)
	ipath := javaPath
	if ipath == "" {
		p, err := jre.Ensure(h.store.Root(), ijMajor, h.jreChannels(op, ctx))
		if err != nil {
			if ctx.Err() != nil {
				return nil, errCancelled
			}
			return nil, err
		}
		ipath = p
	}
	lr, err := provision.InstallForge(ctx, mcDir, mcVersion, h.provChannels(op, ctx), wanted, ipath)
	if err != nil && ctx.Err() != nil {
		return nil, errCancelled
	}
	return lr, err
}

func (h *Hub) installNeoForge(ctx context.Context, op, mcDir, mcVersion, wanted string) (*provision.LoaderResult, error) {
	gameMajor := jre.GuessMajor(mcVersion)
	ijMajor := provision.ForgeInstallerJava(mcVersion, gameMajor)
	ipath, err := jre.Ensure(h.store.Root(), ijMajor, h.jreChannels(op, ctx))
	if err != nil {
		if ctx.Err() != nil {
			return nil, errCancelled
		}
		return nil, err
	}
	lr, err := provision.InstallNeoForge(ctx, mcDir, mcVersion, h.provChannels(op, ctx), wanted, ipath)
	if err != nil && ctx.Err() != nil {
		return nil, errCancelled
	}
	return lr, err
}

// applyPerf writes the low-spec presets and reports what it touched.
func (h *Hub) applyPerf(op, mcDir string) []string {
	return lowspec.Apply(mcDir, lowspec.Options{
		Lang: h.configuredLanguage(),
		Log: func(line, kind string) {
			h.progress(op, map[string]any{"phase": "log", "kind": orKind(kind), "file": line})
		},
	})
}

/* -------------------------------- inst:plan -------------------------------- */

func (h *Hub) instPlan(opts map[string]any) any {
	mcVersion := s(opts, "mcVersion")
	if mcVersion == "" {
		return map[string]any{"ok": false, "error": "Pick a version first."}
	}
	mode := "optimized"
	if s(opts, "mode") == "treeclient" {
		mode = "treeclient"
	}
	ctx := context.Background()
	var plan map[string]any
	if mode == "treeclient" {
		plan = resolver.ResolveTree(mcVersion, resolver.TreeOptions{
			Flashback: b(opts, "flashback"),
			JavaMajor: int(f(opts, "javaMajor")),
			Ctx:       ctx,
		})
	} else {
		plan = resolver.Resolve(ctx, mcVersion, firstNonEmpty(s(opts, "loader"), "fabric"))
	}
	if msg := toString(plan["error"]); msg != "" && plan["fo"] == nil && mode != "treeclient" {
		// A dead catalog is still a plan: the sheet shows why nothing fits.
		h.progress("inst-plan", map[string]any{"phase": "log", "kind": "warn", "file": msg})
	}

	foundation := any(nil)
	if fo, ok := plan["fo"].(*resolver.Release); ok && fo != nil {
		foundation = map[string]any{"number": fo.Number, "title": resolver.FOTitle}
	}
	installable := []map[string]any{}
	if list, ok := plan["installable"].([]map[string]any); ok {
		for _, e := range list {
			version := ""
			if v, ok := e["version"].(map[string]any); ok {
				version = toString(v["number"])
			}
			installable = append(installable, map[string]any{
				"slug": toString(e["slug"]), "title": toString(e["title"]), "version": version,
			})
		}
	}
	covered := []map[string]any{}
	if list, ok := plan["covered"].([]map[string]any); ok {
		for _, e := range list {
			covered = append(covered, map[string]any{"slug": toString(e["slug"]), "title": toString(e["title"])})
		}
	}
	skipped := []map[string]any{}
	if list, ok := plan["skipped"].([]map[string]any); ok {
		for _, e := range list {
			skipped = append(skipped, map[string]any{
				"slug": toString(e["slug"]), "title": toString(e["title"]), "reason": toString(e["reason"]),
			})
		}
	}
	javaPlan, _ := plan["java"].(resolver.JavaPlan)
	optional := plan["optional"]
	if optional == nil {
		optional = []map[string]any{}
	}
	modCount := len(resolver.ExtraMods)
	if mode == "treeclient" {
		modCount = len(resolver.TreeClientMods)
	}
	return map[string]any{
		"ok":                 true,
		"mode":               mode,
		"mcVersion":          toString(plan["mcVersion"]),
		"optimizedAvailable": b(plan, "optimizedAvailable"),
		"foundation":         foundation,
		"loaderVersion":      plan["loaderVersion"],
		"java":               javaPlan,
		"installable":        installable,
		"covered":            covered,
		"skipped":            skipped,
		"modCount":           modCount,
		"optional":           optional,
		"flashback":          b(plan, "flashback"),
	}
}

func (h *Hub) instOptimizable() any {
	versions, err := resolver.FoSupportedVersions(context.Background())
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error(), "versions": []string{}}
	}
	return map[string]any{"ok": true, "versions": versions}
}

/* ------------------------------ verify / meta ------------------------------ */

func (h *Hub) instManifest(opts map[string]any) any {
	dir := h.store.MinecraftDir(s(opts, "id"))
	m := provision.ReadManifest(dir)
	if m == nil {
		return map[string]any{"ok": false, "error": "This instance has no installation manifest."}
	}
	return map[string]any{"ok": true, "manifest": m}
}

func (h *Hub) instVerify(opts map[string]any) any {
	id := s(opts, "id")
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	dir := h.store.MinecraftDir(id)
	report := provision.Verify(dir, int(f(meta, "javaMajor")))
	manifest := provision.ReadManifest(dir)
	mode := "scratch"
	if manifest != nil {
		mode = manifest.Mode
	} else if m := toString(meta["mode"]); m != "" {
		mode = m
	}
	foundation := ""
	if manifest != nil && manifest.Foundation != nil {
		foundation = toString(manifest.Foundation["number"])
	}
	changed := []string{}
	if manifest != nil {
		for _, rec := range manifest.Mods {
			if toString(rec["state"]) == "updated" {
				changed = append(changed, toString(rec["title"]))
			}
		}
	}
	return map[string]any{
		"ok": true, "report": report, "mode": mode, "foundation": foundation, "changed": changed,
	}
}

func (h *Hub) instPrewarmVerify(opts map[string]any) any {
	id := s(opts, "id")
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	started := time.Now()
	report := provision.Verify(h.store.MinecraftDir(id), int(f(meta, "javaMajor")))
	return map[string]any{
		"ok":       true,
		"ms":       time.Since(started).Milliseconds(),
		"jarCount": report.JarCount,
		"problems": len(report.Problems),
	}
}

/* ------------------------------ mod updating ------------------------------- */

func (h *Hub) instUpdateMods(opts map[string]any) any {
	id := s(opts, "id")
	ctx, cancel, ok := h.ctxBegin()
	if !ok {
		return map[string]any{"ok": false, "error": "Another install is already running."}
	}
	defer h.ctxEnd(cancel)

	dir := h.store.MinecraftDir(id)
	meta := h.store.ReadMeta(id)
	manifest := provision.ReadManifest(dir)
	if meta == nil || manifest == nil {
		return map[string]any{"ok": false, "error": "No installation manifest for this instance."}
	}
	mcVersion := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
	res := provision.ApplyUpdates(ctx, dir, manifest, mcVersion, int(f(meta, "javaMajor")), h.provChannels("inst-create", ctx))
	if ctx.Err() != nil {
		return map[string]any{"ok": false, "cancelled": true}
	}
	if errors.Is(res["error"].(error), provision.ErrCancelled) {
		return map[string]any{"ok": false, "cancelled": true}
	}
	if _, err := provision.WriteManifest(dir, manifest); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "result": res}
}

func (h *Hub) instPendingUpdates(opts map[string]any) any {
	scope := h.updateScope(s(opts, "id"))
	if scope == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	entries, _ := scope["entries"].([]map[string]any)
	if len(entries) == 0 {
		return map[string]any{"ok": true, "checked": 0, "items": []any{}, "held": []any{}}
	}
	found := map[string]any{}
	func() {
		defer func() { _ = recover() }()
		found = h.checkContentUpdates(context.Background(), toString(scope["id"]), nil)
	}()
	mcRoot := toString(scope["mcRoot"])
	heldNotes := inst.ReadHeldUpdates(mcRoot)
	items := []map[string]any{}
	held := []map[string]any{}
	for _, e := range entries {
		typ := toString(e["type"])
		filename := toString(e["filename"])
		u := mapAt(mapAt(found, typ), filename)
		if u == nil || !b(u, "hasUpdate") {
			continue
		}
		slug := toString(e["slug"])
		latest := toString(u["latest_version"])
		if note := mapAt(heldNotes, inst.HeldKey(slug, latest)); note != nil {
			held = append(held, map[string]any{
				"filename": filename, "title": firstNonEmpty(toString(e["title"]), filename),
				"slug": slug, "type": typ, "from": toString(e["version_number"]),
				"to": latest, "reason": firstNonEmpty(toString(note["reason"]), "held back"),
			})
			continue
		}
		items = append(items, map[string]any{
			"filename": filename, "title": firstNonEmpty(toString(e["title"]), filename),
			"slug": slug, "type": typ, "from": toString(e["version_number"]), "to": latest,
		})
	}
	return map[string]any{"ok": true, "checked": len(entries), "items": items, "held": held}
}

// instAutoUpdateMods updates every tracked file whose newer build is proven not
// to break the instance, then verifies the real directory.
func (h *Hub) instAutoUpdateMods(opts map[string]any) any {
	id := s(opts, "id")
	ctx, cancel, ok := h.ctxBegin()
	if !ok {
		return map[string]any{"ok": false, "error": "Another install is already running."}
	}
	defer h.ctxEnd(cancel)

	scope := h.updateScope(id)
	if scope == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	op := "mod-update"
	mcRoot := toString(scope["mcRoot"])
	mcVersion := toString(scope["baseVersion"])
	javaMajor := int(f(scope["meta"].(map[string]any), "javaMajor"))
	entries, _ := scope["entries"].([]map[string]any)

	updated := []map[string]any{}
	restored := []map[string]any{}
	skipped := []map[string]any{}
	failed := []map[string]any{}
	verified := true
	problems := []provision.Problem{}

	manifest := provision.ReadManifest(mcRoot)
	if manifest == nil {
		return map[string]any{"ok": false, "error": "No installation manifest for this instance."}
	}

	h.progress(op, map[string]any{"phase": "log", "kind": "sys", "file": "Update : checking " +
		strconv.Itoa(len(entries)) + " tracked file(s) (mods, textures, shaders, datapacks)."})
	found := map[string]any{}
	if len(entries) > 0 {
		h.progress(op, map[string]any{"phase": "scan", "current": 0, "total": len(entries), "file": ""})
		found = h.checkContentUpdates(ctx, id, func(done, total int) {
			h.progress(op, map[string]any{"phase": "scan", "current": done, "total": total, "file": ""})
		})
	}

	heldNotes := inst.ReadHeldUpdates(mcRoot)
	pending := []map[string]any{}
	for _, e := range entries {
		typ := toString(e["type"])
		filename := toString(e["filename"])
		u := mapAt(mapAt(found, typ), filename)
		if u == nil || !b(u, "hasUpdate") {
			continue
		}
		slug := toString(e["slug"])
		latest := toString(u["latest_version"])
		if note := mapAt(heldNotes, inst.HeldKey(slug, latest)); note != nil {
			skipped = append(skipped, map[string]any{
				"title": firstNonEmpty(toString(e["title"]), filename), "slug": slug, "type": typ,
				"from": toString(e["version_number"]), "to": latest,
				"reason": firstNonEmpty(toString(note["reason"]), "held back"),
			})
			continue
		}
		pending = append(pending, e)
	}
	if len(entries) > 0 {
		h.progress(op, map[string]any{"phase": "scan", "current": len(entries), "total": len(entries), "file": ""})
	}

	if len(pending) == 0 {
		h.recordHeld(mcRoot, skipped, nil, nil)
		h.progress(op, map[string]any{"phase": "done", "current": len(entries), "total": len(entries)})
		return map[string]any{
			"ok": true, "checked": len(entries), "updated": []any{}, "restored": []any{},
			"skipped": skipped, "failed": []any{}, "verified": true,
			"problems": []any{}, "nothingToDo": true,
		}
	}

	// Mods go through the dependency/Java simulation; the pack types are swapped
	// file-for-file by the same updater the Downloaded tab uses.
	modPending := false
	direct := []map[string]any{}
	for _, e := range pending {
		if toString(e["type"]) == "mods" {
			modPending = true
			continue
		}
		direct = append(direct, e)
	}

	if modPending {
		h.progress(op, map[string]any{"phase": "log", "kind": "sys", "file": "Update : verifying the current mods before moving anything."})
		res := provision.ApplyUpdates(ctx, mcRoot, manifest, mcVersion, javaMajor, h.provChannels(op, ctx))
		if ctx.Err() != nil {
			h.progress(op, map[string]any{"phase": "log", "kind": "warn", "file": "Update cancelled — files already updated stay updated."})
			return map[string]any{"ok": false, "cancelled": true, "updated": updated}
		}
		if rows, ok := res["updated"].([]map[string]any); ok {
			for _, row := range rows {
				updated = append(updated, map[string]any{
					"type": "mods", "filename": toString(row["filename"]), "previous": toString(row["previous"]),
					"slug": toString(row["slug"]), "title": firstNonEmpty(toString(row["title"]), toString(row["filename"])),
					"from": toString(row["from"]), "to": toString(row["to"]),
				})
			}
		}
		if list, ok := res["rolledBack"].([]string); ok {
			for _, name := range list {
				restored = append(restored, map[string]any{"type": "mods", "filename": name, "title": name})
			}
		}
		if flag, ok := res["verified"].(bool); ok {
			verified = flag
		}
		if list, ok := res["problems"].([]provision.Problem); ok {
			problems = list
		}
		_, _ = provision.WriteManifest(mcRoot, manifest)
	}

	n := 0
	for _, e := range direct {
		if ctx.Err() != nil {
			h.progress(op, map[string]any{"phase": "log", "kind": "warn", "file": "Update cancelled — files already updated stay updated."})
			return map[string]any{"ok": false, "cancelled": true, "updated": updated}
		}
		n++
		typ := toString(e["type"])
		filename := toString(e["filename"])
		h.progress(op, map[string]any{"phase": "apply", "current": n, "total": len(direct),
			"file": firstNonEmpty(toString(e["title"]), filename)})
		r := h.updateOneContent(id, typ, filename)
		if b(r, "ok") && !b(r, "upToDate") {
			updated = append(updated, map[string]any{
				"filename": toString(r["filename"]), "previous": filename,
				"slug": toString(e["slug"]), "title": firstNonEmpty(toString(e["title"]), toString(r["filename"])),
				"from": toString(e["version_number"]), "to": toString(r["version"]), "type": typ,
			})
			h.progress(op, map[string]any{"phase": "log", "kind": "sys", "file": "Update : " +
				firstNonEmpty(toString(e["title"]), filename) + " → " + firstNonEmpty(toString(r["version"]), toString(r["filename"])) + "."})
			continue
		}
		if b(r, "ok") {
			continue
		}
		reason := firstNonEmpty(toString(r["error"]), "update failed")
		failed = append(failed, map[string]any{"title": firstNonEmpty(toString(e["title"]), filename), "type": typ, "reason": reason})
		h.progress(op, map[string]any{"phase": "log", "kind": "err", "file": "Update : " +
			firstNonEmpty(toString(e["title"]), filename) + " could not be updated (" + reason + ") — kept the installed file."})
	}

	h.recordHeld(mcRoot, skipped, restored, updated)
	h.progress(op, map[string]any{"phase": "done", "current": len(entries), "total": len(entries)})

	high := []provision.Problem{}
	if !verified {
		for _, p := range problems {
			if p.Level == "high" {
				high = append(high, p)
			}
		}
	}
	return map[string]any{
		"ok": verified, "checked": len(entries), "updated": updated, "restored": restored,
		"skipped": skipped, "failed": failed, "problems": high, "verified": verified,
	}
}

// recordHeld remembers the refusals, not the accidents: a build that would break
// this instance is noted so the gate stops offering it, while a corrupt download
// is left to retry.
func (h *Hub) recordHeld(mcRoot string, skipped, restored, applied []map[string]any) {
	refused := []map[string]any{}
	for _, s := range skipped {
		reason := toString(s["reason"])
		if strings.Contains(strings.ToLower(reason), "would break this instance") ||
			strings.Contains(strings.ToLower(reason), "needs java") {
			refused = append(refused, map[string]any{
				"slug": toString(s["slug"]), "title": toString(s["title"]), "to": toString(s["to"]), "reason": reason,
			})
		}
	}
	for _, r := range restored {
		refused = append(refused, map[string]any{
			"slug": toString(r["slug"]), "title": toString(r["title"]), "to": toString(r["to"]),
			"reason": "introduced a problem, so the previous version was restored",
		})
	}
	for _, a := range applied {
		inst.ClearHeldUpdate(mcRoot, toString(a["slug"]), toString(a["to"]))
	}
	if len(refused) > 0 {
		inst.RecordHeldUpdates(mcRoot, refused)
	}
}

func (h *Hub) instRollback(opts map[string]any) any {
	dir := h.store.MinecraftDir(s(opts, "id"))
	manifest := provision.ReadManifest(dir)
	if manifest == nil {
		return map[string]any{"ok": false, "error": "No installation manifest for this instance."}
	}
	restored := provision.Rollback(dir, manifest, provision.Channels{})
	manifest.Status = "rolled-back"
	_, _ = provision.WriteManifest(dir, manifest)
	return map[string]any{"ok": true, "restored": restored}
}

/* --------------------------------- repair ---------------------------------- */

// inspectInstanceFiles reports what is actually missing right now, from the
// version metadata, the library list, the asset index and the content registry.
func (h *Hub) inspectInstanceFiles(id string) map[string]any {
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	mcRoot := h.store.MinecraftDir(id)
	missing := []map[string]any{}
	out := map[string]any{"ok": true, "id": id, "name": toString(meta["name"]), "missing": missing, "size": int64(0)}

	resolved, err := mc.ResolveVersion(mcRoot, toString(meta["version"]))
	if err != nil {
		missing = append(missing, map[string]any{"kind": "version", "detail": "version metadata unreadable: " + err.Error()})
		out["missing"] = missing
		return out
	}
	jar := mc.GameJarPath(mcRoot, resolved)
	if _, err := os.Stat(jar); err != nil {
		missing = append(missing, map[string]any{"kind": "jar", "detail": "Minecraft " + mcVersionOf(resolved, meta) + " client jar"})
	}
	if resolved.MainClass == "" {
		missing = append(missing, map[string]any{"kind": "mainClass", "detail": "no main class in version metadata"})
	}
	libs := mc.CollectLibraries(mcRoot, resolved)
	if len(libs.Missing) > 0 {
		missing = append(missing, map[string]any{"kind": "libraries",
			"detail": strconv.Itoa(len(libs.Missing)) + " of " + strconv.Itoa(len(libs.CP)+len(libs.Missing)) + " library files"})
	}
	assetIndex := ""
	if resolved.AssetIndex != nil {
		assetIndex = resolved.AssetIndex.ID
	}
	if assetIndex != "" {
		if _, err := os.Stat(filepath.Join(mcRoot, "assets", "indexes", assetIndex+".json")); err != nil {
			missing = append(missing, map[string]any{"kind": "assets", "detail": "asset index " + assetIndex + ".json"})
		}
	}

	reg := inst.ReadRegistry(mcRoot)
	for _, t := range inst.ContentTypes {
		dir := h.store.ContentDir(id, t)
		for _, entry := range contentBucket(reg, t) {
			name := toString(entry["filename"])
			if name == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				missing = append(missing, map[string]any{"kind": "content",
					"detail": firstNonEmpty(toString(entry["title"]), name) + " (" + t + ")"})
			}
		}
	}
	// Total folder size, computed the same walk the UI displays.
	var total int64
	_ = filepath.Walk(mcRoot, func(_ string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		total += info.Size()
		return nil
	})
	out["size"] = total
	out["missing"] = missing
	return out
}

func mcVersionOf(v *mc.Resolved, meta map[string]any) string {
	if v.SourceVersion != "" {
		return v.SourceVersion
	}
	return toString(meta["version"])
}

// repairInstance re-downloads whatever an instance is missing: version JSON,
// client jar, libraries, assets and loader profile.
func (h *Hub) repairInstance(id string) map[string]any {
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	mcRoot := h.store.MinecraftDir(id)
	base := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
	op := "inst-admin"
	logLine := func(line, kind string) {
		h.logLine("repair", orKind(kind), line)
		h.progress(op, map[string]any{"phase": "log", "kind": orKind(kind), "file": line})
	}

	entry, err := h.versionEntry(base)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	logLine("Repairing \""+toString(meta["name"])+"\" — missing files will be re-downloaded…", "sys")
	if _, err := provision.InstallVersion(context.Background(), mcRoot, base, *entry,
		provision.Channels{Log: logLine}, h.sharedCache()); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}

	switch toString(meta["loader"]) {
	case "fabric", "quilt":
		if _, lerr := provision.Install(context.Background(), mcRoot, base, toString(meta["loader"]),
			provision.Channels{Log: logLine}, toString(meta["loaderVersion"]), ""); lerr != nil {
			logLine("Loader repair: "+lerr.Error(), "warn")
		}
	case "forge":
		// Legacy installers reuse the instance JVM when it is still on disk.
		javaPath := toString(meta["javaPath"])
		if javaPath != "" {
			if _, err := os.Stat(javaPath); err != nil {
				javaPath = ""
			}
		}
		if _, lerr := h.installForge(context.Background(), op, mcRoot, base, toString(meta["loaderVersion"]), javaPath); lerr != nil {
			logLine("Loader repair: "+lerr.Error(), "warn")
		}
	}

	// Force natives re-extraction on the next launch.
	if entries, err := os.ReadDir(filepath.Join(mcRoot, "versions")); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				_ = os.Remove(filepath.Join(mcRoot, "versions", e.Name(), "natives", ".ws-natives-ok"))
			}
		}
	}
	logLine("Repair finished.", "sys")
	return map[string]any{"ok": true}
}

// versionEntry finds one game version in the Mojang manifest, using the same
// five-minute cache the version picker reads.
func (h *Hub) versionEntry(id string) (*provision.ManifestEntry, error) {
	doc, err := h.cachedManifestDoc()
	if err != nil {
		return nil, err
	}
	for _, v := range doc.Versions {
		if v.ID == id {
			return &provision.ManifestEntry{ID: v.ID, Type: v.Type, ReleaseTime: v.ReleaseTime, URL: v.URL}, nil
		}
	}
	return nil, errors.New("Minecraft " + id + " is not in the version list.")
}

func (h *Hub) cachedManifestDoc() (*manifestDoc, error) {
	h.manifestMu.Lock()
	if h.manifestData != nil && time.Since(time.UnixMilli(h.manifestAt)) < manifestTTL {
		h.manifestMu.Unlock()
		if doc, err := fetchManifest(); err == nil {
			return doc, nil
		}
		h.manifestMu.Lock()
	}
	h.manifestMu.Unlock()
	doc, err := fetchManifest()
	if err != nil {
		return nil, err
	}
	h.manifestMu.Lock()
	h.manifestData = formatManifest(doc)
	h.manifestAt = time.Now().UnixMilli()
	h.manifestMu.Unlock()
	return doc, nil
}

func (h *Hub) instVerifyFiles(opts map[string]any) any {
	id := s(opts, "id")
	if id == "" {
		id = argStrAny(opts)
	}
	before := h.inspectInstanceFiles(id)
	if !before["ok"].(bool) {
		return before
	}
	missingBefore, _ := before["missing"].([]map[string]any)
	if b(opts, "checkOnly") {
		return map[string]any{
			"ok": true, "checkOnly": true, "needed": len(missingBefore) > 0,
			"missing": missingBefore, "size": before["size"],
		}
	}
	if len(missingBefore) == 0 {
		return map[string]any{"ok": true, "needed": false, "missing": []any{}, "size": before["size"]}
	}
	res := h.repairInstance(id)
	if !b(res, "ok") {
		return res
	}
	after := h.inspectInstanceFiles(id)
	missingAfter, _ := after["missing"].([]map[string]any)
	return map[string]any{
		"ok": true, "needed": true, "fixed": len(missingBefore),
		"missing": missingAfter, "remaining": len(missingAfter),
	}
}

// argStrAny handles the two call shapes renderer.js uses: {id} and a bare id.
func argStrAny(m map[string]any) string {
	for _, k := range []string{"id", "instanceId"} {
		if v := toString(m[k]); v != "" {
			return v
		}
	}
	return ""
}

// instReset deletes every game file but keeps the instance entry and its
// settings, then rebuilds from scratch. Worlds survive unless wipeWorlds is set.
func (h *Hub) instReset(opts map[string]any) any {
	id := s(opts, "id")
	if id == "" {
		id = argStrAny(opts)
	}
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	mcRoot := h.store.MinecraftDir(id)
	op := "inst-admin"
	logLine := func(line, kind string) {
		h.progress(op, map[string]any{"phase": "log", "kind": orKind(kind), "file": line})
	}
	keep := []string{"saves", "screenshots", "resourcepacks", "shaderpacks", "stats", "advancements"}
	if b(opts, "wipeWorlds") {
		keep = []string{"screenshots", "resourcepacks", "shaderpacks"}
	}
	keepSet := map[string]bool{}
	for _, k := range keep {
		keepSet[k] = true
	}
	logLine("Resetting \""+toString(meta["name"])+"\" — game files will be rebuilt.", "sys")
	entries, err := os.ReadDir(mcRoot)
	if err == nil {
		for _, e := range entries {
			if keepSet[e.Name()] {
				continue
			}
			_ = os.RemoveAll(filepath.Join(mcRoot, e.Name()))
		}
	}
	if res := h.repairInstance(id); !b(res, "ok") {
		return res
	}
	h.applyPerf(op, mcRoot)
	logLine("Instance reset complete.", "sys")
	return map[string]any{"ok": true, "kept": keep}
}

/* ------------------------------ loader switching --------------------------- */

func (h *Hub) loaderVersions(mcVersion, loader string) map[string]any {
	if loader == "" {
		loader = "fabric"
	}
	rows, err := provision.ListForMc(context.Background(), mcVersion, loader)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error(), "loader": loader, "base": mcVersion, "versions": []any{}}
	}
	return map[string]any{"ok": true, "loader": loader, "base": mcVersion, "versions": rows}
}

func (h *Hub) instLoaderOptions(opts map[string]any) map[string]any {
	id := s(opts, "id")
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	base := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
	loader := "fabric"
	if toString(meta["loader"]) == "quilt" {
		loader = "quilt"
	}
	res := h.loaderVersions(base, loader)
	res["current"] = toString(meta["loaderVersion"])
	return res
}

// instSetLoader switches the instance onto a different loader build and
// reinstalls the profile. The player's mods stay where they are.
func (h *Hub) instSetLoader(opts map[string]any) any {
	id := s(opts, "id")
	wanted := strings.TrimSpace(s(opts, "version"))
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	mcRoot := h.store.MinecraftDir(id)
	base := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
	loader := "fabric"
	if toString(meta["loader"]) == "quilt" {
		loader = "quilt"
	}
	if l := toString(meta["loader"]); l != "fabric" && l != "quilt" {
		return map[string]any{"ok": false, "error": "This instance uses " + l + ", which has no switchable loader build."}
	}
	op := "inst-admin"
	h.progress(op, map[string]any{"phase": "log", "kind": "sys", "file": "Installing " + loader + " " +
		firstNonEmpty(wanted, "latest stable") + " for " + base + "…"})
	r, err := provision.Install(context.Background(), mcRoot, base, loader, h.provChannels(op, context.Background()), wanted, "")
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	meta["version"] = r.VersionID
	meta["loaderVersion"] = firstNonEmpty(r.LoaderVersion, wanted)
	_ = h.store.WriteMeta(meta)
	h.progress(op, map[string]any{"phase": "log", "kind": "sys", "file": "Loader is now " + firstNonEmpty(r.LoaderVersion, wanted, "latest") + "."})
	return map[string]any{"ok": true, "versionId": r.VersionID, "loaderVersion": meta["loaderVersion"]}
}

/* ------------------------------- modpack export ---------------------------- */

func (h *Hub) instExportModpack(id string) any {
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	mcRoot := h.store.MinecraftDir(id)
	baseVersion := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
	defName := inst.Slugify(toString(meta["name"])) + "-" + baseVersion + ".mrpack"

	dest := ""
	if h.app != nil {
		d := h.app.Dialog.SaveFile()
		d.SetFilename(defName)
		d.SetDirectory(documentsDir())
		d.AddFilter("Modrinth modpack", "*.mrpack")
		if h.win != nil {
			d.AttachToWindow(h.win)
		}
		picked, err := d.PromptForSingleSelection()
		if err != nil || picked == "" {
			return map[string]any{"ok": false, "cancelled": true}
		}
		dest = picked
	}
	if dest == "" {
		return map[string]any{"ok": false, "cancelled": true}
	}

	reg := inst.ReadRegistry(mcRoot)
	req := provision.ExportRequest{
		Meta:       meta,
		MCDir:      mcRoot,
		BaseMC:     baseVersion,
		DestPath:   dest,
		Loader:     toString(meta["loader"]),
		LoadersVer: toString(meta["loaderVersion"]),
		Mods:       reg.Mods,
		PackDirs: []provision.PackEntry{
			{Type: "texture", Dir: "resourcepacks", Files: reg.Texture},
			{Type: "shader", Dir: "shaderpacks", Files: reg.Shader},
			{Type: "datapack", Dir: "datapacks", Files: reg.Data},
		},
	}
	out, files, err := provision.ExportInstanceModpack(context.Background(), req)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	_ = revealInExplorer(out)
	return map[string]any{"ok": true, "path": out, "files": files}
}

func documentsDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		docs := filepath.Join(home, "Documents")
		if _, err := os.Stat(docs); err == nil {
			return docs
		}
		return home
	}
	return os.TempDir()
}

/* ------------------------------- shortcuts --------------------------------- */

var reBadNameChar = regexp.MustCompile(`[\\/:*?"<>|]+`)

func shortcutPathFor(name string) string {
	safe := strings.TrimSpace(reBadNameChar.ReplaceAllString(name, " "))
	if len(safe) > 40 {
		safe = safe[:40]
	}
	if safe == "" {
		safe = "Instance"
	}
	return filepath.Join(desktopDir(), "Tree Client - "+safe+".lnk")
}

func desktopDir() string {
	if up := os.Getenv("USERPROFILE"); up != "" {
		one := filepath.Join(up, "OneDrive", "Desktop")
		if _, err := os.Stat(one); err == nil {
			return one
		}
		d := filepath.Join(up, "Desktop")
		if _, err := os.Stat(d); err == nil {
			return d
		}
	}
	return documentsDir()
}

// shortcutIcon copies assets/icon.ico somewhere Explorer can read: a shell icon
// must live at a real file path, not inside a resource bundle.
func (h *Hub) shortcutIcon() string {
	src := filepath.Join(h.assets, "icon.ico")
	if _, err := os.Stat(src); err != nil {
		return src
	}
	dest := filepath.Join(h.userData, "tree-client-icon.ico")
	srcInfo, err := os.Stat(src)
	if err != nil {
		return src
	}
	need := true
	if info, err := os.Stat(dest); err == nil && info.Size() == srcInfo.Size() {
		need = false
	}
	if need {
		if buf, err := os.ReadFile(src); err == nil {
			_ = os.MkdirAll(h.userData, 0o755)
			_ = os.WriteFile(dest, buf, 0o644)
		}
	}
	return dest
}

func (h *Hub) instShortcut(opts map[string]any) any {
	id := s(opts, "id")
	remove := b(opts, "remove")
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	lnk := shortcutPathFor(toString(meta["name"]))
	if remove {
		if err := os.Remove(lnk); err != nil && !os.IsNotExist(err) {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return map[string]any{"ok": true, "removed": true, "path": lnk, "exists": false}
	}
	exe, err := os.Executable()
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	icon := h.shortcutIcon()
	script := strings.Join([]string{
		"$ws = New-Object -ComObject WScript.Shell",
		"$sc = $ws.CreateShortcut(" + psQuote(lnk) + ")",
		"$sc.TargetPath = " + psQuote(exe),
		"$sc.Arguments = " + psQuote("--launch \""+id+"\""),
		"$sc.WorkingDirectory = " + psQuote(filepath.Dir(exe)),
		"$sc.IconLocation = " + psQuote(icon) + ",0",
		"$sc.Description = " + psQuote("Play "+toString(meta["name"])+" — Tree Client"),
		"$sc.Save()",
	}, "\n")
	if err := runPowerShell(script); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	if _, err := os.Stat(lnk); err != nil {
		return map[string]any{"ok": false, "error": "shortcut could not be created"}
	}
	return map[string]any{"ok": true, "path": lnk, "exists": true, "name": filepath.Base(lnk)}
}

func (h *Hub) instShortcutStatus(opts map[string]any) any {
	meta := h.store.ReadMeta(s(opts, "id"))
	if meta == nil {
		return map[string]any{"ok": false}
	}
	lnk := shortcutPathFor(toString(meta["name"]))
	_, err := os.Stat(lnk)
	return map[string]any{"ok": true, "path": lnk, "exists": err == nil, "name": filepath.Base(lnk)}
}

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

/* --------------------------- create from modpack --------------------------- */

func (h *Hub) instCreateModpack(options map[string]any) any {
	ctx, cancel, ok := h.ctxBegin()
	if !ok {
		return map[string]any{"ok": false, "error": "Another install is already running."}
	}
	defer h.ctxEnd(cancel)

	op := "inst-create"
	prog := func(p map[string]any) { h.progress(op, p) }
	log := func(line, kind string) {
		h.progress(op, map[string]any{"phase": "log", "kind": orKind(kind), "file": line})
	}

	workDir := filepath.Join(h.store.Root(), ".mp-work")
	prog(map[string]any{"phase": "pack", "current": 0, "total": 0, "file": "", "note": "reading modpack"})

	packPath, err := h.fetchPackFile(ctx, options, workDir)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error(), "cancelled": errors.Is(err, errCancelled)}
	}
	info, err := provision.PreparePack(ctx, packPath, workDir, provision.Channels{
		Progress: func(p provision.Progress) { prog(map[string]any(p)) }, Log: log, Ctx: ctx,
	})
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	defer info.Cleanup()

	det := provision.DetectLoader(info.Index)
	if det.MC == "" {
		return map[string]any{"ok": false, "error": "Modpack does not declare a Minecraft version."}
	}
	entry, err := h.versionEntry(det.MC)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	loader := det.Loader
	switch loader {
	case "fabric", "quilt", "forge", "neoforge", "vanilla":
	default:
		loader = "vanilla"
	}
	name := strings.TrimSpace(s(options, "name"))
	if name == "" {
		name = info.Index.Name + " " + det.MC
		if len(name) > 48 {
			name = name[:48]
		}
	}

	meta, err := h.store.Create(inst.CreateOptions{
		Name: name, Version: det.MC, Loader: loader, Icon: options["icon"],
	})
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	id := toString(meta["id"])
	mcDir := h.store.MinecraftDir(id)

	result, err := provision.InstallVersion(ctx, mcDir, toString(meta["version"]), *entry, h.provChannels(op, ctx), h.sharedCache())
	if err != nil {
		h.store.Remove(id)
		return map[string]any{"ok": false, "cancelled": ctx.Err() != nil, "error": cancelMessage(err)}
	}
	meta["baseVersion"] = det.MC

	switch loader {
	case "fabric", "quilt":
		lr, lerr := provision.Install(ctx, mcDir, det.MC, loader, h.provChannels(op, ctx),
			firstNonEmpty(s(options, "loaderVersion"), det.LoaderVersion), "")
		if lerr != nil {
			if ctx.Err() != nil {
				h.store.Remove(id)
				return map[string]any{"ok": false, "cancelled": true, "error": "Cancelled."}
			}
			log("Loader install failed ("+lerr.Error()+") — continuing with the vanilla client.", "warn")
		} else {
			meta["version"] = lr.VersionID
			meta["loaderVersion"] = lr.LoaderVersion
		}
	case "forge":
		// The pack names the exact Forge build, so install that one rather than
		// the newest promotion.
		wanted := strings.TrimSpace(det.LoaderVersion)
		if wanted == "" {
			if resolved, rerr := provision.ResolveForgeVersion(ctx, det.MC); rerr == nil {
				wanted = resolved
			}
		}
		lr, lerr := h.installForge(ctx, op, mcDir, det.MC, wanted, "")
		if lerr != nil {
			h.store.Remove(id)
			return map[string]any{"ok": false, "cancelled": errors.Is(lerr, errCancelled),
				"error": "Forge install failed (" + lerr.Error() + ")."}
		}
		meta["version"] = lr.VersionID
		meta["loaderVersion"] = lr.LoaderVersion
	case "neoforge":
		h.store.Remove(id)
		return map[string]any{"ok": false, "error": "This pack needs NeoForge, which Tree Client cannot install automatically yet — pick a Fabric or Forge pack instead."}
	}

	packRes, err := provision.InstallPackFiles(ctx, mcDir, info.StagingDir, info.Index, h.provChannels(op, ctx))
	if err != nil {
		h.store.Remove(id)
		return map[string]any{"ok": false, "cancelled": ctx.Err() != nil, "error": cancelMessage(err)}
	}
	log("Pack : "+strconv.Itoa(packRes.Installed)+" of "+strconv.Itoa(packRes.Total)+
		" file(s) downloaded, "+strconv.Itoa(packRes.Overrides)+" override file(s) applied.", "sys")
	if packRes.Total > 0 && packRes.Installed == 0 {
		h.store.Remove(id)
		return map[string]any{"ok": false, "error": "This pack served none of its files — nothing was installed."}
	}
	if ctx.Err() != nil {
		h.store.Remove(id)
		return map[string]any{"ok": false, "cancelled": true, "error": "Cancelled."}
	}

	h.applyPerf(op, mcDir)

	needMajor := result.JavaMajor
	if needMajor == 0 {
		needMajor = jre.GuessMajor(det.MC)
	}
	javaPath, jerr := jre.Ensure(h.store.Root(), needMajor, h.jreChannels(op, ctx))
	if jerr != nil {
		if ctx.Err() != nil {
			h.store.Remove(id)
			return map[string]any{"ok": false, "cancelled": true, "error": "Cancelled."}
		}
		log("Java provisioning skipped: "+jerr.Error(), "warn")
		meta["javaPath"] = ""
	} else {
		meta["javaPath"] = javaPath
	}
	meta["javaMajor"] = result.JavaMajor
	_ = h.store.WriteMeta(meta)
	return map[string]any{"ok": true, "instance": meta, "summary": result}
}

// fetchPackFile resolves the pack source: a local .mrpack path or a download URL.
func (h *Hub) fetchPackFile(ctx context.Context, options map[string]any, workDir string) (string, error) {
	source, _ := options["pack"].(map[string]any)
	if source == nil {
		source, _ = options["source"].(map[string]any)
	}
	if source == nil {
		source = options
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(workDir, "pack-"+strconv.FormatInt(time.Now().UnixMilli(), 10)+".mrpack")
	if local := s(source, "file"); local != "" {
		buf, err := os.ReadFile(local)
		if err != nil {
			return "", err
		}
		return dest, os.WriteFile(dest, buf, 0o644)
	}
	rawURL := s(source, "url")
	if rawURL == "" {
		return "", errors.New("No modpack source.")
	}
	h.progress("inst-create", map[string]any{"phase": "log", "kind": "sys", "file": "Downloading modpack."})
	hashes := modrinthHashesFrom(source)
	if _, err := provisionDownloadURL(ctx, rawURL, dest, hashes); err != nil {
		return "", err
	}
	return dest, nil
}

// appVersionedUA keeps the Wails app's own UA in one place.
const appUserAgent = "TreeClient/" + appVersion

var _ = application.SaveFileDialogOptions{}

/* --------------------------------- helpers --------------------------------- */

// configuredLanguage is the language the player picked during first-run setup,
// passed to the perf defaults so options.txt gets the right locale.
func (h *Hub) configuredLanguage() string {
	lang := strings.TrimSpace(toString(h.loadConfig()["language"]))
	if reLangCode.MatchString(lang) {
		return lang
	}
	return ""
}

var reLangCode = regexp.MustCompile(`^[a-z]{2,3}_[a-z]{2}$`)

// mapAt walks nested map[string]any values the way the JS dict lookups did.
func mapAt(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	out, _ := m[key].(map[string]any)
	return out
}

// modrinthHashesFrom pulls the checksum block a pack source may carry.
func modrinthHashesFrom(source map[string]any) modrinth.Hashes {
	if source == nil {
		return modrinth.Hashes{}
	}
	if inner, ok := source["hashes"].(map[string]any); ok {
		return modrinth.HashesOf(map[string]any{"hashes": inner})
	}
	return modrinth.Hashes{
		SHA512: toString(source["sha512"]),
		SHA256: toString(source["sha256"]),
		SHA1:   firstNonEmpty(toString(source["sha1"]), toString(source["hash"])),
	}
}

// provisionDownloadURL wraps the Modrinth downloader for the pack fetch.
func provisionDownloadURL(ctx context.Context, rawURL, dest string, hashes modrinth.Hashes) (int64, error) {
	return modrinth.DownloadURL(ctx, rawURL, dest, hashes, nil)
}

// runPowerShell executes a script through powershell.exe -NoProfile with the
// window hidden, returning stderr text as the error.
func runPowerShell(script string) error {
	enc := base64.StdEncoding.EncodeToString(utf16le(script))
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive",
		"-ExecutionPolicy", "Bypass", "-WindowStyle", "Hidden",
		"-EncodedCommand", enc)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}

// utf16le encodes for -EncodedCommand, which wants UTF-16LE bytes.
func utf16le(s string) []byte {
	runes := utf16.Encode([]rune(s))
	out := make([]byte, 0, len(runes)*2)
	for _, r := range runes {
		out = append(out, byte(r), byte(r>>8))
	}
	return out
}
