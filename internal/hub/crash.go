package hub

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"treeclient/internal/fsx"
	"treeclient/internal/inst"
	"treeclient/internal/jre"
	"treeclient/internal/modrinth"
	"treeclient/internal/provision"
	"treeclient/internal/resolver"
)

/* Crash forensics: turns a raw Minecraft crash report (or an hs_err_pid JVM log)
   into ranked, actionable causes. Every cause carries the exact line it was
   matched on so the UI can show why it blames something, and so a fix can be
   re-checked afterwards. Nothing here modifies files. */

// classToJava maps a JVM class-file major version to the Java release that
// introduced it. 65 is the single clearest "runtime is too old" signal.
var classToJava = map[int]float64{
	44: 1.1, 45: 1.1, 46: 1.2, 47: 1.3, 48: 1.4, 49: 5, 50: 6, 51: 7, 52: 8,
	53: 9, 54: 10, 55: 11, 56: 12, 57: 13, 58: 14, 59: 15, 60: 16, 61: 17,
	62: 18, 63: 19, 64: 20, 65: 21, 66: 22, 67: 23, 68: 24, 69: 25,
}

type ownerRow struct {
	re    *regexp.Regexp
	slug  string
	label string
}

// packageOwner lists the well-known library packages that appear in
// NoClassDefFoundError, mapped to the project that provides them.
var packageOwner = []ownerRow{
	{regexp.MustCompile(`org/joml/`), "joml", "JOML (math library bundled by many rendering mods)"},
	{regexp.MustCompile(`net/raphimc/immediatelyfast`), "immediatelyfast", "ImmediatelyFast"},
	{regexp.MustCompile(`me/jellydir/chaosawake`), "euphoria-patches", "Euphoria Patches"},
	{regexp.MustCompile(`io/github/fabricmc`), "fabric-api", "Fabric API"},
	{regexp.MustCompile(`net/fabricmc/`), "fabric-api", "Fabric API"},
	{regexp.MustCompile(`de/murahash/advancedchat`), "advancedchat", "AdvancedChat"},
	{regexp.MustCompile(`com/replaymod`), "replaymod", "Replay Mod"},
	{regexp.MustCompile(`de/florianmichael/viaversion`), "viafabrico", "ViaFabric+ / ViaVersion"},
}

var driverDLLs = regexp.MustCompile(`(?i)nvoglv64\.dll|nvoglv32\.dll|atidxx64\.dll|atiumdag\.dll|ig7icd64\.dll|icd12\.dll|opengl32\.dll|d3d11\.dll|dxgi\.dll|amdxx64\.dll|amfrt64\.dll`)

// safeOrder is every fix that is safe to run without asking again, in the order
// that makes a combined fix most likely to work.
var safeOrder = []string{"repair", "remove", "install", "update", "updateAll", "memory", "jvm", "setJava", "setLoader"}

/* ---------------------------------- helpers --------------------------------- */

func lineOf(text string, index int) string {
	if index < 0 || index > len(text) {
		return ""
	}
	from := strings.LastIndex(text[:index], "\n") + 1
	to := strings.Index(text[index:], "\n")
	if to < 0 {
		to = len(text)
	} else {
		to += index
	}
	line := strings.TrimSpace(text[from:to])
	if len(line) > 300 {
		line = line[:300]
	}
	return line
}

// firstMatch returns the submatches and the line the match sits on.
func firstMatch(re *regexp.Regexp, text string) ([]string, string, bool) {
	loc := re.FindStringSubmatchIndex(text)
	if loc == nil {
		return nil, "", false
	}
	return re.FindStringSubmatch(text), lineOf(text, loc[0]), true
}

// cause builds one ranked finding in the renderer's row shape.
func newCause(id, level string, confidence float64, title, why, fix, action string) map[string]any {
	if level == "" {
		level = "high"
	}
	return map[string]any{
		"id": id, "level": level, "confidence": confidence,
		"title": title, "why": why, "fix": fix,
		"action": action, "detail": "", "evidence": "",
		"file": "", "modId": "", "project": "", "target": nil,
	}
}

var modNamePatterns = []*regexp.Regexp{
	regexp.MustCompile(`Mod\s+([A-Za-z0-9_.\- ]{2,40}?)\s+(?:requires|is missing|provides|threw|attempts|wants)`),
	regexp.MustCompile(`(?i)from mod\s+([A-Za-z0-9_.\-]{2,40})`),
	regexp.MustCompile(`(?i)in mod\s+([A-Za-z0-9_.\-]{2,40})`),
	regexp.MustCompile(`@Mixin\w*\([^)]*\)\s+from\s+([A-Za-z0-9_.\-]{2,40})`),
	regexp.MustCompile(`(?i)modid['"=:\s]+([a-z0-9_-]{2,40})`),
}

// modNamesMentioned pulls the mod ids Fabric prints in its messages.
func modNamesMentioned(text string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, re := range modNamePatterns {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			n := strings.TrimSpace(m[1])
			if n == "" || n == "minecraft" || n == "fabric" || n == "java" || seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func normKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// findJarFor matches a mentioned mod name or stack package back to a jar.
func findJarFor(name string, mods []fsx.ModEntry) *fsx.ModEntry {
	if name == "" {
		return nil
	}
	needle := normKey(name)
	if needle == "" {
		return nil
	}
	for i := range mods {
		m := &mods[i]
		id := normKey(m.ID)
		title := normKey(m.Name)
		file := normKey(m.File)
		if id != "" && (id == needle || strings.Contains(needle, id) || strings.Contains(id, needle)) {
			return m
		}
		if title != "" && (title == needle || strings.Contains(title, needle) || strings.Contains(needle, title)) {
			return m
		}
		if file != "" && (file == needle || strings.Contains(file, needle)) {
			return m
		}
	}
	return nil
}

type dupPair struct {
	id    string
	files []string
}

// findDuplicates reports mod ids supplied by more than one jar.
func findDuplicates(mods []fsx.ModEntry) []dupPair {
	byID := map[string][]string{}
	for _, m := range mods {
		if m.ID == "" {
			continue
		}
		byID[m.ID] = append(byID[m.ID], m.File)
	}
	out := []dupPair{}
	for id, files := range byID {
		if len(files) > 1 {
			out = append(out, dupPair{id: id, files: files})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

/* ---------------------------------- detectors -------------------------------- */

// crashContext is what the report is read against.
type crashContext struct {
	mods          []fsx.ModEntry
	javaMajor     int
	loaderVersion string
	mcVersion     string
}

// detect returns ranked causes for one crash text.
func detect(text string, ctx crashContext) []map[string]any {
	out := []map[string]any{}
	mods := ctx.mods
	java := ctx.javaMajor

	// 1. Fabric Loader too old / unsupported.
	loaderRE := regexp.MustCompile(`(?i)(?:Unsupported or outdated|outdated) Fabric Loader version detected[^\n]*|requires Fabric Loader version\s+([0-9][0-9a-z.+-]*)|loader version\s+([0-9][0-9a-z.+-]*)\s+or later`)
	if _, line, ok := firstMatch(loaderRE, text); ok {
		want := firstSub(regexp.MustCompile(`(?i)expected\s+([0-9][0-9a-z.+-]*)`), line)
		if want == "" {
			want = firstSub(regexp.MustCompile(`(?i)requires Fabric Loader version\s+([0-9][0-9a-z.+-]*)`), line)
		}
		if want == "" {
			want = firstSub(regexp.MustCompile(`(?i)version\s+([0-9][0-9a-z.+-]*)\s+or later`), line)
		}
		got := firstSub(regexp.MustCompile(`(?i)got\s+([0-9][0-9a-z.+-]*)`), line)
		have := got
		if have == "" {
			have = ctx.loaderVersion
		}
		if have == "" {
			have = "an unknown version"
		}
		newWant := want
		if newWant == "" {
			newWant = "newer than the one installed"
		}
		c := newCause("loader", "high", 0.9,
			"Fabric Loader is too old",
			"A mod needs Fabric Loader "+newWant+", but this instance runs "+have+".",
			"Switch this instance to a newer stable Fabric Loader"+withAtLeast(want)+".",
			"setLoader")
		c["target"] = want
		c["evidence"] = line
		out = append(out, c)
	}

	// 2. Unsupported class file major version -> Java mismatch.
	classRE := regexp.MustCompile(`(?i)Unsupported class file major version\s+(\d+)`)
	if m, line, ok := firstMatch(classRE, text); ok {
		ver, _ := strconv.Atoi(m[1])
		need := classToJava[ver]
		needText := "newer"
		if need > 0 {
			needText = trimFloat(need)
		}
		blame := findJarFor(firstOf(modNamesMentioned(text)), mods)
		javaText := "unknown"
		if java > 0 {
			javaText = strconv.Itoa(java)
		}
		why := "Class file version " + m[1] + " needs Java " + needText + ", but this instance launches with Java " + javaText + "."
		if blame != nil {
			why += " The jar that needs it is " + blame.File + "."
		}
		fixMajor := need
		if fixMajor <= 0 {
			fixMajor = 21
		}
		c := newCause("java", "high", 0.92, "Java version is too old for a mod", why,
			"Run this instance on Java "+trimFloat(fixMajor)+" (or newer), or remove the mod that requires it.",
			"repair")
		if need > 0 {
			c["action"] = "setJava"
			c["target"] = int(need)
		}
		c["evidence"] = line
		if blame != nil {
			c["file"] = blame.File
			c["modId"] = blame.ID
		}
		out = append(out, c)
	}

	// 3. Unmet / missing dependencies.
	depRE := regexp.MustCompile(`(?i)Unmet dependency[^\n]*|Missing or invalid mod dependencies[^\n]*`)
	if _, line, ok := firstMatch(depRE, text); ok {
		reqRE := regexp.MustCompile(`(?i)requires\s+(?:module\s+)?['"]?([a-z0-9_.\-]{2,40})['"]?\s*(?:version\s+['"]?([^'"\s]+))?`)
		wanted := firstSub(reqRE, text)
		isFabricModule := strings.HasPrefix(wanted, "fabric-") || strings.HasPrefix(wanted, "fabric_") ||
			strings.HasPrefix(wanted, "fabricapi") || strings.HasPrefix(wanted, "quilted_")
		var owner *ownerRow
		if wanted != "" {
			probe := wanted
			if strings.HasPrefix(probe, "fabric-") {
				probe = "fabric-api"
			}
			for i := range packageOwner {
				if packageOwner[i].slug == probe {
					owner = &packageOwner[i]
					break
				}
			}
		}
		conf := 0.6
		title := "A mod is missing something it depends on"
		why := "Fabric refused to start because at least one required dependency is absent."
		fix := "Run Repair to restore missing files."
		action := "install"
		project := wanted
		if wanted != "" {
			conf = 0.85
			title = "Missing dependency: " + wanted
			why = "A mod declared that it needs \"" + wanted + "\", which is not installed"
			if isFabricModule {
				why += " — it ships inside Fabric API"
			}
			why += "."
			if isFabricModule || owner != nil {
				fix = "Install Fabric API, which provides those modules."
			} else {
				fix = "Install \"" + wanted + "\" from Modrinth."
			}
			if isFabricModule {
				project = "fabric-api"
			} else if owner != nil {
				project = owner.slug
			}
		}
		c := newCause("missing-dep", "high", conf, title, why, fix, action)
		c["project"] = project
		c["evidence"] = line
		out = append(out, c)
	}

	// 4. NoClassDefFoundError / ClassNotFoundException.
	noclassRE := regexp.MustCompile(`(?i)java\.lang\.(?:NoClassDefFoundError|ClassNotFoundException)[:\s]+([^\n]{0,160})`)
	if m, line, ok := firstMatch(noclassRE, text); ok {
		sym := strings.TrimSpace(m[1])
		probe := strings.ReplaceAll(sym, ".", "/")
		var owner *ownerRow
		for i := range packageOwner {
			if packageOwner[i].re.MatchString(probe) {
				owner = &packageOwner[i]
				break
			}
		}
		blame := findJarFor(firstOf(modNamesMentioned(text)), mods)
		id := "missing-lib"
		conf := 0.55
		title := "A required class is missing"
		why := "\"" + sym + "\" could not be loaded"
		if blame != nil {
			why += " while starting " + blame.File
		}
		why += ". "
		fix := "Repair the installation, and if it persists remove " + orDefault(blameFile(blame), "the mod named above") + "."
		action := "repair"
		project := ""
		if owner != nil {
			id = "missing-dep"
			conf = 0.8
			title = "Missing library: " + owner.label
			why += "That class belongs to " + owner.label + ", which is not present."
			fix = "Install " + owner.label + "."
			action = "install"
			project = owner.slug
		} else {
			why += "Either the file that provides it is missing or two mods disagree about it."
		}
		c := newCause(id, "high", conf, title, why, fix, action)
		c["project"] = project
		c["evidence"] = line
		if blame != nil {
			c["file"] = blame.File
			c["modId"] = blame.ID
		}
		out = append(out, c)
	}

	// 5. Mixin failures.
	mixinRE := regexp.MustCompile(`(?i)Mixin(?:apply|Transformer|apply failure|validation)[^\n]{0,200}|Mixin crash while loading mod[^\n]{0,160}|targetMod[^a-z]{0,4}([a-z0-9_-]{2,40})`)
	if m, line, ok := firstMatch(mixinRE, text); ok {
		names := modNamesMentioned(text)
		blame := findJarFor(firstOf(names), mods)
		if blame == nil {
			blame = findJarFor(firstSub(mixinRE, line), mods)
		}
		_ = m
		conf := 0.6
		title := "Mixin conflict"
		why := "A mod's Mixin patch failed to apply. This almost always means one mod is out of date or incompatible with another installed mod."
		fix := "Update every mod to a build for this Minecraft version."
		action := "updateAll"
		file := ""
		modID := ""
		if blame != nil {
			conf = 0.8
			label := firstNonEmpty(blame.Name, blame.ID)
			title = "Mixin conflict in " + label
			why = blame.File + " tried to patch game code that another mod (or a different game version) already changed, so the patch could not be applied."
			fix = "Update " + label + ", or remove it if no compatible build exists."
			action = "update"
			file = blame.File
			modID = blame.ID
		}
		c := newCause("mixin", "high", conf, title, why, fix, action)
		c["file"] = file
		c["modId"] = modID
		c["evidence"] = line
		out = append(out, c)
	}

	// 6. Duplicate mod ids.
	dupRE := regexp.MustCompile(`(?i)Duplicate mod(?: names)? for (?:ID|mod id)\s*['"]?([a-z0-9_.\-]{2,40})|is duplicated[^\n]{0,120}`)
	if m, line, ok := firstMatch(dupRE, text); ok {
		id := ""
		if len(m) > 1 && m[1] != "" {
			id = m[1]
		}
		var dupe *dupPair
		for _, d := range findDuplicates(mods) {
			if id == "" || d.id == id {
				dd := d
				dupe = &dd
				break
			}
		}
		why := "Fabric found the same mod supplied by more than one jar."
		if id != "" {
			why = "Two jars both provide mod id \"" + id + "\""
			if dupe != nil {
				why += ": " + strings.Join(dupe.files, " and ")
			}
			why += ". Fabric cannot load a mod twice."
		}
		file := ""
		if dupe != nil && len(dupe.files) > 0 {
			file = dupe.files[0]
		}
		c := newCause("duplicate", "high", 0.9, "The same mod is installed twice", why,
			"Remove the older of the duplicate jars.", "remove")
		c["file"] = file
		c["modId"] = id
		c["evidence"] = line
		out = append(out, c)
	}

	// 7. Incompatible mod set / wrong game version.
	incRE := regexp.MustCompile(`(?i)Incompatible mods were detected[^\n]*|requires (?:a )?(?:different )?(?:minecraft|game) version[^\n]{0,120}|was built for(?: a different)?(?: Minecraft)?\s+([0-9][0-9a-z.+-]*)`)
	if _, line, ok := firstMatch(incRE, text); ok {
		blame := findJarFor(firstOf(modNamesMentioned(text)), mods)
		conf := 0.65
		title := "A mod does not support this Minecraft version"
		mc := ctx.mcVersion
		if mc == "" {
			mc = "this one"
		}
		why := "Fabric reported that the installed mods are not compatible with each other or with this game version."
		file := ""
		modID := ""
		fix := "Update it to a build for " + mc + ", or remove it."
		if blame != nil {
			conf = 0.85
			why = blame.File + " was built for a different Minecraft version than " + mc + "."
			file = blame.File
			modID = blame.ID
		}
		c := newCause("incompatible", "high", conf, title, why, fix, "update")
		c["file"] = file
		c["modId"] = modID
		c["evidence"] = line
		out = append(out, c)
	}

	// 8. Corrupt or truncated jar.
	corruptRE := regexp.MustCompile(`(?i)zip END header not found|Invalid or corrupt jarfile(?:\s+([^\n]{0,120}))?|CorruptJarException[^\n]{0,120}|error in opening zip file\s*([^\n]{0,120})`)
	if m, line, ok := firstMatch(corruptRE, text); ok {
		named := ""
		for i := 1; i < len(m); i++ {
			if strings.TrimSpace(m[i]) != "" {
				named = strings.Fields(strings.TrimSpace(m[i]))[0]
				break
			}
		}
		var blame *fsx.ModEntry
		if named != "" {
			want := strings.TrimSuffix(strings.ToLower(named), ".jar")
			for i := range mods {
				if strings.Contains(strings.ToLower(mods[i].File), want) {
					blame = &mods[i]
					break
				}
			}
		}
		what := named
		if blame != nil {
			what = blame.File
		}
		if what == "" {
			what = "a jar in the mods folder"
		}
		action := "repair"
		file := ""
		if blame != nil {
			action = "update"
			file = blame.File
		}
		c := newCause("corrupt", "high", 0.9, "A mod file is damaged",
			what+" is not a readable archive — the download was interrupted or the file was modified.",
			"Re-download that mod, or repair the whole installation.", action)
		c["file"] = file
		c["evidence"] = line
		out = append(out, c)
	}

	// 9. Memory / JVM configuration.
	memRE := regexp.MustCompile(`(?i)java\.lang\.OutOfMemoryError[^\n]{0,120}|GC overhead limit exceeded|Metaspace`)
	if _, line, ok := firstMatch(memRE, text); ok {
		meta := strings.Contains(strings.ToLower(line), "metaspace")
		title := "The game ran out of memory"
		why := "The JVM was given less heap than " + strconv.Itoa(len(mods)) + " mods need."
		fix := "Raise the memory for this instance."
		action := "memory"
		if meta {
			title = "Not enough metaspace for this many mods"
			why = "Every mod loads extra classes; the metaspace limit was reached before the game finished starting."
			fix = "Remove some mods, or add -XX:MaxMetaspaceSize=512M to the JVM arguments."
			action = "jvm"
		}
		c := newCause("memory", "medium", 0.88, title, why, fix, action)
		c["evidence"] = line
		out = append(out, c)
	}

	// 10. Graphics driver / rendering.
	gpuRE := regexp.MustCompile(`(?i)(?:GLSL|OpenGL|lwjgl\.opengl|Graphics device|wglMakeCurrent|CL_CREATE_PIPE|PIX_1)[^\n]{0,140}|EXCEPTION_ACCESS_VIOLATION[^\n]{0,120}`)
	if _, line, ok := firstMatch(driverDLLs, text); ok {
		out = append(out, gpuCause(line))
	} else if _, line2, ok2 := firstMatch(gpuRE, text); ok2 {
		out = append(out, gpuCause(line2))
	}

	// 11. Missing game libraries / assets.
	libRE := regexp.MustCompile(`(?i)(?:Could not determine|Failed to find|missing|no such)[^\n]{0,80}(?:library|asset|client\.jar|natives)|UnsatisfiedLinkError[^\n]{0,140}`)
	if _, line, ok := firstMatch(libRE, text); ok {
		snippet := line
		if len(snippet) > 90 {
			snippet = snippet[:90]
		}
		c := newCause("repair", "high", 0.75, "Game files are missing or incomplete",
			"The launcher could not find a required game component ("+snippet+"), which usually means the install was interrupted.",
			"Verify files — Tree Client re-downloads exactly what is missing.", "repair")
		c["evidence"] = line
		out = append(out, c)
	}

	// 12. Nothing matched: still give the player something true.
	if len(out) == 0 {
		at := ""
		if loc := regexp.MustCompile(`at\s+([a-zA-Z0-9_.$/]{4,120})`).FindString(text); loc != "" {
			at = loc
		} else if loc := regexp.MustCompile(`Exception[^\n]{0,120}`).FindString(text); loc != "" {
			at = loc
		}
		if len(at) > 140 {
			at = at[:140]
		}
		why := "The report does not contain any of the patterns Tree Client recognises."
		if at != "" {
			why += " The first failing line is: " + at + "."
		}
		c := newCause("unknown", "info", 0.3, "No known signature matched this crash", why,
			"Copy the report and ask in Discord, or try Safe Mode to confirm whether mods are involved.", "safeMode")
		c["evidence"] = at
		out = append(out, c)
	}

	sort.SliceStable(out, func(i, j int) bool {
		ci, _ := out[i]["confidence"].(float64)
		cj, _ := out[j]["confidence"].(float64)
		if ci != cj {
			return ci > cj
		}
		_, hi := out[i]["level"]
		_ = hi
		return out[i]["level"] == "high" && out[j]["level"] != "high"
	})
	return out
}

func gpuCause(line string) map[string]any {
	dll := driverDLLs.FindString(line)
	lower := strings.ToLower(dll)
	vendor := ""
	switch {
	case strings.Contains(lower, "nvoglv") || strings.Contains(lower, "nvglv"):
		vendor = "NVIDIA"
	case strings.Contains(lower, "ati") || strings.Contains(lower, "amd"):
		vendor = "AMD"
	case strings.Contains(lower, "ig7") || strings.Contains(lower, "icd12"):
		vendor = "Intel"
	}
	conf := 0.6
	title := "Graphics driver crash"
	why := "The crash happened in the OpenGL/rendering layer."
	who := "graphics"
	if dll != "" {
		conf = 0.85
		why = "The game crashed inside " + dll + ", the "
		if vendor != "" {
			who = vendor
		}
		why += who + " driver — not inside a mod."
	}
	if vendor != "" {
		title += " (" + vendor + ")"
	}
	c := newCause("gpu", "medium", conf, title, why,
		"Update your graphics driver, and try launching without shader or rendering mods.", "safeMode")
	c["evidence"] = line
	c["detail"] = dll
	return c
}

// canFixAll returns the safe actions a diagnosis can run, ordered.
func canFixAll(causes []map[string]any) []string {
	have := map[string]bool{}
	for _, c := range causes {
		if id := toString(c["id"]); id == "unknown" || id == "gpu" {
			continue
		}
		if a := toString(c["action"]); a != "" {
			have[a] = true
		}
	}
	out := []string{}
	for _, a := range safeOrder {
		if have[a] {
			out = append(out, a)
		}
	}
	return out
}

/* -------------------------------- crash routes ------------------------------- */

func (h *Hub) addCrashRoutes() {
	r := h.routes
	r["mc:crashDiagnose"] = func(args []any) any { return h.crashDiagnose(argMap(args, 0)) }
	r["mc:crashFix"] = func(args []any) any { return h.crashFix(argMap(args, 0)) }
	r["mc:crashFixAll"] = func(args []any) any { return h.crashFixAll(argMap(args, 0)) }
	r["mc:crashVerify"] = func(args []any) any {
		o := argMap(args, 0)
		cause, _ := o["cause"].(map[string]any)
		return map[string]any{"ok": true, "check": h.verifyCause(s(o, "id"), cause)}
	}
}

// newestCrashText prefers a crash report, then an hs_err_pid log.
func newestCrashText(mcRoot string) (string, string) {
	type spec struct {
		dir   string
		match func(string) bool
	}
	specs := []spec{
		{dir: filepath.Join(mcRoot, "crash-reports"), match: func(f string) bool { return strings.HasSuffix(f, ".txt") }},
		{dir: mcRoot, match: func(f string) bool { return strings.HasPrefix(f, "hs_err_pid") }},
	}
	for _, sp := range specs {
		entries, err := os.ReadDir(sp.dir)
		if err != nil {
			continue
		}
		type entry struct {
			name string
			mod  int64
		}
		found := []entry{}
		for _, e := range entries {
			if e.IsDir() || !sp.match(e.Name()) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			found = append(found, entry{name: e.Name(), mod: info.ModTime().UnixMilli()})
		}
		if len(found) == 0 {
			continue
		}
		sort.SliceStable(found, func(i, j int) bool { return found[i].mod > found[j].mod })
		buf, err := os.ReadFile(filepath.Join(sp.dir, found[0].name))
		if err != nil {
			continue
		}
		text := string(buf)
		if len(text) > 60000 {
			text = text[:60000]
		}
		return text, found[0].name
	}
	return "", ""
}

func (h *Hub) crashDiagnose(opts map[string]any) map[string]any {
	id := s(opts, "id")
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	mcRoot := h.store.MinecraftDir(id)
	text, file := newestCrashText(mcRoot)
	scan := fsx.ScanMods(filepath.Join(mcRoot, "mods"))
	mcVersion := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
	causes := detect(text, crashContext{
		mods:          scan.Mods,
		javaMajor:     int(f(meta, "javaMajor")),
		loaderVersion: toString(meta["loaderVersion"]),
		mcVersion:     mcVersion,
	})
	// A crash report never changes, so re-diagnosing after a fix would keep
	// offering the same cause forever. Check each against the instance as it
	// is now and mark it resolved when the condition is gone.
	for _, c := range causes {
		check := h.verifyCause(id, c)
		c["resolved"] = b(check, "verified")
		c["resolveNote"] = toString(check["note"])
	}
	return map[string]any{
		"ok": true, "causes": causes, "report": text, "file": file,
		"jars": len(scan.Mods), "unreadable": len(scan.Unreadable),
		"context": map[string]any{
			"mcVersion": mcVersion, "loader": toString(meta["loader"]),
			"loaderVersion": toString(meta["loaderVersion"]), "javaMajor": int(f(meta, "javaMajor")),
		},
	}
}

// verifyCause proves a cause's underlying problem is actually gone.
func (h *Hub) verifyCause(id string, cause map[string]any) map[string]any {
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"verified": false, "note": "instance is gone"}
	}
	mcRoot := h.store.MinecraftDir(id)
	modsDir := filepath.Join(mcRoot, "mods")
	scan := fsx.ScanMods(modsDir)
	ids := map[string]bool{}
	for _, m := range scan.Mods {
		ids[m.ID] = true
		for _, p := range m.Provides {
			ids[p] = true
		}
		for _, n := range m.Nested {
			ids[n.ID] = true
		}
	}
	causeID := toString(cause["id"])
	modID := toString(cause["modId"])
	dupesLeft := false
	for _, d := range findDuplicates(scan.Mods) {
		if modID == "" || d.id == modID {
			dupesLeft = true
			break
		}
	}
	project := toString(cause["project"])
	file := toString(cause["file"])
	target := cause["target"]

	ok := false
	switch causeID {
	case "duplicate":
		ok = !dupesLeft
	case "corrupt":
		ok = len(scan.Unreadable) == 0 || (file != "" && !containsStr(scan.Unreadable, file))
	case "missing-dep":
		ok = project == "" || ids[project] || (modID != "" && ids[modID])
	case "java":
		need := toInt64(target)
		ok = need == 0 || int64(int(f(meta, "javaMajor"))) >= need
	case "loader":
		ok = toString(target) != "" && resolver.CmpVer(toString(meta["loaderVersion"]), toString(target)) >= 0
	case "repair":
		ok = provision.Verify(mcRoot, int(f(meta, "javaMajor"))).OK
	default:
		ok = false
	}
	if ok {
		return map[string]any{"verified": true, "note": ""}
	}
	why := map[string]string{
		"duplicate":   "the mod is still installed twice",
		"corrupt":     "a jar is still unreadable",
		"missing-dep": "the dependency is still missing",
		"java":        "still running Java " + orDefault(strconv.Itoa(int(f(meta, "javaMajor"))), "unknown"),
		"loader":      "loader is still " + orDefault(toString(meta["loaderVersion"]), "unknown"),
		"repair":      "some game files are still missing",
	}[causeID]
	if why == "" {
		why = "applied — confirm by launching again"
	}
	return map[string]any{"verified": false, "note": why}
}

// crashFix performs the action a cause asks for. It never claims success: the
// caller re-checks the real condition afterwards.
func (h *Hub) crashFix(opts map[string]any) map[string]any {
	id := s(opts, "id")
	action := s(opts, "action")
	target := opts["target"]
	file := filepath.Base(s(opts, "file"))
	project := s(opts, "project")
	meta := h.store.ReadMeta(id)
	if meta == nil {
		return map[string]any{"ok": false, "error": "Instance not found."}
	}
	mcRoot := h.store.MinecraftDir(id)
	modsDir := filepath.Join(mcRoot, "mods")
	say := func(line, kind string) {
		h.progress("inst-admin", map[string]any{"phase": "log", "kind": orKind(kind), "file": line})
	}

	switch action {
	case "remove":
		if file == "" {
			return map[string]any{"ok": false, "error": "No file to remove."}
		}
		src := filepath.Join(modsDir, file)
		if _, err := os.Stat(src); err != nil {
			return map[string]any{"ok": false, "error": "That file is not there any more."}
		}
		bak := filepath.Join(modsDir, ".ws-backup")
		_ = os.MkdirAll(bak, 0o755)
		stamp := strconv.FormatInt(timeNowMillis(), 36) + ".removed.bak"
		if err := copyPath(src, filepath.Join(bak, file+"."+stamp)); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		if err := os.Remove(src); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		inst.RemoveContentByFile(mcRoot, "mods", file)
		say("Removed "+file+" (kept a backup in mods/.ws-backup).", "sys")

	case "install":
		if project == "" {
			return map[string]any{"ok": false, "error": "Nothing identified to install."}
		}
		base := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
		loader := "fabric"
		if toString(meta["loader"]) == "quilt" {
			loader = "quilt"
		}
		summary, err := modrinth.InstallResolved(context.Background(),
			map[string]any{"id": project, "slug": project, "title": project},
			modrinth.DepOptions{
				DestDir: modsDir, Type: "mod", GameVersion: base,
				Loader: loader, TargetJava: int(f(meta, "javaMajor")),
			},
			modrinth.InstallHook{
				Progress: func(p map[string]any) { h.progress("inst-admin", p) },
				Log:      say,
			})
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		if len(summary.Files) == 0 {
			return map[string]any{"ok": false, "error": "No compatible build of \"" + project + "\" exists for " + base + "."}
		}
		names := []string{}
		for _, rec := range summary.Files {
			names = append(names, toString(rec["name"]))
			inst.RecordContent(mcRoot, "mods", map[string]any{
				"slug":           firstNonEmpty(toString(rec["slug"]), toString(rec["project_id"]), toString(rec["name"])),
				"title":          firstNonEmpty(toString(rec["title"]), toString(rec["name"])),
				"filename":       toString(rec["name"]),
				"version_number": toString(rec["version_number"]),
				"version_id":     toString(rec["version_id"]),
				"gameVersion":    base,
				"loader":         toString(meta["loader"]),
			})
		}
		say("Installed "+strings.Join(names, ", ")+".", "sys")

	case "update", "updateAll":
		manifest := provision.ReadManifest(mcRoot)
		if manifest == nil {
			manifest = h.blankManifest(id, "unknown",
				firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"])),
				toString(meta["loader"]), toString(meta["loaderVersion"]), int(f(meta, "javaMajor")))
		}
		mcVersion := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
		if action == "update" && file != "" {
			var rec map[string]any
			for _, m := range manifest.Mods {
				if toString(m["file"]) == file {
					rec = m
					break
				}
			}
			if rec == nil {
				return map[string]any{"ok": false, "error": "That mod is not in this instance manifest — use Delete instead, or add it from Content."}
			}
			one := *manifest
			one.Mods = []map[string]any{rec}
			one.Backups = map[string]string{}
			res := provision.ApplyUpdates(context.Background(), mcRoot, &one, mcVersion, int(f(meta, "javaMajor")), h.provChannels("inst-admin", context.Background()))
			_, _ = provision.WriteManifest(mcRoot, manifest)
			if rows, ok := res["updated"].([]map[string]any); !ok || len(rows) == 0 {
				return map[string]any{"ok": false, "error": "No newer compatible build was found for it."}
			}
		} else {
			res := provision.ApplyUpdates(context.Background(), mcRoot, manifest, mcVersion, int(f(meta, "javaMajor")), h.provChannels("inst-admin", context.Background()))
			_, _ = provision.WriteManifest(mcRoot, manifest)
			if rows, ok := res["updated"].([]map[string]any); ok {
				say("Updated "+strconv.Itoa(len(rows))+" mod(s).", "sys")
			}
		}

	case "setJava":
		major := int(toInt64(target))
		if major == 0 {
			major = int(f(meta, "javaBaseline"))
		}
		if major == 0 {
			major = 21
		}
		p, err := jre.Ensure(h.store.Root(), major, h.jreChannels("inst-admin", context.Background()))
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		meta["javaPath"] = p
		meta["javaMajor"] = major
		_ = h.store.WriteMeta(meta)
		say("This instance now runs Java "+strconv.Itoa(major)+".", "sys")

	case "setLoader":
		base := firstNonEmpty(toString(meta["baseVersion"]), toString(meta["version"]))
		loader := "fabric"
		if toString(meta["loader"]) == "quilt" {
			loader = "quilt"
		}
		r, err := provision.Install(context.Background(), mcRoot, base, loader,
			h.provChannels("inst-admin", context.Background()), toString(target), "")
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		meta["version"] = r.VersionID
		meta["loaderVersion"] = firstNonEmpty(r.LoaderVersion, toString(target))
		_ = h.store.WriteMeta(meta)
		say("Fabric Loader is now "+toString(meta["loaderVersion"])+".", "sys")

	case "repair":
		check := h.inspectInstanceFiles(id)
		if !b(check, "ok") {
			return check
		}
		missing, _ := check["missing"].([]map[string]any)
		if len(missing) == 0 {
			say("Nothing was missing — the files are complete.", "sys")
			break
		}
		say(strconv.Itoa(len(missing))+" file(s) missing — re-downloading…", "warn")
		if r := h.repairInstance(id); !b(r, "ok") {
			return r
		}

	case "memory":
		capMB := int64(totalMemMB())
		mem := int64(4096)
		if capMB > 0 {
			mem = ((capMB - 1500) / 512) * 512
			if mem < 2048 {
				mem = 2048
			}
			if mem > 4096 {
				mem = 4096
			}
		}
		meta["memory"] = mem
		_ = h.store.WriteMeta(meta)
		say("Memory for this instance set to "+strconv.FormatInt(mem, 10)+" MB.", "sys")

	case "jvm":
		cur := toString(meta["jvmArgs"])
		if !strings.Contains(strings.ToLower(cur), "maxmetaspacesize") {
			if strings.TrimSpace(cur) != "" {
				cur = strings.TrimSpace(cur) + " "
			}
			meta["jvmArgs"] = cur + "-XX:MaxMetaspaceSize=512M"
		}
		_ = h.store.WriteMeta(meta)
		say("Added -XX:MaxMetaspaceSize=512M to this instance.", "sys")

	default:
		return map[string]any{"ok": false, "error": "No automatic fix exists for that — follow the manual steps shown."}
	}
	return map[string]any{"ok": true}
}

// crashFixAll runs the safe actions one at a time, proves each, then
// re-diagnoses what is left.
func (h *Hub) crashFixAll(opts map[string]any) map[string]any {
	id := s(opts, "id")
	diag := h.crashDiagnose(map[string]any{"id": id})
	if !b(diag, "ok") {
		return diag
	}
	causes, _ := diag["causes"].([]map[string]any)
	plan := canFixAll(causes)
	steps := []map[string]any{}
	for _, action := range plan {
		var cause map[string]any
		for _, c := range causes {
			if toString(c["action"]) == action && !b(c, "resolved") {
				cause = c
				break
			}
		}
		if cause == nil {
			continue
		}
		out := h.crashFix(map[string]any{
			"id": id, "action": action, "target": cause["target"],
			"file": toString(cause["file"]), "project": toString(cause["project"]),
		})
		check := h.verifyCause(id, cause)
		note := toString(out["error"])
		if note == "" {
			note = toString(check["note"])
		}
		steps = append(steps, map[string]any{
			"action": action, "title": toString(cause["title"]),
			"ok": b(out, "ok"), "verified": b(check, "verified"), "note": note,
		})
	}
	after := h.crashDiagnose(map[string]any{"id": id})
	remaining := []map[string]any{}
	if list, ok := after["causes"].([]map[string]any); ok {
		for _, c := range list {
			if toString(c["level"]) == "high" {
				remaining = append(remaining, c)
			}
		}
	}
	return map[string]any{"ok": true, "steps": steps, "remaining": remaining}
}

/* ---------------------------------- small bits ------------------------------ */

func firstSub(re *regexp.Regexp, text string) string {
	m := re.FindStringSubmatch(text)
	if len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func firstOf(list []string) string {
	if len(list) > 0 {
		return list[0]
	}
	return ""
}

func withAtLeast(ver string) string {
	if ver == "" {
		return ""
	}
	return " (at least " + ver + ")"
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func blameFile(m *fsx.ModEntry) string {
	if m == nil {
		return ""
	}
	return m.File
}

// timeNowMillis keeps the backup stamp in one place.
func timeNowMillis() int64 { return nowMillis() }
