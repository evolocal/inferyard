package community

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/preparation"
	"inferyard/internal/supervisor/proctree"
)

const (
	MaxLaunchEnvEntries    = 8
	MaxLaunchRequestParams = 8
	MaxLaunchEnvValLen     = 128
	MaxLaunchReqParamLen   = 64
	maxRuntimeCfgReadBytes = 256 * 1024
)

var (
	launchEnvKeyRe      = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	launchReqParamKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	launchSecretWords   = []string{
		"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD",
		"AUTH", "CREDENTIAL", "COOKIE", "PRIVATE", "BEARER",
	}
	launchBlockedLoaderEnv = map[string]bool{
		"DYLD_INSERT_LIBRARIES": true, "DYLD_LIBRARY_PATH": true, "DYLD_FRAMEWORK_PATH": true,
		"LD_PRELOAD": true, "PYTHONINSPECT": true, "PYTHONSTARTUP": true,
	}
	validLaunchTuningSources = map[string]bool{
		"strata_auto": true, "splash_auto": true, "llama_cpp_auto": true, "mlx_lm_auto": true, "vllm_auto": true, "inferyard_sweep": true, "manual": true,
	}
	validLaunchAnswerClasses = map[string]bool{
		"exact": true, "placement": true, "nonrepeatable": true, "quality": true,
	}
	validLaunchTuningModes = map[string]bool{
		"quick": true, "thorough": true,
	}
)

func isServerPyScriptToken(tok string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(tok), `\`, "/"))
	return norm == "serve/server.py" || strings.HasSuffix(norm, "/serve/server.py")
}

func isSecretLaunchKey(key string) bool {
	up := strings.ToUpper(strings.TrimSpace(key))
	if up == "" || launchBlockedLoaderEnv[up] || strings.HasPrefix(up, "DYLD_") {
		return true
	}
	for _, w := range launchSecretWords {
		if strings.Contains(up, w) {
			return true
		}
	}
	return false
}

func isSafeLaunchEnvPair(k, v string) bool {
	if !launchEnvKeyRe.MatchString(k) || isSecretLaunchKey(k) {
		return false
	}
	if v == "" || len(v) > MaxLaunchEnvValLen || hasControlRunes(v) || looksLikeLocalPath(v) {
		return false
	}
	low := strings.ToLower(v)
	return !strings.HasPrefix(low, "sk-") && !proctree.HasEmbeddedURLCredentials(v)
}

func sanitizeLaunchEnv(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, min(len(keys), MaxLaunchEnvEntries))
	for _, rawKey := range keys {
		if len(out) >= MaxLaunchEnvEntries {
			break
		}
		k := strings.TrimSpace(rawKey)
		v := strings.TrimSpace(in[rawKey])
		if !isSafeLaunchEnvPair(k, v) {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeLaunchReqValue(raw any) (any, bool) {
	switch v := raw.(type) {
	case bool:
		return v, true
	case string:
		t := strings.TrimSpace(v)
		if t == "" || len(t) > MaxLaunchReqParamLen || hasControlRunes(t) || looksLikeLocalPath(t) {
			return nil, false
		}
		if strings.HasPrefix(strings.ToLower(t), "sk-") || proctree.HasEmbeddedURLCredentials(t) {
			return nil, false
		}
		return t, true
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		return f, true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, false
		}
		if i := int64(v); float64(i) == v && !math.Signbit(v) {
			return i, true
		}
		return v, true
	case json.Number:
		s := strings.TrimSpace(v.String())
		if !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i, true
			}
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		return f, true
	default:
		return nil, false
	}
}

func sanitizeLaunchRequestParams(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]any, min(len(keys), MaxLaunchRequestParams))
	for _, rawKey := range keys {
		if len(out) >= MaxLaunchRequestParams {
			break
		}
		k := strings.TrimSpace(rawKey)
		if !launchReqParamKeyRe.MatchString(k) || isSecretLaunchKey(k) {
			continue
		}
		if val, ok := sanitizeLaunchReqValue(in[rawKey]); ok {
			out[k] = val
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeLaunchTuning(in *LaunchTuning) *LaunchTuning {
	if in == nil {
		return nil
	}
	src := strings.TrimSpace(in.Source)
	if !validLaunchTuningSources[src] {
		return nil
	}
	out := &LaunchTuning{Source: src}
	if cls := strings.ToLower(strings.TrimSpace(in.AnswerClass)); validLaunchAnswerClasses[cls] {
		out.AnswerClass = cls
	}
	if mode := strings.ToLower(strings.TrimSpace(in.Mode)); validLaunchTuningModes[mode] {
		out.Mode = mode
	}
	if in.GainPct != nil && !math.IsNaN(*in.GainPct) && !math.IsInf(*in.GainPct, 0) && *in.GainPct >= -100 && *in.GainPct <= 10000 {
		v := *in.GainPct
		out.GainPct = &v
	}
	return out
}

func extractLaunchTuningFromMap(raw map[string]any) *LaunchTuning {
	if len(raw) == 0 {
		return nil
	}
	src, _ := raw["source"].(string)
	src = strings.TrimSpace(src)
	if src == "" {
		return nil
	}
	tune := &LaunchTuning{Source: src}
	if cls, ok := raw["answer_class"].(string); ok {
		tune.AnswerClass = strings.TrimSpace(cls)
	}
	if mode, ok := raw["mode"].(string); ok {
		tune.Mode = strings.TrimSpace(mode)
	}
	if g, ok := parseLaunchTuningFloat(raw["gain_pct"]); ok {
		tune.GainPct = &g
	}
	return sanitizeLaunchTuning(tune)
}

func parseLaunchTuningFloat(raw any) (float64, bool) {
	switch v := raw.(type) {
	case float64:
		return v, !math.IsNaN(v) && !math.IsInf(v, 0)
	case float32:
		f := float64(v)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func buildRuntimeConfigLaunchConfig(engineName string, command, startupArgs []string, runtimeConfigPath string, ctxSize *int64) *LaunchConfig {
	cfg := &LaunchConfig{ContextSize: ctxSize}
	source := startupArgs
	if len(source) == 0 && len(command) > 1 {
		source = command[1:]
	}
	cfgPath := strings.TrimSpace(runtimeConfigPath)
	var cleanServerFlags []string
	for i := 0; i < len(source); i++ {
		tok := strings.TrimSpace(source[i])
		if tok == "" || isServerPyScriptToken(tok) {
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
		case configPathFlags[lowKey]:
			if vStr, ok := nextVal(); ok && cfgPath == "" && vStr != "<config>" {
				cfgPath = vStr
			}
		case lowKey == "--engine":
			_, _ = nextVal()
		case ctxFlags[lowKey]:
			if vStr, ok := nextVal(); ok && cfg.ContextSize == nil {
				if n, err := strconv.ParseInt(vStr, 10, 64); err == nil && n > 0 {
					cfg.ContextSize = &n
				}
			}
		case portOrHostFlags[lowKey], modelPathFlags[lowKey], dropLocalPathFlags[lowKey]:
			_, _ = nextVal()
		default:
			if !looksLikeLocalPath(tok) {
				cleanServerFlags = append(cleanServerFlags, tok)
			}
		}
	}
	if cfgPath == "" && len(command) > 1 {
		for i := 1; i < len(command); i++ {
			key, val, hasEq := strings.Cut(strings.TrimSpace(command[i]), "=")
			if configPathFlags[strings.ToLower(key)] {
				if hasEq {
					if val != "<config>" {
						cfgPath = val
					}
				} else if i+1 < len(command) && strings.TrimSpace(command[i+1]) != "<config>" {
					cfgPath = strings.TrimSpace(command[i+1])
				}
				break
			}
		}
	}

	if det, ok := engine.DetectionOf(engineName); ok && len(det.CommandPreviewPrefix) > 0 {
		cmd := slices.Clone(det.CommandPreviewPrefix)
		cmd = append(cmd, cleanServerFlags...)
		cfg.Command = cmd
	} else if len(command) > 0 {
		cfg.Command = command
	}

	if payload := readBoundedRuntimeConfigJSON(cfgPath); payload != nil {
		engineArgs, env, reqParams, tune := preparation.ExtractStrataLaunchArtifacts(payload)
		if cfg.ContextSize == nil {
			cfg.ContextSize = extractContextFromRuntimePayload(payload)
		}
		if len(engineArgs) > MaxLaunchStartupArgs && tune != nil && len(tune.Args) > 0 {
			engineArgs = prioritizeTunedFlags(engineArgs, tune.Args, MaxLaunchStartupArgs)
		}
		if len(engineArgs) > 0 {
			cfg.StartupArgs = engineArgs
		}
		cfg.Env = env
		cfg.RequestParams = reqParams
		if tune != nil {
			cfg.Tuning = &LaunchTuning{
				Source: tune.Source, AnswerClass: tune.AnswerClass, Mode: tune.Mode, GainPct: tune.GainPct,
			}
		}
	} else if len(cleanServerFlags) > 0 {
		cfg.StartupArgs = cleanServerFlags
	}
	return SanitizeLaunchConfig(cfg)
}

func readBoundedRuntimeConfigJSON(filePath string) map[string]any {
	if strings.TrimSpace(filePath) == "" {
		return nil
	}
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxRuntimeCfgReadBytes {
		return nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxRuntimeCfgReadBytes+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > maxRuntimeCfgReadBytes {
		return nil
	}
	var doc map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil
	}
	return doc
}

func extractContextFromRuntimePayload(payload map[string]any) *int64 {
	if rawArgs, ok := payload["args"].([]any); ok {
		for i := 0; i < len(rawArgs); i++ {
			tok, _ := rawArgs[i].(string)
			key, val, hasEq := strings.Cut(strings.TrimSpace(tok), "=")
			if !ctxFlags[strings.ToLower(key)] {
				continue
			}
			if !hasEq && i+1 < len(rawArgs) {
				val, _ = rawArgs[i+1].(string)
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil && n > 0 {
				return &n
			}
		}
	}
	if num, ok := payload["context"].(json.Number); ok {
		if n, err := num.Int64(); err == nil && n > 0 {
			return &n
		}
	}
	return nil
}

func prioritizeTunedFlags(args []string, tunedArgs map[string]any, limit int) []string {
	var prioritized, rest [][]string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		key, _, hasEq := strings.Cut(tok, "=")
		group := []string{tok}
		if !hasEq && strings.HasPrefix(tok, "-") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			group = append(group, args[i+1])
			i++
		}
		if _, isTuned := tunedArgs[key]; isTuned {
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

func parseDeepLinkTuningFields(q url.Values, target *DeepLinkLaunchTarget) error {
	if rawEnvs := q["env"]; len(rawEnvs) > 0 {
		if len(rawEnvs) > MaxLaunchEnvEntries {
			return errors.New("invalid_deeplink_env")
		}
		env := make(map[string]string, len(rawEnvs))
		for _, pair := range rawEnvs {
			k, v, ok := strings.Cut(pair, "=")
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if !ok || !isSafeLaunchEnvPair(k, v) {
				return errors.New("invalid_deeplink_env")
			}
			env[k] = v
		}
		target.Env = env
	}
	if rawReqs := q["req_param"]; len(rawReqs) > 0 {
		if len(rawReqs) > MaxLaunchRequestParams {
			return errors.New("invalid_deeplink_req_params")
		}
		reqs := make(map[string]any, len(rawReqs))
		for _, pair := range rawReqs {
			k, rawV, ok := strings.Cut(pair, "=")
			k = strings.TrimSpace(k)
			if !ok || !launchReqParamKeyRe.MatchString(k) || isSecretLaunchKey(k) {
				return errors.New("invalid_deeplink_req_params")
			}
			val, valid := parseDeepLinkScalar(rawV)
			if !valid {
				return errors.New("invalid_deeplink_req_params")
			}
			reqs[k] = val
		}
		target.RequestParams = reqs
	}
	src := strings.TrimSpace(q.Get("tune_source"))
	cls := strings.ToLower(strings.TrimSpace(q.Get("tune_class")))
	mode := strings.ToLower(strings.TrimSpace(q.Get("tune_mode")))
	if src != "" || cls != "" || mode != "" {
		if !validLaunchTuningSources[src] {
			return errors.New("invalid_deeplink_tuning")
		}
		if cls != "" && !validLaunchAnswerClasses[cls] {
			return errors.New("invalid_deeplink_tuning")
		}
		if mode != "" && !validLaunchTuningModes[mode] {
			return errors.New("invalid_deeplink_tuning")
		}
		target.Tuning = &LaunchTuning{Source: src, AnswerClass: cls, Mode: mode}
	}
	return nil
}

func parseDeepLinkScalar(raw string) (any, bool) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return nil, false
	}
	switch t {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	if i, err := strconv.ParseInt(t, 10, 64); err == nil {
		return i, true
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return f, true
	}
	return sanitizeLaunchReqValue(t)
}

func appendDeepLinkTuningFields(q url.Values, target DeepLinkLaunchTarget) {
	if env := sanitizeLaunchEnv(target.Env); len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			q.Add("env", k+"="+env[k])
		}
	}
	if reqs := sanitizeLaunchRequestParams(target.RequestParams); len(reqs) > 0 {
		keys := make([]string, 0, len(reqs))
		for k := range reqs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			q.Add("req_param", k+"="+fmt.Sprint(reqs[k]))
		}
	}
	if tune := sanitizeLaunchTuning(target.Tuning); tune != nil {
		q.Set("tune_source", tune.Source)
		if tune.AnswerClass != "" {
			q.Set("tune_class", tune.AnswerClass)
		}
		if tune.Mode != "" {
			q.Set("tune_mode", tune.Mode)
		}
	}
}
