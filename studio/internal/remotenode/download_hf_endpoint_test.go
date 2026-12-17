package remotenode

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

func TestValidateHFEndpoint(t *testing.T) {
	valid := []any{
		nil,
		"https://hf-mirror.com",
		"https://hf-mirror.com/",
		"https://mirror.example.com:8443",
		"https://mirror.example.com/hf",
	}
	for _, raw := range valid {
		if err := validateHFEndpoint(raw); err != nil {
			t.Fatalf("validateHFEndpoint(%#v) unexpected error: %+v", raw, err)
		}
	}

	invalid := []any{
		"",
		123,
		"http://hf-mirror.com",
		"https://user:pass@hf-mirror.com",
		"https://hf-mirror.com?a=1",
		"https://hf-mirror.com#frag",
		"https://hf-mirror.com:0",
		"https://hf-mirror.com:99999",
		"https://hf-mirror.com:",
		"https://bad host.example",
		"https://hf-mirror.com\n",
	}
	for _, raw := range invalid {
		err := validateHFEndpoint(raw)
		if err == nil || err.Code != "invalid_params" || err.Message != "invalid_hf_endpoint" {
			t.Fatalf("validateHFEndpoint(%#v) = %+v, want invalid_params/invalid_hf_endpoint", raw, err)
		}
	}

	// DownloadManager.Start rejects invalid hf_endpoint before scheduling work.
	stateDir := t.TempDir()
	mgr := newDownloadManager(stateDir, NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir}), nil, nil, "", &sync.Mutex{})
	defer mgr.Close()
	_, rpcErr := mgr.Start(map[string]any{
		"kind":        "model",
		"title":       "demo",
		"source":      "huggingface",
		"source_url":  "https://huggingface.co/org/repo/blob/main/tiny.gguf",
		"hf_endpoint": "http://insecure.example",
	})
	if rpcErr == nil || rpcErr.Code != "invalid_params" || rpcErr.Message != "invalid_hf_endpoint" {
		t.Fatalf("Start with invalid hf_endpoint = %+v, want invalid_params/invalid_hf_endpoint", rpcErr)
	}
}

func TestDownloadManagerModelRoutesThroughHFEndpoint(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("c", 40)
	payload := []byte("GGUF-remote-mirror-payload-0123456789")

	var mu sync.Mutex
	var paths []string
	mirrorSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/models/org/repo/revision/main":
			_, _ = fmt.Fprintf(w, `{"sha":"%s"}`, rev)
		case "/org/repo/resolve/" + rev + "/tiny.gguf":
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(payload)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mirrorSrv.Close()

	client, err := provisioning.NewHTTPClientWithTransport("", 10*time.Second, mirrorSrv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	wsDir := defaultWorkspaceDir(stateDir)
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	doneCh := make(chan struct{}, 1)
	mgr := newDownloadManager(stateDir, NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir}), nil, func(frame remote.ControlV2Frame) {
		if frame.Event == remote.EventDownloadUpdated {
			select {
			case doneCh <- struct{}{}:
			default:
			}
		}
	}, "", &sync.Mutex{})
	mgr.httpClient = client
	defer mgr.Close()

	rec, rpcErr := mgr.Start(map[string]any{
		"kind":        "model",
		"title":       "tiny",
		"source":      "huggingface",
		"source_url":  "https://huggingface.co/org/repo/blob/main/tiny.gguf",
		"out_name":    "tiny-mirror",
		"hf_endpoint": mirrorSrv.URL,
	})
	if rpcErr != nil {
		t.Fatalf("DownloadManager.Start failed: %+v", rpcErr)
	}

	deadline := time.Now().Add(10 * time.Second)
	var finalRec DownloadRecord
	for time.Now().Before(deadline) {
		list := mgr.List()
		if len(list) == 1 && list[0].FinishedAt != nil {
			finalRec = list[0]
			break
		}
		select {
		case <-doneCh:
		case <-time.After(20 * time.Millisecond):
		}
	}
	if finalRec.TaskID != rec.TaskID || finalRec.State != "done" || finalRec.DownloadedBytes != int64(len(payload)) {
		t.Fatalf("unexpected final download record: %+v", finalRec)
	}
	gotBytes, err := os.ReadFile(filepath.Join(wsDir, "models", "tiny-mirror", "tiny.gguf"))
	if err != nil || string(gotBytes) != string(payload) {
		t.Fatalf("downloaded model mismatch: err=%v got=%q", err, string(gotBytes))
	}

	mu.Lock()
	defer mu.Unlock()
	var sawResolve, sawDownload bool
	for _, p := range paths {
		if strings.Contains(p, "/api/models/org/repo/revision/main") {
			sawResolve = true
		}
		if strings.Contains(p, "/org/repo/resolve/"+rev+"/tiny.gguf") {
			sawDownload = true
		}
	}
	if !sawResolve || !sawDownload {
		t.Fatalf("expected mirror to serve both resolve and download, saw paths=%v", paths)
	}
}

func TestDownloadManagerAcceptsHFMirrorAndCustomEndpointSourceURLs(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("d", 40)
	payload := []byte("GGUF-remote-custom-host-payload-0123456789")

	mirrorSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/org/repo/revision/main":
			_, _ = fmt.Fprintf(w, `{"sha":"%s"}`, rev)
		case "/org/repo/resolve/" + rev + "/tiny.gguf":
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(payload)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mirrorSrv.Close()

	client, err := provisioning.NewHTTPClientWithTransport("", 10*time.Second, mirrorSrv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}

	runStartAndWait := func(t *testing.T, params map[string]any, expectedDir string) {
		t.Helper()
		stateDir := t.TempDir()
		wsDir := defaultWorkspaceDir(stateDir)
		if err := os.MkdirAll(wsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		doneCh := make(chan struct{}, 1)
		mgr := newDownloadManager(stateDir, NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir}), nil, func(frame remote.ControlV2Frame) {
			if frame.Event == remote.EventDownloadUpdated {
				select {
				case doneCh <- struct{}{}:
				default:
				}
			}
		}, "", &sync.Mutex{})
		mgr.httpClient = client
		defer mgr.Close()

		rec, rpcErr := mgr.Start(params)
		if rpcErr != nil {
			t.Fatalf("DownloadManager.Start(%v) failed: %+v", params["source_url"], rpcErr)
		}
		deadline := time.Now().Add(10 * time.Second)
		var finalRec DownloadRecord
		for time.Now().Before(deadline) {
			list := mgr.List()
			if len(list) == 1 && list[0].FinishedAt != nil {
				finalRec = list[0]
				break
			}
			select {
			case <-doneCh:
			case <-time.After(20 * time.Millisecond):
			}
		}
		if finalRec.TaskID != rec.TaskID || finalRec.State != "done" || finalRec.DownloadedBytes != int64(len(payload)) {
			t.Fatalf("unexpected final download record: %+v", finalRec)
		}
		gotBytes, err := os.ReadFile(filepath.Join(wsDir, "models", expectedDir, "tiny.gguf"))
		if err != nil || string(gotBytes) != string(payload) {
			t.Fatalf("downloaded model mismatch at %s: err=%v got=%q", expectedDir, err, string(gotBytes))
		}
	}

	t.Run("hf_mirror_source_url_default_name_and_download", func(t *testing.T) {
		runStartAndWait(t, map[string]any{
			"kind":        "model",
			"title":       "tiny-hf-mirror",
			"source":      "huggingface",
			"source_url":  "https://hf-mirror.com/org/repo/blob/main/tiny.gguf",
			"hf_endpoint": mirrorSrv.URL,
		}, "tiny")
	})

	t.Run("custom_hf_endpoint_source_url_default_name_and_download", func(t *testing.T) {
		runStartAndWait(t, map[string]any{
			"kind":        "model",
			"title":       "tiny-custom-mirror",
			"source":      "huggingface",
			"source_url":  mirrorSrv.URL + "/org/repo/blob/main/tiny.gguf",
			"hf_endpoint": mirrorSrv.URL,
		}, "tiny")
	})

	t.Run("rejects_unmatched_and_unauthorized_hosts", func(t *testing.T) {
		stateDir := t.TempDir()
		mgr := newDownloadManager(stateDir, NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir}), nil, nil, "", &sync.Mutex{})
		defer mgr.Close()

		rejected := []struct {
			name       string
			sourceURL  string
			hfEndpoint any
		}{
			{
				name:      "custom_host_without_hf_endpoint",
				sourceURL: "https://mirror.internal:8443/org/repo/blob/main/tiny.gguf",
			},
			{
				name:       "custom_host_with_different_hf_endpoint_host",
				sourceURL:  "https://mirror.internal:8443/org/repo/blob/main/tiny.gguf",
				hfEndpoint: "https://other.internal:8443",
			},
			{
				name:       "custom_host_with_different_hf_endpoint_port",
				sourceURL:  "https://mirror.internal:8443/org/repo/blob/main/tiny.gguf",
				hfEndpoint: "https://mirror.internal:9443",
			},
			{
				name:      "unauthorized_host",
				sourceURL: "https://evil.example/org/repo/blob/main/tiny.gguf",
			},
			{
				name:       "unauthorized_host_with_custom_hf_endpoint",
				sourceURL:  "https://evil.example/org/repo/blob/main/tiny.gguf",
				hfEndpoint: "https://mirror.internal:8443",
			},
		}
		for _, tc := range rejected {
			params := map[string]any{
				"kind":       "model",
				"title":      tc.name,
				"source":     "huggingface",
				"source_url": tc.sourceURL,
			}
			if tc.hfEndpoint != nil {
				params["hf_endpoint"] = tc.hfEndpoint
			}
			_, rpcErr := mgr.Start(params)
			if rpcErr == nil || rpcErr.Code != "invalid_params" || rpcErr.Message != "invalid_model_source" {
				t.Fatalf("%s: Start = %+v, want invalid_params/invalid_model_source", tc.name, rpcErr)
			}
		}
	})
}

func TestParseModelSourceDefaultNameHFMirrorAndCustomEndpoint(t *testing.T) {
	okCases := []struct {
		name       string
		sourceURL  string
		hfEndpoint string
		want       string
	}{
		{
			name:      "hf_mirror_gguf",
			sourceURL: "https://hf-mirror.com/org/repo/blob/main/tiny.gguf",
			want:      "tiny",
		},
		{
			name:      "hf_mirror_directory_root",
			sourceURL: "https://hf-mirror.com/org/my-dir-repo/tree/main",
			want:      "my-dir-repo",
		},
		{
			name:      "hf_mirror_directory_subpath",
			sourceURL: "https://hf-mirror.com/org/my-dir-repo/tree/main/q4",
			want:      "q4",
		},
		{
			name:       "custom_port_endpoint_exact",
			sourceURL:  "https://mirror.internal:8443/org/repo/blob/main/tiny.gguf",
			hfEndpoint: "https://mirror.internal:8443",
			want:       "tiny",
		},
		{
			name:       "custom_port_endpoint_case_and_path",
			sourceURL:  "https://mirror.internal:8443/org/my-dir-repo/tree/main",
			hfEndpoint: "https://MIRROR.INTERNAL:8443/hf",
			want:       "my-dir-repo",
		},
	}
	for _, tc := range okCases {
		t.Run(tc.name, func(t *testing.T) {
			got, rpcErr := parseModelSourceDefaultName(tc.sourceURL, tc.hfEndpoint)
			if rpcErr != nil || got != tc.want {
				t.Fatalf("parseModelSourceDefaultName(%q, %q) = (%q, %+v), want (%q, nil)", tc.sourceURL, tc.hfEndpoint, got, rpcErr, tc.want)
			}
		})
	}

	badCases := []struct {
		name       string
		sourceURL  string
		hfEndpoint string
	}{
		{
			name:      "custom_host_missing_endpoint",
			sourceURL: "https://mirror.internal:8443/org/repo/blob/main/tiny.gguf",
		},
		{
			name:       "custom_host_mismatched_endpoint",
			sourceURL:  "https://mirror.internal:8443/org/repo/blob/main/tiny.gguf",
			hfEndpoint: "https://other.internal:8443",
		},
		{
			name:       "custom_host_insecure_http_endpoint",
			sourceURL:  "https://mirror.internal:8443/org/repo/blob/main/tiny.gguf",
			hfEndpoint: "http://mirror.internal:8443",
		},
		{
			name:      "hf_mirror_rejects_modelscope_file_view_layout",
			sourceURL: "https://hf-mirror.com/models/org/repo/file/view/main/tiny.gguf",
		},
		{
			name:      "unauthorized_host",
			sourceURL: "https://evil.example/org/repo/blob/main/tiny.gguf",
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			got, rpcErr := parseModelSourceDefaultName(tc.sourceURL, tc.hfEndpoint)
			if rpcErr == nil || rpcErr.Code != "invalid_params" || rpcErr.Message != "invalid_model_source" {
				t.Fatalf("parseModelSourceDefaultName(%q, %q) = (%q, %+v), want invalid_params/invalid_model_source", tc.sourceURL, tc.hfEndpoint, got, rpcErr)
			}
		})
	}
}
