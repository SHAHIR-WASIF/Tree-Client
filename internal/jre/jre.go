// Package jre finds and provisions Java. It never touches worlds or settings:
// only <root>/runtimes.
package jre

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"treeclient/internal/fsx"
	"treeclient/internal/util"
)

// Info is one usable runtime as the settings panel lists it.
type Info struct {
	Path   string `json:"path"`
	Major  int    `json:"major"`
	Label  string `json:"label"`
	Source string `json:"source,omitempty"`
}

// RuntimesDir is <root>/runtimes.
func RuntimesDir(root string) string { return filepath.Join(root, "runtimes") }

// RuntimeDir is <root>/runtimes/java-<major>.
func RuntimeDir(root string, major int) string {
	return filepath.Join(RuntimesDir(root), "java-"+strconv.Itoa(major))
}

// RuntimeExe is the java binary inside a private runtime.
func RuntimeExe(root string, major int) string {
	return filepath.Join(RuntimeDir(root, major), "bin", exeName())
}

func exeName() string {
	if runtime.GOOS == "windows" {
		return "java.exe"
	}
	return "java"
}

// GuessMajor maps a Minecraft version id onto the Java major it needs.
func GuessMajor(versionID string) int {
	re := regexp.MustCompile(`^(\d+)\.(\d+)`)
	m := re.FindStringSubmatch(versionID)
	if m == nil {
		return 17
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	switch {
	case major >= 26:
		return 25
	case major == 1:
		if minor >= 20 {
			patch := 0
			parts := strings.Split(versionID, ".")
			if len(parts) > 2 {
				digits := ""
				for _, r := range parts[2] {
					if r >= '0' && r <= '9' {
						digits += string(r)
					} else {
						break
					}
				}
				patch, _ = strconv.Atoi(digits)
			}
			if minor > 20 || patch >= 5 {
				return 21
			}
			return 17
		}
		if minor >= 17 {
			return 17
		}
		return 8
	}
	return 21
}

var (
	versionRe = regexp.MustCompile(`(?i)(?:version|openjdk)\s*"?([0-9][0-9._-]*)`)
	numberRe  = regexp.MustCompile(`[0-9]+(\.[0-9]+)*`)
)

// ParseVersion reads the first line of `java -version` output.
func ParseVersion(text string) (int, string, bool) {
	line := strings.TrimSpace(strings.SplitN(strings.ReplaceAll(text, "\r\n", "\n"), "\n", 2)[0])
	if line == "" {
		return 0, "", false
	}
	candidate := ""
	if m := versionRe.FindStringSubmatch(line); m != nil {
		candidate = m[1]
	} else if m := numberRe.FindString(line); m != "" {
		candidate = m
	}
	if candidate == "" {
		return 0, "", false
	}
	parts := strings.FieldsFunc(candidate, func(r rune) bool {
		return r == '.' || r == '_' || r == '-'
	})
	major, _, ok := majorFromParts(parts)
	if !ok {
		return 0, "", false
	}
	return major, line, true
}

// majorFromParts turns dotted version segments into a Java major ("1.8" -> 8).
func majorFromParts(parts []string) (int, string, bool) {
	nums := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			continue
		}
		nums = append(nums, n)
	}
	if len(nums) == 0 {
		return 0, "", false
	}
	major := nums[0]
	if major == 1 && len(nums) > 1 {
		major = nums[1]
	}
	return major, "", true
}

// readVersion runs `<exe> -version` with a hard 8 s cap. A hung or bogus
// java.exe must never stall the scan.
func readVersion(exe string) (int, string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-version")
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return 0, "", false
	}
	return ParseVersion(string(out))
}

// probeVersion identifies a runtime, preferring the JDK's own `release`
// file over spawning `java -version`: every real JDK ships one, reading it
// is a single small file instead of a process spawn per candidate (the
// scan measured ~470 ms exec'ing, ~tens of ms reading). A bare java.exe
// without a release file beside its home falls back to the exec probe.
func probeVersion(exe string) (int, string, bool) {
	home := filepath.Dir(filepath.Dir(exe))
	if b, err := os.ReadFile(filepath.Join(home, "release")); err == nil {
		if major, label, ok := parseReleaseFile(string(b)); ok {
			return major, label, true
		}
	}
	return readVersion(exe)
}

// parseReleaseFile reads JAVA_VERSION (and IMPLEMENTOR for the label) out
// of a JDK release file.
func parseReleaseFile(content string) (int, string, bool) {
	version := ""
	vendor := ""
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "JAVA_VERSION="):
			version = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "JAVA_VERSION=")), `"`)
		case strings.HasPrefix(line, "IMPLEMENTOR="):
			vendor = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "IMPLEMENTOR=")), `"`)
		}
	}
	if version == "" {
		return 0, "", false
	}
	parts := strings.FieldsFunc(version, func(r rune) bool {
		return r == '.' || r == '_' || r == '-'
	})
	major, _, ok := majorFromParts(parts)
	if !ok {
		return 0, "", false
	}
	label := "Java " + version
	if vendor != "" {
		label = vendor + " " + version
	}
	return major, label, true
}

// candidatePaths mirrors launcher.detectJava's search order.
func candidatePaths(preferred string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 32)
	add := func(p string) {
		if p == "" || !strings.HasSuffix(strings.ToLower(p), strings.ToLower(exeName())) {
			return
		}
		if !util.FileExists(p) {
			return
		}
		key := strings.ToLower(p)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, p)
	}

	add(preferred)
	if home := os.Getenv("JAVA_HOME"); home != "" {
		add(filepath.Join(home, "bin", exeName()))
	}
	for _, dir := range strings.Split(os.Getenv("PATH"), string(os.PathListSeparator)) {
		if dir != "" {
			add(filepath.Join(dir, exeName()))
		}
	}

	roots := make([]string, 0, 4)
	if v := os.Getenv("ProgramFiles"); v != "" {
		roots = append(roots, v)
	}
	if v := os.Getenv("ProgramFiles(x86)"); v != "" {
		roots = append(roots, v)
	}
	if v := os.Getenv("LOCALAPPDATA"); v != "" {
		roots = append(roots, filepath.Join(v, "Programs"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, filepath.Join(home, ".jdks"))
	}
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			add(filepath.Join(root, e.Name(), "bin", exeName()))
			if strings.EqualFold(e.Name(), "java") {
				subs, err := os.ReadDir(filepath.Join(root, e.Name()))
				if err != nil {
					continue
				}
				for _, s := range subs {
					add(filepath.Join(root, e.Name(), s.Name(), "bin", exeName()))
				}
			}
		}
	}
	return out
}

var (
	detectMu       sync.Mutex
	detectCache    []Info
	detectCacheKey string
	detectCacheAt  time.Time
)

// Detect probes every candidate concurrently (six lanes) and returns the usable
// ones sorted newest first, shortest path winning ties.
func Detect(preferred string) []Info {
	// Cache first: walking the candidate roots costs more than the cached
	// answer is worth re-checking, and the set only changes on installs
	// (InvalidateDetect).
	if preferred == "" {
		detectMu.Lock()
		if detectCache != nil {
			cached := detectCache
			detectMu.Unlock()
			return cached
		}
		detectMu.Unlock()
	}
	paths := candidatePaths(preferred)

	detectMu.Lock()
	// Session-long cache: the runtime set only changes when the launcher
	// itself downloads one (InvalidateDetect), so re-probing every minute
	// just burned ~0.5 s of process spawns for the same answer.
	if preferred == "" && detectCache != nil {
		cached := detectCache
		detectMu.Unlock()
		return cached
	}
	detectMu.Unlock()

	type result struct {
		info Info
		ok   bool
	}
	results := make([]result, len(paths))
	var wg sync.WaitGroup
	var next int64
	var mu sync.Mutex
	lanes := 6
	if len(paths) < lanes {
		lanes = len(paths)
	}
	for i := 0; i < lanes; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := int(next)
				next++
				mu.Unlock()
				if i >= len(paths) {
					return
				}
				major, label, ok := probeVersion(paths[i])
				results[i] = result{Info{Path: paths[i], Major: major, Label: label}, ok}
			}
		}()
	}
	wg.Wait()

	out := make([]Info, 0, len(results))
	for _, r := range results {
		if r.ok {
			out = append(out, r.info)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Major != out[j].Major {
			return out[i].Major > out[j].Major
		}
		return len(out[i].Path) < len(out[j].Path)
	})

	if preferred == "" {
		detectMu.Lock()
		detectCache = out
		detectCacheKey = ""
		detectCacheAt = time.Now()
		detectMu.Unlock()
	}
	return out
}

// InvalidateDetect drops the session detection cache (called after a download).
func InvalidateDetect() {
	detectMu.Lock()
	detectCache = nil
	detectCacheAt = time.Time{}
	detectMu.Unlock()
}

// PickBest chooses the smallest installed major that satisfies needMajor.
func PickBest(list []Info, needMajor int) *Info {
	var best *Info
	for i := range list {
		if list[i].Path == "" || list[i].Major < needMajor {
			continue
		}
		if best == nil || list[i].Major < best.Major {
			best = &list[i]
		}
	}
	return best
}

// TemurinURL is the Adoptium download for a feature release.
func TemurinURL(major int) string {
	osName := "linux"
	switch runtime.GOOS {
	case "windows":
		osName = "windows"
	case "darwin":
		osName = "mac"
	}
	arch := "x64"
	if runtime.GOARCH == "arm64" {
		arch = "aarch64"
	}
	return "https://api.adoptium.net/v3/binary/latest/" + strconv.Itoa(major) + "/ga/" + osName + "/" + arch + "/jre/hotspot/normal/eclipse"
}

// Progress is the callback shape the renderer already listens for.
type Progress struct {
	Phase   string `json:"phase"`
	Current int64  `json:"current"`
	Total   int64  `json:"total"`
	File    string `json:"file"`
	Note    string `json:"note,omitempty"`
	Kind    string `json:"kind,omitempty"`
}

// Channels carries the two renderer sinks plus a cancel signal.
type Channels struct {
	Progress func(Progress)
	Log      func(line, kind string)
	Ctx      context.Context
}

func (c Channels) note(p Progress) {
	if c.Progress != nil {
		c.Progress(p)
	}
}

func (c Channels) log(line, kind string) {
	if c.Log != nil {
		c.Log(line, kind)
	}
}

func (c Channels) aborted() bool {
	return c.Ctx != nil && c.Ctx.Err() != nil
}

// download streams url to dest, emitting progress every ~350 ms.
func download(url, dest string, ch Channels) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "TreeClient/2.0")
	if ch.Ctx != nil {
		req = req.WithContext(ch.Ctx)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("java download failed (%d)", res.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()

	total := res.ContentLength
	var received int64
	last := time.Now()
	buf := make([]byte, 256<<10)
	for {
		n, readErr := res.Body.Read(buf)
		if n > 0 {
			if _, err := out.Write(buf[:n]); err != nil {
				return err
			}
			received += int64(n)
			if time.Since(last) >= 350*time.Millisecond {
				last = time.Now()
				ch.note(Progress{Phase: "java", Current: received, Total: total, File: "Java runtime", Note: "downloading JRE"})
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if total <= 0 {
		total = received
	}
	ch.note(Progress{Phase: "java", Current: received, Total: total, File: "Java runtime", Note: "downloaded"})
	return nil
}

// findJavaExe walks up to depth levels looking for bin/java(.exe).
func findJavaExe(dir string, depth int) string {
	if depth < 0 {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	want := strings.ToLower(exeName())
	for _, e := range entries {
		if !e.IsDir() && strings.ToLower(e.Name()) == want {
			return filepath.Join(dir, e.Name())
		}
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if found := findJavaExe(filepath.Join(dir, e.Name()), depth-1); found != "" {
			return found
		}
	}
	return ""
}

// extractRuntime unpacks the Temurin archive and moves the real runtime root
// (the parent of bin/) into destDir, dropping the archive's wrapper folder.
func extractRuntime(zipPath, destDir string) (string, error) {
	_ = os.RemoveAll(destDir)
	stage := destDir + "-stage"
	_ = os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return "", err
	}
	if _, err := fsx.ExtractZip(zipPath, stage); err != nil {
		_ = os.RemoveAll(stage)
		return "", fmt.Errorf("downloaded Java archive is invalid: %w", err)
	}
	javaExe := findJavaExe(stage, 4)
	if javaExe == "" {
		_ = os.RemoveAll(stage)
		return "", errors.New("downloaded Java archive is invalid")
	}
	runtimeRoot := filepath.Dir(filepath.Dir(javaExe))
	if err := os.MkdirAll(filepath.Dir(destDir), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(runtimeRoot, destDir); err != nil {
		return "", err
	}
	_ = os.RemoveAll(stage)
	finalExe := filepath.Join(destDir, "bin", exeName())
	if !util.FileExists(finalExe) {
		return "", errors.New("java extraction failed")
	}
	InvalidateDetect()
	return finalExe, nil
}

// Ensure reuses a private runtime, then a system install, then downloads
// Temurin (exact major, then 21, then 17).
func Ensure(root string, needMajor int, ch Channels) (string, error) {
	if needMajor <= 0 {
		needMajor = 17
	}
	if cached := RuntimeExe(root, needMajor); util.FileExists(cached) {
		ch.log("Using downloaded Java "+strconv.Itoa(needMajor)+" runtime.", "sys")
		return cached, nil
	}
	if best := PickBest(Detect(""), needMajor); best != nil {
		label := best.Label
		if label == "" {
			label = strconv.Itoa(best.Major)
		}
		ch.log("Using system Java ("+label+").", "sys")
		return best.Path, nil
	}
	ch.log("No Java "+strconv.Itoa(needMajor)+"+ on this PC - downloading a private runtime...", "sys")

	tried := make([]string, 0, 3)
	seen := map[int]bool{}
	var lastErr error
	for _, major := range []int{needMajor, 21, 17} {
		if seen[major] {
			continue
		}
		seen[major] = true
		tried = append(tried, strconv.Itoa(major))
		if ch.aborted() {
			return "", util.ErrCancelled
		}
		zipPath := filepath.Join(RuntimesDir(root), ".dl-java-"+strconv.Itoa(major)+".zip")
		ch.note(Progress{Phase: "java", File: "Java " + strconv.Itoa(major) + " runtime", Note: "downloading JRE"})
		if err := download(TemurinURL(major), zipPath, ch); err != nil {
			lastErr = err
			if ch.aborted() {
				_ = os.Remove(zipPath)
				return "", util.ErrCancelled
			}
			ch.log("Java "+strconv.Itoa(major)+" download failed, trying next...", "warn")
			_ = os.Remove(zipPath)
			continue
		}
		ch.note(Progress{Phase: "java", Current: 1, Total: 1, File: "Java " + strconv.Itoa(major) + " runtime", Note: "extracting"})
		exe, err := extractRuntime(zipPath, RuntimeDir(root, major))
		_ = os.Remove(zipPath)
		if err != nil {
			lastErr = err
			ch.log("Java "+strconv.Itoa(major)+" extraction failed, trying next...", "warn")
			continue
		}
		ch.log("Java "+strconv.Itoa(major)+" runtime ready.", "sys")
		return exe, nil
	}
	msg := "Could not provision Java (tried " + strings.Join(tried, ", ") + ")."
	if lastErr != nil {
		msg += " " + lastErr.Error()
	}
	return "", errors.New(msg)
}

// InstallMajor downloads exactly one major with no LTS fallback, for the manual
// version picker.
func InstallMajor(root string, major int, ch Channels) (string, error) {
	if major <= 0 {
		major = 17
	}
	existing := RuntimeExe(root, major)
	if util.FileExists(existing) {
		ch.log("Java "+strconv.Itoa(major)+" runtime already installed.", "sys")
		return existing, nil
	}
	zipPath := filepath.Join(RuntimesDir(root), ".dl-java-"+strconv.Itoa(major)+".zip")
	ch.note(Progress{Phase: "java", File: "Java " + strconv.Itoa(major) + " runtime", Note: "downloading JRE"})
	if err := download(TemurinURL(major), zipPath, ch); err != nil {
		_ = os.Remove(zipPath)
		if ch.aborted() {
			return "", util.ErrCancelled
		}
		return "", fmt.Errorf("java %d download failed: %w", major, err)
	}
	if ch.aborted() {
		_ = os.Remove(zipPath)
		return "", util.ErrCancelled
	}
	ch.note(Progress{Phase: "java", Current: 1, Total: 1, File: "Java " + strconv.Itoa(major) + " runtime", Note: "extracting"})
	exe, err := extractRuntime(zipPath, RuntimeDir(root, major))
	_ = os.Remove(zipPath)
	if err != nil {
		return "", err
	}
	ch.log("Java "+strconv.Itoa(major)+" runtime ready.", "sys")
	return exe, nil
}

// InstalledMajors lists the private runtimes present on disk.
func InstalledMajors(root string) []int {
	out := make([]int, 0, 4)
	entries, err := os.ReadDir(RuntimesDir(root))
	if err != nil {
		return out
	}
	re := regexp.MustCompile(`^java-(\d+)$`)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		m := re.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		major, _ := strconv.Atoi(m[1])
		if util.FileExists(RuntimeExe(root, major)) {
			out = append(out, major)
		}
	}
	sort.Ints(out)
	return out
}

// List merges detected system runtimes with the private downloads.
func List(root string) []Info {
	out := make([]Info, 0, 8)
	seen := map[string]bool{}
	for _, v := range Detect("") {
		key := strings.ToLower(v.Path)
		if v.Path == "" || seen[key] {
			continue
		}
		seen[key] = true
		v.Source = "system"
		out = append(out, v)
	}
	for _, major := range InstalledMajors(root) {
		exe := RuntimeExe(root, major)
		key := strings.ToLower(exe)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, Info{Path: exe, Major: major, Label: "Tree Client runtime", Source: "downloaded"})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Major < out[j].Major })
	return out
}

// AvailableReleases asks Adoptium which feature releases exist, falling back to
// the known LTS list when the network is down.
func AvailableReleases() (releases []int, lts []int) {
	releases = []int{8, 11, 17, 21, 25}
	lts = []int{8, 11, 17, 21, 25}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.adoptium.net/v3/info/available_releases", nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", "TreeClient/2.0")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return
	}
	var body struct {
		Releases []int `json:"available_releases"`
		LTS      []int `json:"available_lts_releases"`
	}
	if err := jsonDecode(res.Body, &body); err != nil {
		return
	}
	if len(body.Releases) > 0 {
		releases = body.Releases
	}
	if len(body.LTS) > 0 {
		lts = body.LTS
	}
	sort.Sort(sort.Reverse(sort.IntSlice(releases)))
	return
}
