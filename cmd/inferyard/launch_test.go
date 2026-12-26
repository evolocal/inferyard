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
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/clientconnect"
	"inferyard/internal/engine"
	"inferyard/internal/extensions"
	"inferyard/internal/platforms"
)

func newMockStudioGateway(t *testing.T, models []string, currentModel string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/health":
			payload := map[string]any{
				"status":        "ok",
				"running":       true,
				"base_url":      srv.URL + "/v1",
				"current_model": currentModel,
				"current_ready": len(models) > 0,
				"route_count":   len(models),
			}
			if len(models) > 0 {
				payload["current_target"] = map[string]any{
					"model_id":       models[0],
					"upstream_model": models[0],
					"is_current":     true,
				}
			}
			_ = json.NewEncoder(w).Encode(payload)
		case "/v1/models":
			data := make([]map[string]any, 0, len(models)+1)
			if currentModel == clientconnect.DefaultCurrentModel {
				data = append(data, map[string]any{"id": clientconnect.DefaultCurrentModel})
			}
			for _, id := range models {
				data = append(data, map[string]any{"id": id})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func stageFakeClientBinary(t *testing.T, binDir, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		p := filepath.Join(binDir, name+".bat")
		writeTestFile(t, p, []byte("@echo off\r\necho "+name+" 1.2.3\r\n"), 0o755)
		return p
	}
	p := filepath.Join(binDir, name)
	writeTestFile(t, p, []byte("#!/bin/sh\necho '"+name+" 1.2.3'\n"), 0o755)
	return p
}

func offlineDiscoverStub(context.Context) (*platforms.ServiceDiscoveryExecution, error) {
	return &platforms.ServiceDiscoveryExecution{
		ExitCode:     0,
		Status:       "discovered",
		Completeness: "complete",
		Result:       &platforms.ServiceDiscovery{Services: []platforms.DiscoveredService{}, Status: "discovered"},
	}, nil
}

func setTempHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func TestLaunchHelpDoesNotTouchExtensionsDiskOrNetwork(t *testing.T) {
	t.Cleanup(func() {
		extensions.ApplyToCore(nil)
		resetExtensionsLoadOnceForTest()
	})
	extensions.ApplyToCore(nil)
	resetExtensionsLoadOnceForTest()

	extDir := stageExampleExtensions(t)
	t.Setenv(extensions.EnvExtDir, extDir)

	code, rootHelp, _ := captureStdio(t, func() int { return run([]string{"--help"}) })
	want(t, code == exitOK && strings.Contains(rootHelp, "launch"), "root --help missing launch: code=%d out=%s", code, rootHelp)

	for _, arg := range []string{"--help", "-h"} {
		code, out, errOut := captureStdio(t, func() int { return run([]string{"launch", arg}) })
		want(t, code == exitOK && errOut == "", "launch %s: code=%d err=%q", arg, code, errOut)
		for _, sub := range []string{
			"inferyard launch", "inferyard launch codex", "--model", "--config", "--restore", "--list", "--yes", "--gateway", "--workdir", "--json",
		} {
			want(t, strings.Contains(out, sub), "launch %s missing %q in:\n%s", arg, sub, out)
		}
		want(t, !engine.Has("sglang"), "launch %s unexpectedly loaded external extensions", arg)
	}

	var outBuf, errBuf bytes.Buffer
	code = runLaunchWithDeps(context.Background(), []string{"codex", "--help"}, launchDeps{
		stdout: &outBuf,
		stderr: &errBuf,
		probeGateway: func(context.Context, string) (clientconnect.GatewayInfo, error) {
			t.Fatal("probeGateway must not be called on --help")
			return clientconnect.GatewayInfo{}, nil
		},
		discoverServices: func(context.Context) (*platforms.ServiceDiscoveryExecution, error) {
			t.Fatal("discoverServices must not be called on --help")
			return nil, nil
		},
	})
	want(t, code == exitOK && strings.Contains(outBuf.String(), "Usage:"), "codex --help: code=%d out=%s", code, outBuf.String())

	opts, showHelp, err := parseLaunchArgs([]string{"codex", "--", "--help", "-h"})
	want(t, err == nil && !showHelp && opts.Client == "codex" && slices.Equal(opts.ExtraArgs, []string{"--help", "-h"}),
		"parseLaunchArgs after --: opts=%+v showHelp=%v err=%v", opts, showHelp, err)
}

func TestLaunchListOfflineAndLiveGateway(t *testing.T) {
	setTempHome(t)
	binDir := t.TempDir()
	stageFakeClientBinary(t, binDir, "codex")
	t.Setenv("PATH", binDir)

	var outBuf, errBuf bytes.Buffer
	deps := launchDeps{
		stdout: &outBuf,
		stderr: &errBuf,
		probeGateway: func(context.Context, string) (clientconnect.GatewayInfo, error) {
			return clientconnect.GatewayInfo{}, errors.New("not running")
		},
		discoverServices: offlineDiscoverStub,
	}
	code := runLaunchWithDeps(context.Background(), []string{"--list"}, deps)
	want(t, code == exitOK && errBuf.Len() == 0, "offline --list: code=%d err=%q", code, errBuf.String())
	for _, token := range []string{"Gateway: offline", "ID", "NAME", "STATUS", "VERSION", "COMMAND", "codex", "Codex", "codex 1.2.3", "inferyard launch codex"} {
		want(t, strings.Contains(outBuf.String(), token), "offline --list missing %q:\n%s", token, outBuf.String())
	}

	outBuf.Reset()
	code = runLaunchWithDeps(context.Background(), []string{"--list", "--json"}, deps)
	want(t, code == exitOK, "offline --list --json: code=%d err=%q", code, errBuf.String())
	env := decodeJSONEnv(t, outBuf.String())
	det := env["details"].(M)
	gw := det["gateway"].(M)
	clients := det["clients"].(S)
	want(t, env["command"] == "launch" && env["status"] == "listed" && gw["running"] == false && det["gateway_source"] == "offline" && len(clients) >= 4,
		"offline JSON unexpected: %+v", env)

	srv := newMockStudioGateway(t, []string{"qwen3-8b"}, "current")
	outBuf.Reset()
	errBuf.Reset()
	liveDeps := launchDeps{stdout: &outBuf, stderr: &errBuf, discoverServices: offlineDiscoverStub}
	code = runLaunchWithDeps(context.Background(), []string{"--list", "--json", "--gateway", srv.URL}, liveDeps)
	want(t, code == exitOK, "live --list --json: code=%d err=%q", code, errBuf.String())
	env = decodeJSONEnv(t, outBuf.String())
	det = env["details"].(M)
	gw = det["gateway"].(M)
	want(t, gw["running"] == true && gw["base_url"] == srv.URL+"/v1" && det["gateway_source"] == "explicit",
		"live JSON gateway unexpected: %+v", det)
}

func TestLaunchConfigAndOfflineRestore(t *testing.T) {
	home := setTempHome(t)
	cfgPath := filepath.Join(home, ".codex", "config.toml")
	siblingTOML := "[model_providers.openai]\nname = \"OpenAI\"\nbase_url = \"https://api.openai.com/v1\"\n"
	writeTestFile(t, cfgPath, []byte(siblingTOML), 0o600)

	srv := newMockStudioGateway(t, []string{"qwen3-8b"}, "current")

	var outBuf, errBuf bytes.Buffer
	code := runLaunchWithDeps(context.Background(), []string{"codex", "--config", "--model", "qwen3-8b", "--gateway", srv.URL}, launchDeps{
		stdout:           &outBuf,
		stderr:           &errBuf,
		discoverServices: offlineDiscoverStub,
	})
	want(t, code == exitOK, "--config failed: code=%d err=%s", code, errBuf.String())
	want(t, strings.Contains(outBuf.String(), cfgPath) && strings.Contains(outBuf.String(), "inferyard launch codex --model qwen3-8b"),
		"--config human output unexpected:\n%s", outBuf.String())

	written := string(must(os.ReadFile(cfgPath))(t))
	want(t, strings.Contains(written, "[model_providers.inferyard]") && strings.Contains(written, srv.URL+"/v1") && strings.Contains(written, "[model_providers.openai]"),
		"written codex config unexpected:\n%s", written)

	outBuf.Reset()
	errBuf.Reset()
	code = runLaunchWithDeps(context.Background(), []string{"--config", "-m", "qwen3-8b", "--gateway", srv.URL, "--json", "codex"}, launchDeps{
		stdout:           &outBuf,
		stderr:           &errBuf,
		discoverServices: offlineDiscoverStub,
	})
	want(t, code == exitOK, "--config --json failed: code=%d err=%s", code, errBuf.String())
	env := decodeJSONEnv(t, outBuf.String())
	det := env["details"].(M)
	want(t, env["status"] == "configured" && det["client_id"] == "codex" && det["model"] == "qwen3-8b" && det["config_path"] == cfgPath && det["launch_command"] == "inferyard launch codex --model qwen3-8b",
		"--config --json unexpected: %+v", env)

	outBuf.Reset()
	errBuf.Reset()
	offlineRestoreDeps := launchDeps{
		stdout: &outBuf,
		stderr: &errBuf,
		probeGateway: func(context.Context, string) (clientconnect.GatewayInfo, error) {
			t.Fatal("--restore must not probe gateway")
			return clientconnect.GatewayInfo{}, nil
		},
		discoverServices: func(context.Context) (*platforms.ServiceDiscoveryExecution, error) {
			t.Fatal("--restore must not discover services")
			return nil, nil
		},
	}
	code = runLaunchWithDeps(context.Background(), []string{"codex", "--restore", "--json"}, offlineRestoreDeps)
	want(t, code == exitOK, "--restore --json failed: code=%d err=%s", code, errBuf.String())
	env = decodeJSONEnv(t, outBuf.String())
	det = env["details"].(M)
	want(t, env["status"] == "restored" && det["client_id"] == "codex" && det["removed"] == true && det["config_path"] == cfgPath,
		"--restore --json unexpected: %+v", env)

	restored := string(must(os.ReadFile(cfgPath))(t))
	want(t, !strings.Contains(restored, "[model_providers.inferyard]") && strings.Contains(restored, "[model_providers.openai]") && strings.Contains(restored, "https://api.openai.com/v1"),
		"restored codex config did not preserve sibling TOML:\n%s", restored)

	outBuf.Reset()
	code = runLaunchWithDeps(context.Background(), []string{"codex", "--restore", "--json"}, offlineRestoreDeps)
	want(t, code == exitOK && decodeJSONEnv(t, outBuf.String())["details"].(M)["removed"] == false, "idempotent restore failed: code=%d out=%s", code, outBuf.String())
}

func TestLaunchDirectExecApplyPrepareAndPropagateExitCode(t *testing.T) {
	home := setTempHome(t)
	binDir := t.TempDir()
	fakeBin := stageFakeClientBinary(t, binDir, "codex")
	t.Setenv("PATH", binDir)
	workDir := t.TempDir()

	srv := newMockStudioGateway(t, []string{"qwen3-8b"}, "current")

	var gotPlan clientconnect.LaunchPlan
	var gotEnv []string
	var execCalled bool
	var outBuf, errBuf bytes.Buffer

	code := runLaunchWithDeps(context.Background(), []string{
		"codex", "--yes", "--model", "qwen3-8b", "--gateway", srv.URL, "--workdir", workDir, "--", "--foo", "bar",
	}, launchDeps{
		stdout:           &outBuf,
		stderr:           &errBuf,
		isTTY:            func() bool { return false },
		environ:          func() []string { return []string{"PATH=" + binDir, "EXISTING_VAR=hello", "INFERYARD_API_KEY=stale"} },
		discoverServices: offlineDiscoverStub,
		execClient: func(_ context.Context, plan clientconnect.LaunchPlan, env []string, _ io.Reader, _, _ io.Writer) (int, error) {
			execCalled = true
			gotPlan = plan
			gotEnv = env
			return 42, nil
		},
	})

	want(t, execCalled, "expected execClient to be called")
	want(t, code == 42, "expected child exit code 42, got %d (stderr=%s)", code, errBuf.String())
	want(t, gotPlan.Binary == fakeBin, "binary=%q want %q", gotPlan.Binary, fakeBin)
	want(t, gotPlan.WorkDir == workDir, "workdir=%q want %q", gotPlan.WorkDir, workDir)
	wantArgs := []string{
		"-c", `model_provider="inferyard"`,
		"-c", `model_providers.inferyard.name="InferYard"`,
		"-c", `model_providers.inferyard.base_url="` + srv.URL + `/v1"`,
		"-c", `model_providers.inferyard.wire_api="responses"`,
		"-c", `model_providers.inferyard.env_key="INFERYARD_API_KEY"`,
		"-c", `model="qwen3-8b"`,
		"-c", `web_search="disabled"`,
		"-c", `features.apps=false`,
		"-c", `model_context_window=32768`,
		"-c", `model_auto_compact_token_limit=29491`,
		"--foo", "bar",
	}
	want(t, slices.Equal(gotPlan.Args, wantArgs), "args=%v want %v", gotPlan.Args, wantArgs)
	want(t, slices.Contains(gotEnv, "EXISTING_VAR=hello") && slices.Contains(gotEnv, "INFERYARD_API_KEY=not-needed") && !slices.Contains(gotEnv, "INFERYARD_API_KEY=stale"),
		"merged env unexpected: %v", gotEnv)

	cfgRaw := string(must(os.ReadFile(filepath.Join(home, ".codex", "config.toml")))(t))
	want(t, strings.Contains(cfgRaw, "[model_providers.inferyard]") && strings.Contains(cfgRaw, srv.URL+"/v1"),
		"auto-applied config missing expected section:\n%s", cfgRaw)
}

func TestLaunchInteractiveSelectionClientAndModel(t *testing.T) {
	setTempHome(t)
	binDir := t.TempDir()
	stageFakeClientBinary(t, binDir, "codex")
	t.Setenv("PATH", binDir)

	srv := newMockStudioGateway(t, []string{"qwen3-8b", "llama-3.3-70b"}, "current")

	var outBuf, errBuf bytes.Buffer
	var gotPlan clientconnect.LaunchPlan
	code := runLaunchWithDeps(context.Background(), []string{"--gateway", srv.URL}, launchDeps{
		stdin:            strings.NewReader("2\n2\n"),
		stdout:           &outBuf,
		stderr:           &errBuf,
		isTTY:            func() bool { return true },
		discoverServices: offlineDiscoverStub,
		execClient: func(_ context.Context, plan clientconnect.LaunchPlan, _ []string, _ io.Reader, _, _ io.Writer) (int, error) {
			gotPlan = plan
			return exitOK, nil
		},
	})
	want(t, code == exitOK, "interactive launch failed: code=%d err=%s out=%s", code, errBuf.String(), outBuf.String())
	want(t, strings.Contains(outBuf.String(), "Select a client") && strings.Contains(outBuf.String(), "Select a model"),
		"interactive prompts missing:\n%s", outBuf.String())
	want(t, gotPlan.ClientID == "codex" && gotPlan.Model == "llama-3.3-70b", "plan unexpected: %+v", gotPlan)

	outBuf.Reset()
	errBuf.Reset()
	gotPlan = clientconnect.LaunchPlan{}
	code = runLaunchWithDeps(context.Background(), []string{"--gateway", srv.URL}, launchDeps{
		stdin:            strings.NewReader("codex\n\n"),
		stdout:           &outBuf,
		stderr:           &errBuf,
		isTTY:            func() bool { return true },
		discoverServices: offlineDiscoverStub,
		execClient: func(_ context.Context, plan clientconnect.LaunchPlan, _ []string, _ io.Reader, _, _ io.Writer) (int, error) {
			gotPlan = plan
			return exitOK, nil
		},
	})
	want(t, code == exitOK && gotPlan.ClientID == "codex" && gotPlan.Model == "current",
		"interactive default model failed: code=%d plan=%+v err=%s", code, gotPlan, errBuf.String())
}

func TestLaunchErrorHandling(t *testing.T) {
	setTempHome(t)
	emptyBinDir := t.TempDir()
	t.Setenv("PATH", emptyBinDir)

	t.Run("unknown_client", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		code := runLaunchWithDeps(context.Background(), []string{"nonexistent-client", "--json"}, launchDeps{
			stdout: &outBuf, stderr: &errBuf, discoverServices: offlineDiscoverStub,
		})
		env := decodeJSONEnv(t, outBuf.String())
		want(t, code == exitBlocked && env["status"] == "blocked" && strings.Contains(errBuf.String(), "available clients:"),
			"unknown client: code=%d env=%+v err=%s", code, env, errBuf.String())
	})

	t.Run("non_interactive_missing_client", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		code := runLaunchWithDeps(context.Background(), []string{}, launchDeps{
			stdout: &outBuf, stderr: &errBuf, isTTY: func() bool { return false }, discoverServices: offlineDiscoverStub,
		})
		want(t, code == exitBlocked && strings.Contains(errBuf.String(), "missing client name"),
			"missing client non-TTY: code=%d err=%s", code, errBuf.String())

		outBuf.Reset()
		errBuf.Reset()
		code = runLaunchWithDeps(context.Background(), []string{"--yes", "--json"}, launchDeps{
			stdout: &outBuf, stderr: &errBuf, isTTY: func() bool { return true }, discoverServices: offlineDiscoverStub,
		})
		env := decodeJSONEnv(t, outBuf.String())
		want(t, code == exitBlocked && env["details"].(M)["reason"] == "client_required",
			"missing client --yes: code=%d env=%+v", code, env)
	})

	t.Run("unreachable_gateway", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		code := runLaunchWithDeps(context.Background(), []string{"codex", "--yes", "--json"}, launchDeps{
			stdout: &outBuf,
			stderr: &errBuf,
			probeGateway: func(context.Context, string) (clientconnect.GatewayInfo, error) {
				return clientconnect.GatewayInfo{}, errors.New("connection refused")
			},
			discoverServices: offlineDiscoverStub,
		})
		env := decodeJSONEnv(t, outBuf.String())
		want(t, code == exitBlocked && env["details"].(M)["reason"] == "gateway_unavailable" && strings.Contains(errBuf.String(), "InferYard Studio") && strings.Contains(errBuf.String(), "--gateway"),
			"unreachable auto gateway: code=%d env=%+v err=%s", code, env, errBuf.String())

		outBuf.Reset()
		errBuf.Reset()
		code = runLaunchWithDeps(context.Background(), []string{"codex", "--config", "--gateway", "http://127.0.0.1:1"}, launchDeps{
			stdout: &outBuf, stderr: &errBuf, discoverServices: offlineDiscoverStub,
		})
		want(t, code == exitBlocked && strings.Contains(errBuf.String(), "unable to reach gateway"),
			"explicit bad gateway: code=%d err=%s", code, errBuf.String())
	})

	t.Run("missing_binary", func(t *testing.T) {
		srv := newMockStudioGateway(t, []string{"qwen3-8b"}, "current")
		missingConn, err := clientconnect.NewDeclarativeConnector(&clientconnect.ClientSpec{
			SchemaVersion: clientconnect.ClientSpecSchemaVersion,
			ID:            "missing-cli",
			DisplayName:   "Missing CLI",
			WireAPI:       clientconnect.WireAPIChatCompletions,
			Detect:        clientconnect.ClientDetectSpec{Binary: "inferyard-definitely-missing-cli-xyz"},
			Launch:        &clientconnect.ClientLaunchSpec{Interactive: true},
		}, false)
		noErr(t, err)
		var outBuf, errBuf bytes.Buffer
		code := runLaunchWithDeps(context.Background(), []string{"missing-cli", "--yes", "--gateway", srv.URL, "--json"}, launchDeps{
			stdout:           &outBuf,
			stderr:           &errBuf,
			discoverServices: offlineDiscoverStub,
			lookupConnector: func(id string) (clientconnect.Connector, bool) {
				if id == "missing-cli" {
					return missingConn, true
				}
				return nil, false
			},
		})
		env := decodeJSONEnv(t, outBuf.String())
		want(t, code == exitBlocked && env["details"].(M)["reason"] == "binary_not_found" && strings.Contains(errBuf.String(), "not found on PATH"),
			"missing binary: code=%d env=%+v err=%s", code, env, errBuf.String())
	})

	t.Run("invalid_flags", func(t *testing.T) {
		for _, argv := range [][]string{
			{"--unknown", "--json"},
			{"--json", "--model"},
			{"--list", "--config", "--json"},
			{"--config", "--restore", "--json"},
			{"--list", "codex", "--json"},
			{"codex", "extra-pos", "--json"},
		} {
			var outBuf, errBuf bytes.Buffer
			code := runLaunchWithDeps(context.Background(), argv, launchDeps{
				stdout: &outBuf, stderr: &errBuf,
			})
			env := decodeJSONEnv(t, outBuf.String())
			want(t, code == exitBlocked && env["status"] == "blocked", "argv %v: code=%d env=%+v", argv, code, env)
		}
	})
}

func TestFormatRouteAgentTagAuthoritativeAndUnknown(t *testing.T) {
	yes, no := true, false
	if got := formatRouteAgentTag(65536, &yes, ""); got != "64K, Agent Ready" {
		t.Fatalf("ready tag = %q, want 64K, Agent Ready", got)
	}
	if got := formatRouteAgentTag(65536, &no, "tool_calling_disabled"); got != "64K, not Agent-ready: tool calling disabled" {
		t.Fatalf("disabled tool tag = %q", got)
	}
	if got := formatRouteAgentTag(65536, nil, ""); got != "64K" {
		t.Fatalf("unknown capability tag = %q, must not claim Agent Ready", got)
	}
	if got := formatRouteAgentTag(8192, nil, ""); got != "8K, context < 32K" {
		t.Fatalf("small context unknown capability tag = %q", got)
	}
}
