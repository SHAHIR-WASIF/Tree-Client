// Package resolver is the pure-Go port of resolver.js: it decides WHAT can be
// installed for a chosen Minecraft version before anything is downloaded.
//
// Nothing here writes to disk. The whole point is to answer "is optimized
// install possible for 1.20.1, and what will be skipped?" without starting a
// download.
package resolver

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"treeclient/internal/jre"
	"treeclient/internal/modrinth"
	"treeclient/internal/provision"
)

// FOProject is the Fabulously Optimized project slug.
const FOProject = "fabulously-optimized"

// FOTitle is its display name.
const FOTitle = "Fabulously Optimized"

// TreeMCVersion is the ONE game version the Tree Client profile is built for.
const TreeMCVersion = "1.21.11"

// PreferredJava is the runtime the launcher would like to run everything on.
const PreferredJava = 25

// CacheTTL is how long a resolver answer is reused.
const CacheTTL = 10 * time.Minute

// Mod is one slug/title pair from a profile list.
type Mod struct {
	Slug  string `json:"slug"`
	Title string `json:"title"`
	// AnyGame is set on MixinTrace: its author stopped tagging new releases,
	// so it may be resolved from the unfiltered Fabric list.
	AnyGame bool `json:"anyGame,omitempty"`
}

// OptionalMod is an extra the create sheet asks about.
type OptionalMod struct {
	Slug  string `json:"slug"`
	Title string `json:"title"`
	Size  string `json:"size"`
	Note  string `json:"note"`
}

// ExtraMods is the additional mod set the optimization profile installs on top
// of Fabulously Optimized. Slugs are live Modrinth project slugs.
var ExtraMods = []Mod{
	{Slug: "c2me-fabric", Title: "Concurrent Chunk Management Engine"},
	{Slug: "krypton", Title: "Krypton"},
	{Slug: "badoptimizations", Title: "BadOptimizations"},
	{Slug: "collective", Title: "Collective"},
	{Slug: "anchor", Title: "Hero's Anchor Optimizer"},
	{Slug: "clientsidecrystals", Title: "Client-Side Crystals"},
	{Slug: "mouse-tweaks", Title: "Mouse Tweaks"},
	{Slug: "nametag-ping", Title: "Nametag Ping"},
	{Slug: "pearl_optimizer", Title: "Pearl Optimizer"},
	{Slug: "potion-optimizer", Title: "Potion Optimizer"},
	{Slug: "ravenclaws-ping-equalizer", Title: "Ravenclaw's Ping Equalizer"},
	{Slug: "complete-shield-fixes", Title: "Shield Fixes"},
	{Slug: "shield-statuses", Title: "Shield Status"},
	{Slug: "simple-voice-chat", Title: "Simple Voice Chat"},
	{Slug: "threadtweak", Title: "Thread Tweak"},
	{Slug: "vmp-fabric", Title: "VMP (Very Many Players)"},
	{Slug: "windows-priority-boost", Title: "Windows Priority Boost"},
}

// TreeClientMods is the exact 1.21.11 Fabric mod set the client ships with.
var TreeClientMods = []Mod{
	{Slug: "3dskinlayers", Title: "3D Skin Layers"},
	{Slug: "anchor", Title: "Hero's Anchor Optimizer"},
	{Slug: "animaticarefabricated", Title: "Animatica Refabricated"},
	{Slug: "appleskin", Title: "AppleSkin"},
	{Slug: "architectury-api", Title: "Architectury API"},
	{Slug: "armordamagetint", Title: "Armor Damage Tint"},
	{Slug: "asynclogger", Title: "Async Logger"},
	{Slug: "attributefix", Title: "AttributeFix"},
	{Slug: "badoptimizations", Title: "BadOptimizations"},
	{Slug: "better-block-entities", Title: "Better Block Entities"},
	{Slug: "better-mount-hud", Title: "Better Mount HUD"},
	{Slug: "better-narrator-error", Title: "Better Narrator Error"},
	{Slug: "better-screens", Title: "Better Screens"},
	{Slug: "better-selection", Title: "Better Selection"},
	{Slug: "better-stats", Title: "Better Statistics Screen"},
	{Slug: "bettergrassify", Title: "BetterGrassify"},
	{Slug: "betterhurtcam", Title: "Better Hurt Cam"},
	{Slug: "betternightvision", Title: "Better Night Vision"},
	{Slug: "black-bar-concealer", Title: "Black Bar Concealer"},
	{Slug: "c2me-fabric", Title: "Concurrent Chunk Management Engine (Fabric)"},
	{Slug: "cape-provider", Title: "Cape Provider"},
	{Slug: "clientsidecrystals", Title: "Client Side Crystals"},
	{Slug: "cloth-config", Title: "Cloth Config API"},
	{Slug: "collective", Title: "Collective"},
	{Slug: "configmanager", Title: "Config Manager"},
	{Slug: "complete-shield-fixes", Title: "Shield Fixes"},
	{Slug: "continuity", Title: "Continuity"},
	{Slug: "controlify", Title: "Controlify"},
	{Slug: "controlling", Title: "Controlling"},
	{Slug: "crash-assistant", Title: "Crash Assistant"},
	{Slug: "creativecore", Title: "CreativeCore"},
	{Slug: "cubes-without-borders", Title: "Cubes Without Borders"},
	{Slug: "cull-fewer-leaves", Title: "Cull Fewer Leaves"},
	{Slug: "customskinloader", Title: "CustomSkinLoader"},
	{Slug: "dark-graph", Title: "Dark Graph"},
	{Slug: "debugify", Title: "Debugify"},
	{Slug: "dynamic-fps", Title: "Dynamic FPS"},
	{Slug: "entity-model-features", Title: "[EMF] Entity Model Features"},
	{Slug: "entityculling", Title: "Entity Culling"},
	{Slug: "entitytexturefeatures", Title: "[ETF] Entity Texture Features"},
	{Slug: "esf", Title: "[ESF] Entity Sound Features"},
	{Slug: "fabric-api", Title: "Fabric API"},
	{Slug: "fabric-language-kotlin", Title: "Fabric Language Kotlin"},
	{Slug: "fabrishot", Title: "Fabrishot"},
	{Slug: "fast-ip-ping", Title: "Fast IP Ping"},
	{Slug: "fastquit", Title: "FastQuit"},
	{Slug: "fastserverpings", Title: "Fast Server Pings"},
	{Slug: "ferrite-core", Title: "FerriteCore"},
	{Slug: "fix-keyboard-on-linux", Title: "Fix Keyboard on Linux"},
	{Slug: "forge-config-api-port", Title: "Forge Config API Port"},
	{Slug: "fzzy-config", Title: "Fzzy Config"},
	{Slug: "gnetum", Title: "Gnetum"},
	{Slug: "herobot", Title: "HeroBot"},
	{Slug: "immediatelyfast", Title: "ImmediatelyFast"},
	{Slug: "iris", Title: "Iris Shaders"},
	{Slug: "ixeris", Title: "Ixeris"},
	{Slug: "krypton", Title: "Krypton"},
	{Slug: "ksyxis", Title: "Ksyxis"},
	{Slug: "lambdabettergrass", Title: "LambdaBetterGrass"},
	{Slug: "lambdynamiclights", Title: "LambdaDynamicLights"},
	{Slug: "language-reload", Title: "Language Reload"},
	{Slug: "libjf", Title: "LibJF"},
	{Slug: "lithium", Title: "Lithium"},
	{Slug: "log-cleaner", Title: "Log Cleaner"},
	{Slug: "macos-input-fixes", Title: "MacOS Input Fixes"},
	{Slug: "main-menu-credits", Title: "Main Menu Credits"},
	{Slug: "midnightlib", Title: "MidnightLib"},
	{Slug: "mixintrace", Title: "MixinTrace", AnyGame: true},
	{Slug: "modernfix-mvus", Title: "ModernFix-mVUS"},
	{Slug: "modmenu", Title: "Mod Menu"},
	{Slug: "morechathistory", Title: "More Chat History"},
	{Slug: "moreculling", Title: "More Culling"},
	{Slug: "mountopacity", Title: "Mount Opacity"},
	{Slug: "mouse-tweaks", Title: "Mouse Tweaks"},
	{Slug: "nametag-ping", Title: "Nametag Ping"},
	{Slug: "nbt-autocomplete", Title: "NBT Autocomplete"},
	{Slug: "no-chat-restrictions", Title: "No Chat Restrictions"},
	{Slug: "notenoughcrashes", Title: "Not Enough Crashes"},
	{Slug: "notsoessential", Title: "Not So Essential"},
	{Slug: "noxesium", Title: "Noxesium"},
	{Slug: "numerical-enchantments", Title: "Numerical Enchantments"},
	{Slug: "obe", Title: "Optimized Block Entities [OBE]"},
	{Slug: "optigui", Title: "OptiGUI"},
	{Slug: "optipainting-reloaded", Title: "OptiPainting Reloaded"},
	{Slug: "packed-packs", Title: "Packed Packs"},
	{Slug: "packet-fixer", Title: "Packet Fixer"},
	{Slug: "paginatedadvancements", Title: "Paginated Advancements"},
	{Slug: "particle-core", Title: "Particle Core"},
	{Slug: "pearl_optimizer", Title: "Pearl Optimizer"},
	{Slug: "polytone", Title: "Polytone"},
	{Slug: "potion-optimizer", Title: "Potion Optimizer"},
	{Slug: "prickle", Title: "Prickle"},
	{Slug: "puzzle", Title: "Puzzle"},
	{Slug: "quick-pack", Title: "quick pack"},
	{Slug: "ravenclaws-ping-equalizer", Title: "Ravenclaw's Ping Equalizer"},
	{Slug: "remember-my-txt", Title: "Remember My Txt"},
	{Slug: "reeses-sodium-options", Title: "Reese's Sodium Options"},
	{Slug: "resourceful-config", Title: "Resourceful Config"},
	{Slug: "resourcify", Title: "Resourcify"},
	{Slug: "respackopts", Title: "Respackopts"},
	{Slug: "rrls", Title: "Remove Reloading Screen"},
	{Slug: "scalablelux", Title: "ScalableLux"},
	{Slug: "sciophobia", Title: "Sciophobia"},
	{Slug: "screenshot-compression", Title: "Screenshot Compression"},
	{Slug: "scrolltweaks", Title: "Scroll Tweaks"},
	{Slug: "searchables", Title: "Searchables"},
	{Slug: "secureskins", Title: "Secure Skins"},
	{Slug: "servercore", Title: "ServerCore"},
	{Slug: "shaketweaks", Title: "Shake Tweaks"},
	{Slug: "shield-statuses", Title: "Shield Statuses"},
	{Slug: "simple-voice-chat", Title: "Simple Voice Chat"},
	{Slug: "skyboxify", Title: "Skyboxify"},
	{Slug: "slipstream", Title: "Slipstream"},
	{Slug: "smooth-scrolling-refurbished", Title: "Smooth Scrolling Refurbished"},
	{Slug: "smooth-skies", Title: "Smooth Skies"},
	{Slug: "sodium", Title: "Sodium"},
	{Slug: "sodium-shadowy-path-blocks", Title: "Sodium Shadowy Path Blocks (SSPB)"},
	{Slug: "spark", Title: "spark"},
	{Slug: "stackdeobf", Title: "StackDeobfuscator"},
	{Slug: "structure-layout-optimizer", Title: "Structure Layout Optimizer"},
	{Slug: "tcdcommons", Title: "TCDCommons API"},
	{Slug: "threadtweak", Title: "ThreadTweak"},
	{Slug: "tiertagger", Title: "Tier Tagger"},
	{Slug: "tooltip-scroll", Title: "Tooltip Scroll"},
	{Slug: "ukulib", Title: "ukulib"},
	{Slug: "unilib", Title: "UniLib"},
	{Slug: "vmp-fabric", Title: "Very Many Players (Fabric)"},
	{Slug: "walksylib", Title: "WalksyLib"},
	{Slug: "wavey-capes", Title: "Wavey Capes"},
	{Slug: "windows-priority-boost", Title: "Windows Priority Boost"},
	{Slug: "yacl", Title: "YetAnotherConfigLib (YACL)"},
	{Slug: "zconfig", Title: "ZConfig"},
	{Slug: "zfastnoise", Title: "Fast Noise"},
	{Slug: "zoomify", Title: "Zoomify (Zoom)"},
}

// TreeOptionalMods is asked about instead of installed silently.
var TreeOptionalMods = []OptionalMod{
	{Slug: "flashback", Title: "Flashback", Size: "≈210 MB", Note: "Replay recording and editing — a large download."},
}

// FOMaybeProvides is what Fabulously Optimized already ships.
var FOMaybeProvides = []string{
	"appleskin", "badoptimizations", "c2me", "carpet", "krypton", "ksyxis",
	"lithium", "mousewheelie", "puzzle", "sodium", "sodium-extra", "voicechat",
}

// E4MCIDs are the jar ids e4mc declares, matched from metadata never filenames.
var E4MCIDs = []string{"e4mc", "eu.midnightdust.e4mc", "com.terraformersmc.e4mc", "net.e4mc"}

// E4MCConfigs are the leftover config files it drops.
var E4MCConfigs = []string{"e4mc.json", "config/e4mc.json"}

// RetiredIDs are mods the profile no longer ships.
var RetiredIDs = []string{"armordamagetint"}

type cacheEntry struct {
	at  time.Time
	any any
}

var (
	cacheMu    sync.Mutex
	foCache    = cacheEntry{}
	extraCache = map[string]cacheEntry{}
	treeCache  = map[string]cacheEntry{}
)

func cacheGet(table map[string]cacheEntry, key string) (any, bool) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	e, ok := table[key]
	if !ok || time.Since(e.at) >= CacheTTL {
		return nil, false
	}
	return e.any, true
}

func cachePut(table map[string]cacheEntry, key string, v any) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	table[key] = cacheEntry{at: time.Now(), any: v}
}

// CmpVer is cmpVer: numeric dotted compare with any -/+ suffix dropped.
func CmpVer(a, b string) int {
	trim := func(s string) []int {
		if idx := strings.IndexAny(s, "-+"); idx >= 0 {
			s = s[:idx]
		}
		parts := strings.Split(s, ".")
		out := make([]int, 0, len(parts))
		for _, p := range parts {
			n, _ := strconv.Atoi(strings.TrimSpace(p))
			out = append(out, n)
		}
		return out
	}
	pa, pb := trim(a), trim(b)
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

// Release is one Fabulously Optimized build the plan can use.
type Release struct {
	VersionID    string         `json:"versionId"`
	Number       string         `json:"number"`
	GameVersions []string       `json:"gameVersions"`
	File         map[string]any `json:"file"`
	Date         string         `json:"date"`
}

// FoReleases is the newest stable Fabric FO releases.
func FoReleases(ctx context.Context) ([]Release, error) {
	cacheMu.Lock()
	if foCache.any != nil && time.Since(foCache.at) < CacheTTL {
		list := foCache.any.([]Release)
		cacheMu.Unlock()
		return list, nil
	}
	cacheMu.Unlock()

	rows, err := modrinth.AllVersions(ctx, FOProject)
	if err != nil {
		return nil, err
	}
	out := []Release{}
	for _, v := range rows {
		if !strings.EqualFold(str(v["version_type"]), "release") {
			continue
		}
		if !hasStr(v["loaders"], "fabric") {
			continue
		}
		file := modrinth.PrimaryFileRaw(v)
		if file == nil || str(file["url"]) == "" {
			continue
		}
		out = append(out, Release{
			VersionID:    str(v["id"]),
			Number:       str(v["version_number"]),
			GameVersions: strList(v["game_versions"]),
			File:         file,
			Date:         str(v["date_published"]),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return CmpVer(out[i].Number, out[j].Number) > 0 })

	cacheMu.Lock()
	foCache = cacheEntry{at: time.Now(), any: out}
	cacheMu.Unlock()
	return out, nil
}

// FoFor is the newest release that declares this exact Minecraft version.
func FoFor(ctx context.Context, mcVersion string) (*Release, error) {
	list, err := FoReleases(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if contains(list[i].GameVersions, mcVersion) {
			return &list[i], nil
		}
	}
	return nil, nil
}

// FoSupportedVersions is every Minecraft version FO has a stable release for.
func FoSupportedVersions(ctx context.Context) ([]string, error) {
	list, err := FoReleases(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []string{}
	for _, r := range list {
		for _, g := range r.GameVersions {
			if !seen[g] {
				seen[g] = true
				out = append(out, g)
			}
		}
	}
	return out, nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func listOf(v any) []any {
	a, _ := v.([]any)
	return a
}

func strList(v any) []string {
	out := []string{}
	for _, raw := range listOf(v) {
		if s := str(raw); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func hasStr(v any, want string) bool { return contains(strList(v), want) }

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// resolveExtra is one extra mod: the newest stable Fabric build for this exact
// game version, honouring the Java floor when one is known.
func resolveExtra(ctx context.Context, mod Mod, mcVersion, loader string, javaMajor int) map[string]any {
	entry := map[string]any{
		"slug": mod.Slug, "title": mod.Title, "version": nil,
		"reason": "", "alreadyCovered": false, "anyGame": false,
	}
	if loader == "" {
		loader = "fabric"
	}
	rows, err := modrinth.RawVersions(ctx, mod.Slug, mcVersion, loader)
	if err != nil {
		entry["reason"] = "Modrinth lookup failed: " + err.Error()
		return entry
	}
	anyGame := false
	if len(rows) == 0 && mod.AnyGame {
		open, oerr := modrinth.AllVersions(ctx, mod.Slug)
		if oerr == nil {
			ordered := modrinth.OrderCandidates(open)
			rows = []map[string]any{}
			for _, v := range ordered {
				if hasStr(v["loaders"], loader) {
					rows = append(rows, v)
				}
			}
			anyGame = len(rows) > 0
			entry["anyGame"] = anyGame
		}
		if len(rows) == 0 {
			entry["reason"] = "no Fabric " + mcVersion + " release"
			return entry
		}
	}
	if len(rows) == 0 {
		entry["reason"] = "no Fabric " + mcVersion + " release"
		return entry
	}

	var picked map[string]any
	fit := modrinth.FitOptions{Loader: loader, JavaMajor: javaMajor}
	if !anyGame {
		fit.GameVersion = mcVersion
	}
	if javaMajor > 0 {
		picked = modrinth.Installable(rows, fit)
	} else if anyGame {
		picked = modrinth.PickStable(rows)
	} else {
		picked = modrinth.PickStable(modrinth.OrderCandidates(rows))
	}
	if picked == nil {
		if javaMajor > 0 {
			entry["reason"] = "no release for " + mcVersion + " that runs on Java " + strconv.Itoa(javaMajor)
		} else {
			entry["reason"] = "no stable release for " + mcVersion
		}
		return entry
	}
	file := modrinth.PrimaryFileRaw(picked)
	if file == nil {
		entry["reason"] = "release has no downloadable file"
		return entry
	}
	deps := []map[string]any{}
	for _, raw := range listOf(picked["dependencies"]) {
		d, _ := raw.(map[string]any)
		if d == nil || str(d["dependency_type"]) != "required" {
			continue
		}
		deps = append(deps, d)
	}
	hashes, _ := file["hashes"].(map[string]any)
	if hashes == nil {
		hashes = map[string]any{}
	}
	entry["version"] = map[string]any{
		"versionId":    str(picked["id"]),
		"number":       str(picked["version_number"]),
		"projectId":    str(picked["project_id"]),
		"file":         file,
		"hashes":       hashes,
		"dependencies": deps,
	}
	return entry
}

func extraCacheKey(mod Mod, mcVersion, loader string, javaMajor int) string {
	return mod.Slug + "|" + mcVersion + "|" + loader + "|" + strconv.Itoa(javaMajor)
}

// ResolveExtras resolves every mod in bounded batches. Twenty-one sequential
// API calls made the compatibility panel take ~12 s, which reads as a frozen
// launcher.
func ResolveExtras(ctx context.Context, mcVersion, loader string, concurrency int, mods []Mod, javaMajor int) []map[string]any {
	if mods == nil {
		mods = ExtraMods
	}
	limit := concurrency
	if limit <= 0 {
		limit = 5
	}
	out := []map[string]any{}
	for i := 0; i < len(mods); i += limit {
		if ctx != nil && ctx.Err() != nil {
			return out
		}
		end := i + limit
		if end > len(mods) {
			end = len(mods)
		}
		batch := mods[i:end]
		type slot struct {
			idx int
			val map[string]any
		}
		results := make(chan slot, len(batch))
		for bi, mod := range batch {
			bi, mod := bi, mod
			go func() {
				key := extraCacheKey(mod, mcVersion, loader, javaMajor)
				if hit, ok := cacheGet(extraCache, key); ok {
					results <- slot{idx: bi, val: hit.(map[string]any)}
					return
				}
				val := resolveExtra(ctx, mod, mcVersion, loader, javaMajor)
				cachePut(extraCache, key, val)
				results <- slot{idx: bi, val: val}
			}()
		}
		ordered := make([]map[string]any, len(batch))
		for range batch {
			r := <-results
			ordered[r.idx] = r.val
		}
		out = append(out, ordered...)
	}
	return out
}

// ResolveExtra resolves one named mod.
func ResolveExtra(ctx context.Context, mod Mod, mcVersion, loader string, javaMajor int) map[string]any {
	return resolveExtra(ctx, mod, mcVersion, loader, javaMajor)
}

// LoaderFor is the newest stable loader build for a game version, or "" when
// the loader service cannot be reached — "" means "let the installer pick".
func LoaderFor(ctx context.Context, mcVersion, loader string) string {
	if loader == "" {
		loader = "fabric"
	}
	list, err := provision.ListForMc(ctx, mcVersion, loader)
	if err != nil {
		return ""
	}
	stable := []provision.LoaderVersionRow{}
	for _, v := range list {
		if v.Stable {
			stable = append(stable, v)
		}
	}
	pool := stable
	if len(pool) == 0 {
		pool = list
	}
	if len(pool) == 0 {
		return ""
	}
	sorted := append([]provision.LoaderVersionRow{}, pool...)
	sort.SliceStable(sorted, func(i, j int) bool { return CmpVer(sorted[i].Version, sorted[j].Version) > 0 })
	return sorted[0].Version
}

// JavaPlan is planJava's answer.
type JavaPlan struct {
	Preferred int      `json:"preferred"`
	Chosen    int      `json:"chosen"`
	Baseline  int      `json:"baseline"`
	Notes     []string `json:"notes"`
}

// PlanJava picks the runtime. Java 25 is preferred, never forced: a game
// version whose own requirement is lower keeps working, but a mod that
// declares an upper bound below 25 decides the runtime for the instance.
func PlanJava(mcVersion string, mods []map[string]string) JavaPlan {
	baseline := jre.GuessMajor(mcVersion)
	notes := []string{}
	chosen := PreferredJava
	if chosen < baseline {
		chosen = baseline
		notes = append(notes, "Java "+strconv.Itoa(PreferredJava)+" is older than this version needs; using "+strconv.Itoa(baseline)+".")
	}
	for _, m := range mods {
		pred := m["java"]
		if pred == "" {
			continue
		}
		if !provision.JavaSatisfies(pred, chosen) {
			file := m["file"]
			if file == "" {
				file = "a mod"
			}
			notes = append(notes, file+" requires Java "+pred+" — Java "+strconv.Itoa(PreferredJava)+" would break it, using "+strconv.Itoa(baseline)+".")
			chosen = baseline
			break
		}
	}
	return JavaPlan{Preferred: PreferredJava, Chosen: chosen, Baseline: baseline, Notes: notes}
}

// TreeOptions steers the Tree Client plan.
type TreeOptions struct {
	Flashback bool
	JavaMajor int
	Cache     bool
	Ctx       context.Context
}

// ResolveTree is the Tree Client plan: no foundation, no FO lookup, just the
// profile list resolved for the one version this mode supports.
func ResolveTree(mcVersion string, o TreeOptions) map[string]any {
	version := mcVersion
	if version == "" {
		version = TreeMCVersion
	}
	javaMajor := o.JavaMajor
	fb := "fb"
	if !o.Flashback {
		fb = "-"
	}
	key := version + "|" + fb + "|" + strconv.Itoa(javaMajor)
	if o.Cache {
		if hit, ok := cacheGet(treeCache, key); ok {
			return hit.(map[string]any)
		}
	}

	mods := append([]Mod{}, TreeClientMods...)
	if o.Flashback {
		for _, m := range TreeOptionalMods {
			mods = append(mods, Mod{Slug: m.Slug, Title: m.Title})
		}
	}
	optional := []map[string]any{}
	for _, m := range TreeOptionalMods {
		optional = append(optional, map[string]any{
			"slug": m.Slug, "title": m.Title, "size": m.Size, "note": m.Note,
			"included": o.Flashback,
		})
	}
	plan := map[string]any{
		"mcVersion": version, "loader": "fabric", "mode": "treeclient", "pinned": true,
		"foundation": nil, "optional": optional, "flashback": o.Flashback,
		"mods": len(mods), "installable": []map[string]any{}, "skipped": []map[string]any{},
		"covered": []map[string]any{}, "optimizedAvailable": false,
		"java": PlanJava(version, nil), "loaderVersion": nil, "error": "",
	}
	plan["loaderVersion"] = LoaderFor(o.Ctx, version, "fabric")

	entries := ResolveExtras(o.Ctx, version, "fabric", 8, mods, javaMajor)
	installable := []map[string]any{}
	skipped := []map[string]any{}
	for _, e := range entries {
		if e["version"] == nil {
			skipped = append(skipped, e)
		} else {
			installable = append(installable, e)
		}
	}
	plan["installable"] = installable
	plan["skipped"] = skipped
	if o.Cache {
		cachePut(treeCache, key, plan)
	}
	return plan
}

// Resolve is the full plan for one Minecraft version: which FO release matches,
// which extras are installable, which FO already covers, and the loader.
func Resolve(ctx context.Context, mcVersion, loader string) map[string]any {
	if loader == "" {
		loader = "fabric"
	}
	plan := map[string]any{
		"mcVersion": mcVersion, "loader": loader,
		"optimizedAvailable": false, "fo": nil,
		"extras": []map[string]any{}, "installable": []map[string]any{},
		"skipped": []map[string]any{}, "covered": []map[string]any{},
		"java": PlanJava(mcVersion, nil), "error": "",
	}
	fo, err := FoFor(ctx, mcVersion)
	if err != nil {
		plan["error"] = "Fabulously Optimized lookup failed: " + err.Error()
	}
	if fo != nil {
		plan["fo"] = fo
		plan["optimizedAvailable"] = true
	}
	extras := ResolveExtras(ctx, mcVersion, loader, 5, nil, 0)
	plan["loaderVersion"] = LoaderFor(ctx, mcVersion, loader)
	plan["extras"] = extras
	installable := []map[string]any{}
	skipped := []map[string]any{}
	covered := []map[string]any{}
	for _, e := range extras {
		if e["version"] == nil {
			skipped = append(skipped, e)
			continue
		}
		if fo != nil && contains(FOMaybeProvides, str(e["slug"])) {
			covered = append(covered, e)
			continue
		}
		installable = append(installable, e)
	}
	plan["installable"] = installable
	plan["skipped"] = skipped
	plan["covered"] = covered
	return plan
}
