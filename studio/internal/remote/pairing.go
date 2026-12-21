package remote

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxPairingFailures                  = 10
	inferyardUpdateManifestURL          = "https://updates.evolocal.ai/latest.json"
	inferyardPrimaryReleaseDownloadBase = "https://updates.evolocal.ai/releases/v"
	inferyardReleaseDownloadBase        = "https://github.com/evolocal/inferyard/releases/download/v"
	inferyardReleaseLatestURL           = "https://github.com/evolocal/inferyard/releases/latest"
)

var (
	strictSemverPattern    = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	ignoredBridgePrefixes  = []string{"docker", "br-", "veth", "virbr", "cni", "flannel", "cali", "podman", "bridge", "vmenet", "vmnet", "vboxnet", "awdl", "llw"}
	ignoredVEthernetTokens = []string{"wsl", "default switch", "dockernat", "nat"}
)

type activePairing struct {
	session        PairingSession
	failedAttempts int
	failedProbes   map[string]struct{}
}

type pairingResult struct {
	credentials PairedNodeCredentials
	issued      issuedClientCredentials
	decision    PairingOption
	err         error
}

type pendingPairing struct {
	request      PairingRequest
	result       chan pairingResult
	disconnected chan struct{}
	once         sync.Once
}

func (p *pendingPairing) finish(r pairingResult) { p.once.Do(func() { p.result <- r }) }

type pairHello struct {
	Code            string          `json:"code"`
	Hostname        string          `json:"hostname"`
	OS              string          `json:"os"`
	Arch            string          `json:"arch"`
	Platform        string          `json:"platform"`
	CLIVersion      string          `json:"cli_version"`
	HardwareSummary string          `json:"hardware_summary"`
	AutostartMode   string          `json:"autostart_mode"`
	DeviceSnapshot  json.RawMessage `json:"device_snapshot"`
}

func normalizePairCode(raw string) (string, error) {
	code := strings.NewReplacer("-", "", " ", "", "\t", "").Replace(strings.TrimSpace(raw))
	if len(code) != 6 || strings.IndexFunc(code, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return "", ErrPairingExpired
	}
	return code, nil
}

func (h *hub) drainPairRequestsLocked(code string) []*pendingPairing {
	var out []*pendingPairing
	for id, req := range h.pairRequests {
		if req.request.Code == code {
			out = append(out, req)
			delete(h.pairRequests, id)
		}
	}
	return out
}

func (h *hub) resolvePairingErrors(reqs []*pendingPairing, err error, reason string) {
	for _, p := range reqs {
		p.finish(pairingResult{decision: PairingReject, err: err})
		req := p.request
		h.events.emit(HubEvent{Type: HubEventPairingResolved, Pairing: &req, Reason: reason})
	}
}

func buildTSNetPairingCommand(formattedCode, caSHA256 string, tsAddrs []string, tsControlURL string) string {
	if len(tsAddrs) == 0 {
		return ""
	}
	hubArg := tsAddrs[0]
	if !isSafeBareURL(hubArg) {
		hubArg = shellQuote(hubArg)
	}
	cmd := fmt.Sprintf("inferyardd node join %s --tsnet --hub %s --ca-sha256 %s", formattedCode, hubArg, caSHA256)
	if tsControlURL != "" {
		ctrlArg := tsControlURL
		if !isSafeBareURL(ctrlArg) {
			ctrlArg = shellQuote(ctrlArg)
		}
		cmd += " --tsnet-control-url " + ctrlArg
	}
	return cmd
}

func (h *hub) StartPairingSession(ctx context.Context, opts PairingSessionOptions) (PairingSession, error) {
	if err := ctx.Err(); err != nil {
		return PairingSession{}, err
	}
	if h.isClosed() {
		return PairingSession{}, fmt.Errorf("remote hub is closed")
	}
	port := listenerPort(h.Addr())
	if port == 0 {
		return PairingSession{}, fmt.Errorf("remote hub is not started")
	}
	ttl := opts.TTL
	if ttl == 0 {
		ttl = DefaultPairTTL
	}
	if ttl < 0 {
		return PairingSession{}, fmt.Errorf("pairing TTL must be positive")
	}
	value, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return PairingSession{}, err
	}
	code := fmt.Sprintf("%06d", value.Int64())
	formatted := code[:3] + "-" + code[3:]
	version, source, proxy := firstNonEmpty(opts.CLIVersion, h.cfg.CLIVersion, "latest"), firstNonEmpty(opts.DownloadSource, h.cfg.DownloadSource), firstNonEmpty(opts.DownloadProxy, h.cfg.DownloadProxy)
	now := time.Now()
	hubSNI := h.ca.hubSNI()
	tsAddrs, tsControlURL := h.activeTSNetAddresses()
	session := PairingSession{
		Code: code, FormattedCode: formatted, CASha256: h.ca.sha256(), HubSNI: hubSNI,
		CandidateAddrs: h.candidateAddresses(port), TSNetAddrs: tsAddrs,
		TSNetCommand: buildTSNetPairingCommand(formatted, h.ca.sha256(), tsAddrs, tsControlURL),
		CreatedAt:    now, ExpiresAt: now.Add(ttl),
	}
	if session.JoinScriptUnix, session.JoinScriptWin, err = buildJoinScripts(session, version, source, proxy); err != nil {
		return PairingSession{}, err
	}
	httpPort := listenerPort(h.HTTPJoinAddr())
	if httpPort == 0 {
		httpPort = port
	}
	session.Candidates = buildPairingCandidates(session.CandidateAddrs, port, httpPort, code, formatted, session.CASha256, listenerPort(h.UDPAddr()) == DefaultHubPort)
	session.CLICommand, session.UnixCommand, session.WindowsCommand = session.Candidates[0].CLICommand, session.Candidates[0].UnixCommand, session.Candidates[0].WindowsCommand

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return PairingSession{}, fmt.Errorf("remote hub is closed")
	}
	var old []*pendingPairing
	if h.pairing != nil {
		old = h.drainPairRequestsLocked(h.pairing.session.Code)
	}
	h.pairing = &activePairing{session: session}
	h.mu.Unlock()
	h.resolvePairingErrors(old, ErrPairingExpired, "pairing_expired")
	return session, nil
}

func (h *hub) ActivePairingSession() (PairingSession, bool) {
	_, session, ok := h.activePairingHandle()
	if !ok {
		return PairingSession{}, false
	}
	tsAddrs, tsControlURL := h.activeTSNetAddresses()
	session.TSNetAddrs = tsAddrs
	session.TSNetCommand = buildTSNetPairingCommand(session.FormattedCode, session.CASha256, tsAddrs, tsControlURL)
	return session, true
}

func (h *hub) CancelPairingSession(code string) error {
	normalized, err := normalizePairCode(code)
	if err != nil {
		return err
	}
	h.mu.Lock()
	if h.pairing == nil || h.pairing.session.Code != normalized {
		h.mu.Unlock()
		return ErrPairingExpired
	}
	h.pairing = nil
	pending := h.drainPairRequestsLocked(normalized)
	h.mu.Unlock()
	h.resolvePairingErrors(pending, ErrPairingExpired, "pairing_expired")
	return nil
}

func (h *hub) PendingPairingRequests() []PairingRequest {
	h.mu.RLock()
	defer h.mu.RUnlock()
	reqs := make([]PairingRequest, 0, len(h.pairRequests))
	for _, pending := range h.pairRequests {
		req := pending.request
		req.Options, req.DeviceSnapshot = slices.Clone(req.Options), append(json.RawMessage(nil), req.DeviceSnapshot...)
		reqs = append(reqs, req)
	}
	slices.SortFunc(reqs, func(a, b PairingRequest) int { return a.RequestedAt.Compare(b.RequestedAt) })
	return reqs
}

func (h *hub) DecidePairing(decision PairingDecision) (PairedNodeCredentials, error) {
	if decision.Option != PairingApprove && decision.Option != PairingReject {
		return PairedNodeCredentials{}, ErrInvalidOption
	}
	h.mu.Lock()
	pending := h.pairRequests[decision.RequestID]
	if pending == nil {
		h.mu.Unlock()
		return PairedNodeCredentials{}, ErrPairingExpired
	}
	disconnected := false
	select {
	case <-pending.disconnected:
		disconnected = true
	default:
	}
	valid := h.pairing != nil && h.pairing.session.Code == pending.request.Code && time.Now().Before(h.pairing.session.ExpiresAt) && !disconnected
	delete(h.pairRequests, decision.RequestID)
	if !valid {
		h.mu.Unlock()
		h.resolvePairingErrors([]*pendingPairing{pending}, ErrPairingExpired, "pairing_expired")
		return PairedNodeCredentials{}, ErrPairingExpired
	}
	var others []*pendingPairing
	if decision.Option == PairingApprove {
		h.pairing = nil
		others = h.drainPairRequestsLocked(pending.request.Code)
	}
	request := pending.request
	h.mu.Unlock()
	h.resolvePairingErrors(others, ErrPairingExpired, "pairing_expired")
	if decision.Option == PairingReject {
		h.resolvePairingErrors([]*pendingPairing{pending}, ErrPairingRejected, string(decision.Option))
		return PairedNodeCredentials{}, ErrPairingRejected
	}
	nodeID, err := randomID("node-")
	var issued issuedClientCredentials
	if err == nil {
		issued, err = h.ca.issueNode(nodeID)
	}
	if err != nil {
		h.resolvePairingErrors([]*pendingPairing{pending}, err, "pairing_failed")
		return PairedNodeCredentials{}, err
	}
	creds := PairedNodeCredentials{
		NodeID: nodeID, DisplayName: decision.DisplayName, Hostname: request.Hostname, OS: request.OS, Arch: request.Arch,
		Platform: request.Platform, CLIVersion: request.CLIVersion, HardwareSummary: request.HardwareSummary,
		CertSerial: issued.Serial, CertFingerprint: issued.Fingerprint, PairedAt: time.Now(), DeviceSnapshot: request.DeviceSnapshot,
	}
	pending.finish(pairingResult{credentials: creds, issued: issued, decision: decision.Option})
	h.events.emit(HubEvent{Type: HubEventPairingResolved, NodeID: nodeID, Pairing: &request, Reason: string(decision.Option)})
	return creds, nil
}

func (h *hub) handlePairingWithRoute(conn *tls.Conn, reader *bufio.Reader, routeKind, remoteLabel string) {
	defer conn.Close()
	line, err := readWireLine(reader, MaxControlLineBytes)
	var hello pairHello
	if err != nil || json.Unmarshal(line, &hello) != nil {
		return
	}
	code, err := normalizePairCode(hello.Code)
	active, session, ok := h.activePairingHandle()
	if err != nil || !ok || subtle.ConstantTimeCompare([]byte(session.Code), []byte(code)) != 1 {
		if err == nil && ok {
			h.recordDiscoveryFailure(active, "")
		}
		_ = writeJSONLine(conn, map[string]any{"ok": false, "error": "pairing_expired"})
		return
	}
	requestID, err := randomID("pair-")
	if err != nil {
		return
	}
	host := firstNonEmpty(remoteLabel, conn.RemoteAddr().String())
	if splitHost, _, splitErr := net.SplitHostPort(host); splitErr == nil {
		host = splitHost
	}
	resolvedRoute := classifyRouteKind(routeKind, host)
	hint := routeKindLabel(resolvedRoute)
	request := PairingRequest{
		RequestID: requestID, Code: code, FormattedCode: code[:3] + "-" + code[3:], Hostname: hello.Hostname,
		OS: hello.OS, Arch: hello.Arch, Platform: hello.Platform, CLIVersion: hello.CLIVersion,
		HardwareSummary: hello.HardwareSummary, SourceIP: host, SourceHint: hint,
		AutostartMode: hello.AutostartMode, DeviceSnapshot: hello.DeviceSnapshot, RequestedAt: time.Now(),
		Options: []PairingOption{PairingApprove, PairingReject},
	}
	pending := &pendingPairing{request: request, result: make(chan pairingResult, 1), disconnected: make(chan struct{})}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.pairRequests[requestID] = pending
	h.mu.Unlock()
	h.events.emit(HubEvent{Type: HubEventPairingRequested, Pairing: &request})
	_ = conn.SetDeadline(session.ExpiresAt)
	go func() {
		defer close(pending.disconnected)
		for buf := [1]byte{}; ; {
			if _, err := conn.Read(buf[:]); err != nil {
				return
			}
		}
	}()
	defer func() {
		h.mu.Lock()
		current := h.pairRequests[requestID]
		if current == pending {
			delete(h.pairRequests, requestID)
		}
		h.mu.Unlock()
		if current == pending {
			h.resolvePairingErrors([]*pendingPairing{pending}, ErrPairingExpired, "peer_disconnected")
		}
	}()
	select {
	case result := <-pending.result:
		_ = conn.SetWriteDeadline(time.Now().Add(peerWriteTimeout))
		if result.err != nil {
			dec := result.decision
			if dec == "" {
				dec = PairingReject
			}
			_ = writeJSONLine(conn, map[string]any{"ok": false, "decision": dec, "error": "pair_rejected"})
			return
		}
		issued := result.issued
		tsAddrs, tsControlURL := h.activeTSNetAddresses()
		respPayload := map[string]any{
			"ok": true, "decision": PairingApprove, "node_id": issued.NodeID, "ca_cert_pem": string(issued.CAPEM),
			"client_cert_pem": string(issued.CertPEM), "client_key_pem": string(issued.KeyPEM),
			"hub_addrs": h.candidateAddresses(listenerPort(h.Addr())), "hub_sni": h.ca.hubSNI(),
			"cert_serial": issued.Serial, "cert_fingerprint": issued.Fingerprint,
		}
		if len(tsAddrs) > 0 {
			respPayload["tsnet"] = TSNetRouteConfig{
				Enabled:    true,
				HubAddrs:   tsAddrs,
				ControlURL: tsControlURL,
			}
		}
		_ = writeJSONLine(conn, respPayload)
	case <-pending.disconnected:
	case <-h.context().Done():
	}
}

func (h *hub) activePairingHandle() (*activePairing, PairingSession, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pairing == nil || !time.Now().Before(h.pairing.session.ExpiresAt) {
		h.pairing = nil
		return nil, PairingSession{}, false
	}
	s := h.pairing.session
	s.CandidateAddrs, s.Candidates = slices.Clone(s.CandidateAddrs), slices.Clone(s.Candidates)
	return h.pairing, s, true
}

func (h *hub) recordDiscoveryFailure(target *activePairing, probeKey string) {
	if target == nil {
		return
	}
	h.mu.Lock()
	if h.pairing != target {
		h.mu.Unlock()
		return
	}
	if probeKey != "" {
		if target.failedProbes == nil {
			target.failedProbes = make(map[string]struct{}, maxPairingFailures)
		}
		if _, seen := target.failedProbes[probeKey]; seen {
			h.mu.Unlock()
			return
		}
		target.failedProbes[probeKey] = struct{}{}
	}
	target.failedAttempts++
	var pending []*pendingPairing
	if target.failedAttempts >= maxPairingFailures {
		h.pairing = nil
		pending = h.drainPairRequestsLocked(target.session.Code)
	}
	h.mu.Unlock()
	h.resolvePairingErrors(pending, ErrPairingExpired, "pairing_locked")
}

// --- HTTP join endpoint & candidate host selection ---

func (h *hub) joinHTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/pair-info" {
			if offer, ok := h.verifyAndBuildDiscoveryOffer(r.URL.Query().Get("nonce"), r.URL.Query().Get("mac")); ok {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				_ = json.NewEncoder(w).Encode(offer)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		rawPath := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"), "join/")
		winSuffix := strings.HasSuffix(rawPath, ".ps1")
		normalized, err := normalizePairCode(strings.TrimSuffix(rawPath, ".ps1"))
		active, session, ok := h.activePairingHandle()
		if rawPath == "" || strings.Contains(rawPath, "/") || err != nil || !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if subtle.ConstantTimeCompare([]byte(session.Code), []byte(normalized)) != 1 {
			h.recordDiscoveryFailure(active, "")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		ct, body := "text/x-shellscript; charset=utf-8", session.JoinScriptUnix
		if winSuffix || strings.Contains(strings.ToLower(r.UserAgent()), "powershell") {
			ct, body = "text/plain; charset=utf-8", session.JoinScriptWin
		}
		w.Header().Set("Content-Type", ct)
		_, _ = w.Write([]byte(body))
	})
}

func routeKindLabel(kind string) string {
	switch kind {
	case RouteKindTailscale:
		return "Tailscale"
	case RouteKindLAN:
		return "LAN"
	case RouteKindDirect:
		return "Direct"
	default:
		return ""
	}
}

func classifyRouteKind(listenerRoute, remoteAddr string) string {
	if listenerRoute == RouteKindTailscale {
		return RouteKindTailscale
	}
	host := strings.TrimSpace(remoteAddr)
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	if ip == nil {
		return RouteKindDirect
	}
	if isTailscaleIP(ip) {
		return RouteKindTailscale
	}
	if ip.IsPrivate() || ip.IsLoopback() {
		return RouteKindLAN
	}
	return RouteKindDirect
}

func (h *hub) activeTSNetAddresses() ([]string, string) {
	h.mu.RLock()
	st := h.tsStatus
	ctrlURL := h.cfg.TSNet.ControlURL
	h.mu.RUnlock()
	if st.State != TSNetStateConnected || st.ListenAddr == "" {
		return nil, ctrlURL
	}
	var addrs []string
	addrs = append(addrs, st.ListenAddr)
	if st.DNSName != "" {
		port := listenerPort(st.ListenAddr)
		if port == 0 {
			port = DefaultHubPort
		}
		dnsAddr := net.JoinHostPort(st.DNSName, fmt.Sprint(port))
		if !slices.Contains(addrs, dnsAddr) {
			addrs = append(addrs, dnsAddr)
		}
	}
	return addrs, ctrlURL
}

func listenerPort(addr string) int {
	_, rawPort, err := net.SplitHostPort(addr)
	var port int
	if err == nil {
		_, _ = fmt.Sscanf(rawPort, "%d", &port)
	}
	return port
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func isTailscaleIP(ip net.IP) bool {
	ip4 := ip.To4()
	return ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

func candidateNetworkKind(host string) string {
	trimmed := strings.Trim(strings.TrimSpace(host), "[]")
	if ip := net.ParseIP(trimmed); ip != nil {
		if isTailscaleIP(ip) {
			return "Tailscale"
		}
		if ip.IsPrivate() || ip.IsLoopback() {
			return "LAN"
		}
		return "Public"
	}
	if strings.HasSuffix(strings.ToLower(trimmed), ".local") {
		return "mDNS"
	}
	return "DNS"
}

type candidateInterface struct {
	name  string
	flags net.Flags
	addrs []string
}

func isVirtualBridgeInterface(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(low, "vethernet") {
		return slices.ContainsFunc(ignoredVEthernetTokens, func(tok string) bool { return strings.Contains(low, tok) })
	}
	return slices.ContainsFunc(ignoredBridgePrefixes, func(pfx string) bool { return strings.HasPrefix(low, pfx) })
}

func collectCandidateHosts(interfaces []candidateInterface, hostname string) []string {
	var tailscale, privateLAN, global []string
	for _, iface := range interfaces {
		if iface.flags&net.FlagUp == 0 || iface.flags&net.FlagLoopback != 0 || isVirtualBridgeInterface(iface.name) {
			continue
		}
		for _, rawAddr := range iface.addrs {
			ip, _, err := net.ParseCIDR(rawAddr)
			if err != nil {
				ip = net.ParseIP(rawAddr)
			}
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsUnspecified() || ip4.IsMulticast() ||
				ip4.IsLinkLocalUnicast() || ip4.IsLinkLocalMulticast() || ip4.Equal(net.IPv4bcast) ||
				(ip4[0] == 198 && (ip4[1]&0xfe) == 18) || (ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 2) ||
				(ip4[0] == 198 && ip4[1] == 51 && ip4[2] == 100) || (ip4[0] == 203 && ip4[1] == 0 && ip4[2] == 113) {
				continue
			}
			switch {
			case isTailscaleIP(ip4):
				tailscale = append(tailscale, ip4.String())
			case ip4.IsPrivate():
				privateLAN = append(privateLAN, ip4.String())
			default:
				global = append(global, ip4.String())
			}
		}
	}
	slices.Sort(tailscale)
	slices.Sort(privateLAN)
	slices.Sort(global)
	ordered := slices.Compact(slices.Concat(tailscale, privateLAN, global))
	if host := strings.TrimRight(strings.TrimSpace(hostname), "."); host != "" && net.ParseIP(host) == nil {
		if !strings.Contains(host, ".") {
			host += ".local"
		}
		if validDNSName(host) && !slices.Contains(ordered, host) {
			ordered = append(ordered, host)
		}
	}
	if len(ordered) == 0 {
		return []string{"127.0.0.1"}
	}
	return ordered
}

func (h *hub) candidateHosts() []string {
	h.mu.RLock()
	configured := slices.Clone(h.cfg.CandidateHosts)
	h.mu.RUnlock()
	if len(configured) > 0 {
		var hosts []string
		for _, host := range configured {
			host = strings.TrimSpace(host)
			if parsed, _, err := net.SplitHostPort(host); err == nil {
				host = parsed
			}
			if trimmed := strings.Trim(host, "[]"); (net.ParseIP(trimmed) != nil || validDNSName(host)) && !slices.Contains(hosts, trimmed) {
				hosts = append(hosts, trimmed)
			}
		}
		return hosts
	}
	rawIfaces, _ := net.Interfaces()
	ifaces := make([]candidateInterface, len(rawIfaces))
	for i, iface := range rawIfaces {
		addrs, _ := iface.Addrs()
		cidrs := make([]string, len(addrs))
		for j, a := range addrs {
			cidrs[j] = a.String()
		}
		ifaces[i] = candidateInterface{name: iface.Name, flags: iface.Flags, addrs: cidrs}
	}
	hostname, _ := os.Hostname()
	return collectCandidateHosts(ifaces, hostname)
}

func (h *hub) certHosts() []string {
	hosts := h.candidateHosts()
	h.mu.RLock()
	tsStatus := h.tsStatus
	h.mu.RUnlock()
	if tsStatus.State == TSNetStateConnected {
		if tsStatus.IPv4 != "" && !slices.Contains(hosts, tsStatus.IPv4) {
			hosts = append(hosts, tsStatus.IPv4)
		}
		if tsStatus.DNSName != "" && validDNSName(tsStatus.DNSName) && !slices.Contains(hosts, tsStatus.DNSName) {
			hosts = append(hosts, tsStatus.DNSName)
		}
	}
	return hosts
}

func (h *hub) candidateAddresses(port int) []string {
	hosts := h.candidateHosts()
	addrs := make([]string, len(hosts))
	p := fmt.Sprint(port)
	for i, host := range hosts {
		addrs[i] = net.JoinHostPort(host, p)
	}
	return addrs
}

func buildPairingCandidates(addrs []string, hubPort, httpPort int, code, formattedCode, caSha256 string, zeroIPReady bool) []PairingCandidate {
	var out []PairingCandidate
	seen := map[string]bool{}
	add := func(host, network string) {
		hubAddr, shortURL := net.JoinHostPort(host, fmt.Sprint(hubPort)), fmt.Sprintf("http://%s/%s", net.JoinHostPort(host, fmt.Sprint(httpPort)), code)
		unixArg, winArg, cliHub := shortURL, shortURL, hubAddr
		if !isSafeBareURL(shortURL) {
			unixArg, winArg = shellQuote(shortURL), powerShellQuote(shortURL)
		}
		if !isSafeBareURL(hubAddr) {
			cliHub = shellQuote(hubAddr)
		}
		cliCmd := "inferyardd node join " + formattedCode
		if !zeroIPReady {
			cliCmd += " --hub " + cliHub
			if caSha256 != "" {
				cliCmd += " --ca-sha256 " + caSha256
			}
		}
		out = append(out, PairingCandidate{Host: host, Network: network, CLICommand: cliCmd, UnixCommand: "curl -fsSL " + unixArg + " | sh", WindowsCommand: "irm " + winArg + " | iex"})
	}
	for _, addr := range addrs {
		if host, _, err := net.SplitHostPort(addr); err == nil && host != "" && !seen[host] {
			seen[host] = true
			add(host, candidateNetworkKind(host))
		}
	}
	if len(out) == 0 {
		add("127.0.0.1", "LAN")
	}
	return out
}

// --- Bootstrap join & manual upgrade scripts ---

func shellQuote(v string) string      { return "'" + strings.ReplaceAll(v, "'", `'"'"'`) + "'" }
func powerShellQuote(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }
func strictSemver(v string) (string, bool) {
	t := strings.TrimPrefix(strings.TrimSpace(v), "v")
	return t, strictSemverPattern.MatchString(t)
}
func isSafeBareURL(raw string) bool {
	return raw != "" && strings.IndexFunc(raw, func(r rune) bool { return !isASCIIAlphaNum(r) && !strings.ContainsRune(":/.-_[]", r) }) < 0
}
func unixStageCore(version, sdExpr string) string {
	var verSnippet string
	if ver, ok := strictSemver(version); ok {
		verSnippet = fmt.Sprintf(`V=%s; F="inferyardd-v%s-${O}-${A}"; U1=%s; U2=%s`, shellQuote(ver), ver, shellQuote(inferyardPrimaryReleaseDownloadBase+ver), shellQuote(inferyardReleaseDownloadBase+ver))
	} else {
		verSnippet = fmt.Sprintf(
			`V=""; if M=$(curl -fsSL %s 2>/dev/null); then V=$(printf '%%s\n' "$M" | awk '{s=s " " $0} END {if (match(s, /[^\\]"tag_name"[ \t\r]*:[ \t\r]*"[^"]*"/)) {v=substr(s, RSTART, RLENGTH); sub(/^[^"]*"tag_name"[ \t\r]*:[ \t\r]*"v?/, "", v); sub(/"$/, "", v); if (v ~ /^[0-9]+\.[0-9]+\.[0-9]+$/) print v}}' || true); fi; if [ -z "$V" ]; then LU=$(curl -fsSL -o /dev/null -w '%%{url_effective}' %s); case "$LU" in */tag/v*) V=${LU##*/tag/v}; V=${V%%%%[/?#]*} ;; *) exit 1 ;; esac; fi; printf '%%s\n' "$V" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || exit 1; F="inferyardd-v${V}-${O}-${A}"; U1="%s${V}"; U2="%s${V}"`,
			shellQuote(inferyardUpdateManifestURL), shellQuote(inferyardReleaseLatestURL), inferyardPrimaryReleaseDownloadBase, inferyardReleaseDownloadBase)
	}
	return `case "$(uname -s)" in Darwin) O=darwin ;; Linux) O=linux ;; *) exit 1 ;; esac; ` +
		`case "$(uname -m)" in arm64|aarch64) A=arm64 ;; x86_64|amd64) A=amd64 ;; *) exit 1 ;; esac; ` +
		verSnippet + `; ` +
		`if command -v sha256sum >/dev/null 2>&1; then H=sha256sum; elif command -v shasum >/dev/null 2>&1; then H=shasum; else exit 1; fi; ` +
		`T=$(mktemp -d); TB=""; trap 'rm -rf "$T" ${TB:+"$TB"}' EXIT HUP INT TERM; ` +
		`OK=0; for U in "$U1" "$U2"; do rm -f "$T/SHA256SUMS" "$T/$F"; curl -fsSL -o "$T/SHA256SUMS" "$U/SHA256SUMS" || continue; curl -fsSL -o "$T/$F" "$U/$F" || continue; ` +
		`E=$(awk -v t="$F" '{sub(/\r$/,"");if(NF!=2)next;h=tolower($1);n=$2;sub(/^\*/,"",n);sub(/^\.\//,"",n);if(n==t&&length(h)==64&&h~/^[0-9a-f]+$/){if(f!=""&&f!=h){c=1;exit 0}f=h}}END{if(!c&&f!="")print f}' "$T/SHA256SUMS" || true); ` +
		`[ -n "$E" ] || continue; if [ "$H" = sha256sum ]; then S=$(sha256sum "$T/$F" | awk '{print tolower($1)}'); else S=$(shasum -a 256 "$T/$F" | awk '{print tolower($1)}'); fi; ` +
		`[ -n "$S" ] && [ "$S" = "$E" ] || continue; OK=1; break; done; [ "$OK" = 1 ] || exit 1; ` +
		sdExpr + `; D="$SD/runtime/$V"; B="$D/inferyardd"; mkdir -p "$D"; TB="$D/.inferyardd.tmp.$$"; cp "$T/$F" "$TB"; chmod 0700 "$TB"; mv -f "$TB" "$B"; TB=""; ` +
		`(mkdir -p "$HOME/.local/bin" && ln -sf "$B" "$HOME/.local/bin/inferyardd") 2>/dev/null || true; rm -rf "$T"`
}

func windowsStageCore(version, sdExpr string) string {
	var verSnippet string
	if ver, ok := strictSemver(version); ok {
		verSnippet = fmt.Sprintf(`$V=%s; $F=%s; $Us=@(%s,%s)`, powerShellQuote(ver), powerShellQuote("inferyardd-v"+ver+"-windows-amd64.exe"), powerShellQuote(inferyardPrimaryReleaseDownloadBase+ver), powerShellQuote(inferyardReleaseDownloadBase+ver))
	} else {
		verSnippet = fmt.Sprintf(
			`$V=$null; try { $Mp=@{UseBasicParsing=$true;Uri=%s}; if ($env:HTTPS_PROXY) { $Mp.Proxy=$env:HTTPS_PROXY }; $Mr=Invoke-WebRequest @Mp; $Mj=if ($Mr.Content -is [byte[]]) { [System.Text.Encoding]::UTF8.GetString($Mr.Content) } else { [string]$Mr.Content }; $Mo=$Mj | ConvertFrom-Json; if ($Mo -and $Mo.tag_name) { $Vc=([string]$Mo.tag_name).Trim(); if ($Vc.StartsWith('v')) { $Vc=$Vc.Substring(1) }; if ($Vc -match '\A\d+\.\d+\.\d+\z') { $V=$Vc } } } catch {}; if (-not $V) { $Rq=[System.Net.HttpWebRequest][System.Net.WebRequest]::Create(%s); $Rq.AllowAutoRedirect=$true; $Rq.MaximumAutomaticRedirections=5; $Rq.UserAgent='inferyard-installer'; if ($env:HTTPS_PROXY) { $Rq.Proxy=New-Object System.Net.WebProxy($env:HTTPS_PROXY) }; $Rs=$Rq.GetResponse(); try { $LU=$Rs.ResponseUri.AbsoluteUri } finally { $Rs.Close() }; if (-not ($LU -match '/tag/v(\d+\.\d+\.\d+)(?:[/?#]|$)')) { throw "Failed to resolve latest InferYard release tag from $LU" }; $V=$Matches[1] }; $F="inferyardd-v${V}-windows-amd64.exe"; $Us=@("%s${V}","%s${V}")`,
			powerShellQuote(inferyardUpdateManifestURL), powerShellQuote(inferyardReleaseLatestURL), inferyardPrimaryReleaseDownloadBase, inferyardReleaseDownloadBase)
	}
	return `$ErrorActionPreference='Stop'; try { [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12 } catch {}; ` +
		`$A=''; try { $A=[string][System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture } catch {}; if (-not $A) { $A=if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE } }; ` +
		`if ($A -notin @('X64','AMD64')) { throw "Unsupported Windows architecture: $A" }; ` + verSnippet + `; ` +
		`$T=Join-Path ([System.IO.Path]::GetTempPath()) ('inferyard-'+[System.Guid]::NewGuid().ToString('N')); $SB=$null; New-Item -ItemType Directory -Path $T -Force | Out-Null; ` +
		`try { $TS=Join-Path $T 'SHA256SUMS'; $TB=Join-Path $T $F; $P=@{UseBasicParsing=$true}; if ($env:HTTPS_PROXY) { $P.Proxy=$env:HTTPS_PROXY }; $Ok=$false; $Le=$null; foreach ($U in $Us) { try { ` +
		`if (Test-Path -LiteralPath $TS) { Remove-Item -LiteralPath $TS -Force -ErrorAction SilentlyContinue }; if (Test-Path -LiteralPath $TB) { Remove-Item -LiteralPath $TB -Force -ErrorAction SilentlyContinue }; ` +
		`Invoke-WebRequest @P -Uri "$U/SHA256SUMS" -OutFile $TS; Invoke-WebRequest @P -Uri "$U/$F" -OutFile $TB; ` +
		`$E=$null; foreach ($L in @(Get-Content -LiteralPath $TS)) { if ($null -ne $L -and $L.Trim() -match '^([0-9a-fA-F]{64})\s+\*?(?:\./)?(.+)$' -and $Matches[2].Trim() -eq $F) { $H=$Matches[1].ToLowerInvariant(); if ($E -and $E -ne $H) { throw "Conflicting SHA-256 entries for $F in SHA256SUMS" }; $E=$H } }; ` +
		`if (-not $E) { throw "Missing SHA-256 entry for $F in SHA256SUMS" }; if ((Get-FileHash -Algorithm SHA256 -Path $TB).Hash.ToLowerInvariant() -ne $E) { throw "SHA-256 checksum mismatch for $F" }; $Ok=$true; break } catch { $Le=$_.Exception.Message } }; ` +
		`if (-not $Ok) { if ($Le) { throw $Le } else { throw "Failed to download and verify $F" } }; ` +
		sdExpr + `; $D=Join-Path (Join-Path $SD 'runtime') $V; New-Item -ItemType Directory -Path $D -Force | Out-Null; $B=Join-Path $D 'inferyardd.exe'; $SB=Join-Path $D ('.inferyardd.tmp.'+$PID+'.exe'); Copy-Item -LiteralPath $TB -Destination $SB -Force; Move-Item -LiteralPath $SB -Destination $B -Force; $SB=$null; ` +
		`try { if ($env:LOCALAPPDATA) { $LD=Join-Path (Join-Path $env:LOCALAPPDATA 'inferyard') 'bin'; New-Item -ItemType Directory -Path $LD -Force | Out-Null; Copy-Item -LiteralPath $B -Destination (Join-Path $LD 'inferyardd.exe') -Force } } catch {} ` +
		`} finally { if ($SB -and (Test-Path -LiteralPath $SB)) { Remove-Item -LiteralPath $SB -Force -ErrorAction SilentlyContinue }; Remove-Item -LiteralPath $T -Recurse -Force -ErrorAction SilentlyContinue }`
}

func buildJoinScripts(session PairingSession, version, source, proxy string) (string, string, error) {
	if strings.ContainsAny(version+source+proxy, "\r\n\x00") {
		return "", "", fmt.Errorf("invalid pairing script metadata")
	}
	var ub, wb strings.Builder
	ub.WriteString("#!/bin/sh\nset -eu\n")
	if proxy != "" {
		fmt.Fprintf(&ub, "export HTTPS_PROXY=%s HTTP_PROXY=%s\n", shellQuote(proxy), shellQuote(proxy))
		fmt.Fprintf(&wb, "$env:HTTPS_PROXY = %s\n$env:HTTP_PROXY = %s\n", powerShellQuote(proxy), powerShellQuote(proxy))
	}
	if source != "" && !strings.HasPrefix(strings.ToLower(source), "http://") && !strings.HasPrefix(strings.ToLower(source), "https://") {
		fmt.Fprintf(&ub, "export INFERYARD_MODEL_SOURCE=%s\n", shellQuote(source))
		fmt.Fprintf(&wb, "$env:INFERYARD_MODEL_SOURCE = %s\n", powerShellQuote(source))
	}
	ub.WriteString(unixStageCore(version, `SD="${INFERYARD_NODE_STATE_DIR:-$HOME/.inferyard/node}"`) + "\nexec \"$B\" node join")
	hubs := make([]string, len(session.CandidateAddrs))
	for i, addr := range session.CandidateAddrs {
		fmt.Fprintf(&ub, " --hub %s", shellQuote(addr))
		hubs[i] = powerShellQuote(addr)
	}
	fmt.Fprintf(&ub, " --code %s --ca-sha256 %s\n", shellQuote(session.Code), shellQuote(session.CASha256))
	wb.WriteString(windowsStageCore(version, `$SD=if ($env:INFERYARD_NODE_STATE_DIR) { $env:INFERYARD_NODE_STATE_DIR } else { Join-Path $HOME '.inferyard\node' }`) + "\n")
	fmt.Fprintf(&wb, "$Hubs = @(%s)\n$HubArgs = @(foreach ($Hub in $Hubs) { '--hub'; $Hub })\n& $B node join @HubArgs --code %s --ca-sha256 %s\n", strings.Join(hubs, ", "), powerShellQuote(session.Code), powerShellQuote(session.CASha256))
	return ub.String(), wb.String(), nil
}

func ManualUpgradeCommandUnix(version, stateDir string, startConnect bool) string {
	dir, sdExpr, tail := strings.TrimSpace(stateDir), `SD="${INFERYARD_NODE_STATE_DIR:-$HOME/.inferyard/node}"`, ""
	if dir != "" && !strings.ContainsAny(dir, "\r\n\x00") {
		sdExpr = "SD=" + shellQuote(dir)
	} else {
		dir = ""
	}
	if startConnect {
		cmd := `exec "$B" node connect`
		if dir != "" {
			cmd += ` --state-dir "$SD"`
		}
		tail = `; if [ -f "$SD/autostart.json" ] && [ ! -L "$SD/autostart.json" ]; then exec "$B" node autostart install --state-dir "$SD"; else ` + cmd + `; fi`
	}
	return `(set -eu; ` + unixStageCore(version, sdExpr) + tail + `)`
}

func ManualUpgradeCommandWindows(version, stateDir string, startConnect bool) string {
	dir, sdExpr, tail := strings.TrimSpace(stateDir), `$SD=if ($env:INFERYARD_NODE_STATE_DIR) { $env:INFERYARD_NODE_STATE_DIR } else { Join-Path $HOME '.inferyard\node' }`, ""
	if dir != "" && !strings.ContainsAny(dir, "\r\n\x00") {
		sdExpr = "$SD=" + powerShellQuote(dir)
	} else {
		dir = ""
	}
	if startConnect {
		cmd := `& $B node connect`
		if dir != "" {
			cmd += ` --state-dir $SD`
		}
		tail = `; $M=Join-Path $SD 'autostart.json'; if ((Test-Path -LiteralPath $M -PathType Leaf) -and -not ((Get-Item -LiteralPath $M).Attributes -band [System.IO.FileAttributes]::ReparsePoint)) { & $B node autostart install --state-dir $SD } else { ` + cmd + ` }`
	}
	return `& { ` + windowsStageCore(version, sdExpr) + tail + ` }`
}
