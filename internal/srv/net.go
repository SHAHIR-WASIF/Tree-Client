package srv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

/* ------------------------------------------------------------------------- */
/* process helpers                                                            */
/* ------------------------------------------------------------------------- */

// execTimeout runs a console tool and returns stdout, or "" when the tool is
// missing, errors or times out. servers.js wrapped execFile the same way: the
// leuncher never dies because wmic or netsh is absent.
func execTimeout(name string, args []string, ms int) string {
	if ms <= 0 {
		ms = 8000
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(ms)*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = hiddenProcAttr()
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return ""
	}
	return string(out)
}

/* ------------------------------------------------------------------------- */
/* hardware                                                                   */
/* ------------------------------------------------------------------------- */

// DetectHardware reports the real box: CPU, RAM, GPU, free disk and the NIC
// addresses. Held for 60 s because the wizard, the dashboard and the create
// dialog all ask within a couple of seconds of each other.
func (m *Manager) DetectHardware(force bool) map[string]any {
	m.hwMu.Lock()
	if !force && m.hwValid && time.Since(m.hwAt) < 60*time.Second {
		data := m.hwData
		m.hwMu.Unlock()
		return data
	}
	m.hwMu.Unlock()

	_, freeMB := memInfoMB()
	totalMB, _ := memInfoMB()

	// CPU model: wmic first (still present on most installs), then the CIM
	// cmdlet on builds where wmic was removed.
	cpuModel := "Unknown"
	if out := execTimeout("wmic", []string{"cpu", "get", "name"}, 9000); out != "" {
		cpuModel = firstMeaningfulLine(out, "name")
	} else if out := execTimeout("powershell", []string{"-NoProfile", "-Command",
		"(Get-CimInstance Win32_Processor | Select-Object -First 1).Name"}, 12000); out != "" {
		cpuModel = firstMeaningfulLine(out, "")
	}
	if cpuModel == "" {
		cpuModel = "Unknown"
	}
	if len(cpuModel) > 120 {
		cpuModel = cpuModel[:120]
	}

	gpu := "Unknown"
	if out := execTimeout("wmic", []string{"path", "win32_VideoController", "get", "name"}, 9000); out != "" {
		names := meaningfulLines(out, "name")
		if len(names) > 2 {
			names = names[:2]
		}
		if len(names) > 0 {
			gpu = strings.Join(names, " + ")
			if len(gpu) > 120 {
				gpu = gpu[:120]
			}
		}
	}

	diskMB := int64(0)
	if b := diskFreeBytes(m.ServersDir()); b > 0 {
		diskMB = b / 1048576
	}

	nets := []map[string]any{}
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, ifc := range ifaces {
			addrs, aerr := ifc.Addrs()
			if aerr != nil {
				continue
			}
			for _, a := range addrs {
				var ip net.IP
				switch v := a.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
					continue
				}
				family := "IPv6"
				if ip.To4() != nil {
					family = "IPv4"
				}
				nets = append(nets, map[string]any{"name": ifc.Name, "ip": ip.String(), "family": family})
			}
		}
	}
	if len(nets) > 12 {
		nets = nets[:12]
	}

	cores := runtime.NumCPU()
	if cores < 1 {
		cores = 1
	}
	data := map[string]any{
		"cpu":  map[string]any{"model": cpuModel, "cores": cores, "threads": cores},
		"mem":  map[string]any{"totalMB": totalMB, "freeMB": freeMB},
		"gpu":  gpu,
		"disk": map[string]any{"freeMB": diskMB},
		"os": map[string]any{
			"platform": runtime.GOOS,
			"release":  osRelease(),
			"arch":     runtime.GOARCH,
		},
		"net": nets,
	}

	m.hwMu.Lock()
	m.hwData = data
	m.hwAt = time.Now()
	m.hwValid = true
	m.hwMu.Unlock()
	return data
}

func firstMeaningfulLine(out, skip string) string {
	lines := meaningfulLines(out, skip)
	if len(lines) == 0 {
		return ""
	}
	return lines[0]
}

func meaningfulLines(out, skip string) []string {
	res := []string{}
	for _, ln := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		if skip != "" && strings.EqualFold(t, skip) {
			continue
		}
		res = append(res, t)
	}
	return res
}

// RecommendResources never eats the whole PC: 37.5% of RAM, capped at 8 GB,
// with player/view-distance numbers scaled off the result.
func RecommendResources(totalMB int64) map[string]any {
	total := totalMB
	if total <= 0 {
		total = 4096
	}
	ramMB := (total * 375 / 1000) / 512 * 512
	if ramMB < 1024 {
		ramMB = 1024
	}
	if ramMB > 8192 {
		ramMB = 8192
	}
	ramGB := float64(ramMB) / 1024.0
	players := int(ramGB*3 + 0.5)
	if players < 4 {
		players = 4
	}
	if players > 32 {
		players = 32
	}
	view := 8
	sim := 6
	if ramMB >= 6144 {
		view = 10
		sim = 8
	}
	return map[string]any{
		"ramMB":              ramMB,
		"maxPlayers":         players,
		"viewDistance":       view,
		"simulationDistance": sim,
		"software":           "paper",
	}
}

/* ------------------------------------------------------------------------- */
/* network                                                                    */
/* ------------------------------------------------------------------------- */

// PublicIP asks one plain IP echo service. Nil when the network is down — the
// UI shows "unknown" instead of guessing.
func PublicIP() any {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.ipify.org?format=json", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := (&http.Client{Timeout: 9 * time.Second}).Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	if err != nil {
		return nil
	}
	ip := strings.TrimSpace(string(b))
	// tiny JSON: {"ip":"1.2.3.4"}
	if i := strings.Index(ip, `"ip"`); i >= 0 {
		rest := ip[i+4:]
		if j := strings.Index(rest, ":"); j >= 0 {
			rest = rest[j+1:]
			rest = strings.Trim(strings.TrimSpace(rest), `"}`)
			ip = strings.TrimSpace(rest)
		}
	}
	if ip == "" {
		return nil
	}
	for _, r := range ip {
		if !(r == '.' || r == ':' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return nil
		}
	}
	return ip
}

// PortFree binds the way the game server will. A port is only "free" when a
// real listener gets it on 0.0.0.0.
func PortFree(port int) map[string]any {
	if port < 1024 || port > 65535 {
		return map[string]any{"free": false, "reason": "Port must be 1024-65535."}
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		reason := "Cannot bind port."
		if isAddrInUse(err) {
			reason = "Port is already in use."
		}
		return map[string]any{"free": false, "reason": reason}
	}
	_ = ln.Close()
	return map[string]any{"free": true, "reason": ""}
}

func isAddrInUse(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "only one usage") ||
		strings.Contains(msg, "address already in use") ||
		strings.Contains(msg, "in use")
}

// FirewallStatus reads our own rule only. It never changes anything.
func FirewallStatus(port int) map[string]any {
	if runtime.GOOS != "windows" {
		return map[string]any{"supported": false, "state": "unknown"}
	}
	out := execTimeout("netsh", []string{"advfirewall", "firewall", "show", "rule", "name=TreeClient MC Server"}, 10000)
	if out == "" {
		return map[string]any{"supported": true, "state": "unknown"}
	}
	needle := strconv.Itoa(port)
	for _, ln := range strings.Split(out, "\n") {
		if strings.Contains(strings.ToLower(ln), "localport") && strings.Contains(ln, needle) {
			return map[string]any{"supported": true, "state": "allowed"}
		}
	}
	return map[string]any{"supported": true, "state": "missing"}
}

// FirewallAdd creates the inbound allow rules. The renderer confirms first —
// this only runs on an explicit click.
func FirewallAdd(port int, voice bool) (map[string]any, error) {
	if runtime.GOOS != "windows" {
		return nil, errors.New("Firewall rules are only managed on Windows.")
	}
	if port < 1024 || port > 65535 {
		return nil, errors.New("Bad port.")
	}
	addRule := func(name, proto string, lp int) error {
		out := execTimeoutCapture("netsh", []string{"advfirewall", "firewall", "add", "rule",
			"name=" + name, "dir=in", "action=allow", "protocol=" + proto,
			"localport=" + strconv.Itoa(lp)})
		if out.err != nil {
			msg := strings.TrimSpace(out.stderr)
			if msg == "" {
				msg = out.err.Error()
			}
			if len(msg) > 160 {
				msg = msg[:160]
			}
			return errors.New("Windows refused (run the launcher as admin): " + msg)
		}
		return nil
	}
	if err := addRule("TreeClient MC Server", "TCP", port); err != nil {
		return nil, err
	}
	if voice {
		if err := addRule("TreeClient MC Voice", "UDP", VoiceUDPPort); err != nil {
			return nil, errors.New("Game port allowed, voice port failed: " + err.Error())
		}
	}
	return map[string]any{"ok": true, "voice": voice}, nil
}

type execResult struct {
	stdout, stderr string
	err            error
}

func execTimeoutCapture(name string, args []string) execResult {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = hiddenProcAttr()
	var so, se strings.Builder
	cmd.Stdout = &so
	cmd.Stderr = &se
	err := cmd.Run()
	return execResult{stdout: so.String(), stderr: se.String(), err: err}
}

// LANIPv4 returns the first non-loopback IPv4 on this PC.
func LANIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, aerr := ifc.Addrs()
		if aerr != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				return v4.String()
			}
		}
	}
	return ""
}

// NetInfo is the wizard's "how will people join" panel.
func (m *Manager) NetInfo(port int, serverID string) map[string]any {
	hw := m.DetectHardware(false)
	locals := []string{}
	if raw, ok := hw["net"].([]map[string]any); ok {
		for _, n := range raw {
			if ms(n, "family") == "IPv4" {
				locals = append(locals, ms(n, "ip"))
			}
		}
	}
	pub := PublicIP()
	pf := PortFree(port)
	fw := FirewallStatus(port)
	voice := false
	if serverID != "" {
		voice = m.HasVoicePlugin(serverID)
	}
	return map[string]any{
		"localIPs":  locals,
		"publicIP":  pub,
		"port":      port,
		"portFree":  mb(pf, "free"),
		"portReason": ms(pf, "reason"),
		"firewall":  ms(fw, "state"),
		"hasVoice":  voice,
		"voicePort": VoiceUDPPort,
	}
}

/* ------------------------------------------------------------------------- */
/* UPnP                                                                       */
/* ------------------------------------------------------------------------- */

type upnpGateway struct {
	Location string
	Address  string
	URL      string
	Service  string
}

// upnpDiscover sends the standard SSDP M-SEARCH and collects LOCATION headers.
func upnpDiscover(ms int) []upnpGateway {
	if ms <= 0 {
		ms = 4000
	}
	out := []upnpGateway{}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return out
	}
	defer conn.Close()
	msg := "M-SEARCH * HTTP/1.1\r\n" +
		"HOST: 239.255.255.250:1900\r\n" +
		"MAN: \"ns=01;\"\r\n" +
		"MX: 2\r\n" +
		"ST: urn:schemas-upnp-org:device:InternetGatewayDevice:1\r\n\r\n"
	dst := &net.UDPAddr{IP: net.ParseIP("239.255.255.250"), Port: 1900}
	if _, werr := conn.WriteToUDP([]byte(msg), dst); werr != nil {
		return out
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Duration(ms) * time.Millisecond))
	buf := make([]byte, 8192)
	for {
		n, addr, rerr := conn.ReadFromUDP(buf)
		if rerr != nil {
			break
		}
		text := string(buf[:n])
		loc := locFromSSDP(text)
		if loc == "" {
			continue
		}
		dup := false
		for _, g := range out {
			if g.Location == loc {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, upnpGateway{Location: loc, Address: addr.IP.String()})
		}
	}
	return out
}

func locFromSSDP(text string) string {
	for _, ln := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if len(ln) > 9 && strings.EqualFold(ln[:9], "LOCATION:") {
			return strings.TrimSpace(ln[9:])
		}
	}
	return ""
}

// UpnpParseControl finds the WANIPConnection/WANPPPConnection control URL.
func UpnpParseControl(baseURL, deviceXML string) (string, string, bool) {
	lower := strings.ToLower(deviceXML)
	for {
		i := strings.Index(lower, "<service>")
		if i < 0 {
			return "", "", false
		}
		lower = lower[i:]
		j := strings.Index(lower, "</service>")
		if j < 0 {
			return "", "", false
		}
		block := lower[:j]
		lower = lower[j:]
		svcType := tagText(block, "servicetype")
		ctrl := tagText(block, "controlurl")
		if svcType == "" || ctrl == "" {
			continue
		}
		if !strings.Contains(svcType, "wanipconnection") && !strings.Contains(svcType, "wanpppconnection") {
			continue
		}
		ctrl = strings.TrimSpace(ctrl)
		if strings.HasPrefix(strings.ToLower(ctrl), "http://") || strings.HasPrefix(strings.ToLower(ctrl), "https://") {
			return ctrl, svcType, true
		}
		origin := originOf(baseURL)
		if strings.HasPrefix(ctrl, "/") {
			return origin + ctrl, svcType, true
		}
		return origin + "/" + ctrl, svcType, true
	}
}

func tagText(block, tag string) string {
	open := "<" + tag + ">"
	close := "</" + tag + ">"
	i := strings.Index(block, open)
	if i < 0 {
		return ""
	}
	rest := block[i+len(open):]
	j := strings.Index(rest, close)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func originOf(rawURL string) string {
	u, err := parseURL(rawURL)
	if err != nil {
		return strings.TrimRight(rawURL, "/")
	}
	return u
}

// parseURL returns scheme://host[:port] without pulling net/url into the hot
// path for the common http(s) case.
func parseURL(raw string) (string, error) {
	scheme := ""
	rest := raw
	if i := strings.Index(raw, "://"); i > 0 {
		scheme = raw[:i]
		rest = raw[i+3:]
	} else {
		return "", errors.New("no scheme")
	}
	host := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		host = rest[:i]
	}
	return scheme + "://" + host, nil
}

// UpnpGateways discovers gateways and keeps the ones that expose a control URL.
func (m *Manager) UpnpGateways() ([]upnpGateway, error) {
	found := upnpDiscover(4000)
	if len(found) == 0 {
		return nil, errors.New("No UPnP router found. Enable UPnP on the router or forward the port manually.")
	}
	out := []upnpGateway{}
	for _, g := range found {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.Location, nil)
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("User-Agent", UserAgent)
		res, err := (&http.Client{Timeout: 9 * time.Second}).Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(res.Body, 512*1024))
		res.Body.Close()
		cancel()
		if rerr != nil {
			continue
		}
		if ctrl, svc, ok := UpnpParseControl(g.Location, string(body)); ok {
			g.URL = ctrl
			g.Service = svc
			out = append(out, g)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("Router answered but exposes no port-mapping service.")
	}
	return out, nil
}

// upnpSOAP posts one action. A 500 carries an <errorCode>, which is the useful
// part — the router's actual refusal reason.
func upnpSOAP(controlURL, service, action, params string) (string, error) {
	body := `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"` +
		` s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:` + action +
		` xmlns:u="` + service + `">` + params + `</u:` + action + `></s:Body></s:Envelope>`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, controlURL, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPAction", `"`+service+`#`+action+`"`)
	req.Header.Set("User-Agent", UserAgent)
	res, err := (&http.Client{Timeout: 21 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	raw, rerr := io.ReadAll(io.LimitReader(res.Body, 256*1024))
	if rerr != nil {
		return "", rerr
	}
	text := string(raw)
	if res.StatusCode < 200 || res.StatusCode > 299 {
		code := tagText(strings.ToLower(text), "errorcode")
		if code == "" {
			code = strconv.Itoa(res.StatusCode)
		}
		return "", errors.New("Router refused (code " + code + "). Enable UPnP on the router or forward port manually.")
	}
	return text, nil
}

func upnpMappingXML(proto string, port int, lanIP, desc string) string {
	return "<NewRemoteHost></NewRemoteHost>" +
		"<NewExternalPort>" + strconv.Itoa(port) + "</NewExternalPort>" +
		"<NewProtocol>" + proto + "</NewProtocol>" +
		"<NewInternalPort>" + strconv.Itoa(port) + "</NewInternalPort>" +
		"<NewInternalClient>" + lanIP + "</NewInternalClient>" +
		"<NewEnabled>1</NewEnabled>" +
		"<NewPortMappingDescription>" + desc + "</NewPortMappingDescription>" +
		"<NewLeaseDuration>0</NewLeaseDuration>"
}

func specificMappingXML(proto string, port int) string {
	return "<NewRemoteHost></NewRemoteHost><NewExternalPort>" + strconv.Itoa(port) +
		"</NewExternalPort><NewProtocol>" + proto + "</NewProtocol>"
}

// UpnpStatus reports whether the router exposes UPnP and whether this port is
// already mapped. Never throws: the UI reads `supported`.
func (m *Manager) UpnpStatus(port int) map[string]any {
	gates, err := m.UpnpGateways()
	if err != nil {
		return map[string]any{"supported": false, "mapped": false, "reason": err.Error()}
	}
	xmlOut, err := upnpSOAP(gates[0].URL, gates[0].Service, "GetExternalIPAddress", "")
	if err != nil {
		return map[string]any{"supported": false, "mapped": false, "reason": err.Error()}
	}
	ext := tagText(strings.ToLower(xmlOut), "newexternalipaddress")
	if ext == "" {
		ext = tagText(xmlOut, "NewExternalIPAddress")
	}
	out := map[string]any{
		"supported":  true,
		"gateway":    gates[0].Address,
		"externalIP": nilIfEmpty(strings.TrimSpace(ext)),
		"mapped":     false,
	}
	if port >= 1024 && port <= 65535 {
		check, cerr := upnpSOAP(gates[0].URL, gates[0].Service, "GetSpecificPortMappingEntry", specificMappingXML("TCP", port))
		out["mapped"] = cerr == nil && strings.Contains(strings.ToLower(check), "newinternalclient")
	}
	return out
}

// UpnpMap forwards the game port (and the voice UDP port when the plugin is
// installed), then verifies the router actually recorded it.
func (m *Manager) UpnpMap(port int, serverID string) (map[string]any, error) {
	if port < 1024 || port > 65535 {
		return nil, errors.New("Bad port.")
	}
	lan := LANIPv4()
	if lan == "" {
		return nil, errors.New("No LAN address on this PC.")
	}
	gates, err := m.UpnpGateways()
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, g := range gates {
		if _, err := upnpSOAP(g.URL, g.Service, "AddPortMapping", upnpMappingXML("TCP", port, lan, "TreeClient MC Server")); err != nil {
			lastErr = err
			continue
		}
		check, cerr := upnpSOAP(g.URL, g.Service, "GetSpecificPortMappingEntry", specificMappingXML("TCP", port))
		if cerr != nil || !strings.Contains(strings.ToLower(check), "newinternalclient") {
			lastErr = errors.New("Router did not confirm the mapping.")
			continue
		}
		ext, xerr := upnpSOAP(g.URL, g.Service, "GetExternalIPAddress", "")
		extIP := ""
		if xerr == nil {
			extIP = strings.TrimSpace(tagText(ext, "NewExternalIPAddress"))
		}
		voiceMapped := false
		if serverID != "" && m.HasVoicePlugin(serverID) {
			if _, verr := upnpSOAP(g.URL, g.Service, "AddPortMapping", upnpMappingXML("UDP", VoiceUDPPort, lan, "TreeClient MC Voice")); verr == nil {
				voiceMapped = true
			}
		}
		return map[string]any{
			"ok":          true,
			"externalIP":  nilIfEmpty(extIP),
			"lanIP":       lan,
			"voiceMapped": voiceMapped,
			"voicePort":   VoiceUDPPort,
		}, nil
	}
	if lastErr == nil {
		lastErr = errors.New("Port mapping failed.")
	}
	return nil, lastErr
}

// UpnpUnmap removes the TCP mapping (and the voice UDP one when present).
func (m *Manager) UpnpUnmap(port int) map[string]any {
	if port < 1024 || port > 65535 {
		return map[string]any{"ok": false, "error": "Bad port."}
	}
	gates, err := m.UpnpGateways()
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	for _, g := range gates {
		_, _ = upnpSOAP(g.URL, g.Service, "DeletePortMapping", specificMappingXML("TCP", port))
		_, _ = upnpSOAP(g.URL, g.Service, "DeletePortMapping", specificMappingXML("UDP", VoiceUDPPort))
	}
	return map[string]any{"ok": true}
}

func nilIfEmpty(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

/* ------------------------------------------------------------------------- */
/* connectivity self-diagnosis                                                */
/* ------------------------------------------------------------------------- */

// tcpProbe connects exactly the way the game client would and reports the
// real socket error, not a guess.
func tcpProbe(host string, port, ms int) map[string]any {
	if ms <= 0 {
		ms = 2500
	}
	start := time.Now()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), time.Duration(ms)*time.Millisecond)
	elapsed := time.Since(start).Milliseconds()
	if err == nil {
		_ = conn.Close()
		return map[string]any{"ok": true, "ms": elapsed, "error": ""}
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "refused"):
		msg = "refused — nothing listening"
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "timed out") || strings.Contains(lower, "i/o timeout"):
		msg = "timed out"
	case strings.Contains(lower, "unreachable") || strings.Contains(lower, "no route"):
		msg = "host unreachable"
	}
	return map[string]any{"ok": false, "ms": elapsed, "error": msg}
}

// Diag answers "the launcher says online but Minecraft can't connect" with
// loopback + LAN probes against the real running port.
func (m *Manager) Diag(id string) (map[string]any, error) {
	meta := m.Get(id)
	if meta == nil {
		return nil, errors.New("Server not found.")
	}
	port := int(mi(meta, "port"))
	if port == 0 {
		port = 25565
	}
	hw := m.DetectHardware(false)
	lanIPs := []string{}
	seen := map[string]bool{}
	if raw, ok := hw["net"].([]map[string]any); ok {
		for _, n := range raw {
			if ms(n, "family") != "IPv4" {
				continue
			}
			ip := ms(n, "ip")
			if ip != "" && !seen[ip] {
				seen[ip] = true
				lanIPs = append(lanIPs, ip)
			}
		}
	}
	if len(lanIPs) > 4 {
		lanIPs = lanIPs[:4]
	}

	type probeOut struct {
		ip  string
		res map[string]any
	}
	lanRows := make([]map[string]any, 0, len(lanIPs))
	loopCh := make(chan map[string]any, 1)
	go func() { loopCh <- tcpProbe("127.0.0.1", port, 2500) }()
	resCh := make(chan probeOut, len(lanIPs))
	for _, ip := range lanIPs {
		go func(ip string) { resCh <- probeOut{ip: ip, res: tcpProbe(ip, port, 2500)} }(ip)
	}
	loop := <-loopCh
	for i := 0; i < len(lanIPs); i++ {
		o := <-resCh
		row := map[string]any{"ip": o.ip}
		for k, v := range o.res {
			row[k] = v
		}
		lanRows = append(lanRows, row)
	}

	_, propMap := m.ReadProps(id)
	fw := FirewallStatus(port)
	uptime := int64(0)
	if r := m.rec(id); r != nil && r.startedAt > 0 {
		uptime = time.Now().UnixMilli() - r.startedAt
	}
	pid := int(mi(meta, "pid"))
	return map[string]any{
		"status":     m.statusOf(id),
		"port":       port,
		"pidAlive":   pid > 0 && pidAlive(pid),
		"loopback":   loop,
		"lan":        lanRows,
		"onlineMode": propMap["online-mode"],
		"motd":       propMap["motd"],
		"eula":       m.ReadEula(id),
		"firewall":   ms(fw, "state"),
		"uptime":     uptime,
	}, nil
}

/* ------------------------------------------------------------------------- */
/* LAN discovery announcer                                                    */
/* ------------------------------------------------------------------------- */

const (
	lanMCAST = "224.0.2.60"
	lanPort  = 4445
)

type lanCaster struct {
	conn   *net.UDPConn
	stop   chan struct{}
	once   bool
	closed chan struct{}
}

// LanPayload is the vanilla "Open to LAN" packet, so a dedicated Tree server
// shows up in friends' multiplayer scans with an address already filled in.
func LanPayload(motd string, port int) string {
	if strings.TrimSpace(motd) == "" {
		motd = "Tree Client Server"
	}
	return "[MOTD]" + motd + "[/MOTD][AD]" + strconv.Itoa(port) + "[/AD]"
}

// LanBroadcastStart announces this server every 1.5 s until it stops.
func (m *Manager) LanBroadcastStart(id string) bool {
	meta := m.Get(id)
	if meta == nil || !BoolDefault(meta, "lanBroadcast", true) {
		return false
	}
	m.LanBroadcastStop(id)
	addr, err := net.ResolveUDPAddr("udp4", lanMCAST+":"+strconv.Itoa(lanPort))
	if err != nil {
		return false
	}
	conn, err := net.DialUDP("udp4", nil, addr)
	if err != nil {
		return false
	}
	port := int(mi(meta, "port"))
	if port == 0 {
		port = 25565
	}
	caster := &lanCaster{conn: conn, stop: make(chan struct{}), closed: make(chan struct{})}
	m.lanMu.Lock()
	m.lan[id] = caster
	m.lanMu.Unlock()

	go func() {
		defer close(caster.closed)
		tick := time.NewTicker(1500 * time.Millisecond)
		defer tick.Stop()
		send := func() {
			name := ms(meta, "name")
			if _, props := m.ReadProps(id); props["motd"] != "" {
				name = props["motd"]
			}
			_, _ = conn.Write([]byte(LanPayload(name, port)))
		}
		send()
		for {
			select {
			case <-caster.stop:
				return
			case <-tick.C:
				send()
			}
		}
	}()
	return true
}

// LanBroadcastStop ends the announcer for one server.
func (m *Manager) LanBroadcastStop(id string) bool {
	m.lanMu.Lock()
	caster := m.lan[id]
	delete(m.lan, id)
	m.lanMu.Unlock()
	if caster == nil {
		return false
	}
	close(caster.stop)
	_ = caster.conn.Close()
	return true
}
