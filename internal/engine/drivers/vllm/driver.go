// Package vllm owns the isolated driver definition for vLLM (Linux CUDA & macOS vllm-metal).
package vllm

import "inferyard/internal/engine"

const FamilyID = "vllm"

type Driver struct{}

func New() *Driver { return &Driver{} }

func (*Driver) ID() string        { return FamilyID }
func (*Driver) Aliases() []string { return []string{"vllm-metal"} }

func (*Driver) Meta() engine.Metadata {
	return engine.Metadata{
		ID:            FamilyID,
		DisplayName:   "vLLM",
		Description:   "High-throughput paged-attention LLM serving engine",
		ModelFormats:  []engine.ModelFormat{engine.ModelFormatDirectory},
		PrimaryFormat: engine.ModelFormatDirectory,
		HomepageURL:   "https://github.com/vllm-project/vllm",
		ReleasesURL:   "https://github.com/vllm-project/vllm/releases",
		Platforms: map[string][]string{
			"darwin": {"metal"},
			"linux":  {"cuda"},
		},
	}
}

func (*Driver) Capabilities() engine.Capabilities {
	return engine.Capabilities{
		DirectoryModel:      true,
		SupportsLiveQueue:   true,
		SupportsExtraArgs:   true,
		SupportsParamTuning: true,
		OfflineHubEnv:       true,
	}
}

func (*Driver) Protocol() engine.ProtocolSpec {
	return engine.ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "local_openai_v1",
		Health: engine.HealthProbeSpec{
			Path:                "/health",
			AllowModelsFallback: true,
		},
		VersionPath: "/version",
		Queue: engine.QueueMetricsSpec{
			PrometheusPath: "/metrics",
			MetricPrefixes: []string{"vllm:"},
		},
		Reasoning:       engine.ReasoningStyleChatTemplateThinking,
		ServeBinaryHint: "vllm",
	}
}

// DefaultLaunchEnv disables vLLM telemetry and Hub network probes on local directories.
func (*Driver) DefaultLaunchEnv(_ engine.InstallationSpec) map[string]string {
	return map[string]string{
		"VLLM_NO_USAGE_STATS":      "1",
		"HF_HUB_OFFLINE":           "1",
		"TRANSFORMERS_OFFLINE":     "1",
		"HF_HUB_DISABLE_TELEMETRY": "1",
	}
}

var (
	_ engine.Driver                 = (*Driver)(nil)
	_ engine.EnvHookProvider        = (*Driver)(nil)
	_ engine.StartupEvidenceParser  = (*Driver)(nil)
	_ engine.LaunchArgBuilder       = (*Driver)(nil)
	_ engine.UpdateStrategyProvider = (*Driver)(nil)
	_ engine.TuningSpecProvider     = (*Driver)(nil)
)
