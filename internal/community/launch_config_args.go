package community

import (
	"strconv"
	"strings"

	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

var (
	modelPathFlags = map[string]bool{
		"-m": true, "--model": true, "--model-path": true, "--model-dir": true, "--weights": true,
	}
	configPathFlags = map[string]bool{
		"--config": true,
	}
	mmprojPathFlags = map[string]bool{
		"--mmproj": true,
	}
	dropLocalPathFlags = map[string]bool{
		"--paged-ssd-cache-dir": true, "--base-path": true, "--log-file": true, "--lora": true,
		"--cache-dir": true, "--chat-template": true, "--chat-template-file": true,
		"--serve-record": true, "-md": true, "--model-draft": true, "--draft-model": true, "--ple": true, "--ple-gguf": true,
	}
	portOrHostFlags = map[string]bool{
		"--port": true, "-p": true, "--host": true, "-h": true,
	}
	ctxFlags = map[string]bool{
		"-c": true, "--ctx-size": true, "--context-length": true, "--max-model-len": true,
		"--max-context": true, "--max-ctx": true,
	}
	gpuLayerFlags = map[string]bool{
		"--n-gpu-layers": true, "-ngl": true, "--gpu-layers": true,
	}
	threadFlags = map[string]bool{
		"--threads": true, "-t": true,
	}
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

type launchTokenScanOptions struct {
	commandTemplate    bool
	maxTokens          int
	enforceTokenBounds bool
	keepNonPathWeights bool
	extractContext     bool
	extractGPULayers   bool
	extractThreads     bool
	extractConfigPath  bool
	dropGPULayerFlags  bool
	dropThreadFlags    bool
	dropEngineFlag     bool
}

type launchTokenScanResult struct {
	tokens      []string
	contextSize *int64
	gpuLayers   *int
	threads     *int
	configPath  string
}

func isValidLaunchToken(tok string) bool {
	return tok != "" && len(tok) <= MaxLaunchTokenLen && !hasControlRunes(tok)
}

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

func appendCommandPathFlag(out, raw []string, idx *int, tok, key, val string, hasEq bool, placeholder string, maxTokens int) []string {
	if hasEq {
		if looksLikeLocalPath(val) {
			return append(out, key+"="+placeholder)
		}
		return append(out, tok)
	}
	out = append(out, tok)
	if *idx+1 < len(raw) && (maxTokens <= 0 || len(out) < maxTokens) {
		*idx++
		next := strings.TrimSpace(raw[*idx])
		if looksLikeLocalPath(next) {
			out = append(out, placeholder)
		} else if isValidLaunchToken(next) {
			out = append(out, next)
		}
	}
	return out
}

func scanLaunchTokens(raw []string, opts launchTokenScanOptions) launchTokenScanResult {
	var res launchTokenScanResult
	if len(raw) == 0 {
		return res
	}
	capHint := len(raw)
	if opts.maxTokens > 0 {
		capHint = min(capHint, opts.maxTokens)
	}
	out := make([]string, 0, capHint)
	canEmit := func(n int) bool {
		return opts.maxTokens <= 0 || len(out)+n <= opts.maxTokens
	}
	for i := 0; i < len(raw); i++ {
		if opts.maxTokens > 0 && len(out) >= opts.maxTokens {
			break
		}
		tok := strings.TrimSpace(raw[i])
		if tok == "" {
			continue
		}
		if opts.enforceTokenBounds && !isValidLaunchToken(tok) {
			continue
		}
		if opts.commandTemplate && i == 0 {
			if bin := sanitizeBinaryToken(tok); bin != "" {
				out = append(out, bin)
			}
			continue
		}
		key, val, hasEq := strings.Cut(tok, "=")
		lowKey := strings.ToLower(key)
		nextVal := func() (string, bool) {
			if hasEq {
				return strings.TrimSpace(val), true
			}
			if i+1 < len(raw) {
				i++
				return strings.TrimSpace(raw[i]), true
			}
			return "", false
		}
		skipFlagValue := func() {
			if !hasEq && i+1 < len(raw) {
				i++
			}
		}

		if isLaunchCredentialToken(tok) {
			if !hasEq && isLaunchCredentialFlag(lowKey) {
				skipFlagValue()
			}
			continue
		}
		if dropLocalPathFlags[lowKey] || portOrHostFlags[lowKey] {
			skipFlagValue()
			continue
		}
		if opts.commandTemplate {
			if configPathFlags[lowKey] || modelPathFlags[lowKey] || mmprojPathFlags[lowKey] {
				placeholder := "<model>"
				if configPathFlags[lowKey] {
					placeholder = "<config>"
				} else if mmprojPathFlags[lowKey] {
					placeholder = "<mmproj>"
				}
				out = appendCommandPathFlag(out, raw, &i, tok, key, val, hasEq, placeholder, opts.maxTokens)
				continue
			}
			if isServerPyScriptToken(tok) {
				out = append(out, "serve/server.py")
				continue
			}
			if hasEq && looksLikeLocalPath(val) {
				continue
			}
			if looksLikeLocalPath(tok) {
				out = append(out, "<model>")
				continue
			}
			out = append(out, tok)
			continue
		}

		switch {
		case configPathFlags[lowKey]:
			if vStr, ok := nextVal(); ok && opts.extractConfigPath && res.configPath == "" && vStr != "<config>" {
				res.configPath = vStr
			}
		case opts.dropEngineFlag && lowKey == "--engine":
			skipFlagValue()
		case ctxFlags[lowKey]:
			if vStr, ok := nextVal(); ok && opts.extractContext && res.contextSize == nil {
				if n, err := strconv.ParseInt(vStr, 10, 64); err == nil && n > 0 {
					res.contextSize = &n
				}
			}
		case gpuLayerFlags[lowKey] && (opts.extractGPULayers || opts.dropGPULayerFlags):
			if vStr, ok := nextVal(); ok && opts.extractGPULayers {
				if n, err := strconv.Atoi(vStr); err == nil {
					res.gpuLayers = &n
				}
			}
		case threadFlags[lowKey] && (opts.extractThreads || opts.dropThreadFlags):
			if vStr, ok := nextVal(); ok && opts.extractThreads {
				if n, err := strconv.Atoi(vStr); err == nil {
					res.threads = &n
				}
			}
		case opts.keepNonPathWeights && lowKey == "--weights":
			if hasEq {
				if isValidLaunchToken(tok) && strings.TrimSpace(val) != "" && !looksLikeLocalPath(val) {
					out = append(out, tok)
				}
			} else if vStr, ok := nextVal(); ok {
				if isValidLaunchToken(vStr) && !looksLikeLocalPath(vStr) && !isLaunchCredentialToken(vStr) && canEmit(2) {
					out = append(out, tok, vStr)
				}
			}
		case mmprojPathFlags[lowKey]:
			if hasEq {
				if looksLikeLocalPath(val) {
					out = append(out, key+"=<mmproj>")
				} else if isValidLaunchToken(tok) && strings.TrimSpace(val) != "" && !isLaunchCredentialToken(val) {
					out = append(out, tok)
				}
			} else if vStr, ok := nextVal(); ok {
				if looksLikeLocalPath(vStr) && canEmit(2) {
					out = append(out, tok, "<mmproj>")
				} else if isValidLaunchToken(vStr) && !isLaunchCredentialToken(vStr) && canEmit(2) {
					out = append(out, tok, vStr)
				}
			}
		case modelPathFlags[lowKey]:
			skipFlagValue()
		default:
			if isValidLaunchToken(tok) && !isServerPyScriptToken(tok) && !looksLikeLocalPath(tok) && !(hasEq && looksLikeLocalPath(val)) {
				out = append(out, tok)
			}
		}
	}
	if len(out) > 0 {
		res.tokens = out
	}
	return res
}

func sanitizeLaunchStartupArgs(raw []string, stripGPULayers, stripThreads bool) []string {
	return scanLaunchTokens(raw, launchTokenScanOptions{
		maxTokens:          MaxLaunchStartupArgs,
		enforceTokenBounds: true,
		keepNonPathWeights: true,
		dropGPULayerFlags:  stripGPULayers,
		dropThreadFlags:    stripThreads,
	}).tokens
}
