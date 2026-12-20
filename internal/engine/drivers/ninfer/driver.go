// Package ninfer owns the isolated driver definition for kvmem/ninfer on Windows CUDA.
package ninfer

import "inferyard/internal/engine"

const FamilyID = "ninfer"

type Driver struct{}

func New() *Driver { return &Driver{} }

func (*Driver) ID() string        { return FamilyID }
func (*Driver) Aliases() []string { return nil }

func (*Driver) Meta() engine.Metadata {
	return engine.Metadata{
		ID:            FamilyID,
		DisplayName:   "NInfer",
		Description:   "Native Windows CUDA .ninfer container inference engine",
		ModelFormats:  []engine.ModelFormat{engine.ModelFormatNInfer},
		PrimaryFormat: engine.ModelFormatNInfer,
		HomepageURL:   "https://github.com/kvmem/kvmem",
		ReleasesURL:   "https://github.com/kvmem/kvmem/releases",
		Platforms: map[string][]string{
			"windows": {"cuda"},
		},
	}
}

func (*Driver) Capabilities() engine.Capabilities {
	return engine.Capabilities{
		SupportsExtraArgs:   true,
		SupportsParamTuning: false,
	}
}

func (*Driver) Protocol() engine.ProtocolSpec {
	return engine.ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "ninfer",
		Health: engine.HealthProbeSpec{
			Path:                "/health",
			AllowModelsFallback: true,
		},
		VersionPath:     "/lab/v1/info",
		Reasoning:       engine.ReasoningStyleChatTemplateThinking,
		ServeBinaryHint: "ninfer-serve",
	}
}

var (
	_ engine.Driver                 = (*Driver)(nil)
	_ engine.StartupEvidenceParser  = (*Driver)(nil)
	_ engine.LaunchArgBuilder       = (*Driver)(nil)
	_ engine.UpdateStrategyProvider = (*Driver)(nil)
	_ engine.TuningSpecProvider     = (*Driver)(nil)
)
