package engines

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/supervisor/proctree"
)

var (
	pythonInterpreterFlags = map[string]bool{
		"-u": true, "-B": true, "-E": true, "-I": true,
		"-s": true, "-S": true, "-P": true, "-O": true, "-OO": true,
	}
	sensitiveStartupFlags = map[string]bool{
		"--api-key": true, "--api-key-file": true, "--password": true,
		"--token": true, "-hft": true, "--hf-token": true, "--hf_token": true,
	}
	sensitiveCredValuePrefixesLower = []string{
		"sk-", "hf_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_",
		"ms-", "sb_publishable_", "sb_secret_", "tskey-",
	}
	winDriveAbsRe = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	winUNCAbsRe   = regexp.MustCompile(`^\\\\[^\\/]+[\\/][^\\/]+`)
)

func ValidateLocalArguments(family string, startupArgs []string, modelPath string, contextSize int, polystrataConfigPath string) error {
	return validateLocalArguments(family, startupArgs, modelPath, contextSize, polystrataConfigPath, "", "", false)
}

func validateLocalArguments(family string, startupArgs []string, modelPath string, contextSize int, polystrataConfigPath, workingDir, bootstrapPath string, requireWorkingDir bool) error {
	if isStrataFamily(family) {
		return validateStrataArguments(startupArgs, polystrataConfigPath, workingDir, requireWorkingDir)
	}
	var observedModel string
	var err error
	if isDirectoryFamily(family) {
		observedModel, err = extractDirectoryModel(family, startupArgs, bootstrapPath)
	} else if det, ok := engine.DetectionOf(family); ok && det.AllowsPositionalModel && len(startupArgs) > 0 && !strings.HasPrefix(startupArgs[0], "-") {
		if err := RejectCredentialArguments(startupArgs[1:]); err != nil {
			return err
		}
		observedModel = startupArgs[0]
	} else {
		opts := driverModelOptionSet(family)
		if len(opts) == 0 {
			return &evidence.PreflightError{Code: "local_engine_direct_family_invalid"}
		}
		argsForModel := startupArgs
		if usesServeSubcommand(family) {
			argsForModel, err = stripDirectServeSubcommand(family, startupArgs)
			if err != nil {
				return err
			}
		}
		observedModel, err = extractModelOption(argsForModel, opts, true)
	}
	if err != nil {
		return err
	}
	if err := requireSameAbsPath(observedModel, modelPath, "local_engine_model_argument_mismatch"); err != nil {
		return err
	}
	return validateLocalParameters(family, startupArgs, contextSize)
}

func validateStrataArguments(args []string, polystrataConfigPath, workingDir string, requireWorkingDir bool) error {
	if len(args) < 3 {
		return &evidence.PreflightError{Code: "local_engine_entrypoint_mismatch"}
	}
	_, serverWin, okServer := parseAbsPathStrict(args[0])
	if !okServer || !strings.HasSuffix(absPathBaseName(args[0], serverWin), ".py") {
		return &evidence.PreflightError{Code: "local_engine_entrypoint_mismatch"}
	}
	if requireWorkingDir || workingDir != "" {
		if _, cwdWin, okCWD := parseAbsPathStrict(workingDir); !okCWD || serverWin != cwdWin {
			return &evidence.PreflightError{Code: "local_engine_entrypoint_mismatch"}
		}
	}
	rest := args[1:]
	cfgArg, err := extractModelOption(rest, map[string]bool{"--config": true}, true)
	if err != nil {
		return err
	}
	engineOpt, hasEngineOpt, err := OptionalStartupArgValue(rest, []string{"--engine"})
	if err != nil {
		return err
	}
	if hasEngineOpt && engineOpt != "strata" {
		return &evidence.PreflightError{Code: "local_engine_entrypoint_mismatch"}
	}
	return requireSameAbsPath(cfgArg, polystrataConfigPath, "local_engine_model_argument_mismatch")
}

func extractDirectoryModel(family string, args []string, bootstrapPath string) (string, error) {
	tail, err := stripPythonEntrypoint(family, args, bootstrapPath)
	if err != nil {
		return "", err
	}
	if det, ok := engine.DetectionOf(family); ok && det.AllowsPositionalModel && len(tail) > 0 && !strings.HasPrefix(tail[0], "-") {
		if err := RejectCredentialArguments(tail[1:]); err != nil {
			return "", err
		}
		return tail[0], nil
	}
	modelOpts := driverModelOptionSet(family)
	if len(modelOpts) == 0 {
		return "", &evidence.PreflightError{Code: "local_engine_direct_family_invalid"}
	}
	return extractModelOption(tail, modelOpts, true)
}

func driverModelOptionSet(family string) map[string]bool {
	drv, ok := engine.Lookup(family)
	if !ok {
		return nil
	}
	lb, ok := drv.(engine.LaunchArgBuilder)
	if !ok {
		return nil
	}
	flags := lb.ModelOptionFlags()
	out := make(map[string]bool, len(flags))
	for _, f := range flags {
		out[f] = true
	}
	return out
}

func validateLocalParameters(family string, args []string, contextSize int) error {
	if isStrataFamily(family) {
		return nil
	}
	var ctxFlags []string
	if drv, ok := engine.Lookup(family); ok {
		if lb, ok := drv.(engine.LaunchArgBuilder); ok {
			ctxFlags = lb.ContextFlags()
		}
	}
	if len(ctxFlags) == 0 {
		return nil
	}
	obsCtx, found, err := OptionalStartupArgValue(args, ctxFlags)
	if err != nil {
		return err
	}
	if found && obsCtx != strconv.Itoa(contextSize) {
		return &evidence.PreflightError{Code: "local_engine_context_argument_mismatch"}
	}
	if caps, ok := engine.CapabilitiesOf(family); ok && caps.SupportsFormalMode {
		return evidence.ValidateFormalMLXStartupFlags(args)
	}
	return nil
}

func hasCredentialValuePrefix(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "AKIA") || strings.HasPrefix(s, "eyJ") {
		return true
	}
	low := strings.ToLower(s)
	for _, prefix := range sensitiveCredValuePrefixesLower {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

func RejectCredentialArguments(args []string) error {
	for _, raw := range args {
		opt, val, _ := strings.Cut(raw, "=")
		lowerOpt := strings.ToLower(strings.TrimSpace(opt))
		if sensitiveStartupFlags[lowerOpt] ||
			hasCredentialValuePrefix(opt) ||
			hasCredentialValuePrefix(val) ||
			proctree.HasEmbeddedURLCredentials(raw) {
			return &evidence.PreflightError{Code: "engine_credentials_forbidden"}
		}
	}
	return nil
}

func extractModelOption(args []string, modelOpts map[string]bool, rejectCredentials bool) (string, error) {
	if rejectCredentials {
		if err := RejectCredentialArguments(args); err != nil {
			return "", err
		}
	}
	ambiguous := &evidence.PreflightError{Code: "engine_fit_model_argument_ambiguous"}
	var models []string
	for i := 0; i < len(args); i++ {
		opt, val, hasEq := strings.Cut(args[i], "=")
		if !modelOpts[opt] && opt != "--max-model-len" {
			continue
		}
		if !hasEq {
			i++
			if i >= len(args) {
				return "", ambiguous
			}
			val = args[i]
		}
		if modelOpts[opt] {
			if val == "" || strings.HasPrefix(val, "-") {
				return "", ambiguous
			}
			models = append(models, val)
		} else if n, err := strconv.Atoi(val); err != nil || n < 1 {
			return "", ambiguous
		}
	}
	if len(models) != 1 {
		return "", ambiguous
	}
	return models[0], nil
}

func OptionalStartupArgValue(args []string, names []string) (string, bool, error) {
	ambiguous := &evidence.PreflightError{Code: "local_engine_startup_parameter_ambiguous"}
	var found []string
	for i, arg := range args {
		opt, inline, hasEq := strings.Cut(arg, "=")
		if !slices.Contains(names, opt) {
			continue
		}
		if hasEq {
			found = append(found, inline)
		} else if i+1 < len(args) {
			found = append(found, args[i+1])
		} else {
			return "", false, ambiguous
		}
	}
	if len(found) > 1 {
		return "", false, ambiguous
	}
	if len(found) == 0 {
		return "", false, nil
	}
	return found[0], true, nil
}

func ReplaceStartupArguments(args []string, replacements map[string]string) []string {
	result := slices.Clone(args)
	for i, arg := range args {
		opt, _, hasEq := strings.Cut(arg, "=")
		rep, ok := replacements[opt]
		if !ok {
			continue
		}
		if hasEq {
			result[i] = opt + "=" + rep
		} else if i+1 < len(args) {
			result[i+1] = rep
		}
	}
	return result
}

func SanitizedStartupArguments(args []string) []string {
	result := make([]string, 0, len(args))
	skip := false
	for _, arg := range args {
		if skip {
			skip = false
			continue
		}
		opt, _, hasEq := strings.Cut(arg, "=")
		if sensitiveStartupFlags[strings.ToLower(strings.TrimSpace(opt))] {
			skip = !hasEq
			continue
		}
		result = append(result, arg)
	}
	return result
}

func skipPythonFlags(args []string) int {
	cursor := 0
	for cursor < len(args) && pythonInterpreterFlags[args[cursor]] {
		cursor++
	}
	return cursor
}

func isLegacyBootstrapPath(raw, bootstrapPath string) bool {
	return (bootstrapPath != "" && raw == bootstrapPath) ||
		strings.HasSuffix(raw, "/data/local_engine/bootstrap.py") ||
		strings.HasSuffix(raw, `\data\local_engine\bootstrap.py`)
}

func stripPythonEntrypoint(family string, args []string, bootstrapPath string) ([]string, error) {
	mismatch := &evidence.PreflightError{Code: "local_engine_entrypoint_mismatch"}
	rest := args[skipPythonFlags(args):]
	if len(rest) == 0 {
		return nil, mismatch
	}
	if len(rest) >= 2 && isLegacyBootstrapPath(rest[0], bootstrapPath) {
		if rest[1] != family {
			return nil, mismatch
		}
		return rest[2:], nil
	}
	det, okDet := engine.DetectionOf(family)
	if !okDet {
		return nil, mismatch
	}
	caps, _ := engine.CapabilitiesOf(family)
	if len(det.RewrittenProcessTitles) > 0 {
		if stripped, ok := stripServeSubcommandEntrypoint(family, rest); ok {
			return stripped, nil
		}
		return nil, mismatch
	}
	if len(rest) >= 2 && rest[0] == "-m" {
		mod := rest[1]
		if slices.Contains(det.PythonEntrypointModules, mod) ||
			(caps.SupportsFormalMode && mod == strings.ReplaceAll(family, "-", "_")) {
			return rest[2:], nil
		}
	}
	if caps.SupportsFormalMode && strings.HasSuffix(rest[0], ".py") {
		return rest[1:], nil
	}
	if len(rest) >= 2 && rest[1] == "serve" && len(det.ServeBinaryNames) > 0 {
		if _, base := splitParentBaseRaw(rest[0]); slices.Contains(det.ServeBinaryNames, base) {
			return rest[2:], nil
		}
	}
	return nil, mismatch
}

func stripDirectServeSubcommand(family string, args []string) ([]string, error) {
	mismatch := &evidence.PreflightError{Code: "local_engine_entrypoint_mismatch"}
	rest := args[skipPythonFlags(args):]
	if len(rest) == 0 {
		return nil, mismatch
	}
	if len(rest) >= 2 && strings.HasSuffix(strings.ReplaceAll(rest[0], `\`, "/"), "/install/launcher.py") && rest[1] == "serve" {
		return rest[2:], nil
	}
	if stripped, ok := stripServeSubcommandEntrypoint(family, rest); ok {
		return stripped, nil
	}
	return nil, mismatch
}

func stripServeSubcommandEntrypoint(family string, rest []string) ([]string, bool) {
	if len(rest) == 0 {
		return nil, false
	}
	det, ok := engine.DetectionOf(family)
	if !ok {
		return nil, false
	}
	if len(rest) >= 3 && rest[0] == "-m" && slices.Contains(det.PythonEntrypointModules, rest[1]) && rest[2] == "serve" {
		return rest[3:], true
	}
	if rest[0] == "serve" {
		return rest[1:], true
	}
	if len(rest) >= 2 && rest[1] == "serve" {
		if _, base := splitParentBaseRaw(rest[0]); slices.ContainsFunc(det.ServeBinaryNames, func(name string) bool { return strings.EqualFold(base, name) }) {
			return rest[2:], true
		}
	}
	return nil, false
}

func requireSameAbsPath(actualRaw, expectedRaw, reason string) error {
	na, wa, okA := parseAbsPathStrict(actualRaw)
	nb, wb, okB := parseAbsPathStrict(expectedRaw)
	if !okA || !okB || wa != wb || na != nb {
		return &evidence.PreflightError{Code: reason}
	}
	return nil
}

func parseAbsPathStrict(raw string) (string, bool, bool) {
	if raw == "" {
		return "", false, false
	}
	if strings.HasPrefix(raw, "/") {
		cleaned := path.Clean(raw)
		if cleaned != raw || slices.Contains(strings.Split(raw, "/"), "..") {
			return "", false, false
		}
		return cleaned, false, true
	}
	if !winDriveAbsRe.MatchString(raw) && !winUNCAbsRe.MatchString(raw) {
		return "", false, false
	}
	norm := strings.ReplaceAll(raw, "/", `\`)
	if slices.Contains(strings.Split(norm, `\`), "..") {
		return "", true, false
	}
	return strings.ToLower(normalizeWindowsAbsPath(norm)), true, true
}

func normalizeWindowsAbsPath(s string) string {
	var prefix, rest string
	if strings.HasPrefix(s, `\\`) {
		parts := strings.Split(strings.TrimLeft(s, `\`), `\`)
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			prefix = `\\` + parts[0] + `\` + parts[1] + `\`
			rest = strings.Join(parts[2:], `\`)
		}
	} else if len(s) >= 3 && s[1] == ':' && s[2] == '\\' {
		prefix, rest = s[:3], s[3:]
	}
	var segs []string
	for _, seg := range strings.Split(rest, `\`) {
		if seg != "" && seg != "." {
			segs = append(segs, seg)
		}
	}
	return prefix + strings.Join(segs, `\`)
}

func absPathBaseName(raw string, isWindows bool) string {
	if isWindows {
		norm := normalizeWindowsAbsPath(strings.ReplaceAll(raw, "/", `\`))
		trimmed := strings.TrimRight(norm, `\`)
		if idx := strings.LastIndexByte(trimmed, '\\'); idx >= 0 {
			if strings.HasPrefix(norm, `\\`) && strings.Count(trimmed, `\`) < 4 {
				return ""
			}
			return trimmed[idx+1:]
		}
		return ""
	}
	trimmed := strings.TrimRight(raw, "/")
	if trimmed == "" {
		return ""
	}
	if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 {
		return trimmed[idx+1:]
	}
	return trimmed
}
