package ninfer

import (
	"errors"
	"strconv"

	"inferyard/internal/engine"
)

// ErrFormalModeUnsupported indicates ninfer only supports standalone serving.
var ErrFormalModeUnsupported = errors.New("local_engine_family_unsupported")

func (*Driver) BuildLaunchArgs(req engine.LaunchArgRequest) ([]string, error) {
	if !req.Standalone {
		return nil, ErrFormalModeUnsupported
	}
	args := []string{
		req.ModelPath,
		"--max-context", strconv.Itoa(req.ContextSize),
		"--model-id", req.ServedModel,
		"--kv-dtype", "int8",
	}
	if req.HasMTP {
		args = append(args, "--spec", "mtp", "--draft-tokens", "4", "--adaptive-mtp")
	}
	return append(args, req.NetworkArgs...), nil
}

func (*Driver) ContextFlags() []string     { return []string{"--max-context"} }
func (*Driver) ModelOptionFlags() []string { return nil }

func (*Driver) UpdateSpec() engine.UpdateSpec {
	return engine.UpdateSpec{
		Strategy:           engine.UpdateStrategyDirectBinary,
		UpgradePlatforms:   []string{"windows/amd64"},
		GitHubRepos:        []string{"kvmem/kvmem"},
		RequiresInUseGuard: true,
	}
}

func (*Driver) TuningSpec() engine.TuningSpec {
	return engine.TuningSpec{
		Supported: false,
	}
}
