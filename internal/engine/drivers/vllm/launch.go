package vllm

import (
	"strconv"

	"inferyard/internal/engine"
)

func (*Driver) BuildLaunchArgs(req engine.LaunchArgRequest) ([]string, error) {
	useEager := req.VLLMEager || req.Backend == "cpu" || req.System == "Darwin"
	args := []string{
		"-m", "vllm.entrypoints.openai.api_server",
		"--model", req.ModelPath,
		"--max-model-len", strconv.Itoa(req.ContextSize),
	}
	if !req.Standalone {
		args = append(args, "--max-num-seqs", "1")
	}
	if useEager {
		args = append(args, "--enforce-eager")
	}
	args = append(args, "--gpu-memory-utilization", "0.40", "--served-model-name", req.ServedModel)
	return append(args, req.NetworkArgs...), nil
}

func (*Driver) ContextFlags() []string     { return []string{"--max-model-len"} }
func (*Driver) ModelOptionFlags() []string { return []string{"--model"} }

func (*Driver) UpdateSpec() engine.UpdateSpec {
	return engine.UpdateSpec{
		Strategy:           engine.UpdateStrategyManagedVenv,
		UpgradePlatforms:   []string{"linux/amd64"},
		VenvPackage:        "vllm",
		PyPIPackage:        "vllm",
		GitHubRepos:        []string{"vllm-project/vllm-metal"},
		RequiresInUseGuard: true,
	}
}

func (*Driver) TuningSpec() engine.TuningSpec {
	return engine.TuningSpec{
		Supported:       true,
		SectionTitleKey: "services.params.tuning.vllm_title",
	}
}
