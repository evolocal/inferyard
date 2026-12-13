package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

func firstManagedEngineBuildForHost() (core.ManagedEngineInstallRequest, bool) {
	platform := runtime.GOOS + "/" + runtime.GOARCH
	for _, family := range core.DefaultEngineCatalog().Families() {
		for _, release := range family.ReleasesForPlatform(platform, false) {
			for _, build := range release.Builds {
				if build.CanManagedVenvInstallOn(platform) {
					return core.ManagedEngineInstallRequest{
						Family:    family.ID,
						ReleaseID: release.ID,
						BuildID:   build.ID,
					}, true
				}
			}
		}
	}
	return core.ManagedEngineInstallRequest{}, false
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for file %s", path)
}

func TestManagedEngineDownloadSurvivesHTTPRequestCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake shell uv helper requires unix")
	}
	reqSpec, ok := firstManagedEngineBuildForHost()
	if !ok {
		t.Skipf("no managed_venv engine build in catalog for %s/%s", runtime.GOOS, runtime.GOARCH)
	}

	dir := t.TempDir()
	wsDir := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeBinDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(fakeBinDir, 0o700); err != nil {
		t.Fatal(err)
	}

	venvStarted := filepath.Join(dir, "venv-started")
	releaseVenv := filepath.Join(dir, "release-venv")
	pipStarted := filepath.Join(dir, "pip-started")
	uvScript := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "uv 0.13.6"
  exit 0
fi
if [ "$1" = "venv" ]; then
  touch %q
  i=0
  while [ ! -f %q ] && [ "$i" -lt 400 ]; do
    sleep 0.01
    i=$((i + 1))
  done
  exit 0
fi
if [ "$1" = "pip" ]; then
  touch %q
  sleep 5
  exit 0
fi
exit 0
`, venvStarted, releaseVenv, pipStarted)
	if err := os.WriteFile(filepath.Join(fakeBinDir, "uv"), []byte(uvScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithCancel(context.Background())
	svc, err := core.New(ctx, core.Options{
		SettingsPath:  filepath.Join(dir, "settings.json"),
		HostStatePath: filepath.Join(dir, "host.json"),
	})
	if err != nil {
		cancel()
		t.Fatalf("core.New failed: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		shutCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = svc.Shutdown(shutCtx)
	})
	wsRaw, _ := json.Marshal(wsDir)
	if _, apiErr := svc.UpdateSettings(map[string]json.RawMessage{"workspace_root": wsRaw}); apiErr != nil {
		t.Fatalf("UpdateSettings failed: %+v", apiErr)
	}

	srv, err := StartLocalServer(svc, ServerOptions{EndpointPath: filepath.Join(dir, "mcp-endpoint.json")})
	if err != nil {
		t.Fatalf("StartLocalServer failed: %v", err)
	}
	defer func() { _ = srv.Close(context.Background()) }()

	rec := srv.Endpoint()
	postRPC := func(payload map[string]any) map[string]any {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, rec.URL, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+rec.Token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}}).Do(req)
		if err != nil {
			t.Fatalf("HTTP POST failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("HTTP status %d: %s", resp.StatusCode, string(body))
		}
		var env struct {
			Result map[string]any `json:"result"`
			Error  *rpcError      `json:"error"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("unmarshal response: %v (%s)", err, string(body))
		}
		if env.Error != nil {
			t.Fatalf("JSON-RPC error: %+v", env.Error)
		}
		if isErr, _ := env.Result["isError"].(bool); isErr {
			t.Fatalf("tool returned error: %+v", env.Result)
		}
		return env.Result["structuredContent"].(map[string]any)
	}

	started := postRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "download_start",
			"arguments": map[string]any{
				"mode": "managed_engine",
				"managed_engine": map[string]any{
					"family":     reqSpec.Family,
					"release_id": reqSpec.ReleaseID,
					"build_id":   reqSpec.BuildID,
				},
			},
		},
	})
	taskID, _ := started["task_id"].(string)
	if taskID == "" {
		t.Fatalf("expected non-empty task_id, got %+v", started)
	}

	// The HTTP POST above has returned and net/http has canceled r.Context().
	// Verify the async install continues through venv and pip rather than cancelling.
	waitForFile(t, venvStarted, 5*time.Second)
	if err := os.WriteFile(releaseVenv, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, pipStarted, 5*time.Second)

	listed := postRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params":  map[string]any{"name": "downloads_list", "arguments": map[string]any{}},
	})
	foundActive := false
	for _, item := range listed["downloads"].([]any) {
		task := item.(map[string]any)
		if task["task_id"] == taskID {
			if task["state"] == "cancelled" || task["state"] == "failed" {
				t.Fatalf("managed_engine task was cancelled/failed after HTTP request returned: %+v", task)
			}
			foundActive = true
		}
	}
	if !foundActive {
		t.Fatalf("task %s missing from downloads_list: %+v", taskID, listed)
	}

	// Explicitly cancel so the fake pip sleep ends cleanly.
	_ = postRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "download_control",
			"arguments": map[string]any{"action": "cancel", "task_id": taskID},
		},
	})
}

func TestReadEndpointRecordRejectsNonHTTPAndNonLoopback(t *testing.T) {
	dir := t.TempDir()
	writeCase := func(name, rawURL string) string {
		p := filepath.Join(dir, name+".json")
		rec := EndpointRecord{
			Version:   "1.0",
			PID:       os.Getpid(),
			URL:       rawURL,
			Token:     strings.Repeat("a", 64),
			StartedAt: time.Now().UTC().Format(time.RFC3339),
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	rejected := []struct {
		name string
		url  string
	}{
		{"https_loopback", "https://127.0.0.1:8080/mcp"},
		{"file_scheme", "file:///etc/passwd"},
		{"remote_domain", "http://example.com:8080/mcp"},
		{"remote_ip", "http://192.168.1.5:8080/mcp"},
		{"userinfo", "http://user:pass@127.0.0.1:8080/mcp"},
		{"malformed", "http://[::1"},
	}
	for _, tc := range rejected {
		if _, err := ReadEndpointRecord(writeCase(tc.name, tc.url)); err == nil {
			t.Fatalf("expected ReadEndpointRecord to reject %s (%q)", tc.name, tc.url)
		}
	}

	accepted := []struct {
		name string
		url  string
	}{
		{"ipv4_loopback", "http://127.0.0.1:8080/mcp"},
		{"localhost", "http://localhost:8080/mcp"},
		{"ipv6_loopback", "http://[::1]:8080/mcp"},
	}
	for _, tc := range accepted {
		if _, err := ReadEndpointRecord(writeCase(tc.name, tc.url)); err != nil {
			t.Fatalf("expected ReadEndpointRecord to accept %s (%q), got %v", tc.name, tc.url, err)
		}
	}
}

func TestStdioBridgeNeverFollowsRedirects(t *testing.T) {
	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirectSrv.Close()

	endpointPath := filepath.Join(t.TempDir(), "mcp-endpoint.json")
	if err := WriteEndpointRecord(endpointPath, EndpointRecord{
		Version:   "1.0",
		PID:       os.Getpid(),
		URL:       redirectSrv.URL + MCPHTTPPath,
		Token:     "secret-token-should-never-leak",
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	bridge, err := NewStdioBridge(BridgeOptions{EndpointPath: endpointPath})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	stdin := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n")
	if err := bridge.Serve(context.Background(), stdin, &stdout, &stderr); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("bridge followed HTTP redirect and leaked request to target (%d hits)", targetHits.Load())
	}
	if !strings.Contains(stdout.String(), `"error"`) || !strings.Contains(stdout.String(), "302") {
		t.Fatalf("expected JSON-RPC error reporting HTTP 302, got: %s", stdout.String())
	}
}

func TestStdioBridgeRejectsOversizedStdinLine(t *testing.T) {
	endpointPath := filepath.Join(t.TempDir(), "mcp-endpoint.json")
	bridge, err := NewStdioBridge(BridgeOptions{EndpointPath: endpointPath})
	if err != nil {
		t.Fatal(err)
	}
	oversized := strings.Repeat("a", maxRPCBodyBytes+1024) + "\n"
	var stdout, stderr bytes.Buffer
	err = bridge.Serve(context.Background(), strings.NewReader(oversized), &stdout, &stderr)
	if !errors.Is(err, errStdinLineTooLarge) {
		t.Fatalf("expected errStdinLineTooLarge, got %v", err)
	}
	var resp struct {
		Error *rpcError `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); err != nil || resp.Error == nil || resp.Error.Code != -32600 {
		t.Fatalf("expected -32600 JSON-RPC error on stdout, got %q (err=%v)", stdout.String(), err)
	}
}

func TestHandlerBatchLimitAndContextCancellation(t *testing.T) {
	svc := newTestCoreService(t)
	h := NewHandler(svc)

	tooMany := make([]map[string]any, maxRPCBatchSize+1)
	for i := range tooMany {
		tooMany[i] = map[string]any{"jsonrpc": "2.0", "id": i + 1, "method": "ping"}
	}
	rawTooMany, err := json.Marshal(tooMany)
	if err != nil {
		t.Fatal(err)
	}
	rawResp, _, _ := h.HandlePayload(context.Background(), rawTooMany)
	var env struct {
		Error *rpcError `json:"error"`
	}
	if err := json.Unmarshal(rawResp, &env); err != nil || env.Error == nil || env.Error.Code != -32600 {
		t.Fatalf("expected -32600 error for oversized batch, got %s", string(rawResp))
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	smallBatch, _ := json.Marshal([]map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "ping"},
		{"jsonrpc": "2.0", "id": 2, "method": "ping"},
	})
	rawCanceled, _, _ := h.HandlePayload(canceledCtx, smallBatch)
	if len(rawCanceled) != 0 {
		t.Fatalf("expected canceled batch to stop before processing items, got %s", string(rawCanceled))
	}
}
