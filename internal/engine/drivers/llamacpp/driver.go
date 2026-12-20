// Package llamacpp owns the isolated driver definition for llama.cpp (official & Prism).
package llamacpp

import "inferyard/internal/engine"

const FamilyID = "llama-cpp"

type Driver struct{}

func New() *Driver { return &Driver{} }

func (*Driver) ID() string        { return FamilyID }
func (*Driver) Aliases() []string { return []string{"llama.cpp", "llama_cpp"} }

func (*Driver) Meta() engine.Metadata {
	return engine.Metadata{
		ID:            FamilyID,
		DisplayName:   "llama.cpp",
		Description:   "Native GGUF inference server (official ggml-org & PrismML builds)",
		ModelFormats:  []engine.ModelFormat{engine.ModelFormatGGUF},
		PrimaryFormat: engine.ModelFormatGGUF,
		HomepageURL:   "https://github.com/ggml-org/llama.cpp",
		ReleasesURL:   "https://github.com/ggml-org/llama.cpp/releases",
		Platforms: map[string][]string{
			"darwin":  {"metal"},
			"linux":   {"cpu", "cuda", "hip"},
			"windows": {"cpu", "cuda"},
		},
	}
}

func (*Driver) Capabilities() engine.Capabilities {
	return engine.Capabilities{
		SupportsLiveQueue:    true,
		SupportsContextSpeed: true,
		SupportsExtraArgs:    true,
		SupportsParamTuning:  true,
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
		VersionPath: "/props",
		Queue: engine.QueueMetricsSpec{
			PrometheusPath: "/metrics",
			MetricPrefixes: []string{"llamacpp:"},
		},
		Reasoning:       engine.ReasoningStyleChatTemplateThinking,
		TimingContract:  "llama_cpp.server.timings.v1",
		ServeBinaryHint: "llama-server",
	}
}

// DefaultLaunchEnv disables llama.cpp auto-fit dry runs on fast startup.
func (*Driver) DefaultLaunchEnv(_ engine.InstallationSpec) map[string]string {
	return map[string]string{
		"LLAMA_ARG_FIT": "off",
	}
}

var (
	_ engine.Driver                 = (*Driver)(nil)
	_ engine.EnvHookProvider        = (*Driver)(nil)
	_ engine.StartupEvidenceParser  = (*Driver)(nil)
	_ engine.StartupParamMatcher    = (*Driver)(nil)
	_ engine.LaunchArgBuilder       = (*Driver)(nil)
	_ engine.UpdateStrategyProvider = (*Driver)(nil)
	_ engine.TuningSpecProvider     = (*Driver)(nil)
)
