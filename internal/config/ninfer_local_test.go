package config

import (
	"strings"
	"testing"
)

func TestLocalNInferCandidateDescriptionValidates(t *testing.T) {
	root := t.TempDir()
	tpl := root + "/chat-template.jinja"
	h := strings.Repeat("a", 64)
	desc := CandidateDescription{
		Definition: LocalDescriptionDefinition,
		Family:     "ninfer",
		Launch: CandidateLaunch{
			Kind: "direct_process", Argv: []string{root + "/ninfer-serve", root + "/qwen3.ninfer"},
			WorkingDirectory: &root, Environment: map[string]string{}, Ownership: "operator",
		},
		Assets: CandidateAssets{
			Installation: &CandidateInstallationAsset{Path: root + "/installation.json", SHA256: h, DeclarationSHA256: h},
			Model:        CandidateModelAsset{Path: root + "/qwen3.ninfer", Kind: "ninfer"},
			Template:     CandidateFileAsset{Path: tpl, SHA256: h},
		},
		Endpoint:   CandidateEndpoint{URL: "http://127.0.0.1:8080", ServerPID: 1, ProcessStartTicks: 1},
		Conditions: CandidateConditions{ContextSize: 2048},
		Generation: CandidateGeneration{MaxTokens: 64, Temperature: 0},
	}
	if err := desc.validate(); err != nil {
		t.Fatalf("local ninfer candidate description rejected: %v", err)
	}
}
