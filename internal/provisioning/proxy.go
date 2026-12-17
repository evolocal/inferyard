package provisioning

import (
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const proxyProbeTimeout = 150 * time.Millisecond

var envProxyKeys = []string{
	"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy",
}

func normalizeCandidateProxyOrigin(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "http://" + trimmed
	}
	validated, err := ValidateProxyOrigin(strings.TrimRight(trimmed, "/"))
	if err != nil {
		return ""
	}
	return validated
}

// parseWindowsProxyServer parses a WinINET ProxyServer value into a validated http(s) proxy origin.
func parseWindowsProxyServer(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	byProto, bare := map[string]string{}, ""
	for _, part := range strings.Split(text, ";") {
		entry := strings.TrimSpace(part)
		if entry == "" {
			continue
		}
		eqPos, schemePos := strings.IndexByte(entry, '='), strings.Index(entry, "://")
		if eqPos > 0 && (schemePos == -1 || eqPos < schemePos) {
			proto, val := strings.ToLower(strings.TrimSpace(entry[:eqPos])), strings.TrimSpace(entry[eqPos+1:])
			if proto != "" && val != "" && byProto[proto] == "" {
				byProto[proto] = val
			}
		} else if bare == "" {
			bare = entry
		}
	}
	for _, cand := range []string{byProto["https"], byProto["http"], bare} {
		if cand != "" {
			return normalizeCandidateProxyOrigin(cand)
		}
	}
	return ""
}

func formatProxyHostPort(host, port string) string {
	h, p := strings.TrimSpace(host), strings.TrimSpace(port)
	if h == "" {
		return ""
	}
	if strings.Contains(h, "://") {
		return normalizeCandidateProxyOrigin(h)
	}
	bare := strings.Trim(h, "[]")
	cand := bare
	if strings.Contains(bare, ":") {
		cand = "[" + bare + "]"
	}
	if p != "" && p != "0" {
		cand += ":" + p
	}
	return normalizeCandidateProxyOrigin(cand)
}

// parseDarwinScutilProxy parses macOS `scutil --proxy` output into (proxyOrigin, bypassTokens).
func parseDarwinScutilProxy(raw string) (string, []string) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	fields := map[string]string{}
	var bypass []string
	depth, exDepth := 0, 0
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "}") {
			if depth == exDepth {
				exDepth = 0
			}
			depth = max(0, depth-1)
			continue
		}
		if k, v, ok := strings.Cut(trimmed, ":"); ok {
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			switch {
			case strings.HasSuffix(trimmed, "{"):
				if depth == 1 && k == "ExceptionsList" {
					exDepth = depth + 1
				}
			case depth == 1 && k != "" && v != "":
				fields[k] = v
			case exDepth > 0 && depth == exDepth && v != "":
				bypass = append(bypass, v)
			}
		}
		if strings.HasSuffix(trimmed, "{") {
			depth++
		}
	}
	origin := ""
	if fields["HTTPSEnable"] == "1" {
		origin = formatProxyHostPort(fields["HTTPSProxy"], fields["HTTPSPort"])
	}
	if origin == "" && fields["HTTPEnable"] == "1" {
		origin = formatProxyHostPort(fields["HTTPProxy"], fields["HTTPPort"])
	}
	if origin == "" {
		return "", nil
	}
	return origin, bypass
}

func isSystemProxyDisabled(getenv func(string) string) bool {
	v := strings.ToLower(strings.TrimSpace(getenv("INFERYARD_NO_SYSTEM_PROXY")))
	return v == "1" || v == "true" || v == "yes"
}

func splitNonEmpty(raw, sep string) []string {
	var out []string
	for _, item := range strings.Split(raw, sep) {
		if t := strings.TrimSpace(item); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func readEnvProxy(getenv func(string) string) string {
	for _, key := range envProxyKeys {
		if norm := normalizeCandidateProxyOrigin(getenv(key)); norm != "" {
			return norm
		}
	}
	return ""
}

func isProxyReachable(proxyOrigin string) bool {
	parsed, err := url.Parse(proxyOrigin)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.Trim(parsed.Hostname(), "[]"))
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return true
	}
	port := parsed.Port()
	if port == "" {
		if strings.EqualFold(parsed.Scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), proxyProbeTimeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

type hostRule struct {
	host      string
	subdomain bool // *.host only
	bareOrSub bool // host or *.host
	port      int  // 0 = any
}

type proxyBypassMatcher struct {
	bypassAll bool
	rules     []hostRule
	networks  []netip.Prefix
	prefixes  []string
}

func parsePortSpec(portStr string) (int, bool) {
	if !isAllDigits(portStr) {
		return 0, false
	}
	p, err := strconv.Atoi(portStr)
	return p, err == nil && p >= 1 && p <= 65535
}

func (m *proxyBypassMatcher) addTokens(tokens []string, exactBareHost bool) {
	for _, raw := range tokens {
		token := strings.TrimSpace(raw)
		if token == "" {
			continue
		}
		if token == "*" {
			m.bypassAll = true
			return
		}
		lower := strings.ToLower(token)
		switch {
		case lower == "<local>":
			m.rules = append(m.rules, hostRule{host: "localhost"}, hostRule{host: "127.0.0.1"}, hostRule{host: "::1"})
		case strings.Contains(lower, "/"):
			if pfx, err := netip.ParsePrefix(lower); err == nil {
				m.networks = append(m.networks, pfx)
			}
		case strings.HasSuffix(lower, ".*") && !strings.Contains(lower[:len(lower)-1], "*"):
			if p := lower[:len(lower)-1]; p != "" {
				m.prefixes = append(m.prefixes, p)
			}
		case isCleanASCIIURLText(token) && !strings.ContainsAny(token, "/?#@"):
			m.addHostToken(lower, exactBareHost)
		}
	}
}

func (m *proxyBypassMatcher) addHostToken(lower string, exactBareHost bool) {
	if strings.HasPrefix(lower, "[") {
		end := strings.IndexByte(lower, ']')
		if end <= 1 || strings.Contains(lower[1:end], "%") {
			return
		}
		addr, err := netip.ParseAddr(lower[1:end])
		if err != nil || !addr.Is6() {
			return
		}
		rest, port := lower[end+1:], 0
		if rest != "" {
			p, ok := parsePortSpec(strings.TrimPrefix(rest, ":"))
			if !strings.HasPrefix(rest, ":") || !ok {
				return
			}
			port = p
		}
		m.rules = append(m.rules, hostRule{host: addr.String(), port: port})
		return
	}
	if strings.Count(lower, ":") > 1 {
		if addr, err := netip.ParseAddr(lower); err == nil && addr.Is6() {
			m.rules = append(m.rules, hostRule{host: addr.String()})
		}
		return
	}
	hostPart, portPart, hasPort := strings.Cut(lower, ":")
	port := 0
	if hasPort {
		p, ok := parsePortSpec(portPart)
		if !ok {
			return
		}
		port = p
	}
	if hostPart == "" {
		return
	}
	if hostPart == "localhost" {
		m.rules = append(m.rules, hostRule{host: hostPart, port: port})
		return
	}
	if addr, err := netip.ParseAddr(hostPart); err == nil && addr.Is4() {
		m.rules = append(m.rules, hostRule{host: addr.String(), port: port})
		return
	}
	switch {
	case strings.HasPrefix(hostPart, "*."):
		if sub := hostPart[2:]; sub != "" && !strings.Contains(sub, "*") {
			m.rules = append(m.rules, hostRule{host: sub, subdomain: true, port: port})
		}
	case strings.Contains(hostPart, "*"):
	case strings.HasPrefix(hostPart, "."):
		if sub := hostPart[1:]; sub != "" && !strings.HasPrefix(sub, ".") {
			m.rules = append(m.rules, hostRule{host: sub, subdomain: true, port: port})
		}
	default:
		m.rules = append(m.rules, hostRule{host: hostPart, bareOrSub: !exactBareHost, port: port})
	}
}

func (m *proxyBypassMatcher) matchesURL(u *url.URL) bool {
	if m == nil || u == nil {
		return false
	}
	if m.bypassAll {
		return true
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if host == "" {
		return false
	}
	for _, pfx := range m.prefixes {
		if strings.HasPrefix(host, pfx) {
			return true
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.String()
		for _, netw := range m.networks {
			if netw.Contains(addr) {
				return true
			}
		}
	}
	port := effectivePortOfURL(u)
	for _, r := range m.rules {
		if r.port != 0 && r.port != port {
			continue
		}
		if (r.subdomain && strings.HasSuffix(host, "."+r.host)) ||
			(r.bareOrSub && (host == r.host || strings.HasSuffix(host, "."+r.host))) ||
			(!r.subdomain && !r.bareOrSub && host == r.host) {
			return true
		}
	}
	return false
}

type systemProxyResolverDeps struct {
	getenv    func(string) string
	osReader  func() (origin string, bypass []string, exactBareHost bool)
	reachable func(string) bool
}

func defaultSystemProxyDeps() systemProxyResolverDeps {
	return systemProxyResolverDeps{getenv: os.Getenv, osReader: readOSProxyConfig, reachable: isProxyReachable}
}

func resolveSystemProxyWithDeps(deps systemProxyResolverDeps) (string, *proxyBypassMatcher) {
	if isSystemProxyDisabled(deps.getenv) {
		return "", &proxyBypassMatcher{}
	}
	rawNoProxy := firstNonEmpty(deps.getenv("NO_PROXY"), deps.getenv("no_proxy"))
	envTokens := splitNonEmpty(rawNoProxy, ",")
	envMatcher := &proxyBypassMatcher{}
	envMatcher.addTokens(envTokens, false)
	if envMatcher.bypassAll {
		return "", envMatcher
	}
	if envProxy := readEnvProxy(deps.getenv); envProxy != "" && deps.reachable(envProxy) {
		return envProxy, envMatcher
	}
	if osOrigin, osBypass, exactBare := deps.osReader(); osOrigin != "" && deps.reachable(osOrigin) {
		matcher := &proxyBypassMatcher{}
		matcher.addTokens(envTokens, false)
		matcher.addTokens(osBypass, exactBare)
		if matcher.bypassAll {
			return "", matcher
		}
		return osOrigin, matcher
	}
	return "", &proxyBypassMatcher{}
}

// ResolveEffectiveProxy returns the validated explicit proxyOrigin or an auto-detected live
// system proxy (respecting INFERYARD_NO_SYSTEM_PROXY, NO_PROXY/CIDR/wildcards, and OS settings).
func ResolveEffectiveProxy(proxyOrigin, targetURL string) (string, error) {
	return resolveEffectiveProxyWithDeps(proxyOrigin, targetURL, defaultSystemProxyDeps())
}

func resolveEffectiveProxyWithDeps(proxyOrigin, targetURL string, deps systemProxyResolverDeps) (string, error) {
	if proxyOrigin != "" {
		return ValidateProxyOrigin(proxyOrigin)
	}
	detected, matcher := resolveSystemProxyWithDeps(deps)
	if detected == "" {
		return "", nil
	}
	if targetURL != "" {
		if u, err := url.Parse(targetURL); err == nil && matcher.matchesURL(u) {
			return "", nil
		}
	}
	return detected, nil
}

func stripSubprocessProxyEnv(env []string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		if key, _, ok := strings.Cut(entry, "="); ok {
			if k := strings.ToLower(key); k == "http_proxy" || k == "https_proxy" || k == "all_proxy" {
				continue
			}
		}
		out = append(out, entry)
	}
	return out
}

// ApplySubprocessProxyEnv strips inherited proxy vars so stale proxies never leak, then sets
// HTTP_PROXY/HTTPS_PROXY/http_proxy/https_proxy when an effective proxy applies to targetURL.
func ApplySubprocessProxyEnv(env []string, proxyOrigin, targetURL string) ([]string, error) {
	effective, err := ResolveEffectiveProxy(proxyOrigin, targetURL)
	if err != nil {
		return nil, err
	}
	out := stripSubprocessProxyEnv(env)
	if effective != "" {
		out = append(out, "HTTPS_PROXY="+effective, "HTTP_PROXY="+effective, "https_proxy="+effective, "http_proxy="+effective)
	}
	return out, nil
}
