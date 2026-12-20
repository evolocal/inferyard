package llamacpp

import (
	"strconv"
	"strings"

	"inferyard/internal/engine"
)

func (*Driver) BuildLaunchArgs(req engine.LaunchArgRequest) ([]string, error) {
	ngl := "99"
	if req.Backend == "cpu" {
		ngl = "0"
	} else if req.Standalone && req.System != "Darwin" {
		ngl = "auto"
	}
	args := []string{"-m", req.ModelPath}
	for _, p := range req.PLEPaths {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			args = append(args, "--ple", trimmed)
		}
	}
	args = append(args, "-ngl", ngl, "-c", strconv.Itoa(req.ContextSize))
	if req.Standalone {
		args = append(args, "--metrics")
	} else {
		args = append(args, "-np", "1", "--metrics", "--no-context-shift")
	}
	args = append(args, "--alias", req.ServedModel)
	return append(args, req.NetworkArgs...), nil
}

func (*Driver) ContextFlags() []string     { return []string{"-c", "--ctx-size"} }
func (*Driver) ModelOptionFlags() []string { return []string{"-m", "--model"} }

func (*Driver) UpdateSpec() engine.UpdateSpec {
	return engine.UpdateSpec{
		Strategy:             engine.UpdateStrategyDirectBinary,
		UpgradePlatforms:     []string{"darwin/arm64", "linux/amd64", "windows/amd64"},
		ReleaseDistributions: []string{"official", "PrismML"},
		GitHubRepos:          []string{"ggml-org/llama.cpp", "PrismML-Eng/llama.cpp"},
		RequiresInUseGuard:   false, // side-by-side managed binary replacement preserves active dir
	}
}

func (*Driver) TuningSpec() engine.TuningSpec {
	return engine.TuningSpec{
		Supported:       true,
		SectionTitleKey: "services.params.tuning.llama_title",
	}
}
