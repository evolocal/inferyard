package clientconnect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/dimahome"
	"inferyard/internal/proxy"
)

const (
	liveMockModel = "inferyard-live-model"
	liveMockReply = "INFERYARD_LIVE_OK"
)

type liveGatewayRequest struct {
	Method        string
	Path          string
	Authorization string
	APIKey        string
	Model         string
	Stream        bool
}

type liveGateway struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []liveGatewayRequest
}

func newLiveGateway(t *testing.T, modelID string) *liveGateway {
	t.Helper()
	g := &liveGateway{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		rec := liveGatewayRequest{
			Method:        r.Method,
			Path:          r.URL.Path,
			Authorization: r.Header.Get("Authorization"),
			APIKey:        r.Header.Get("X-Api-Key"),
		}
		rec.Model, _ = body["model"].(string)
		rec.Stream, _ = body["stream"].(bool)
		g.mu.Lock()
		g.requests = append(g.requests, rec)
		g.mu.Unlock()
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data":   []map[string]any{{"id": modelID, "context_length": 65536}},
			})
		case "/v1/chat/completions":
			if rec.Stream {
				writeLiveChatStream(w, modelID)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chatcmpl-live",
				"object":  "chat.completion",
				"created": 1700000000,
				"model":   modelID,
				"choices": []map[string]any{{
					"index":         0,
					"finish_reason": "stop",
					"message":       map[string]any{"role": "assistant", "content": liveMockReply},
				}},
				"usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8},
			})
		default:
			http.NotFound(w, r)
		}
	})
	g.srv = httptest.NewServer(handler)
	t.Cleanup(g.srv.Close)
	return g
}

func writeLiveChatStream(w http.ResponseWriter, modelID string) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	chunks := []map[string]any{
		{
			"id": "chatcmpl-live", "object": "chat.completion.chunk", "created": 1700000000, "model": modelID,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": liveMockReply}, "finish_reason": nil}},
		},
		{
			"id": "chatcmpl-live", "object": "chat.completion.chunk", "created": 1700000000, "model": modelID,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		},
		{
			"id": "chatcmpl-live", "object": "chat.completion.chunk", "created": 1700000000, "model": modelID,
			"choices": []map[string]any{},
			"usage":   map[string]any{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8},
		},
	}
	for _, chunk := range chunks {
		data, _ := json.Marshal(chunk)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		if flusher != nil {
			flusher.Flush()
		}
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func (g *liveGateway) snapshot() []liveGatewayRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

func (g *liveGateway) baseURL() string {
	return g.srv.URL + "/v1"
}

func (g *liveGateway) gatewayInfo(modelID string) GatewayInfo {
	return GatewayInfo{
		BaseURL:       g.baseURL(),
		Running:       true,
		CurrentModel:  modelID,
		ContextWindow: 65536,
		Routes:        []GatewayRoute{{ModelID: modelID, UpstreamModel: modelID, ContextWindow: 65536, IsCurrent: true}},
	}
}

func liveIsolatedHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	env := map[string]string{
		"HOME":                home,
		"USERPROFILE":         home,
		"APPDATA":             filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA":        filepath.Join(home, "AppData", "Local"),
		"XDG_CONFIG_HOME":     filepath.Join(home, ".config"),
		"XDG_CACHE_HOME":      filepath.Join(home, ".cache"),
		"XDG_DATA_HOME":       filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME":      filepath.Join(home, ".local", "state"),
		"CODEX_HOME":          filepath.Join(home, ".codex"),
		"PI_CODING_AGENT_DIR": filepath.Join(home, ".pi", "agent"),
		"DSH_HOME":            filepath.Join(home, ".dsh"),
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	return home
}

func liveWorkDir(t *testing.T, home string) string {
	t.Helper()
	dir := filepath.Join(home, "work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir work dir: %v", err)
	}
	return dir
}

func requireLiveClient(t *testing.T, name string) {
	t.Helper()
	if testing.Short() {
		t.Skipf("skipping live %s contract test in -short mode", name)
	}
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s not found on PATH: %v", name, err)
	}
}

func runLiveClient(t *testing.T, bin string, args []string, plan LaunchPlan, extraEnv map[string]string, dir string) (string, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	overrides := maps.Clone(plan.Env)
	if overrides == nil {
		overrides = map[string]string{}
	}
	maps.Copy(overrides, extraEnv)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = mergeProcessEnv(os.Environ(), plan.UnsetEnv, overrides, runtime.GOOS)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%s timed out: %v\nstdout:\n%s\nstderr:\n%s", bin, ctx.Err(), stdout.String(), stderr.String())
	}
	if err == nil {
		return stdout.String(), stderr.String(), 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.String(), stderr.String(), exitErr.ExitCode()
	}
	t.Fatalf("run %s: %v", bin, err)
	return "", "", -1
}

func liveConnector(t *testing.T, id string) Connector {
	t.Helper()
	conn, ok := Lookup(id)
	if !ok {
		t.Fatalf("builtin connector %q missing", id)
	}
	return conn
}

func liveChatRequest(t *testing.T, gw *liveGateway) liveGatewayRequest {
	t.Helper()
	for _, req := range gw.snapshot() {
		if req.Method == http.MethodPost && req.Path == "/v1/chat/completions" {
			return req
		}
	}
	t.Fatalf("gateway received no /v1/chat/completions request: %+v", gw.snapshot())
	return liveGatewayRequest{}
}

func liveAssertReply(t *testing.T, label, stdout, stderr string, code int) {
	t.Helper()
	if code != 0 {
		t.Fatalf("%s exit code = %d, want 0\nstdout:\n%s\nstderr:\n%s", label, code, stdout, stderr)
	}
	if !strings.Contains(stdout+stderr, liveMockReply) {
		t.Fatalf("%s output missing %q\nstdout:\n%s\nstderr:\n%s", label, liveMockReply, stdout, stderr)
	}
}

func TestLiveClientsAgainstLocalGateway(t *testing.T) {
	ctx := context.Background()
	t.Run("dima", func(t *testing.T) {
		requireLiveClient(t, "dima")
		home := liveIsolatedHome(t)
		dimaHome, err := dimahome.Open("iy-dim-")
		if err != nil {
			t.Fatalf("open isolated dima home: %v", err)
		}
		dimaBin := "dima"
		t.Cleanup(func() {
			if closeErr := dimaHome.Close(dimaBin, nil); closeErr != nil {
				t.Errorf("close isolated dima home: %v", closeErr)
			}
			if orphans, orphanErr := dimahome.FindDeletedHomeOrphans(); orphanErr == nil && len(orphans) > 0 {
				t.Errorf("detected deleted-home orphan dima daemons: %+v", orphans)
			}
		})
		t.Setenv(dimahome.EnvKey, dimaHome.EnvValue())
		t.Setenv("DIM_API_KEY", "stale-key")
		t.Setenv("DIM_AUTH_TOKEN", "stale-token")
		gw := newLiveGateway(t, liveMockModel)
		conn := liveConnector(t, "dima")
		plan, err := PrepareLaunch(ctx, conn, gw.gatewayInfo(liveMockModel), LaunchOptions{Model: liveMockModel})
		if err != nil {
			t.Fatalf("PrepareLaunch(dima): %v", err)
		}
		dimaBin = plan.Binary
		stdout, stderr, code := runLiveClient(t, plan.Binary, []string{"exec", "-p", "Reply with the marker."}, plan, nil, liveWorkDir(t, home))
		liveAssertReply(t, "dima", stdout, stderr, code)
		req := liveChatRequest(t, gw)
		if req.Model != liveMockModel {
			t.Fatalf("dima gateway request model = %q, want %q", req.Model, liveMockModel)
		}
		if req.Authorization != "" || req.APIKey != "" {
			t.Fatalf("dima must not send stale credentials: auth=%q api_key=%q", req.Authorization, req.APIKey)
		}
	})

	t.Run("codex", func(t *testing.T) {
		requireLiveClient(t, "codex")
		home := liveIsolatedHome(t)
		workDir := liveWorkDir(t, home)
		upstream := newLiveGateway(t, liveMockModel)
		proxySrv, err := proxy.Start(ctx, proxy.Config{UpstreamBaseURL: upstream.srv.URL})
		if err != nil {
			t.Fatalf("start Responses bridge proxy: %v", err)
		}
		t.Cleanup(func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = proxySrv.Close(closeCtx)
		})
		gw := GatewayInfo{
			BaseURL:       proxySrv.BaseURL(),
			Running:       true,
			CurrentModel:  liveMockModel,
			ContextWindow: 65536,
			Routes:        []GatewayRoute{{ModelID: liveMockModel, UpstreamModel: liveMockModel, ContextWindow: 65536, IsCurrent: true}},
		}
		conn := liveConnector(t, "codex")
		plan, err := PrepareLaunch(ctx, conn, gw, LaunchOptions{Model: liveMockModel})
		if err != nil {
			t.Fatalf("PrepareLaunch(codex): %v", err)
		}
		authEnv := map[string]string{"INFERYARD_API_KEY": proxySrv.AuthToken()}

		if _, err := conn.Apply(ctx, gw); err != nil {
			t.Fatalf("Apply(codex): %v", err)
		}
		cfgOnlyArgs := []string{
			"exec", "--skip-git-repo-check", "--ephemeral",
			"-c", `model_provider="inferyard"`,
			"-c", `model="` + liveMockModel + `"`,
			"-c", `web_search="disabled"`,
			"-c", `features.apps=false`,
			"Reply with the marker.",
		}
		stdout, stderr, code := runLiveClient(t, plan.Binary, cfgOnlyArgs, LaunchPlan{}, authEnv, workDir)
		liveAssertReply(t, "codex(config.toml)", stdout, stderr, code)

		if _, err := Restore(ctx, conn, gw); err != nil {
			t.Fatalf("Restore(codex): %v", err)
		}
		launchArgs := append([]string{"exec", "--skip-git-repo-check", "--ephemeral"}, plan.Args...)
		launchArgs = append(launchArgs, "Reply with the marker.")
		stdout, stderr, code = runLiveClient(t, plan.Binary, launchArgs, plan, authEnv, workDir)
		liveAssertReply(t, "codex(launch args)", stdout, stderr, code)

		if modes := proxySrv.ProtocolModes(); !slices.Contains(modes, proxy.ProtocolModeResponsesToChatBridge) {
			t.Fatalf("proxy protocol modes = %v, want ResponsesToChatBridge", modes)
		}
		turns := proxySrv.Turns()
		if len(turns) < 2 || turns[0].HTTPStatus != http.StatusOK || turns[1].HTTPStatus != http.StatusOK {
			t.Fatalf("expected >=2 bridged turns with HTTP 200, got: %+v", turns)
		}
		req := liveChatRequest(t, upstream)
		if req.Model != liveMockModel || !req.Stream {
			t.Fatalf("codex bridged upstream request unexpected: %+v", req)
		}
	})

	t.Run("pi", func(t *testing.T) {
		requireLiveClient(t, "pi")
		home := liveIsolatedHome(t)
		gw := newLiveGateway(t, liveMockModel)
		gwInfo := gw.gatewayInfo(liveMockModel)
		conn := liveConnector(t, "pi")
		if _, err := conn.Apply(ctx, gwInfo); err != nil {
			t.Fatalf("Apply(pi): %v", err)
		}
		plan, err := PrepareLaunch(ctx, conn, gwInfo, LaunchOptions{
			Model:     liveMockModel,
			ExtraArgs: []string{"-p", "Reply with the marker.", "--no-session", "--no-tools", "--no-extensions", "--no-skills", "--no-context-files"},
		})
		if err != nil {
			t.Fatalf("PrepareLaunch(pi): %v", err)
		}
		stdout, stderr, code := runLiveClient(t, plan.Binary, plan.Args, plan, map[string]string{"PI_OFFLINE": "1"}, liveWorkDir(t, home))
		liveAssertReply(t, "pi", stdout, stderr, code)
		req := liveChatRequest(t, gw)
		if req.Model != liveMockModel || req.Authorization != "Bearer not-needed" {
			t.Fatalf("pi gateway request unexpected: %+v", req)
		}
	})

	t.Run("dsh", func(t *testing.T) {
		requireLiveClient(t, "dsh")
		home := liveIsolatedHome(t)
		gw := newLiveGateway(t, liveMockModel)
		gwInfo := gw.gatewayInfo(liveMockModel)
		conn := liveConnector(t, "dsh")
		if _, err := conn.Apply(ctx, gwInfo); err != nil {
			t.Fatalf("Apply(dsh): %v", err)
		}
		plan, err := PrepareLaunch(ctx, conn, gwInfo, LaunchOptions{Model: liveMockModel})
		if err != nil {
			t.Fatalf("PrepareLaunch(dsh): %v", err)
		}
		overlayPath := filepath.Join(home, "dsh-model-overlay.yml")
		overlay := fmt.Sprintf("- id: agent-default-model\n  config:\n    provider: inferyard\n    model: %s\n", liveMockModel)
		if err := os.WriteFile(overlayPath, []byte(overlay), 0o600); err != nil {
			t.Fatalf("write dsh overlay: %v", err)
		}
		args := []string{"--profile", "headless", "--patch", overlayPath, "Reply with the marker."}
		stdout, stderr, code := runLiveClient(t, plan.Binary, args, plan, nil, liveWorkDir(t, home))
		liveAssertReply(t, "dsh", stdout, stderr, code)
		req := liveChatRequest(t, gw)
		if req.Model != liveMockModel || req.Authorization != "Bearer not-needed" {
			t.Fatalf("dsh gateway request unexpected: %+v", req)
		}
	})
}
