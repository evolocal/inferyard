package sysproxy

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type installProxyCtxKey struct{}

func Validate(raw string) bool {
	if raw == "" {
		return true
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r < 33 || r >= 127 }) || strings.ContainsAny(raw, "?#") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.User != nil || strings.Contains(u.Host, "@") || strings.HasSuffix(u.Host, ":") ||
		u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	if port := u.Port(); port != "" {
		if strings.ContainsFunc(port, func(r rune) bool { return r < '0' || r > '9' }) {
			return false
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	return true
}

func WithInstallProxy(ctx context.Context, proxy string) context.Context {
	if trimmed := strings.TrimSpace(proxy); trimmed != "" && Validate(trimmed) {
		return context.WithValue(ctx, installProxyCtxKey{}, trimmed)
	}
	return ctx
}

func InstallProxyFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	proxy, _ := ctx.Value(installProxyCtxKey{}).(string)
	return proxy
}

func FilterEnvKeys(environ []string, drop ...string) []string {
	dropSet := make(map[string]bool, len(drop))
	for _, k := range drop {
		dropSet[strings.ToUpper(k)] = true
	}
	filtered := make([]string, 0, len(environ)+6)
	for _, entry := range environ {
		if k, _, ok := strings.Cut(entry, "="); !ok || !dropSet[strings.ToUpper(k)] {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func ApplyInstallProxyEnv(environ []string, proxy string) []string {
	trimmed := strings.TrimSpace(proxy)
	filtered := FilterEnvKeys(environ, "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY")
	if trimmed == "" {
		return filtered
	}
	return append(filtered, "HTTP_PROXY="+trimmed, "HTTPS_PROXY="+trimmed, "ALL_PROXY="+trimmed, "http_proxy="+trimmed, "https_proxy="+trimmed, "all_proxy="+trimmed)
}

func ApplyInstallProxyConfigEnv(environ []string, cfg Config) []string {
	env := ApplyInstallProxyEnv(environ, cfg.Origin)
	extra := SanitizeSubprocessNoProxy(cfg.Bypass)
	if strings.TrimSpace(cfg.Origin) == "" || len(extra) == 0 {
		return env
	}
	var merged []string
	seen := map[string]bool{}
	addRule := func(raw string) {
		if rule := strings.TrimSpace(raw); rule != "" && !seen[strings.ToLower(rule)] {
			seen[strings.ToLower(rule)], merged = true, append(merged, rule)
		}
	}
	filtered := make([]string, 0, len(env)+2)
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && strings.EqualFold(k, "NO_PROXY") {
			for part := range strings.SplitSeq(v, ",") {
				addRule(part)
			}
			continue
		}
		filtered = append(filtered, entry)
	}
	for _, rule := range extra {
		addRule(rule)
	}
	if len(merged) == 0 {
		return filtered
	}
	joined := strings.Join(merged, ",")
	return append(filtered, "NO_PROXY="+joined, "no_proxy="+joined)
}

func StripInstallColorEnv(environ []string) []string {
	return append(FilterEnvKeys(environ, "FORCE_COLOR", "CLICOLOR_FORCE", "CLICOLOR", "UV_COLOR", "NO_COLOR"), "NO_COLOR=1")
}

func DefaultInstallHTTPDo(req *http.Request) (*http.Response, error) {
	proxyFn := FallbackProxyFunc
	if proxy := InstallProxyFromContext(req.Context()); proxy != "" {
		if proxyURL, err := url.Parse(proxy); err == nil {
			proxyFn = http.ProxyURL(proxyURL)
		}
	}
	tr := &http.Transport{Proxy: proxyFn}
	defer tr.CloseIdleConnections()
	return (&http.Client{Transport: tr}).Do(req)
}
