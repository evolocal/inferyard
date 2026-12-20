// Package polystrata owns the isolated driver definition for simplexai-labs/PolyStrata.
// It MUST NOT import any sibling package under internal/engine/drivers/.
package polystrata

import (
	"context"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/enginekit/httpctl"
)

const (
	// FamilyID is the canonical identifier for PolyStrata installations.
	FamilyID = "polystrata"
	// RootEnvVar overrides the local PolyStrata runtime installation directory.
	RootEnvVar = "POLYSTRATA_ROOT"
	// DefaultUnloadTimeout bounds best-effort POST /unload before SIGTERM.
	DefaultUnloadTimeout = 2 * time.Second
)

// Driver implements engine.Driver and optional lifecycle capabilities for PolyStrata.
type Driver struct{}

// New returns a stateless PolyStrata driver instance.
func New() *Driver { return &Driver{} }

func (*Driver) ID() string { return FamilyID }

func (*Driver) Aliases() []string {
	return []string{"polystrata-server", "strata-poly"}
}

func (*Driver) Meta() engine.Metadata {
	return engine.Metadata{
		ID:             FamilyID,
		DisplayName:    "PolyStrata",
		Description:    "Community PolyStrata multi-architecture inference runtime",
		ModelFormats:   []engine.ModelFormat{engine.ModelFormatGGUF, engine.ModelFormatStrataPack},
		PrimaryFormat:  engine.ModelFormatStrataPack,
		HomepageURL:    "https://github.com/simplexai-labs/PolyStrata",
		ReleasesURL:    "https://github.com/simplexai-labs/PolyStrata/releases",
		EnvRootVar:     RootEnvVar,
		SupportsWizard: true,
		Platforms: map[string][]string{
			"darwin":  {"metal"},
			"linux":   {"cuda", "hip"},
			"windows": {"cuda"},
		},
	}
}

func (*Driver) Capabilities() engine.Capabilities {
	return engine.Capabilities{
		RequiresRuntimeConfig:    true,
		SupportsDataDir:          true,
		SupportsLiveQueue:        true,
		SupportsExtraArgs:        true,
		SupportsParamTuning:      false,
		SupportsGracefulUnload:   true,
		SupportsModelPreparation: true,
		SupportsCustomSizing:     true,
		OfflineHubEnv:            true,
	}
}

// Protocol returns PolyStrata's own wire protocol spec, deliberately kept
// independent from drivers/strata so upstream protocol divergence cannot cross-break.
func (*Driver) Protocol() engine.ProtocolSpec {
	return engine.ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "local_openai_v1",
		Health: engine.HealthProbeSpec{
			Path: "/health",
			RequireJSONFields: map[string]any{
				"service": "strata",
				"loaded":  true,
			},
			StatusEndpoint:  "/v1/status",
			UnloadEndpoint:  "/unload",
			UnloadTimeoutMS: int(DefaultUnloadTimeout / time.Millisecond),
		},
		VersionPath: "/v1/status",
		Queue: engine.QueueMetricsSpec{
			PrometheusPath:  "/metrics/prometheus",
			StatusFallback:  "/status",
			MetricPrefixes:  []string{"strata:", "llamacpp:"},
			LoadedGaugeName: "strata:model_loaded",
		},
		Reasoning:       engine.ReasoningStyleReasoningEffort,
		TimingContract:  "strata.server.timings.v1",
		ServeBinaryHint: "strata-poly",
	}
}

// DefaultLaunchEnv disables Hub network probes for PolyStrata launches.
func (*Driver) DefaultLaunchEnv(_ engine.InstallationSpec) map[string]string {
	return map[string]string{
		"HF_HUB_OFFLINE":           "1",
		"TRANSFORMERS_OFFLINE":     "1",
		"HF_HUB_DISABLE_TELEMETRY": "1",
	}
}

// UnloadBeforeStop sends PolyStrata's best-effort model unload signal before shutdown.
func (*Driver) UnloadBeforeStop(ctx context.Context, endpoint string) error {
	return httpctl.PostJSONBestEffort(ctx, endpoint, "/unload", "{}", DefaultUnloadTimeout)
}

var (
	_ engine.Driver                 = (*Driver)(nil)
	_ engine.EnvHookProvider        = (*Driver)(nil)
	_ engine.GracefulUnloader       = (*Driver)(nil)
	_ engine.StartupEvidenceParser  = (*Driver)(nil)
	_ engine.LaunchArgBuilder       = (*Driver)(nil)
	_ engine.UpdateStrategyProvider = (*Driver)(nil)
	_ engine.TuningSpecProvider     = (*Driver)(nil)
)
