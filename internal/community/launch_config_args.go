package community

import (
	"strings"

	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

var (
	forbiddenLaunchCredentialFlags = map[string]bool{
		"--api-key": true, "--api_key": true, "--api-key-file": true, "-k": true,
		"--password": true, "--passwd": true, "--secret": true, "--token": true,
		"--auth-token": true, "--access-token": true, "--bearer-token": true,
		"-hft": true, "--hf-token": true, "--hf_token": true,
		"--openai-api-key": true, "--client-secret": true,
	}
	safeTokenCountFlags = map[string]bool{
		"--max-tokens": true, "--max_tokens": true,
		"--max-num-batched-tokens": true, "--max_num_batched_tokens": true,
		"--max-output-tokens": true, "--max_output_tokens": true,
		"--max-completion-tokens": true, "--max_completion_tokens": true,
		"--draft-tokens": true, "--draft_tokens": true,
		"--spec-draft-tokens": true, "--spec_draft_tokens": true,
		"--num-speculative-tokens": true, "--num_speculative_tokens": true,
		"--max-tokens-per-request": true, "--max_tokens_per_request": true,
	}
)

func isLaunchCredentialFlag(flagLower string) bool {
	if forbiddenLaunchCredentialFlags[flagLower] {
		return true
	}
	return strings.HasPrefix(flagLower, "-") && !safeTokenCountFlags[flagLower] && isSecretLaunchKey(flagLower)
}

func isLaunchCredentialToken(tok string) bool {
	trimmed := strings.TrimSpace(tok)
	if trimmed == "" {
		return false
	}
	key, val, hasEq := strings.Cut(trimmed, "=")
	if isLaunchCredentialFlag(strings.ToLower(key)) {
		return true
	}
	if redaction.HasCredentialValue(trimmed) || proctree.HasEmbeddedURLCredentials(trimmed) {
		return true
	}
	if hasEq {
		v := strings.TrimSpace(val)
		if redaction.HasCredentialValue(v) || proctree.HasEmbeddedURLCredentials(v) {
			return true
		}
	}
	return false
}

func sanitizeLaunchStartupArgs(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	filtered := make([]string, 0, min(len(raw), MaxLaunchStartupArgs))
	for i := 0; i < len(raw) && len(filtered) < MaxLaunchStartupArgs; i++ {
		tok := strings.TrimSpace(raw[i])
		if tok == "" || len(tok) > MaxLaunchTokenLen || hasControlRunes(tok) {
			continue
		}
		key, val, hasEq := strings.Cut(tok, "=")
		lowKey := strings.ToLower(key)
		if isLaunchCredentialToken(tok) {
			if !hasEq && isLaunchCredentialFlag(lowKey) && i+1 < len(raw) {
				i++
			}
			continue
		}
		if lowKey == "--weights" {
			if hasEq {
				if !looksLikeLocalPath(val) {
					filtered = append(filtered, tok)
				}
				continue
			}
			if i+1 < len(raw) {
				next := strings.TrimSpace(raw[i+1])
				i++
				if next != "" && !looksLikeLocalPath(next) && !isLaunchCredentialToken(next) && len(next) <= MaxLaunchTokenLen && !hasControlRunes(next) && len(filtered)+2 <= MaxLaunchStartupArgs {
					filtered = append(filtered, tok, next)
				}
			}
			continue
		}
		if mmprojPathFlags[lowKey] {
			if hasEq {
				if looksLikeLocalPath(val) {
					filtered = append(filtered, key+"=<mmproj>")
				} else if val != "" && !isLaunchCredentialToken(val) {
					filtered = append(filtered, tok)
				}
				continue
			}
			if i+1 < len(raw) {
				next := strings.TrimSpace(raw[i+1])
				i++
				if looksLikeLocalPath(next) && len(filtered)+2 <= MaxLaunchStartupArgs {
					filtered = append(filtered, tok, "<mmproj>")
				} else if next != "" && !isLaunchCredentialToken(next) && len(next) <= MaxLaunchTokenLen && !hasControlRunes(next) && len(filtered)+2 <= MaxLaunchStartupArgs {
					filtered = append(filtered, tok, next)
				}
			}
			continue
		}
		if dropLocalPathFlags[lowKey] || portOrHostFlags[lowKey] || ctxFlags[lowKey] || modelPathFlags[lowKey] || configPathFlags[lowKey] {
			if !hasEq && i+1 < len(raw) {
				i++
			}
			continue
		}
		if isServerPyScriptToken(tok) || looksLikeLocalPath(tok) || (hasEq && looksLikeLocalPath(val)) {
			continue
		}
		filtered = append(filtered, tok)
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}
