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
	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

const (
	mlxAutoTuneSourceID     = "mlx_lm_auto"
	mlxFormalMaxContextSize = 32768
)

var (
	mlxValidSources = map[string]bool{
		"":                true,
		"mlx_lm_auto":     true,
		"inferyard_sweep": true,
		"manual":          true,
	}

	mlxAllowedFormalFlags = map[string]bool{
		"--kv-bits":            true,
		"--kv-group-size":      true,
		"--quantized-kv-start": true,
		"--prefill-step-size":  true,
		"--max-kv-size":        true,
	}
)

func init() {
	registerCLITuneStrategy("mlx-lm", &mlxTuneStrategy{})
}

// MLXModelFacts captures local MLX directory model and host hardware facts for mlx-lm auto-tuning.
type MLXModelFacts struct {
	ModelPath         string `json:"model_path"`
	ModelName         string `json:"model_name,omitempty"`
	Arch              string `json:"arch,omitempty"`
	ModelSizeBytes    int64  `json:"model_size_bytes,omitempty"`
	HasRecurrentState bool   `json:"has_recurrent_state"`
	HasVision         bool   `json:"has_vision"`
	TotalRAMBytes     int64  `json:"total_ram_bytes,omitempty"`
}

// InspectMLXModelFacts inspects an MLX model directory (summing weights via os.Stat) and config.json.
func InspectMLXModelFacts(modelPath string) (MLXModelFacts, error) {
	p := strings.TrimSpace(modelPath)
	if p == "" {
		return MLXModelFacts{}, errors.New("mlx_model_path_required")
	}
	info, err := os.Stat(p)
	if err != nil {
		return MLXModelFacts{}, fmt.Errorf("inspect mlx-lm model: %w", err)
	}
	if !info.IsDir() {
		return MLXModelFacts{}, errors.New("mlx-lm requires a model directory containing config.json")
	}
	dirFacts, err := inspectModelDirConfig(p)
	if err != nil {
		return MLXModelFacts{}, err
	}
	hasRecurrent := dirFacts.HasRecurrentState || hasRecurrentArchMarker(dirFacts.Arch, dirFacts.ModelName, p)
	return MLXModelFacts{
		ModelPath:         p,
		ModelName:         dirFacts.ModelName,
		Arch:              dirFacts.Arch,
		ModelSizeBytes:    dirFacts.ModelSizeBytes,
		HasRecurrentState: hasRecurrent,
		HasVision:         dirFacts.HasVision,
		TotalRAMBytes:     detectHostTotalRAM(),
	}, nil
}

// SanitizeMLXTuneOverlay strictly validates an mlx-lm overlay against the 5-flag formal mlx_server.py contract.
func SanitizeMLXTuneOverlay(in AutoTuneOverlay) (AutoTuneOverlay, error) {
	sanitized, err := SanitizeStrataTuneOverlay(in)
	if err != nil {
		return AutoTuneOverlay{}, err
	}
	if !mlxValidSources[sanitized.Source] {
		return AutoTuneOverlay{}, fmt.Errorf("invalid mlx-lm tune source %q", sanitized.Source)
	}
	for k, v := range sanitized.Args {
		flag := strings.TrimSpace(k)
		if !mlxAllowedFormalFlags[flag] {
			return AutoTuneOverlay{}, fmt.Errorf("unsupported mlx-lm formal overlay flag %q", k)
		}
		if v == nil {
			return AutoTuneOverlay{}, fmt.Errorf("nil value not allowed for mlx-lm flag %q", flag)
		}
		if _, isBool := v.(bool); isBool {
			return AutoTuneOverlay{}, fmt.Errorf("boolean value not allowed for mlx-lm flag %q", flag)
		}
		if s, ok := v.(string); ok && isPathLikeOverlayValue(s) {
			return AutoTuneOverlay{}, fmt.Errorf("path-like value not allowed for mlx-lm flag %q", flag)
		}
	}
	if len(sanitized.Args) > 0 {
		cliTokens := OverlayArgsToCLI(sanitized.Args)
		if err := evidence.ValidateFormalMLXExtraArgs(cliTokens); err != nil {
			return AutoTuneOverlay{}, fmt.Errorf("invalid mlx-lm formal overlay args: %w", err)
		}
	}
	return sanitized, nil
}

type mlxTuneStrategy struct{}

func (*mlxTuneStrategy) SourceID() string { return mlxAutoTuneSourceID }

func (*mlxTuneStrategy) SanitizeOverlay(ov AutoTuneOverlay) (AutoTuneOverlay, error) {
	return SanitizeMLXTuneOverlay(ov)
}

func (*mlxTuneStrategy) Plan(ctx context.Context, req CLITuneRequest) (AutoTunePlan, []cliPlannedArm, error) {
	if ctx != nil && ctx.Err() != nil {
		return AutoTunePlan{}, nil, ctx.Err()
	}

	mode := normalizeCLITuneMode(req.Options.Mode)
	goal, err := validateCLITuneGoal("mlx-lm", req.Options.Goal)
	if err != nil {
		return AutoTunePlan{}, nil, err
	}
	use := normalizeCLITuneUse(req.Options.Use)
	roomGoal := goal == "room"

	var facts MLXModelFacts
	var hasOverride bool
	switch f := req.FactsOverride.(type) {
	case *MLXModelFacts:
		if f != nil {
			facts = *f
			hasOverride = true
		}
	case MLXModelFacts:
		facts = f
		hasOverride = true
	}

	if hasOverride {
		if facts.ModelPath == "" {
			facts.ModelPath = req.ModelPath
		}
	} else {
		if _, _, err := config.CheckFamilyPlatform("mlx-lm"); err != nil {
			code, reason := platformErrorReason("mlx-lm", err)
			return AutoTunePlan{
				Supported:         false,
				UnsupportedReason: reason,
				ErrorCode:         code,
				Mode:              mode,
				Goal:              goal,
				Use:               use,
			}, nil, nil
		}
		facts, err = InspectMLXModelFacts(req.ModelPath)
		if err != nil {
			return AutoTunePlan{}, nil, err
		}
	}

	effectiveCtx := clampMLXContext(req.ContextSize)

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
			priority: mlxArmPriority(name, roomGoal),
		})
	}
	addSkip := func(name, reason string) {
		skipped = append(skipped, AutoTunePlanSkipped{Name: name, Reason: reason})
	}

	// 1. prefill_step_512 (--prefill-step-size 512, exact): always eligible.
	addTry("prefill_step_512", "Use 512-token prefill steps for lower prefill scratch memory and smoother TTFT",
		"--prefill-step-size", "512", map[string]any{"--prefill-step-size": "512"}, "exact")

	// 2. prefill_step_2048 (--prefill-step-size 2048, exact)
	if roomGoal {
		addSkip("prefill_step_2048", "increases prefill scratch memory (goal is save RAM)")
	} else {
		addTry("prefill_step_2048", "Use 2048-token prefill steps for higher Apple Silicon GPU prefill throughput",
			"--prefill-step-size", "2048", map[string]any{"--prefill-step-size": "2048"}, "exact")
	}

	// 3. prefill_step_4096 (--prefill-step-size 4096, exact)
	if roomGoal {
		addSkip("prefill_step_4096", "increases prefill scratch memory (goal is save RAM)")
	} else {
		addTry("prefill_step_4096", "Use 4096-token prefill steps for maximum long-prompt prefill throughput",
			"--prefill-step-size", "4096", map[string]any{"--prefill-step-size": "4096"}, "exact")
	}

	// 4-7. Quantized KV cache arms (strictly gated by non-recurrent cache + AllowLossy).
	addKVQuantArm := func(name, desc string, val string, args map[string]any) {
		switch {
		case facts.HasRecurrentState:
			addSkip(name, "recurrent/hybrid cache does not support --kv-bits")
		case !req.Options.AllowLossy:
			addSkip(name, "requires Allow quantized tuning")
		default:
			addTry(name, desc, "--kv-bits", val, args, "quality")
		}
	}

	addKVQuantArm("kv_bits_8", "Quantize KV cache to 8-bit (group size 64) for lower unified memory and higher bandwidth",
		"8", map[string]any{"--kv-bits": "8", "--kv-group-size": "64"})
	addKVQuantArm("kv_bits_4", "Quantize KV cache to 4-bit (group size 64) for maximum KV memory savings",
		"4", map[string]any{"--kv-bits": "4", "--kv-group-size": "64"})
	addKVQuantArm("kv_bits_8_g32", "Quantize KV cache to 8-bit with finer group size 32",
		"8", map[string]any{"--kv-bits": "8", "--kv-group-size": "32"})
	addKVQuantArm("kv_bits_8_delayed", "Quantize KV cache to 8-bit starting at token 1024 to preserve initial prompt precision",
		"8", map[string]any{"--kv-bits": "8", "--kv-group-size": "64", "--quantized-kv-start": "1024"})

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
			"engine_source":       mlxAutoTuneSourceID,
			"arch":                facts.Arch,
			"model_size_bytes":    facts.ModelSizeBytes,
			"has_recurrent_state": facts.HasRecurrentState,
			"has_vision":          facts.HasVision,
			"total_ram_bytes":     facts.TotalRAMBytes,
			"effective_context":   effectiveCtx,
		},
	}, planned, nil
}

func clampMLXContext(ctxSize int) int {
	if ctxSize <= 0 {
		ctxSize = cliDefaultContextSize
	}
	if ctxSize > mlxFormalMaxContextSize {
		return mlxFormalMaxContextSize
	}
	return ctxSize
}

func mlxArmPriority(name string, roomGoal bool) int {
	if roomGoal {
		order := map[string]int{
			"kv_bits_4":         1,
			"kv_bits_8":         2,
			"prefill_step_512":  3,
			"kv_bits_8_g32":     4,
			"kv_bits_8_delayed": 5,
			"prefill_step_2048": 6,
			"prefill_step_4096": 7,
		}
		if p, ok := order[name]; ok {
			return p
		}
		return 99
	}
	order := map[string]int{
		"prefill_step_2048": 1,
		"prefill_step_4096": 2,
		"prefill_step_512":  3,
		"kv_bits_8":         4,
		"kv_bits_4":         5,
		"kv_bits_8_g32":     6,
		"kv_bits_8_delayed": 7,
	}
	if p, ok := order[name]; ok {
		return p
	}
	return 99
}

func (*mlxTuneStrategy) DefaultProbe(ctx context.Context, req CLITuneRequest, _ string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return CLITuneProbeResult{}, ctx.Err()
	}
	exe := strings.TrimSpace(req.Executable)
	if exe == "" || !isUsableExecutable(exe) {
		return CLITuneProbeResult{}, errors.New("mlx_lm_executable_not_found")
	}
	modelPath := strings.TrimSpace(req.ModelPath)
	if modelPath == "" {
		return CLITuneProbeResult{}, errors.New("mlx_model_path_required")
	}

	stateDir := strings.TrimSpace(req.StateDir)
	if stateDir == "" {
		tmpDir, err := os.MkdirTemp("", "inferyard-mlx-tune-*")
		if err != nil {
			return CLITuneProbeResult{}, fmt.Errorf("create temp state dir for mlx_server.py: %w", err)
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()
		stateDir = tmpDir
	}
	mat, err := embedded.MaterializeMLX(stateDir)
	if err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("materialize formal mlx_server.py: %w", err)
	}

	// Merge and validate candidate extra args strictly against the 5-flag formal MLX whitelist.
	extraTokens := mergeCLIFlags(nil, req.BaseExtraArgs, armArgs, nil, nil)
	if len(extraTokens) > 0 {
		if err := evidence.ValidateFormalMLXExtraArgs(extraTokens); err != nil {
			return CLITuneProbeResult{}, fmt.Errorf("validate formal mlx-lm extra args: %w", err)
		}
	}

	port, err := allocateLoopbackPort()
	if err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("allocate mlx-lm probe port: %w", err)
	}
	ctxSize := clampMLXContext(req.ContextSize)
	served := cmp.Or(strings.TrimSpace(req.ServedModel), filepath.Base(modelPath))

	drv, ok := engine.Lookup("mlx-lm")
	if !ok {
		return CLITuneProbeResult{}, errors.New("mlx_lm_driver_not_registered")
	}
	builder, ok := engine.As[engine.LaunchArgBuilder](drv)
	if !ok {
		return CLITuneProbeResult{}, errors.New("mlx_lm_launch_builder_unavailable")
	}

	baseLaunchArgs, err := builder.BuildLaunchArgs(engine.LaunchArgRequest{
		Executable:       exe,
		WorkingDirectory: req.WorkingDir,
		ModelPath:        modelPath,
		ServedModel:      served,
		ContextSize:      ctxSize,
		NetworkArgs:      []string{"--host", "127.0.0.1", "--port", strconv.Itoa(port)},
		System:           "Darwin",
		Backend:          "metal",
		Standalone:       false,
		ServerScriptPath: mat.FormalPath,
	})
	if err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("build mlx-lm launch args: %w", err)
	}
	launchArgs := append(baseLaunchArgs, extraTokens...)

	bootTimeout := cliDefaultBootTimeout
	if req.Options.BootTimeoutSeconds > 0 {
		bootTimeout = time.Duration(req.Options.BootTimeoutSeconds) * time.Second
	}

	return runStandardServerProbe(ctx, cliServerProbeSpec{
		EngineLabel:         "mlx-lm",
		Executable:          exe,
		WorkingDir:          req.WorkingDir,
		LaunchArgs:          launchArgs,
		Env:                 buildStandardProbeEnv(drv, nil),
		Port:                port,
		ReadyPaths:          []string{"/v1/models"},
		BootTimeout:         bootTimeout,
		ServedModel:         served,
		Use:                 req.Options.Use,
		ContextSize:         ctxSize,
		Pairs:               pairs,
		Stream:              true,
		StrictFormalMLXBody: true,
		IncludeVRAM:         false,
	})
}
