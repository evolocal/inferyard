package catalog

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/engine"
)

func sanitizeRawEvidenceLaunchConfig(raw map[string]any) *EvidenceLaunchConfig {
	cfg := &EvidenceLaunchConfig{
		Command:       extractLooseStringSlice(raw["command"]),
		StartupArgs:   extractLooseStringSlice(raw["startup_args"]),
		ContextSize:   optInt64(raw["context_size"]),
		Env:           sanitizeEvidenceEnv(asMap(raw["env"])),
		RequestParams: sanitizeEvidenceRequestParams(asMap(raw["request_params"])),
		Tuning:        extractEvidenceTuningFromMap(asMap(raw["tuning"])),
	}
	cfg.Formal, _ = raw["formal"].(bool)
	cfg.MemoryOverride, _ = raw["memory_override"].(bool)
	if g := optInt64(raw["gpu_layers"]); g != nil && *g >= -1 && *g <= 9999 {
		v := int(*g)
		cfg.GPULayers = &v
	}
	if th := optInt64(raw["threads"]); th != nil && *th >= 1 && *th <= 4096 {
		v := int(*th)
		cfg.Threads = &v
	}
	return sanitizeEvidenceLaunchConfig(cfg)
}

func sanitizeEvidenceLaunchConfig(in *EvidenceLaunchConfig) *EvidenceLaunchConfig {
	if in == nil {
		return nil
	}
	out := &EvidenceLaunchConfig{
		Command:       sanitizeEvidenceCommand(in.Command),
		StartupArgs:   sanitizeEvidenceStartupArgs(in.StartupArgs),
		Formal:        in.Formal, MemoryOverride: in.MemoryOverride,
		Env:           sanitizeEvidenceEnvStrings(in.Env),
		RequestParams: sanitizeEvidenceRequestParams(in.RequestParams),
		Tuning:        sanitizeEvidenceTuning(in.Tuning),
	}
	if in.ContextSize != nil && *in.ContextSize >= 1 && *in.ContextSize <= 10_000_000 {
		v := *in.ContextSize
		out.ContextSize = &v
	}
	if in.GPULayers != nil && *in.GPULayers >= -1 && *in.GPULayers <= 9999 {
		v := *in.GPULayers
		out.GPULayers = &v
	}
	if in.Threads != nil && *in.Threads >= 1 && *in.Threads <= 4096 {
		v := *in.Threads
		out.Threads = &v
	}
	if len(out.Command) == 0 && len(out.StartupArgs) == 0 && out.ContextSize == nil &&
		out.GPULayers == nil && out.Threads == nil && !out.Formal && !out.MemoryOverride &&
		len(out.Env) == 0 && len(out.RequestParams) == 0 && out.Tuning == nil {
		return nil
	}
	return out
}

func sanitizeEvidenceCommand(argv []string) []string {
	if len(argv) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(argv), evMaxLaunchCommandTokens))
	for i := 0; i < len(argv) && len(out) < evMaxLaunchCommandTokens; i++ {
		tok := strings.TrimSpace(argv[i])
		if tok == "" || len(tok) > evMaxLaunchTokenLen || evHasControlRunes(tok) {
			continue
		}
		key, val, hasEq := strings.Cut(tok, "=")
		lowKey := strings.ToLower(key)
		if evIsCredToken(tok) {
			if !hasEq && evIsCredFlag(key) && i+1 < len(argv) && !strings.HasPrefix(strings.TrimSpace(argv[i+1]), "-") {
				i++
			}
			continue
		}
		if i == 0 {
			norm := strings.ReplaceAll(tok, `\`, "/")
			base := path.Base(norm)
			if base == "." || base == "/" || base == "" {
				base = filepath.Base(tok)
			}
			if base != "" {
				out = append(out, base)
			}
			continue
		}
		if evIsDropLocalPathFlag(key) || evIsPortOrHostFlag(key) {
			if !hasEq && i+1 < len(argv) {
				i++
			}
			continue
		}
		if evConfigPathFlags[lowKey] || evModelPathFlags[lowKey] {
			placeholder := "<model>"
			if evConfigPathFlags[lowKey] {
				placeholder = "<config>"
			}
			if hasEq {
				if evLooksLikeLocalPath(val) {
					out = append(out, key+"="+placeholder)
				} else {
					out = append(out, tok)
				}
			} else {
				out = append(out, tok)
				if i+1 < len(argv) && len(out) < evMaxLaunchCommandTokens {
					next := strings.TrimSpace(argv[i+1])
					if evLooksLikeLocalPath(next) {
						out = append(out, placeholder)
					} else if next != "" && len(next) <= evMaxLaunchTokenLen && !evHasControlRunes(next) {
						out = append(out, next)
					}
					i++
				}
			}
			continue
		}
		if evIsServerPyToken(tok) {
			out = append(out, "serve/server.py")
			continue
		}
		if evLooksLikeLocalPath(tok) {
			out = append(out, "<model>")
			continue
		}
		out = append(out, tok)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeEvidenceStartupArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(args), evMaxLaunchStartupArgs))
	for i := 0; i < len(args) && len(out) < evMaxLaunchStartupArgs; i++ {
		tok := strings.TrimSpace(args[i])
		if tok == "" || len(tok) > evMaxLaunchTokenLen || evHasControlRunes(tok) {
			continue
		}
		key, val, hasEq := strings.Cut(tok, "=")
		lowKey := strings.ToLower(key)
		if evIsCredToken(tok) {
			if !hasEq && evIsCredFlag(key) && i+1 < len(args) && !strings.HasPrefix(strings.TrimSpace(args[i+1]), "-") {
				i++
			}
			continue
		}
		if lowKey == "--weights" {
			if hasEq {
				if !evLooksLikeLocalPath(val) {
					out = append(out, tok)
				}
			} else if i+1 < len(args) {
				next := strings.TrimSpace(args[i+1])
				i++
				if next != "" && !evLooksLikeLocalPath(next) && len(next) <= evMaxLaunchTokenLen && !evHasControlRunes(next) && len(out)+2 <= evMaxLaunchStartupArgs {
					out = append(out, tok, next)
				}
			}
			continue
		}
		if evIsDropLocalPathFlag(key) || evIsPortOrHostFlag(key) || evModelPathFlags[lowKey] || evConfigPathFlags[lowKey] || evCtxFlags[lowKey] {
			if !hasEq && i+1 < len(args) {
				i++
			}
			continue
		}
		if evIsServerPyToken(tok) || evLooksLikeLocalPath(tok) {
			continue
		}
		out = append(out, tok)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeEvidenceEnv(raw map[string]any) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	converted := make(map[string]string, len(raw))
	for k, v := range raw {
		if s, ok := v.(string); ok {
			converted[k] = s
		} else if v != nil {
			converted[k] = fmt.Sprint(v)
		}
	}
	return sanitizeEvidenceEnvStrings(converted)
}

func sanitizeEvidenceEnvStrings(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, min(len(in), evMaxLaunchEnvEntries))
	for _, rawKey := range slices.Sorted(maps.Keys(in)) {
		if len(out) >= evMaxLaunchEnvEntries {
			break
		}
		k := strings.TrimSpace(rawKey)
		v := strings.TrimSpace(in[rawKey])
		if !config.IsValidTuningChangedEnv(k) || v == "" || len(v) > evMaxLaunchEnvValLen ||
			evHasControlRunes(v) || evLooksLikeLocalPath(v) || evIsCredToken(v) {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeEvidenceRequestParams(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, min(len(in), evMaxLaunchReqParams))
	for _, rawKey := range slices.Sorted(maps.Keys(in)) {
		if len(out) >= evMaxLaunchReqParams {
			break
		}
		k := strings.TrimSpace(rawKey)
		if !config.IsValidTuningChangedRequestParam(k) {
			continue
		}
		if val, ok := sanitizeEvidenceReqScalar(in[rawKey]); ok {
			out[k] = val
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeEvidenceReqScalar(raw any) (any, bool) {
	switch v := raw.(type) {
	case bool:
		return v, true
	case string:
		t := strings.TrimSpace(v)
		if t == "" || len(t) > evMaxLaunchReqValLen || evHasControlRunes(t) || evLooksLikeLocalPath(t) || evIsCredToken(t) {
			return nil, false
		}
		return t, true
	case int:
		return int64(v), true
	case int64:
		return v, true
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

func sanitizeEvidenceTuning(in *EvidenceLaunchTuning) *EvidenceLaunchTuning {
	if in == nil {
		return nil
	}
	src := strings.TrimSpace(in.Source)
	if !evValidSources[src] {
		return nil
	}
	out := &EvidenceLaunchTuning{Source: src}
	if cls := strings.ToLower(strings.TrimSpace(in.AnswerClass)); evValidClasses[cls] {
		out.AnswerClass = cls
	}
	if mode := strings.ToLower(strings.TrimSpace(in.Mode)); evValidModes[mode] {
		out.Mode = mode
	}
	if in.GainPct != nil && !math.IsNaN(*in.GainPct) && !math.IsInf(*in.GainPct, 0) && *in.GainPct >= -100 && *in.GainPct <= 10000 {
		v := *in.GainPct
		if v == 0 {
			v = 0
		}
		out.GainPct = &v
	}
	if in.BaseTPS != nil && config.IsValidTuningSpeedTPS(*in.BaseTPS) {
		v := *in.BaseTPS
		out.BaseTPS = &v
	}
	if in.TunedTPS != nil && config.IsValidTuningSpeedTPS(*in.TunedTPS) {
		v := *in.TunedTPS
		out.TunedTPS = &v
	}
	out.ChangedArgs = config.SanitizeTuningChangedArgs(in.ChangedArgs)
	out.ChangedEnv = config.SanitizeTuningChangedEnv(in.ChangedEnv)
	out.ChangedRequestParams = config.SanitizeTuningChangedRequestParams(in.ChangedRequestParams)
	return out
}

func extractEvidenceTuningFromMap(raw map[string]any) *EvidenceLaunchTuning {
	if len(raw) == 0 {
		return nil
	}
	src := firstTrimmedStr(raw["source"])
	if src == "" {
		return nil
	}
	tune := &EvidenceLaunchTuning{
		Source:               src,
		AnswerClass:          firstTrimmedStr(raw["answer_class"]),
		Mode:                 firstTrimmedStr(raw["mode"]),
		ChangedArgs:          extractLooseStringSlice(raw["changed_args"]),
		ChangedEnv:           extractLooseStringSlice(raw["changed_env"]),
		ChangedRequestParams: extractLooseStringSlice(raw["changed_request_params"]),
	}
	if g, ok := optFloat64(raw["gain_pct"]); ok {
		tune.GainPct = &g
	}
	if b, ok := optFloat64(raw["base_tps"]); ok {
		tune.BaseTPS = &b
	}
	if t, ok := optFloat64(raw["tuned_tps"]); ok {
		tune.TunedTPS = &t
	}
	return sanitizeEvidenceTuning(tune)
}

func extractEvidenceTuningFromStrataDoc(raw map[string]any) *EvidenceLaunchTuning {
	tune := extractEvidenceTuningFromMap(raw)
	if tune == nil {
		return nil
	}
	if tune.BaseTPS == nil {
		if b, ok := optFloat64(raw["base_decode_tok_s"]); ok && config.IsValidTuningSpeedTPS(b) {
			tune.BaseTPS = &b
		}
	}
	if tune.TunedTPS == nil {
		if c, ok := optFloat64(raw["chosen_decode_tok_s"]); ok && config.IsValidTuningSpeedTPS(c) {
			tune.TunedTPS = &c
		}
	}
	if len(tune.ChangedArgs) == 0 {
		if argsMap := asMap(raw["args"]); len(argsMap) > 0 {
			tune.ChangedArgs = config.SanitizeTuningChangedArgs(slices.Sorted(maps.Keys(argsMap)))
		}
	}
	if len(tune.ChangedEnv) == 0 {
		if envMap := asMap(raw["env"]); len(envMap) > 0 {
			tune.ChangedEnv = config.SanitizeTuningChangedEnv(slices.Sorted(maps.Keys(envMap)))
		}
	}
	if len(tune.ChangedRequestParams) == 0 {
		if reqMap := asMap(raw["per_request"]); len(reqMap) > 0 {
			tune.ChangedRequestParams = config.SanitizeTuningChangedRequestParams(slices.Sorted(maps.Keys(reqMap)))
		}
	}
	return sanitizeEvidenceTuning(tune)
}

func stripEvidenceDriverPrefix(family string, args []string) []string {
	out := args
	if len(out) >= 2 && out[0] == "-m" {
		mod := strings.ToLower(strings.TrimSpace(out[1]))
		for _, drv := range engine.All() {
			if det, ok := engine.As[engine.DetectionSpecProvider](drv); ok {
				if slices.ContainsFunc(det.DetectionSpec().PythonEntrypointModules, func(em string) bool { return strings.EqualFold(em, mod) }) ||
					(len(det.DetectionSpec().PythonEntrypointModules) > 0 && strings.HasPrefix(mod, drv.ID()+".")) {
					out = out[2:]
					break
				}
			}
		}
	}
	if len(out) > 0 && strings.EqualFold(strings.TrimSpace(out[0]), "serve") {
		if det, ok := engine.DetectionOf(family); ok && len(det.CommandPreviewPrefix) >= 2 && strings.EqualFold(det.CommandPreviewPrefix[1], "serve") {
			out = out[1:]
		}
	}
	return out
}

func synthesizeEvidenceLaunchCommand(family string, cfg *EvidenceLaunchConfig) []string {
	drv, ok := engine.Lookup(family)
	if !ok {
		return nil
	}
	det, ok := engine.DetectionOf(drv.ID())
	if !ok || len(det.CommandPreviewPrefix) == 0 {
		return nil
	}
	cmd := slices.Clone(det.CommandPreviewPrefix)
	if cfg.ContextSize != nil && *cfg.ContextSize > 0 && drv.Capabilities().SupportsContextTuning {
		if lb, ok := engine.As[engine.LaunchArgBuilder](drv); ok {
			flags := lb.ContextFlags()
			flag := ""
			for _, f := range flags {
				if strings.HasPrefix(f, "--") {
					flag = f
					break
				}
			}
			if flag == "" && len(flags) > 0 {
				flag = flags[0]
			}
			if flag != "" {
				cmd = append(cmd, flag, strconv.FormatInt(*cfg.ContextSize, 10))
			}
		}
	}
	if cfg.GPULayers != nil && det.PreviewGPULayersFlag != "" {
		cmd = append(cmd, det.PreviewGPULayersFlag, strconv.Itoa(*cfg.GPULayers))
	}
	if cfg.Threads != nil && det.PreviewThreadsFlag != "" {
		cmd = append(cmd, det.PreviewThreadsFlag, strconv.Itoa(*cfg.Threads))
	}
	return append(cmd, cfg.StartupArgs...)
}

func extractLooseStringSlice(raw any) []string {
	if ss, ok := raw.([]string); ok {
		return slices.Clone(ss)
	}
	sl, ok := raw.([]any)
	if !ok || len(sl) == 0 {
		return nil
	}
	out := make([]string, 0, len(sl))
	for _, item := range sl {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func evIsPortOrHostFlag(key string) bool { return key == "-H" || evPortOrHostFlags[strings.ToLower(key)] }
func evHasControlRunes(s string) bool    { return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) }
func evNormFlag(key string) string       { return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(key)), "_", "-") }
func evIsCredFlag(key string) bool       { return evCredFlagsNorm[evNormFlag(key)] }
func evIsDropLocalPathFlag(key string) bool { return evDropLocalPathFlagsNorm[evNormFlag(key)] }
func evIsServerPyToken(tok string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(tok), `\`, "/"))
	return norm == "serve/server.py" || strings.HasSuffix(norm, "/serve/server.py")
}
func evLooksLikeLocalPath(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" || t == "<model>" || t == "<config>" {
		return false
	}
	if strings.HasPrefix(t, "/") || strings.HasPrefix(t, "~/") || strings.HasPrefix(t, `\\`) ||
		(len(t) >= 3 && t[1] == ':' && (t[2] == '\\' || t[2] == '/')) {
		return true
	}
	lower := strings.ToLower(t)
	return slices.ContainsFunc(evModelFileExts, func(ext string) bool { return strings.HasSuffix(lower, ext) }) ||
		strings.Contains(t, `\`) || strings.Count(t, "/") >= 2
}
func evIsCredToken(val string) bool {
	key, eqVal, _ := strings.Cut(strings.TrimSpace(val), "=")
	return evIsCredFlag(key) || evHasCredValuePrefix(key) || evHasCredValuePrefix(eqVal) || config.HasEmbeddedURLCredentials(val)
}
