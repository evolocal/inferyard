package engines

import (
	"bytes"
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	managedMLXFormalCanonical   = "<managed:local_engine/mlx_server.py>"
	managedMLXDiagCanonical     = "<managed:engine_fit/mlx_server.py>"
	legacyArgMismatchReasonCode = "startup_arguments_mismatch"
)

// StartupValidationInput holds expected local-engine configuration and observed
// live process state for ValidateLocalStartup.
type StartupValidationInput struct {
	Family                  string
	ExpectedExecutable      string
	ExpectedCWD             string
	DeclarationCWD          string
	StartupArgs             []string
	ModelPath               string
	ContextSize             int
	PolystrataConfigPath    string
	BootstrapPath           string
	Executable              string
	Argv                    []string
	CWD                     string
	MaterializedMLX         *embedded.MLXMaterialized
	RejectOMLXRewrittenArgv bool
	PlatformSystem          string
}

// ValidateLocalStartup checks live process CWD, executable, argv, and startup flags.
func ValidateLocalStartup(in StartupValidationInput) error {
	mismatch := &evidence.PreflightError{Code: "local_engine_startup_mismatch"}
	if in.ExpectedCWD == "" || in.CWD == "" {
		return mismatch
	}
	if !isStrataFamily(in.Family) && in.DeclarationCWD != "" && in.ExpectedCWD != in.DeclarationCWD {
		return mismatch
	}
	expCWD, err1 := evidence.ResolvePath(in.ExpectedCWD)
	obsCWD, err2 := evidence.ResolvePath(in.CWD)
	if err1 != nil || err2 != nil || !sameResolvedPath(obsCWD, expCWD) {
		return mismatch
	}
	if !executableMatches(in.Family, in.Executable, in.ExpectedExecutable, in.PlatformSystem) {
		return &evidence.PreflightError{Code: "local_engine_executable_mismatch"}
	}
	if len(in.Argv) == 0 {
		return mismatch
	}
	if isRewrittenProcessArgv(in.Family, in.Argv) {
		if in.RejectOMLXRewrittenArgv {
			return mismatch
		}
	} else if isBundledServeRuntimeExec(in) {
		// Verified bundled python3 -m server.server exec from the same runtime root.
	} else {
		liveComp := comparableStartupArgs(in.Family, in.Argv[1:], in.MaterializedMLX, in.BootstrapPath)
		declComp := comparableStartupArgs(in.Family, in.StartupArgs, in.MaterializedMLX, in.BootstrapPath)
		if !slices.Equal(liveComp, declComp) {
			return mismatch
		}
	}
	return validateLocalArguments(in.Family, in.StartupArgs, in.ModelPath, in.ContextSize, in.PolystrataConfigPath, in.ExpectedCWD, in.BootstrapPath, true)
}

// IsOMLXRewrittenArgv reports whether argv was overwritten by oMLX's
// setproctitle("omlx-server"), including Darwin's trailing empty argv slots.
func IsOMLXRewrittenArgv(argv []string) bool {
	return isRewrittenProcessArgv("omlx", argv)
}

func isRewrittenProcessArgv(family string, argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	det, ok := engine.DetectionOf(family)
	if !ok || len(det.RewrittenProcessTitles) == 0 || !slices.Contains(det.RewrittenProcessTitles, argv[0]) {
		return false
	}
	for _, arg := range argv[1:] {
		if arg != "" {
			return false
		}
	}
	return true
}

// ExecutableMatches reports whether actual matches declared (including venv base Python).
func ExecutableMatches(family, actual, declared string) bool {
	return executableMatches(family, actual, declared, "")
}

func executableMatches(family, actual, declared, system string) bool {
	if actual == "" || declared == "" {
		return false
	}
	actualRes, err1 := evidence.ResolvePath(actual)
	declaredRes, err2 := evidence.ResolvePath(declared)
	if err1 != nil || err2 != nil {
		return false
	}
	if sameResolvedPath(actualRes, declaredRes) {
		return true
	}
	if rootDir := bundledServeRuntimeRoot(declared, declaredRes); rootDir != "" {
		if pyRes, err := evidence.ResolvePath(filepath.Join(rootDir, "python", "bin", "python3")); err == nil && sameResolvedPath(actualRes, pyRes) {
			return true
		}
	}
	if isDirectoryFamily(family) || isStrataFamily(family) {
		if basePy := venvBasePython(declared, system); basePy != "" && sameResolvedPath(actualRes, basePy) {
			return true
		}
		_, base := splitParentBaseRaw(actualRes)
		return strings.Contains(strings.ToLower(base), "python")
	}
	return false
}

func venvBasePython(declared, system string) string {
	if system == "" {
		system, _ = currentPlatform()
	}
	parentRaw, _ := splitParentBaseRaw(declared)
	grandParentRaw, _ := splitParentBaseRaw(parentRaw)
	if grandParentRaw == "" {
		return ""
	}
	cfg := readPyvenvCfg(evidence.JoinRaw(grandParentRaw, "pyvenv.cfg"), false)
	if cfg == nil || cfg["home"] == "" || !fileio.IsDir(cfg["home"]) {
		return ""
	}
	names := []string{"python3", "python"}
	if system == "Windows" {
		names = []string{"python.exe", "python"}
	}
	for _, name := range names {
		if cand := evidence.JoinRaw(cfg["home"], name); fileio.IsRegularFile(cand) {
			if res, ok := safeResolve(cand); ok {
				return res
			}
		}
	}
	return ""
}

func bundledServeRuntimeRoot(declared, declaredRes string) string {
	candidates := []string{filepath.Dir(declaredRes), filepath.Dir(declared)}
	for _, dir := range append([]string(nil), candidates...) {
		if strings.EqualFold(filepath.Base(dir), "bin") {
			candidates = append(candidates, filepath.Join(filepath.Dir(dir), "libexec"))
		}
	}
	for _, dir := range candidates {
		if dir == "" {
			continue
		}
		if fileio.IsRegularFile(filepath.Join(dir, "python", "bin", "python3")) &&
			fileio.IsRegularFile(filepath.Join(dir, "install", "launcher.py")) {
			return dir
		}
	}
	return ""
}

func isBundledServeRuntimeExec(in StartupValidationInput) bool {
	if isDirectoryFamily(in.Family) || isStrataFamily(in.Family) || !usesServeSubcommand(in.Family) || len(in.Argv) < 4 {
		return false
	}
	declRes, err := evidence.ResolvePath(in.ExpectedExecutable)
	if err != nil {
		return false
	}
	rootDir := bundledServeRuntimeRoot(in.ExpectedExecutable, declRes)
	if rootDir == "" {
		return false
	}
	rest := in.Argv[1:]
	rest = rest[skipPythonFlags(rest):]
	if len(rest) < 2 || rest[0] != "-m" || rest[1] != "server.server" {
		return false
	}
	det, ok := engine.DetectionOf(in.Family)
	if !ok || len(det.ServeBinaryNames) == 0 {
		return false
	}
	obsBin, hasBin, err := OptionalStartupArgValue(rest[2:], []string{"--binary"})
	if err != nil || !hasBin || obsBin == "" {
		return false
	}
	obsBinRes, err := evidence.ResolvePath(obsBin)
	if err != nil {
		return false
	}
	binMatch := false
	for _, name := range det.ServeBinaryNames {
		if expBinRes, err := evidence.ResolvePath(filepath.Join(rootDir, "engine", name)); err == nil && sameResolvedPath(obsBinRes, expBinRes) {
			binMatch = true
			break
		}
	}
	if !binMatch {
		return false
	}
	if obsModel, hasObsM, err := OptionalStartupArgValue(rest[2:], []string{"--model"}); err != nil {
		return false
	} else if hasObsM {
		if declModel, hasDeclM, err := OptionalStartupArgValue(in.StartupArgs, []string{"--model"}); err != nil || (hasDeclM && obsModel != declModel) {
			return false
		}
	}
	if obsPort, hasObsP, err := OptionalStartupArgValue(rest[2:], []string{"--port"}); err != nil {
		return false
	} else if hasObsP {
		if declPort, hasDeclP, err := OptionalStartupArgValue(in.StartupArgs, []string{"--port"}); err != nil || (hasDeclP && obsPort != declPort) {
			return false
		}
	}
	if obsCtx, hasObsCtx, err := OptionalStartupArgValue(rest[2:], []string{"--max-context"}); err != nil || (hasObsCtx && obsCtx != strconv.Itoa(in.ContextSize)) {
		return false
	}
	return true
}

func comparableStartupArgs(family string, args []string, materialized *embedded.MLXMaterialized, bootstrapPath string) []string {
	if !isDirectoryFamily(family) {
		if usesServeSubcommand(family) {
			if stripped, err := stripDirectServeSubcommand(family, args); err == nil {
				return append([]string{"serve"}, stripped...)
			}
		}
		return slices.Clone(args)
	}
	caps, _ := engine.CapabilitiesOf(family)
	det, _ := engine.DetectionOf(family)
	if len(det.RewrittenProcessTitles) > 0 {
		if stripped, ok := stripServeSubcommandEntrypoint(family, args[skipPythonFlags(args):]); ok {
			return append([]string{"serve"}, stripped...)
		}
		return slices.Clone(args)
	}
	start := skipPythonFlags(args)
	rest := args[start:]
	if len(rest) >= 2 && isLegacyBootstrapPath(rest[0], bootstrapPath) && rest[1] == family {
		tail := rest[2:]
		if caps.SupportsFormalMode {
			return append([]string{effectiveMLXMaterialized(materialized).FormalPath}, tail...)
		}
		if len(det.PythonEntrypointModules) > 0 {
			return append([]string{"-m", det.PythonEntrypointModules[0]}, tail...)
		}
	}
	if caps.SupportsFormalMode && len(rest) >= 1 {
		if remapped, ok := remapMLXScriptArg(rest[0], materialized); ok {
			out := slices.Clone(args)
			out[start] = remapped
			return out
		}
	}
	return slices.Clone(args)
}

func effectiveMLXMaterialized(mat *embedded.MLXMaterialized) embedded.MLXMaterialized {
	eff := embedded.MLXMaterialized{FormalPath: managedMLXFormalCanonical, DiagnosticPath: managedMLXDiagCanonical}
	if mat != nil {
		if mat.FormalPath != "" {
			eff.FormalPath = mat.FormalPath
		}
		if mat.DiagnosticPath != "" {
			eff.DiagnosticPath = mat.DiagnosticPath
		}
	}
	return eff
}

func remapMLXScriptArg(raw string, mat *embedded.MLXMaterialized) (string, bool) {
	eff := effectiveMLXMaterialized(mat)
	if remapped, ok := embedded.RemapManagedMLXScript(raw, eff); ok {
		return remapped, true
	}
	if mat == nil || !filepath.IsAbs(raw) {
		return raw, false
	}
	rawRes, err := evidence.ResolvePath(raw)
	if err != nil {
		return raw, false
	}
	for _, pair := range [][2]string{{mat.FormalPath, eff.FormalPath}, {mat.DiagnosticPath, eff.DiagnosticPath}} {
		if pair[0] != "" && filepath.IsAbs(pair[0]) {
			if targetRes, err := evidence.ResolvePath(pair[0]); err == nil && sameResolvedPath(rawRes, targetRes) {
				return pair[1], true
			}
		}
	}
	return raw, false
}

// ValidateOfflineEndpoint enforces the offline loopback origin contract.
func ValidateOfflineEndpoint(endpoint string) error { return config.ValidateEndpoint(endpoint) }

// IsLoopbackEndpoint reports whether endpoint satisfies the offline loopback origin contract.
func IsLoopbackEndpoint(endpoint string) bool { return config.ValidateEndpoint(endpoint) == nil }

// MatchLegacyStartupArgs replaces existing --host/--port values on expectedArgs
// and compares against sanitized liveCommand[1:].
func MatchLegacyStartupArgs(expectedArgs, liveCommand []string, host string, port int) error {
	if len(liveCommand) == 0 {
		return &config.PreparationError{Code: 2, Reason: legacyArgMismatchReasonCode}
	}
	replacements := make(map[string]string, 2)
	if host != "" {
		replacements["--host"] = host
	}
	if port > 0 {
		replacements["--port"] = strconv.Itoa(port)
	}
	if !slices.Equal(SanitizedStartupArguments(liveCommand[1:]), ReplaceStartupArguments(expectedArgs, replacements)) {
		return &config.PreparationError{Code: 2, Reason: legacyArgMismatchReasonCode}
	}
	return nil
}

// CanonicalArgvSHA256 computes SHA-256 over NUL-delimited, NUL-terminated argv bytes.
func CanonicalArgvSHA256(argv []string) string {
	var buf bytes.Buffer
	for i, arg := range argv {
		if i > 0 {
			buf.WriteByte(0)
		}
		buf.WriteString(arg)
	}
	buf.WriteByte(0)
	return sha256Hex(buf.Bytes())
}

// CanonicalPathSHA256 computes SHA-256 over the raw path string bytes.
func CanonicalPathSHA256(path string) string { return sha256Hex([]byte(path)) }

// ReconcilePolystrataSiblingConfig accepts a hash-verified sibling --config path.
func ReconcilePolystrataSiblingConfig(family string, startupArgs []string, configPath, configSHA256 string, liveArgv []string) ([]string, string, bool) {
	if !isStrataFamily(family) || len(liveArgv) < 2 {
		return startupArgs, configPath, false
	}
	liveCfgRaw, found, err := OptionalStartupArgValue(liveArgv[2:], []string{"--config"})
	if err != nil || !found || liveCfgRaw == "" || liveCfgRaw == configPath {
		return startupArgs, configPath, false
	}
	if _, _, absOK := parseAbsPathStrict(liveCfgRaw); !absOK || fileio.IsLinkedPath(liveCfgRaw) || !fileio.IsRegularFile(liveCfgRaw) {
		return startupArgs, configPath, false
	}
	if _, err := config.HashFile(context.Background(), liveCfgRaw, configSHA256); err != nil {
		return startupArgs, configPath, false
	}
	rewritten := ReplaceStartupArguments(startupArgs, map[string]string{"--config": liveCfgRaw})
	if !slices.Equal(rewritten, liveArgv[1:]) {
		return startupArgs, configPath, false
	}
	return rewritten, liveCfgRaw, true
}

func sameResolvedPath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
