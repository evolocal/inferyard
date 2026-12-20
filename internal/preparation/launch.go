package preparation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

var hfQuantMethods = map[string]bool{
	"awq":                true,
	"awq_marlin":         true,
	"bitsandbytes":       true,
	"compressed-tensors": true,
	"eetq":               true,
	"exl2":               true,
	"fbgemm_fp8":         true,
	"fp8":                true,
	"gptq":               true,
	"gptq_marlin":        true,
	"hqq":                true,
	"marlin":             true,
	"modelopt":           true,
	"quark":              true,
	"smoothquant":        true,
}

func expandUserStatePath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

// ResolveMLXStateDir resolves the runtime state directory used for materializing
// embedded MLX scripts, matching INFERYARD_NODE_STATE_DIR or ~/.inferyard/node.
func ResolveMLXStateDir() string {
	if configured := strings.TrimSpace(os.Getenv(stateDirEnvVar)); configured != "" {
		return expandUserStatePath(configured)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return expandUserStatePath(filepath.Join(home, ".inferyard", "node"))
	}
	return filepath.Clean(filepath.Join(os.TempDir(), "inferyard-node"))
}

// MaterializeFormalMLXScript materializes the embedded dual MLX adapter scripts
// under stateDir (defaulting to ResolveMLXStateDir when blank).
func MaterializeFormalMLXScript(stateDir string) (embedded.MLXMaterialized, error) {
	resolved := strings.TrimSpace(stateDir)
	if resolved == "" {
		resolved = ResolveMLXStateDir()
	} else {
		resolved = expandUserStatePath(resolved)
	}
	return embedded.MaterializeMLX(resolved)
}

func decodeJSONValueFile(path string) (any, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return val, true
}

func quantMethodOf(section any) string {
	m, ok := section.(map[string]any)
	if !ok || m == nil {
		return ""
	}
	qm, ok := m["quant_method"].(string)
	if !ok {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(qm))
}

func isMLXQuantSection(section any) bool {
	m, ok := section.(map[string]any)
	if !ok || m == nil || quantMethodOf(m) != "" {
		return false
	}
	_, okBits := strictInt(m["bits"])
	_, okGroup := strictInt(m["group_size"])
	return okBits && okGroup
}

func classifyDirectoryQuant(data any, hasSafetensors, hasPytorchBin, hasQuantizeConfig bool) string {
	if m, ok := data.(map[string]any); ok && m != nil {
		qc, q := m["quantization_config"], m["quantization"]
		if hfQuantMethods[quantMethodOf(qc)] || hfQuantMethods[quantMethodOf(q)] {
			return "hf_quant"
		}
		if hasQuantizeConfig {
			return "hf_quant"
		}
		if hasSafetensors && (isMLXQuantSection(q) || isMLXQuantSection(qc)) {
			return "mlx"
		}
	} else if hasQuantizeConfig {
		return "hf_quant"
	}
	if hasPytorchBin && !hasSafetensors {
		return "pytorch_bin"
	}
	return ""
}

func scanDirectoryWeightFlags(modelDir string) (hasSt, hasBin, hasQcfg, ok bool) {
	entries, err := os.ReadDir(modelDir)
	if err != nil {
		return false, false, false, false
	}
	for _, entry := range entries {
		name := strings.ToLower(entry.Name())
		if strings.HasSuffix(name, ".safetensors") {
			hasSt = true
		}
		if strings.HasPrefix(name, "pytorch_model") && strings.HasSuffix(name, ".bin") {
			hasBin = true
		}
		if name == "quantize_config.json" || name == "quantization_config.json" {
			hasQcfg = true
		}
	}
	return hasSt, hasBin, hasQcfg, true
}

// CheckDirectoryEngineCompat verifies that directory model weight quantization is compatible
// with the requested local engine family on hostOS, matching serve_plan.py:_check_directory_engine_compat.
func CheckDirectoryEngineCompat(family, modelDir string, hostOS string, hasVLLMMetal bool) error {
	hasSt, hasBin, hasQcfg, ok := scanDirectoryWeightFlags(modelDir)
	if !ok {
		return nil
	}
	var cfgData any
	cfgPath := evidence.JoinRaw(modelDir, "config.json")
	if isRegularFile(cfgPath) {
		if decoded, decOK := decodeJSONValueFile(cfgPath); decOK {
			cfgData = decoded
		}
	}
	quant := classifyDirectoryQuant(cfgData, hasSt, hasBin, hasQcfg)
	if (family == "mlx-lm" || family == "omlx") && (quant == "hf_quant" || quant == "pytorch_bin") {
		return provisioning.NewPrepError("directory_quant_incompatible", 2, nil)
	}
	if family == "vllm" && quant == "mlx" {
		if normalizeHostOS(hostOS) != "Darwin" || !hasVLLMMetal {
			return provisioning.NewPrepError("directory_quant_incompatible", 2, nil)
		}
	}
	return nil
}

func darwinConfirmedNoMetal(ctx context.Context, system string, override *bool) bool {
	if override != nil {
		return *override
	}
	if system != "Darwin" {
		return false
	}
	return darwinConfirmedNoMetalHost(ctx)
}

func prepareLaunchArgRequest(family, exe, cwd, system string, network []string, opts LocalLaunchOptions) (engine.LaunchArgRequest, error) {
	req := engine.LaunchArgRequest{
		Executable:         exe,
		WorkingDirectory:   cwd,
		ModelPath:          opts.ModelPath,
		ServedModel:        opts.ServedModel,
		ContextSize:        opts.ContextSize,
		NetworkArgs:        network,
		System:             system,
		Backend:            opts.Backend,
		Standalone:         opts.Standalone,
		RuntimeConfig:      opts.PolystrataConfig,
		PLEPaths:           opts.PLEPaths,
		OMLXBasePath:       opts.OMLXBasePath,
		ExecutableIsPython: isPythonBinaryName(strings.ToLower(pathBaseRaw(exe))),
		VLLMEager:          opts.Backend == "cpu" || system == "Darwin",
	}
	switch family {
	case "strata":
		req.ServerScriptPath = config.ResolveStrataServerScript(cwd)
	case "polystrata":
		req.ServerScriptPath = config.ResolvePolystrataServerScript(cwd)
	case "ninfer":
		if opts.Standalone {
			info := platforms.InspectNinferFile(opts.ModelPath, "")
			req.HasMTP, _ = info["has_mtp"].(bool)
		}
	case "mlx-lm":
		if err := prepareMLXLaunchRequest(&req, exe, opts); err != nil {
			return engine.LaunchArgRequest{}, err
		}
	}
	return req, nil
}

func mlxRuntimeRoots(inst map[string]any) []string {
	roots, _ := stringSliceFromAny(inst["runtime_roots"])
	if cwd := strings.TrimSpace(strVal(inst["working_directory"])); cwd != "" && !slices.Contains(roots, cwd) {
		roots = append(roots, cwd)
	}
	return roots
}

func mlxTiktokenRequiredErr(modelType string) error {
	msg := "model tokenizer requires tiktoken in the mlx-lm virtual environment; upgrade or repair the managed mlx-lm venv (for example: inferyard engine prepare-venv --family mlx-lm --upgrade --out <engine-dir> --package tiktoken)"
	return &provisioning.PreparationError{
		Reason: "tiktoken_required",
		Code:   2,
		Details: map[string]any{
			"model_type":       modelType,
			"required_package": "tiktoken",
			"message":          msg,
		},
		Err: errors.New(msg),
	}
}

func prepareMLXLaunchRequest(req *engine.LaunchArgRequest, exe string, opts LocalLaunchOptions) error {
	roots := mlxRuntimeRoots(opts.Installation)
	if opts.Standalone {
		plan := engines.ResolveMLXStandaloneServer(opts.ModelPath, strings.TrimSpace(exe), roots...)
		if plan.NeedsVLM && !plan.HasVLM {
			msg := fmt.Sprintf("model architecture %q requires mlx-vlm>=%s in the mlx-lm virtual environment", plan.ModelType, engines.MinMLXVLMVersion)
			return &provisioning.PreparationError{
				Reason: "mlx_vlm_required",
				Code:   2,
				Details: map[string]any{
					"model_type":        plan.ModelType,
					"required_package":  "mlx-vlm",
					"min_version":       engines.MinMLXVLMVersion,
					"installed_version": plan.VLMVersion,
					"message":           msg,
				},
				Err: errors.New(msg),
			}
		}
		if plan.NeedsTiktoken && plan.HasVenv && !plan.HasTiktoken {
			return mlxTiktokenRequiredErr(plan.ModelType)
		}
		req.UseMLXVLM = plan.Module == "mlx_vlm.server"
		return nil
	}
	if engines.ModelNeedsTiktoken(opts.ModelPath) {
		if venvDir := engines.ResolveVenvDir(strings.TrimSpace(exe), roots...); venvDir != "" && !engines.HasVenvPackage(venvDir, "tiktoken") {
			modelType, _, _ := engines.ReadDirectoryModelType(opts.ModelPath)
			return mlxTiktokenRequiredErr(modelType)
		}
	}
	mat, err := MaterializeFormalMLXScript(opts.StateDir)
	if err != nil {
		return err
	}
	req.ServerScriptPath = mat.FormalPath
	return nil
}

// BuildLocalLaunchSpec constructs concrete startup arguments and argv for a local engine
// installation, delegating family-specific argv assembly to the registered engine driver.
func BuildLocalLaunchSpec(opts LocalLaunchOptions) (LocalLaunchSpec, error) {
	family := strVal(opts.Installation["family"])
	cwd := strVal(opts.Installation["working_directory"])
	exe := strVal(opts.Installation["executable"])
	system := normalizeHostOS(opts.System)
	network := []string{"--host", "127.0.0.1", "--port", strconv.Itoa(opts.Port)}

	drv, ok := engine.Lookup(family)
	if !ok {
		return LocalLaunchSpec{}, provisioning.NewPrepError("local_engine_family_unsupported", 2, nil)
	}
	builder, ok := drv.(engine.LaunchArgBuilder)
	if !ok {
		return LocalLaunchSpec{}, provisioning.NewPrepError("local_engine_family_unsupported", 2, nil)
	}
	req, err := prepareLaunchArgRequest(drv.ID(), exe, cwd, system, network, opts)
	if err != nil {
		return LocalLaunchSpec{}, err
	}
	args, err := builder.BuildLaunchArgs(req)
	if err != nil {
		var prepErr *provisioning.PreparationError
		if errors.As(err, &prepErr) {
			return LocalLaunchSpec{}, err
		}
		return LocalLaunchSpec{}, provisioning.NewPrepError(err.Error(), 2, nil)
	}
	var argv []string
	if exe != "" {
		argv = make([]string, 0, 1+len(args))
		argv = append(argv, exe)
		argv = append(argv, args...)
	}
	return LocalLaunchSpec{
		Executable:       exe,
		StartupArgs:      args,
		Argv:             argv,
		WorkingDirectory: cwd,
	}, nil
}
