package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var (
	legacyModelPathKeys = []string{
		"gguf", "gguf_path", "model_path", "weights_path", "model_dir", "pack_dir", "weights_dir",
	}
	tokenizerPathKeys = []string{"tokenizer", "tokenizer_path", "tokenizer_dir"}

	polystrataSecretFlags = map[string]bool{
		"--api-key":      true,
		"--api-key-file": true,
		"--token":        true,
		"--hf-token":     true,
	}

	// PolystrataSupportedGGUFArchs mirrors contracts/engine_profiles.py.
	PolystrataSupportedGGUFArchs = map[string]bool{
		"qwen4exp": true, "qwen35moe": true, "gemma4": true, "lfm2moe": true,
		"flint": true, "glm5-next": true, "glm5next": true, "deepseek4": true,
		"kolibri1": true, "clover_moe": true,
	}
)

func hasSecretMapping(m map[string]any) bool {
	for k, v := range m {
		up := strings.ToUpper(k)
		vs := strings.TrimSpace(anyToString(v))
		if (secretKeyRe.MatchString(up) || strings.Contains(up, "AUTHORIZATION")) && vs != "" {
			return true
		}
		if hasEmbeddedURLCredentials(anyToString(v)) {
			return true
		}
	}
	return false
}

func anyToString(v any) string {
	if v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// CheckNoPlaintextCredentials mirrors config/local_engines/polystrata.py:check_no_plaintext_credentials.
func CheckNoPlaintextCredentials(payload map[string]any) error {
	if apiKey, exists := payload["api_key"]; exists && apiKey != nil {
		if s, ok := apiKey.(string); !ok || strings.TrimSpace(s) != "" {
			return newPreparationError("polystrata_plaintext_credential_rejected")
		}
	}
	if args, ok := asSlice(payload["args"]); ok {
		for _, item := range args {
			if s, ok := item.(string); ok {
				opt, _, _ := strings.Cut(s, "=")
				if polystrataSecretFlags[strings.ToLower(opt)] {
					return newPreparationError("polystrata_plaintext_credential_rejected")
				}
			}
		}
	}
	if env, ok := asMap(payload["env"]); ok && hasSecretMapping(env) {
		return newPreparationError("polystrata_plaintext_credential_rejected")
	}
	for _, mcpKey := range []string{"mcp_servers", "mcpServers"} {
		if mcp, ok := asMap(payload[mcpKey]); ok {
			for _, rawEntry := range mcp {
				if entry, ok := asMap(rawEntry); ok {
					for _, subKey := range []string{"headers", "env"} {
						if sub, ok := asMap(entry[subKey]); ok && hasSecretMapping(sub) {
							return newPreparationError("polystrata_plaintext_credential_rejected")
						}
					}
				}
			}
		}
	}
	return nil
}

// OrderedBases mirrors polystrata_assets.py:ordered_bases.
func OrderedBases(payload map[string]any, bases []string, rejectSymlink bool) []string {
	var ordered []string
	seen := map[string]bool{}
	if cwdVal, ok := payload["cwd"].(string); ok && strings.TrimSpace(cwdVal) != "" {
		cwdPath := strings.TrimSpace(cwdVal)
		info, err := os.Stat(cwdPath)
		if err == nil && info.IsDir() && (!rejectSymlink || !isSymlinkPath(cwdPath)) {
			ordered = append(ordered, cwdPath)
			seen[cwdPath] = true
		}
	}
	for _, b := range bases {
		if !seen[b] {
			ordered = append(ordered, b)
			seen[b] = true
		}
	}
	return ordered
}

// ResolveRef mirrors polystrata_assets.py:resolve_ref.
func ResolveRef(raw string, bases []string) string {
	if raw == "" {
		return ""
	}
	if filepath.IsAbs(raw) {
		if res, ok := safeResolveStrict(raw); ok {
			return res
		}
		return ""
	}
	for _, b := range bases {
		joined := filepath.Join(b, raw)
		if res, ok := safeResolveStrict(joined); ok {
			return res
		}
	}
	return ""
}

// ArgValues mirrors polystrata_assets.py:arg_values.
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

// ExtractArgValue mirrors polystrata_assets.py:extract_arg_value.
func ExtractArgValue(args []any, flag string) (string, bool) {
	vals := ArgValues(args, flag)
	if len(vals) == 0 {
		return "", false
	}
	return vals[0], true
}

func inspectRuntimeConfigPayload(
	payload map[string]any, bases []string, checkCredentials bool,
) (modelAsset string, existingCtx *int64, modelFlag string, fallbackTokenizer string, baseList []string, err error) {
	if checkCredentials {
		if err := CheckNoPlaintextCredentials(payload); err != nil {
			return "", nil, "", "", nil, err
		}
	}
	baseList = OrderedBases(payload, bases, false)
	args, _ := asSlice(payload["args"])

	for _, flag := range []string{"--model", "--native", "--pack"} {
		if rawVal, ok := ExtractArgValue(args, flag); ok && strings.TrimSpace(rawVal) != "" {
			if res := ResolveRef(strings.TrimSpace(rawVal), baseList); res != "" {
				modelAsset = res
				modelFlag = flag
				break
			}
		}
	}
	if modelAsset == "" {
		for _, key := range legacyModelPathKeys {
			if raw, ok := payload[key].(string); ok && strings.TrimSpace(raw) != "" {
				if res := ResolveRef(strings.TrimSpace(raw), baseList); res != "" {
					modelAsset = res
					modelFlag = "key:" + key
					break
				}
			}
		}
	}

	rawCtx, hasRawCtx := ExtractArgValue(args, "--max-context")
	if !hasRawCtx {
		rawCtx, hasRawCtx = ExtractArgValue(args, "--max-ctx")
	}
	if hasRawCtx {
		if parsed, pErr := strconv.ParseInt(strings.TrimSpace(rawCtx), 10, 64); pErr == nil && parsed > 0 {
			existingCtx = &parsed
		}
	}
	if existingCtx == nil {
		if cfgCtx, ok := asInt64(payload["context"]); ok && isStrictInt(payload["context"]) && cfgCtx > 0 {
			existingCtx = &cfgCtx
		}
	}

	for _, key := range tokenizerPathKeys {
		if raw, ok := payload[key].(string); ok && strings.TrimSpace(raw) != "" {
			if res := ResolveRef(strings.TrimSpace(raw), baseList); res != "" {
				fallbackTokenizer = res
				break
			}
		}
	}
	return modelAsset, existingCtx, modelFlag, fallbackTokenizer, baseList, nil
}

// InspectStrataPayload validates and extracts model/context references for
// official Strata runtime JSON payloads, including Qwen4 pack validation.
func InspectStrataPayload(
	payload map[string]any, bases []string, checkCredentials bool,
) (modelAsset string, existingCtx *int64, modelFlag string, fallbackTokenizer string, err error) {
	modelAsset, existingCtx, modelFlag, fallbackTokenizer, baseList, err := inspectRuntimeConfigPayload(payload, bases, checkCredentials)
	if err != nil {
		return "", nil, "", "", err
	}
	if checkCredentials && modelAsset != "" {
		if err := ValidateQwen4Assets(payload, modelAsset, baseList); err != nil {
			return "", nil, "", "", err
		}
	}
	return modelAsset, existingCtx, modelFlag, fallbackTokenizer, nil
}

// InspectPolystrataPayload validates and extracts model/context references for
// PolyStrata runtime JSON payloads without coupling to Strata Qwen4 validation.
func InspectPolystrataPayload(
	payload map[string]any, bases []string, checkCredentials bool,
) (modelAsset string, existingCtx *int64, modelFlag string, fallbackTokenizer string, err error) {
	modelAsset, existingCtx, modelFlag, fallbackTokenizer, _, err = inspectRuntimeConfigPayload(payload, bases, checkCredentials)
	if err != nil {
		return "", nil, "", "", err
	}
	return modelAsset, existingCtx, modelFlag, fallbackTokenizer, nil
}
