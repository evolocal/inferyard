package catalog

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func startCatalogTestConnectProxy(t *testing.T) (string, func() []string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var targets []string
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				fields := strings.Fields(line)
				if len(fields) >= 2 && strings.EqualFold(fields[0], "CONNECT") {
					mu.Lock()
					targets = append(targets, fields[1])
					mu.Unlock()
				} else if len(fields) >= 2 {
					mu.Lock()
					targets = append(targets, fields[0]+" "+fields[1])
					mu.Unlock()
				}
				_, _ = c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
			}(conn)
		}
	}()
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := append([]string(nil), targets...)
		targets = nil
		return out
	}
	return "http://" + ln.Addr().String(), take
}

func TestResolveModelURLHFMirrorBypassesProxy(t *testing.T) {
	proxyURL, takeTargets := startCatalogTestConnectProxy(t)
	t.Setenv("HTTP_PROXY", proxyURL)
	t.Setenv("HTTPS_PROXY", proxyURL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("HF_ENDPOINT", "")

	hfMirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/api/models/org/repo/revision/main"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"` + testHFRev + `"}`))
		case r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/resolve/"+testHFRev+"/demo.gguf"):
			w.Header().Set("Content-Length", "1024")
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hfMirrorSrv.Close()

	// 1. Explicit HFEndpoint mirror bypasses both ProxyOrigin and HTTP_PROXY/HTTPS_PROXY.
	got, err := ResolveModelURL(context.Background(), ModelResolveRequest{
		URL:         "https://huggingface.co/org/repo/blob/main/demo.gguf",
		ProxyOrigin: proxyURL,
		HFEndpoint:  hfMirrorSrv.URL,
		Timeout:     3 * time.Second,
	})
	if err != nil {
		t.Fatalf("ResolveModelURL with explicit HFEndpoint mirror failed (should bypass proxy): %v", err)
	}
	if got["revision"] != testHFRev || got["bytes"] != int64(1024) {
		t.Fatalf("unexpected resolve payload: %+v", got)
	}
	if targets := takeTargets(); len(targets) != 0 {
		t.Fatalf("expected HF mirror to bypass proxy completely, but proxy saw %v", targets)
	}

	// 2. Env HF_ENDPOINT (custom closed HTTPS port) bypasses both ProxyOrigin and HTTPS_PROXY.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()
	t.Setenv("HF_ENDPOINT", "https://"+closedAddr)

	_, _ = ResolveModelURL(context.Background(), ModelResolveRequest{
		URL:         "https://huggingface.co/org/repo/blob/main/demo.gguf",
		ProxyOrigin: proxyURL,
		Timeout:     2 * time.Second,
	})
	if targets := takeTargets(); len(targets) != 0 {
		t.Fatalf("expected env HF_ENDPOINT mirror to bypass ProxyOrigin, but proxy saw %v", targets)
	}
	_, _ = ResolveModelURL(context.Background(), ModelResolveRequest{
		URL:     "https://huggingface.co/org/repo/blob/main/demo.gguf",
		Timeout: 2 * time.Second,
	})
	if targets := takeTargets(); len(targets) != 0 {
		t.Fatalf("expected env HF_ENDPOINT mirror to bypass HTTPS_PROXY, but proxy saw %v", targets)
	}

	// 3. Invalid ProxyOrigin is still rejected even when HF mirror is active.
	_, err = ResolveModelURL(context.Background(), ModelResolveRequest{
		URL:         "https://huggingface.co/org/repo/blob/main/demo.gguf",
		ProxyOrigin: "not-a-valid-proxy",
		HFEndpoint:  "https://hf-mirror.com",
		Timeout:     2 * time.Second,
	})
	var pe *CurationPreparationError
	if !errors.As(err, &pe) || pe.Reason != "invalid_proxy_origin" {
		t.Fatalf("expected invalid_proxy_origin with bad ProxyOrigin on HF mirror, got %v", err)
	}

	// 4. Canonical HF origin still honors ProxyOrigin.
	t.Setenv("HF_ENDPOINT", "")
	_, _ = ResolveModelURL(context.Background(), ModelResolveRequest{
		URL:         "https://huggingface.co/org/repo/blob/main/demo.gguf",
		ProxyOrigin: proxyURL,
		Timeout:     2 * time.Second,
	})
	if targets := takeTargets(); len(targets) == 0 || targets[0] != "huggingface.co:443" {
		t.Fatalf("expected canonical HF to honor ProxyOrigin, proxy saw %v", targets)
	}

	// 5. ModelScope still honors ProxyOrigin even when HF_ENDPOINT points to a mirror.
	t.Setenv("HF_ENDPOINT", "https://hf-mirror.com")
	_, _ = ResolveModelURL(context.Background(), ModelResolveRequest{
		URL:         "https://modelscope.cn/models/org/repo/blob/master/demo.gguf",
		ProxyOrigin: proxyURL,
		Timeout:     2 * time.Second,
	})
	if targets := takeTargets(); len(targets) == 0 || targets[0] != "modelscope.cn:443" {
		t.Fatalf("expected ModelScope to honor ProxyOrigin even with HF mirror set, proxy saw %v", targets)
	}
}

func TestBuildResolveHTTPClientHFMirrorProxyBypass(t *testing.T) {
	const proxyOrigin = "http://127.0.0.1:7890"
	probeReq, err := http.NewRequest(http.MethodGet, "https://hf-mirror.com/api/models/org/repo", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Non-origin HF mirrors construct an explicit Transport with Proxy == nil.
	for _, mirrorBase := range []string{"https://hf-mirror.com", "https://mirror.corp.example:8443/hf"} {
		for _, proxy := range []string{"", proxyOrigin} {
			client, err := buildResolveHTTPClient(ModelResolveRequest{ProxyOrigin: proxy}, "huggingface", mirrorBase)
			if err != nil {
				t.Fatalf("buildResolveHTTPClient(%q, proxy=%q): %v", mirrorBase, proxy, err)
			}
			tr, ok := client.Transport.(*http.Transport)
			if !ok || tr == nil {
				t.Fatalf("expected *http.Transport for HF mirror %q (proxy=%q), got %T", mirrorBase, proxy, client.Transport)
			}
			if tr.Proxy != nil {
				t.Fatalf("expected Proxy == nil for HF mirror %q (proxy=%q), got non-nil func", mirrorBase, proxy)
			}
		}
	}

	// Canonical HF origins and subdomains (including trailing dot) honor ProxyOrigin.
	for _, originBase := range []string{
		"https://huggingface.co",
		"https://huggingface.co.",
		"https://cdn.huggingface.co",
		"https://hf.co",
		"https://cas-bridge.xethub.hf.co.",
	} {
		client, err := buildResolveHTTPClient(ModelResolveRequest{ProxyOrigin: proxyOrigin}, "huggingface", originBase)
		if err != nil {
			t.Fatalf("buildResolveHTTPClient(%q): %v", originBase, err)
		}
		tr, ok := client.Transport.(*http.Transport)
		if !ok || tr == nil || tr.Proxy == nil {
			t.Fatalf("expected proxy Transport for canonical HF origin %q, got %#v", originBase, client.Transport)
		}
		gotProxy, err := tr.Proxy(probeReq)
		if err != nil || gotProxy == nil || gotProxy.String() != proxyOrigin {
			t.Fatalf("origin %q proxy = %v (err=%v), want %s", originBase, gotProxy, err, proxyOrigin)
		}

		envClient, err := buildResolveHTTPClient(ModelResolveRequest{}, "huggingface", originBase)
		if err != nil {
			t.Fatalf("buildResolveHTTPClient(%q, no proxy): %v", originBase, err)
		}
		if envClient.Transport != nil {
			t.Fatalf("expected nil Transport (DefaultTransport/env proxy) for canonical HF origin %q, got %T", originBase, envClient.Transport)
		}
	}

	// ModelScope honors ProxyOrigin even though its host is not an HF origin.
	msClient, err := buildResolveHTTPClient(ModelResolveRequest{ProxyOrigin: proxyOrigin}, "modelscope", "https://modelscope.cn")
	if err != nil {
		t.Fatalf("buildResolveHTTPClient(modelscope): %v", err)
	}
	msTr, ok := msClient.Transport.(*http.Transport)
	if !ok || msTr == nil || msTr.Proxy == nil {
		t.Fatalf("expected proxy Transport for modelscope, got %#v", msClient.Transport)
	}
	msReq, _ := http.NewRequest(http.MethodGet, "https://modelscope.cn/api/v1/models/org/repo", nil)
	if gotProxy, err := msTr.Proxy(msReq); err != nil || gotProxy == nil || gotProxy.String() != proxyOrigin {
		t.Fatalf("modelscope proxy = %v (err=%v), want %s", gotProxy, err, proxyOrigin)
	}

	// Test-injected HTTPClient is preserved for HF mirror even with ProxyOrigin set.
	customRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("custom transport sentinel")
	})
	injected, err := buildResolveHTTPClient(ModelResolveRequest{
		ProxyOrigin: proxyOrigin,
		HTTPClient:  &http.Client{Transport: customRT},
	}, "huggingface", "https://hf-mirror.com")
	if err != nil {
		t.Fatalf("buildResolveHTTPClient(injected): %v", err)
	}
	if _, rtErr := injected.Transport.RoundTrip(probeReq); rtErr == nil || rtErr.Error() != "custom transport sentinel" {
		t.Fatalf("expected injected Transport preserved for HF mirror, got %v", rtErr)
	}

	// Invalid ProxyOrigin is rejected even on HF mirror.
	_, err = buildResolveHTTPClient(ModelResolveRequest{ProxyOrigin: "http://user:pass@127.0.0.1:7890"}, "huggingface", "https://hf-mirror.com")
	var pe *CurationPreparationError
	if !errors.As(err, &pe) || pe.Reason != "invalid_proxy_origin" {
		t.Fatalf("expected invalid_proxy_origin, got %v", err)
	}

	// Keep net/url check explicit for non-HF-origin detection helper.
	if u, _ := url.Parse("https://not-huggingface.co"); !isCurationHFMirrorEndpoint(u.String()) {
		t.Fatal("expected not-huggingface.co to be treated as non-origin mirror")
	}
}
