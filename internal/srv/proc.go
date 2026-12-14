package srv

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

/* ------------------------------------------------------------------------- */
/* live table                                                                 */
/* ------------------------------------------------------------------------- */

type logEntry struct {
	Time int64  `json:"time"`
	Kind string `json:"kind"`
	Line string `json:"line"`
}

type tpsResult struct {
	TPS1  float64 `json:"tps1"`
	TPS5  float64 `json:"tps5"`
	TPS15 float64 `json:"tps15"`
}

type liveServer struct {
	mu        sync.Mutex
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	pid       int
	status    string
	startedAt int64
	players   []string
	pset      map[string]bool
	ring      []logEntry
	tpsWait   chan tpsResult
	adopted   bool
}

func (r *liveServer) alive() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	pid := r.pid
	r.mu.Unlock()
	return pid > 0 && pidAlive(pid)
}

// rec returns (creating) the live record for one server.
func (m *Manager) rec(id string) *liveServer {
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	if m.live == nil {
		m.live = map[string]*liveServer{}
	}
	r := m.live[id]
	if r == nil {
		r = &liveServer{status: "offline", pset: map[string]bool{}}
		m.live[id] = r
	}
	return r
}

func (m *Manager) peek(id string) *liveServer {
	m.liveMu.Lock()
	defer m.liveMu.Unlock()
	return m.live[id]
}

// statusOf is the process state the UI renders ("online" only once the server
// printed its Done line, never merely because a process exists).
func (m *Manager) statusOf(id string) string {
	if r := m.peek(id); r != nil {
		r.mu.Lock()
		st := r.status
		r.mu.Unlock()
		return st
	}
	return "offline"
}

// StatusOf is the exported twin of statusOf for callers outside the package
// (the Hub asks before deciding whether a props change needs a restart).
func (m *Manager) StatusOf(id string) string { return m.statusOf(id) }

// running reports whether a live handle or a remembered pid still exists.
func (m *Manager) running(id string) bool {
	if r := m.peek(id); r != nil && r.alive() {
		return true
	}
	meta := m.Get(id)
	if meta != nil {
		pid := int(mi(meta, "pid"))
		return pid > 0 && pidAlive(pid)
	}
	return false
}

// pushLog appends to the 600-line ring and emits srv:log.
func (m *Manager) pushLog(id, line, kind string) logEntry {
	r := m.rec(id)
	if kind == "" {
		kind = "out"
	}
	if len(line) > 2000 {
		line = line[:2000]
	}
	e := logEntry{Time: time.Now().UnixMilli(), Kind: kind, Line: line}
	r.mu.Lock()
	r.ring = append(r.ring, e)
	if len(r.ring) > maxRing {
		r.ring = r.ring[len(r.ring)-maxRing:]
	}
	r.mu.Unlock()
	m.fire("srv:log", map[string]any{
		"serverId": id, "time": e.Time, "kind": e.Kind, "line": e.Line,
	})
	return e
}

func (m *Manager) setStatus(id, status string, extra map[string]any) {
	r := m.rec(id)
	r.mu.Lock()
	r.status = status
	r.mu.Unlock()
	payload := map[string]any{"serverId": id, "status": status}
	for k, v := range extra {
		payload[k] = v
	}
	m.fire("srv:status", payload)
}

var (
	reErrLine  = regexp.MustCompile(`(?i)\[.*(ERROR|FATAL).*\]|Exception|Caused by|FAILED|failed to bind|port.*in use`)
	reWarnLine = regexp.MustCompile(`(?i)WARN(ING)?\b`)
	reSysLine  = regexp.MustCompile(`(?i)Done \(|For help, type|Starting minecraft server|Stopping the server|Stopping server`)
	reJoined   = regexp.MustCompile(`([A-Za-z0-9_]{3,16}) joined the game`)
	reLeft     = regexp.MustCompile(`([A-Za-z0-9_]{3,16}) left the game`)
	reTPS      = regexp.MustCompile(`(?i)TPS from last .*?:\s*([\d.]+)(?:,\s*([\d.]+))?(?:,\s*([\d.]+))?`)
	reDone     = regexp.MustCompile(`(?i)Done \([^)]*\)! For help, type "help"|Done \([0-9.]+s\)!`)
)

func classifyKind(line string) string {
	if reErrLine.MatchString(line) {
		return "err"
	}
	if reWarnLine.MatchString(line) {
		return "warn"
	}
	if reSysLine.MatchString(line) {
		return "sys"
	}
	return "out"
}

func (m *Manager) trackPlayers(id, line string) {
	r := m.rec(id)
	if mt := reJoined.FindStringSubmatch(line); mt != nil {
		name := mt[1]
		r.mu.Lock()
		if !r.pset[name] {
			r.pset[name] = true
			r.players = append(r.players, name)
		}
		players := append([]string{}, r.players...)
		st := r.status
		r.mu.Unlock()
		m.fire("srv:status", map[string]any{"serverId": id, "status": st, "players": players})
		return
	}
	if mt := reLeft.FindStringSubmatch(line); mt != nil {
		name := mt[1]
		r.mu.Lock()
		had := r.pset[name]
		if had {
			delete(r.pset, name)
			kept := make([]string, 0, len(r.players))
			for _, p := range r.players {
				if p != name {
					kept = append(kept, p)
				}
			}
			r.players = kept
		}
		players := append([]string{}, r.players...)
		st := r.status
		r.mu.Unlock()
		if had {
			m.fire("srv:status", map[string]any{"serverId": id, "status": st, "players": players})
		}
	}
}

func (m *Manager) watchTps(id, line string) {
	r := m.rec(id)
	r.mu.Lock()
	wait := r.tpsWait
	r.mu.Unlock()
	if wait == nil {
		return
	}
	mt := reTPS.FindStringSubmatch(line)
	if mt == nil {
		return
	}
	r.mu.Lock()
	if r.tpsWait == wait {
		r.tpsWait = nil
	}
	r.mu.Unlock()
	first, _ := strconv.ParseFloat(mt[1], 64)
	second := first
	third := first
	if mt[2] != "" {
		second, _ = strconv.ParseFloat(mt[2], 64)
	}
	if mt[3] != "" {
		third, _ = strconv.ParseFloat(mt[3], 64)
	}
	select {
	case wait <- tpsResult{TPS1: first, TPS5: second, TPS15: third}:
	default:
	}
}

/* ------------------------------------------------------------------------- */
/* process control                                                            */
/* ------------------------------------------------------------------------- */

var (
	reRunJava  = regexp.MustCompile(`(?i)^["']?java["']?\s+`)
	reRunCall  = regexp.MustCompile(`(?i)^@call\s+`)
	reRunSkip  = regexp.MustCompile(`(?i)^(rem|#|@echo|pause)`)
	reRunPlace = regexp.MustCompile(`(?i)%CLASSPATH%|%APP_ARGS%`)
	rePortBusy = regexp.MustCompile(`(?i)failed to bind|address already in use|port.*in use`)
)

// buildArgs turns a server row into the java argv. Forge/NeoForge installs
// keep their argv in run.bat/run.sh, so the last java line is re-parsed here
// instead of shelling out to the script.
func (m *Manager) buildArgs(meta map[string]any) (jvm []string, game []string, err error) {
	mem := mi(meta, "ramMB")
	if mem < 512 {
		mem = 2048
	}
	jvm = []string{
		"-Xmx" + strconv.FormatInt(mem, 10) + "M",
		"-Xms" + strconv.FormatInt(minInt64(mem, 1024), 10) + "M",
	}
	sw := strings.ToLower(ms(meta, "software"))
	if sw == "forge" || sw == "neoforge" {
		dir := m.ServerDir(ms(meta, "id"))
		script := ""
		if launch, ok := meta["launch"].(map[string]any); ok {
			script = ms(launch, "runScript")
		}
		if script == "" {
			if _, statErr := os.Stat(filepath.Join(dir, "run.bat")); statErr == nil {
				script = "run.bat"
			} else {
				script = "run.sh"
			}
		}
		full := filepath.Join(dir, script)
		raw, rerr := os.ReadFile(full)
		if rerr != nil {
			return nil, nil, errors.New("Server run script is missing (" + script + "). Reinstall the server.")
		}
		last := ""
		for _, ln := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
			t := strings.TrimSpace(ln)
			if t == "" || reRunSkip.MatchString(t) {
				continue
			}
			last = t
		}
		last = reRunCall.ReplaceAllString(last, "")
		last = reRunJava.ReplaceAllString(last, "")
		fields := strings.Fields(last)
		args := make([]string, 0, len(fields))
		for _, f := range fields {
			f = strings.TrimSpace(reRunPlace.ReplaceAllString(f, ""))
			if f != "" {
				args = append(args, f)
			}
		}
		if len(args) == 0 {
			return nil, nil, errors.New("Could not parse the server run script.")
		}
		return jvm, args, nil
	}
	jar := ms(meta, "jar")
	if jar == "" {
		jar = "server.jar"
	}
	return jvm, []string{"-jar", jar, "nogui"}, nil
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// Start launches the server and wires the console.
func (m *Manager) Start(id string) (map[string]any, error) {
	meta := m.Get(id)
	if meta == nil {
		return nil, errors.New("Server not found.")
	}
	r := m.rec(id)
	if r.alive() {
		return nil, errors.New("Server is already running.")
	}
	if !m.ReadEula(id) {
		return nil, errors.New("Accept the Mojang EULA first (dashboard checkbox).")
	}
	dir := m.ServerDir(id)
	mc := ms(meta, "version")
	jm := int(mi(meta, "javaMajor"))
	if jm == 0 {
		jm = guessMajorFor(mc)
	}
	javaPath := ms(meta, "javaPath")
	if javaPath == "" || !fileExists(javaPath) {
		path, jerr := m.ensureJava(jm, nil)
		if jerr != nil {
			return nil, jerr
		}
		javaPath = path
	}
	meta["javaPath"] = javaPath
	meta["javaMajor"] = jm
	m.Save(meta)

	port := int(mi(meta, "port"))
	if port == 0 {
		port = 25565
	}
	if pf := PortFree(port); !mb(pf, "free") {
		reason := ms(pf, "reason")
		if reason == "" {
			reason = "in use"
		}
		return nil, errors.New("Port " + strconv.Itoa(port) + " is busy (" + reason + "). Change it in Settings.")
	}
	jvm, game, err := m.buildArgs(meta)
	if err != nil {
		return nil, err
	}

	m.setStatus(id, "starting", nil)
	m.pushLog(id, "TreeClient :: starting "+ms(meta, "name")+" ("+ms(meta, "software")+" "+mc+")", "sys")

	argv := append(append([]string{}, jvm...), game...)
	cmd := exec.Command(javaPath, argv...)
	cmd.Dir = dir
	cmd.SysProcAttr = hiddenProcAttr()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.setStatus(id, "offline", nil)
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		m.setStatus(id, "offline", nil)
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		m.setStatus(id, "offline", nil)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		m.setStatus(id, "offline", nil)
		return nil, err
	}

	r = m.rec(id)
	r.mu.Lock()
	r.cmd = cmd
	r.stdin = stdin
	r.pid = cmd.Process.Pid
	r.startedAt = time.Now().UnixMilli()
	r.status = "starting"
	r.players = []string{}
	r.pset = map[string]bool{}
	r.adopted = false
	r.mu.Unlock()

	meta["pid"] = cmd.Process.Pid
	m.Save(meta)

	onData := func(rd io.Reader) {
		sc := bufio.NewScanner(rd)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			ln := strings.TrimRight(sc.Text(), "\r")
			if ln == "" {
				continue
			}
			kind := classifyKind(ln)
			m.pushLog(id, ln, kind)
			m.trackPlayers(id, ln)
			m.watchTps(id, ln)
			if reDone.MatchString(ln) && m.statusOf(id) == "starting" {
				m.setStatus(id, "online", nil)
				m.LanBroadcastStart(id)
			}
		}
	}
	go onData(stdout)
	go onData(stderr)

	err = cmd.Wait()
	wasStopping := m.statusOf(id) == "stopping"
	exitCode := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	r = m.rec(id)
	r.mu.Lock()
	r.cmd = nil
	r.stdin = nil
	r.pid = 0
	r.status = "offline"
	r.mu.Unlock()
	m.LanBroadcastStop(id)
	suffix := ""
	if !wasStopping {
		suffix = " — unexpected. See errors above."
	}
	kind := "sys"
	if !wasStopping && exitCode != 0 {
		kind = "err"
	}
	m.pushLog(id, "TreeClient :: server process exited (code "+strconv.Itoa(exitCode)+")"+suffix, kind)
	m.setStatus(id, "offline", map[string]any{"code": exitCode})
	if saved := m.Get(id); saved != nil {
		delete(saved, "pid")
		m.Save(saved)
	}
	return map[string]any{"ok": true, "pid": cmd.Process.Pid}, nil
}

// SendLine writes one console command (stop/end route to Stop).
func (m *Manager) SendLine(id, line string) (map[string]any, error) {
	r := m.peek(id)
	if r == nil || !r.alive() {
		return nil, errors.New("Server is not running.")
	}
	clean := strings.TrimSpace(regexp.MustCompile(`[\r\n]+`).ReplaceAllString(line, " "))
	if len(clean) > 500 {
		clean = clean[:500]
	}
	if clean == "" {
		return nil, errors.New("Empty command.")
	}
	if strings.EqualFold(clean, "stop") || strings.EqualFold(clean, "end") {
		return m.Stop(id, false)
	}
	r.mu.Lock()
	stdin := r.stdin
	r.mu.Unlock()
	if stdin == nil {
		return nil, errors.New("Server console is not attached.")
	}
	if _, err := io.WriteString(stdin, clean+"\n"); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// Stop sends the graceful "stop" and force-kills after 20 s.
func (m *Manager) Stop(id string, force bool) (map[string]any, error) {
	r := m.peek(id)
	meta := m.Get(id)
	alive := r != nil && r.alive()
	if !alive && !force {
		m.setStatus(id, "offline", nil)
		return map[string]any{"ok": true, "already": true}, nil
	}
	m.setStatus(id, "stopping", nil)
	m.pushLog(id, "TreeClient :: stopping server gracefully (stop)…", "sys")
	if alive {
		r.mu.Lock()
		stdin := r.stdin
		pid := r.pid
		r.mu.Unlock()
		if stdin != nil {
			_, _ = io.WriteString(stdin, "stop\n")
		}
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			time.Sleep(500 * time.Millisecond)
			if !pidAlive(pid) {
				break
			}
		}
		if pidAlive(pid) {
			m.pushLog(id, "TreeClient :: still running after 20s — force killing.", "warn")
			taskkill(pid)
		}
	}
	if r != nil {
		r.mu.Lock()
		r.cmd = nil
		r.stdin = nil
		r.pid = 0
		r.status = "offline"
		r.mu.Unlock()
	}
	m.LanBroadcastStop(id)
	m.setStatus(id, "offline", map[string]any{"code": 0})
	if meta != nil {
		delete(meta, "pid")
		m.Save(meta)
	}
	return map[string]any{"ok": true}, nil
}

// Kill is the hard stop, including adopted orphans known only by pid.
func (m *Manager) Kill(id string) (map[string]any, error) {
	r := m.peek(id)
	if r != nil && r.alive() {
		m.pushLog(id, "TreeClient :: force kill.", "warn")
		r.mu.Lock()
		pid := r.pid
		r.mu.Unlock()
		taskkill(pid)
	}
	meta := m.Get(id)
	if meta != nil {
		if pid := int(mi(meta, "pid")); pid > 0 && pidAlive(pid) {
			taskkill(pid)
		}
		delete(meta, "pid")
		m.Save(meta)
	}
	if r != nil {
		r.mu.Lock()
		r.cmd = nil
		r.stdin = nil
		r.pid = 0
		r.status = "offline"
		r.mu.Unlock()
	}
	m.LanBroadcastStop(id)
	m.setStatus(id, "offline", map[string]any{"code": -1})
	return map[string]any{"ok": true}, nil
}

// Restart stops, waits for the port to release, then starts again.
func (m *Manager) Restart(id string) (map[string]any, error) {
	if _, err := m.Stop(id, false); err != nil {
		return nil, err
	}
	time.Sleep(1500 * time.Millisecond)
	return m.Start(id)
}

// AdoptOrphans re-attaches to servers a previous launcher run left running
// (keep-running mode), so the dashboard shows them online instead of dead.
func (m *Manager) AdoptOrphans() {
	for _, meta := range m.List() {
		id := ms(meta, "id")
		pid := int(mi(meta, "pid"))
		if pid <= 0 || !pidAlive(pid) {
			continue
		}
		if m.peek(id) != nil {
			continue
		}
		r := m.rec(id)
		r.mu.Lock()
		r.cmd = nil
		r.stdin = nil
		r.pid = pid
		r.adopted = true
		r.startedAt = time.Now().UnixMilli()
		r.status = "online"
		r.mu.Unlock()
		m.setStatus(id, "online", map[string]any{"adopted": true})
		m.LanBroadcastStart(id)
	}
}

// StopAllForQuit gracefully stops every server that is not flagged to keep
// running, capped at 12 s so closing the launcher never hangs.
func (m *Manager) StopAllForQuit() {
	var wg sync.WaitGroup
	for _, meta := range m.List() {
		id := ms(meta, "id")
		if !m.running(id) {
			continue
		}
		if !BoolDefault(meta, "stopOnClose", true) {
			continue
		}
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if _, err := m.Stop(id, false); err != nil {
				_, _ = m.Kill(id)
			}
		}(id)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(12 * time.Second):
	}
}

/* ------------------------------------------------------------------------- */
/* live stats                                                                 */
/* ------------------------------------------------------------------------- */

// procMemMB reads the java process working set from tasklist.
func procMemMB(pid int) any {
	if pid <= 0 || !pidAlive(pid) {
		return nil
	}
	out := execTimeout("tasklist", []string{"/FI", "PID eq " + strconv.Itoa(pid), "/FO", "CSV", "/NH"}, 8000)
	if out == "" {
		return nil
	}
	mt := regexp.MustCompile(`"([\d.,\s]+)\s*K"`).FindStringSubmatch(out)
	if mt == nil {
		return nil
	}
	digits := strings.NewReplacer(",", "", ".", "", " ", "").Replace(mt[1])
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return nil
	}
	return n / 1024
}

// Stats is every measured number the dashboard shows. Nothing is invented:
// a stopped server reports offline and a null pid.
func (m *Manager) Stats(id string) (map[string]any, error) {
	meta := m.Get(id)
	if meta == nil {
		return nil, errors.New("Server not found.")
	}
	r := m.rec(id)
	liveAlive := r.alive()
	pid := 0
	if liveAlive {
		r.mu.Lock()
		pid = r.pid
		r.mu.Unlock()
	} else if p := int(mi(meta, "pid")); p > 0 && pidAlive(p) {
		pid = p
	}
	online := pid > 0

	serverMB := procMemMB(pid)
	hw := m.DetectHardware(false)
	_, freeMB := memInfoMB()
	totalMB, _ := memInfoMB()
	if mem, ok := hw["mem"].(map[string]any); ok {
		if v, ok := mem["totalMB"].(int64); ok {
			totalMB = v
		}
		if v, ok := mem["freeMB"].(int64); ok {
			freeMB = v
		}
	}

	diskMB := int64(0)
	if b := diskFreeBytes(m.ServerDir(id)); b > 0 {
		diskMB = b / 1048576
	}

	r.mu.Lock()
	players := append([]string{}, r.players...)
	startedAt := r.startedAt
	adopted := r.adopted
	status := r.status
	r.mu.Unlock()

	if cpu := systemCPUPercent(); cpu < 0 {
		_ = systemCPUPercent()
	}

	uptime := int64(0)
	if online && startedAt > 0 {
		uptime = time.Now().UnixMilli() - startedAt
	}
	if !online {
		status = "offline"
	}
	var pidOut any
	if online && pidAlive(pid) {
		pidOut = pid
	}
	return map[string]any{
		"status":   status,
		"adopted":  adopted && liveAlive == false,
		"uptime":   uptime,
		"players":  players,
		"serverMB": serverMB,
		"sysCpu":   cpuOrNeg(systemCPUPercent()),
		"sysMem":   map[string]any{"totalMB": totalMB, "freeMB": freeMB},
		"diskMB":   diskMB,
		"pid":      pidOut,
	}, nil
}

func cpuOrNeg(v int) any {
	if v < 0 {
		return nil
	}
	return v
}

// RequestTps asks a Paper/Purpur server for its TPS and waits for the reply
// line. Anything else is a real error the UI shows.
func (m *Manager) RequestTps(id string) (tpsResult, error) {
	meta := m.Get(id)
	if meta == nil {
		return tpsResult{}, errors.New("Server not found.")
	}
	sw := strings.ToLower(ms(meta, "software"))
	if sw != "paper" && sw != "purpur" {
		return tpsResult{}, errors.New("TPS readout needs Paper or Purpur.")
	}
	r := m.peek(id)
	if r == nil || !r.alive() {
		return tpsResult{}, errors.New("Server is not running.")
	}
	r.mu.Lock()
	if r.tpsWait != nil {
		r.mu.Unlock()
		return tpsResult{}, errors.New("TPS check already running.")
	}
	stdin := r.stdin
	ch := make(chan tpsResult, 1)
	r.tpsWait = ch
	r.mu.Unlock()

	if stdin == nil {
		r.mu.Lock()
		r.tpsWait = nil
		r.mu.Unlock()
		return tpsResult{}, errors.New("Server console is not attached.")
	}
	if _, err := io.WriteString(stdin, "tps\n"); err != nil {
		r.mu.Lock()
		r.tpsWait = nil
		r.mu.Unlock()
		return tpsResult{}, err
	}
	select {
	case res := <-ch:
		return res, nil
	case <-time.After(8 * time.Second):
		r.mu.Lock()
		if r.tpsWait == ch {
			r.tpsWait = nil
		}
		r.mu.Unlock()
		return tpsResult{}, errors.New("No TPS answer from the server.")
	}
}

// ConsoleHistory tails logs/latest.log so a freshly opened console shows the
// real boot output before any live line arrives.
func (m *Manager) ConsoleHistory(id string, maxBytes int64) []logEntry {
	out := []logEntry{}
	if maxBytes <= 0 {
		maxBytes = 65536
	}
	file := filepath.Join(m.ServerDir(id), "logs", "latest.log")
	st, err := os.Stat(file)
	if err != nil {
		return out
	}
	start := int64(0)
	if st.Size() > maxBytes {
		start = st.Size() - maxBytes
	}
	f, err := os.Open(file)
	if err != nil {
		return out
	}
	defer f.Close()
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return out
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return out
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	if len(lines) > 400 {
		lines = lines[len(lines)-400:]
	}
	for _, ln := range lines {
		if ln == "" {
			continue
		}
		if len(ln) > 2000 {
			ln = ln[:2000]
		}
		out = append(out, logEntry{Time: 0, Kind: classifyKind(ln), Line: ln})
	}
	return out
}

/* ------------------------------------------------------------------------- */
/* os glue                                                                    */
/* ------------------------------------------------------------------------- */

func taskkill(pid int) {
	if pid <= 0 {
		return
	}
	if isWindows() {
		_ = execTimeoutCapture("taskkill", []string{"/pid", strconv.Itoa(pid), "/T", "/F"})
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

func guessMajorFor(mc string) int { return guessJavaMajor(mc) }

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func osRelease() string {
	if isWindows() {
		if out := execTimeout("cmd", []string{"/c", "ver"}, 5000); out != "" {
			return strings.TrimSpace(out)
		}
		return "windows"
	}
	return "unknown"
}

func (m *Manager) consoleTail(id string, n int) []logEntry {
	r := m.peek(id)
	if r == nil {
		return []logEntry{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	start := 0
	if len(r.ring) > n {
		start = len(r.ring) - n
	}
	out := make([]logEntry, len(r.ring[start:]))
	copy(out, r.ring[start:])
	return out
}
