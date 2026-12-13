package platforms

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/evidence"
)

var (
	efPythonFlags = map[string]bool{
		"-u": true, "-B": true, "-E": true, "-I": true,
		"-s": true, "-S": true, "-P": true, "-O": true, "-OO": true,
	}
	efCredentialFlags = map[string]bool{
		"--api-key": true, "--api-key-file": true, "--password": true,
		"--token": true, "-hft": true, "--hf-token": true,
	}
	efURLAuthorityRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://([^\s/?#"]+)`)
)

// EngineFitSkipPythonFlags advances start past known Python interpreter flags.
func EngineFitSkipPythonFlags(args []string, start int) int {
	cursor := start
	for cursor < len(args) && efPythonFlags[args[cursor]] {
		cursor++
	}
	return cursor
}

// EngineFitHasEmbeddedURLCredentials reports whether s contains a URL with userinfo (`@`).
func EngineFitHasEmbeddedURLCredentials(s string) bool {
	for _, match := range efURLAuthorityRE.FindAllStringSubmatch(s, -1) {
		if len(match) > 1 && strings.Contains(match[1], "@") {
			return true
		}
	}
	return false
}

// EngineFitRejectCredentialArgs rejects CLI arguments containing secret flags, sk- tokens, or URL credentials.
func EngineFitRejectCredentialArgs(args []string) error {
	for _, rawArg := range args {
		opt, val, _ := strings.Cut(rawArg, "=")
		lowered := strings.ToLower(strings.TrimSpace(opt))
		loweredVal := strings.ToLower(strings.TrimSpace(val))
		if efCredentialFlags[lowered] ||
			strings.HasPrefix(lowered, "sk-") ||
			strings.HasPrefix(loweredVal, "sk-") ||
			EngineFitHasEmbeddedURLCredentials(rawArg) {
			return preflightErr("engine_credentials_forbidden")
		}
	}
	return nil
}

func efNextOptionValue(args []string, cursor int, hasEq bool, val string) (int, string, error) {
	if hasEq {
		return cursor, val, nil
	}
	cursor++
	if cursor >= len(args) {
		return 0, "", preflightErr("engine_fit_model_argument_ambiguous")
	}
	return cursor, args[cursor], nil
}

func efParseModelOptions(args []string, modelOpts map[string]bool) (string, error) {
	var models []string
	for cursor := 0; cursor < len(args); cursor++ {
		opt, val, hasEq := strings.Cut(args[cursor], "=")
		if modelOpts[opt] {
			var err error
			cursor, val, err = efNextOptionValue(args, cursor, hasEq, val)
			if err != nil || val == "" || strings.HasPrefix(val, "-") {
				return "", preflightErr("engine_fit_model_argument_ambiguous")
			}
			models = append(models, val)
		} else if opt == "--max-model-len" {
			var err error
			cursor, val, err = efNextOptionValue(args, cursor, hasEq, val)
			if err != nil {
				return "", err
			}
			n, pErr := strconv.Atoi(val)
			if pErr != nil || n < 1 {
				return "", preflightErr("engine_fit_model_argument_ambiguous")
			}
		}
	}
	if len(models) != 1 {
		return "", preflightErr("engine_fit_model_argument_ambiguous")
	}
	return models[0], nil
}

func efVLLMServeModel(remaining []string) (string, error) {
	if len(remaining) == 0 || strings.HasPrefix(remaining[0], "-") {
		return "", preflightErr("engine_fit_model_argument_ambiguous")
	}
	for _, item := range remaining[1:] {
		opt, _, _ := strings.Cut(item, "=")
		if opt == "--model" {
			return "", preflightErr("engine_fit_model_argument_ambiguous")
		}
	}
	return remaining[0], nil
}

func efVLLMStartupModel(args []string) (string, error) {
	cursor := EngineFitSkipPythonFlags(args, 1)
	if len(args) > 2 && args[1] == "serve" {
		return efVLLMServeModel(args[2:])
	}
	if len(args) > cursor+2 && filepath.Base(args[cursor]) == "vllm" && args[cursor+1] == "serve" {
		return efVLLMServeModel(args[cursor+2:])
	}
	if cursor == 0 || len(args) < cursor+2 || args[cursor] != "-m" || args[cursor+1] != "vllm.entrypoints.openai.api_server" {
		return "", preflightErr("engine_fit_startup_entrypoint_unverified")
	}
	return efParseModelOptions(args[cursor+2:], map[string]bool{"--model": true})
}

func efMLXStartupModel(args []string, cwd string) (string, map[string]any, error) {
	if len(args) == 0 {
		return "", nil, preflightErr("engine_fit_startup_entrypoint_unverified")
	}
	cursor := EngineFitSkipPythonFlags(args, 1)
	if cursor >= len(args) {
		return "", nil, preflightErr("engine_fit_startup_entrypoint_unverified")
	}
	if cursor+1 < len(args) && args[cursor] == "-m" &&
		(args[cursor+1] == "mlx_lm.server" || args[cursor+1] == "mlx_lm" || args[cursor+1] == "mlx_vlm.server") {
		model, err := efParseModelOptions(args[cursor+2:], map[string]bool{"--model": true})
		return model, map[string]any{}, err
	}
	if strings.HasPrefix(args[cursor], "-") {
		return "", nil, preflightErr("engine_fit_startup_entrypoint_unverified")
	}
	script := args[cursor]
	if !filepath.IsAbs(script) {
		script = evidence.JoinRaw(cwd, script)
	}
	digest, _, err := EngineFitStableFileDigest(script)
	if err != nil {
		return "", nil, err
	}
	model, err := efParseModelOptions(args[cursor+1:], map[string]bool{"--model": true})
	if err != nil {
		return "", nil, err
	}
	return model, map[string]any{"entrypoint_sha256": digest}, nil
}

// EngineFitStartupBinding parses a service's argv to extract its declared model path, binding source,
// and immutable entrypoint extras, matching platforms/engine_fit_entrypoints.py:startup_binding.
func EngineFitStartupBinding(
	engine string,
	args []string,
	executable string,
	cwd string,
) (startupPath string, source string, extras map[string]any, err error) {
	_ = executable
	if len(args) == 0 {
		return "", "", nil, preflightErr("engine_fit_arguments_unavailable")
	}
	if err := EngineFitRejectCredentialArgs(args[1:]); err != nil {
		return "", "", nil, err
	}
	extras = map[string]any{}
	var model string
	switch engine {
	case "llama-cpp":
		model, err = efParseModelOptions(args[1:], map[string]bool{"-m": true, "--model": true})
		source = "verified_startup_file_identity"
	case "mlx-lm":
		model, extras, err = efMLXStartupModel(args, cwd)
		source = "verified_startup_directory_identity"
	case "vllm":
		model, err = efVLLMStartupModel(args)
		source = "verified_startup_directory_identity"
	default:
		return "", "", nil, preflightErr("engine_fit_invalid_service")
	}
	if err != nil {
		return "", "", nil, err
	}
	if filepath.IsAbs(model) {
		return model, source, extras, nil
	}
	return evidence.JoinRaw(cwd, model), source, extras, nil
}

// EngineFitValidateModel verifies that startupPath and frozenPath refer to the same file/directory,
// matching platforms/engine_fit_entrypoints.py:validate_model.
func EngineFitValidateModel(startupPath, frozenPath, source string) (string, error) {
	resolved, err := evidence.ResolvePathStrict(frozenPath)
	if err != nil {
		return "", err
	}
	frozenInfo, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	startupInfo, err := os.Stat(startupPath)
	if err != nil {
		return "", preflightErr("engine_fit_model_argument_mismatch")
	}
	correctKind := frozenInfo.IsDir()
	if source != "verified_startup_directory_identity" {
		correctKind = frozenInfo.Mode().IsRegular()
	}
	if !correctKind || !os.SameFile(startupInfo, frozenInfo) {
		return "", preflightErr("engine_fit_model_argument_mismatch")
	}
	return resolved, nil
}
