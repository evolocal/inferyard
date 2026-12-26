package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/clientconnect"
	"inferyard/internal/platforms"
	"inferyard/internal/proxy"
)

func newMockChatOnlyServer(t *testing.T, modelID string) *httptest.Server {
	return newMockChatOnlyServerWithContext(t, modelID, 0)
}

func newMockChatOnlyServerWithContext(t *testing.T, modelID string, contextLength int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			item := map[string]any{"id": modelID}
			if contextLength > 0 {
				item["context_length"] = contextLength
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data":   []map[string]any{item},
			})
		case "/v1/responses":
			http.NotFound(w, r)
		case "/v1/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chatcmpl-test",
				"object":  "chat.completion",
				"created": 1700000000,
				"model":   modelID,
				"choices": []map[string]any{{
					"index":         0,
					"finish_reason": "stop",
					"message":       map[string]any{"role": "assistant", "content": "bridged-ok"},
				}},
				"usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLaunchStandaloneDiscoveryAndEphemeralResponsesBridge(t *testing.T) {
	setTempHome(t)
	binDir := t.TempDir()
	stageFakeClientBinary(t, binDir, "codex")
	stageFakeClientBinary(t, binDir, "dima")
	t.Setenv("PATH", binDir)

	upstream := newMockChatOnlyServer(t, "qwen3-8b")
	healthOK := "2xx"
	loaded := true
	discoverStandalone := func(context.Context) (*platforms.ServiceDiscoveryExecution, error) {
		return &platforms.ServiceDiscoveryExecution{
			ExitCode:     0,
			Status:       "discovered",
			Completeness: "complete",
			Result: &platforms.ServiceDiscovery{
				Status: "discovered",
				Services: []platforms.DiscoveredService{{
					PID:               12345,
					ProcessName:       "llama-server",
					ProcessStartTicks: 99,
					Endpoints: []platforms.DiscoveredEndpoint{{
						URL:    upstream.URL,
						Health: &healthOK,
						Loaded: &loaded,
						Models: []string{"qwen3-8b"},
					}},
				}},
			},
		}, nil
	}
	noStudioProbe := func(context.Context, string) (clientconnect.GatewayInfo, error) {
		return clientconnect.GatewayInfo{}, errors.New("studio gateway offline")
	}

	var proxyBaseURL string
	var outBuf, errBuf bytes.Buffer
	code := runLaunchWithDeps(context.Background(), []string{"codex", "--yes"}, launchDeps{
		stdout:           &outBuf,
		stderr:           &errBuf,
		probeGateway:     noStudioProbe,
		discoverServices: discoverStandalone,
		execClient: func(ctx context.Context, plan clientconnect.LaunchPlan, _ []string, _ io.Reader, _, _ io.Writer) (int, error) {
			proxyBaseURL = plan.GatewayURL
			want(t, proxyBaseURL != "" && proxyBaseURL != upstream.URL+"/v1", "expected ephemeral proxy URL, got %q", proxyBaseURL)
			token := plan.Env["INFERYARD_API_KEY"]
			want(t, token != "" && token != "not-needed", "expected ephemeral proxy auth token in INFERYARD_API_KEY, got %q", token)

			req, err := http.NewRequestWithContext(ctx, http.MethodPost, proxyBaseURL+"/responses",
				strings.NewReader(`{"model":"qwen3-8b","input":"hello","stream":false}`))
			noErr(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)

			resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
			noErr(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			noErr(t, err)
			want(t, resp.StatusCode == http.StatusOK && strings.Contains(string(body), "bridged-ok"),
				"bridged /v1/responses failed: status=%d body=%s", resp.StatusCode, string(body))
			return exitOK, nil
		},
	})
	want(t, code == exitOK, "standalone bridged launch failed: code=%d err=%s", code, errBuf.String())

	healthURL := strings.TrimSuffix(proxyBaseURL, "/v1") + "/health"
	if resp, err := (&http.Client{Timeout: 500 * time.Millisecond}).Get(healthURL); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected ephemeral proxy at %s to be closed after child exit", healthURL)
	}

	outBuf.Reset()
	errBuf.Reset()
	code = runLaunchWithDeps(context.Background(), []string{"codex", "--config", "--json"}, launchDeps{
		stdout:           &outBuf,
		stderr:           &errBuf,
		probeGateway:     noStudioProbe,
		discoverServices: discoverStandalone,
		startProxy: func(context.Context, proxy.Config) (*proxy.Server, error) {
			t.Fatal("startProxy must not be called for --config")
			return nil, nil
		},
	})
	want(t, code == exitOK, "--config standalone failed: code=%d err=%s", code, errBuf.String())
	env := decodeJSONEnv(t, outBuf.String())
	det := env["details"].(M)
	want(t, det["gateway_url"] == upstream.URL+"/v1" && det["gateway_source"] == "discovered" && det["model"] == "qwen3-8b",
		"--config standalone details unexpected: %+v", det)

	outBuf.Reset()
	errBuf.Reset()
	var dimaPlan clientconnect.LaunchPlan
	code = runLaunchWithDeps(context.Background(), []string{"dima", "--yes"}, launchDeps{
		stdout:           &outBuf,
		stderr:           &errBuf,
		probeGateway:     noStudioProbe,
		discoverServices: discoverStandalone,
		startProxy: func(context.Context, proxy.Config) (*proxy.Server, error) {
			t.Fatal("startProxy must not be called for chat_completions client")
			return nil, nil
		},
		execClient: func(_ context.Context, plan clientconnect.LaunchPlan, _ []string, _ io.Reader, _, _ io.Writer) (int, error) {
			dimaPlan = plan
			return exitOK, nil
		},
	})
	want(t, code == exitOK && dimaPlan.GatewayURL == upstream.URL+"/v1" && dimaPlan.Model == "qwen3-8b",
		"dima standalone launch unexpected: code=%d plan=%+v err=%s", code, dimaPlan, errBuf.String())
}

func TestDefaultExecClientPropagatesExitCodeAndSignalInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh exit/signal check skipped on Windows")
	}
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found on PATH")
	}

	var outBuf, errBuf bytes.Buffer
	code, runErr := defaultExecClient(context.Background(), clientconnect.LaunchPlan{
		Binary: shPath,
		Args:   []string{"-c", "printf '%s' \"$TEST_LAUNCH_ENV\"; exit 17"},
	}, mergeLaunchEnv(nil, nil, map[string]string{"TEST_LAUNCH_ENV": "ok-env"}, runtime.GOOS), strings.NewReader(""), &outBuf, &errBuf)
	want(t, runErr == nil && code == 17 && outBuf.String() == "ok-env",
		"non-zero child exit: code=%d err=%v out=%q", code, runErr, outBuf.String())

	code, runErr = defaultExecClient(context.Background(), clientconnect.LaunchPlan{
		Binary: shPath,
		Args:   []string{"-c", "kill -INT $$"},
	}, nil, strings.NewReader(""), &outBuf, &errBuf)
	want(t, runErr == nil && code == exitInterrupted, "signaled child: code=%d err=%v", code, runErr)
}

func TestLaunchEphemeralBridgePreservesPersistentCodexConfig(t *testing.T) {
	home := setTempHome(t)
	binDir := t.TempDir()
	stageFakeClientBinary(t, binDir, "codex")
	t.Setenv("PATH", binDir)

	studioGW := newMockStudioGateway(t, []string{"qwen3-8b"}, "current")
	want(t, runLaunchWithDeps(context.Background(), []string{"codex", "--config", "--gateway", studioGW.URL}, launchDeps{stdout: io.Discard, stderr: io.Discard}) == exitOK, "seed persistent codex config")
	cfgPath := filepath.Join(home, ".codex", "config.toml")
	before, err := os.ReadFile(cfgPath)
	noErr(t, err)

	upstream := newMockChatOnlyServer(t, "qwen3-8b")
	var gotPlan clientconnect.LaunchPlan
	code := runLaunchWithDeps(context.Background(), []string{"codex", "--yes"}, launchDeps{
		stdout: io.Discard, stderr: io.Discard,
		probeGateway: func(context.Context, string) (clientconnect.GatewayInfo, error) {
			return clientconnect.GatewayInfo{}, errors.New("offline")
		},
		discoverServices: func(context.Context) (*platforms.ServiceDiscoveryExecution, error) {
			return &platforms.ServiceDiscoveryExecution{
				Status: "discovered", Completeness: "complete",
				Result: &platforms.ServiceDiscovery{
					Status: "discovered",
					Services: []platforms.DiscoveredService{{
						PID: 12345, ProcessName: "llama-server", ProcessStartTicks: 99,
						Endpoints: []platforms.DiscoveredEndpoint{{URL: upstream.URL, Models: []string{"qwen3-8b"}}},
					}},
				},
			}, nil
		},
		execClient: func(_ context.Context, plan clientconnect.LaunchPlan, _ []string, _ io.Reader, _, _ io.Writer) (int, error) {
			gotPlan = plan
			return exitOK, nil
		},
	})
	want(t, code == exitOK && strings.Contains(strings.Join(gotPlan.Args, " "), "model_providers.inferyard.base_url="), "ephemeral codex args missing override: code=%d args=%v", code, gotPlan.Args)
	after, err := os.ReadFile(cfgPath)
	noErr(t, err)
	want(t, string(after) == string(before), "ephemeral bridge overwrote persistent codex config:\nbefore:\n%s\nafter:\n%s", before, after)
}

func TestLaunchExplicitStandaloneCodexBridgeAndDimaEnvIsolation(t *testing.T) {
	home := setTempHome(t)
	binDir := t.TempDir()
	stageFakeClientBinary(t, binDir, "codex")
	stageFakeClientBinary(t, binDir, "dima")
	t.Setenv("PATH", binDir)

	upstream := newMockChatOnlyServerWithContext(t, "qwen4-35b", 65536)

	var codexPlan clientconnect.LaunchPlan
	var errBuf bytes.Buffer
	code := runLaunchWithDeps(context.Background(), []string{"codex", "--yes", "--gateway", upstream.URL}, launchDeps{
		stdout:           io.Discard,
		stderr:           &errBuf,
		discoverServices: offlineDiscoverStub,
		execClient: func(ctx context.Context, plan clientconnect.LaunchPlan, _ []string, _ io.Reader, _, _ io.Writer) (int, error) {
			codexPlan = plan
			want(t, plan.GatewayURL != upstream.URL+"/v1", "expected bridge proxy for explicit standalone server, got %q", plan.GatewayURL)
			want(t, slices.Contains(plan.Args, "model_context_window=65536") && slices.Contains(plan.Args, "model_auto_compact_token_limit=58982"),
				"codex context args unexpected: %v", plan.Args)
			want(t, slices.Contains(plan.Args, `web_search="disabled"`) && slices.Contains(plan.Args, `features.apps=false`),
				"codex safety args missing: %v", plan.Args)
			want(t, strings.Count(strings.Join(plan.Args, " "), "model_providers.inferyard.base_url=") == 1,
				"duplicate codex provider args: %v", plan.Args)
			return exitOK, nil
		},
	})
	want(t, code == exitOK, "explicit standalone codex launch failed: code=%d err=%s", code, errBuf.String())
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("explicit standalone bridge should not mutate ~/.codex/config.toml, err=%v", err)
	}
	want(t, codexPlan.Env["INFERYARD_API_KEY"] != "" && codexPlan.Env["INFERYARD_API_KEY"] != "not-needed", "expected proxy auth token, got %q", codexPlan.Env["INFERYARD_API_KEY"])

	var dimaPlan clientconnect.LaunchPlan
	var dimaEnv []string
	errBuf.Reset()
	code = runLaunchWithDeps(context.Background(), []string{"dima", "--yes"}, launchDeps{
		stdout: io.Discard,
		stderr: &errBuf,
		environ: func() []string {
			return []string{"PATH=" + binDir, "DIM_API_KEY=old-key", "DIM_AUTH_TOKEN=old-tok", "KEEP=yes"}
		},
		probeGateway: func(context.Context, string) (clientconnect.GatewayInfo, error) {
			return clientconnect.GatewayInfo{}, errors.New("studio offline")
		},
		discoverServices: func(context.Context) (*platforms.ServiceDiscoveryExecution, error) {
			return &platforms.ServiceDiscoveryExecution{
				Status: "discovered", Completeness: "complete",
				Result: &platforms.ServiceDiscovery{
					Status: "discovered",
					Services: []platforms.DiscoveredService{{
						PID: 99, ProcessName: "splash", ProcessStartTicks: 1,
						Endpoints: []platforms.DiscoveredEndpoint{{URL: upstream.URL, Models: []string{"qwen4-35b"}}},
					}},
				},
			}, nil
		},
		execClient: func(_ context.Context, plan clientconnect.LaunchPlan, env []string, _ io.Reader, _, _ io.Writer) (int, error) {
			dimaPlan = plan
			dimaEnv = env
			return exitOK, nil
		},
	})
	want(t, code == exitOK, "dima discovered launch failed: code=%d err=%s", code, errBuf.String())
	want(t, len(dimaPlan.Args) == 0 && dimaPlan.Env["DIM_MAX_CONTEXT_TOKENS"] == "65536" && dimaPlan.Env["DIM_MAX_OUTPUT_TOKENS"] == "16384",
		"dima plan unexpected: %+v", dimaPlan)
	want(t, slices.Contains(dimaEnv, "KEEP=yes") && !slices.Contains(dimaEnv, "DIM_API_KEY=old-key") && !slices.Contains(dimaEnv, "DIM_AUTH_TOKEN=old-tok"),
		"dima env did not strip conflicting DIM_* vars: %v", dimaEnv)

	var outBuf bytes.Buffer
	errBuf.Reset()
	code = runLaunchWithDeps(context.Background(), []string{"dima", "--config", "--json", "--gateway", upstream.URL}, launchDeps{
		stdout:           &outBuf,
		stderr:           &errBuf,
		discoverServices: offlineDiscoverStub,
	})
	env := decodeJSONEnv(t, outBuf.String())
	det := env["details"].(M)
	want(t, code == exitBlocked && det["reason"] == "config_unsupported" && det["launch_command"] == "inferyard launch dima --model qwen4-35b",
		"dima --config unexpected: code=%d env=%+v", code, env)

	studioGW := newMockStudioGateway(t, []string{"qwen3-8b"}, "current")
	errBuf.Reset()
	code = runLaunchWithDeps(context.Background(), []string{"codex", "--yes", "--gateway", studioGW.URL}, launchDeps{
		stdout:           io.Discard,
		stderr:           &errBuf,
		discoverServices: offlineDiscoverStub,
		startProxy: func(context.Context, proxy.Config) (*proxy.Server, error) {
			t.Fatal("startProxy must not be called for explicit InferYard LocalGateway")
			return nil, nil
		},
		execClient: func(_ context.Context, plan clientconnect.LaunchPlan, _ []string, _ io.Reader, _, _ io.Writer) (int, error) {
			want(t, plan.GatewayURL == studioGW.URL+"/v1", "expected direct Studio gateway URL, got %q", plan.GatewayURL)
			return exitOK, nil
		},
	})
	want(t, code == exitOK, "explicit Studio gateway codex launch failed: code=%d err=%s", code, errBuf.String())

	dimRespSpec := &clientconnect.ClientSpec{
		SchemaVersion: clientconnect.ClientSpecSchemaVersion,
		ID:            "dima-proxy",
		DisplayName:   "Dima Proxy",
		WireAPI:       clientconnect.WireAPIResponses,
		Detect:        clientconnect.ClientDetectSpec{Binary: "dima"},
		Launch: &clientconnect.ClientLaunchSpec{
			Interactive: true,
			UnsetEnv:    []string{"DIM_API_KEY", "DIM_AUTH_TOKEN"},
			Env:         map[string]string{"DIM_BASE_URL": "{{gateway_base_url}}", "DIM_MODEL": "{{current_model}}"},
		},
	}
	dimRespConn, err := clientconnect.NewDeclarativeConnector(dimRespSpec, true)
	noErr(t, err)
	var proxyDimEnv []string
	var proxyDimPlan clientconnect.LaunchPlan
	errBuf.Reset()
	code = runLaunchWithDeps(context.Background(), []string{"dima-proxy", "--yes", "--gateway", upstream.URL}, launchDeps{
		stdout:           io.Discard,
		stderr:           &errBuf,
		environ:          func() []string { return []string{"PATH=" + binDir, "DIM_API_KEY=stale", "DIM_AUTH_TOKEN=must-clear"} },
		discoverServices: offlineDiscoverStub,
		lookupConnector: func(id string) (clientconnect.Connector, bool) {
			if id == "dima-proxy" {
				return dimRespConn, true
			}
			return nil, false
		},
		execClient: func(_ context.Context, plan clientconnect.LaunchPlan, env []string, _ io.Reader, _, _ io.Writer) (int, error) {
			proxyDimPlan = plan
			proxyDimEnv = env
			return exitOK, nil
		},
	})
	want(t, code == exitOK, "dima proxy token test failed: code=%d err=%s", code, errBuf.String())
	tok := proxyDimPlan.Env["DIM_API_KEY"]
	want(t, tok != "" && tok == proxyDimPlan.Env["INFERYARD_API_KEY"] &&
		slices.Contains(proxyDimEnv, "DIM_API_KEY="+tok) &&
		!slices.Contains(proxyDimEnv, "DIM_API_KEY=stale") &&
		!slices.Contains(proxyDimEnv, "DIM_AUTH_TOKEN=must-clear"),
		"dima proxy token env unexpected: plan=%+v env=%v", proxyDimPlan.Env, proxyDimEnv)
}
