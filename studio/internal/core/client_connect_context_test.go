package core

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"inferyard/internal/clientconnect"
)

func TestClientGatewayInfoPropagatesContextWindowAndDirectDimaLaunch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	binDir := t.TempDir()
	for _, name := range []string{"dima", "codex"} {
		p := filepath.Join(binDir, name)
		content := "#!/bin/sh\necho '" + name + " 1.0.0'\n"
		if runtime.GOOS == "windows" {
			p += ".bat"
			content = "@echo off\r\necho " + name + " 1.0.0\r\n"
		}
		mustWriteFile(t, p, []byte(content), 0o755)
	}
	t.Setenv("PATH", binDir)

	prevLaunch := launchClientPlan
	t.Cleanup(func() { launchClientPlan = prevLaunch })

	var captured []clientconnect.LaunchPlan
	launchClientPlan = func(plan clientconnect.LaunchPlan) error {
		captured = append(captured, plan)
		return nil
	}

	svc := newTestService(t, initTestWorkspace(t))
	svcID := ServiceIDFor("qwen.gguf", "llama-cpp")
	svc.mu.Lock()
	svc.services[svcID] = &engineEntry{
		state: EngineState{
			ServiceID: svcID, State: "running", Endpoint: "http://127.0.0.1:18080",
			ModelName: "qwen.gguf", ServedModel: "qwen3-8b", EngineName: "llama-cpp",
			ContextSize: 65536, StartedAt: now(),
		},
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	close(svc.services[svcID].done)
	svc.mu.Unlock()

	gw, err := StartLocalGateway(svc, LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	must(t, err)
	defer func() { _ = gw.Close(t.Context()) }()

	info := svc.ClientGatewayInfo()
	if !info.IsInferYardGateway || info.ContextWindow != 65536 || len(info.Routes) != 1 || info.Routes[0].ContextWindow != 65536 {
		t.Fatalf("ClientGatewayInfo missing context window: %+v", info)
	}

	st, apiErr := svc.DetectClient(t.Context(), "dima")
	if apiErr != nil || st.Phase != clientconnect.PhaseReady || !st.Ready || st.CanConfigure || st.CanRestore || !st.CanLaunch {
		t.Fatalf("DetectClient(dima) unexpected: st=%+v err=%+v", st, apiErr)
	}

	dimaPlan, apiErr := svc.LaunchClient(t.Context(), "dima", clientconnect.LaunchOptions{})
	if apiErr != nil {
		t.Fatalf("LaunchClient(dima) failed: %+v", apiErr)
	}
	if len(dimaPlan.Args) != 0 ||
		dimaPlan.Env["DIM_BASE_URL"] != gw.BaseURL() ||
		dimaPlan.Env["DIM_API_FORMAT"] != "openai-chat" ||
		dimaPlan.Env["DIM_MAX_CONTEXT_TOKENS"] != "65536" ||
		dimaPlan.Env["DIM_MAX_OUTPUT_TOKENS"] != "16384" ||
		!slices.Equal(dimaPlan.UnsetEnv, []string{"DIM_API_KEY", "DIM_AUTH_TOKEN"}) {
		t.Fatalf("LaunchClient(dima) plan unexpected: %+v", dimaPlan)
	}
	if _, statErr := os.Stat(filepath.Join(home, ".inferyard", "clients", "dima-model-config.json")); !os.IsNotExist(statErr) {
		t.Fatalf("direct dima launch must not create legacy dima-model-config.json, statErr=%v", statErr)
	}

	codexPlan, apiErr := svc.LaunchClient(t.Context(), "codex", clientconnect.LaunchOptions{})
	if apiErr != nil {
		t.Fatalf("LaunchClient(codex) failed: %+v", apiErr)
	}
	if !slices.Contains(codexPlan.Args, "model_context_window=65536") ||
		!slices.Contains(codexPlan.Args, "model_auto_compact_token_limit=58982") ||
		!slices.Contains(codexPlan.Args, `web_search="disabled"`) ||
		!slices.Contains(codexPlan.Args, `features.apps=false`) ||
		len(captured) != 2 {
		t.Fatalf("LaunchClient(codex) plan unexpected: %+v", codexPlan)
	}
}
