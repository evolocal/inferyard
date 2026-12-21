package provisioning

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

const defaultUVVenvTimeout, defaultUVInstallTimeout, psUVPython = 300 * time.Second, 1800 * time.Second, "3.12"

type (
	psVenvCreator struct {
		kind, executable string
		pythonVersion    *[2]int
		explicit         bool
	}
	psPythonOpts struct {
		system, venvPython string
		env                map[string]string
		venvCheck          func(string) bool
		versionProbe       func(string) (*[2]int, bool)
	}
	ManagedVenvOptions struct {
		OutDir, Family, Python, Version, ReleaseID, BuildID, SourceURL, ProxyOrigin, UVPath string
		Packages, WheelURLs                                                                 []string
		Upgrade                                                                             bool
		UVTimeout                                                                           time.Duration
		ProgressStream                                                                      io.Writer
		OnProgress                                                                          ProgressCallback
		Emitter                                                                             *ProgressEmitter
	}
)

var (
	psPreferredPythons       = [][2]int{{3, 12}, {3, 11}, {3, 13}, {3, 10}}
	psPythonCandidateNames   = []string{"python3.12", "python3.11", "python3.13", "python3.10", "python3", "python"}
	psPyVersionLineRE        = regexp.MustCompile(`^\s*(\d+)\.(\d+)\s*$`)
	droppedInstallGitEnvKeys = stringSet(
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_ASKPASS", "GIT_CEILING_DIRECTORIES", "GIT_COMMON_DIR",
		"GIT_CONFIG", "GIT_DIR", "GIT_EXEC_PATH", "GIT_INDEX_FILE", "GIT_NAMESPACE", "GIT_OBJECT_DIRECTORY",
		"GIT_PREFIX", "GIT_PROXY_COMMAND", "GIT_SSH", "GIT_SSH_COMMAND", "GIT_SUPER_PREFIX",
		"GIT_TEMPLATE_DIR", "GIT_TERMINAL_PROMPT", "GIT_WORK_TREE", "SSH_ASKPASS", "SSH_ASKPASS_REQUIRE",
	)
)

func SanitizeInstallGitEnv(environ []string) []string {
	out := slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		k, _, ok := strings.Cut(entry, "=")
		u := strings.ToUpper(strings.TrimSpace(k))
		return ok && (strings.HasPrefix(u, "GIT_CONFIG_") || droppedInstallGitEnvKeys[u])
	})
	return append(out, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=")
}
func MiseShimsDirs() []string {
	if d := strings.TrimSpace(os.Getenv("MISE_DATA_DIR")); d != "" {
		return []string{filepath.Join(d, "shims")}
	}
	var dirs []string
	if d := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); runtime.GOOS == "windows" && d != "" {
		dirs = append(dirs, filepath.Join(d, "mise", "shims"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "share", "mise", "shims"))
	}
	return dirs
}
func statExec(p, system string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || system == "Windows" || info.Mode().Perm()&0o111 != 0)
}
func runManagedCmd(ctx context.Context, cmdArgs []string, dir string, env []string, timeout time.Duration, stdoutW, stderrW io.Writer, streamInstaller, groupKill bool) (int, string, string, error) {
	ctx = cmp.Or(ctx, context.Background())
	if err := proctree.ContextErr(ctx); err != nil {
		return -1, "", "", err
	}
	cCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cCtx, cmdArgs[0], cmdArgs[1:]...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, 500*time.Millisecond
	if groupKill {
		proctree.ConfigureGroup(cmd)
		cmd.Cancel = func() error {
			proctree.TerminateGroup(cmd, 0)
			return nil
		}
	} else {
		proctree.ApplyNoWindow(cmd)
	}
	var outBuf, errBuf bytes.Buffer
	if stdoutW != nil || stderrW != nil {
		cmd.Stdout, cmd.Stderr = stdoutW, stderrW
	} else if streamInstaller {
		defer attachInstallerOutput(ctx, cmd, &outBuf, &errBuf)()
	} else {
		cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	}
	if runErr := cmd.Run(); runErr != nil {
		if ctx.Err() != nil {
			return -1, outBuf.String(), errBuf.String(), ctx.Err()
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok && cCtx.Err() == nil {
			return exitErr.ExitCode(), outBuf.String(), errBuf.String(), nil
		}
		return -1, outBuf.String(), errBuf.String(), pick(cCtx.Err() != nil, context.DeadlineExceeded, runErr)
	}
	return 0, outBuf.String(), errBuf.String(), nil
}
func runProbeCmd(ctx context.Context, timeout time.Duration, args ...string) (int, string, bool) {
	rc, out, _, err := runManagedCmd(ctx, args, "", nil, timeout, nil, nil, false, false)
	return rc, out, err == nil
}
func psEnvMap(override map[string]string) map[string]string {
	if override != nil {
		return override
	}
	out := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}
func psLookupEnv(env map[string]string, key, system string) (string, bool) {
	if v, ok := env[key]; ok {
		return v, true
	}
	if system == "Windows" {
		for k, v := range env {
			if strings.EqualFold(k, key) {
				return v, true
			}
		}
	}
	return "", false
}
func psLookPathIn(name, searchPath, system string) string {
	if searchPath == "" || name == "" {
		return ""
	}
	exts := pick(system == "Windows" && filepath.Ext(name) == "", []string{".exe", ".cmd", ".bat", ""}, []string{""})
	for _, dir := range filepath.SplitList(searchPath) {
		for _, ext := range exts {
			if cand := filepath.Join(dir, name+ext); dir != "" && statExec(cand, system) {
				abs, _ := filepath.Abs(cand)
				return cmp.Or(abs, cand)
			}
		}
	}
	return ""
}
func findUVExecutable(ctx context.Context, env map[string]string, system string, includeMise, verifyAll bool) string {
	system = cmp.Or(system, NativePlatform().System)
	isWin, srcEnv := system == "Windows", psEnvMap(env)
	exe := pick(isWin, "uv.exe", "uv")
	searchPath, okPath := psLookupEnv(srcEnv, "PATH", system)
	if !okPath {
		searchPath = os.Getenv("PATH")
	}
	home := ""
	if env == nil {
		home, _ = os.UserHomeDir()
	} else {
		winHome, _ := psLookupEnv(srcEnv, "USERPROFILE", system)
		unixHome, _ := psLookupEnv(srcEnv, "HOME", system)
		home = cmp.Or(pick(isWin, winHome, ""), unixHome)
	}
	type candSpec struct {
		path   string
		verify bool
	}
	var cands []candSpec
	add := func(p string, verify bool) { cands = appendIf(cands, p != "", candSpec{p, verify}) }
	if d, _ := psLookupEnv(srcEnv, "INFERYARD_UV_DIR", system); strings.TrimSpace(d) != "" {
		add(filepath.Join(strings.TrimSpace(d), exe), verifyAll)
	}
	if home != "" {
		add(filepath.Join(home, ".local", "share", "inferyard", "bin", exe), verifyAll)
		add(filepath.Join(home, ".local", "bin", exe), verifyAll)
	}
	add(psLookPathIn("uv", searchPath, system), verifyAll)
	if tools, _ := psLookupEnv(srcEnv, "INFERYARD_TOOLS_DIR", system); strings.TrimSpace(tools) != "" {
		t := strings.TrimSpace(tools)
		add(psLookPathIn("uv", t, system), verifyAll)
		add(filepath.Join(t, exe), verifyAll)
	}
	if includeMise {
		for _, dir := range MiseShimsDirs() {
			add(filepath.Join(dir, exe), true)
		}
	}
	seen := map[string]bool{}
	for _, c := range cands {
		p := c.path
		if c.verify {
			abs, _ := filepath.Abs(p)
			p = cmp.Or(abs, p)
		}
		key := pick(isWin, strings.ToLower(p), p)
		if seen[key] || !statExec(p, system) {
			seen[key] = true
			continue
		}
		seen[key] = true
		if c.verify {
			rc, out, ok := runProbeCmd(ctx, 10*time.Second, p, "--version")
			if f := strings.Fields(strings.TrimSpace(out)); !ok || rc != 0 || (includeMise && (len(f) < 2 || (!strings.EqualFold(f[0], "uv") && !strings.EqualFold(f[0], "uv.exe")))) {
				continue
			}
		}
		return p
	}
	return ""
}
func (c *psVenvCreator) buildVenvCommand(venvDir string) []string {
	return pick(c.kind == "uv", []string{c.executable, "venv", "--no-project", "--seed", "--python", psUVPython, venvDir}, []string{c.executable, "-m", "venv", venvDir})
}
func isSupportedPolystrataPython(ver *[2]int) bool {
	return ver != nil && ver[0] == 3 && ver[1] >= 10 && ver[1] <= 13
}
func probePythonInterpreter(ctx context.Context, executable, system string) (*[2]int, string, bool) {
	system = cmp.Or(system, NativePlatform().System)
	rc, stdout, ok := runProbeCmd(ctx, 10*time.Second, executable, "-c", "import sys; print(f'{sys.version_info[0]}.{sys.version_info[1]}\\n{sys.executable}')")
	lines := splitNonEmpty(stdout, "\n")
	if !ok || rc != 0 || len(lines) == 0 {
		return nil, "", false
	}
	m := psPyVersionLineRE.FindStringSubmatch(lines[0])
	if len(m) != 3 {
		return nil, "", false
	}
	maj, _ := strconv.Atoi(m[1])
	minV, _ := strconv.Atoi(m[2])
	resolved, _ := filepath.Abs(executable)
	if len(lines) >= 2 && statExec(lines[1], system) {
		abs, _ := filepath.Abs(lines[1])
		resolved = cmp.Or(abs, resolved)
	}
	return &[2]int{maj, minV}, resolved, true
}
func resolvePolystrataVenvCreator(ctx context.Context, opts psPythonOpts) (*psVenvCreator, []map[string]any) {
	system, searchPath := cmp.Or(opts.system, NativePlatform().System), os.Getenv("PATH")
	if v, ok := psLookupEnv(opts.env, "PATH", system); opts.env != nil && ok {
		searchPath = v
	}
	installFix := cmp.Or(map[string]string{"Linux": "sudo apt install python3.12 python3.12-venv", "Darwin": "brew install python@3.12", "Windows": "winget install --id Python.Python.3.12"}[system], "uv venv --seed --python 3.12")
	venvFix := func(ver *[2]int) string {
		if system != "Linux" {
			return installFix
		}
		if ver != nil {
			return fmt.Sprintf("sudo apt install python%d.%d-venv", ver[0], ver[1])
		}
		return "sudo apt install python3-venv"
	}
	checkVenv := opts.venvCheck
	if checkVenv == nil {
		checkVenv = func(p string) bool {
			rc, _, ok := runProbeCmd(ctx, 10*time.Second, p, "-c", "import venv, ensurepip")
			return ok && rc == 0
		}
	}
	probe := func(exe string) (*[2]int, string) {
		abs, _ := filepath.Abs(exe)
		if opts.versionProbe != nil {
			v, _ := opts.versionProbe(exe)
			return v, abs
		}
		if v, c, ok := probePythonInterpreter(ctx, exe, system); ok {
			return v, c
		}
		return nil, abs
	}
	blocked := func(code, msg, fix string) (*psVenvCreator, []map[string]any) {
		return nil, []map[string]any{psBlocker(code, msg, fix)}
	}
	if opts.venvPython != "" {
		text, resolved := strings.TrimSpace(opts.venvPython), ""
		if text != "" && !strings.ContainsAny(opts.venvPython, "\x00\r\n") {
			if strings.ContainsAny(text, "/\\") || strings.HasPrefix(text, "~") || filepath.IsAbs(text) {
				if exp, err := expandUserPath(text); err == nil && statExec(exp, system) {
					resolved, _ = filepath.Abs(exp)
				}
			} else {
				resolved = psLookPathIn(text, searchPath, system)
			}
		}
		if resolved == "" {
			return blocked("polystrata_python_unsupported", fmt.Sprintf("Explicit --python '%s' was not found or is not executable; PolyStrata requires Python 3.10-3.13.", opts.venvPython), installFix)
		}
		ver, concrete := probe(resolved)
		if !isSupportedPolystrataPython(ver) {
			label := "unknown"
			if ver != nil {
				label = fmt.Sprintf("%d.%d", ver[0], ver[1])
			}
			return blocked("polystrata_python_unsupported", fmt.Sprintf("Explicit --python '%s' is Python %s; PolyStrata requires Python 3.10-3.13.", resolved, label), installFix)
		}
		if !checkVenv(concrete) {
			return blocked("polystrata_python_venv_missing", fmt.Sprintf("Python %d.%d at '%s' lacks venv/ensurepip support.", ver[0], ver[1], concrete), venvFix(ver))
		}
		return &psVenvCreator{"python", concrete, ver, true}, nil
	}
	effEnv := maps.Clone(psEnvMap(opts.env))
	effEnv["PATH"] = searchPath
	if uv := findUVExecutable(ctx, effEnv, system, false, true); uv != "" {
		return &psVenvCreator{"uv", uv, ptr([2]int{3, 12}), false}, nil
	}
	var rawCands []string
	for _, name := range psPythonCandidateNames {
		found := psLookPathIn(name, searchPath, system)
		rawCands = appendIf(rawCands, found != "", found)
	}
	if py := psLookPathIn("py", searchPath, system); system == "Windows" && py != "" {
		for _, pv := range psPreferredPythons {
			if rc, out, ok := runProbeCmd(ctx, 5*time.Second, py, fmt.Sprintf("-%d.%d", pv[0], pv[1]), "-c", "import sys; print(sys.executable)"); ok && rc == 0 && strings.TrimSpace(out) != "" {
				rawCands = append(rawCands, strings.TrimSpace(out))
			}
		}
	}
	type cand struct {
		rank, order int
		exe         string
		ver         [2]int
	}
	var compat []cand
	var incomp []string
	seenPath, seenIncomp, seenConc := map[string]bool{}, map[string]bool{}, map[string]bool{}
	normKey := func(p string) string { return pick(system == "Windows", strings.ToLower(p), p) }
	for idx, raw := range rawCands {
		abs, _ := filepath.Abs(raw)
		if seenPath[normKey(abs)] {
			continue
		}
		seenPath[normKey(abs)] = true
		ver, concrete := probe(abs)
		if isSupportedPolystrataPython(ver) {
			rank := slices.Index(psPreferredPythons, *ver)
			compat = append(compat, cand{pick(rank >= 0, rank, len(psPreferredPythons)), idx, concrete, *ver})
		} else if ver != nil {
			if txt := fmt.Sprintf("%d.%d", ver[0], ver[1]); !seenIncomp[txt] {
				seenIncomp[txt], incomp = true, append(incomp, txt)
			}
		}
	}
	sort.Slice(compat, func(i, j int) bool {
		return compat[i].rank < compat[j].rank || (compat[i].rank == compat[j].rank && compat[i].order < compat[j].order)
	})
	var firstMissing *[2]int
	for _, c := range compat {
		if !seenConc[normKey(c.exe)] {
			seenConc[normKey(c.exe)] = true
			v := c.ver
			if checkVenv(c.exe) {
				return &psVenvCreator{"python", c.exe, &v, false}, nil
			}
			firstMissing = cmp.Or(firstMissing, &v)
		}
	}
	if firstMissing != nil {
		return blocked("polystrata_python_venv_missing", "Python venv support (with ensurepip) is required for PolyStrata.", venvFix(firstMissing))
	}
	detail := pick(len(incomp) > 0, fmt.Sprintf(" (found unsupported Python %s)", strings.Join(incomp, ", ")), "")
	return blocked("polystrata_python_unsupported", fmt.Sprintf("No compatible Python 3.10-3.13 or uv was found%s; PolyStrata does not use Python 3.15.", detail), installFix)
}
func pickVenvPython(venvDir, preferred, system string) string {
	isWin := system == "Windows"
	dirs := pick(isWin, []string{filepath.Join(venvDir, "Scripts"), venvDir}, []string{filepath.Join(venvDir, "bin")})
	names := pick(isWin, []string{"python.exe", "python"}, []string{"python", "python3"})
	cands := appendIf([]string(nil), preferred != "" && slices.ContainsFunc(dirs, func(d string) bool { return filepath.Clean(filepath.Dir(preferred)) == filepath.Clean(d) }), filepath.Clean(preferred))
	for _, d := range dirs {
		for _, n := range names {
			cands = append(cands, filepath.Join(d, n))
		}
	}
	for _, p := range cands {
		if statExec(p, system) {
			return p
		}
	}
	return ""
}
func managedVenvPython(venvDir string) string {
	return pick(runtime.GOOS == "windows", filepath.Join(venvDir, "Scripts", "python.exe"), filepath.Join(venvDir, "bin", "python3"))
}
func ValidateManagedVenvTarget(unitDir, expectedFamily string) error {
	venvDir := filepath.Join(unitDir, "venv")
	venvPy := managedVenvPython(venvDir)
	unitReal, uErr := evidence.ResolvePathStrict(unitDir)
	parentReal, pErr := evidence.ResolvePathStrict(filepath.Dir(venvPy))
	doc := readJSONMap(filepath.Join(unitDir, "installation.json"), false)
	switch {
	case expectedFamily == "":
		return errors.New("family is required for managed_venv upgrade")
	case !isRegularDir(unitDir):
		return errors.New("managed_venv directory is missing or symlinked")
	case doc == nil:
		return errors.New("managed_venv installation.json not found or invalid")
	case trimVal(doc, "family") != expectedFamily:
		return errors.New("managed_venv family mismatch")
	case !isRegularDir(venvDir) || uErr != nil:
		return errors.New("managed_venv directory is missing or symlinked")
	case !fileio.IsRegularFile(venvPy) || pErr != nil || !fileio.IsWithinRoot(parentReal, unitReal):
		return errors.New("managed_venv python is missing or outside engine directory")
	default:
		return nil
	}
}
func cleanVenvSpecs(raw []string) ([]string, error) {
	specs := make([]string, 0, len(raw))
	for _, item := range raw {
		t := strings.TrimSpace(item)
		if strings.ContainsAny(item, "\x00\r\n") || strings.HasPrefix(t, "-") {
			return nil, prepErr("invalid_input")
		}
		specs = appendIf(specs, t != "", t)
	}
	return specs, nil
}
func runUVCommand(ctx context.Context, uvBin string, args, env []string, timeout time.Duration) error {
	rc, _, stderr, err := runManagedCmd(ctx, append([]string{uvBin}, args...), "", env, timeout, nil, nil, false, false)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": pick(errors.Is(err, context.DeadlineExceeded), "uv_timeout", redaction.ExtractSubprocessError(stderr, 1, 0, 0))})
	}
	if rc != 0 {
		return NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": redaction.ExtractSubprocessError(stderr, rc, 0, 0)})
	}
	return nil
}
func PrepareManagedVenv(ctx context.Context, opts ManagedVenvOptions) (_ map[string]any, retErr error) {
	failCause := func(reason, cause string) error {
		return NewPrepError(reason, 2, map[string]any{"failure_cause": cause})
	}
	err := proctree.ContextErr(ctx)
	family := strings.TrimSpace(opts.Family)
	if err == nil && managedVenvFamilies[family] == "" {
		err = failCause("invalid_input", "unsupported_family")
	}
	wheels := tryGet(&err, func() ([]string, error) { return cleanVenvSpecs(opts.WheelURLs) })
	pkgs := tryGet(&err, func() ([]string, error) { return cleanVenvSpecs(opts.Packages) })
	if err == nil && len(wheels) == 0 && len(pkgs) == 0 {
		err = failCause("invalid_input", "managed_venv_packages_required")
	}
	failIf(&err, opts.UVTimeout < 0, "invalid_input")
	if err != nil {
		return nil, err
	}
	pkgs = mergeManagedVenvCompanionPackages(opts.Family, wheels, pkgs)
	venvTimeout, installTimeout := cmp.Or(opts.UVTimeout, defaultUVVenvTimeout), cmp.Or(opts.UVTimeout, defaultUVInstallTimeout)
	uvBin := cmp.Or(strings.TrimSpace(opts.UVPath), findUVExecutable(ctx, nil, NativePlatform().System, true, false))
	if uvBin == "" {
		return nil, failCause("engine_install_failed", "uv_not_found")
	}
	env, err := applySubprocessProxyEnv(os.Environ(), strings.TrimSpace(opts.ProxyOrigin), "")
	if err != nil {
		return nil, err
	}
	env = SanitizeInstallGitEnv(env)
	emitter := resolveEngineEmitter(opts.Emitter, opts.ProgressStream, opts.OnProgress)
	emitter.Emit("creating_venv", 0, nil, nil, nil, nil, "", false)
	var target string
	var existingReceipt map[string]any
	if opts.Upgrade {
		if e := ValidateManagedVenvTarget(opts.OutDir, family); e != nil {
			return nil, failCause("invalid_input", e.Error())
		}
		if target, err = evidence.ResolvePathStrict(opts.OutDir); err != nil {
			return nil, diskErr(err)
		}
		existingReceipt = ReadManagedEngineReceipt(target)
	} else {
		absTarget, err := evidence.AbsolutePreserveLinks(opts.OutDir)
		if err != nil {
			return nil, diskErr(err)
		}
		if info, lErr := os.Lstat(absTarget); lErr == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return nil, prepErr("unsafe_output_path")
		} else if errors.Is(lErr, os.ErrNotExist) {
			err = mkdirDisk(filepath.Dir(absTarget))
		}
		target = tryGet(&err, func() (string, error) { return validateNewPath(opts.OutDir, nil) })
		tryDo(&err, func() error { return mapOutputTreeErr(os.Mkdir(target, 0o700)) })
		if err != nil {
			return nil, err
		}
		chmodPosix(target, 0o700)
		defer func() {
			if retErr != nil {
				_ = os.RemoveAll(target)
			}
		}()
	}
	venvDir := filepath.Join(target, "venv")
	if !opts.Upgrade {
		pyVer := cmp.Or(strings.TrimSpace(opts.Python), "3.12")
		failIf(&err, strings.ContainsAny(opts.Python, "\x00\r\n") || strings.HasPrefix(pyVer, "-"), "invalid_input")
		tryDo(&err, func() error {
			return runUVCommand(ctx, uvBin, []string{"venv", "--python", pyVer, venvDir}, env, venvTimeout)
		})
		if err != nil {
			return nil, err
		}
	}
	emitter.Emit("installing_packages", 0, nil, nil, nil, nil, "", false)
	installWheels := wheels
	if HasPinnedTier2Wheel(installWheels) {
		stageDir, err := os.MkdirTemp("", "inferyard-wheels-*")
		if err != nil {
			return nil, diskErr(err)
		}
		defer os.RemoveAll(stageDir)
		if staged, err := StagePinnedWheels(ctx, installWheels, stageDir, StagePinnedWheelsOptions{ProxyOrigin: strings.TrimSpace(opts.ProxyOrigin), Timeout: installTimeout, Emitter: emitter}); err != nil {
			if !IsWheelStageNetworkError(ctx, err) {
				return nil, err
			}
		} else {
			installWheels = staged
		}
	}
	venvPy, pipArgs := managedVenvPython(venvDir), pick(opts.Upgrade, []string{"pip", "install", "--upgrade"}, []string{"pip", "install"})
	if err := runUVCommand(ctx, uvBin, append(append(append(pipArgs, "--python", venvPy), installWheels...), pkgs...), env, installTimeout); err != nil {
		return nil, err
	}
	if len(findVenvDistInfos(venvDir, family)) == 0 {
		return nil, failCause("engine_install_failed", "engine_package_missing:"+family)
	}
	emitter.Emit("registering_engine", 0, nil, nil, nil, nil, "", false)
	instPath := filepath.Join(target, "installation.json")
	if !(opts.Upgrade && fileio.IsRegularFile(instPath)) {
		execRes, err := engines.InitInstallation(ctx, engines.InitInstallationOptions{Family: family, Executable: venvPy, OutPath: instPath, WorkingDirectory: target, RuntimeRoots: []string{venvDir}})
		if err != nil || execRes.ExitCode != 0 {
			cause := "io_error"
			if err == nil && len(execRes.Limitations) > 0 && execRes.Limitations[0] != "" {
				cause = execRes.Limitations[0]
			}
			return nil, failCause("engine_install_failed", cause)
		}
	}
	resolvedVer := cmp.Or(readVenvPackageVersion(venvDir, family), strings.TrimSpace(inferManagedVersion(family, opts.Version, "", pkgs, wheels, "")))
	if resolvedVer != "" {
		if doc := readJSONMap(instPath, false); doc != nil {
			doc["version"] = resolvedVer
			_ = writeJSONAtomic(instPath, doc)
		}
	}
	effSource := sanitizeReceiptSourceURL(opts.SourceURL)
	for _, w := range wheels {
		if effSource == "" && wheelMatchesManagedFamily(w, family) {
			effSource = sanitizeReceiptSourceURL(w)
		}
	}
	if effSource == "" && opts.Upgrade {
		effSource = sanitizeReceiptSourceURL(trimVal(existingReceipt, "source_url"))
	}
	if effSource == "" && len(wheels) > 0 {
		effSource = sanitizeReceiptSourceURL(wheels[0])
	}
	receiptPath, err := writeManagedEngineReceipt(target, managedEngineReceiptOpts{family, ManagedVenvInstallMode, resolvedVer, cmp.Or(strings.TrimSpace(opts.ReleaseID), trimVal(existingReceipt, "release_id")), cmp.Or(strings.TrimSpace(opts.BuildID), trimVal(existingReceipt, "build_id")), effSource, pick(opts.Upgrade, trimVal(existingReceipt, "installed_at"), "")})
	tryDo(&err, func() error { return syncDirDisk(target) })
	if err != nil {
		return nil, err
	}
	return map[string]any{"out": target, "family": family, "installation_path": instPath, "managed_receipt": receiptPath, "install_mode": ManagedVenvInstallMode, "version": nilIfEmpty(resolvedVer), "status": "done"}, nil
}
