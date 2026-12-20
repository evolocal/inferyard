package evidence

import (
	"strconv"
	"strings"

	"inferyard/internal/engine"
)

func evidenceDriverModelOptions(family string) map[string]bool {
	drv, ok := engine.Lookup(family)
	if !ok {
		return nil
	}
	lb, ok := drv.(engine.LaunchArgBuilder)
	if !ok {
		return nil
	}
	declared := lb.ModelOptionFlags()
	if len(declared) == 0 {
		return nil
	}
	out := make(map[string]bool, len(declared))
	for _, f := range declared {
		out[f] = true
	}
	return out
}

func evidenceDriverContextFlags(family string) map[string]bool {
	drv, ok := engine.Lookup(family)
	if !ok {
		return nil
	}
	lb, ok := drv.(engine.LaunchArgBuilder)
	if !ok {
		return nil
	}
	declared := lb.ContextFlags()
	if len(declared) == 0 {
		return nil
	}
	out := make(map[string]bool, len(declared))
	for _, f := range declared {
		out[f] = true
	}
	return out
}

var (
	pythonFlags     = map[string]bool{"-u": true, "-B": true, "-E": true, "-I": true, "-s": true, "-S": true, "-P": true, "-O": true, "-OO": true}
	credentialFlags = map[string]bool{"--api-key": true, "--api-key-file": true, "--password": true, "--token": true, "-hft": true, "--hf-token": true}
)

// ValidateLocalStartupArguments verifies startup_args model/config binding and credential hygiene.
func ValidateLocalStartupArguments(config map[string]any) error {
	eng, _ := asMap(config["engine"])
	modelCfg, _ := asMap(config["model"])
	family, _ := eng["family"].(string)
	args, ok := stringSliceField(eng, "startup_args")
	if !ok {
		return &PreflightError{Code: "local_engine_entrypoint_mismatch"}
	}
	if isEvidenceRuntimeConfigFamily(family) {
		if len(args) < 3 {
			return &PreflightError{Code: "local_engine_entrypoint_mismatch"}
		}
		_, ws, okS := parseAbsPathNormalized(args[0])
		cwd, _ := eng["working_directory"].(string)
		_, wc, okC := parseAbsPathNormalized(cwd)
		if !okS || !okC || ws != wc || !strings.HasSuffix(pathBaseCrossOS(args[0]), ".py") {
			return &PreflightError{Code: "local_engine_entrypoint_mismatch"}
		}
		rest := args[1:]
		cfgOpts := evidenceDriverModelOptions(family)
		if len(cfgOpts) == 0 {
			cfgOpts = map[string]bool{"--config": true}
		}
		cfgArg, err := extractModelOption(rest, cfgOpts)
		if err != nil {
			return err
		}
		engOpt, err := optionalArgValue(rest, map[string]bool{"--engine": true})
		if err != nil || (engOpt != "" && engOpt != "strata") {
			return &PreflightError{Code: "local_engine_entrypoint_mismatch"}
		}
		expCfg, _ := eng["polystrata_config_path"].(string)
		if !sameAbsolutePath(cfgArg, expCfg) {
			return &PreflightError{Code: "local_engine_model_argument_mismatch"}
		}
		return nil
	}
	var modelArg string
	var err error
	if isEvidenceDirectoryFamily(family) {
		tail, tErr := stripPythonEntrypoint(family, args)
		if tErr != nil {
			return tErr
		}
		if family == "vllm" && len(tail) > 0 && !strings.HasPrefix(tail[0], "-") {
			if err := rejectCredentialArgs(tail[1:]); err != nil {
				return err
			}
			modelArg = tail[0]
		} else {
			opts := evidenceDriverModelOptions(family)
			if len(opts) == 0 {
				return &PreflightError{Code: "local_engine_direct_family_invalid"}
			}
			modelArg, err = extractModelOption(tail, opts)
		}
	} else if opts := evidenceDriverModelOptions(family); len(opts) > 0 {
		modelArg, err = extractModelOption(args, opts)
	} else {
		return &PreflightError{Code: "local_engine_direct_family_invalid"}
	}
	if err != nil {
		return err
	}
	expModel, _ := modelCfg["local_path"].(string)
	if !sameAbsolutePath(modelArg, expModel) {
		return &PreflightError{Code: "local_engine_model_argument_mismatch"}
	}
	if ctxFlags := evidenceDriverContextFlags(family); len(ctxFlags) > 0 {
		obsCtx, err := optionalArgValue(args, ctxFlags)
		if err != nil {
			return err
		}
		cond, _ := asMap(config["conditions"])
		expCtx, _ := asInt64(cond["context_size"])
		if obsCtx != "" && obsCtx != strconv.FormatInt(expCtx, 10) {
			return &PreflightError{Code: "local_engine_context_argument_mismatch"}
		}
	}
	if family == "mlx-lm" {
		if err := ValidateFormalMLXStartupFlags(args); err != nil {
			return err
		}
	}
	return nil
}

func rejectCredentialArgs(args []string) error {
	for _, raw := range args {
		opt, val, _ := strings.Cut(raw, "=")
		lowerOpt := strings.ToLower(strings.TrimSpace(opt))
		if credentialFlags[lowerOpt] || strings.HasPrefix(lowerOpt, "sk-") || strings.HasPrefix(strings.ToLower(strings.TrimSpace(val)), "sk-") {
			return &PreflightError{Code: "engine_credentials_forbidden"}
		}
		for _, m := range urlAuthorityRe.FindAllStringSubmatch(raw, -1) {
			if strings.Contains(m[1], "@") {
				return &PreflightError{Code: "engine_credentials_forbidden"}
			}
		}
	}
	return nil
}

func extractModelOption(args []string, modelOpts map[string]bool) (string, error) {
	if err := rejectCredentialArgs(args); err != nil {
		return "", err
	}
	var models []string
	for i := 0; i < len(args); i++ {
		opt, val, hasEq := strings.Cut(args[i], "=")
		if modelOpts[opt] {
			if !hasEq {
				i++
				if i >= len(args) {
					return "", &PreflightError{Code: "engine_fit_model_argument_ambiguous"}
				}
				val = args[i]
			}
			if val == "" || strings.HasPrefix(val, "-") {
				return "", &PreflightError{Code: "engine_fit_model_argument_ambiguous"}
			}
			models = append(models, val)
		} else if opt == "--max-model-len" {
			if !hasEq {
				i++
				if i >= len(args) {
					return "", &PreflightError{Code: "engine_fit_model_argument_ambiguous"}
				}
				val = args[i]
			}
			if n, err := strconv.Atoi(val); err != nil || n < 1 {
				return "", &PreflightError{Code: "engine_fit_model_argument_ambiguous"}
			}
		}
	}
	if len(models) != 1 {
		return "", &PreflightError{Code: "engine_fit_model_argument_ambiguous"}
	}
	return models[0], nil
}

func optionalArgValue(args []string, names map[string]bool) (string, error) {
	var found []string
	for i, arg := range args {
		opt, inline, hasEq := strings.Cut(arg, "=")
		if !names[opt] {
			continue
		}
		if hasEq {
			found = append(found, inline)
		} else if i+1 < len(args) {
			found = append(found, args[i+1])
		} else {
			return "", &PreflightError{Code: "local_engine_startup_parameter_ambiguous"}
		}
	}
	if len(found) > 1 {
		return "", &PreflightError{Code: "local_engine_startup_parameter_ambiguous"}
	}
	if len(found) == 0 {
		return "", nil
	}
	return found[0], nil
}

var (
	mlxServerModules  = map[string]bool{"mlx_lm.server": true, "mlx_lm": true, "mlx_vlm.server": true}
	omlxPythonModules = map[string]bool{"omlx.cli": true, "omlx": true}
	omlxCLIBins       = map[string]bool{"omlx": true, "omlx-cli": true}
)

func isBootstrapEntrypoint(arg string) bool {
	return strings.HasSuffix(arg, "/data/local_engine/bootstrap.py") ||
		strings.HasSuffix(arg, `\data\local_engine\bootstrap.py`)
}

func stripMLXEntrypoint(rest []string) ([]string, error) {
	if len(rest) >= 2 && rest[0] == "-m" && mlxServerModules[rest[1]] {
		return rest[2:], nil
	}
	if strings.HasSuffix(rest[0], ".py") {
		return rest[1:], nil
	}
	return nil, &PreflightError{Code: "local_engine_entrypoint_mismatch"}
}

func stripVLLMEntrypoint(rest []string) ([]string, error) {
	if len(rest) >= 2 && rest[0] == "-m" && rest[1] == "vllm.entrypoints.openai.api_server" {
		return rest[2:], nil
	}
	if len(rest) >= 2 && pathBaseCrossOS(rest[0]) == "vllm" && rest[1] == "serve" {
		return rest[2:], nil
	}
	return nil, &PreflightError{Code: "local_engine_entrypoint_mismatch"}
}

func stripOMLXEntrypoint(rest []string) ([]string, error) {
	if len(rest) >= 3 && rest[0] == "-m" && omlxPythonModules[rest[1]] && rest[2] == "serve" {
		return rest[3:], nil
	}
	if rest[0] == "serve" {
		return rest[1:], nil
	}
	if len(rest) >= 2 && omlxCLIBins[strings.ToLower(pathBaseCrossOS(rest[0]))] && rest[1] == "serve" {
		return rest[2:], nil
	}
	return nil, &PreflightError{Code: "local_engine_entrypoint_mismatch"}
}

func stripPythonEntrypoint(family string, args []string) ([]string, error) {
	cur := 0
	for cur < len(args) && pythonFlags[args[cur]] {
		cur++
	}
	rest := args[cur:]
	if len(rest) == 0 {
		return nil, &PreflightError{Code: "local_engine_entrypoint_mismatch"}
	}
	if len(rest) >= 2 && isBootstrapEntrypoint(rest[0]) {
		if rest[1] != family {
			return nil, &PreflightError{Code: "local_engine_entrypoint_mismatch"}
		}
		return rest[2:], nil
	}
	switch family {
	case "mlx-lm":
		return stripMLXEntrypoint(rest)
	case "vllm":
		return stripVLLMEntrypoint(rest)
	case "omlx":
		return stripOMLXEntrypoint(rest)
	default:
		return nil, &PreflightError{Code: "local_engine_entrypoint_mismatch"}
	}
}
