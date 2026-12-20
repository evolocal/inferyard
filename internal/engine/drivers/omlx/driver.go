// Package omlx owns the isolated driver definition for oMLX on Apple Silicon.
package omlx

import "inferyard/internal/engine"

const FamilyID = "omlx"

type Driver struct{}

func New() *Driver { return &Driver{} }

func (*Driver) ID() string        { return FamilyID }
func (*Driver) Aliases() []string { return nil }

func (*Driver) Meta() engine.Metadata {
	return engine.Metadata{
		ID:            FamilyID,
		DisplayName:   "oMLX",
		Description:   "Apple Silicon oMLX inference server",
		ModelFormats:  []engine.ModelFormat{engine.ModelFormatDirectory},
		PrimaryFormat: engine.ModelFormatDirectory,
		HomepageURL:   "https://github.com/jundot/omlx",
		ReleasesURL:   "https://github.com/jundot/omlx/releases",
		Platforms: map[string][]string{
			"darwin": {"metal"},
		},
	}
}

func (*Driver) Capabilities() engine.Capabilities {
	return engine.Capabilities{
		DirectoryModel:      true,
		SupportsLiveQueue:   true,
		SupportsExtraArgs:   false,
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
			StatusEndpoint:      "/api/status",
		},
		VersionPath: "/api/status",
		Queue: engine.QueueMetricsSpec{
			StatusFallback: "/api/status",
			UsesJSONStatus: true,
		},
		Reasoning:       engine.ReasoningStyleChatTemplateThinking,
		TimingContract:  "omlx.server.timings.v1",
		ServeBinaryHint: "omlx",
	}
}

// DefaultLaunchEnv disables redundant Hub network probes on local oMLX directories.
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
	_ engine.StartupParamMatcher    = (*Driver)(nil)
	_ engine.LaunchArgBuilder       = (*Driver)(nil)
	_ engine.UpdateStrategyProvider = (*Driver)(nil)
	_ engine.TuningSpecProvider     = (*Driver)(nil)
)
