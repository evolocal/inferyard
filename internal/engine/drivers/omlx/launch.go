package omlx

import (
	"strings"

	"inferyard/internal/engine"
)

func (*Driver) BuildLaunchArgs(req engine.LaunchArgRequest) ([]string, error) {
	var args []string
	if req.ExecutableIsPython {
		args = []string{"-m", "omlx.cli", "serve"}
	} else {
		args = []string{"serve"}
	}
	args = append(args, "--model-dir", req.ModelPath)
	if strings.TrimSpace(req.ModelPath) != "" {
		args = append(args, "--no-hf-cache")
	}
	args = append(args, req.NetworkArgs...)
	if req.OMLXBasePath != "" {
		args = append(args, "--base-path", req.OMLXBasePath)
	}
	if !req.Standalone {
		args = append(args, "--headless", "--max-concurrent-requests", "1", "--no-cache")
	}
	return args, nil
}

func (*Driver) ContextFlags() []string     { return nil }
func (*Driver) ModelOptionFlags() []string { return []string{"--model-dir"} }

func (*Driver) UpdateSpec() engine.UpdateSpec {
	return engine.UpdateSpec{
		Strategy:           engine.UpdateStrategyManagedVenv,
		UpgradePlatforms:   []string{"darwin/arm64"},
		VenvPackage:        "omlx",
		GitHubRepos:        []string{"jundot/omlx"},
		RequiresInUseGuard: true,
	}
}

func (*Driver) TuningSpec() engine.TuningSpec {
	return engine.TuningSpec{
		Supported:       true,
		SectionTitleKey: "services.params.tuning.omlx_title",
	}
}
