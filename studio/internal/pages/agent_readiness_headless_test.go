package pages

import (
	"slices"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
)

func TestAgentReadinessAnnotationsAcrossSurfaces(t *testing.T) {
	s := readyState("services")
	ctx128K := int64(131072)
	s.registry.Models = []core.ModelAsset{
		{
			Name:          "Qwen4-35B-A3B.gguf",
			Path:          "/models/Qwen4-35B-A3B.gguf",
			Format:        "gguf",
			Available:     true,
			ContextLength: &ctx128K,
		},
	}
	s.registry.Engines = []core.EngineAsset{
		{Name: "Splash · 1.9.1", Family: "splash", Version: "1.9.1"},
	}

	opts := standaloneContextOptions(s.registry.Models[0])
	var label8K, label32K, label128K string
	for _, opt := range opts {
		switch opt.Value {
		case "8192":
			label8K = opt.Label
		case "32768":
			label32K = opt.Label
		case "131072":
			label128K = opt.Label
		}
	}
	if strings.Contains(label8K, "Agent") {
		t.Fatalf("8K context option should not be tagged Agent: %q", label8K)
	}
	if !strings.Contains(label32K, "Agent") || !strings.Contains(label128K, "Agent") {
		t.Fatalf("32K/128K context options should be tagged Agent, got 32K=%q 128K=%q", label32K, label128K)
	}

	readyPreset := core.ServicePreset{
		Model: "Qwen4-35B-A3B.gguf", Engine: "Splash · 1.9.1", PresetName: "coding-64k", ContextSize: 65536,
	}
	smallPreset := core.ServicePreset{
		Model: "Qwen4-35B-A3B.gguf", Engine: "Splash · 1.9.1", PresetName: "quick-8k", ContextSize: 8192,
	}
	if got := s.presetSelectOptionLabel(readyPreset); !strings.Contains(got, "Agent") {
		t.Fatalf("ready preset option label = %q, want Agent tag", got)
	}
	if got := s.presetSelectOptionLabel(smallPreset); strings.Contains(got, "Agent") {
		t.Fatalf("8K preset option label = %q, must not have Agent tag", got)
	}

	svcReady := core.EngineState{
		ServiceID: "svc-ready", State: "running", Origin: core.EngineOriginStandalone,
		Family: "splash", EngineName: "Splash · 1.9.1", ModelName: "Qwen4-35B-A3B.gguf",
		ContextSize: 65536, Endpoint: "http://127.0.0.1:48857", Port: 48857,
	}
	svcSmall := core.EngineState{
		ServiceID: "svc-small", State: "running", Origin: core.EngineOriginStandalone,
		Family: "splash", EngineName: "Splash · 1.9.1", ModelName: "Qwen4-35B-A3B.gguf",
		ContextSize: 8192, Endpoint: "http://127.0.0.1:48858", Port: 48858,
	}
	s.managedServices = []core.EngineState{svcReady, svcSmall}
	routes := []core.GatewayRoute{
		{ModelID: "qwen-64k", ServiceID: "svc-ready", DisplayName: "Qwen4 64K", ContextWindow: 65536, IsCurrent: true},
		{ModelID: "qwen-8k", ServiceID: "svc-small", DisplayName: "Qwen4 8K", ContextWindow: 8192},
	}
	mOpts := s.clientModelOptions(routes)
	if !slices.ContainsFunc(mOpts, func(o richSelectOption[string]) bool {
		return o.Value == "qwen-64k" && strings.Contains(o.Label, "64K") && strings.Contains(o.Label, "Agent")
	}) {
		t.Fatalf("expected 64K route labeled Agent in %+v", mOpts)
	}
	if !slices.ContainsFunc(mOpts, func(o richSelectOption[string]) bool {
		return o.Value == "qwen-8k" && strings.Contains(o.Label, "8K") && (strings.Contains(o.Label, "Not for Agent") || strings.Contains(o.Label, "不适用 Agent"))
	}) {
		t.Fatalf("expected 8K route labeled Not for Agent in %+v", mOpts)
	}
}
