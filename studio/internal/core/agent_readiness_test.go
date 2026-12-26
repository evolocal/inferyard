package core

import "testing"

func TestAssessAgentReadiness(t *testing.T) {
	if got := AssessAgentReadiness("splash", 65536, 1048576, false, nil); !got.Ready || got.ContextWindow != 65536 {
		t.Fatalf("splash 64K = %+v, want Ready=true", got)
	}
	if got := AssessAgentReadiness("llama-cpp", 32768, 131072, false, nil); !got.Ready {
		t.Fatalf("llama-cpp 32K = %+v, want Ready=true", got)
	}
	if got := AssessAgentReadiness("splash", 8192, 1048576, false, nil); got.Ready || got.Reason != AgentReasonContextTooSmall {
		t.Fatalf("splash 8K = %+v, want context_too_small", got)
	}
	if got := AssessAgentReadiness("mlx-lm", 32768, 131072, true, nil); got.Ready || got.Reason != AgentReasonFormalMode {
		t.Fatalf("mlx-lm formal = %+v, want formal_mode", got)
	}
	if got := AssessAgentReadiness("ninfer", 32768, 131072, false, nil); !got.Ready {
		t.Fatalf("ninfer 32K = %+v, want Ready=true", got)
	}
	if got := AssessAgentReadiness("ninfer", 8192, 131072, false, nil); got.Ready || got.Reason != AgentReasonContextTooSmall {
		t.Fatalf("ninfer 8K = %+v, want context_too_small", got)
	}
	if got := AssessAgentReadiness("llama-cpp", 65536, 131072, false, []string{"--no-jinja"}); got.Ready || got.Reason != AgentReasonToolCallingOff {
		t.Fatalf("llama-cpp --no-jinja = %+v, want tool_calling_disabled", got)
	}
	if got := AssessAgentReadiness("vllm", 65536, 131072, false, []string{"--disable-auto-tool-choice"}); got.Ready || got.Reason != AgentReasonToolCallingOff {
		t.Fatalf("vllm --disable-auto-tool-choice = %+v, want tool_calling_disabled", got)
	}
	if got := AssessAgentReadiness("mlx-lm", 65536, 131072, false, []string{"--max-tokens", "512"}); got.Ready || got.Reason != AgentReasonLowMaxTokens {
		t.Fatalf("mlx-lm --max-tokens 512 = %+v, want low_max_tokens", got)
	}
	if got := AssessAgentReadiness("omlx", 0, 16384, false, nil); got.Ready || got.Reason != AgentReasonContextTooSmall {
		t.Fatalf("omlx 16K model max = %+v, want context_too_small", got)
	}
	if got := AssessAgentReadiness("omlx", 0, 131072, false, nil); !got.Ready || got.ContextWindow != 131072 {
		t.Fatalf("omlx 128K model max = %+v, want Ready=true", got)
	}

	svcFormal := EngineState{
		ServiceID:   "svc-mlx-formal",
		Family:      "mlx-lm",
		ContextSize: 32768,
		Command:     []string{"/venv/bin/python", "/state/mlx_server.py", "--model", "/m"},
	}
	if got := AssessServiceAgentReadiness(svcFormal); got.Ready || got.Reason != AgentReasonFormalMode {
		t.Fatalf("formal service = %+v, want formal_mode", got)
	}
	route := GatewayRoute{ServiceID: "svc-mlx-formal", ModelID: "m", ContextWindow: 32768}
	if got := AssessGatewayRouteAgentReadiness(route, []EngineState{svcFormal}); got.Ready || got.Reason != AgentReasonFormalMode {
		t.Fatalf("gateway route formal = %+v, want formal_mode", got)
	}

	localSvc := EngineState{
		ServiceID: "svc-shared", Family: "llama-cpp", ContextSize: 65536, State: "running",
	}
	remoteRoute := GatewayRoute{
		ModelID: "qwen (peer)", ServiceID: "svc-shared", Scope: "remote", NodeID: "peer-1", ContextWindow: 8192,
	}
	if got := AssessGatewayRouteAgentReadiness(remoteRoute, []EngineState{localSvc}); got.Ready || got.ContextWindow != 8192 || got.Reason != AgentReasonContextTooSmall {
		t.Fatalf("remote route must not match local service with same ServiceID, got %+v", got)
	}
}
