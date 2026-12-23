package tuning

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/engine"
)

const vllmAutoTuneSourceID = "vllm_auto"

var (
	vllmForbiddenOverlayFlags = map[string]bool{
		"--model":             true,
		"--max-model-len":     true,
		"--served-model-name": true,
		"--host":              true,
		"--port":              true,
		"--api-key":           true,
		"--ssl-keyfile":       true,
		"--ssl-certfile":      true,
		"--uds":               true,
		"--max-num-seqs":      true,
	}

	vllmValidSources = map[string]bool{
		"":                true,
		"vllm_auto":       true,
		"inferyard_sweep": true,
		"manual":          true,
	}

	vllmBoolFlags = map[string]bool{
		"--enable-chunked-prefill": true,
		"--enforce-eager":          true,
	}

	vllmFlagAliasGroups = [][]string{
		{"--gpu-memory-utilization"},
		{"--kv-cache-dtype"},
		{"--max-num-batched-tokens"},
		{"--enable-chunked-prefill"},
		{"--enforce-eager"},
		{"--max-num-seqs"},
		{"-tp", "--tensor-parallel-size"},
	}
)

func init() {
	registerCLITuneStrategy("vllm", &vllmTuneStrategy{})
}

// VLLMModelFacts captures local model directory and host/GPU hardware facts for vLLM auto-tuning.
type VLLMModelFacts struct {
	ModelPath      string `json:"model_path"`
	ModelName      string `json:"model_name,omitempty"`
	Arch           string `json:"arch,omitempty"`
	ModelSizeBytes int64  `json:"model_size_bytes,omitempty"`
	Backend        string `json:"backend,omitempty"` // cuda | metal | cpu
	System         string `json:"system,omitempty"`  // Linux | Darwin
	TotalRAMBytes  int64  `json:"total_ram_bytes,omitempty"`
	GPUVRAMBytes   int64  `json:"gpu_vram_bytes,omitempty"`
}

// InspectVLLMModelFacts inspects a local model directory (summing weights via os.Stat) and host/GPU hardware.
func InspectVLLMModelFacts(ctx context.Context, modelPath, backend, system string) (VLLMModelFacts, error) {
	p := strings.TrimSpace(modelPath)
	if p == "" {
		return VLLMModelFacts{}, errors.New("vllm_model_path_required")
	}
	info, err := os.Stat(p)
	if err != nil {
		return VLLMModelFacts{}, fmt.Errorf("inspect vllm model: %w", err)
	}
	if !info.IsDir() {
		return VLLMModelFacts{}, errors.New("vLLM requires a model directory containing config.json")
	}
	dirFacts, err := inspectModelDirConfig(p)
	if err != nil {
		return VLLMModelFacts{}, err
	}

	sys := cmp.Or(strings.TrimSpace(system), defaultHostSystem())
	be := strings.ToLower(strings.TrimSpace(backend))
	if be == "" {
		be = inferDefaultBackend("vllm", sys)
	}
	var gpuVRAM int64
	if be == "cuda" {
		gpuVRAM = detectHostNvidiaVRAM(ctx)
	}
	return VLLMModelFacts{
		ModelPath:      p,
		ModelName:      dirFacts.ModelName,
		Arch:           dirFacts.Arch,
		ModelSizeBytes: dirFacts.ModelSizeBytes,
		Backend:        be,
		System:         sys,
		TotalRAMBytes:  detectHostTotalRAM(),
		GPUVRAMBytes:   gpuVRAM,
	}, nil
}

// SanitizeVLLMTuneOverlay validates a vLLM auto-tune overlay, rejecting forbidden flags and paths.
func SanitizeVLLMTuneOverlay(in AutoTuneOverlay) (AutoTuneOverlay, error) {
	sanitized, err := SanitizeStrataTuneOverlay(in)
	if err != nil {
		return AutoTuneOverlay{}, err
	}
	if !vllmValidSources[sanitized.Source] {
		return AutoTuneOverlay{}, fmt.Errorf("invalid vLLM tune source %q", sanitized.Source)
	}
	for k, v := range sanitized.Args {
		lowFlag := strings.ToLower(strings.TrimSpace(k))
		if vllmForbiddenOverlayFlags[lowFlag] {
			return AutoTuneOverlay{}, fmt.Errorf("forbidden vLLM overlay flag %q", k)
		}
		if s, ok := v.(string); ok && isPathLikeOverlayValue(s) {
			return AutoTuneOverlay{}, fmt.Errorf("path-like value not allowed for vLLM overlay flag %q", k)
		}
	}
	return sanitized, nil
}

type vllmTuneStrategy struct{}

func (*vllmTuneStrategy) SourceID() string { return vllmAutoTuneSourceID }

func (*vllmTuneStrategy) SanitizeOverlay(ov AutoTuneOverlay) (AutoTuneOverlay, error) {
	return SanitizeVLLMTuneOverlay(ov)
}

func (*vllmTuneStrategy) Plan(ctx context.Context, req CLITuneRequest) (AutoTunePlan, []cliPlannedArm, error) {
	if ctx != nil && ctx.Err() != nil {
		return AutoTunePlan{}, nil, ctx.Err()
	}

	mode := normalizeCLITuneMode(req.Options.Mode)
	goal, err := validateCLITuneGoal("vLLM", req.Options.Goal)
	if err != nil {
		return AutoTunePlan{}, nil, err
	}
	use := normalizeCLITuneUse(req.Options.Use)
	roomGoal := goal == "room"

	var facts VLLMModelFacts
	var hasOverride bool
	switch f := req.FactsOverride.(type) {
	case *VLLMModelFacts:
		if f != nil {
			facts = *f
			hasOverride = true
		}
	case VLLMModelFacts:
		facts = f
		hasOverride = true
	}

	if hasOverride {
		if facts.ModelPath == "" {
			facts.ModelPath = req.ModelPath
		}
		if facts.System == "" {
			facts.System = cmp.Or(strings.TrimSpace(req.System), defaultHostSystem())
		}
		if facts.Backend == "" {
			facts.Backend = cmp.Or(strings.ToLower(strings.TrimSpace(req.Backend)), inferDefaultBackend("vllm", facts.System))
		}
	} else {
		if _, _, err := config.CheckFamilyPlatform("vllm"); err != nil {
			code, reason := platformErrorReason("vLLM", err)
			return AutoTunePlan{
				Supported:         false,
				UnsupportedReason: reason,
				ErrorCode:         code,
				Mode:              mode,
				Goal:              goal,
				Use:               use,
			}, nil, nil
		}
		facts, err = InspectVLLMModelFacts(ctx, req.ModelPath, req.Backend, req.System)
		if err != nil {
			return AutoTunePlan{}, nil, err
		}
	}

	backend := strings.ToLower(strings.TrimSpace(facts.Backend))

	var eligible []cliArmCandidate
	var skipped []AutoTunePlanSkipped

	addTry := func(name, desc, knob string, val any, args map[string]any, class string) {
		eligible = append(eligible, cliArmCandidate{
			planned: cliPlannedArm{
				Arm: AutoTunePlanArm{
					Name:        name,
					Description: desc,
					Knob:        knob,
					Value:       val,
					AnswerClass: class,
				},
				Args: args,
			},
			priority: vllmArmPriority(name, roomGoal),
		})
	}
	addSkip := func(name, reason string) {
		skipped = append(skipped, AutoTunePlanSkipped{Name: name, Reason: reason})
	}

	// 1-3. gpu_mem_85, gpu_mem_90, gpu_mem_95 (--gpu-memory-utilization, exact)
	for _, spec := range []struct {
		name, val, desc string
	}{
		{"gpu_mem_85", "0.85", "Allocate 85% GPU memory for paged KV cache"},
		{"gpu_mem_90", "0.90", "Allocate 90% GPU memory for paged KV cache"},
		{"gpu_mem_95", "0.95", "Allocate 95% GPU memory for maximum paged KV cache capacity"},
	} {
		switch {
		case backend == "cpu":
			addSkip(spec.name, "CPU backend does not use GPU KV utilization")
		case roomGoal:
			addSkip(spec.name, "increases reserved GPU memory (goal is save RAM)")
		default:
			addTry(spec.name, spec.desc, "--gpu-memory-utilization", spec.val, map[string]any{"--gpu-memory-utilization": spec.val}, "exact")
		}
	}

	// 4. gpu_mem_30 (--gpu-memory-utilization 0.30, exact): room goal only.
	switch {
	case backend == "cpu":
		addSkip("gpu_mem_30", "CPU backend does not use GPU KV utilization")
	case !roomGoal:
		addSkip("gpu_mem_30", "low VRAM cap (goal is speed)")
	case facts.GPUVRAMBytes > 0 && facts.ModelSizeBytes > 0 && float64(facts.ModelSizeBytes) >= 0.27*float64(facts.GPUVRAMBytes):
		addSkip("gpu_mem_30", "model exceeds 30% GPU VRAM budget")
	default:
		addTry("gpu_mem_30", "Cap GPU memory utilization at 30% to save VRAM over the 40% default",
			"--gpu-memory-utilization", "0.30", map[string]any{"--gpu-memory-utilization": "0.30"}, "exact")
	}

	// 5. chunked_prefill (--enable-chunked-prefill, exact): CUDA only.
	if backend != "cuda" {
		addSkip("chunked_prefill", "CUDA backend optimization")
	} else {
		addTry("chunked_prefill", "Enable chunked prefill scheduling on CUDA GPUs",
			"--enable-chunked-prefill", true, map[string]any{"--enable-chunked-prefill": true}, "exact")
	}

	// 6. max_batched_8192 (--max-num-batched-tokens 8192, exact): CUDA + !roomGoal.
	switch {
	case backend != "cuda":
		addSkip("max_batched_8192", "CUDA backend optimization")
	case roomGoal:
		addSkip("max_batched_8192", "increases prefill activation memory (goal is save RAM)")
	default:
		addTry("max_batched_8192", "Raise max batched tokens to 8192 for higher CUDA prefill throughput",
			"--max-num-batched-tokens", "8192", map[string]any{"--max-num-batched-tokens": "8192"}, "exact")
	}

	// 7. kv_fp8 (--kv-cache-dtype fp8, quality): CUDA + AllowLossy.
	switch {
	case backend != "cuda":
		addSkip("kv_fp8", "requires CUDA GPU")
	case !req.Options.AllowLossy:
		addSkip("kv_fp8", "requires Allow quantized tuning")
	default:
		addTry("kv_fp8", "Use FP8 KV cache on CUDA for lower VRAM usage and higher attention bandwidth",
			"--kv-cache-dtype", "fp8", map[string]any{"--kv-cache-dtype": "fp8"}, "quality")
	}

	planned := applyQuickModeArmBudget(mode, eligible, &skipped)
	tryArms := extractPlanArms(planned)
	estMin := estimateCLITuneMinutes(mode, len(tryArms))
	modelLabel := cmp.Or(strings.TrimSpace(req.ServedModel), facts.ModelName, filepath.Base(facts.ModelPath))

	return AutoTunePlan{
		Supported:        true,
		Model:            modelLabel,
		Mode:             mode,
		Goal:             goal,
		Use:              use,
		EstimatedMinutes: &estMin,
		Try:              tryArms,
		Skipped:          skipped,
		RawPlan: map[string]any{
			"engine_source":    vllmAutoTuneSourceID,
			"arch":             facts.Arch,
			"model_size_bytes": facts.ModelSizeBytes,
			"backend":          backend,
			"system":           facts.System,
			"total_ram_bytes":  facts.TotalRAMBytes,
			"gpu_vram_bytes":   facts.GPUVRAMBytes,
		},
	}, planned, nil
}

func vllmArmPriority(name string, roomGoal bool) int {
	if roomGoal {
		order := map[string]int{
			"kv_fp8":           1,
			"gpu_mem_30":       2,
			"chunked_prefill":  3,
			"gpu_mem_85":       4,
			"gpu_mem_90":       5,
			"max_batched_8192": 6,
			"gpu_mem_95":       7,
		}
		if p, ok := order[name]; ok {
			return p
		}
		return 99
	}
	order := map[string]int{
		"gpu_mem_90":       1,
		"chunked_prefill":  2,
		"max_batched_8192": 3,
		"kv_fp8":           4,
		"gpu_mem_85":       5,
		"gpu_mem_95":       6,
		"gpu_mem_30":       7,
	}
	if p, ok := order[name]; ok {
		return p
	}
	return 99
}

func (*vllmTuneStrategy) DefaultProbe(ctx context.Context, req CLITuneRequest, _ string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return CLITuneProbeResult{}, ctx.Err()
	}
	exe := strings.TrimSpace(req.Executable)
	if exe == "" || !isUsableExecutable(exe) {
		return CLITuneProbeResult{}, errors.New("vllm_executable_not_found")
	}
	modelPath := strings.TrimSpace(req.ModelPath)
	if modelPath == "" {
		return CLITuneProbeResult{}, errors.New("vllm_model_path_required")
	}

	port, err := allocateLoopbackPort()
	if err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("allocate vLLM probe port: %w", err)
	}
	ctxSize := req.ContextSize
	if ctxSize <= 0 {
		ctxSize = cliDefaultContextSize
	}
	served := cmp.Or(strings.TrimSpace(req.ServedModel), filepath.Base(modelPath))
	sys := cmp.Or(strings.TrimSpace(req.System), defaultHostSystem())
	backend := strings.ToLower(strings.TrimSpace(req.Backend))
	if backend == "" {
		backend = inferDefaultBackend("vllm", sys)
	}

	drv, ok := engine.Lookup("vllm")
	if !ok {
		return CLITuneProbeResult{}, errors.New("vllm_driver_not_registered")
	}
	builder, ok := engine.As[engine.LaunchArgBuilder](drv)
	if !ok {
		return CLITuneProbeResult{}, errors.New("vllm_launch_builder_unavailable")
	}

	baseLaunchArgs, err := builder.BuildLaunchArgs(engine.LaunchArgRequest{
		Executable:       exe,
		WorkingDirectory: req.WorkingDir,
		ModelPath:        modelPath,
		ServedModel:      served,
		ContextSize:      ctxSize,
		NetworkArgs:      []string{"--host", "127.0.0.1", "--port", strconv.Itoa(port)},
		System:           sys,
		Backend:          backend,
		Standalone:       false,
	})
	if err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("build vLLM launch args: %w", err)
	}
	launchArgs := mergeCLIFlags(baseLaunchArgs, req.BaseExtraArgs, armArgs, vllmBoolFlags, vllmFlagAliasGroups)

	bootTimeout := cliDefaultBootTimeout
	if req.Options.BootTimeoutSeconds > 0 {
		bootTimeout = time.Duration(req.Options.BootTimeoutSeconds) * time.Second
	}

	return runStandardServerProbe(ctx, cliServerProbeSpec{
		EngineLabel: "vLLM",
		Executable:  exe,
		WorkingDir:  req.WorkingDir,
		LaunchArgs:  launchArgs,
		Env: buildStandardProbeEnv(drv, map[string]string{
			"VLLM_NO_USAGE_STATS": "1",
			"VLLM_HOST_IP":        "127.0.0.1",
		}),
		Port:        port,
		ReadyPaths:  []string{"/health", "/v1/models"},
		BootTimeout: bootTimeout,
		ServedModel: served,
		Use:         req.Options.Use,
		ContextSize: ctxSize,
		Pairs:       pairs,
		Stream:      true,
		IncludeVRAM: backend == "cuda",
	})
}
