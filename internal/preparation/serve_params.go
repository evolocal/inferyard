package preparation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/provisioning"
)

type replaceableFlagSpec struct {
	names     []string
	canonical string
}

var (
	forbiddenCredentialFlags = map[string]bool{
		"--api-key": true, "--api_key": true, "--api-key-file": true, "-k": true,
		"--password": true, "--token": true, "--auth-token": true, "--bearer-token": true, "-hft": true, "--hf-token": true,
	}
	forbiddenPortFlags = map[string]bool{
		"--port": true, "-p": true, "-c": true, "--ctx-size": true, "--context-length": true, "--max-model-len": true,
	}
	replaceableSpecs = map[string][]replaceableFlagSpec{
		"llama-cpp": {
			{[]string{"--n-gpu-layers", "-ngl", "--gpu-layers"}, "--n-gpu-layers"},
			{[]string{"--threads", "-t"}, "--threads"},
			{[]string{"--flash-attn", "-fa"}, "-fa"},
			{[]string{"--cache-type-k", "-ctk"}, "-ctk"},
			{[]string{"--cache-type-v", "-ctv"}, "-ctv"},
			{[]string{"--parallel", "-np"}, "-np"},
			{[]string{"-b", "--batch-size"}, "-b"},
			{[]string{"-ub", "--ubatch-size"}, "-ub"},
			{[]string{"--spec-draft-n-max", "--draft-max", "--draft-n", "--draft"}, "--spec-draft-n-max"},
			{[]string{"--ple", "--shard"}, "--ple"},
		},
		"vllm": {
			{[]string{"--gpu-memory-utilization"}, "--gpu-memory-utilization"},
			{[]string{"--tensor-parallel-size", "-tp"}, "--tensor-parallel-size"},
			{[]string{"--kv-cache-dtype"}, "--kv-cache-dtype"},
			{[]string{"--max-num-seqs"}, "--max-num-seqs"},
		},
		"mlx-lm": {
			{[]string{"--max-tokens"}, "--max-tokens"}, {[]string{"--kv-bits"}, "--kv-bits"},
			{[]string{"--kv-group-size"}, "--kv-group-size"}, {[]string{"--quantized-kv-start"}, "--quantized-kv-start"},
			{[]string{"--prefill-step-size"}, "--prefill-step-size"}, {[]string{"--max-kv-size"}, "--max-kv-size"},
		},
		"omlx": {
			{[]string{"--max-concurrent-requests"}, "--max-concurrent-requests"}, {[]string{"--memory-guard"}, "--memory-guard"},
			{[]string{"--memory-guard-gb"}, "--memory-guard-gb"}, {[]string{"--hot-cache-max-size"}, "--hot-cache-max-size"},
			{[]string{"--paged-ssd-cache-max-size"}, "--paged-ssd-cache-max-size"},
			{[]string{"--paged-ssd-cache-dir"}, "--paged-ssd-cache-dir"}, {[]string{"--base-path"}, "--base-path"},
		},
		"splash": {
			{[]string{"--max-context"}, "--max-context"},
			{[]string{"--host"}, "--host"},
			{[]string{"--port"}, "--port"},
			{[]string{"--model"}, "--model"},
			{[]string{"--model-dir"}, "--model-dir"},
			{[]string{"--served-model-name"}, "--served-model-name"},
			{[]string{"--kv-format"}, "--kv-format"},
			{[]string{"--state-format"}, "--state-format"},
			{[]string{"--cached-states"}, "--cached-states"},
			{[]string{"--activations"}, "--activations"},
			{[]string{"--weights"}, "--weights"},
			{[]string{"--verify-rows"}, "--verify-rows"},
			{[]string{"--max-memory"}, "--max-memory"},
			{[]string{"--max-concurrent-requests"}, "--max-concurrent-requests"},
			{[]string{"--reasoning-effort"}, "--reasoning-effort"},
			{[]string{"--default-reasoning-effort"}, "--default-reasoning-effort"},
			{[]string{"--gpu-share"}, "--gpu-share"},
			{[]string{"--idle-release"}, "--idle-release"},
			{[]string{"--max-cache-disk"}, "--max-cache-disk"},
			{[]string{"--ple-memory"}, "--ple-memory"},
			{[]string{"--expert-memory"}, "--expert-memory"},
			{[]string{"--draft-model"}, "--draft-model"},
			{[]string{"--mmproj"}, "--mmproj"},
		},
	}
)

func isCredentialArg(val string) (bool, error) {
	key, eqVal, hasEq := strings.Cut(strings.ToLower(val), "=")
	if forbiddenCredentialFlags[key] || strings.HasPrefix(key, "sk-") || strings.HasPrefix(eqVal, "sk-") {
		return true, nil
	}
	cands := []string{val}
	if hasEq {
		_, rhs, _ := strings.Cut(val, "=")
		cands = []string{rhs, val}
	}
	var parseErr error
	for _, c := range cands {
		if !strings.Contains(c, "://") {
			continue
		}
		u, err := url.Parse(c)
		if err != nil {
			parseErr = err
			continue
		}
		if u.User != nil {
			if pw, hasPw := u.User.Password(); u.User.Username() != "" || (hasPw && pw != "") {
				return true, nil
			}
		}
		return false, nil
	}
	return false, parseErr
}

func validateHostArgs(args []string, lanAccess bool) error {
	if lanAccess {
		return nil
	}
	isLoopback := func(h string) bool { return strings.Trim(strings.ToLower(strings.TrimSpace(h)), "[]") == "127.0.0.1" }
	for i := 0; i < len(args); i++ {
		if tok := args[i]; tok == "--host" || tok == "-H" {
			if i+1 >= len(args) || !isLoopback(args[i+1]) {
				return errors.New("engine_host_not_loopback")
			}
			i++
		} else if key, val, hasEq := strings.Cut(tok, "="); hasEq && (key == "--host" || key == "-H") && !isLoopback(val) {
			return errors.New("engine_host_not_loopback")
		}
	}
	return nil
}

// DisplayCommand returns a copy of argv safe to publish, or nil when any argument may carry a credential.
func DisplayCommand(argv []string) []string {
	for _, a := range argv {
		if isCred, err := isCredentialArg(a); err != nil || isCred {
			return nil
		}
	}
	return append([]string(nil), argv...)
}

// SanitizeExtraArgs validates user-supplied extra engine arguments under loopback-only policy.
func SanitizeExtraArgs(raw []string) ([]string, error) { return SanitizeExtraArgsWithLAN(raw, false) }

// SanitizeExtraArgsWithLAN validates and normalizes user-supplied extra engine arguments.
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
		if isCred, err := isCredentialArg(val); err != nil {
			return nil, errors.New("invalid_extra_args")
		} else if isCred {
			return nil, errors.New("engine_credentials_forbidden")
		}
		if flagName, _, _ := strings.Cut(strings.ToLower(val), "="); forbiddenPortFlags[flagName] {
			return nil, errors.New("invalid_extra_args")
		}
		cleaned = append(cleaned, val)
	}
	return cleaned, validateHostArgs(cleaned, lanAccess)
}

func isValueToken(tok string) bool {
	return !strings.HasPrefix(tok, "-") || (len(tok) >= 2 && tok[1] >= '0' && tok[1] <= '9')
}

// rewriteStartupOption removes or replaces all occurrences of names in args (0-based).
// When replacement is non-empty (e.g. flag, value), replaces first match or appends at end.
func rewriteStartupOption(args, names []string, replacement ...string) []string {
	out := make([]string, 0, len(args)+len(replacement))
	replaced := false
	for i := 0; i < len(args); {
		key, _, hasEq := strings.Cut(args[i], "=")
		if slices.Contains(names, args[i]) || (hasEq && slices.Contains(names, key)) {
			if !replaced && len(replacement) > 0 {
				out = append(out, replacement...)
				replaced = true
			}
			if hasEq {
				i++
			} else {
				i += min(2, len(args)-i)
			}
			continue
		}
		out = append(out, args[i])
		i++
	}
	if !replaced && len(replacement) > 0 {
		out = append(out, replacement...)
	}
	return out
}

func startupOptionValue(args, names []string) (string, bool) {
	for i, tok := range args {
		if opt, inline, hasEq := strings.Cut(tok, "="); slices.Contains(names, opt) {
			if hasEq {
				return inline, true
			}
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		}
	}
	return "", false
}

// ReplaceOrAppendFlag replaces an existing CLI flag in argv[1:] or appends flag+value.
func ReplaceOrAppendFlag(argv, names []string, flag, value string) []string {
	if len(argv) == 0 {
		return []string{flag, value}
	}
	return append([]string{argv[0]}, rewriteStartupOption(argv[1:], names, flag, value)...)
}

// MergeExtraServiceFlags merges extraArgs into argv, replacing known single-value engine flags in place.
func MergeExtraServiceFlags(family string, argv, extraArgs []string) []string {
	fam := firstNonEmpty(strings.ToLower(strings.TrimSpace(family)), "llama-cpp")
	specs, updated := replaceableSpecs[fam], append([]string(nil), argv...)
	var passthrough []string
	for i := 0; i < len(extraArgs); {
		tok, replaced := extraArgs[i], false
		for _, spec := range specs {
			if slices.Contains(spec.names, tok) && i+1 < len(extraArgs) && isValueToken(extraArgs[i+1]) {
				updated, i, replaced = ReplaceOrAppendFlag(updated, spec.names, spec.canonical, extraArgs[i+1]), i+2, true
				break
			}
			if key, val, hasEq := strings.Cut(tok, "="); hasEq && slices.Contains(spec.names, key) {
				updated, i, replaced = ReplaceOrAppendFlag(updated, spec.names, spec.canonical, val), i+1, true
				break
			}
		}
		if !replaced {
			passthrough, i = append(passthrough, tok), i+1
		}
	}
	return append(updated, passthrough...)
}

func formalMLXScriptPathInStartupArgs(args []string) (string, bool) {
	for _, raw := range args {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "-") {
			if tok == "-m" {
				return "", false
			}
			continue
		}
		norm := strings.ReplaceAll(tok, "\\", "/")
		if norm == "mlx_server.py" || strings.HasSuffix(norm, "/mlx_server.py") {
			return tok, true
		}
		return "", false
	}
	return "", false
}

// FormalMLXScriptPath extracts the embedded formal mlx_server.py script path from argv.
func FormalMLXScriptPath(argv []string) (string, bool) {
	if len(argv) < 2 {
		return "", false
	}
	return formalMLXScriptPathInStartupArgs(argv[1:])
}

func IsFormalMLXArgv(argv []string) bool { _, ok := FormalMLXScriptPath(argv); return ok }
func IsFormalMLXStartupArgs(args []string) bool {
	_, ok := formalMLXScriptPathInStartupArgs(args)
	return ok
}

// StripFormalMLXStandaloneArgs removes standalone mlx_lm.server-only flags (e.g. --max-tokens).
func StripFormalMLXStandaloneArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		flag, _, hasEq := strings.Cut(strings.TrimSpace(args[i]), "=")
		if strings.HasPrefix(flag, "--") && strings.ReplaceAll(strings.ToLower(flag), "_", "-") == "--max-tokens" {
			if !hasEq && i+1 < len(args) && isValueToken(strings.TrimSpace(args[i+1])) {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// PrepareFormalMLXExtraArgs strips standalone-only flags and validates the formal mlx-lm whitelist.
func PrepareFormalMLXExtraArgs(args []string) ([]string, error) {
	stripped := StripFormalMLXStandaloneArgs(args)
	if len(stripped) == 0 {
		return nil, nil
	}
	return stripped, wrapPrepError(evidence.ValidateFormalMLXExtraArgs(stripped))
}

func rewritePolystrataLANConfig(argv []string, outDir, targetHost string) ([]string, error) {
	if len(argv) < 2 {
		return argv, nil
	}
	rest := argv[1:]
	for idx, tok := range rest {
		inline := strings.HasPrefix(tok, "--config=")
		if !inline && tok != "--config" {
			continue
		}
		srcRaw := ""
		if inline {
			_, srcRaw, _ = strings.Cut(tok, "=")
		} else if idx+1 < len(rest) {
			srcRaw = rest[idx+1]
		}
		if trimmed := strings.TrimSpace(srcRaw); trimmed == "" || !fileio.IsRegularFile(trimmed) {
			return argv, nil
		} else if decoded, ok := decodeJSONValueFile(trimmed); !ok {
			return nil, errors.New("invalid polystrata config")
		} else if doc, ok := asMap(decoded); !ok {
			return argv, nil
		} else {
			doc["host"] = targetHost
			dst, err := writeAtomicJSON(context.Background(), outDir, "polystrata-lan-config.json", doc)
			if err != nil {
				return nil, err
			}
			newRest := append([]string(nil), rest...)
			if inline {
				newRest[idx] = "--config=" + dst
			} else {
				newRest[idx+1] = dst
			}
			return append([]string{argv[0]}, newRest...), nil
		}
	}
	return argv, nil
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
	port := params.Port
	if port == 0 && plan.Endpoint != "" {
		if u, err := url.Parse(plan.Endpoint); err == nil && u.Port() != "" {
			if p, pErr := strconv.Atoi(u.Port()); pErr == nil {
				port = p
			}
		}
	}
	if port < 1 || port > 65535 {
		return ServePlan{}, errors.New("invalid service port")
	}
	extraArgs, err := SanitizeExtraArgsWithLAN(params.ExtraArgs, params.LANAccess)
	if err != nil {
		return ServePlan{}, err
	}
	fam := firstNonEmpty(strings.ToLower(strings.TrimSpace(params.Family)), strings.ToLower(strings.TrimSpace(plan.Family)))
	updated := append([]string(nil), plan.Argv...)
	if caps, ok := engine.CapabilitiesOf(fam); ok && caps.SupportsFormalMode && (params.Formal || IsFormalMLXArgv(plan.Argv)) {
		if extraArgs, err = PrepareFormalMLXExtraArgs(extraArgs); err != nil {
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
		if isStrataFamily(fam) {
			if updated, err = rewritePolystrataLANConfig(updated, outDir, "0.0.0.0"); err != nil {
				return ServePlan{}, err
			}
			if _, hasHost := startupOptionValue(updated[1:], []string{"--host", "-H"}); hasHost {
				updated = ReplaceOrAppendFlag(updated, []string{"--host", "-H"}, "--host", "0.0.0.0")
			}
		} else {
			updated = ReplaceOrAppendFlag(updated, []string{"--host", "-H"}, "--host", "0.0.0.0")
		}
		endpoint = fmt.Sprintf("http://0.0.0.0:%d", port)
	} else if err := validateHostArgs(updated[1:], false); err != nil {
		return ServePlan{}, err
	}
	out := plan.Clone()
	out.Argv, out.Endpoint = updated, endpoint
	return out, nil
}

// ApplyServiceParams applies validated runtime overrides onto a map serve plan copy.
func ApplyServiceParams(plan map[string]any, outDir string, params ServiceApplyParams) (map[string]any, error) {
	argv, ok := stringSliceFromAny(plan["argv"])
	if plan == nil || !ok || len(argv) == 0 {
		return nil, errors.New("serve plan has invalid argv")
	}
	applied, err := ApplyServiceParamsTyped(ServePlan{Argv: argv, Endpoint: strVal(plan["endpoint"]), Family: strVal(plan["family"])}, outDir, params)
	if err != nil {
		return nil, err
	}
	out := deepCopyMap(plan)
	out["argv"], out["endpoint"] = applied.Argv, applied.Endpoint
	return out, nil
}

// FindBinaryRuntimeReceipt locates a sibling or parent runtime-receipt.json for an engine binary.
func FindBinaryRuntimeReceipt(engineBinary string) string {
	parent, _ := splitRawParentBase(engineBinary)
	cands := []string{evidence.JoinRaw(parent, "runtime-receipt.json")}
	if gp, name := splitRawParentBase(parent); name == "engine" {
		cands = append(cands, evidence.JoinRaw(gp, "runtime-receipt.json"))
	}
	for _, cand := range cands {
		if fileio.IsRegularFile(cand) {
			return cand
		}
	}
	return ""
}

// ResolveEngineDirBinary resolves the serve executable inside a prepared direct-binary engine directory.
func ResolveEngineDirBinary(engineDir string) string {
	if raw, err := os.ReadFile(evidence.JoinRaw(engineDir, "engine-prepare.json")); err == nil {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil && strVal(doc["engine"]) != "" && fileio.IsRegularFile(strVal(doc["engine"])) {
			return strVal(doc["engine"])
		}
	}
	isSplashLayout := fileio.IsRegularFile(evidence.JoinRaw(evidence.JoinRaw(engineDir, "install"), "launcher.py"))
	var exeNames []string
	seen := map[string]bool{}
	for _, id := range engine.IDsByStrategy(engine.UpdateStrategyDirectBinary) {
		det, ok := engine.DetectionOf(id)
		if !ok {
			continue
		}
		names := slices.Clone(det.ServeBinaryNames)
		if runtime.GOOS == "windows" {
			slices.Reverse(names)
		}
		for _, name := range names {
			if !seen[name] {
				seen[name] = true
				exeNames = append(exeNames, name)
			}
		}
	}
	for _, base := range []string{engineDir, evidence.JoinRaw(engineDir, "engine")} {
		if isSplashLayout && base != engineDir {
			continue
		}
		for _, name := range exeNames {
			if cand := evidence.JoinRaw(base, name); fileio.IsRegularFile(cand) {
				return cand
			}
		}
	}
	return ""
}

// PrepareServicePlanTyped resolves remotenode service parameters into PrepareServePlanTyped.
func PrepareServicePlanTyped(ctx context.Context, params map[string]any, serviceDir string, port int) (ServePlan, error) {
	explicitInst, explicitRec := strVal(params["installation"]), strVal(params["runtime_receipt"])
	enginePath := firstNonEmpty(explicitInst, strVal(params["engine_path"]), strVal(params["engine"]))
	installation, runtimeReceipt := "", explicitRec
	if enginePath != "" {
		switch {
		case explicitInst != "" || pathBaseRaw(enginePath) == "installation.json":
			installation = enginePath
		case fileio.IsDir(enginePath):
			if fileio.IsRegularFile(evidence.JoinRaw(enginePath, "installation.json")) {
				installation = enginePath
			} else if runtimeReceipt == "" && fileio.IsRegularFile(evidence.JoinRaw(enginePath, "runtime-receipt.json")) {
				runtimeReceipt, enginePath = evidence.JoinRaw(enginePath, "runtime-receipt.json"), ""
			} else if resolved := ResolveEngineDirBinary(enginePath); resolved != "" {
				enginePath = resolved
			} else {
				installation = enginePath
			}
		case runtimeReceipt == "" && fileio.IsRegularFile(enginePath):
			if found := FindBinaryRuntimeReceipt(enginePath); found != "" {
				runtimeReceipt, enginePath = found, ""
			}
		}
	}
	modelPath := firstNonEmpty(strVal(params["model_path"]), strVal(params["model"]))
	ctxSize := DefaultContextSize
	if rawCtx, exists := params["context_size"]; exists && rawCtx != nil {
		n, ok := strictInt(rawCtx)
		if !ok {
			return ServePlan{}, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		ctxSize = int(n)
	}
	formal := false
	if rawFormal, exists := params["formal"]; exists && rawFormal != nil {
		b, ok := rawFormal.(bool)
		if !ok {
			return ServePlan{}, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		formal = b
	}
	if installation != "" {
		enginePath = ""
	}
	var preflightExtra []string
	if raw, exists := params["extra_args"]; exists && raw != nil {
		if list, ok := stringSliceFromAny(raw); ok {
			if cleaned, err := SanitizeExtraArgs(list); err == nil {
				preflightExtra = cleaned
			}
		}
	}
	return PrepareServePlanTyped(ctx, ServePrepareOptions{
		ModelPath: modelPath, ContextSize: ctxSize, Port: IntPtr(port), OutDir: serviceDir,
		InstallationPath: installation, EnginePath: enginePath, RuntimeReceiptPath: runtimeReceipt,
		Formal: formal, SkipWritePlan: true, PreflightExtraArgs: preflightExtra,
	})
}

// PrepareServicePlan resolves remotenode service parameters into PrepareServePlan.
func PrepareServicePlan(ctx context.Context, params map[string]any, serviceDir string, port int) (map[string]any, error) {
	plan, err := PrepareServicePlanTyped(ctx, params, serviceDir, port)
	if err != nil {
		return nil, err
	}
	return plan.toMap(), nil
}
