package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var (
	legacyModelPathKeys   = []string{"gguf", "gguf_path", "model_path", "weights_path", "model_dir", "pack_dir", "weights_dir"}
	tokenizerPathKeys     = []string{"tokenizer", "tokenizer_path", "tokenizer_dir"}
	polystrataSecretFlags = map[string]bool{"--api-key": true, "--api-key-file": true, "--token": true, "--hf-token": true}
	qwen4TierTitles       = map[string]string{"compact": "Compact", "balanced": "Balanced", "ultra": "Ultra"}
)

func hasSecretMapping(m map[string]any) bool {
	for k, v := range m {
		up, s := strings.ToUpper(k), "None"
		if sv, ok := v.(string); ok {
			s = sv
		} else if v != nil {
			s = fmt.Sprint(v)
		}
		if ((secretKeyRe.MatchString(up) || strings.Contains(up, "AUTHORIZATION")) && strings.TrimSpace(s) != "") || hasEmbeddedURLCredentials(s) {
			return true
		}
	}
	return false
}

func CheckNoPlaintextCredentials(payload map[string]any) error {
	if apiKey, exists := payload["api_key"]; exists && apiKey != nil {
		if s, ok := apiKey.(string); !ok || strings.TrimSpace(s) != "" {
			return newPreparationError("polystrata_plaintext_credential_rejected")
		}
	}
	args, _ := asSlice(payload["args"])
	for _, item := range args {
		if s, ok := item.(string); ok {
			opt, _, _ := strings.Cut(s, "=")
			if polystrataSecretFlags[strings.ToLower(opt)] {
				return newPreparationError("polystrata_plaintext_credential_rejected")
			}
		}
	}
	if env, ok := asMap(payload["env"]); ok && hasSecretMapping(env) {
		return newPreparationError("polystrata_plaintext_credential_rejected")
	}
	for _, mcpKey := range []string{"mcp_servers", "mcpServers"} {
		for _, rawEntry := range asMapOrEmpty(payload[mcpKey]) {
			for _, subKey := range []string{"headers", "env"} {
				if sub, ok := asMap(asMapOrEmpty(rawEntry)[subKey]); ok && hasSecretMapping(sub) {
					return newPreparationError("polystrata_plaintext_credential_rejected")
				}
			}
		}
	}
	return nil
}

func OrderedBases(payload map[string]any, bases []string, rejectSymlink bool) []string {
	var ordered []string
	seen := map[string]bool{}
	if cwdPath := strings.TrimSpace(stringVal(payload["cwd"])); cwdPath != "" {
		if info, err := os.Stat(cwdPath); err == nil && info.IsDir() && (!rejectSymlink || !isSymlinkPath(cwdPath)) {
			ordered, seen[cwdPath] = append(ordered, cwdPath), true
		}
	}
	for _, b := range bases {
		if !seen[b] {
			ordered, seen[b] = append(ordered, b), true
		}
	}
	return ordered
}

func ResolveRef(raw string, bases []string) string {
	if raw == "" {
		return ""
	}
	if filepath.IsAbs(raw) {
		res, _ := safeResolveStrict(raw)
		return res
	}
	for _, b := range bases {
		if res, ok := safeResolveStrict(filepath.Join(b, raw)); ok {
			return res
		}
	}
	return ""
}

func ArgValues(args []any, flag string) []string {
	var out []string
	prefix := flag + "="
	for idx, item := range args {
		s, ok := item.(string)
		if !ok {
			continue
		}
		if s == flag && idx+1 < len(args) {
			if next, ok := args[idx+1].(string); ok {
				out = append(out, next)
			}
		} else if strings.HasPrefix(s, prefix) {
			out = append(out, s[len(prefix):])
		}
	}
	return out
}

func ExtractArgValue(args []any, flag string) (string, bool) {
	if vals := ArgValues(args, flag); len(vals) > 0 {
		return vals[0], true
	}
	return "", false
}

func inspectRuntimePayload(payload map[string]any, bases []string, checkCreds, validateQwen4 bool) (string, *int64, string, string, error) {
	if checkCreds {
		if err := CheckNoPlaintextCredentials(payload); err != nil {
			return "", nil, "", "", err
		}
	}
	baseList := OrderedBases(payload, bases, false)
	args, _ := asSlice(payload["args"])
	var modelAsset, modelFlag, fallbackTok string
	for _, flag := range []string{"--model", "--native", "--pack"} {
		if rawVal, ok := ExtractArgValue(args, flag); ok {
			if res := ResolveRef(strings.TrimSpace(rawVal), baseList); res != "" {
				modelAsset, modelFlag = res, flag
				break
			}
		}
	}
	if modelAsset == "" {
		for _, key := range legacyModelPathKeys {
			if res := ResolveRef(strings.TrimSpace(stringVal(payload[key])), baseList); res != "" {
				modelAsset, modelFlag = res, "key:"+key
				break
			}
		}
	}
	var existingCtx *int64
	for _, flag := range []string{"--max-context", "--max-ctx"} {
		if rawCtx, ok := ExtractArgValue(args, flag); ok {
			if parsed, err := strconv.ParseInt(strings.TrimSpace(rawCtx), 10, 64); err == nil && parsed > 0 {
				existingCtx = &parsed
			}
			break
		}
	}
	if existingCtx == nil {
		if cfgCtx, ok := asInt64(payload["context"]); ok && isStrictInt(payload["context"]) && cfgCtx > 0 {
			existingCtx = &cfgCtx
		}
	}
	for _, key := range tokenizerPathKeys {
		if res := ResolveRef(strings.TrimSpace(stringVal(payload[key])), baseList); res != "" {
			fallbackTok = res
			break
		}
	}
	if validateQwen4 && checkCreds && modelAsset != "" {
		if err := ValidateQwen4Assets(payload, modelAsset, baseList); err != nil {
			return "", nil, "", "", err
		}
	}
	return modelAsset, existingCtx, modelFlag, fallbackTok, nil
}

func InspectStrataPayload(payload map[string]any, bases []string, checkCredentials bool) (string, *int64, string, string, error) {
	return inspectRuntimePayload(payload, bases, checkCredentials, true)
}

func InspectPolystrataPayload(payload map[string]any, bases []string, checkCredentials bool) (string, *int64, string, string, error) {
	return inspectRuntimePayload(payload, bases, checkCredentials, false)
}

func IsQwen4Payload(payload map[string]any) bool {
	return payload["arch"] == "qwen4exp_q4_lite" || strings.HasPrefix(strings.ToLower(stringVal(payload["model_name"])), "qwen4-35b-a3b-")
}

func qwen4Tier(payload map[string]any) string {
	if low := strings.ToLower(stringVal(payload["model_name"])); strings.HasPrefix(low, "qwen4-35b-a3b-") {
		if tier := low[len("qwen4-35b-a3b-"):]; qwen4TierTitles[tier] != "" {
			return tier
		}
	}
	return ""
}

func requireQwen4Path(raw string, bases []string, wantDir int) (string, error) {
	resolved := ResolveRef(strings.TrimSpace(raw), bases)
	info, err := os.Stat(resolved)
	if resolved == "" || err != nil || (wantDir > 0 && !info.IsDir()) || (wantDir == 0 && !info.Mode().IsRegular()) {
		return "", newPreparationError("polystrata_config_model_missing")
	}
	return resolved, nil
}

func validateQwen4Experts(payload map[string]any, modelAsset string, metadata map[string]any) error {
	tier := qwen4Tier(payload)
	experts := modelAsset
	if rawExp := strings.TrimSpace(stringVal(metadata["qwen4exp.strata_experts"])); rawExp != "" {
		experts = rawExp
		if !filepath.IsAbs(experts) {
			experts = filepath.Join(filepath.Dir(modelAsset), experts)
		}
	}
	if qwen4TierTitles[tier] == "" || filepath.Base(experts) != "Qwen4-35B-A3B-"+qwen4TierTitles[tier]+".strata" || !isRegularFile(experts) ||
		(metadata["qwen4exp.strata_tier"] != nil && strings.ToLower(strings.TrimSpace(fmt.Sprint(metadata["qwen4exp.strata_tier"]))) != tier) {
		return newPreparationError("polystrata_model_unsupported")
	}
	return nil
}

func ValidateQwen4Assets(payload map[string]any, modelAsset string, bases []string) error {
	args, _ := asSlice(payload["args"])
	qwen4, suffix := IsQwen4Payload(payload), pathSuffixLower(modelAsset, false)
	var metadata map[string]any
	if qwen4 && suffix == ".gguf" && isRegularFile(modelAsset) {
		md, err := ReadGGUFMetadata(modelAsset, "qwen4exp.strata_experts", "qwen4exp.strata_tier")
		if err != nil {
			return newPreparationError("invalid_input")
		}
		if md["general.architecture"] != "qwen4exp" {
			return newPreparationError("polystrata_gguf_architecture_unsupported")
		}
		metadata = md
	}
	if !qwen4 {
		if suffix == ".strata" {
			return newPreparationError("polystrata_model_unsupported")
		}
		return nil
	}
	switch {
	case suffix == ".strata":
		if err := validateQwen4Experts(payload, modelAsset, nil); err != nil {
			return err
		}
	case metadata != nil:
		if rawExp := metadata["qwen4exp.strata_experts"]; rawExp != nil && rawExp != "" && rawExp != false && rawExp != int64(0) {
			if err := validateQwen4Experts(payload, modelAsset, metadata); err != nil {
				return err
			}
		}
		dense, packs := ArgValues(args, "--native-dense-gguf"), ArgValues(args, "--pack")
		if len(dense) == 0 || len(packs) != 1 {
			return newPreparationError("polystrata_config_model_missing")
		}
		for _, raw := range dense {
			if _, err := requireQwen4Path(raw, bases, 0); err != nil {
				return err
			}
		}
		if _, err := requireQwen4Path(packs[0], bases, 1); err != nil {
			return err
		}
	default:
		return newPreparationError("polystrata_model_unsupported")
	}
	if ple := ArgValues(args, "--ple-gguf"); len(ple) != 1 {
		return newPreparationError("polystrata_config_model_missing")
	} else if _, err := requireQwen4Path(ple[0], bases, 0); err != nil {
		return err
	}
	for _, key := range []string{"qwen4_mtp", "qwen4_loop"} {
		raw, exists := payload[key]
		if !exists || raw == nil {
			continue
		}
		s, ok := raw.(string)
		if !ok {
			return newPreparationError("polystrata_config_model_missing")
		}
		resolved, err := requireQwen4Path(s, bases, -1)
		if err != nil {
			return err
		}
		if key == "qwen4_mtp" {
			mInfo, err := os.Stat(resolved)
			if err != nil || (!mInfo.IsDir() && !mInfo.Mode().IsRegular()) {
				return newPreparationError("polystrata_config_model_missing")
			}
			target := resolved
			if mInfo.IsDir() {
				if qwen4Tier(payload) != "" {
					target = filepath.Join(filepath.Dir(resolved), "mtp-q2_0.gguf")
				} else {
					target = filepath.Join(resolved, "dense.bin")
				}
			}
			if tInfo, err := os.Stat(target); err != nil || !tInfo.Mode().IsRegular() || tInfo.Size() <= 0 {
				return newPreparationError("polystrata_config_model_missing")
			}
		}
	}
	return nil
}
