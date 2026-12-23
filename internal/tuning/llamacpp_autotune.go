package tuning

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/engine"
)

const llamaAutoTuneSourceID = "llama_cpp_auto"

var (
	llamaForbiddenOverlayFlags = map[string]bool{
		"-m":                 true,
		"--model":            true,
		"-c":                 true,
		"--ctx-size":         true,
		"--host":             true,
		"--port":             true,
		"--alias":            true,
		"--api-key":          true,
		"--ssl-key-file":     true,
		"--ssl-cert-file":    true,
		"--log-file":         true,
		"-md":                true,
		"--model-draft":      true,
		"--spec-draft-model": true,
		"--ple":              true,
		"--metrics":          true,
		"--no-context-shift": true,
		"-np":                true,
		"--parallel":         true,
	}

	llamaValidSources = map[string]bool{
		"":                true,
		"llama_cpp_auto":  true,
		"inferyard_sweep": true,
		"manual":          true,
	}

	llamaBoolFlags = map[string]bool{
		"--no-mmap":          true,
		"--metrics":          true,
		"--no-context-shift": true,
	}

	llamaFlagAliasGroups = [][]string{
		{"-fa", "--flash-attn"},
		{"-b", "--batch-size"},
		{"-ub", "--ubatch-size"},
		{"-t", "--threads"},
		{"-ngl", "--gpu-layers", "--n-gpu-layers"},
		{"-ctk", "--cache-type-k"},
		{"-ctv", "--cache-type-v"},
		{"--no-mmap"},
	}
)

func init() {
	registerCLITuneStrategy("llama-cpp", &llamaTuneStrategy{})
}

// LlamaModelFacts captures local GGUF model and host hardware facts for llama.cpp auto-tuning.
type LlamaModelFacts struct {
	ModelPath      string `json:"model_path"`
	ModelName      string `json:"model_name,omitempty"`
	Arch           string `json:"arch,omitempty"`
	ModelSizeBytes int64  `json:"model_size_bytes,omitempty"`
	Backend        string `json:"backend,omitempty"` // metal | cuda | hip | vulkan | cpu
	System         string `json:"system,omitempty"`  // Darwin | Linux | Windows
	NumCPU         int    `json:"num_cpu,omitempty"`
	TotalRAMBytes  int64  `json:"total_ram_bytes,omitempty"`
	HasDraftModel  bool   `json:"has_draft_model"`
}

// InspectLlamaModelFacts inspects a local GGUF file (summing split parts via os.Stat) and host hardware.
func InspectLlamaModelFacts(modelPath, backend, system string, baseArgs []string) (LlamaModelFacts, error) {
	p := strings.TrimSpace(modelPath)
	if p == "" {
		return LlamaModelFacts{}, errors.New("llama_model_path_required")
	}
	info, err := os.Stat(p)
	if err != nil {
		return LlamaModelFacts{}, fmt.Errorf("inspect llama.cpp model: %w", err)
	}
	if info.IsDir() {
		return LlamaModelFacts{}, errors.New("llama.cpp requires a GGUF model file, not a directory")
	}

	meta, err := config.ReadGGUFMetadata(p)
	if err != nil {
		return LlamaModelFacts{}, fmt.Errorf("read GGUF metadata: %w", err)
	}

	sys := cmp.Or(strings.TrimSpace(system), defaultHostSystem())
	be := strings.ToLower(strings.TrimSpace(backend))
	if be == "" {
		be = inferDefaultBackend("llama-cpp", sys)
	}

	return LlamaModelFacts{
		ModelPath:      p,
		ModelName:      cmp.Or(strings.TrimSpace(strOf(meta["general.name"])), stripGGUFBaseName(p)),
		Arch:           strings.TrimSpace(strOf(meta["general.architecture"])),
		ModelSizeBytes: sumGGUFSplitSize(p, info.Size()),
		Backend:        be,
		System:         sys,
		NumCPU:         detectHostNumCPU(),
		TotalRAMBytes:  detectHostTotalRAM(),
		HasDraftModel:  hasAnyArgFlag(baseArgs, "-md", "--model-draft", "--spec-draft-model", "--draft-model"),
	}, nil
}

// SanitizeLlamaTuneOverlay validates a llama.cpp auto-tune overlay, rejecting forbidden flags and paths.
func SanitizeLlamaTuneOverlay(in AutoTuneOverlay) (AutoTuneOverlay, error) {
	sanitized, err := SanitizeStrataTuneOverlay(in)
	if err != nil {
		return AutoTuneOverlay{}, err
	}
	if !llamaValidSources[sanitized.Source] {
		return AutoTuneOverlay{}, fmt.Errorf("invalid llama.cpp tune source %q", sanitized.Source)
	}
	for k, v := range sanitized.Args {
		lowFlag := strings.ToLower(strings.TrimSpace(k))
		if llamaForbiddenOverlayFlags[lowFlag] {
			return AutoTuneOverlay{}, fmt.Errorf("forbidden llama.cpp overlay flag %q", k)
		}
		if s, ok := v.(string); ok && isPathLikeOverlayValue(s) {
			return AutoTuneOverlay{}, fmt.Errorf("path-like value not allowed for llama.cpp overlay flag %q", k)
		}
	}
	return sanitized, nil
}

type llamaTuneStrategy struct{}

func (*llamaTuneStrategy) SourceID() string { return llamaAutoTuneSourceID }

func (*llamaTuneStrategy) SanitizeOverlay(ov AutoTuneOverlay) (AutoTuneOverlay, error) {
	return SanitizeLlamaTuneOverlay(ov)
}

func (*llamaTuneStrategy) Plan(ctx context.Context, req CLITuneRequest) (AutoTunePlan, []cliPlannedArm, error) {
	if ctx != nil && ctx.Err() != nil {
		return AutoTunePlan{}, nil, ctx.Err()
	}

	mode := normalizeCLITuneMode(req.Options.Mode)
	goal, err := validateCLITuneGoal("llama.cpp", req.Options.Goal)
	if err != nil {
		return AutoTunePlan{}, nil, err
	}
	use := normalizeCLITuneUse(req.Options.Use)
	roomGoal := goal == "room"

	var facts LlamaModelFacts
	var hasOverride bool
	switch f := req.FactsOverride.(type) {
	case *LlamaModelFacts:
		if f != nil {
			facts = *f
			hasOverride = true
		}
	case LlamaModelFacts:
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
			facts.Backend = cmp.Or(strings.ToLower(strings.TrimSpace(req.Backend)), inferDefaultBackend("llama-cpp", facts.System))
		}
		if !facts.HasDraftModel && hasAnyArgFlag(req.BaseExtraArgs, "-md", "--model-draft", "--spec-draft-model", "--draft-model") {
			facts.HasDraftModel = true
		}
	} else {
		if _, _, err := config.CheckFamilyPlatform("llama-cpp"); err != nil {
			code, reason := platformErrorReason("llama.cpp", err)
			return AutoTunePlan{
				Supported:         false,
				UnsupportedReason: reason,
				ErrorCode:         code,
				Mode:              mode,
				Goal:              goal,
				Use:               use,
			}, nil, nil
		}
		facts, err = InspectLlamaModelFacts(req.ModelPath, req.Backend, req.System, req.BaseExtraArgs)
		if err != nil {
			return AutoTunePlan{}, nil, err
		}
	}

	backend := strings.ToLower(strings.TrimSpace(facts.Backend))
	insufficientPreloadRAM := facts.TotalRAMBytes > 0 && facts.ModelSizeBytes > 0 && facts.TotalRAMBytes < facts.ModelSizeBytes+cliMemoryHeadroomGiB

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
			priority: llamaArmPriority(name, roomGoal),
		})
	}
	addSkip := func(name, reason string) {
		skipped = append(skipped, AutoTunePlanSkipped{Name: name, Reason: reason})
	}

	// 1. flash_attn_on (-fa on, exact): always eligible for both speed and room.
	addTry("flash_attn_on", "Enable Flash Attention for lower attention memory and faster prefill/decode", "-fa", "on", map[string]any{"-fa": "on"}, "exact")

	// 2. batch_2048 (-b 2048, exact)
	if roomGoal {
		addSkip("batch_2048", "increases prefill scratch memory (goal is save RAM)")
	} else {
		addTry("batch_2048", "Increase logical prompt batch size to 2048 for faster prefill", "-b", "2048", map[string]any{"-b": "2048"}, "exact")
	}

	// 3. ubatch_1024 (-ub 1024, exact)
	switch {
	case roomGoal:
		addSkip("ubatch_1024", "increases prefill scratch memory (goal is save RAM)")
	case backend == "cpu":
		addSkip("ubatch_1024", "GPU prefill micro-batch optimization")
	default:
		addTry("ubatch_1024", "Raise GPU physical micro-batch size to 1024 for higher prefill utilization", "-ub", "1024", map[string]any{"-ub": "1024"}, "exact")
	}

	// 4. threads_perf (-t <perfThreads>, exact)
	if facts.NumCPU < 4 {
		addSkip("threads_perf", "few CPU cores")
	} else {
		perfThreads := max(1, facts.NumCPU-1)
		if facts.NumCPU >= 6 {
			perfThreads = max(2, facts.NumCPU/2)
		}
		tStr := strconv.Itoa(perfThreads)
		addTry("threads_perf", fmt.Sprintf("Tune CPU thread count to %s performance threads", tStr), "-t", tStr, map[string]any{"-t": tStr}, "exact")
	}

	// 5. no_mmap (--no-mmap, exact)
	switch {
	case roomGoal:
		addSkip("no_mmap", "preloads full model into RAM (goal is save RAM)")
	case insufficientPreloadRAM:
		addSkip("no_mmap", "insufficient RAM to preload full model")
	default:
		addTry("no_mmap", "Disable mmap paging to preload weights directly into memory", "--no-mmap", true, map[string]any{"--no-mmap": true}, "exact")
	}

	// 6. kv_q8_0 (-fa on -ctk q8_0 -ctv q8_0, quality)
	if !req.Options.AllowLossy {
		addSkip("kv_q8_0", "requires Allow quantized tuning")
	} else {
		addTry("kv_q8_0", "Quantize K/V cache to Q8_0 with Flash Attention for lower KV memory and higher bandwidth",
			"-ctk", "q8_0", map[string]any{"-fa": "on", "-ctk": "q8_0", "-ctv": "q8_0"}, "quality")
	}

	// 7. kv_q4_0 (-fa on -ctk q4_0 -ctv q4_0, quality)
	if !req.Options.AllowLossy {
		addSkip("kv_q4_0", "requires Allow quantized tuning")
	} else {
		addTry("kv_q4_0", "Quantize K/V cache to Q4_0 with Flash Attention for maximum KV memory savings",
			"-ctk", "q4_0", map[string]any{"-fa": "on", "-ctk": "q4_0", "-ctv": "q4_0"}, "quality")
	}

	planned := applyQuickModeArmBudget(mode, eligible, &skipped)
	tryArms := extractPlanArms(planned)
	estMin := estimateCLITuneMinutes(mode, len(tryArms))
	modelLabel := cmp.Or(strings.TrimSpace(req.ServedModel), facts.ModelName, stripGGUFBaseName(facts.ModelPath))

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
			"engine_source":    llamaAutoTuneSourceID,
			"arch":             facts.Arch,
			"model_size_bytes": facts.ModelSizeBytes,
			"backend":          backend,
			"system":           facts.System,
			"num_cpu":          facts.NumCPU,
			"total_ram_bytes":  facts.TotalRAMBytes,
			"has_draft_model":  facts.HasDraftModel,
		},
	}, planned, nil
}

func llamaArmPriority(name string, roomGoal bool) int {
	if roomGoal {
		order := map[string]int{
			"kv_q4_0":       1,
			"kv_q8_0":       2,
			"flash_attn_on": 3,
			"threads_perf":  4,
			"batch_2048":    5,
			"ubatch_1024":   6,
			"no_mmap":       7,
		}
		if p, ok := order[name]; ok {
			return p
		}
		return 99
	}
	order := map[string]int{
		"flash_attn_on": 1,
		"batch_2048":    2,
		"ubatch_1024":   3,
		"kv_q8_0":       4,
		"threads_perf":  5,
		"no_mmap":       6,
		"kv_q4_0":       7,
	}
	if p, ok := order[name]; ok {
		return p
	}
	return 99
}

func (*llamaTuneStrategy) DefaultProbe(ctx context.Context, req CLITuneRequest, _ string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return CLITuneProbeResult{}, ctx.Err()
	}
	exe := strings.TrimSpace(req.Executable)
	if exe == "" || !isUsableExecutable(exe) {
		return CLITuneProbeResult{}, errors.New("llama_cpp_executable_not_found")
	}
	modelPath := strings.TrimSpace(req.ModelPath)
	if modelPath == "" {
		return CLITuneProbeResult{}, errors.New("llama_model_path_required")
	}

	port, err := allocateLoopbackPort()
	if err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("allocate llama.cpp probe port: %w", err)
	}
	ctxSize := req.ContextSize
	if ctxSize <= 0 {
		ctxSize = cliDefaultContextSize
	}
	served := cmp.Or(strings.TrimSpace(req.ServedModel), stripGGUFBaseName(modelPath))
	sys := cmp.Or(strings.TrimSpace(req.System), defaultHostSystem())
	backend := strings.ToLower(strings.TrimSpace(req.Backend))
	if backend == "" {
		backend = inferDefaultBackend("llama-cpp", sys)
	}

	drv, ok := engine.Lookup("llama-cpp")
	if !ok {
		return CLITuneProbeResult{}, errors.New("llama_cpp_driver_not_registered")
	}
	builder, ok := engine.As[engine.LaunchArgBuilder](drv)
	if !ok {
		return CLITuneProbeResult{}, errors.New("llama_cpp_launch_builder_unavailable")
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
		return CLITuneProbeResult{}, fmt.Errorf("build llama.cpp launch args: %w", err)
	}
	normalizedExtra := normalizeLlamaExtraArgs(req.BaseExtraArgs)
	launchArgs := mergeCLIFlags(baseLaunchArgs, normalizedExtra, armArgs, llamaBoolFlags, llamaFlagAliasGroups)

	bootTimeout := cliDefaultBootTimeout
	if req.Options.BootTimeoutSeconds > 0 {
		bootTimeout = time.Duration(req.Options.BootTimeoutSeconds) * time.Second
	}

	return runStandardServerProbe(ctx, cliServerProbeSpec{
		EngineLabel:        "llama.cpp",
		Executable:         exe,
		WorkingDir:         req.WorkingDir,
		LaunchArgs:         launchArgs,
		Env:                buildStandardProbeEnv(drv, nil),
		Port:               port,
		ReadyPaths:         []string{"/health", "/v1/models"},
		BootTimeout:        bootTimeout,
		ServedModel:        served,
		Use:                req.Options.Use,
		ContextSize:        ctxSize,
		Pairs:              pairs,
		Stream:             false,
		DisablePromptCache: true,
		IncludeVRAM:        backend == "cuda",
	})
}

func normalizeLlamaExtraArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for _, tok := range args {
		t := strings.TrimSpace(tok)
		switch {
		case t == "--draft-model":
			out = append(out, "-md")
		case strings.HasPrefix(t, "--draft-model="):
			out = append(out, "-md", strings.TrimPrefix(t, "--draft-model="))
		default:
			out = append(out, tok)
		}
	}
	return out
}
