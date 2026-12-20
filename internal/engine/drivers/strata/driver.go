// Package strata owns the isolated driver definition for official Niko1221/Strata.
// It MUST NOT import any sibling package under internal/engine/drivers/.
package strata

import (
	"context"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/enginekit/httpctl"
)

const (
	// FamilyID is the canonical identifier for official Strata installations.
	FamilyID = "strata"
	// RootEnvVar overrides the local Strata Terminal installation directory.
	RootEnvVar = "STRATA_ROOT"
	// ComponentsDirEnvVar points Strata Terminal to its shape-engine components cache.
	ComponentsDirEnvVar = "STRATA_COMPONENTS_DIR"
	// DefaultUnloadTimeout bounds best-effort POST /unload before SIGTERM.
	DefaultUnloadTimeout = 2 * time.Second
)

// Driver implements engine.Driver and optional lifecycle capabilities for Strata.
type Driver struct{}

// New returns a stateless Strata driver instance.
func New() *Driver { return &Driver{} }

func (*Driver) ID() string        { return FamilyID }
func (*Driver) Aliases() []string { return nil }

func (*Driver) Meta() engine.Metadata {
	return engine.Metadata{
		ID:            FamilyID,
		DisplayName:   "Strata",
		Description:   "Official Strata Terminal inference runtime",
		ModelFormats:  []engine.ModelFormat{engine.ModelFormatStrataPack, engine.ModelFormatGGUF},
		PrimaryFormat: engine.ModelFormatStrataPack,
		HomepageURL:   "https://github.com/Niko1221/Strata",
		ReleasesURL:   "https://github.com/Niko1221/Strata/releases",
		EnvRootVar:    RootEnvVar,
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
		ServeBinaryHint: "strata",
	}
}

// DefaultLaunchEnv disables Hub network probes for official Strata launches.
func (*Driver) DefaultLaunchEnv(_ engine.InstallationSpec) map[string]string {
	return map[string]string{
		"HF_HUB_OFFLINE":           "1",
		"TRANSFORMERS_OFFLINE":     "1",
		"HF_HUB_DISABLE_TELEMETRY": "1",
	}
}

// UnloadBeforeStop sends Strata's best-effort model unload signal before shutdown.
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
