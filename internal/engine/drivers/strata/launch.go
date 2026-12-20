package strata

import (
	"errors"
	"path/filepath"
	"strings"

	"inferyard/internal/engine"
)

// ErrConfigRequired indicates Strata requires a materialized runtime config JSON.
var ErrConfigRequired = errors.New("polystrata_config_required")

func (*Driver) BuildLaunchArgs(req engine.LaunchArgRequest) ([]string, error) {
	if strings.TrimSpace(req.RuntimeConfig) == "" {
		return nil, ErrConfigRequired
	}
	serverPy := strings.TrimSpace(req.ServerScriptPath)
	if serverPy == "" {
		serverPy = filepath.Join(req.WorkingDirectory, "serve", "server.py")
	}
	args := []string{serverPy, "--engine", "strata", "--config", req.RuntimeConfig}
	return append(args, req.NetworkArgs...), nil
}

func (*Driver) ContextFlags() []string     { return []string{"--max-context", "--max-ctx"} }
func (*Driver) ModelOptionFlags() []string { return []string{"--config"} }

func (*Driver) UpdateSpec() engine.UpdateSpec {
	return engine.UpdateSpec{
		Strategy:           engine.UpdateStrategyManagedSetup,
		UpgradePlatforms:   []string{"darwin/arm64", "linux/amd64", "windows/amd64"},
		GitHubRepos:        []string{"Niko1221/Strata"},
		RequiresInUseGuard: true,
	}
}

func (*Driver) TuningSpec() engine.TuningSpec {
	return engine.TuningSpec{
		Supported:          false,
		MinReusableContext: 8192,
	}
}
