package mcp

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestForwardDeepLinkToRunningStudio(t *testing.T) {
	dir := t.TempDir()
	svc := newTestCoreServiceIn(t, dir)

	srv, err := StartLocalServer(svc, ServerOptions{EndpointPath: filepath.Join(dir, EndpointFileName)})
	if err != nil {
		t.Fatalf("StartLocalServer: %v", err)
	}
	defer func() { _ = srv.Close(context.Background()) }()

	var (
		mu       sync.Mutex
		received string
	)
	srv.SetDeepLinkHandler(func(u string) {
		mu.Lock()
		received = u
		mu.Unlock()
	})

	want := "inferyard://launch?artifact_id=qwen3-8b&engine=llama-cpp&context_size=8192"
	if !ForwardDeepLink(t.Context(), dir, want) {
		t.Fatal("expected ForwardDeepLink to succeed against running LocalServer")
	}
	mu.Lock()
	got := received
	mu.Unlock()
	if got != want {
		t.Fatalf("received deeplink = %q, want %q", got, want)
	}

	// Non-inferyard scheme must be rejected locally.
	if ForwardDeepLink(t.Context(), dir, "https://evil.example/launch") {
		t.Fatal("expected non-inferyard scheme to be rejected")
	}

	// Cross-origin request to /deeplink must be rejected with 403.
	epURL := strings.Replace(srv.Endpoint().URL, MCPHTTPPath, DeepLinkHTTPPath, 1)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, epURL, strings.NewReader(`{"url":"inferyard://launch?artifact_id=a"}`))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+srv.Endpoint().Token)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin deeplink POST, got %d", resp.StatusCode)
	}
}
