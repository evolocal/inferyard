package remote

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"net"
	"slices"
	"time"
)

func isSafeBareURL(raw string) bool {
	if raw == "" {
		return false
	}
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == ':', r == '/', r == '.', r == '-', r == '_', r == '[', r == ']':
		default:
			return false
		}
	}
	return true
}

func formatSingleUnixCommand(shortURL string) string {
	arg := shortURL
	if !isSafeBareURL(shortURL) {
		arg = shellQuote(shortURL)
	}
	return "curl -fsSL " + arg + " | sh"
}

func formatSingleWindowsCommand(shortURL string) string {
	arg := shortURL
	if !isSafeBareURL(shortURL) {
		arg = powerShellQuote(shortURL)
	}
	return "irm " + arg + " | iex"
}

func formatCandidateCLICommand(formattedCode, hubAddr, caSha256 string, zeroIPReady bool) string {
	if zeroIPReady {
		return "inferyardd node join " + formattedCode
	}
	arg := hubAddr
	if !isSafeBareURL(hubAddr) {
		arg = shellQuote(hubAddr)
	}
	cmd := "inferyardd node join " + formattedCode + " --hub " + arg
	if caSha256 != "" {
		cmd += " --ca-sha256 " + caSha256
	}
	return cmd
}

func buildPairingCandidates(addrs []string, hubPort int, httpPort int, code, formattedCode, caSha256 string, zeroIPReady bool) []PairingCandidate {
	var candidates []PairingCandidate
	seen := make(map[string]bool)
	for _, addr := range addrs {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || host == "" || seen[host] {
			continue
		}
		seen[host] = true
		hubAddr := net.JoinHostPort(host, fmt.Sprint(hubPort))
		shortURL := fmt.Sprintf("http://%s/%s", net.JoinHostPort(host, fmt.Sprint(httpPort)), code)
		candidates = append(candidates, PairingCandidate{
			Host:           host,
			Network:        candidateNetworkKind(host),
			CLICommand:     formatCandidateCLICommand(formattedCode, hubAddr, caSha256, zeroIPReady),
			UnixCommand:    formatSingleUnixCommand(shortURL),
			WindowsCommand: formatSingleWindowsCommand(shortURL),
		})
	}
	if len(candidates) == 0 {
		hubAddr := net.JoinHostPort("127.0.0.1", fmt.Sprint(hubPort))
		shortURL := fmt.Sprintf("http://%s/%s", net.JoinHostPort("127.0.0.1", fmt.Sprint(httpPort)), code)
		candidates = append(candidates, PairingCandidate{
			Host:           "127.0.0.1",
			Network:        "LAN",
			CLICommand:     formatCandidateCLICommand(formattedCode, hubAddr, caSha256, zeroIPReady),
			UnixCommand:    formatSingleUnixCommand(shortURL),
			WindowsCommand: formatSingleWindowsCommand(shortURL),
		})
	}
	return candidates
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
	version := firstNonEmpty(opts.CLIVersion, h.cfg.CLIVersion, "latest")
	source := firstNonEmpty(opts.DownloadSource, h.cfg.DownloadSource)
	proxy := firstNonEmpty(opts.DownloadProxy, h.cfg.DownloadProxy)
	now := time.Now()
	session := PairingSession{
		Code:           code,
		FormattedCode:  formatted,
		CASha256:       h.ca.sha256(),
		CandidateAddrs: h.candidateAddresses(port),
		CreatedAt:      now,
		ExpiresAt:      now.Add(ttl),
	}
	session.JoinScriptUnix, err = unixJoinScript(session, version, source, proxy)
	if err != nil {
		return PairingSession{}, err
	}
	session.JoinScriptWin, err = windowsJoinScript(session, version, source, proxy)
	if err != nil {
		return PairingSession{}, err
	}
	httpPort := listenerPort(h.HTTPJoinAddr())
	if httpPort == 0 {
		httpPort = port
	}
	zeroIPReady := listenerPort(h.UDPAddr()) == DefaultHubPort
	session.Candidates = buildPairingCandidates(session.CandidateAddrs, port, httpPort, code, formatted, session.CASha256, zeroIPReady)
	session.CLICommand = session.Candidates[0].CLICommand
	session.UnixCommand = session.Candidates[0].UnixCommand
	session.WindowsCommand = session.Candidates[0].WindowsCommand

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return PairingSession{}, fmt.Errorf("remote hub is closed")
	}
	oldRequests := make([]*pendingPairing, 0)
	if h.pairing != nil {
		for id, request := range h.pairRequests {
			if request.request.Code == h.pairing.session.Code {
				oldRequests = append(oldRequests, request)
				delete(h.pairRequests, id)
			}
		}
	}
	h.pairing = &activePairing{session: session}
	h.mu.Unlock()
	for _, request := range oldRequests {
		h.resolvePairingError(request, ErrPairingExpired, "pairing_expired")
	}
	return session, nil
}

func (h *hub) ActivePairingSession() (PairingSession, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pairing == nil {
		return PairingSession{}, false
	}
	if !time.Now().Before(h.pairing.session.ExpiresAt) {
		h.pairing = nil
		return PairingSession{}, false
	}
	return clonePairingSession(h.pairing.session), true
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
	pendingRequests := make([]*pendingPairing, 0)
	for id, request := range h.pairRequests {
		if request.request.Code == normalized {
			pendingRequests = append(pendingRequests, request)
			delete(h.pairRequests, id)
		}
	}
	h.mu.Unlock()
	for _, request := range pendingRequests {
		h.resolvePairingError(request, ErrPairingExpired, "pairing_expired")
	}
	return nil
}

func (h *hub) PendingPairingRequests() []PairingRequest {
	h.mu.RLock()
	defer h.mu.RUnlock()
	requests := make([]PairingRequest, 0, len(h.pairRequests))
	for _, pending := range h.pairRequests {
		requests = append(requests, clonePairingRequest(pending.request))
	}
	slices.SortFunc(requests, func(a, b PairingRequest) int { return a.RequestedAt.Compare(b.RequestedAt) })
	return requests
}

func clonePairingSession(session PairingSession) PairingSession {
	session.CandidateAddrs = slices.Clone(session.CandidateAddrs)
	session.Candidates = slices.Clone(session.Candidates)
	return session
}
