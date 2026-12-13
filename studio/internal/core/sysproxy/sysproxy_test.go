package sysproxy

import (
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseWindowsProxyServer(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"127.0.0.1:7890", "http://127.0.0.1:7890"},
		{"http://127.0.0.1:7890/", "http://127.0.0.1:7890"},
		{"http=127.0.0.1:7890;https=127.0.0.1:7891", "http://127.0.0.1:7891"},
		{"socks=127.0.0.1:1080;http=127.0.0.1:7890", "http://127.0.0.1:7890"},
		{"socks=127.0.0.1:1080", ""},
		{"http://user:pass@127.0.0.1:7890", ""},
		{"http://127.0.0.1:7890/pac.js", ""},
		{"", ""},
	} {
		if got := ParseWindowsProxyServer(tc.raw); got != tc.want {
			t.Errorf("ParseWindowsProxyServer(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestParseDarwinScutilProxy(t *testing.T) {
	for _, tc := range []struct {
		name, raw, wantOrigin string
		wantBypass            []string
	}{
		{
			name: "prefers https over http and preserves exceptions list",
			raw: "<dictionary> {\n  ExceptionsList : <array> {\n    0 : 127.0.0.1\n    1 : *.local\n    2 : github.com\n    3 : <local>\n    4 : 192.168.*\n  }\n" +
				"  HTTPEnable : 1\n  HTTPPort : 7890\n  HTTPProxy : 127.0.0.1\n  HTTPSEnable : 1\n  HTTPSPort : 7897\n  HTTPSProxy : 127.0.0.1\n  SOCKSEnable : 1\n  SOCKSPort : 7898\n  SOCKSProxy : 127.0.0.1\n}",
			wantOrigin: "http://127.0.0.1:7897",
			wantBypass: []string{"127.0.0.1", "*.local", "github.com", "<local>", "192.168.*"},
		},
		{
			name:       "falls back to http when https disabled",
			raw:        "<dictionary> {\n  HTTPEnable : 1\n  HTTPPort : 7890\n  HTTPProxy : 127.0.0.1\n  HTTPSEnable : 0\n  HTTPSPort : 7897\n  HTTPSProxy : 127.0.0.1\n}",
			wantOrigin: "http://127.0.0.1:7890",
		},
		{
			name: "ignores socks-only config",
			raw:  "<dictionary> {\n  HTTPEnable : 0\n  HTTPSEnable : 0\n  SOCKSEnable : 1\n  SOCKSPort : 1080\n  SOCKSProxy : 127.0.0.1\n}",
		},
		{
			name:       "supports ipv6 host",
			raw:        "<dictionary> {\n  HTTPSEnable : 1\n  HTTPSPort : 7897\n  HTTPSProxy : ::1\n}",
			wantOrigin: "http://[::1]:7897",
		},
		{
			name: "ignores nested dictionary keys",
			raw:  "<dictionary> {\n  Nested : <dictionary> {\n    HTTPSEnable : 1\n    HTTPSPort : 7897\n    HTTPSProxy : 127.0.0.1\n  }\n  HTTPEnable : 0\n}",
		},
		{name: "empty output"},
	} {
		got := ParseDarwinScutilProxy(tc.raw)
		if got.Origin != tc.wantOrigin || !slices.Equal(got.Bypass, tc.wantBypass) {
			t.Errorf("%s: got %+v, want origin=%q bypass=%v", tc.name, got, tc.wantOrigin, tc.wantBypass)
		}
	}
}

func TestFallbackProxyFuncNoProxyAndSubprocessCleanup(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	liveOrigin := "http://" + ln.Addr().String()

	if !IsLoopbackProxyReachable(liveOrigin, 200*time.Millisecond) {
		t.Fatalf("expected %s to be reachable", liveOrigin)
	}

	origReader := osDownloadProxyReader
	t.Cleanup(func() { osDownloadProxyReader = origReader })
	setOSProxy := func(bypass ...string) {
		osDownloadProxyReader = func() Config {
			return Config{Origin: liveOrigin, Bypass: bypass}
		}
	}
	setOSProxy("*.local", "direct.example.org", "<local>", "192.168.*")

	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy", "no_proxy", "INFERYARD_NO_SYSTEM_PROXY"} {
		t.Setenv(k, "")
	}
	t.Setenv("NO_PROXY", ".github.com,modelscope.cn:443,10.0.0.0/8")

	assertProxy := func(rawURL, want string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
		p, err := FallbackProxyFunc(req)
		got := ""
		if p != nil {
			got = p.String()
		}
		if err != nil || got != want {
			t.Fatalf("FallbackProxyFunc(%q) = (%q, %v), want %q", rawURL, got, err, want)
		}
	}

	ghURL := "https://github.com/PrismML-Eng/llama.cpp/releases/download/v1/win.zip"
	apiGHURL := "https://api.github.com/repos/sunny0826/inferyard/releases/latest"
	assertProxy(ghURL, liveOrigin)
	for _, bypassURL := range []string{
		apiGHURL,
		"https://modelscope.cn/models/qwen/resolve/master/a.gguf",
		"https://cdn.modelscope.cn/file.gguf",
		"http://10.1.2.3:8080/internal",
		"http://127.0.0.1:18080/v1/models",
		"http://localhost:8080/health",
		"https://example.test/archive.zip",
		"https://direct.example.org/releases/latest",
		"http://mybox.local/api",
		"http://intranet:8080/status",
		"http://192.168.1.50:8000/v1",
	} {
		assertProxy(bypassURL, "")
	}
	assertProxy("https://sub.direct.example.org/file.dmg", liveOrigin)

	t.Setenv("NO_PROXY", "")
	setOSProxy("github.com")
	assertProxy(ghURL, "")
	assertProxy(apiGHURL, liveOrigin)
	setOSProxy("*.github.com")
	assertProxy(apiGHURL, "")

	setOSProxy("*.local", "direct.example.org", "<local>", "192.168.*")
	t.Setenv("NO_PROXY", ".github.com,modelscope.cn:443,10.0.0.0/8")

	gotNoProxy := ""
	for _, item := range ApplyInstallProxyConfigEnv([]string{"PATH=/usr/bin", "NO_PROXY=existing.internal"}, EffectiveSubprocessConfig("")) {
		if v, ok := strings.CutPrefix(item, "NO_PROXY="); ok {
			gotNoProxy = v
		}
	}
	if !strings.Contains(gotNoProxy, "existing.internal") || !strings.Contains(gotNoProxy, ".local") || !strings.Contains(gotNoProxy, "direct.example.org") ||
		strings.Contains(gotNoProxy, "<local>") || strings.Contains(gotNoProxy, "192.168.*") {
		t.Fatalf("unexpected merged subprocess NO_PROXY=%q", gotNoProxy)
	}

	t.Setenv("INFERYARD_NO_SYSTEM_PROXY", "1")
	assertProxy(ghURL, "")
	t.Setenv("INFERYARD_NO_SYSTEM_PROXY", "")

	_ = ln.Close()
	if IsLoopbackProxyReachable(liveOrigin, 100*time.Millisecond) {
		t.Fatalf("expected closed loopback listener %s to report unreachable", liveOrigin)
	}
	assertProxy(ghURL, "")

	for _, item := range ApplyInstallProxyEnv([]string{
		"PATH=/usr/bin", "HTTPS_PROXY=" + liveOrigin, "http_proxy=" + liveOrigin, "ALL_PROXY=socks5://127.0.0.1:1080",
	}, "") {
		if strings.Contains(strings.ToUpper(item), "PROXY=") {
			t.Fatalf("expected stale proxy env vars stripped when resolved proxy is empty, got %q", item)
		}
	}
}
