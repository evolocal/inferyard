package sysproxy

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestPropMatchesNoProxyExactBareHostAndRules(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := genHost().Draw(rt, "baseHost")
		subLabel := genDomainLabel().Draw(rt, "subLabel")
		sub := subLabel + "." + base
		other := "x" + base
		scheme := rapid.SampledFrom([]string{"http", "https"}).Draw(rt, "scheme")
		defaultPort := "80"
		if scheme == "https" {
			defaultPort = "443"
		}

		bareURL, _ := url.Parse(scheme + "://" + base + "/path")
		subURL, _ := url.Parse(scheme + "://" + sub + "/path")
		otherURL, _ := url.Parse(scheme + "://" + other + "/path")

		if !MatchesNoProxyList(bareURL, []string{base}, true) {
			rt.Fatalf("exactBareHost=true failed to match bare host %q", base)
		}
		if MatchesNoProxyList(subURL, []string{base}, true) {
			rt.Fatalf("exactBareHost=true over-matched subdomain %q against bare rule %q", sub, base)
		}
		if MatchesNoProxyList(otherURL, []string{base}, true) {
			rt.Fatalf("exactBareHost=true matched non-subdomain %q against %q", other, base)
		}

		if !MatchesNoProxyList(bareURL, []string{base}, false) {
			rt.Fatalf("exactBareHost=false failed to match bare host %q", base)
		}
		if !MatchesNoProxyList(subURL, []string{base}, false) {
			rt.Fatalf("exactBareHost=false failed to match subdomain %q", sub)
		}
		if MatchesNoProxyList(otherURL, []string{base}, false) {
			rt.Fatalf("exactBareHost=false matched non-dot suffix %q against %q", other, base)
		}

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

		localURL, _ := url.Parse(scheme + "://" + subLabel + "/status")
		if !MatchesNoProxyList(localURL, []string{"<local>"}, true) {
			rt.Fatalf("<local> failed to match single-label host %q", subLabel)
		}
		if MatchesNoProxyList(bareURL, []string{"<local>"}, true) {
			rt.Fatalf("<local> matched dotted host %q", base)
		}
	})
}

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

		got2 := SanitizeSubprocessNoProxy(got)
		if !slices.Equal(got, got2) {
			rt.Fatalf("SanitizeSubprocessNoProxy not idempotent: %v -> %v", got, got2)
		}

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

		out2 := ApplyInstallProxyConfigEnv(out, cfg)
		if !slices.Equal(out, out2) {
			rt.Fatalf("ApplyInstallProxyConfigEnv not idempotent:\nfirst:  %v\nsecond: %v", out, out2)
		}
	})
}
