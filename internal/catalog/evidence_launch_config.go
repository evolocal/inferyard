package catalog

import (
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/engine"
)

const (
	evMaxLaunchCommandTokens = 48
	evMaxLaunchStartupArgs   = 32
	evMaxLaunchTokenLen      = 256
	evMaxLaunchEnvEntries    = 8
	evMaxLaunchReqParams     = 8
	evMaxLaunchEnvValLen     = 128
	evMaxLaunchReqValLen     = 64
	evMaxRuntimeCfgReadBytes = 256 * 1024
)

var (
	evModelPathFlags = map[string]bool{
		"-m": true, "--model": true, "--model-path": true, "--model-dir": true, "--weights": true,
	}
	evConfigPathFlags = map[string]bool{
		"--config": true,
	}
	evDropLocalPathFlagsNorm = map[string]bool{
		"--paged-ssd-cache-dir": true, "--base-path": true, "--log-file": true, "--mmproj": true, "--lora": true,
		"--cache-dir": true, "--chat-template": true, "--chat-template-file": true,
		"--serve-record": true, "-md": true, "--model-draft": true, "--draft-model": true, "--ple": true, "--ple-gguf": true,
	}
	evPortOrHostFlags = map[string]bool{
		"--port": true, "-p": true, "--host": true,
	}
	evCtxFlags = map[string]bool{
		"-c": true, "--ctx-size": true, "--context-length": true, "--max-model-len": true,
		"--max-context": true, "--max-ctx": true,
	}
	evGPULayerFlags = map[string]bool{
		"--n-gpu-layers": true, "-ngl": true, "--gpu-layers": true,
	}
	evThreadFlags = map[string]bool{
		"--threads": true, "-t": true,
	}
	evCredFlagsNorm = map[string]bool{
		"--api-key": true, "--api-key-file": true, "-k": true,
		"--password": true, "--passwd": true, "--secret": true,
		"--token": true, "--auth-token": true, "--access-token": true, "--bearer-token": true,
		"-hft": true, "--hf-token": true, "--openai-api-key": true, "--client-secret": true,
	}
	evStrataDropPathFlags = map[string]bool{
		"--pack": true, "--native": true, "--native-dense-gguf": true, "--ple-gguf": true, "--embd-gguf": true,
		"--expert-profile": true, "--loop-adapter": true, "--draft-model": true, "--mmproj": true, "--model": true,
		"--log": true, "--log-file": true, "--chat-template": true, "--chat-template-file": true,
	}
	evStrataDropMetaFlags = map[string]bool{
		"--max-context": true, "--max-ctx": true, "--engine": true, "--config": true,
		"--host": true, "--port": true, "-p": true,
	}
	evModelFileExts = []string{".gguf", ".strata", ".safetensors", ".bin", ".mlx", ".jinja", ".jinja2", ".j2"}
	evValidSources  = map[string]bool{
		"strata_auto": true, "splash_auto": true, "llama_cpp_auto": true,
		"mlx_lm_auto": true, "vllm_auto": true, "inferyard_sweep": true, "manual": true,
	}
	evValidClasses = map[string]bool{"exact": true, "placement": true, "nonrepeatable": true, "quality": true}
	evValidModes   = map[string]bool{"quick": true, "thorough": true}
)

func validateEvidenceLaunchConfigSemantics(prefix string, lc map[string]any, errs *errList) {
	validateEvidenceLaunchTokens(prefix, "command", lc["command"], errs)
	validateEvidenceLaunchTokens(prefix, "startup_args", lc["startup_args"], errs)
	if env := asMap(lc["env"]); len(env) > 0 {
		for _, k := range slices.Sorted(maps.Keys(env)) {
			errs.checkf(config.IsSecretTuningKey(k), "%s.env.%s: secret or blocked env key not allowed", prefix, k)
		}
	}
	if reqs := asMap(lc["request_params"]); len(reqs) > 0 {
		for _, k := range slices.Sorted(maps.Keys(reqs)) {
			errs.checkf(config.IsSecretTuningKey(k), "%s.request_params.%s: secret key not allowed", prefix, k)
		}
	}
	tune := asMap(lc["tuning"])
	if len(tune) == 0 {
		return
	}
	for _, spec := range []struct {
		key   string
		valid func(string) bool
	}{
		{"changed_args", config.IsValidTuningChangedArg},
		{"changed_env", config.IsValidTuningChangedEnv},
		{"changed_request_params", config.IsValidTuningChangedRequestParam},
	} {
		items, ok := toStringSlice(tune[spec.key])
		if !ok {
			continue
		}
		for idx, item := range items {
			errs.checkf(!spec.valid(item), "%s.tuning.%s[%d]: disallowed identifier %q", prefix, spec.key, idx, item)
		}
	}
}

func validateEvidenceLaunchTokens(prefix, field string, raw any, errs *errList) {
	items, ok := toStringSlice(raw)
	if !ok {
		return
	}
	for idx, tok := range items {
		key, val, hasEq := strings.Cut(strings.TrimSpace(tok), "=")
		errs.checkf(evIsCredToken(tok), "%s.%s[%d]: credential token not allowed", prefix, field, idx)
		errs.checkf(evIsDropLocalPathFlag(key) || evIsPortOrHostFlag(key), "%s.%s[%d]: disallowed flag %q", prefix, field, idx, key)
		if !(field == "command" && idx == 0) && !evIsServerPyToken(tok) {
			errs.checkf(evLooksLikeLocalPath(tok) || (hasEq && evLooksLikeLocalPath(val)), "%s.%s[%d]: local path not allowed", prefix, field, idx)
		}
	}
}

func extractEvidenceLaunchConfig(
	engineName string, explicitRaw any, engineDoc map[string]any, ctxSize *int64, baseDirs ...string,
) *EvidenceLaunchConfig {
	if explicitMap := asMap(explicitRaw); len(explicitMap) > 0 {
		if lc := sanitizeRawEvidenceLaunchConfig(explicitMap); lc != nil {
			return lc
		}
	}
	if len(engineDoc) == 0 {
		return nil
	}
	command := extractLooseStringSlice(engineDoc["command"])
	startupArgs := extractLooseStringSlice(engineDoc["startup_args"])
	runtimeCfgPath := firstTrimmedStr(engineDoc["polystrata_config_path"])
	tuningMap := asMap(engineDoc["tuning"])
	if len(command) == 0 && len(startupArgs) == 0 && runtimeCfgPath == "" && len(tuningMap) == 0 {
		return nil
	}
	family := driverFamilyForEvidenceEngine(engineName)
	if caps, ok := engine.CapabilitiesOf(family); ok && caps.RequiresRuntimeConfig {
		return buildRuntimeEvidenceLaunchConfig(family, command, startupArgs, runtimeCfgPath, tuningMap, ctxSize, baseDirs...)
	}
	return buildCLIEvidenceLaunchConfig(family, command, startupArgs, tuningMap, ctxSize)
}

func driverFamilyForEvidenceEngine(engineName string) string {
	if strings.EqualFold(strings.TrimSpace(engineName), "strata-poly") {
		return "polystrata"
	}
	return strings.TrimSpace(engineName)
}

func buildCLIEvidenceLaunchConfig(
	family string, command, startupArgs []string, tuningMap map[string]any, fallbackCtx *int64,
) *EvidenceLaunchConfig {
	cfg := &EvidenceLaunchConfig{}
	source := startupArgs
	if len(source) == 0 && len(command) > 1 {
		source = command[1:]
	}
	source = stripEvidenceDriverPrefix(family, source)
	var extra []string
	var parsedCtx *int64
	for i := 0; i < len(source); i++ {
		tok := strings.TrimSpace(source[i])
		if tok == "" {
			continue
		}
		key, val, hasEq := strings.Cut(tok, "=")
		lowKey := strings.ToLower(key)
		nextVal := func() (string, bool) {
			if hasEq {
				return val, true
			}
			if i+1 < len(source) {
				i++
				return strings.TrimSpace(source[i]), true
			}
			return "", false
		}
		switch {
		case evIsCredToken(tok):
			if !hasEq && evIsCredFlag(key) {
				_, _ = nextVal()
			}
		case evCtxFlags[lowKey]:
			if vStr, ok := nextVal(); ok {
				if n, err := strconv.ParseInt(vStr, 10, 64); err == nil && n > 0 && parsedCtx == nil {
					parsedCtx = &n
				}
			}
		case evGPULayerFlags[lowKey]:
			if vStr, ok := nextVal(); ok {
				if n, err := strconv.Atoi(vStr); err == nil {
					cfg.GPULayers = &n
				}
			}
		case evThreadFlags[lowKey]:
			if vStr, ok := nextVal(); ok {
				if n, err := strconv.Atoi(vStr); err == nil {
					cfg.Threads = &n
				}
			}
		case lowKey == "--weights":
			if hasEq {
				if !evLooksLikeLocalPath(val) {
					extra = append(extra, tok)
				}
			} else if i+1 < len(source) {
				next := strings.TrimSpace(source[i+1])
				i++
				if next != "" && !evLooksLikeLocalPath(next) {
					extra = append(extra, tok, next)
				}
			}
		case evModelPathFlags[lowKey], evConfigPathFlags[lowKey], evIsPortOrHostFlag(key), evIsDropLocalPathFlag(key):
			if !hasEq && i+1 < len(source) {
				i++
			}
		default:
			if !evIsServerPyToken(tok) && !evLooksLikeLocalPath(tok) {
				extra = append(extra, tok)
			}
		}
	}
	sanCmd := sanitizeEvidenceCommand(command)
	sanArgs := sanitizeEvidenceStartupArgs(extra)
	tune := extractEvidenceTuningFromMap(tuningMap)
	if len(sanCmd) == 0 && len(sanArgs) == 0 && parsedCtx == nil && cfg.GPULayers == nil && cfg.Threads == nil && tune == nil {
		return nil
	}
	cfg.ContextSize = parsedCtx
	if cfg.ContextSize == nil {
		cfg.ContextSize = fallbackCtx
	}
	cfg.Command = sanCmd
	cfg.StartupArgs = sanArgs
	cfg.Tuning = tune
	if len(cfg.Command) == 0 {
		cfg.Command = synthesizeEvidenceLaunchCommand(family, cfg)
	}
	return sanitizeEvidenceLaunchConfig(cfg)
}

func buildRuntimeEvidenceLaunchConfig(
	family string, command, startupArgs []string, runtimeCfgPath string, tuningMap map[string]any, fallbackCtx *int64, baseDirs ...string,
) *EvidenceLaunchConfig {
	cfg := &EvidenceLaunchConfig{ContextSize: fallbackCtx}
	source := startupArgs
	if len(source) == 0 && len(command) > 1 {
		source = command[1:]
	}
	cfgPath := strings.TrimSpace(runtimeCfgPath)
	var cleanServerFlags []string
	var parsedCtx *int64
	for i := 0; i < len(source); i++ {
		tok := strings.TrimSpace(source[i])
		if tok == "" || evIsServerPyToken(tok) {
			continue
		}
		key, val, hasEq := strings.Cut(tok, "=")
		lowKey := strings.ToLower(key)
		nextVal := func() (string, bool) {
			if hasEq {
				return val, true
			}
			if i+1 < len(source) {
				i++
				return strings.TrimSpace(source[i]), true
			}
			return "", false
		}
		switch {
		case evIsCredToken(tok):
			if !hasEq && evIsCredFlag(key) {
				_, _ = nextVal()
			}
		case evConfigPathFlags[lowKey]:
			if vStr, ok := nextVal(); ok && cfgPath == "" && vStr != "<config>" {
				cfgPath = vStr
			}
		case lowKey == "--engine":
			_, _ = nextVal()
		case evCtxFlags[lowKey]:
			if vStr, ok := nextVal(); ok && parsedCtx == nil {
				if n, err := strconv.ParseInt(vStr, 10, 64); err == nil && n > 0 {
					parsedCtx = &n
				}
			}
		case evIsPortOrHostFlag(key), evModelPathFlags[lowKey], evIsDropLocalPathFlag(key):
			_, _ = nextVal()
		default:
			if !evLooksLikeLocalPath(tok) {
				cleanServerFlags = append(cleanServerFlags, tok)
			}
		}
	}
	if parsedCtx != nil {
		cfg.ContextSize = parsedCtx
	}
	if payload := readBoundedRuntimeConfigForEvidence(cfgPath, baseDirs...); payload != nil {
		engineArgs, env, reqParams, tune := extractStrataEvidenceArtifacts(payload)
		if cfg.ContextSize == nil {
			cfg.ContextSize = extractEvidenceRuntimeContext(payload)
		}
		if len(engineArgs) > evMaxLaunchStartupArgs && tune != nil && len(tune.ChangedArgs) > 0 {
			engineArgs = prioritizeEvidenceTunedFlags(engineArgs, tune.ChangedArgs, evMaxLaunchStartupArgs)
		}
		if len(engineArgs) > 0 {
			cfg.StartupArgs = engineArgs
		}
		cfg.Env = env
		cfg.RequestParams = reqParams
		cfg.Tuning = tune
	} else {
		if len(cleanServerFlags) > 0 {
			cfg.StartupArgs = cleanServerFlags
		}
		cfg.Tuning = extractEvidenceTuningFromMap(tuningMap)
		if len(cfg.StartupArgs) == 0 && len(command) == 0 && cfg.Tuning == nil && parsedCtx == nil {
			return nil
		}
	}
	if det, ok := engine.DetectionOf(family); ok && len(det.CommandPreviewPrefix) > 0 {
		cmd := slices.Clone(det.CommandPreviewPrefix)
		cmd = append(cmd, cleanServerFlags...)
		cfg.Command = cmd
	} else if len(command) > 0 {
		cfg.Command = command
	}
	return sanitizeEvidenceLaunchConfig(cfg)
}

func readBoundedRuntimeConfigForEvidence(cfgPath string, baseDirs ...string) map[string]any {
	resolved := resolveRuntimeConfigFile(cfgPath, baseDirs...)
	if resolved == "" {
		return nil
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > evMaxRuntimeCfgReadBytes {
		return nil
	}
	f, err := os.Open(resolved)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, evMaxRuntimeCfgReadBytes+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > evMaxRuntimeCfgReadBytes {
		return nil
	}
	doc, err := decodeJSONObjectUseNumber(raw)
	if err != nil {
		return nil
	}
	return doc
}

func resolveRuntimeConfigFile(rawPath string, baseDirs ...string) string {
	cand := strings.TrimSpace(rawPath)
	if cand == "" || cand == "<config>" {
		return ""
	}
	if isRegularFile(cand) {
		return cand
	}
	if !filepath.IsAbs(cand) {
		for _, dir := range baseDirs {
			if dir == "" {
				continue
			}
			if info, err := os.Stat(dir); err == nil && !info.IsDir() {
				dir = filepath.Dir(dir)
			}
			if joined := filepath.Join(dir, cand); isRegularFile(joined) {
				return joined
			}
		}
	}
	return ""
}

func extractStrataEvidenceArtifacts(payload map[string]any) ([]string, map[string]string, map[string]any, *EvidenceLaunchTuning) {
	args := filterEvidenceStrataArgs(extractLooseStringSlice(payload["args"]))
	env := sanitizeEvidenceEnv(asMap(payload["env"]))
	var reqParams map[string]any
	if sampling := asMap(payload["sampling"]); len(sampling) > 0 {
		reqParams = sanitizeEvidenceRequestParams(asMap(sampling["strata_tune"]))
	}
	var tune *EvidenceLaunchTuning
	if rawTune := asMap(payload["inferyard_tuning"]); len(rawTune) > 0 {
		tune = extractEvidenceTuningFromStrataDoc(rawTune)
	}
	return args, env, reqParams, tune
}

func filterEvidenceStrataArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		if tok == "" {
			continue
		}
		key, val, hasEq := strings.Cut(tok, "=")
		lowKey := strings.ToLower(key)
		if evIsCredToken(tok) {
			if !hasEq && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
			continue
		}
		if evStrataDropPathFlags[lowKey] || evStrataDropMetaFlags[lowKey] || evIsDropLocalPathFlag(key) || key == "-H" {
			if !hasEq && i+1 < len(args) {
				i++
			}
			continue
		}
		if lowKey == "--mtp" {
			next := val
			if !hasEq && i+1 < len(args) {
				next = strings.TrimSpace(args[i+1])
			}
			if _, err := strconv.ParseInt(next, 10, 64); err != nil {
				if !hasEq && i+1 < len(args) {
					i++
				}
				continue
			}
		}
		if evLooksLikeLocalPath(tok) || (hasEq && evLooksLikeLocalPath(val)) {
			continue
		}
		out = append(out, tok)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func prioritizeEvidenceTunedFlags(args, tunedFlags []string, limit int) []string {
	tunedSet := make(map[string]bool, len(tunedFlags))
	for _, f := range tunedFlags {
		tunedSet[f] = true
	}
	var prioritized, rest [][]string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		key, _, hasEq := strings.Cut(tok, "=")
		group := []string{tok}
		if !hasEq && strings.HasPrefix(tok, "-") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			group = append(group, args[i+1])
			i++
		}
		if tunedSet[key] {
			prioritized = append(prioritized, group)
		} else {
			rest = append(rest, group)
		}
	}
	out := make([]string, 0, min(len(args), limit))
	for _, group := range append(prioritized, rest...) {
		if len(out)+len(group) > limit {
			continue
		}
		out = append(out, group...)
	}
	return out
}

func extractEvidenceRuntimeContext(payload map[string]any) *int64 {
	rawArgs := extractLooseStringSlice(payload["args"])
	for i := 0; i < len(rawArgs); i++ {
		key, val, hasEq := strings.Cut(strings.TrimSpace(rawArgs[i]), "=")
		if !evCtxFlags[strings.ToLower(key)] {
			continue
		}
		if !hasEq && i+1 < len(rawArgs) {
			val = rawArgs[i+1]
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil && n > 0 {
			return &n
		}
	}
	if n := optInt64(payload["context"]); n != nil && *n > 0 {
		return n
	}
	return nil
}
