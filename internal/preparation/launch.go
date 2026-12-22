package preparation

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

var hfQuantMethods = map[string]bool{
	"awq": true, "awq_marlin": true, "bitsandbytes": true, "compressed-tensors": true,
	"eetq": true, "exl2": true, "fbgemm_fp8": true, "fp8": true,
	"gptq": true, "gptq_marlin": true, "hqq": true, "marlin": true,
	"modelopt": true, "quark": true, "smoothquant": true,
}

func expandUserStatePath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"), `\`))
		}
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

// ResolveMLXStateDir resolves INFERYARD_NODE_STATE_DIR or ~/.inferyard/node.
func ResolveMLXStateDir() string {
	if configured := strings.TrimSpace(os.Getenv(stateDirEnvVar)); configured != "" {
		return expandUserStatePath(configured)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return expandUserStatePath(filepath.Join(home, ".inferyard", "node"))
	}
	return filepath.Clean(filepath.Join(os.TempDir(), "inferyard-node"))
}

// MaterializeFormalMLXScript materializes the embedded dual MLX adapter scripts under stateDir.
func MaterializeFormalMLXScript(stateDir string) (embedded.MLXMaterialized, error) {
	if resolved := strings.TrimSpace(stateDir); resolved != "" {
		return embedded.MaterializeMLX(expandUserStatePath(resolved))
	}
	return embedded.MaterializeMLX(ResolveMLXStateDir())
}

// CheckDirectoryEngineCompat verifies that directory model quantization is compatible with family on hostOS.
func CheckDirectoryEngineCompat(family, modelDir, hostOS string, hasVLLMMetal bool) error {
	entries, err := os.ReadDir(modelDir)
	if err != nil {
		return nil
	}
	var hasSt, hasBin, hasQcfg bool
	for _, entry := range entries {
		name := strings.ToLower(entry.Name())
		hasSt = hasSt || strings.HasSuffix(name, ".safetensors")
		hasBin = hasBin || (strings.HasPrefix(name, "pytorch_model") && strings.HasSuffix(name, ".bin"))
		hasQcfg = hasQcfg || name == "quantize_config.json" || name == "quantization_config.json"
	}
	var cfgData any
	if cfgPath := evidence.JoinRaw(modelDir, "config.json"); fileio.IsRegularFile(cfgPath) {
		cfgData, _ = decodeJSONValueFile(cfgPath)
	}
	qMethod := func(v any) string {
		m, _ := asMap(v)
		return strings.ToLower(strings.TrimSpace(strVal(m["quant_method"])))
	}
	isMLXQuant := func(v any) bool {
		m, ok := asMap(v)
		_, okB := strictInt(m["bits"])
		_, okG := strictInt(m["group_size"])
		return ok && qMethod(m) == "" && okB && okG
	}
	quant := ""
	if m, ok := asMap(cfgData); ok {
		if qc, q := m["quantization_config"], m["quantization"]; hfQuantMethods[qMethod(qc)] || hfQuantMethods[qMethod(q)] || hasQcfg {
			quant = "hf_quant"
		} else if hasSt && (isMLXQuant(q) || isMLXQuant(qc)) {
			quant = "mlx"
		}
	} else if hasQcfg {
		quant = "hf_quant"
	}
	if quant == "" && hasBin && !hasSt {
		quant = "pytorch_bin"
	}
	hw, _ := engine.HardwareOf(family)
	if (hw.AppleSiliconOnly && (quant == "hf_quant" || quant == "pytorch_bin")) ||
		(hw.SupportsAppleMetalVenv && quant == "mlx" && (normalizeHostOS(hostOS) != "Darwin" || !hasVLLMMetal)) {
		return provisioning.NewPrepError("directory_quant_incompatible", 2, nil)
	}
	return nil
}

func darwinConfirmedNoMetal(ctx context.Context, system string, override *bool) bool {
	if override != nil {
		return *override
	}
	return system == "Darwin" && darwinConfirmedNoMetalHost(ctx)
}

func mlxTiktokenRequiredErr(modelType string) error {
	msg := "model tokenizer requires tiktoken in the mlx-lm virtual environment; upgrade or repair the managed mlx-lm venv (for example: inferyard engine prepare-venv --family mlx-lm --upgrade --out <engine-dir> --package tiktoken)"
	return &provisioning.PreparationError{
		Reason: "tiktoken_required", Code: 2,
		Details: map[string]any{"model_type": modelType, "required_package": "tiktoken", "message": msg},
		Err:     errors.New(msg),
	}
}

func prepareMLXLaunchRequest(req *engine.LaunchArgRequest, exe string, opts LocalLaunchOptions) error {
	roots, _ := stringSliceFromAny(opts.Installation["runtime_roots"])
	if cwd := strings.TrimSpace(strVal(opts.Installation["working_directory"])); cwd != "" && !slices.Contains(roots, cwd) {
		roots = append(roots, cwd)
	}
	if opts.Standalone {
		plan := engines.ResolveMLXStandaloneServer(opts.ModelPath, strings.TrimSpace(exe), roots...)
		if plan.NeedsVLM && !plan.HasVLM {
			msg := fmt.Sprintf("model architecture %q requires mlx-vlm>=%s in the mlx-lm virtual environment", plan.ModelType, engines.MinMLXVLMVersion)
			return &provisioning.PreparationError{
				Reason: "mlx_vlm_required", Code: 2, Err: errors.New(msg),
				Details: map[string]any{
					"model_type": plan.ModelType, "required_package": "mlx-vlm",
					"min_version": engines.MinMLXVLMVersion, "installed_version": plan.VLMVersion, "message": msg,
				},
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

// BuildLocalLaunchSpec constructs concrete startup arguments and argv for a local engine installation.
func BuildLocalLaunchSpec(opts LocalLaunchOptions) (LocalLaunchSpec, error) {
	family, cwd, exe := strVal(opts.Installation["family"]), strVal(opts.Installation["working_directory"]), strVal(opts.Installation["executable"])
	system := normalizeHostOS(opts.System)
	drv, ok := engine.Lookup(family)
	builder, okB := drv.(engine.LaunchArgBuilder)
	if !ok || !okB {
		return LocalLaunchSpec{}, provisioning.NewPrepError("local_engine_family_unsupported", 2, nil)
	}
	exeLow := strings.ToLower(pathBaseRaw(exe))
	req := engine.LaunchArgRequest{
		Executable: exe, WorkingDirectory: cwd, ModelPath: opts.ModelPath, ServedModel: opts.ServedModel,
		ContextSize: opts.ContextSize, NetworkArgs: []string{"--host", "127.0.0.1", "--port", strconv.Itoa(opts.Port)},
		System: system, Backend: opts.Backend, Standalone: opts.Standalone, RuntimeConfig: opts.PolystrataConfig,
		PLEPaths: opts.PLEPaths, OMLXBasePath: opts.OMLXBasePath,
		ExecutableIsPython: strings.HasPrefix(exeLow, "python") && !strings.Contains(exeLow, "config"),
		VLLMEager:          opts.Backend == "cpu" || system == "Darwin",
	}
	switch drv.ID() {
	case "strata":
		req.ServerScriptPath = config.ResolveStrataServerScript(cwd)
	case "polystrata":
		req.ServerScriptPath = config.ResolvePolystrataServerScript(cwd)
	case "ninfer":
		if opts.Standalone {
			req.HasMTP, _ = platforms.InspectNinferFile(opts.ModelPath, "")["has_mtp"].(bool)
		}
	case "mlx-lm":
		if err := prepareMLXLaunchRequest(&req, exe, opts); err != nil {
			return LocalLaunchSpec{}, err
		}
	}
	args, err := builder.BuildLaunchArgs(req)
	if err != nil {
		return LocalLaunchSpec{}, wrapPrepError(err)
	}
	var argv []string
	if exe != "" {
		argv = append([]string{exe}, args...)
	}
	return LocalLaunchSpec{Executable: exe, StartupArgs: args, Argv: argv, WorkingDirectory: cwd}, nil
}

// FastStartEnvDefaults returns default launch environment variables declared by the engine driver.
func FastStartEnvDefaults(family string) map[string]string {
	if drv, ok := engine.Lookup(family); ok {
		if hook, ok := engine.As[engine.EnvHookProvider](drv); ok {
			if env := hook.DefaultLaunchEnv(); len(env) > 0 {
				return maps.Clone(env)
			}
		}
	}
	return nil
}

func envKeyMatch(a, b string, ci bool) bool {
	if ci {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func applyFastStartEnvDefaultsMode(family string, env map[string]string, ci bool) map[string]string {
	defaults := FastStartEnvDefaults(family)
	if len(defaults) == 0 {
		return env
	}
	if env == nil {
		env = make(map[string]string, len(defaults))
	}
	for k, v := range defaults {
		matchedKey, hasVal := "", false
		for ek, ev := range env {
			if envKeyMatch(ek, k, ci) {
				matchedKey = ek
				if strings.TrimSpace(ev) != "" {
					hasVal = true
					break
				}
			}
		}
		if !hasVal {
			env[firstNonEmpty(matchedKey, k)] = v
		}
	}
	return env
}

// ApplyFastStartEnvDefaults inserts FastStartEnvDefaults(family) when no non-blank key is set.
func ApplyFastStartEnvDefaults(family string, env map[string]string) map[string]string {
	return applyFastStartEnvDefaultsMode(family, env, runtime.GOOS == "windows")
}

func applyFastStartEnvSliceMode(family string, env []string, ci bool) ([]string, bool) {
	defaults := FastStartEnvDefaults(family)
	if len(defaults) == 0 {
		return env, false
	}
	keys := make([]string, 0, len(defaults))
	for k := range defaults {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		lastIdx := -1
		for i, pair := range env {
			if ek, _, ok := strings.Cut(pair, "="); ok && envKeyMatch(ek, k, ci) {
				lastIdx = i
			}
		}
		if lastIdx >= 0 {
			ek, cur, _ := strings.Cut(env[lastIdx], "=")
			if strings.TrimSpace(cur) != "" {
				continue
			}
			if out == nil {
				out = slices.Clone(env)
			}
			out[lastIdx] = ek + "=" + defaults[k]
			continue
		}
		if out == nil {
			out = slices.Clone(env)
		}
		out = append(out, k+"="+defaults[k])
	}
	if out == nil {
		return env, false
	}
	return out, true
}

// ApplyFastStartEnvSlice fills blank or missing FastStartEnvDefaults entries in a KEY=VALUE slice.
func ApplyFastStartEnvSlice(family string, env []string) ([]string, bool) {
	return applyFastStartEnvSliceMode(family, env, runtime.GOOS == "windows")
}
