package mlxlm

import (
	"fmt"
	"strconv"
	"strings"

	"inferyard/internal/engine"
)

func (*Driver) BuildLaunchArgs(req engine.LaunchArgRequest) ([]string, error) {
	if req.Standalone {
		mod := "mlx_lm.server"
		if req.UseMLXVLM {
			mod = "mlx_vlm.server"
		}
		args := []string{"-m", mod, "--model", req.ModelPath}
		return append(args, req.NetworkArgs...), nil
	}
	if strings.TrimSpace(req.ServerScriptPath) == "" {
		return nil, fmt.Errorf("mlx-lm formal launch requires materialized ServerScriptPath")
	}
	args := []string{
		req.ServerScriptPath,
		"--model", req.ModelPath,
		"--max-model-len", strconv.Itoa(req.ContextSize),
		"--served-model-name", req.ServedModel,
	}
	return append(args, req.NetworkArgs...), nil
}

func (*Driver) ContextFlags() []string     { return []string{"--max-model-len"} }
func (*Driver) ModelOptionFlags() []string { return []string{"--model"} }

func (*Driver) UpdateSpec() engine.UpdateSpec {
	return engine.UpdateSpec{
		Strategy:           engine.UpdateStrategyManagedVenv,
		UpgradePlatforms:   []string{"darwin/arm64"},
		VenvPackage:        "mlx-lm",
		CompanionPackages:  []string{"mlx-vlm", "tiktoken"},
		PyPIPackage:        "mlx-lm",
		RequiresInUseGuard: true,
	}
}

func (*Driver) TuningSpec() engine.TuningSpec {
	return engine.TuningSpec{
		Supported:        true,
		SectionTitleKey:  "services.params.tuning.mlx_title",
		HideInFormalMode: true,
	}
}
