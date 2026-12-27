package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
)

type cliRunResult struct {
	Code           int
	Stdout, Stderr string
}

type launchJSONResult struct {
	Command      string         `json:"command"`
	Status       string         `json:"status"`
	Completeness string         `json:"completeness"`
	Details      map[string]any `json:"details"`
}

type clientConnectFixture struct {
	Env         *Env
	Home        string
	BinDir      string
	ModelPath   string
	Svc         *core.Service
	Gateway     *core.LocalGateway
	GatewayInfo clientconnect.GatewayInfo
	ConfigPaths map[string]string
}

func buildFakeClientBinary(t *testing.T, binDir string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), exeName("fakeclient"))
	cmd := exec.Command("go", "build", "-o", out, "./studio/tests/e2e/fakeclient")
	cmd.Dir = repoRoot(t)
	cmd.Env = withEnv(os.Environ(), "CGO_ENABLED", "0")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build fake client: %v\n%s", err, string(raw))
	}
	for _, name := range []string{"dima", "codex", "pi", "dsh"} {
		copyExecutableFile(t, out, filepath.Join(binDir, exeName(name)))
	}
}

func setClientConnectEnv(t *testing.T, home, binDir string) {
	t.Helper()
	pathVal := binDir
	if existing := os.Getenv("PATH"); existing != "" {
		pathVal = binDir + string(os.PathListSeparator) + existing
	}
	for k, v := range map[string]string{
		"HOME":                home,
		"USERPROFILE":         home,
		"APPDATA":             filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA":        filepath.Join(home, "AppData", "Local"),
		"PATH":                pathVal,
		"CODEX_HOME":          "",
		"PI_CODING_AGENT_DIR": "",
		"DSH_HOME":            "",
	} {
		t.Setenv(k, v)
	}
}

func newClientConnectFixture(t *testing.T, cliPath, home, binDir string) *clientConnectFixture {
	t.Helper()
	env := NewEnv(t, cliPath)
	assets := writeFakeAssets(t)
	placeFakeModel(t, env.Models, assets.Model)
	if runtime.GOOS == "windows" {
		setupWindowsCommunityFake(t, env.Workspace)
	} else {
		stageFakeEngineBinary(t, filepath.Join(env.Workspace, "engines", "fake-llama", "llama-server"), "standalone")
	}
	svc := newTestService(t, env, 30*time.Second, false)
	updateSettings(t, svc, map[string]any{"workspace_root": env.Workspace})
	_ = svc.RefreshAssets()
	modelName, engineName := discoverFakeAssets(t, svc, func(m core.ModelAsset) bool { return strings.HasSuffix(m.Name, ".gguf") })
	_, apiErr := svc.StartStandalone(context.Background(), core.StandaloneStartRequest{Model: modelName, Engine: engineName, ContextSize: 4096})
	mustAPI(t, apiErr, "StartStandalone")
	waitEngineState(t, svc, "running", 30*time.Second)
	gw, err := core.StartLocalGateway(svc, core.LocalGatewayOptions{})
	mustOK(t, err, "StartLocalGateway")
	t.Cleanup(func() { _ = gw.Close(context.Background()) })
	gwInfo := svc.ClientGatewayInfo()
	require(t, gwInfo.Running && gwInfo.BaseURL == gw.BaseURL() && len(gwInfo.Routes) > 0, "ClientGatewayInfo unexpected: %+v (gateway %s)", gwInfo, gw.BaseURL())
	require(t, gwInfo.ContextWindow == 4096, "gateway context window = %d, want 4096", gwInfo.ContextWindow)
	return &clientConnectFixture{
		Env: env, Home: home, BinDir: binDir, ModelPath: assets.Model, Svc: svc, Gateway: gw, GatewayInfo: gwInfo,
		ConfigPaths: map[string]string{
			"codex": filepath.Join(home, ".codex", "config.toml"),
			"pi":    filepath.Join(home, ".pi", "agent", "models.json"),
			"dsh":   filepath.Join(home, ".dsh", "cordis.patch.yml"),
		},
	}
}

func runE2ECLI(t *testing.T, env *Env, ctx context.Context, args ...string) cliRunResult {
	t.Helper()
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := env.CommandContext(runCtx, env.CLIPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if runCtx.Err() != nil {
		t.Fatalf("inferyard %v timed out: %v\nstdout:\n%s\nstderr:\n%s", args, runCtx.Err(), stdout.String(), stderr.String())
	}
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("inferyard %v failed to start: %v", args, err)
		}
	}
	return cliRunResult{Code: code, Stdout: stdout.String(), Stderr: stderr.String()}
}

func decodeLaunchJSON(t *testing.T, raw string) launchJSONResult {
	t.Helper()
	var out launchJSONResult
	require(t, json.Unmarshal([]byte(strings.TrimSpace(raw)), &out) == nil, "invalid launch JSON: %s", raw)
	return out
}

func cliGatewayArgs(t *testing.T, gw *core.LocalGateway) ([]string, bool) {
	t.Helper()
	probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if info, err := clientconnect.ProbeLocalGateway(probeCtx, ""); err == nil && info.Running && strings.TrimRight(info.BaseURL, "/") == gw.BaseURL() {
		return nil, true
	}
	t.Logf("auto-probe cannot select %s (another gateway occupies an earlier scan port); using explicit --gateway", gw.BaseURL())
	return []string{"--gateway", gw.BaseURL()}, false
}

func clientStatusMap(details map[string]any) map[string]map[string]any {
	raw, _ := details["clients"].([]any)
	out := make(map[string]map[string]any, len(raw))
	for _, item := range raw {
		entry, _ := item.(map[string]any)
		if id, _ := entry["client_id"].(string); id != "" {
			out[id] = entry
		}
	}
	return out
}

func TestClientConnectE2E(t *testing.T) {
	cliPath := ResolveCLI(t)
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	mustOK(t, os.MkdirAll(binDir, 0o755), "mkdir bin dir")
	buildFakeClientBinary(t, binDir)
	setClientConnectEnv(t, home, binDir)
	ctx := context.Background()
	fx := newClientConnectFixture(t, cliPath, home, binDir)
	svc, gw, gwInfo := fx.Svc, fx.Gateway, fx.GatewayInfo
	routeModel := gwInfo.Routes[0].ModelID

	byID := map[string]clientconnect.ClientStatus{}
	for _, st := range svc.DetectClients(ctx) {
		byID[st.ClientID] = st
	}
	for _, id := range []string{"dima", "codex", "pi", "dsh"} {
		st := byID[id]
		require(t, st.Installed && strings.Contains(st.Version, "1.0.0-e2e"), "%s detect unexpected: %+v", id, st)
	}
	require(t, byID["dima"].Phase == clientconnect.PhaseReady && byID["codex"].Phase == clientconnect.PhaseNeedsConnect, "initial phases unexpected: dima=%+v codex=%+v", byID["dima"], byID["codex"])

	_, apiErr := svc.ApplyClientConnect(ctx, "codex")
	mustAPI(t, apiErr, "ApplyClientConnect(codex)")
	st, apiErr := svc.DetectClient(ctx, "codex")
	mustAPI(t, apiErr, "DetectClient(codex)")
	require(t, st.Phase == clientconnect.PhaseReady && st.Configured, "codex detect after apply: %+v", st)
	rres, apiErr := svc.RestoreClientConnect(ctx, "codex")
	mustAPI(t, apiErr, "RestoreClientConnect(codex)")
	require(t, rres.Removed, "codex restore removed = false")

	gwArgs, autoProbe := cliGatewayArgs(t, gw)
	listRes := runE2ECLI(t, fx.Env, ctx, append([]string{"launch", "--list", "--json"}, gwArgs...)...)
	require(t, listRes.Code == 0, "launch --list failed: code=%d stderr=%s", listRes.Code, listRes.Stderr)
	listDoc := decodeLaunchJSON(t, listRes.Stdout)
	gwDetail, _ := listDoc.Details["gateway"].(map[string]any)
	require(t, listDoc.Command == "launch" && listDoc.Status == "listed" && gwDetail["running"] == true &&
		strings.TrimRight(fmt.Sprint(gwDetail["base_url"]), "/") == gw.BaseURL() &&
		gwDetail["current_model"] == "current" && int64(gwDetail["context_window"].(float64)) == 4096,
		"launch --list gateway unexpected: %+v", listDoc)
	wantSource := "explicit"
	if autoProbe {
		wantSource = "studio"
	}
	require(t, listDoc.Details["gateway_source"] == wantSource, "gateway_source = %v, want %s", listDoc.Details["gateway_source"], wantSource)
	routeFound := false
	for _, item := range gwDetail["routes"].([]any) {
		route, _ := item.(map[string]any)
		if route["model_id"] == routeModel && int64(route["context_window"].(float64)) == 4096 {
			routeFound = true
		}
	}
	require(t, routeFound, "list gateway routes missing %q with context 4096: %+v", routeModel, gwDetail["routes"])
	listedClients := clientStatusMap(listDoc.Details)
	require(t, listedClients["dima"]["phase"] == "ready" && listedClients["codex"]["phase"] == "needs_connect", "listed client phases unexpected: %+v", listedClients)

	cfgRes := runE2ECLI(t, fx.Env, ctx, append([]string{"launch", "codex", "--config", "--json"}, gwArgs...)...)
	require(t, cfgRes.Code == 0, "launch codex --config failed: code=%d stderr=%s", cfgRes.Code, cfgRes.Stderr)
	cfgDoc := decodeLaunchJSON(t, cfgRes.Stdout)
	require(t, cfgDoc.Status == "configured" && cfgDoc.Details["gateway_url"] == gw.BaseURL() && cfgDoc.Details["config_path"] == fx.ConfigPaths["codex"], "launch codex --config unexpected: %+v", cfgDoc)
	rstRes := runE2ECLI(t, fx.Env, ctx, "launch", "codex", "--restore", "--json")
	require(t, rstRes.Code == 0 && decodeLaunchJSON(t, rstRes.Stdout).Details["removed"] == true, "launch codex --restore failed: code=%d stdout=%s stderr=%s", rstRes.Code, rstRes.Stdout, rstRes.Stderr)

	for _, tc := range []struct {
		id       string
		wantAuth bool
	}{
		{"dima", false}, {"codex", true}, {"pi", true}, {"dsh", true},
	} {
		res := runE2ECLI(t, fx.Env, ctx, append([]string{"launch", tc.id, "--yes"}, gwArgs...)...)
		require(t, res.Code == 0, "launch %s --yes failed: code=%d stdout=%s stderr=%s", tc.id, res.Code, res.Stdout, res.Stderr)
		authMarker := "auth=true"
		if !tc.wantAuth {
			authMarker = "auth=false"
		}
		require(t, strings.Contains(res.Stdout, "fake-client="+tc.id) &&
			strings.Contains(res.Stdout, "base="+gw.BaseURL()) &&
			strings.Contains(res.Stdout, "model=current") &&
			strings.Contains(res.Stdout, "reply="+fakeAnswer) &&
			strings.Contains(res.Stdout, authMarker),
			"launch %s output unexpected:\n%s", tc.id, res.Stdout)
	}
	for _, id := range []string{"codex", "pi", "dsh"} {
		rres := runE2ECLI(t, fx.Env, ctx, "launch", id, "--restore", "--json")
		require(t, rres.Code == 0, "cleanup restore %s failed: code=%d stderr=%s", id, rres.Code, rres.Stderr)
	}

	mustOK(t, gw.Close(ctx), "close gateway")

	_, chatHandler := newFakeEngineHandler(fakeEngineSpec{modelPath: fx.ModelPath, alias: "chat-only-model", nCtx: 4096})
	var mu sync.Mutex
	var chatModels []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			raw, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			model, _ := body["model"].(string)
			mu.Lock()
			chatModels = append(chatModels, model)
			mu.Unlock()
		}
		chatHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	standalone := runE2ECLI(t, fx.Env, ctx, "launch", "codex", "--yes", "--gateway", upstream.URL)
	require(t, standalone.Code == 0, "standalone codex launch failed: code=%d stdout=%s stderr=%s", standalone.Code, standalone.Stdout, standalone.Stderr)
	require(t, strings.Contains(standalone.Stdout, "fake-client=codex") && strings.Contains(standalone.Stdout, "model=chat-only-model") && strings.Contains(standalone.Stdout, "auth=true") && strings.Contains(standalone.Stdout, "reply="+fakeAnswer), "standalone codex output unexpected:\n%s", standalone.Stdout)
	_, afterBase, hasBase := strings.Cut(standalone.Stdout, "base=")
	require(t, hasBase, "standalone codex output missing base=: %s", standalone.Stdout)
	proxyBase := strings.TrimSpace(strings.SplitN(afterBase, " ", 2)[0])
	require(t, proxyBase != "" && proxyBase != upstream.URL+"/v1", "standalone codex did not use temporary bridge proxy: %q", proxyBase)
	mu.Lock()
	gotModels := append([]string(nil), chatModels...)
	mu.Unlock()
	require(t, len(gotModels) > 0 && gotModels[0] == "chat-only-model", "chat-only upstream did not receive bridged chat request: %v", gotModels)
	healthURL := strings.TrimSuffix(proxyBase, "/v1") + "/health"
	require(t, poll(5*time.Second, 50*time.Millisecond, func() bool {
		resp, err := (&http.Client{Timeout: 500 * time.Millisecond}).Get(healthURL)
		if err != nil {
			return true
		}
		_ = resp.Body.Close()
		return false
	}), "ephemeral bridge proxy %s still alive after launch exit", healthURL)
	_, codexCfgErr := os.Stat(fx.ConfigPaths["codex"])
	require(t, os.IsNotExist(codexCfgErr), "standalone codex launch must not create %s: %v", fx.ConfigPaths["codex"], codexCfgErr)
}

func TestClientConnectAutoProbe(t *testing.T) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", clientconnect.DefaultGatewayPort))
	if err != nil {
		t.Skipf("default gateway port %d unavailable: %v", clientconnect.DefaultGatewayPort, err)
	}
	_ = ln.Close()
	cliPath := ResolveCLI(t)
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	mustOK(t, os.MkdirAll(binDir, 0o755), "mkdir bin dir")
	buildFakeClientBinary(t, binDir)
	setClientConnectEnv(t, home, binDir)
	fx := newClientConnectFixture(t, cliPath, home, binDir)
	require(t, fx.Gateway.Port() == clientconnect.DefaultGatewayPort, "gateway bound port %d, want %d", fx.Gateway.Port(), clientconnect.DefaultGatewayPort)
	res := runE2ECLI(t, fx.Env, context.Background(), "launch", "--list", "--json")
	require(t, res.Code == 0, "auto-probe launch --list failed: code=%d stderr=%s", res.Code, res.Stderr)
	doc := decodeLaunchJSON(t, res.Stdout)
	require(t, doc.Details["gateway_source"] == "studio", "gateway_source = %v, want studio", doc.Details["gateway_source"])
	gwDetail, _ := doc.Details["gateway"].(map[string]any)
	require(t, gwDetail["running"] == true && strings.TrimRight(fmt.Sprint(gwDetail["base_url"]), "/") == fx.Gateway.BaseURL() && gwDetail["current_model"] == "current" && int64(gwDetail["context_window"].(float64)) == 4096, "auto-probed gateway detail unexpected: %+v", gwDetail)
	launch := runE2ECLI(t, fx.Env, context.Background(), "launch", "dima", "--yes")
	require(t, launch.Code == 0 && strings.Contains(launch.Stdout, "reply="+fakeAnswer), "auto-probe dima launch failed: code=%d stdout=%s stderr=%s", launch.Code, launch.Stdout, launch.Stderr)
}
