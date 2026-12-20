package sysproxy

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func genDomainLabel() *rapid.Generator[string] {
	return rapid.StringMatching(`[a-z][a-z0-9]{0,7}`)
}

func genHost() *rapid.Generator[string] {
	return rapid.Custom(func(rt *rapid.T) string {
		parts := rapid.SliceOfN(genDomainLabel(), 2, 3).Draw(rt, "labels")
		return strings.Join(parts, ".")
	})
}

func genValidProxyOrigin() *rapid.Generator[string] {
	return rapid.Custom(func(rt *rapid.T) string {
		scheme := rapid.SampledFrom([]string{"http", "https", "HTTP", "HTTPS"}).Draw(rt, "scheme")
		hostKind := rapid.IntRange(0, 2).Draw(rt, "hostKind")
		var host string
		switch hostKind {
		case 0:
			host = genHost().Draw(rt, "fqdn")
		case 1:
			host = fmt.Sprintf("%d.%d.%d.%d",
				rapid.IntRange(1, 223).Draw(rt, "a"),
				rapid.IntRange(0, 255).Draw(rt, "b"),
				rapid.IntRange(0, 255).Draw(rt, "c"),
				rapid.IntRange(1, 254).Draw(rt, "d"),
			)
		default:
			host = "[::1]"
		}
		if rapid.Bool().Draw(rt, "hasPort") {
			port := rapid.IntRange(1, 65535).Draw(rt, "port")
			return fmt.Sprintf("%s://%s:%d", scheme, host, port)
		}
		return fmt.Sprintf("%s://%s", scheme, host)
	})
}

// TestPropDarwinScutilProxyParsing covers INF-SBE-e28b3f5f-01:
// ParseDarwinScutilProxy returns empty when neither HTTP nor HTTPS is enabled with a valid host,
// prefers HTTPS over HTTP when both are enabled, and extracts only depth-2 ExceptionsList entries.
func TestPropDarwinScutilProxyParsing(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		httpsEnabled := rapid.Bool().Draw(rt, "httpsEnabled")
		httpEnabled := rapid.Bool().Draw(rt, "httpEnabled")
		httpsValidHost := rapid.Bool().Draw(rt, "httpsValidHost")
		httpValidHost := rapid.Bool().Draw(rt, "httpValidHost")

		httpsHost := ""
		if httpsValidHost {
			httpsHost = rapid.SampledFrom([]string{"127.0.0.1", "proxy.local", "::1", "2001:db8::1"}).Draw(rt, "httpsHost")
		}
		httpHost := ""
		if httpValidHost {
			httpHost = rapid.SampledFrom([]string{"127.0.0.1", "http-proxy.local", "::1"}).Draw(rt, "httpHost")
		}
		httpsPort := rapid.IntRange(0, 65535).Draw(rt, "httpsPort")
		httpPort := rapid.IntRange(0, 65535).Draw(rt, "httpPort")

		exceptions := rapid.SliceOfN(
			rapid.SampledFrom([]string{"127.0.0.1", "*.local", "github.com", "<local>", "192.168.*", ".corp.internal", "10.0.0.0/8"}),
			0, 6,
		).Draw(rt, "exceptions")
		nestedNoise := rapid.Bool().Draw(rt, "nestedNoise")
		nestedInsideExceptions := rapid.Bool().Draw(rt, "nestedInsideExceptions")

		var b strings.Builder
		b.WriteString("<dictionary> {\n")
		if nestedNoise {
			// Nested dictionary with HTTPSEnable/HTTPProxy must be ignored at depth 2.
			b.WriteString("  Scoped : <dictionary> {\n")
			b.WriteString("    HTTPSEnable : 1\n")
			b.WriteString("    HTTPSProxy : 10.9.9.9\n")
			b.WriteString("    HTTPSPort : 9999\n")
			b.WriteString("  }\n")
		}
		if len(exceptions) > 0 || nestedInsideExceptions {
			b.WriteString("  ExceptionsList : <array> {\n")
			for i, ex := range exceptions {
				fmt.Fprintf(&b, "    %d : %s\n", i, ex)
			}
			if nestedInsideExceptions {
				// Depth-3 nested block inside ExceptionsList must NOT be captured as bypass.
				b.WriteString("    nested : <dictionary> {\n")
				b.WriteString("      0 : should.not.appear.example\n")
				b.WriteString("    }\n")
			}
			b.WriteString("  }\n")
		}
		if httpsEnabled {
			b.WriteString("  HTTPSEnable : 1\n")
		} else {
			b.WriteString("  HTTPSEnable : 0\n")
		}
		if httpsHost != "" {
			fmt.Fprintf(&b, "  HTTPSProxy : %s\n", httpsHost)
		}
		fmt.Fprintf(&b, "  HTTPSPort : %d\n", httpsPort)
		if httpEnabled {
			b.WriteString("  HTTPEnable : 1\n")
		} else {
			b.WriteString("  HTTPEnable : 0\n")
		}
		if httpHost != "" {
			fmt.Fprintf(&b, "  HTTPProxy : %s\n", httpHost)
		}
		fmt.Fprintf(&b, "  HTTPPort : %d\n", httpPort)
		b.WriteString("  SOCKSEnable : 1\n")
		b.WriteString("  SOCKSProxy : 127.0.0.1\n")
		b.WriteString("  SOCKSPort : 1080\n")
		b.WriteString("}\n")

		got := ParseDarwinScutilProxy(b.String())

		wantHTTPS := ""
		if httpsEnabled && httpsHost != "" {
			wantHTTPS = formatProxyHostPort(httpsHost, strconv.Itoa(httpsPort))
		}
		wantHTTP := ""
		if httpEnabled && httpHost != "" {
			wantHTTP = formatProxyHostPort(httpHost, strconv.Itoa(httpPort))
		}
		wantOrigin := wantHTTPS
		if wantOrigin == "" {
			wantOrigin = wantHTTP
		}

		if wantOrigin == "" {
			if got.Origin != "" || len(got.Bypass) != 0 {
				rt.Fatalf("expected empty Config when no valid proxy enabled, got %+v", got)
			}
			return
		}
		if got.Origin != wantOrigin {
			rt.Fatalf("ParseDarwinScutilProxy origin = %q, want %q", got.Origin, wantOrigin)
		}
		if !slices.Equal(got.Bypass, exceptions) {
			rt.Fatalf("ParseDarwinScutilProxy bypass = %v, want %v", got.Bypass, exceptions)
		}
	})
}

// TestPropMatchesNoProxyExactBareHostAndRules covers INF-SBE-e28b3f5f-01:
// exactBareHost=true matches bare host without over-matching subdomains, while *.dom/.dom match subdomains only
// and host:port enforces effective default ports.
func TestPropMatchesNoProxyExactBareHostAndRules(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := genHost().Draw(rt, "baseHost")
		subLabel := genDomainLabel().Draw(rt, "subLabel")
		sub := subLabel + "." + base
		other := "x" + base // shares suffix text without dot boundary
		scheme := rapid.SampledFrom([]string{"http", "https"}).Draw(rt, "scheme")
		defaultPort := "80"
		if scheme == "https" {
			defaultPort = "443"
		}

		bareURL, _ := url.Parse(scheme + "://" + base + "/path")
		subURL, _ := url.Parse(scheme + "://" + sub + "/path")
		otherURL, _ := url.Parse(scheme + "://" + other + "/path")

		// Bare host with exactBareHost=true: exact match ONLY.
		if !MatchesNoProxyList(bareURL, []string{base}, true) {
			rt.Fatalf("exactBareHost=true failed to match bare host %q", base)
		}
		if MatchesNoProxyList(subURL, []string{base}, true) {
			rt.Fatalf("exactBareHost=true over-matched subdomain %q against bare rule %q", sub, base)
		}
		if MatchesNoProxyList(otherURL, []string{base}, true) {
			rt.Fatalf("exactBareHost=true matched non-subdomain %q against %q", other, base)
		}

		// Bare host with exactBareHost=false: matches bare AND subdomain, never non-dot suffix.
		if !MatchesNoProxyList(bareURL, []string{base}, false) {
			rt.Fatalf("exactBareHost=false failed to match bare host %q", base)
		}
		if !MatchesNoProxyList(subURL, []string{base}, false) {
			rt.Fatalf("exactBareHost=false failed to match subdomain %q", sub)
		}
		if MatchesNoProxyList(otherURL, []string{base}, false) {
			rt.Fatalf("exactBareHost=false matched non-dot suffix %q against %q", other, base)
		}

		// *.dom and .dom rules: match sub.dom, NEVER bare dom (regardless of exactBareHost).
		for _, prefix := range []string{"*.", "."} {
			rule := prefix + base
			for _, exact := range []bool{true, false} {
				if MatchesNoProxyList(bareURL, []string{rule}, exact) {
					rt.Fatalf("rule %q (exact=%v) matched bare host %q", rule, exact, base)
				}
				if !MatchesNoProxyList(subURL, []string{rule}, exact) {
					rt.Fatalf("rule %q (exact=%v) failed to match subdomain %q", rule, exact, sub)
				}
			}
		}

		// host:port enforces effective port (default 80/443 when omitted).
		otherPort := rapid.IntRange(1024, 65000).Draw(rt, "otherPort")
		otherPortStr := strconv.Itoa(otherPort)
		if !MatchesNoProxyList(bareURL, []string{base + ":" + defaultPort}, true) {
			rt.Fatalf("default port rule %s:%s failed to match %s", base, defaultPort, bareURL)
		}
		if MatchesNoProxyList(bareURL, []string{base + ":" + otherPortStr}, true) {
			rt.Fatalf("mismatched port rule %s:%s matched %s", base, otherPortStr, bareURL)
		}
		explicitURL, _ := url.Parse(fmt.Sprintf("%s://%s:%s/p", scheme, base, otherPortStr))
		if !MatchesNoProxyList(explicitURL, []string{base + ":" + otherPortStr}, true) {
			rt.Fatalf("explicit port rule %s:%s failed to match %s", base, otherPortStr, explicitURL)
		}
		if MatchesNoProxyList(explicitURL, []string{base + ":" + defaultPort}, true) {
			rt.Fatalf("default port rule %s:%s matched explicit port URL %s", base, defaultPort, explicitURL)
		}

		// <local> matches single-label non-IP hosts and not dotted hosts.
		localURL, _ := url.Parse(scheme + "://" + subLabel + "/status")
		if !MatchesNoProxyList(localURL, []string{"<local>"}, true) {
			rt.Fatalf("<local> failed to match single-label host %q", subLabel)
		}
		if MatchesNoProxyList(bareURL, []string{"<local>"}, true) {
			rt.Fatalf("<local> matched dotted host %q", base)
		}
	})
}

// TestPropSanitizeSubprocessNoProxyAndConfigEnv covers INF-SBE-e28b3f5f-01:
// SanitizeSubprocessNoProxy strips <local>, .* suffixes, empty/'.', commas/CR/LF, and case-insensitive duplicates;
// ApplyInstallProxyConfigEnv sets identical deduplicated NO_PROXY and no_proxy while preserving unrelated env entries.
func TestPropSanitizeSubprocessNoProxyAndConfigEnv(t *testing.T) {
	ruleTokenGen := rapid.SampledFrom([]string{
		"", "   ", ".", "*.", "<local>", "<LOCAL>",
		"192.168.*", "10.*", "*.local", "*.LOCAL", ".local",
		"github.com", "GITHUB.COM", "api.example.org:443",
		"bad,comma.com", "bad\ncrlf.com", "bad\rcr.com",
		"10.0.0.0/8", "*", "  *.corp.test  ",
	})

	rapid.Check(t, func(rt *rapid.T) {
		rules := rapid.SliceOfN(ruleTokenGen, 0, 12).Draw(rt, "rules")
		got := SanitizeSubprocessNoProxy(rules)

		seen := map[string]bool{}
		for _, tok := range got {
			if tok == "" || tok == "." {
				rt.Fatalf("SanitizeSubprocessNoProxy emitted empty/dot token %q from %v", tok, rules)
			}
			if strings.EqualFold(tok, "<local>") || strings.HasSuffix(tok, ".*") || strings.HasPrefix(tok, "*.") {
				rt.Fatalf("SanitizeSubprocessNoProxy emitted unsanitized token %q from %v", tok, rules)
			}
			if strings.ContainsAny(tok, ",\r\n") {
				rt.Fatalf("SanitizeSubprocessNoProxy emitted delimiter/newline token %q from %v", tok, rules)
			}
			lower := strings.ToLower(tok)
			if seen[lower] {
				rt.Fatalf("SanitizeSubprocessNoProxy emitted duplicate %q in %v", tok, got)
			}
			seen[lower] = true
		}

		// Idempotence of sanitization.
		got2 := SanitizeSubprocessNoProxy(got)
		if !slices.Equal(got, got2) {
			rt.Fatalf("SanitizeSubprocessNoProxy not idempotent: %v -> %v", got, got2)
		}

		// ApplyInstallProxyConfigEnv behavior.
		origin := genValidProxyOrigin().Draw(rt, "origin")
		unrelated := rapid.SliceOfN(
			rapid.SampledFrom([]string{"PATH=/usr/bin", "HOME=/tmp/u", "LANG=en_US.UTF-8", "MALFORMED_NO_EQUALS"}),
			0, 4,
		).Draw(rt, "unrelated")
		existingNoProxy := rapid.SampledFrom([]string{"", "existing.internal", "GITHUB.COM,existing.internal"}).Draw(rt, "existingNoProxy")
		env := append([]string(nil), unrelated...)
		if existingNoProxy != "" {
			env = append(env, "NO_PROXY="+existingNoProxy, "no_proxy="+strings.ToLower(existingNoProxy))
		}
		envSnapshot := append([]string(nil), env...)

		cfg := Config{Origin: origin, Bypass: rules}
		out := ApplyInstallProxyConfigEnv(env, cfg)

		if !slices.Equal(env, envSnapshot) {
			rt.Fatalf("ApplyInstallProxyConfigEnv mutated input slice")
		}

		// Unrelated entries must remain in exact relative order.
		var keptUnrelated []string
		var upperNoProxy, lowerNoProxy []string
		for _, entry := range out {
			k, v, ok := strings.Cut(entry, "=")
			if !ok {
				keptUnrelated = append(keptUnrelated, entry)
				continue
			}
			switch k {
			case "NO_PROXY":
				upperNoProxy = append(upperNoProxy, v)
			case "no_proxy":
				lowerNoProxy = append(lowerNoProxy, v)
			default:
				if !strings.EqualFold(k, "HTTP_PROXY") && !strings.EqualFold(k, "HTTPS_PROXY") && !strings.EqualFold(k, "ALL_PROXY") {
					keptUnrelated = append(keptUnrelated, entry)
				}
			}
		}
		if !slices.Equal(keptUnrelated, unrelated) {
			rt.Fatalf("unrelated env entries altered: got %v, want %v", keptUnrelated, unrelated)
		}
		if len(got) > 0 {
			if len(upperNoProxy) != 1 || len(lowerNoProxy) != 1 || upperNoProxy[0] != lowerNoProxy[0] {
				rt.Fatalf("expected identical single NO_PROXY/no_proxy entries, got upper=%v lower=%v", upperNoProxy, lowerNoProxy)
			}
			// Check deduplication inside merged NO_PROXY value.
			mergedParts := strings.Split(upperNoProxy[0], ",")
			partSeen := map[string]bool{}
			for _, p := range mergedParts {
				low := strings.ToLower(p)
				if p == "" || partSeen[low] {
					rt.Fatalf("merged NO_PROXY has empty or duplicate entry %q in %q", p, upperNoProxy[0])
				}
				partSeen[low] = true
			}
		}

		// Idempotence of ApplyInstallProxyConfigEnv.
		out2 := ApplyInstallProxyConfigEnv(out, cfg)
		if !slices.Equal(out, out2) {
			rt.Fatalf("ApplyInstallProxyConfigEnv not idempotent:\nfirst:  %v\nsecond: %v", out, out2)
		}
	})
}

// TestPropInstallProxyValidationContextAndEnvIdempotence covers INF-SBE-89f68e64-01:
// Validate rejects malformed proxies, WithInstallProxy stores only valid trimmed origins,
// and ApplyInstallProxyEnv strips mixed-case proxy vars and is idempotent.
func TestPropInstallProxyValidationContextAndEnvIdempotence(t *testing.T) {
	invalidProxyGen := rapid.OneOf(
		rapid.Just("socks5://127.0.0.1:1080"),
		rapid.Just("ftp://proxy.example:21"),
		rapid.Just("http://user:pass@127.0.0.1:7890"),
		rapid.Just("https://user@proxy.local:8080"),
		rapid.Just("http://127.0.0.1:7890/pac.js"),
		rapid.Just("http://127.0.0.1:7890?a=1"),
		rapid.Just("http://127.0.0.1:7890#frag"),
		rapid.Just("http://127.0.0.1:0"),
		rapid.Just("http://127.0.0.1:65536"),
		rapid.Just("http://127.0.0.1:99999"),
		rapid.Just("http://127.0.0.1:"),
		rapid.Just("http://:7890"),
		rapid.Just("http://127.0.0.1:7890\nX-Injected=1"),
		rapid.Just("http://127.0.0.1:78 90"),
		rapid.Just("127.0.0.1:7890"), // missing scheme
	)

	rapid.Check(t, func(rt *rapid.T) {
		// 1. Validate & WithInstallProxy on valid origins (with optional surrounding whitespace).
		valid := genValidProxyOrigin().Draw(rt, "valid")
		padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padL")
		padR := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padR")
		if !Validate(valid) {
			rt.Fatalf("Validate(%q) = false, want true", valid)
		}
		ctx := WithInstallProxy(context.Background(), padL+valid+padR)
		if got := InstallProxyFromContext(ctx); got != valid {
			rt.Fatalf("InstallProxyFromContext = %q, want %q", got, valid)
		}

		// 2. Validate & WithInstallProxy on invalid origins.
		invalid := invalidProxyGen.Draw(rt, "invalid")
		if Validate(invalid) {
			rt.Fatalf("Validate(%q) = true, want false", invalid)
		}
		ctxInvalid := WithInstallProxy(context.Background(), invalid)
		if got := InstallProxyFromContext(ctxInvalid); got != "" {
			rt.Fatalf("WithInstallProxy stored invalid proxy %q -> %q", invalid, got)
		}
		// Whitespace-only should not store anything.
		if got := InstallProxyFromContext(WithInstallProxy(context.Background(), "   \t ")); got != "" {
			rt.Fatalf("WithInstallProxy stored whitespace proxy -> %q", got)
		}
		if got := InstallProxyFromContext(nil); got != "" {
			rt.Fatalf("InstallProxyFromContext(nil) = %q, want empty", got)
		}

		// 3. ApplyInstallProxyEnv strips mixed-case HTTP/HTTPS/ALL_PROXY, preserves unrelated entries, is idempotent.
		mixedProxyKeys := []string{
			"HTTP_PROXY=http://old:1", "http_proxy=http://old:2", "Http_Proxy=http://old:3",
			"HTTPS_PROXY=http://old:4", "https_proxy=http://old:5", "HtTpS_PrOxY=http://old:6",
			"ALL_PROXY=socks5://old:7", "all_proxy=socks5://old:8", "All_Proxy=http://old:9",
		}
		unrelatedPool := []string{"PATH=/usr/bin", "HOME=/tmp", "NO_PROXY=localhost", "NO_EQUALS_ENTRY", "FOO=bar=baz"}
		var env []string
		var wantUnrelated []string
		n := rapid.IntRange(0, 12).Draw(rt, "envLen")
		for i := 0; i < n; i++ {
			if rapid.Bool().Draw(rt, "isProxy") {
				env = append(env, rapid.SampledFrom(mixedProxyKeys).Draw(rt, "proxyEntry"))
			} else {
				u := rapid.SampledFrom(unrelatedPool).Draw(rt, "unrelEntry")
				env = append(env, u)
				wantUnrelated = append(wantUnrelated, u)
			}
		}
		origCopy := append([]string(nil), env...)

		var targetProxy string
		if rapid.Bool().Draw(rt, "setProxy") {
			targetProxy = padL + valid + padR
		} else {
			targetProxy = rapid.SampledFrom([]string{"", "   "}).Draw(rt, "emptyProxy")
		}
		trimmed := strings.TrimSpace(targetProxy)

		out := ApplyInstallProxyEnv(env, targetProxy)
		if !slices.Equal(env, origCopy) {
			rt.Fatalf("ApplyInstallProxyEnv mutated input slice")
		}

		var gotUnrelated []string
		proxyCounts := map[string]int{}
		for _, entry := range out {
			k, v, ok := strings.Cut(entry, "=")
			if ok && (strings.EqualFold(k, "HTTP_PROXY") || strings.EqualFold(k, "HTTPS_PROXY") || strings.EqualFold(k, "ALL_PROXY")) {
				if trimmed == "" {
					rt.Fatalf("ApplyInstallProxyEnv(..., %q) leaked proxy entry %q", targetProxy, entry)
				}
				if v != trimmed {
					rt.Fatalf("ApplyInstallProxyEnv proxy entry %q has value %q, want %q", entry, v, trimmed)
				}
				proxyCounts[k]++
			} else {
				gotUnrelated = append(gotUnrelated, entry)
			}
		}
		if !slices.Equal(gotUnrelated, wantUnrelated) {
			rt.Fatalf("unrelated entries changed: got %v, want %v", gotUnrelated, wantUnrelated)
		}
		if trimmed != "" {
			for _, wantKey := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
				if proxyCounts[wantKey] != 1 {
					rt.Fatalf("expected 1 entry for %s, got %d in %v", wantKey, proxyCounts[wantKey], out)
				}
			}
		}

		// Idempotence.
		out2 := ApplyInstallProxyEnv(out, targetProxy)
		if !slices.Equal(out, out2) {
			rt.Fatalf("ApplyInstallProxyEnv not idempotent:\nfirst:  %v\nsecond: %v", out, out2)
		}
	})
}

// TestPropStripInstallColorEnv covers INF-SUI1-a568c3c7-67:
// StripInstallColorEnv strips all ANSI color forcing env vars regardless of casing,
// appends NO_COLOR=1 exactly once at the end, preserves unrelated entries, is idempotent, and does not mutate input.
func TestPropStripInstallColorEnv(t *testing.T) {
	colorVars := []string{
		"FORCE_COLOR=1", "force_color=true", "Force_Color=3",
		"CLICOLOR_FORCE=1", "clicolor_force=1", "CliColor_Force=always",
		"CLICOLOR=1", "clicolor=0",
		"UV_COLOR=always", "uv_color=auto", "Uv_Color=1",
		"NO_COLOR=0", "no_color=1", "No_Color=",
	}
	unrelatedVars := []string{
		"PATH=/usr/bin", "TERM=xterm-256color", "COLORTERM=truecolor",
		"HOME=/tmp/home", "MALFORMED_ENTRY", "EMPTY_VAL=", "A=B=C",
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 16).Draw(rt, "n")
		env := make([]string, 0, n)
		var wantUnrelated []string
		for i := 0; i < n; i++ {
			if rapid.Bool().Draw(rt, "isColor") {
				env = append(env, rapid.SampledFrom(colorVars).Draw(rt, "colorEntry"))
			} else {
				u := rapid.SampledFrom(unrelatedVars).Draw(rt, "unrelEntry")
				env = append(env, u)
				wantUnrelated = append(wantUnrelated, u)
			}
		}
		orig := append([]string(nil), env...)

		out := StripInstallColorEnv(env)
		if !slices.Equal(env, orig) {
			rt.Fatalf("StripInstallColorEnv mutated input slice")
		}
		if len(out) == 0 || out[len(out)-1] != "NO_COLOR=1" {
			rt.Fatalf("expected output to end with NO_COLOR=1, got %v", out)
		}
		if !slices.Equal(out[:len(out)-1], wantUnrelated) {
			rt.Fatalf("unrelated entries mismatch: got %v, want %v", out[:len(out)-1], wantUnrelated)
		}
		for i, entry := range out {
			k, _, ok := strings.Cut(entry, "=")
			if !ok {
				continue
			}
			upper := strings.ToUpper(k)
			if upper == "FORCE_COLOR" || upper == "CLICOLOR_FORCE" || upper == "CLICOLOR" || upper == "UV_COLOR" {
				rt.Fatalf("forbidden color env %q remained in %v", entry, out)
			}
			if upper == "NO_COLOR" && i != len(out)-1 {
				rt.Fatalf("unexpected earlier NO_COLOR entry %q at index %d in %v", entry, i, out)
			}
		}

		// Idempotence.
		out2 := StripInstallColorEnv(out)
		if !slices.Equal(out, out2) {
			rt.Fatalf("StripInstallColorEnv not idempotent:\nfirst:  %v\nsecond: %v", out, out2)
		}
	})
}
