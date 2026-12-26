package tuning

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

const (
	strataTuneMaxEnvEntries = 8
	strataTuneMaxReqEntries = 8
	strataTuneMaxEnvValLen  = 128
	strataTuneMaxReqValLen  = 64
	strataTuneMaxArgValLen  = 128
)

var (
	strataEnvKeyRe    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	strataReqKeyRe    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	strataFlagNameRe  = regexp.MustCompile(`^--?[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	strataRoomGoalRe  = regexp.MustCompile(`^room:[1-9][0-9]{0,7}$`)
	strataSecretWords = []string{
		"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD",
		"AUTH", "CREDENTIAL", "COOKIE", "PRIVATE", "BEARER",
	}
	strataSafeNonCredentialTokenFlags = map[string]bool{
		"--max-num-batched-tokens": true,
	}
	strataBlockedLoaderEnv = map[string]bool{
		"DYLD_INSERT_LIBRARIES": true, "DYLD_LIBRARY_PATH": true, "DYLD_FRAMEWORK_PATH": true,
		"LD_PRELOAD": true, "PYTHONINSPECT": true, "PYTHONSTARTUP": true,
	}
	strataForbiddenOverlayFlags = map[string]bool{
		"-m": true, "-c": true, "-md": true, "-np": true,
		"--port": true, "--host": true, "--model": true, "--native": true,
		"--native-dense-gguf": true, "--ple-gguf": true, "--embd-gguf": true,
		"--expert-profile": true, "--loop-adapter": true, "--draft-model": true, "--mmproj": true,
		"--pack": true, "--config": true, "--api-key": true, "--api_key": true,
		"--api-key-file": true, "--password": true, "--passwd": true,
		"--secret": true, "--token": true, "--auth-token": true,
		"--access-token": true, "--bearer-token": true, "--hf-token": true,
		"--hf_token": true, "--openai-api-key": true, "--client-secret": true,
	}
	validStrataAnswerClasses = map[string]bool{
		"exact": true, "placement": true, "nonrepeatable": true, "quality": true,
	}
	validStrataTuneSources = map[string]bool{
		"strata_auto":     true,
		"splash_auto":     true,
		"llama_cpp_auto":  true,
		"mlx_lm_auto":     true,
		"vllm_auto":       true,
		"inferyard_sweep": true,
		"manual":          true,
	}
	validStrataTuneModes = map[string]bool{"quick": true, "thorough": true}
	validStrataTuneUses  = map[string]bool{"chat": true, "coding": true}
)

// SanitizeStrataTuneOverlay validates and normalizes a StrataTuneOverlay, rejecting secrets and forbidden flags.
func SanitizeStrataTuneOverlay(in StrataTuneOverlay) (StrataTuneOverlay, error) {
	out := StrataTuneOverlay{
		Source:       strings.TrimSpace(in.Source),
		AnswerClass:  strings.ToLower(strings.TrimSpace(in.AnswerClass)),
		AnswerNotice: strings.TrimSpace(redaction.RedactSensitiveText(in.AnswerNotice)),
		Mode:         strings.ToLower(strings.TrimSpace(in.Mode)),
		Use:          strings.ToLower(strings.TrimSpace(in.Use)),
		Goal:         strings.TrimSpace(in.Goal),
		Pairs:        max(in.Pairs, 0),
		FasterPairs:  max(in.FasterPairs, 0),
	}
	if out.Source != "" && !validStrataTuneSources[out.Source] {
		return StrataTuneOverlay{}, fmt.Errorf("invalid strata tune source %q", out.Source)
	}
	if out.AnswerClass != "" && !validStrataAnswerClasses[out.AnswerClass] {
		return StrataTuneOverlay{}, fmt.Errorf("invalid strata answer_class %q", out.AnswerClass)
	}
	if out.Mode != "" && !validStrataTuneModes[out.Mode] {
		return StrataTuneOverlay{}, fmt.Errorf("invalid strata tune mode %q", out.Mode)
	}
	if out.Use != "" && !validStrataTuneUses[out.Use] {
		return StrataTuneOverlay{}, fmt.Errorf("invalid strata tune use %q", out.Use)
	}
	if out.Goal != "" && out.Goal != "speed" && out.Goal != "room" && !strataRoomGoalRe.MatchString(out.Goal) {
		return StrataTuneOverlay{}, fmt.Errorf("invalid strata tune goal %q", out.Goal)
	}
	if in.GainPct != nil {
		if !isFinite(*in.GainPct) || *in.GainPct < -100 || *in.GainPct > 10000 {
			return StrataTuneOverlay{}, errors.New("invalid strata gain_pct")
		}
		v := *in.GainPct
		out.GainPct = &v
	}
	if in.BaseDecodeTokS != nil && isFinite(*in.BaseDecodeTokS) && *in.BaseDecodeTokS >= 0 {
		v := *in.BaseDecodeTokS
		out.BaseDecodeTokS = &v
	}
	if in.ChosenDecodeTokS != nil && isFinite(*in.ChosenDecodeTokS) && *in.ChosenDecodeTokS >= 0 {
		v := *in.ChosenDecodeTokS
		out.ChosenDecodeTokS = &v
	}
	if len(in.Args) > 0 {
		argsOut := make(map[string]any, len(in.Args))
		for _, k := range sortedMapKeys(in.Args) {
			flag := strings.TrimSpace(k)
			if !strataFlagNameRe.MatchString(flag) || isForbiddenStrataFlag(flag) {
				return StrataTuneOverlay{}, fmt.Errorf("forbidden or invalid strata flag %q", k)
			}
			v, err := sanitizeOverlayArgVal(in.Args[k])
			if err != nil {
				return StrataTuneOverlay{}, fmt.Errorf("invalid value for strata flag %q: %w", flag, err)
			}
			argsOut[flag] = v
		}
		out.Args = argsOut
	}
	if len(in.Env) > 0 {
		envOut, err := SanitizeStrataTuneEnv(in.Env, false)
		if err != nil {
			return StrataTuneOverlay{}, err
		}
		if len(envOut) > 0 {
			out.Env = envOut
		}
	}
	if len(in.PerRequest) > 0 {
		reqOut, err := SanitizeStrataTunePerRequest(in.PerRequest, false)
		if err != nil {
			return StrataTuneOverlay{}, err
		}
		if len(reqOut) > 0 {
			out.PerRequest = reqOut
		}
	}
	return out, nil
}

// SanitizeStrataTuneEnv validates non-secret environment pairs. When capEntries is true, caps at 8 entries.
func SanitizeStrataTuneEnv(in map[string]string, capEntries bool) (map[string]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	keys := sortedMapKeys(in)
	out := make(map[string]string, min(len(keys), strataTuneMaxEnvEntries))
	for _, rawKey := range keys {
		if capEntries && len(out) >= strataTuneMaxEnvEntries {
			break
		}
		k := strings.TrimSpace(rawKey)
		v := strings.TrimSpace(in[rawKey])
		if !strataEnvKeyRe.MatchString(k) || isSecretEnvKey(k) {
			return nil, fmt.Errorf("forbidden or invalid env key %q", rawKey)
		}
		if len(v) > strataTuneMaxEnvValLen || hasControlChars(v) || hasSecretValue(v) {
			return nil, fmt.Errorf("forbidden or invalid env value for %q", k)
		}
		out[k] = v
	}
	return out, nil
}

// SanitizeStrataTunePerRequest validates per-request tuning parameters.
func SanitizeStrataTunePerRequest(in map[string]any, capEntries bool) (map[string]any, error) {
	if len(in) == 0 {
		return nil, nil
	}
	keys := sortedMapKeys(in)
	out := make(map[string]any, min(len(keys), strataTuneMaxReqEntries))
	for _, rawKey := range keys {
		if capEntries && len(out) >= strataTuneMaxReqEntries {
			break
		}
		k := strings.TrimSpace(rawKey)
		if !strataReqKeyRe.MatchString(k) || isSecretEnvKey(k) {
			return nil, fmt.Errorf("forbidden or invalid per_request key %q", rawKey)
		}
		v, err := sanitizeReqScalar(in[rawKey])
		if err != nil {
			return nil, fmt.Errorf("invalid per_request value for %q: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

func decodeAllJSONObjects(raw []byte) []map[string]any {
	var objs []map[string]any
	for pos := 0; pos < len(raw); {
		idx := bytes.IndexByte(raw[pos:], '{')
		if idx < 0 {
			break
		}
		start := pos + idx
		dec := json.NewDecoder(bytes.NewReader(raw[start:]))
		dec.UseNumber()
		var doc map[string]any
		if err := dec.Decode(&doc); err == nil && doc != nil {
			objs = append(objs, doc)
			adv := int(dec.InputOffset())
			if adv <= 0 {
				adv = 1
			}
			pos = start + adv
		} else {
			pos = start + 1
		}
	}
	return objs
}

func isStrataPrimaryObject(doc map[string]any) bool {
	if _, ok := doc["ok"].(bool); ok {
		return true
	}
	if _, ok := doc["result"].(map[string]any); ok {
		return true
	}
	if _, ok := doc["plan"].(map[string]any); ok {
		return true
	}
	if errVal, exists := doc["error"]; exists && errVal != nil {
		return true
	}
	return firstStr(doc, "outcome") != ""
}

func hasStrataTuneResultSchema(doc map[string]any) bool {
	if firstStr(doc, "outcome") != "" {
		return true
	}
	for _, k := range []string{"settings", "gain_pct", "base", "chosen", "pairs", "faster_pairs", "answers"} {
		if _, exists := doc[k]; exists {
			return true
		}
	}
	return false
}

func isStrataSecondaryObject(doc map[string]any) bool {
	if hasStrataTuneResultSchema(doc) {
		return true
	}
	if _, ok := doc["supported"].(bool); ok {
		return true
	}
	if _, ok := doc["try"].([]any); ok {
		return true
	}
	return false
}

func decodeFirstJSONObject(raw []byte) (map[string]any, error) {
	if !bytes.ContainsRune(raw, '{') {
		return nil, errors.New("no json object in output")
	}
	objs := decodeAllJSONObjects(raw)
	if len(objs) == 0 {
		return nil, errors.New("invalid json object")
	}
	for i := len(objs) - 1; i >= 0; i-- {
		if isStrataPrimaryObject(objs[i]) {
			return objs[i], nil
		}
	}
	for i := len(objs) - 1; i >= 0; i-- {
		if isStrataSecondaryObject(objs[i]) {
			return objs[i], nil
		}
	}
	return objs[len(objs)-1], nil
}

func extractStrataError(doc map[string]any) (string, string) {
	if errObj, ok := doc["error"].(map[string]any); ok {
		return firstStrOrNum(errObj, "code"), redaction.RedactSensitiveText(firstStr(errObj, "message", "detail"))
	}
	if errStr, ok := doc["error"].(string); ok && strings.TrimSpace(errStr) != "" {
		return "", redaction.RedactSensitiveText(strings.TrimSpace(errStr))
	}
	return firstStrOrNum(doc, "code"), redaction.RedactSensitiveText(firstStr(doc, "message", "reason"))
}

func isStrataExplicitUnsupported(code, msg string, exitCode int) bool {
	c := strings.ToLower(strings.TrimSpace(code))
	if c == "no_tuning_needed" || c == "unsupported" || c == "not_supported" {
		return true
	}
	if exitCode != 0 && exitCode != 2 {
		return false
	}
	m := strings.ToLower(strings.TrimSpace(msg))
	return strings.Contains(m, "needs no tuning") || strings.Contains(m, "no tuning needed") || strings.Contains(m, "not supported") || strings.Contains(m, "not applicable")
}

func parseStrataPlanObj(planObj map[string]any, opts StrataTuneOptions) StrataTunePlan {
	supported := true
	if s, ok := planObj["supported"].(bool); ok {
		supported = s
	}
	plan := StrataTunePlan{
		Supported:         supported,
		UnsupportedReason: redaction.RedactSensitiveText(firstStr(planObj, "unsupported_reason", "reason")),
		Model:             firstStr(planObj, "model", "model_name"),
		Mode:              firstNonEmptyStr(firstStr(planObj, "mode"), opts.Mode),
		Goal:              firstNonEmptyStr(firstStr(planObj, "goal"), opts.Goal),
		Use:               firstNonEmptyStr(firstStr(planObj, "use"), opts.Use),
		RawPlan:           maps.Clone(planObj),
	}
	if est, ok := firstFloat(planObj, "estimated_minutes", "est_minutes", "minutes"); ok {
		plan.EstimatedMinutes = &est
	} else if sec, ok := firstFloat(planObj, "estimated_seconds", "est_seconds"); ok {
		m := sec / 60.0
		plan.EstimatedMinutes = &m
	}
	if rawTry, ok := planObj["try"].([]any); ok {
		for _, item := range rawTry {
			switch x := item.(type) {
			case string:
				if t := strings.TrimSpace(x); t != "" {
					plan.Try = append(plan.Try, StrataTunePlanArm{Name: t})
				}
			case map[string]any:
				plan.Try = append(plan.Try, StrataTunePlanArm{
					Name:        firstStr(x, "name", "id", "arm", "knob"),
					Description: firstStr(x, "label", "description", "summary"),
					Knob:        firstStr(x, "knob", "flag"),
					Value:       x["value"],
					AnswerClass: strings.ToLower(firstStr(x, "answer_class", "class")),
				})
			}
		}
	}
	for _, skipKey := range []string{"skipped", "left_out"} {
		if rawSkip, ok := planObj[skipKey].([]any); ok {
			for _, item := range rawSkip {
				switch x := item.(type) {
				case string:
					if t := strings.TrimSpace(x); t != "" {
						plan.Skipped = append(plan.Skipped, StrataTunePlanSkipped{Name: t})
					}
				case map[string]any:
					plan.Skipped = append(plan.Skipped, StrataTunePlanSkipped{
						Name:   firstStr(x, "label", "name", "id", "arm", "knob"),
						Reason: firstStr(x, "reason", "why", "message"),
					})
				}
			}
		}
	}
	return plan
}

func parseStrataTuneResultObj(resObj map[string]any, opts StrataTuneOptions, exitCode int) (StrataTuneResult, error) {
	rawOutcome := strings.ToLower(firstStr(resObj, "outcome"))
	errCode, msg := firstStrOrNum(resObj, "code", "reason_code"), redaction.RedactSensitiveText(firstStr(resObj, "message"))
	if rawOutcome == "cancelled" || exitCode == 130 {
		return StrataTuneResult{Outcome: "cancelled", Supported: true, ErrorCode: errCode, Message: firstNonEmptyStr(msg, "cancelled"), RawResult: maps.Clone(resObj)}, nil
	}
	if rawOutcome == "unsupported" {
		return StrataTuneResult{Outcome: "unsupported", Supported: false, ErrorCode: errCode, Message: msg, RawResult: maps.Clone(resObj)}, nil
	}
	if !hasStrataTuneResultSchema(resObj) {
		errMsg := firstNonEmptyStr(msg, "missing recognized strata tune result payload")
		return StrataTuneResult{
			Outcome: "failed", Supported: true,
			ErrorCode: firstNonEmptyStr(errCode, "invalid_result_payload"),
			Message:   errMsg, RawResult: maps.Clone(resObj),
		}, errors.New(errMsg)
	}
	isKnownOK := rawOutcome == "" || rawOutcome == "improved" || rawOutcome == "tuned" || rawOutcome == "default_confirmed" || rawOutcome == "no_gain"
	if !isKnownOK || exitCode != 0 {
		errMsg := firstNonEmptyStr(msg, rawOutcome, fmt.Sprintf("strata tune exited with code %d", exitCode))
		return StrataTuneResult{Outcome: "failed", Supported: true, ErrorCode: firstNonEmptyStr(errCode, rawOutcome), Message: errMsg, RawResult: maps.Clone(resObj)}, errors.New(errMsg)
	}
	settings, _ := resObj["settings"].(map[string]any)
	answers, _ := resObj["answers"].(map[string]any)
	baseObj, _ := resObj["base"].(map[string]any)
	chosenObj, _ := resObj["chosen"].(map[string]any)
	ov := StrataTuneOverlay{
		Source: "strata_auto", AnswerClass: strings.ToLower(firstStr(answers, "class")),
		AnswerNotice: firstStr(answers, "notice", "message"), Mode: firstNonEmptyStr(firstStr(resObj, "mode"), opts.Mode),
		Use: firstNonEmptyStr(firstStr(resObj, "use"), opts.Use), Goal: firstNonEmptyStr(firstStr(resObj, "goal"), opts.Goal),
		Pairs: int(firstInt(resObj, "pairs")), FasterPairs: int(firstInt(resObj, "faster_pairs")),
	}
	if g, ok := firstFloat(resObj, "gain_pct"); ok {
		ov.GainPct = &g
	}
	if b, ok := firstFloat(baseObj, "decode_tok_s", "tok_s"); ok {
		ov.BaseDecodeTokS = &b
	}
	if c, ok := firstFloat(chosenObj, "decode_tok_s", "tok_s"); ok {
		ov.ChosenDecodeTokS = &c
	}
	if rawArgs, ok := settings["args"].(map[string]any); ok && len(rawArgs) > 0 {
		ov.Args = maps.Clone(rawArgs)
	}
	if rawEnv, ok := settings["env"].(map[string]any); ok && len(rawEnv) > 0 {
		ov.Env = make(map[string]string, len(rawEnv))
		for k, v := range rawEnv {
			if v != nil {
				ov.Env[k] = fmt.Sprint(v)
			}
		}
	}
	if rawReq, ok := settings["per_request"].(map[string]any); ok && len(rawReq) > 0 {
		ov.PerRequest = maps.Clone(rawReq)
	}
	sanitized, err := SanitizeStrataTuneOverlay(ov)
	if err != nil {
		return StrataTuneResult{Outcome: "failed", Supported: true, Message: err.Error()}, err
	}
	outcome := "no_gain"
	if rawOutcome == "improved" || rawOutcome == "tuned" || (rawOutcome == "" && (sanitized.HasChanges() || (sanitized.GainPct != nil && *sanitized.GainPct > 0))) {
		outcome = "tuned"
	}
	return StrataTuneResult{
		Outcome: outcome, Supported: true, Overlay: sanitized,
		GainPct: sanitized.GainPct, BaseDecodeTokS: sanitized.BaseDecodeTokS,
		ChosenDecodeTokS: sanitized.ChosenDecodeTokS, Pairs: sanitized.Pairs,
		FasterPairs: sanitized.FasterPairs, AnswerClass: sanitized.AnswerClass,
		AnswerNotice: sanitized.AnswerNotice, RawResult: maps.Clone(resObj),
	}, nil
}

func isSecretEnvKey(key string) bool {
	up := strings.ToUpper(strings.TrimSpace(key))
	if up == "" || strataBlockedLoaderEnv[up] || strings.HasPrefix(up, "DYLD_") {
		return true
	}
	for _, w := range strataSecretWords {
		if strings.Contains(up, w) {
			return true
		}
	}
	return false
}

func isForbiddenStrataFlag(flag string) bool {
	low := strings.ToLower(strings.TrimSpace(flag))
	if strataForbiddenOverlayFlags[low] {
		return true
	}
	up := strings.ToUpper(low)
	for _, w := range strataSecretWords {
		if w == "KEY" {
			if strings.Contains(up, "API-KEY") || strings.Contains(up, "API_KEY") || strings.Contains(up, "PRIVATE-KEY") || strings.Contains(up, "ACCESS-KEY") {
				return true
			}
			continue
		}
		if w == "TOKEN" && strataSafeNonCredentialTokenFlags[low] {
			continue
		}
		if strings.Contains(up, w) {
			return true
		}
	}
	return false
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func hasSecretValue(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(low, "sk-") || proctree.HasEmbeddedURLCredentials(s)
}

func sanitizeScalarValue(raw any, allowNil, allowEmpty bool, maxLen int) (any, error) {
	switch v := raw.(type) {
	case nil:
		if allowNil {
			return nil, nil
		}
		return nil, errors.New("nil scalar value")
	case bool:
		return v, nil
	case string:
		t := strings.TrimSpace(v)
		if (!allowEmpty && t == "") || len(t) > maxLen || hasControlChars(t) || hasSecretValue(t) {
			return nil, errors.New("invalid string value")
		}
		return t, nil
	case int, int64, float64, float32, json.Number:
		return normalizeJSONScalarNumber(v)
	default:
		return nil, errors.New("unsupported value type")
	}
}

func sanitizeOverlayArgVal(raw any) (any, error) {
	return sanitizeScalarValue(raw, true, true, strataTuneMaxArgValLen)
}
func sanitizeReqScalar(raw any) (any, error) {
	return sanitizeScalarValue(raw, false, false, strataTuneMaxReqValLen)
}

func normalizeJSONScalarNumber(raw any) (any, error) {
	if num, ok := raw.(json.Number); ok {
		s := strings.TrimSpace(num.String())
		if !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i, nil
			}
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || !isFinite(f) {
			return nil, errors.New("non-finite number")
		}
		return f, nil
	}
	f, ok := asFiniteFloat64(raw)
	if !ok {
		return nil, errors.New("non-finite number")
	}
	if i := int64(f); float64(i) == f && !math.Signbit(f) {
		return i, nil
	}
	return f, nil
}

func sortedMapKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func firstStrOrNum(m map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if t := strings.TrimSpace(v); t != "" {
				return t
			}
		case json.Number:
			if t := strings.TrimSpace(v.String()); t != "" {
				return t
			}
		case int, int64, float64:
			return fmt.Sprint(v)
		}
	}
	return ""
}

func firstFloat(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		if f, ok := asFiniteFloat64(m[k]); ok {
			return f, true
		}
	}
	return 0, false
}

func firstInt(m map[string]any, keys ...string) int64 {
	f, _ := firstFloat(m, keys...)
	return int64(f)
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
