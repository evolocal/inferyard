package provisioning

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestProbeHFMirrorOutcomes(t *testing.T) {
	t.Run("active on 2xx api and direct file head", func(t *testing.T) {
		var gotAPIPath, gotAccept, gotFilePath, gotFileMethod string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == DefaultHFMirrorProbePath {
				gotAPIPath = r.URL.Path
				gotAccept = r.Header.Get("Accept")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"sha":"abc"}`))
				return
			}
			gotFilePath = r.URL.Path
			gotFileMethod = r.Method
			w.WriteHeader(http.StatusOK)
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
		if res.RedirectTarget != "" || res.Cause != "" {
			t.Fatalf("expected empty RedirectTarget/Cause on active probe, got %+v", res)
		}
		if gotAPIPath != DefaultHFMirrorProbePath || gotAccept != "application/json" {
			t.Fatalf("api probe = path=%q accept=%q, want %q / application/json", gotAPIPath, gotAccept, DefaultHFMirrorProbePath)
		}
		if gotFilePath != DefaultHFMirrorFileProbePath || gotFileMethod != http.MethodHead {
			t.Fatalf("file probe = method=%q path=%q, want HEAD %q", gotFileMethod, gotFilePath, DefaultHFMirrorFileProbePath)
		}
	})

	t.Run("active when file resolves to mirror CDN", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case DefaultHFMirrorProbePath:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"sha":"abc"}`))
			case DefaultHFMirrorFileProbePath:
				w.Header().Set("Location", "https://cdn-lfs-us-1.hf-mirror.com/repos/smollm2.gguf")
				w.WriteHeader(http.StatusFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		client, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{Endpoint: srv.URL, Client: client})
		if res.Status != HFMirrorProbeActive || res.HTTPStatus != http.StatusOK || res.Cause != "" {
			t.Fatalf("expected active on mirror CDN redirect, got %+v", res)
		}
	})

	t.Run("redirected_to_origin when file redirects to xethub.hf.co", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case DefaultHFMirrorProbePath:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"sha":"abc"}`))
			case DefaultHFMirrorFileProbePath:
				w.Header().Set("Location", "https://cas-bridge.xethub.hf.co/xet-bridge-us/demo/blob?Signature=secret#frag")
				w.WriteHeader(http.StatusFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		client, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{Endpoint: srv.URL, Client: client})
		if res.Status != HFMirrorProbeRedirectedToOrigin || res.HTTPStatus != http.StatusFound || res.Cause != HFMirrorCauseFileRedirected {
			t.Fatalf("expected file redirected_to_origin, got %+v", res)
		}
		if res.RedirectTarget != "https://cas-bridge.xethub.hf.co/xet-bridge-us/demo/blob" {
			t.Fatalf("unsanitized file redirect_target: %q", res.RedirectTarget)
		}
	})

	t.Run("file probe follows same-host redirect and falls back on 405", func(t *testing.T) {
		var gotRange string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case DefaultHFMirrorProbePath:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"sha":"abc"}`))
			case DefaultHFMirrorFileProbePath:
				if r.Method == http.MethodHead {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				gotRange = r.Header.Get("Range")
				w.Header().Set("Location", "/api/resolve-cache/models/demo.gguf")
				w.WriteHeader(http.StatusTemporaryRedirect)
			case "/api/resolve-cache/models/demo.gguf":
				w.Header().Set("Location", "https://us.aws.cdn.hf.co/xet-bridge-us/demo/blob?Expires=123")
				w.WriteHeader(http.StatusFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		client, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{Endpoint: srv.URL, Client: client})
		if gotRange != "bytes=0-0" {
			t.Fatalf("expected Range bytes=0-0 on 405 GET fallback, got %q", gotRange)
		}
		if res.Status != HFMirrorProbeRedirectedToOrigin || res.Cause != HFMirrorCauseFileRedirected || res.RedirectTarget != "https://us.aws.cdn.hf.co/xet-bridge-us/demo/blob" {
			t.Fatalf("expected same-host hop to catch origin redirect, got %+v", res)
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

	t.Run("redirected_to_origin sanitizes target", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://user:secret@HUGGINGFACE.CO/api/models/unsloth/demo?token=xyz#section")
			w.WriteHeader(http.StatusTemporaryRedirect)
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
		if res.Status != HFMirrorProbeRedirectedToOrigin || res.HTTPStatus != http.StatusTemporaryRedirect {
			t.Fatalf("unexpected redirected probe result: %+v", res)
		}
		wantTarget := "https://HUGGINGFACE.CO/api/models/unsloth/demo"
		if !strings.EqualFold(res.RedirectTarget, wantTarget) ||
			strings.ContainsAny(res.RedirectTarget, "?#@") ||
			strings.Contains(res.RedirectTarget, "secret") ||
			strings.Contains(res.RedirectTarget, "token=") {
			t.Fatalf("unsanitized redirect_target: %q", res.RedirectTarget)
		}
	})

	t.Run("unexpected redirect treated as unreachable", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://other.example.com/status")
			w.WriteHeader(http.StatusFound)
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
		if res.Status != HFMirrorProbeUnreachable || res.HTTPStatus != http.StatusFound || res.Cause != "unexpected_redirect" {
			t.Fatalf("unexpected non-origin redirect result: %+v", res)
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

	redirectingMirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := "https://huggingface.co" + r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusFound)
	}))
	defer redirectingMirror.Close()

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
	redirectMirrorURL, _ := url.Parse(redirectingMirror.URL)
	redirectClient, err := NewHTTPClientWithTransport("", 10*time.Second, &mirrorRedirectTestRT{
		mirrorTarget: redirectMirrorURL, mirrorBase: redirectingMirror.Client().Transport,
		originTarget: originURL, originBase: originSrv.Client().Transport,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Single-file download redirected from mirror to huggingface.co sets mirror_bypassed=true.
	gotBypassed, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:     fmt.Sprintf("https://huggingface.co/org/repo/blob/%s/tiny.gguf", rev),
		OutDir:     filepath.Join(t.TempDir(), "bypassed-single"),
		HFEndpoint: redirectingMirror.URL,
		Client:     redirectClient,
	})
	if err != nil {
		t.Fatalf("AcquireModel bypassed single failed: %v", err)
	}
	if bypassed, ok := gotBypassed["mirror_bypassed"].(bool); !ok || !bypassed {
		t.Fatalf("expected mirror_bypassed=true, got %+v", gotBypassed)
	}

	// 2. Directory download redirected from mirror to huggingface.co sets mirror_bypassed=true.
	gotDirBypassed, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:     fmt.Sprintf("https://huggingface.co/org/dir/tree/%s", rev),
		OutDir:     filepath.Join(t.TempDir(), "bypassed-dir"),
		Kind:       "directory",
		HFEndpoint: redirectingMirror.URL,
		Client:     redirectClient,
	})
	if err != nil {
		t.Fatalf("AcquireModel bypassed directory failed: %v", err)
	}
	if bypassed, ok := gotDirBypassed["mirror_bypassed"].(bool); !ok || !bypassed {
		t.Fatalf("expected directory mirror_bypassed=true, got %+v", gotDirBypassed)
	}

	// 3. Single-file download redirected from mirror to cas-bridge.xethub.hf.co sets mirror_bypassed=true.
	xetMirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := "https://cas-bridge.xethub.hf.co" + r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusFound)
	}))
	defer xetMirror.Close()
	xetMirrorURL, _ := url.Parse(xetMirror.URL)
	xetClient, err := NewHTTPClientWithTransport("", 10*time.Second, &mirrorRedirectTestRT{
		mirrorTarget: xetMirrorURL, mirrorBase: xetMirror.Client().Transport,
		originTarget: originURL, originBase: originSrv.Client().Transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	gotXetBypassed, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:     fmt.Sprintf("https://huggingface.co/org/repo/blob/%s/tiny.gguf", rev),
		OutDir:     filepath.Join(t.TempDir(), "bypassed-xet"),
		HFEndpoint: xetMirror.URL,
		Client:     xetClient,
	})
	if err != nil {
		t.Fatalf("AcquireModel xet-bypassed single failed: %v", err)
	}
	if bypassed, ok := gotXetBypassed["mirror_bypassed"].(bool); !ok || !bypassed {
		t.Fatalf("expected mirror_bypassed=true on xethub.hf.co redirect, got %+v", gotXetBypassed)
	}

	// 4. Direct mirror download omits mirror_bypassed.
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
		t.Fatalf("expected mirror_bypassed to be omitted on direct mirror download, got %+v", gotDirect)
	}
}
