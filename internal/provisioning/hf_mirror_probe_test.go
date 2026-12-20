package provisioning

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func startTestConnectProxy(t *testing.T) (string, func() []string) {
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

func TestProbeHFMirrorOutcomes(t *testing.T) {
	t.Run("active on 2xx api", func(t *testing.T) {
		var gotAPIPath, gotAccept string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAPIPath = r.URL.Path
			gotAccept = r.Header.Get("Accept")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"sha":"abc"}`))
		}))
		defer srv.Close()

		client, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{
			Endpoint: srv.URL,
			Client:   client,
		})
		if res.Status != HFMirrorProbeActive || res.HTTPStatus != http.StatusOK || res.Endpoint != srv.URL {
			t.Fatalf("unexpected active probe result: %+v", res)
		}
		if res.Cause != "" {
			t.Fatalf("expected empty Cause on active probe, got %+v", res)
		}
		if gotAPIPath != DefaultHFMirrorProbePath || gotAccept != "application/json" {
			t.Fatalf("api probe = path=%q accept=%q, want %q / application/json", gotAPIPath, gotAccept, DefaultHFMirrorProbePath)
		}
	})

	t.Run("active when mirror follows 302 redirect to origin or CDN", func(t *testing.T) {
		originSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"sha":"abc"}`))
		}))
		defer originSrv.Close()

		mirrorSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://cas-bridge.xethub.hf.co"+r.URL.RequestURI(), http.StatusFound)
		}))
		defer mirrorSrv.Close()

		originURL, _ := url.Parse(originSrv.URL)
		mirrorURL, _ := url.Parse(mirrorSrv.URL)
		client, err := NewHTTPClientWithTransport("", 5*time.Second, &mirrorRedirectTestRT{
			mirrorTarget: mirrorURL, mirrorBase: mirrorSrv.Client().Transport,
			originTarget: originURL, originBase: originSrv.Client().Transport,
		})
		if err != nil {
			t.Fatal(err)
		}
		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{Endpoint: mirrorSrv.URL, Client: client})
		if res.Status != HFMirrorProbeActive || res.HTTPStatus != http.StatusOK || res.Cause != "" {
			t.Fatalf("expected active when mirror follows 302 redirect, got %+v", res)
		}
	})

	t.Run("unreachable on 200 html login page", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<!doctype html><html><body>Sign in</body></html>"))
		}))
		defer srv.Close()

		client, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{
			Endpoint: srv.URL,
			Client:   client,
		})
		if res.Status != HFMirrorProbeUnreachable || res.HTTPStatus != http.StatusOK || res.Cause != "unexpected_content" {
			t.Fatalf("expected unreachable unexpected_content on HTML 200, got %+v", res)
		}
	})

	t.Run("unreachable on 502", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer srv.Close()

		client, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{
			Endpoint: srv.URL,
			Client:   client,
		})
		if res.Status != HFMirrorProbeUnreachable || res.HTTPStatus != http.StatusBadGateway || res.Cause != "upstream_http_error" {
			t.Fatalf("unexpected 502 probe result: %+v", res)
		}
	})

	t.Run("unreachable on network error", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		closedURL := srv.URL
		tr := srv.Client().Transport
		srv.Close()

		client, err := NewHTTPClientWithTransport("", 2*time.Second, tr)
		if err != nil {
			t.Fatal(err)
		}
		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{
			Endpoint: closedURL,
			Client:   client,
		})
		if res.Status != HFMirrorProbeUnreachable || res.HTTPStatus != 0 || res.Cause == "" {
			t.Fatalf("unexpected network error probe result: %+v", res)
		}
	})

	t.Run("bypasses env HTTP/HTTPS proxy directly", func(t *testing.T) {
		proxyURL, takeTargets := startTestConnectProxy(t)
		t.Setenv("HTTPS_PROXY", proxyURL)
		t.Setenv("HTTP_PROXY", proxyURL)
		t.Setenv("NO_PROXY", "")
		t.Setenv("no_proxy", "")

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		closedAddr := ln.Addr().String()
		_ = ln.Close()

		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{
			Endpoint: "https://" + closedAddr,
			Timeout:  2 * time.Second,
		})
		if res.Status != HFMirrorProbeUnreachable {
			t.Fatalf("expected unreachable against closed local port, got %+v", res)
		}
		if got := takeTargets(); len(got) != 0 {
			t.Fatalf("expected ProbeHFMirror to bypass proxy completely, but proxy received CONNECT %v", got)
		}
	})
}

func TestHFMirrorBypassesExplicitAndEnvProxy(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	proxyURL, takeTargets := startTestConnectProxy(t)
	t.Setenv("HTTPS_PROXY", proxyURL)
	t.Setenv("HTTP_PROXY", proxyURL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("INFERYARD_NO_SYSTEM_PROXY", "1")
	t.Setenv("HF_ENDPOINT", "")

	// 1. Direct client helper returns nil proxy for HF mirror, and configured proxy otherwise.
	mirrorClient, err := newHTTPClientForHF(proxyURL, "https://hf-mirror.com", true, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer mirrorClient.CloseIdleConnections()
	if p, err := mirrorClient.ProxyForURL("https://hf-mirror.com/api/models/demo"); err != nil || p != nil {
		t.Fatalf("expected nil proxy for HF mirror client, got %v (err=%v)", p, err)
	}
	if p, err := mirrorClient.ProxyForURL("https://cas-bridge.xethub.hf.co/blob"); err != nil || p != nil {
		t.Fatalf("expected nil proxy on redirect target for HF mirror client, got %v (err=%v)", p, err)
	}

	originClient, err := newHTTPClientForHF(proxyURL, "", true, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer originClient.CloseIdleConnections()
	if p, err := originClient.ProxyForURL("https://huggingface.co/api/models/demo"); err != nil || p == nil || p.String() != proxyURL {
		t.Fatalf("expected explicit proxy %s for origin HF client, got %v (err=%v)", proxyURL, p, err)
	}

	msClient, err := newHTTPClientForHF(proxyURL, "https://hf-mirror.com", false, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer msClient.CloseIdleConnections()
	if p, err := msClient.ProxyForURL("https://modelscope.cn/api/v1/models/demo"); err != nil || p == nil || p.String() != proxyURL {
		t.Fatalf("expected explicit proxy %s for non-HF (ModelScope) client, got %v (err=%v)", proxyURL, p, err)
	}

	// 2. Real ResolveModelURL & AcquireModel with custom-port HFEndpoint mirror bypass ProxyOrigin
	// for both canonical huggingface.co URLs and direct mirror-host URLs (including explicit port).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedMirrorAddr := ln.Addr().String()
	closedMirror := "https://" + closedMirrorAddr
	_ = ln.Close()

	_, _ = ResolveModelURL(context.Background(), ModelResolveOptions{
		URL:         "https://huggingface.co/org/repo/blob/main/model.gguf",
		ProxyOrigin: proxyURL,
		HFEndpoint:  closedMirror,
		Timeout:     2 * time.Second,
	})
	if got := takeTargets(); len(got) != 0 {
		t.Fatalf("expected ResolveModelURL with HF mirror to bypass proxy, got CONNECT %v", got)
	}

	rev := strings.Repeat("c", 40)
	_, _ = AcquireModel(context.Background(), ModelAcquireOptions{
		Source:      fmt.Sprintf("https://huggingface.co/org/repo/blob/%s/model.gguf", rev),
		OutDir:      filepath.Join(t.TempDir(), "direct-mirror-acquire"),
		ProxyOrigin: proxyURL,
		HFEndpoint:  closedMirror,
		Timeout:     2 * time.Second,
	})
	if got := takeTargets(); slices.Contains(got, closedMirrorAddr) {
		t.Fatalf("expected AcquireModel(origin URL) with HF mirror to bypass proxy for the mirror attempt, got CONNECT %v", got)
	}

	_, _ = AcquireModel(context.Background(), ModelAcquireOptions{
		Source:      fmt.Sprintf("%s/org/repo/blob/%s/model.gguf", closedMirror, rev),
		OutDir:      filepath.Join(t.TempDir(), "direct-port-mirror-acquire"),
		ProxyOrigin: proxyURL,
		HFEndpoint:  closedMirror,
		Timeout:     2 * time.Second,
	})
	if got := takeTargets(); slices.Contains(got, closedMirrorAddr) {
		t.Fatalf("expected AcquireModel(custom-port mirror URL) to bypass proxy, got CONNECT %v", got)
	}

	// 3. Cross-platform main + companion keeps per-item proxy isolation:
	// ModelScope main uses proxy while HF mirror companion bypasses proxy (size probe + download).
	_, msMainErr := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:      fmt.Sprintf("https://modelscope.cn/org/repo/blob/%s/main.gguf", rev),
		OutDir:      filepath.Join(t.TempDir(), "mixed-ms-main-hf-comp"),
		ProxyOrigin: proxyURL,
		HFEndpoint:  closedMirror,
		Timeout:     2 * time.Second,
		Companions: []ModelCompanionSpec{
			{Role: "ple", SourceURL: fmt.Sprintf("%s/org/repo/blob/%s/mmproj.gguf", closedMirror, rev)},
		},
	})
	if msMainErr == nil || strings.Contains(msMainErr.Error(), "invalid_model_source") {
		t.Fatalf("unexpected preflight error on MS main + HF companion: %v", msMainErr)
	}
	if got := takeTargets(); !slices.Contains(got, "modelscope.cn:443") || slices.Contains(got, closedMirrorAddr) {
		t.Fatalf("expected MS main to use proxy and HF mirror companion to bypass proxy, got CONNECT %v", got)
	}

	// Reverse direction: HF mirror main bypasses proxy while ModelScope companion uses proxy.
	_, hfMainErr := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:      fmt.Sprintf("%s/org/repo/blob/%s/main.gguf", closedMirror, rev),
		OutDir:      filepath.Join(t.TempDir(), "mixed-hf-main-ms-comp"),
		ProxyOrigin: proxyURL,
		HFEndpoint:  closedMirror,
		Timeout:     2 * time.Second,
		Companions: []ModelCompanionSpec{
			{Role: "ple", SourceURL: fmt.Sprintf("https://modelscope.cn/org/repo/blob/%s/mmproj.gguf", rev)},
		},
	})
	if hfMainErr == nil || strings.Contains(hfMainErr.Error(), "invalid_model_source") {
		t.Fatalf("unexpected preflight error on HF main + MS companion: %v", hfMainErr)
	}
	if got := takeTargets(); !slices.Contains(got, "modelscope.cn:443") || slices.Contains(got, closedMirrorAddr) {
		t.Fatalf("expected HF mirror main to bypass proxy and MS companion to use proxy, got CONNECT %v", got)
	}

	// 4. Without HF mirror, ResolveModelURL uses ProxyOrigin as before.
	_, _ = ResolveModelURL(context.Background(), ModelResolveOptions{
		URL:         "https://huggingface.co/org/repo/blob/main/model.gguf",
		ProxyOrigin: proxyURL,
		Timeout:     2 * time.Second,
	})
	if got := takeTargets(); len(got) == 0 || got[0] != "huggingface.co:443" {
		t.Fatalf("expected ResolveModelURL without mirror to use proxy for huggingface.co:443, got %v", got)
	}
}

type mirrorRedirectTestRT struct {
	mirrorTarget *url.URL
	mirrorBase   http.RoundTripper
	originTarget *url.URL
	originBase   http.RoundTripper
}

func (rt *mirrorRedirectTestRT) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	if isHFOriginHost(req.URL.Hostname()) {
		cloned.URL.Scheme = rt.originTarget.Scheme
		cloned.URL.Host = rt.originTarget.Host
		return rt.originBase.RoundTrip(cloned)
	}
	cloned.URL.Scheme = rt.mirrorTarget.Scheme
	cloned.URL.Host = rt.mirrorTarget.Host
	return rt.mirrorBase.RoundTrip(cloned)
}

func TestAcquireModelMirrorBypassedObservability(t *testing.T) {
	rev := strings.Repeat("e", 40)
	payload := distinctPayload(32 * 1024)
	dirFiles := map[string][]byte{
		"config.json":       []byte(`{"model_type":"demo"}`),
		"tokenizer.json":    []byte(`{"version":"1.0"}`),
		"model.safetensors": distinctPayload(8 * 1024),
	}

	originSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/repo/resolve/" + rev + "/tiny.gguf":
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(payload)
			}
		case "/api/models/org/dir/tree/" + rev:
			_, _ = fmt.Fprintf(w,
				`[{"type":"file","path":"config.json","size":%d},{"type":"file","path":"tokenizer.json","size":%d},{"type":"file","path":"model.safetensors","size":%d}]`,
				len(dirFiles["config.json"]), len(dirFiles["tokenizer.json"]), len(dirFiles["model.safetensors"]),
			)
		default:
			prefix := "/org/dir/resolve/" + rev + "/"
			if strings.HasPrefix(r.URL.Path, prefix) {
				rel := strings.TrimPrefix(r.URL.Path, prefix)
				if body, ok := dirFiles[rel]; ok {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
					w.WriteHeader(http.StatusOK)
					if r.Method != http.MethodHead {
						_, _ = w.Write(body)
					}
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer originSrv.Close()

	xetMirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := "https://cas-bridge.xethub.hf.co" + r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusFound)
	}))
	defer xetMirror.Close()

	directMirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/org/repo/resolve/"+rev+"/tiny.gguf" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(payload)
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer directMirror.Close()

	originURL, _ := url.Parse(originSrv.URL)
	xetMirrorURL, _ := url.Parse(xetMirror.URL)
	xetClient, err := NewHTTPClientWithTransport("", 10*time.Second, &mirrorRedirectTestRT{
		mirrorTarget: xetMirrorURL, mirrorBase: xetMirror.Client().Transport,
		originTarget: originURL, originBase: originSrv.Client().Transport,
	})
	if err != nil {
		t.Fatal(err)
	}

	gotSingle, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:     fmt.Sprintf("https://huggingface.co/org/repo/blob/%s/tiny.gguf", rev),
		OutDir:     filepath.Join(t.TempDir(), "xet-single"),
		HFEndpoint: xetMirror.URL,
		Client:     xetClient,
	})
	if err != nil {
		t.Fatalf("AcquireModel single through redirecting mirror failed: %v", err)
	}
	if _, exists := gotSingle["mirror_bypassed"]; exists {
		t.Fatalf("unexpected mirror_bypassed field on redirecting mirror download: %+v", gotSingle)
	}
	if bytesGot, _ := gotSingle["bytes"].(int64); bytesGot != int64(len(payload)) {
		t.Fatalf("single bytes = %d, want %d", bytesGot, len(payload))
	}

	gotDir, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:     fmt.Sprintf("https://huggingface.co/org/dir/tree/%s", rev),
		OutDir:     filepath.Join(t.TempDir(), "xet-dir"),
		Kind:       "directory",
		HFEndpoint: xetMirror.URL,
		Client:     xetClient,
	})
	if err != nil {
		t.Fatalf("AcquireModel directory through redirecting mirror failed: %v", err)
	}
	if _, exists := gotDir["mirror_bypassed"]; exists {
		t.Fatalf("unexpected mirror_bypassed field on directory mirror download: %+v", gotDir)
	}

	directClient, err := NewHTTPClientWithTransport("", 10*time.Second, directMirror.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	gotDirect, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:     fmt.Sprintf("https://huggingface.co/org/repo/blob/%s/tiny.gguf", rev),
		OutDir:     filepath.Join(t.TempDir(), "direct-single"),
		HFEndpoint: directMirror.URL,
		Client:     directClient,
	})
	if err != nil {
		t.Fatalf("AcquireModel direct mirror failed: %v", err)
	}
	if _, exists := gotDirect["mirror_bypassed"]; exists {
		t.Fatalf("unexpected mirror_bypassed field on direct mirror download: %+v", gotDirect)
	}
	if bytesGot, _ := gotDirect["bytes"].(int64); bytesGot != int64(len(payload)) {
		t.Fatalf("direct bytes = %d, want %d", bytesGot, len(payload))
	}
}
