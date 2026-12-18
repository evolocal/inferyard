package preparation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"

	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

// DisplayCommand returns a copy of argv safe to publish, or nil when any argument carries
// or may carry a credential, matching node/service_probe.py:display_command.
func DisplayCommand(argv []string) []string {
	for _, a := range argv {
		isCred, err := isCredentialArg(a)
		if err != nil || isCred {
			return nil
		}
	}
	out := make([]string, len(argv))
	copy(out, argv)
	return out
}

// SanitizeExtraArgs validates and normalizes user-supplied extra engine arguments
// under the default loopback-only policy (lanAccess=false).
func SanitizeExtraArgs(raw []string) ([]string, error) {
	return SanitizeExtraArgsWithLAN(raw, false)
}

// SanitizeExtraArgsWithLAN validates and normalizes user-supplied extra engine arguments,
// matching node/service_probe.py:sanitize_extra_args.
func SanitizeExtraArgsWithLAN(raw []string, lanAccess bool) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	if len(raw) > 32 {
		return nil, errors.New("invalid_extra_args")
	}
	cleaned := make([]string, 0, len(raw))
	for _, item := range raw {
		val := strings.TrimSpace(item)
		if val == "" || strings.ContainsAny(val, "\x00\r\n") {
			return nil, errors.New("invalid_extra_args")
		}
		isCred, err := isCredentialArg(val)
		if err != nil {
			return nil, errors.New("invalid_extra_args")
		}
		if isCred {
			return nil, errors.New("engine_credentials_forbidden")
		}
		flagName, _, _ := strings.Cut(strings.ToLower(val), "=")
		if forbiddenPortFlags[flagName] {
			return nil, errors.New("invalid_extra_args")
		}
		cleaned = append(cleaned, val)
	}
	if err := validateHostArgs(cleaned, lanAccess); err != nil {
		return nil, err
	}
	return cleaned, nil
}

func resolvePlanEndpointPort(endpoint string, override int) (int, error) {
	port := override
	if port == 0 && endpoint != "" {
		if u, err := url.Parse(endpoint); err == nil && u.Port() != "" {
			if parsed, pErr := strconv.Atoi(u.Port()); pErr == nil {
				port = parsed
			}
		}
	}
	if port < 1 || port > 65535 {
		return 0, errors.New("invalid service port")
	}
	return port, nil
}

// ApplyServiceParamsTyped applies validated runtime overrides onto a typed ServePlan copy.
func ApplyServiceParamsTyped(plan ServePlan, outDir string, params ServiceApplyParams) (ServePlan, error) {
	if len(plan.Argv) == 0 {
		return ServePlan{}, errors.New("serve plan has invalid argv")
	}
	if params.GPULayers != nil && *params.GPULayers < -1 {
		return ServePlan{}, errors.New("invalid_gpu_layers")
	}
	if params.Threads != nil && *params.Threads <= 0 {
		return ServePlan{}, errors.New("invalid_threads")
	}
	port, err := resolvePlanEndpointPort(plan.Endpoint, params.Port)
	if err != nil {
		return ServePlan{}, err
	}
	extraArgs, err := SanitizeExtraArgsWithLAN(params.ExtraArgs, params.LANAccess)
	if err != nil {
		return ServePlan{}, err
	}

	fam := strings.ToLower(strings.TrimSpace(params.Family))
	if fam == "" {
		fam = strings.ToLower(strings.TrimSpace(plan.Family))
	}
	updated := append([]string(nil), plan.Argv...)
	if fam == "mlx-lm" && (params.Formal || IsFormalMLXArgv(plan.Argv)) {
		extraArgs, err = PrepareFormalMLXExtraArgs(extraArgs)
		if err != nil {
			return ServePlan{}, err
		}
		if len(updated) > 1 {
			updated = append([]string{updated[0]}, StripFormalMLXStandaloneArgs(updated[1:])...)
		}
	}
	if fam == "" || fam == "llama-cpp" {
		if params.GPULayers != nil {
			updated = ReplaceOrAppendFlag(updated, []string{"--n-gpu-layers", "-ngl"}, "--n-gpu-layers", strconv.Itoa(*params.GPULayers))
		}
		if params.Threads != nil {
			updated = ReplaceOrAppendFlag(updated, []string{"--threads", "-t"}, "--threads", strconv.Itoa(*params.Threads))
		}
	}
	if len(extraArgs) > 0 {
		updated = MergeExtraServiceFlags(fam, updated, extraArgs)
	}

	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	if params.LANAccess {
		if fam == "polystrata" {
			updated, err = rewritePolystrataLANConfig(updated, outDir, "0.0.0.0")
			if err != nil {
				return ServePlan{}, err
			}
			hasHostFlag := false
			for _, tok := range updated[1:] {
				if tok == "--host" || tok == "-H" || strings.HasPrefix(tok, "--host=") || strings.HasPrefix(tok, "-H=") {
					hasHostFlag = true
					break
				}
			}
			if hasHostFlag {
				updated = ReplaceOrAppendFlag(updated, []string{"--host", "-H"}, "--host", "0.0.0.0")
			}
		} else {
			updated = ReplaceOrAppendFlag(updated, []string{"--host", "-H"}, "--host", "0.0.0.0")
		}
		endpoint = fmt.Sprintf("http://0.0.0.0:%d", port)
	} else {
		if err := validateHostArgs(updated[1:], false); err != nil {
			return ServePlan{}, err
		}
	}

	out := plan.Clone()
	out.Argv = updated
	out.Endpoint = endpoint
	return out, nil
}

// ApplyServiceParams applies validated runtime overrides (lan_access, gpu_layers, threads,
// extra_args) onto a serve plan copy, writing polystrata-lan-config.json inside outDir
// when needed, matching node/service_probe.py:apply_service_params.
func ApplyServiceParams(plan map[string]any, outDir string, params ServiceApplyParams) (map[string]any, error) {
	typed, err := ServePlanFromMap(plan)
	if err != nil {
		return nil, err
	}
	applied, err := ApplyServiceParamsTyped(typed, outDir, params)
	if err != nil {
		return nil, err
	}
	out := deepCopyMap(plan)
	out["argv"] = applied.Argv
	out["endpoint"] = applied.Endpoint
	return out, nil
}

// FindBinaryRuntimeReceipt locates a sibling or parent runtime-receipt.json for an engine binary,
// matching node/service_probe.py:find_binary_runtime_receipt.
func FindBinaryRuntimeReceipt(engineBinary string) string {
	parent, _ := splitRawParentBase(engineBinary)
	cands := []string{evidence.JoinRaw(parent, "runtime-receipt.json")}
	grandParent, parentName := splitRawParentBase(parent)
	if parentName == "engine" {
		cands = append(cands, evidence.JoinRaw(grandParent, "runtime-receipt.json"))
	}
	for _, cand := range cands {
		if isRegularFile(cand) {
			return cand
		}
	}
	return ""
}

// ResolveEngineDirBinary resolves the llama-server executable inside a prepared engine directory,
// matching node/service_probe.py:resolve_engine_dir_binary.
func ResolveEngineDirBinary(engineDir string) string {
	prepPath := evidence.JoinRaw(engineDir, "engine-prepare.json")
	if isRegularFile(prepPath) {
		if raw, err := os.ReadFile(prepPath); err == nil {
			var doc map[string]any
			if json.Unmarshal(raw, &doc) == nil && doc != nil {
				if rec, ok := doc["engine"].(string); ok && rec != "" && isRegularFile(rec) {
					return rec
				}
			}
		}
	}
	exeNames := []string{"llama-server", "llama-server.exe"}
	if runtime.GOOS == "windows" {
		exeNames = []string{"llama-server.exe", "llama-server"}
	}
	for _, sub := range []string{"engine", ""} {
		for _, name := range exeNames {
			cand := evidence.JoinRaw(engineDir, name)
			if sub != "" {
				cand = evidence.JoinRaw(evidence.JoinRaw(engineDir, sub), name)
			}
			if isRegularFile(cand) {
				return cand
			}
		}
	}
	return ""
}

// PrepareServicePlanTyped resolves remotenode service parameters into a typed PrepareServePlanTyped call.
func PrepareServicePlanTyped(ctx context.Context, params map[string]any, serviceDir string, port int) (ServePlan, error) {
	opts, err := buildServicePlanOptions(params, serviceDir, port)
	if err != nil {
		return ServePlan{}, err
	}
	return PrepareServePlanTyped(ctx, opts)
}

// PrepareServicePlan resolves remotenode service parameters into a PrepareServePlan call,
// matching node/service_probe.py:prepare_service_plan.
func PrepareServicePlan(ctx context.Context, params map[string]any, serviceDir string, port int) (map[string]any, error) {
	plan, err := PrepareServicePlanTyped(ctx, params, serviceDir, port)
	if err != nil {
		return nil, err
	}
	return plan.ToMap(), nil
}

func buildServicePlanOptions(params map[string]any, serviceDir string, port int) (ServePrepareOptions, error) {
	explicitInst := strVal(params["installation"])
	explicitRec := strVal(params["runtime_receipt"])
	engine := explicitInst
	if engine == "" {
		engine = strVal(params["engine_path"])
	}
	if engine == "" {
		engine = strVal(params["engine"])
	}
	enginePath := engine
	installation := ""
	runtimeReceipt := explicitRec
	if enginePath != "" {
		if explicitInst != "" || pathBaseRaw(enginePath) == "installation.json" {
			installation = enginePath
		} else if isDir(enginePath) {
			if isRegularFile(evidence.JoinRaw(enginePath, "installation.json")) {
				installation = enginePath
			} else if runtimeReceipt == "" && isRegularFile(evidence.JoinRaw(enginePath, "runtime-receipt.json")) {
				runtimeReceipt = evidence.JoinRaw(enginePath, "runtime-receipt.json")
				enginePath = ""
			} else if resolved := ResolveEngineDirBinary(enginePath); resolved != "" {
				enginePath = resolved
			} else {
				installation = enginePath
			}
		} else if runtimeReceipt == "" && isRegularFile(enginePath) {
			if found := FindBinaryRuntimeReceipt(enginePath); found != "" {
				runtimeReceipt = found
				enginePath = ""
			}
		}
	}
	modelPath := strVal(params["model_path"])
	if modelPath == "" {
		modelPath = strVal(params["model"])
	}
	ctxSize := DefaultContextSize
	if rawCtx, exists := params["context_size"]; exists && rawCtx != nil {
		if n, ok := strictInt(rawCtx); ok {
			ctxSize = int(n)
		} else {
			return ServePrepareOptions{}, provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	formal := false
	if rawFormal, exists := params["formal"]; exists && rawFormal != nil {
		b, ok := rawFormal.(bool)
		if !ok {
			return ServePrepareOptions{}, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		formal = b
	}
	if installation != "" {
		enginePath = ""
	}
	return ServePrepareOptions{
		ModelPath:          modelPath,
		ContextSize:        ctxSize,
		Port:               IntPtr(port),
		OutDir:             serviceDir,
		InstallationPath:   installation,
		EnginePath:         enginePath,
		RuntimeReceiptPath: runtimeReceipt,
		Formal:             formal,
		SkipWritePlan:      true,
	}, nil
}
