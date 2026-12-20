package preparation

import (
	"context"
	"os"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

type candBundleTarget struct {
	resolvedPath string
	bundle       map[string]any
	out          string
	rawOut       string
	bundleRaw    []byte
	bundleSrc    string
}

func candModelKind(modelPath string) (string, error) {
	info, err := os.Stat(modelPath)
	if err != nil {
		return "", provisioning.NewPrepError("local_engine_model_unreadable", 2, nil)
	}
	if info.IsDir() {
		return "directory", nil
	}
	if info.Mode().IsRegular() {
		switch lowerSuffix(modelPath) {
		case ".gguf":
			return "gguf", nil
		case ".strata":
			return "strata", nil
		case ".ninfer":
			return "ninfer", nil
		}
	}
	return "", provisioning.NewPrepError("local_engine_model_unreadable", 2, nil)
}

func candBundleHasSVG(bundle map[string]any) bool {
	cases, ok := bundle["cases"].([]any)
	if !ok {
		return false
	}
	for _, raw := range cases {
		if cm, ok := raw.(map[string]any); ok && strVal(cm["category"]) == "svg" {
			return true
		}
	}
	return false
}

func candBundleTargetMaxTokens(bundle map[string]any, resolvedMode string) int {
	hints := bundles.EffectiveExecutionHints(bundle, "")
	hasSVG := candBundleHasSVG(bundle)
	if resolvedMode == "on" {
		if v, ok := strictInt(hints["reasoning_max_tokens"]); ok && v > 0 {
			return int(v)
		}
		if hasSVG {
			return MaxGenerationTokens
		}
		return 4096
	}
	if v, ok := strictInt(hints["default_max_tokens"]); ok && v > 0 {
		return int(v)
	}
	if hasSVG {
		return DefaultContextSize
	}
	return 512
}

func candResolveBundleMaxTokens(bundle map[string]any, contextSize int, explicitMaxTokens *int, resolvedMode string) int {
	if explicitMaxTokens != nil {
		return *explicitMaxTokens
	}
	target := candBundleTargetMaxTokens(bundle, resolvedMode)
	margin := 256
	if half := contextSize / 2; half < margin {
		margin = half
	}
	headroom := contextSize - margin
	if headroom < 1 {
		headroom = 1
	}
	return min(target, headroom, MaxGenerationTokens)
}

func candBatchTargetMaxTokens(targets []candBundleTarget, resolvedMode string) int {
	best := 0
	for _, t := range targets {
		v := min(candBundleTargetMaxTokens(t.bundle, resolvedMode), MaxGenerationTokens)
		if v > best {
			best = v
		}
	}
	return best
}

func candDefaultBatchContext(targets []candBundleTarget, resolvedMode, modelPath string) int {
	maxTok := candBatchTargetMaxTokens(targets, resolvedMode)
	return raiseContextForTarget(DefaultContextSize, &maxTok, modelPath)
}

func candDefaultBundleTimeoutSeconds(bundle map[string]any, resolvedMode string) int {
	if resolvedMode == "on" && candBundleHasSVG(bundle) {
		return 1200
	}
	return 600
}

func candPyTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func candPyOrChain(vals ...any) any {
	var last any
	for _, v := range vals {
		last = v
		if candPyTruthy(v) {
			return v
		}
	}
	return last
}

func candQwen4PreparedReasoningMode(modelInput string) string {
	cfgFile := selectPolystrataConfig(modelInput)
	if cfgFile == "" {
		return ""
	}
	parsed, err := readStrictJSON(cfgFile, "polystrata_config_invalid")
	if err != nil {
		return ""
	}
	payload, ok := parsed.(map[string]any)
	if !ok || payload == nil || !config.IsQwen4Payload(payload) {
		return ""
	}
	effort := candPyOrChain(payload["reasoning_effort"], payload["effort"], payload["thinking"])
	if effort == nil {
		return "on"
	}
	s := strings.ToLower(strings.TrimSpace(anyToString(effort)))
	if s == "off" || s == "none" || s == "false" {
		return "off"
	}
	return "on"
}

func candReasoningModes(family, rawMode, modelInput string) (string, string) {
	if !isStrataFamily(family) {
		mode := rawMode
		if mode == "" {
			mode = "on"
		}
		return mode, mode
	}
	inherited := ""
	if rawMode == "" {
		inherited = candQwen4PreparedReasoningMode(modelInput)
	}
	resolved := rawMode
	if resolved == "" && inherited == "" {
		resolved = "on"
	}
	budget := rawMode
	if budget == "" {
		budget = inherited
	}
	if budget == "" {
		budget = "on"
	}
	return resolved, budget
}

func candReadTokenizerConfigJSON(path string) ([]byte, map[string]any, bool, error) {
	parsed, err := readStrictJSON(path, "invalid_input")
	if err != nil {
		return nil, nil, false, err
	}
	obj, ok := parsed.(map[string]any)
	if !ok || obj == nil {
		return nil, nil, false, nil
	}
	if val, ok := obj["chat_template"].(string); ok && strings.TrimSpace(val) != "" {
		return []byte(val), obj, true, nil
	}
	return nil, obj, false, nil
}

func candReadTemplateFile(path string) ([]byte, bool, error) {
	if lowerSuffix(path) == ".json" {
		found, obj, ok, err := candReadTokenizerConfigJSON(path)
		if err != nil || ok {
			return found, ok, err
		}
		dir, _ := splitRawParentBase(path)
		if custom, customOK := platforms.ReadCustomTokenizerChatTemplate(dir, obj); customOK {
			return custom, true, nil
		}
		return nil, false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, false, nil
	}
	return raw, true, nil
}

func candReadDirTemplate(dir string) ([]byte, bool, error) {
	var tokObj map[string]any
	if tokPath := evidence.JoinRaw(dir, "tokenizer_config.json"); isRegularFile(tokPath) {
		found, obj, ok, err := candReadTokenizerConfigJSON(tokPath)
		if err != nil || ok {
			return found, ok, err
		}
		tokObj = obj
	}
	if jinjaPath := evidence.JoinRaw(dir, "chat_template.jinja"); isRegularFile(jinjaPath) {
		found, ok, err := candReadTemplateFile(jinjaPath)
		if err != nil || ok {
			return found, ok, err
		}
	}
	if tokObj != nil {
		if custom, ok := platforms.ReadCustomTokenizerChatTemplate(dir, tokObj); ok {
			return custom, true, nil
		}
	}
	return nil, false, nil
}

func candReadModelTemplate(modelPath, fallbackTokenizer string) (string, []byte, error) {
	if isRegularFile(modelPath) && lowerSuffix(modelPath) == ".gguf" {
		md, raw, err := candReadGGUFTemplate(modelPath)
		if err != nil {
			return "", nil, err
		}
		display := strVal(md["general.name"])
		if display == "" {
			display = pathStem(modelPath)
		}
		return display, raw, nil
	}
	searchDirs := []string{modelPath, evidence.JoinRaw(modelPath, "tokenizer")}
	if fallbackTokenizer != "" {
		if isRegularFile(fallbackTokenizer) {
			found, ok, err := candReadTemplateFile(fallbackTokenizer)
			if err != nil {
				return "", nil, err
			}
			if ok {
				return pathBaseRaw(modelPath), found, nil
			}
		} else {
			searchDirs = append(searchDirs, fallbackTokenizer)
		}
	}
	for _, dir := range searchDirs {
		if !isDir(dir) {
			continue
		}
		found, ok, err := candReadDirTemplate(dir)
		if err != nil {
			return "", nil, err
		}
		if ok {
			return pathBaseRaw(modelPath), found, nil
		}
	}
	return "", nil, provisioning.NewPrepError("local_engine_chat_template_unavailable", 2, nil)
}

func candEnvironmentSnapshot(ctx context.Context, opts CreateCandidateOptions) map[string]any {
	if opts.EnvSnapshot != nil {
		if snap, err := opts.EnvSnapshot(ctx); err == nil && snap != nil {
			return snap
		}
		return map[string]any{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	snap, err := platforms.EnvironmentSnapshot(ctx, nil)
	if err != nil || snap == nil {
		return map[string]any{}
	}
	return snap
}
