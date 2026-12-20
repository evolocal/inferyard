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

func startupStrata(cwd string, network []string, opts LocalLaunchOptions) ([]string, error) {
	if opts.PolystrataConfig == "" {
		return nil, provisioning.NewPrepError("polystrata_config_required", 2, nil)
	}
	serverPy := config.ResolveStrataServerScript(cwd)
	if serverPy == "" {
		serverPy = filepath.Join(cwd, "serve", "server.py")
	}
	args := []string{serverPy, "--engine", "strata", "--config", opts.PolystrataConfig}
	return append(args, network...), nil
}

func startupPolystrata(cwd string, network []string, opts LocalLaunchOptions) ([]string, error) {
	if opts.PolystrataConfig == "" {
		return nil, provisioning.NewPrepError("polystrata_config_required", 2, nil)
	}
	serverPy := config.ResolvePolystrataServerScript(cwd)
	if serverPy == "" {
		serverPy = filepath.Join(cwd, "serve", "server.py")
	}
	args := []string{serverPy, "--engine", "strata", "--config", opts.PolystrataConfig}
	return append(args, network...), nil
}

func startupOMLX(inst map[string]any, model string, network []string, opts LocalLaunchOptions) []string {
	exeName := strings.ToLower(pathBaseRaw(strVal(inst["executable"])))
	var args []string
	if isPythonBinaryName(exeName) {
		args = []string{"-m", "omlx.cli", "serve"}
	} else {
		args = []string{"serve"}
	}
	args = append(args, "--model-dir", model)
	if strings.TrimSpace(model) != "" {
		args = append(args, "--no-hf-cache")
	}
	args = append(args, network...)
	if opts.OMLXBasePath != "" {
		args = append(args, "--base-path", opts.OMLXBasePath)
	}
	if !opts.Standalone {
		args = append(args, "--headless", "--max-concurrent-requests", "1", "--no-cache")
	}
	return args
}

func startupLlamaCpp(model, servedModel string, contextSize int, network []string, system string, opts LocalLaunchOptions) []string {
	ngl := "99"
	if opts.Backend == "cpu" {
		ngl = "0"
	} else if opts.Standalone && system != "Darwin" {
		ngl = "auto"
	}
	args := []string{"-m", model}
	for _, p := range opts.PLEPaths {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			args = append(args, "--ple", trimmed)
		}
	}
	args = append(args, "-ngl", ngl, "-c", strconv.Itoa(contextSize))
	if opts.Standalone {
		args = append(args, "--metrics")
	} else {
		args = append(args, "-np", "1", "--metrics", "--no-context-shift")
	}
	args = append(args, "--alias", servedModel)
	return append(args, network...)
}

func startupNinfer(model, servedModel string, contextSize int, network []string, opts LocalLaunchOptions) ([]string, error) {
	if !opts.Standalone {
		return nil, provisioning.NewPrepError("local_engine_family_unsupported", 2, nil)
	}
	info := platforms.InspectNinferFile(model, "")
	hasMTP, _ := info["has_mtp"].(bool)
	args := []string{model, "--max-context", strconv.Itoa(contextSize), "--model-id", servedModel, "--kv-dtype", "int8"}
	if hasMTP {
		args = append(args, "--spec", "mtp", "--draft-tokens", "4", "--adaptive-mtp")
	}
	return append(args, network...), nil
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

func startupMLXLM(network []string, opts LocalLaunchOptions) ([]string, error) {
	exe := strings.TrimSpace(strVal(opts.Installation["executable"]))
	roots := mlxRuntimeRoots(opts.Installation)
	if opts.Standalone {
		plan := engines.ResolveMLXStandaloneServer(opts.ModelPath, exe, roots...)
		if plan.NeedsVLM && !plan.HasVLM {
			msg := fmt.Sprintf("model architecture %q requires mlx-vlm>=%s in the mlx-lm virtual environment", plan.ModelType, engines.MinMLXVLMVersion)
			return nil, &provisioning.PreparationError{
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
			return nil, mlxTiktokenRequiredErr(plan.ModelType)
		}
		mod := "mlx_lm.server"
		if plan.Module == "mlx_vlm.server" {
			mod = "mlx_vlm.server"
		}
		args := []string{"-m", mod, "--model", opts.ModelPath}
		return append(args, network...), nil
	}
	if engines.ModelNeedsTiktoken(opts.ModelPath) {
		if venvDir := engines.ResolveVenvDir(exe, roots...); venvDir != "" && !engines.HasVenvPackage(venvDir, "tiktoken") {
			modelType, _, _ := engines.ReadDirectoryModelType(opts.ModelPath)
			return nil, mlxTiktokenRequiredErr(modelType)
		}
	}
	mat, err := MaterializeFormalMLXScript(opts.StateDir)
	if err != nil {
		return nil, err
	}
	args := []string{mat.FormalPath, "--model", opts.ModelPath, "--max-model-len", strconv.Itoa(opts.ContextSize), "--served-model-name", opts.ServedModel}
	return append(args, network...), nil
}

func startupVLLM(network []string, system string, opts LocalLaunchOptions) []string {
	useEager := opts.Backend == "cpu" || system == "Darwin"
	args := []string{"-m", "vllm.entrypoints.openai.api_server", "--model", opts.ModelPath, "--max-model-len", strconv.Itoa(opts.ContextSize)}
	if !opts.Standalone {
		args = append(args, "--max-num-seqs", "1")
	}
	if useEager {
		args = append(args, "--enforce-eager")
	}
	args = append(args, "--gpu-memory-utilization", "0.40", "--served-model-name", opts.ServedModel)
	return append(args, network...)
}

func startupPythonOpenAI(family string, network []string, system string, opts LocalLaunchOptions) ([]string, error) {
	if family == "mlx-lm" {
		return startupMLXLM(network, opts)
	}
	return startupVLLM(network, system, opts), nil
}

// BuildLocalLaunchSpec constructs concrete startup arguments and argv for a local engine
// installation, matching config/local_engines/launch.py:startup for both standalone serve
// plans and non-standalone candidate configs.
func BuildLocalLaunchSpec(opts LocalLaunchOptions) (LocalLaunchSpec, error) {
	family := strVal(opts.Installation["family"])
	cwd := strVal(opts.Installation["working_directory"])
	exe := strVal(opts.Installation["executable"])
	system := normalizeHostOS(opts.System)
	network := []string{"--host", "127.0.0.1", "--port", strconv.Itoa(opts.Port)}

	var (
		args []string
		err  error
	)
	switch family {
	case "strata":
		args, err = startupStrata(cwd, network, opts)
	case "polystrata":
		args, err = startupPolystrata(cwd, network, opts)
	case "omlx":
		args = startupOMLX(opts.Installation, opts.ModelPath, network, opts)
	case "llama-cpp":
		args = startupLlamaCpp(opts.ModelPath, opts.ServedModel, opts.ContextSize, network, system, opts)
	case "ninfer":
		args, err = startupNinfer(opts.ModelPath, opts.ServedModel, opts.ContextSize, network, opts)
	case "mlx-lm", "vllm":
		args, err = startupPythonOpenAI(family, network, system, opts)
	default:
		return LocalLaunchSpec{}, provisioning.NewPrepError("local_engine_family_unsupported", 2, nil)
	}
	if err != nil {
		return LocalLaunchSpec{}, err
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
