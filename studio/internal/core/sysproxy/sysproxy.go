package sysproxy

import (
	"cmp"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type Config struct {
	Origin string
	Bypass []string
}

var (
	envProxyKeys           = [...]string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}
	osDownloadProxyReader  = readOSDownloadProxy
	proxyReachabilityProbe = func(origin string) bool { return IsLoopbackProxyReachable(origin, 150*time.Millisecond) }
)

func NormalizeCandidateProxyOrigin(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "http://" + trimmed
	}
	if trimmed = strings.TrimRight(trimmed, "/"); !Validate(trimmed) {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		return scheme + "://" + host + ":" + port
	}
	return scheme + "://" + host
}

func ParseWindowsProxyServer(raw string) string {
	txt := strings.TrimSpace(raw)
	if txt == "" {
		return ""
	}
	byProto, bare := map[string]string{}, ""
	for part := range strings.SplitSeq(txt, ";") {
		entry := strings.TrimSpace(part)
		if entry == "" {
			continue
		}
		if eqPos, schemePos := strings.IndexByte(entry, '='), strings.Index(entry, "://"); eqPos > 0 && (schemePos == -1 || eqPos < schemePos) {
			proto, val := strings.ToLower(strings.TrimSpace(entry[:eqPos])), strings.TrimSpace(entry[eqPos+1:])
			if proto != "" && val != "" && byProto[proto] == "" {
				byProto[proto] = val
			}
		} else if bare == "" {
			bare = entry
		}
	}
	return NormalizeCandidateProxyOrigin(cmp.Or(byProto["https"], byProto["http"], bare))
}

func formatProxyHostPort(host, port string) string {
	h, p := strings.TrimSpace(host), strings.TrimSpace(port)
	if h == "" {
		return ""
	}
	if strings.Contains(h, "://") {
		return NormalizeCandidateProxyOrigin(h)
	}
	if p != "" && p != "0" {
		return NormalizeCandidateProxyOrigin(net.JoinHostPort(strings.Trim(h, "[]"), p))
	}
	if strings.Contains(h, ":") && !strings.HasPrefix(h, "[") {
		h = "[" + h + "]"
	}
	return NormalizeCandidateProxyOrigin(h)
}

func ParseDarwinScutilProxy(raw string) Config {
	fields, bypass := map[string]string{}, []string(nil)
	depth, exceptionsDepth, inExceptions := 0, 0, false
	for line := range strings.SplitSeq(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "}") {
			if inExceptions && depth == exceptionsDepth {
				inExceptions = false
			}
			depth = max(0, depth-1)
			continue
		}
		opens := strings.HasSuffix(trimmed, "{")
		if key, val, ok := strings.Cut(trimmed, ":"); ok && key != "" {
			k, v := strings.TrimSpace(key), strings.TrimSpace(val)
			switch {
			case depth == 1 && opens && k == "ExceptionsList":
				inExceptions, exceptionsDepth = true, depth+1
			case depth == 1 && !opens && k != "" && v != "":
				fields[k] = v
			case inExceptions && depth == exceptionsDepth && !opens && v != "":
				bypass = append(bypass, v)
			}
		}
		if opens {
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
		return Config{}
	}
	return Config{Origin: origin, Bypass: bypass}
}

func DetectEnvDownloadProxy(getenv func(string) string) string {
	for _, key := range envProxyKeys {
		if norm := NormalizeCandidateProxyOrigin(getenv(key)); norm != "" {
			return norm
		}
	}
	return ""
}

func IsLoopbackHost(host string) bool {
	lower := strings.ToLower(strings.TrimSpace(host))
	return lower == "127.0.0.1" || lower == "localhost" || lower == "::1"
}

func IsLoopbackProxyReachable(proxyOrigin string, timeout time.Duration) bool {
	u, err := url.Parse(proxyOrigin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if !IsLoopbackHost(host) {
		return true
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func ShouldBypassAutoProxy(target *url.URL) bool {
	if target == nil {
		return true
	}
	host := strings.ToLower(target.Hostname())
	return host == "" || IsLoopbackHost(host) || strings.HasSuffix(host, ".test") || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".invalid")
}

func HasWildcardNoProxy(getenv func(string) string) bool {
	for token := range strings.SplitSeq(cmp.Or(strings.TrimSpace(getenv("NO_PROXY")), strings.TrimSpace(getenv("no_proxy"))), ",") {
		if strings.TrimSpace(token) == "*" {
			return true
		}
	}
	return false
}

func DetectSystemConfig() Config {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("INFERYARD_NO_SYSTEM_PROXY"))) {
	case "1", "true", "yes":
		return Config{}
	}
	if HasWildcardNoProxy(os.Getenv) {
		return Config{}
	}
	if envProxy := DetectEnvDownloadProxy(os.Getenv); envProxy != "" && proxyReachabilityProbe(envProxy) {
		return Config{Origin: envProxy}
	}
	if osCfg := osDownloadProxyReader(); osCfg.Origin != "" && proxyReachabilityProbe(osCfg.Origin) {
		return osCfg
	}
	return Config{}
}

func EffectiveSubprocessConfig(explicit string) Config {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" && Validate(trimmed) {
		return Config{Origin: trimmed}
	}
	return DetectSystemConfig()
}

func SanitizeSubprocessNoProxy(rules []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range rules {
		rule := strings.TrimSpace(raw)
		if rule == "" || strings.EqualFold(rule, "<local>") || strings.HasSuffix(rule, ".*") {
			continue
		}
		if rest, ok := strings.CutPrefix(rule, "*."); ok {
			rule = "." + rest
		}
		if rule == "" || rule == "." || strings.ContainsAny(rule, ",\r\n") {
			continue
		}
		if key := strings.ToLower(rule); !seen[key] {
			seen[key], out = true, append(out, rule)
		}
	}
	return out
}

func MatchesNoProxy(target *url.URL, getenv func(string) string) bool {
	if target == nil {
		return true
	}
	raw := cmp.Or(strings.TrimSpace(getenv("NO_PROXY")), strings.TrimSpace(getenv("no_proxy")))
	return raw != "" && MatchesNoProxyList(target, strings.Split(raw, ","), false)
}

func MatchesNoProxyList(target *url.URL, rules []string, exactBareHost bool) bool {
	if target == nil {
		return true
	}
	if len(rules) == 0 {
		return false
	}
	host, port := strings.ToLower(target.Hostname()), target.Port()
	if port == "" {
		if strings.EqualFold(target.Scheme, "https") {
			port = "443"
		} else if strings.EqualFold(target.Scheme, "http") {
			port = "80"
		}
	}
	targetIP := net.ParseIP(host)
	for _, token := range rules {
		rule := strings.ToLower(strings.TrimSpace(token))
		switch {
		case rule == "":
			continue
		case rule == "*":
			return true
		case rule == "<local>":
			if host != "" && !strings.Contains(host, ".") && targetIP == nil {
				return true
			}
			continue
		case strings.HasSuffix(rule, ".*"):
			if prefix := strings.TrimSuffix(rule, "*"); prefix != "" && strings.HasPrefix(host, prefix) {
				return true
			}
			continue
		}
		if _, cidr, err := net.ParseCIDR(rule); err == nil {
			if targetIP != nil && cidr.Contains(targetIP) {
				return true
			}
			continue
		}
		ruleHost, rulePort := strings.Trim(rule, "[]"), ""
		if h, p, err := net.SplitHostPort(rule); err == nil {
			ruleHost, rulePort = strings.Trim(h, "[]"), p
		}
		if rulePort != "" && port != rulePort {
			continue
		}
		if strings.HasPrefix(ruleHost, "*.") || strings.HasPrefix(ruleHost, ".") {
			if sub := strings.TrimPrefix(strings.TrimPrefix(ruleHost, "*"), "."); sub != "" && strings.HasSuffix(host, "."+sub) {
				return true
			}
			continue
		}
		if ruleHost != "" && (host == ruleHost || (!exactBareHost && strings.HasSuffix(host, "."+ruleHost))) {
			return true
		}
	}
	return false
}

func FallbackProxyFunc(req *http.Request) (*url.URL, error) {
	if req == nil || ShouldBypassAutoProxy(req.URL) || MatchesNoProxy(req.URL, os.Getenv) {
		return nil, nil
	}
	cfg := DetectSystemConfig()
	if cfg.Origin == "" || MatchesNoProxyList(req.URL, cfg.Bypass, true) {
		return nil, nil
	}
	return url.Parse(cfg.Origin)
}
