// Package mlxlm owns the isolated driver definition for mlx-lm / mlx-vlm on Apple Silicon.
package mlxlm

import "inferyard/internal/engine"

const FamilyID = "mlx-lm"

type Driver struct{}

func New() *Driver { return &Driver{} }

func (*Driver) ID() string        { return FamilyID }
func (*Driver) Aliases() []string { return []string{"mlx_lm"} }

func (*Driver) Meta() engine.Metadata {
	return engine.Metadata{
		ID:            FamilyID,
		DisplayName:   "mlx-lm",
		Description:   "Apple Silicon MLX Python inference server (mlx-lm & mlx-vlm)",
		ModelFormats:  []engine.ModelFormat{engine.ModelFormatDirectory},
		PrimaryFormat: engine.ModelFormatDirectory,
		HomepageURL:   "https://github.com/ml-explore/mlx-lm",
		ReleasesURL:   "https://github.com/ml-explore/mlx-lm/releases",
		Platforms: map[string][]string{
			"darwin": {"metal"},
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
			PreloadFailureKey:   "preload_failures",
		},
		VersionPath: "/version",
		Queue: engine.QueueMetricsSpec{
			PrometheusPath: "/metrics",
			MetricPrefixes: []string{"engine_fit:"},
		},
		Reasoning:       engine.ReasoningStyleChatTemplateThinking,
		ServeBinaryHint: "mlx_lm.server",
	}
}

// DefaultLaunchEnv disables redundant Hub network probes on local MLX directories.
func (*Driver) DefaultLaunchEnv(_ engine.InstallationSpec) map[string]string {
	return map[string]string{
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
