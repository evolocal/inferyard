package clientconnect

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestContextTemplateVarsResolutionAndLimits(t *testing.T) {
	cases := []struct {
		name        string
		gw          GatewayInfo
		wantCtx     string
		wantMaxOut  string
		wantCompact string
	}{
		{
			name:        "empty_defaults_to_32768",
			gw:          GatewayInfo{},
			wantCtx:     "32768",
			wantMaxOut:  "8192",
			wantCompact: "29491",
		},
		{
			name:        "8192_scales_output_and_compact",
			gw:          GatewayInfo{ContextWindow: 8192},
			wantCtx:     "8192",
			wantMaxOut:  "2048",
			wantCompact: "7372",
		},
		{
			name:        "65536_caps_output_at_16384",
			gw:          GatewayInfo{ContextWindow: 65536},
			wantCtx:     "65536",
			wantMaxOut:  "16384",
			wantCompact: "58982",
		},
		{
			name:        "131072_caps_output_at_16384",
			gw:          GatewayInfo{ContextWindow: 131072},
			wantCtx:     "131072",
			wantMaxOut:  "16384",
			wantCompact: "117964",
		},
		{
			name:        "small_context_clamps_minimums_to_1024",
			gw:          GatewayInfo{ContextWindow: 1024},
			wantCtx:     "1024",
			wantMaxOut:  "1024",
			wantCompact: "1024",
		},
		{
			name: "with_model_prefers_matching_route_context",
			gw: WithModel(GatewayInfo{
				CurrentModel:  "current",
				ContextWindow: 65536,
				Routes: []GatewayRoute{
					{ModelID: "m-small", ContextWindow: 65536, IsCurrent: true},
					{ModelID: "m-large", ContextWindow: 131072},
				},
			}, "m-large"),
			wantCtx:     "131072",
			wantMaxOut:  "16384",
			wantCompact: "117964",
		},
		{
			name: "current_route_used_when_gw_context_unset",
			gw: GatewayInfo{
				CurrentModel: "current",
				Routes: []GatewayRoute{
					{ModelID: "other", ContextWindow: 16384},
					{ModelID: "active", ContextWindow: 65536, IsCurrent: true},
				},
			},
			wantCtx:     "65536",
			wantMaxOut:  "16384",
			wantCompact: "58982",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vars := buildTemplateVars(tc.gw, "")
			if vars.ContextWindow != tc.wantCtx || vars.MaxOutputTokens != tc.wantMaxOut || vars.AutoCompactLimit != tc.wantCompact {
				t.Fatalf("buildTemplateVars = (%s,%s,%s), want (%s,%s,%s)",
					vars.ContextWindow, vars.MaxOutputTokens, vars.AutoCompactLimit,
					tc.wantCtx, tc.wantMaxOut, tc.wantCompact)
			}
		})
	}
}

func TestProbeLocalGatewayContextWindowAndIdentity(t *testing.T) {
	ctx := context.Background()

	var gwURL string
	studio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":        "ok",
				"running":       true,
				"base_url":      gwURL + "/v1",
				"current_model": "current",
				"current_target": map[string]any{
					"model_id":       "qwen3-8b",
					"upstream_model": "qwen3-8b",
					"context_window": 65536,
					"is_current":     true,
				},
			})
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data": []map[string]any{
					{"id": "current", "context_length": 65536},
					{"id": "qwen3-8b", "context_length": 65536},
					{"id": "gemma-27b", "max_model_len": 131072},
					{"id": "limit-model", "limit": map[string]any{"context": 49152}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer studio.Close()
	gwURL = studio.URL

	info, err := ProbeLocalGateway(ctx, studio.URL)
	if err != nil {
		t.Fatalf("ProbeLocalGateway(studio): %v", err)
	}
	if !info.IsInferYardGateway || info.ContextWindow != 65536 || len(info.Routes) != 3 {
		t.Fatalf("studio GatewayInfo unexpected: %+v", info)
	}
	if info.Routes[0].ContextWindow != 65536 || info.Routes[1].ContextWindow != 131072 || info.Routes[2].ContextWindow != 49152 {
		t.Fatalf("studio route context windows unexpected: %+v", info.Routes)
	}

	standalone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data": []map[string]any{
					{"id": "splash-model", "context_length": nil, "max_model_len": 98304},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer standalone.Close()

	stInfo, err := ProbeLocalGateway(ctx, standalone.URL)
	if err != nil {
		t.Fatalf("ProbeLocalGateway(standalone): %v", err)
	}
	if stInfo.IsInferYardGateway || stInfo.ContextWindow != 98304 || len(stInfo.Routes) != 1 || stInfo.Routes[0].ContextWindow != 98304 {
		t.Fatalf("standalone GatewayInfo unexpected: %+v", stInfo)
	}
}

func TestUnsetEnvValidationScriptsAndProcessMerge(t *testing.T) {
	if _, err := ParseClientSpec([]byte(`{"schema_version":1,"id":"badu","display_name":"Bad","detect":{"binary":"x"},"launch":{"unset_env":["BAD-KEY"]}}`)); err == nil {
		t.Fatal("expected error for invalid launch.unset_env key")
	}
	if err := launchInTerminalWithDeps(LaunchPlan{Binary: "/bin/sh", UnsetEnv: []string{"BAD;KEY"}}, terminalLaunchDeps{goos: "darwin"}); err == nil {
		t.Fatal("expected error for invalid plan unset_env key")
	}

	plan := LaunchPlan{
		ClientID:    "dima",
		DisplayName: "Dima",
		Binary:      "/usr/local/bin/dima",
		UnsetEnv:    []string{"DIM_AUTH_TOKEN", "DIM_API_KEY", "DIM_AUTH_TOKEN"},
		Env: map[string]string{
			"DIM_BASE_URL":           "http://127.0.0.1:11435/v1",
			"DIM_API_FORMAT":         "openai-chat",
			"DIM_MODEL":              "current",
			"DIM_MAX_CONTEXT_TOKENS": "65536",
			"DIM_MAX_OUTPUT_TOKENS":  "16384",
		},
		Interactive: true,
	}

	posix := buildPOSIXLaunchScript(plan)
	unsetIdx := strings.Index(posix, "unset DIM_API_KEY\nunset DIM_AUTH_TOKEN\n")
	exportIdx := strings.Index(posix, "export DIM_BASE_URL=")
	if unsetIdx < 0 || exportIdx < 0 || unsetIdx > exportIdx {
		t.Fatalf("POSIX script missing unset before export:\n%s", posix)
	}

	win := buildWindowsLaunchScript(plan)
	winUnsetIdx := strings.Index(win, "set DIM_API_KEY=\r\nset DIM_AUTH_TOKEN=\r\n")
	winSetIdx := strings.Index(win, "set DIM_BASE_URL=")
	if winUnsetIdx < 0 || winSetIdx < 0 || winUnsetIdx > winSetIdx {
		t.Fatalf("Windows script missing set KEY= before set KEY=val:\n%s", win)
	}

	mergedUnix := mergeProcessEnv(
		[]string{"PATH=/bin", "DIM_API_KEY=secret", "DIM_AUTH_TOKEN=tok", "KEEP=1"},
		[]string{"DIM_API_KEY", "DIM_AUTH_TOKEN"},
		map[string]string{"DIM_API_KEY": "proxy-tok", "DIM_BASE_URL": "http://127.0.0.1:11435/v1"},
		"darwin",
	)
	if !slices.Contains(mergedUnix, "KEEP=1") ||
		!slices.Contains(mergedUnix, "DIM_API_KEY=proxy-tok") ||
		slices.Contains(mergedUnix, "DIM_API_KEY=secret") ||
		slices.Contains(mergedUnix, "DIM_AUTH_TOKEN=tok") {
		t.Fatalf("mergeProcessEnv unix unexpected: %v", mergedUnix)
	}

	mergedWin := mergeProcessEnv(
		[]string{"dim_auth_token=tok", "Keep=1"},
		[]string{"DIM_AUTH_TOKEN"},
		map[string]string{"DIM_BASE_URL": "http://127.0.0.1:11435/v1"},
		"windows",
	)
	if slices.Contains(mergedWin, "dim_auth_token=tok") || !slices.Contains(mergedWin, "Keep=1") {
		t.Fatalf("mergeProcessEnv windows unexpected: %v", mergedWin)
	}

	var gotEnv []string
	err := launchInTerminalWithDeps(LaunchPlan{
		Binary:   "/usr/local/bin/dima",
		UnsetEnv: []string{"DIM_AUTH_TOKEN"},
	}, terminalLaunchDeps{
		goos:     "darwin",
		environ:  func() []string { return []string{"DIM_AUTH_TOKEN=stale", "KEEP=ok"} },
		startCmd: func(_ string, _ []string, env []string, _ string) error { gotEnv = env; return nil },
	})
	if err != nil || slices.Contains(gotEnv, "DIM_AUTH_TOKEN=stale") || !slices.Contains(gotEnv, "KEEP=ok") {
		t.Fatalf("non-interactive UnsetEnv failed: err=%v env=%v", err, gotEnv)
	}
}

func TestBuiltinsRenderDynamicContextTemplates(t *testing.T) {
	home := t.TempDir()
	ctx := context.Background()
	gw := GatewayInfo{
		BaseURL:       "http://127.0.0.1:11435/v1",
		Running:       true,
		CurrentModel:  "current",
		ContextWindow: 65536,
		Routes: []GatewayRoute{
			{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", ContextWindow: 65536, IsCurrent: true},
			{ModelID: "qwen4-35b", UpstreamModel: "qwen4-35b", ContextWindow: 131072},
		},
	}

	dimaConn, _ := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[0], false, testDeclarativeDeps(home, true))
	dimaPlan, err := PrepareLaunch(ctx, dimaConn, gw, LaunchOptions{Model: "qwen4-35b"})
	if err != nil {
		t.Fatalf("dima PrepareLaunch: %v", err)
	}
	if dimaPlan.Env["DIM_MAX_CONTEXT_TOKENS"] != "131072" || dimaPlan.Env["DIM_MAX_OUTPUT_TOKENS"] != "16384" {
		t.Fatalf("dima dynamic env unexpected: %+v", dimaPlan.Env)
	}

	codexConn, _ := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[1], false, testDeclarativeDeps(home, true))
	codexPlan, err := PrepareLaunch(ctx, codexConn, gw, LaunchOptions{})
	if err != nil {
		t.Fatalf("codex PrepareLaunch: %v", err)
	}
	if !slices.Contains(codexPlan.Args, "model_context_window=65536") || !slices.Contains(codexPlan.Args, "model_auto_compact_token_limit=58982") {
		t.Fatalf("codex dynamic args unexpected: %v", codexPlan.Args)
	}

	piConn, _ := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[2], false, testDeclarativeDeps(home, true))
	if _, err := piConn.Apply(ctx, gw); err != nil {
		t.Fatalf("pi Apply: %v", err)
	}
	piRaw, _ := os.ReadFile(filepath.Join(home, ".pi", "agent", "models.json"))
	if !strings.Contains(string(piRaw), `"contextWindow": 65536`) || !strings.Contains(string(piRaw), `"maxTokens": 16384`) {
		t.Fatalf("pi dynamic config unexpected:\n%s", piRaw)
	}

	dshConn, _ := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[3], false, testDeclarativeDeps(home, true))
	if _, err := dshConn.Apply(ctx, WithModel(gw, "qwen4-35b")); err != nil {
		t.Fatalf("dsh Apply: %v", err)
	}
	dshRaw, _ := os.ReadFile(filepath.Join(home, ".dsh", "cordis.patch.yml"))
	if !strings.Contains(string(dshRaw), "contextWindow: 131072") || !strings.Contains(string(dshRaw), "maxTokens: 16384") {
		t.Fatalf("dsh dynamic config unexpected:\n%s", dshRaw)
	}
}
