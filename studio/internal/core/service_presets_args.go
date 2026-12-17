package core

import (
	"cmp"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

func SanitizeExtraArgs(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	out := make([]string, 0, len(raw))
	for _, arg := range raw {
		if strings.ContainsRune(arg, 0) {
			return nil, false
		}
		if trimmed := strings.TrimSpace(arg); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil, true
	}
	return out, true
}

func sanitizeExtraArgs(raw []string) ([]string, bool) { return SanitizeExtraArgs(raw) }
func HasForbiddenStandaloneExtraArgs(args []string) bool {
	return hasForbiddenExtraArgs(args, true, true, false)
}
func HasForbiddenRemoteExtraArgs(args []string) bool {
	return hasForbiddenExtraArgs(args, true, true, true)
}

func normalizeLongFlagName(flagName string) string {
	if strings.HasPrefix(flagName, "--") {
		return strings.ReplaceAll(strings.ToLower(flagName), "_", "-")
	}
	return flagName
}

func hasForbiddenExtraArgs(args []string, blockHost, blockModel, remoteCLI bool) bool {
	for _, tok := range args {
		rawFlag, _, _ := strings.Cut(strings.TrimSpace(tok), "=")
		if remoteCLI && rawFlag == "-C" {
			return true
		}
		switch normalizeLongFlagName(rawFlag) {
		case "--port", "-p", "-c", "--ctx-size", "--context-length", "--max-model-len", "--max-context":
			return true
		case "--model", "-m", "--model-dir":
			if blockModel {
				return true
			}
		case "--host", "-H":
			if blockHost {
				return true
			}
		}
	}
	return false
}

func validateServiceLaunchParams(port int, gpuLayers, threads *int, extraArgs []string) ([]string, *ApiError) {
	if port < 0 || port > 65535 || (gpuLayers != nil && *gpuLayers < -1) || (threads != nil && *threads <= 0) {
		return nil, Err("invalid_input")
	}
	cleaned, ok := SanitizeExtraArgs(extraArgs)
	if !ok {
		return nil, Err("invalid_input")
	}
	if apiErr := validateEngineArgsCredentials(cleaned); apiErr != nil {
		return nil, apiErr
	}
	return cleaned, nil
}

func validateStoredSweepRequest(req StandaloneStartRequest) *ApiError {
	if strings.TrimSpace(req.Model) == "" || strings.TrimSpace(req.Engine) == "" || req.ContextSize <= 0 {
		return Err("invalid_input")
	}
	_, apiErr := validateServiceLaunchParams(req.Port, req.GPULayers, req.Threads, req.ExtraArgs)
	return apiErr
}

func validateStandaloneStartRequest(req StandaloneStartRequest) *ApiError {
	if apiErr := validateStoredSweepRequest(req); apiErr != nil {
		return apiErr
	}
	cleaned, _ := SanitizeExtraArgs(req.ExtraArgs)
	if hasForbiddenExtraArgs(cleaned, false, true, false) {
		return Err("invalid_input")
	}
	return nil
}

func isExtraValueToken(tok string) bool {
	return !strings.HasPrefix(tok, "-") || (len(tok) >= 2 && tok[1] >= '0' && tok[1] <= '9')
}

func replaceOrAppendFlag(args, names []string, flag, value string) []string {
	out := make([]string, 0, len(args)+2)
	replaced := false
	emit := func() {
		if !replaced {
			out, replaced = append(out, flag, value), true
		}
	}
	for i := 0; i < len(args); i++ {
		rawFlag, _, hasEq := strings.Cut(args[i], "=")
		if slices.Contains(names, canonicalParamFlag(rawFlag)) {
			emit()
			if !hasEq && i+1 < len(args) {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	emit()
	return out
}

func startupSupportsLlamaFlags(family string) bool {
	f := strings.TrimSpace(family)
	return f == "" || f == "llama-cpp"
}

func ensureBareFlag(args, names []string, flag string) []string {
	out := make([]string, 0, len(args)+1)
	emitted := false
	for _, arg := range args {
		rawFlag, _, _ := strings.Cut(arg, "=")
		if slices.Contains(names, canonicalParamFlag(rawFlag)) {
			if !emitted {
				out, emitted = append(out, flag), true
			}
			continue
		}
		out = append(out, arg)
	}
	if !emitted {
		out = append(out, flag)
	}
	return out
}

type replaceableExtraFlagSpec struct {
	names     []string
	canonical string
	flagOnly  bool
}

var llamaReplaceableSpecs = []replaceableExtraFlagSpec{
	{[]string{"--n-gpu-layers", "-ngl", "--gpu-layers"}, "--n-gpu-layers", false},
	{[]string{"--threads", "-t"}, "--threads", false},
	{[]string{"--flash-attn", "-fa"}, "-fa", false},
	{[]string{"--cache-type-k", "-ctk"}, "-ctk", false},
	{[]string{"--cache-type-v", "-ctv"}, "-ctv", false},
	{[]string{"--parallel", "-np"}, "-np", false},
	{[]string{"-b", "--batch-size"}, "-b", false},
	{[]string{"-ub", "--ubatch-size"}, "-ub", false},
	{[]string{"--spec-draft-n-max", "--draft-max", "--draft-n", "--draft"}, "--spec-draft-n-max", false},
	{[]string{"--ple", "--shard"}, "--ple", false},
}

var replaceableSpecsByFamily = map[string][]replaceableExtraFlagSpec{
	"":          llamaReplaceableSpecs,
	"llama-cpp": llamaReplaceableSpecs,
	"vllm": {
		{[]string{"--gpu-memory-utilization", "--device-memory-utilization"}, "--gpu-memory-utilization", false},
		{[]string{"--tensor-parallel-size", "-tp"}, "--tensor-parallel-size", false},
		{[]string{"--kv-cache-dtype"}, "--kv-cache-dtype", false},
		{[]string{"--max-num-seqs"}, "--max-num-seqs", false},
	},
	"mlx-lm": {
		{[]string{"--max-tokens"}, "--max-tokens", false},
		{[]string{"--kv-bits"}, "--kv-bits", false},
		{[]string{"--kv-group-size"}, "--kv-group-size", false},
		{[]string{"--quantized-kv-start"}, "--quantized-kv-start", false},
		{[]string{"--prefill-step-size"}, "--prefill-step-size", false},
		{[]string{"--max-kv-size"}, "--max-kv-size", false},
	},
	"omlx": {
		{[]string{"--max-concurrent-requests"}, "--max-concurrent-requests", false},
		{[]string{"--memory-guard"}, "--memory-guard", false},
		{[]string{"--hot-cache-max-size"}, "--hot-cache-max-size", false},
		{[]string{"--paged-ssd-cache-max-size"}, "--paged-ssd-cache-max-size", false},
		{[]string{"--no-cache"}, "--no-cache", true},
	},
	"ninfer": {
		{[]string{"--kv-dtype"}, "--kv-dtype", false},
		{[]string{"--spec"}, "--spec", false},
		{[]string{"--draft-tokens"}, "--draft-tokens", false},
		{[]string{"--host-cache-mib"}, "--host-cache-mib", false},
		{[]string{"--max-concurrency"}, "--max-concurrency", false},
	},
}

func applyReplaceableExtraToken(args []string, specs []replaceableExtraFlagSpec, extra []string, idx int) ([]string, int, bool) {
	rawFlag, eqVal, hasEq := strings.Cut(extra[idx], "=")
	normFlag := canonicalParamFlag(rawFlag)
	for _, sp := range specs {
		if !slices.Contains(sp.names, normFlag) {
			continue
		}
		switch {
		case sp.flagOnly && !hasEq:
			return ensureBareFlag(args, sp.names, sp.canonical), idx, true
		case !sp.flagOnly && !hasEq && idx+1 < len(extra) && isExtraValueToken(extra[idx+1]):
			return replaceOrAppendFlag(args, sp.names, sp.canonical, extra[idx+1]), idx + 1, true
		case !sp.flagOnly && hasEq:
			return replaceOrAppendFlag(args, sp.names, sp.canonical, eqVal), idx, true
		}
	}
	return args, idx, false
}

func MergeExtraFlags(family string, args, extra []string) []string {
	specs := replaceableSpecsByFamily[strings.TrimSpace(family)]
	var passthrough []string
	for i := 0; i < len(extra); i++ {
		nextArgs, nextIdx, replaced := applyReplaceableExtraToken(args, specs, extra, i)
		if replaced {
			args, i = nextArgs, nextIdx
			continue
		}
		passthrough = append(passthrough, extra[i])
	}
	return append(args, passthrough...)
}

func applyStandaloneArgs(startup Startup, req StandaloneStartRequest) Startup {
	args := append([]string(nil), startup.Args...)
	if startupSupportsLlamaFlags(startup.Family) {
		if req.GPULayers != nil {
			args = replaceOrAppendFlag(args, []string{"--n-gpu-layers", "-ngl"}, "--n-gpu-layers", strconv.Itoa(*req.GPULayers))
		}
		if req.Threads != nil {
			args = replaceOrAppendFlag(args, []string{"--threads", "-t"}, "--threads", strconv.Itoa(*req.Threads))
		}
	}
	cleaned, ok := sanitizeExtraArgs(req.ExtraArgs)
	if ok && len(cleaned) > 0 {
		args = MergeExtraFlags(startup.Family, args, cleaned)
	}
	startup.Args, startup.EngineName, startup.ModelName = args, req.Engine, req.Model
	startup.PresetName, startup.RequestedPort = strings.TrimSpace(req.PresetName), req.Port
	startup.GPULayers, startup.Threads = cloneValPtr(req.GPULayers), cloneValPtr(req.Threads)
	if ok {
		startup.ExtraArgs = cleaned
	}
	startup.ServedModel = cmp.Or(defaultServedModelForFamily(startup.Family, startup.ModelPath, startup.Args), startup.ServedModel)
	return startup
}

func portFromEndpoint(endpoint string) int {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}
