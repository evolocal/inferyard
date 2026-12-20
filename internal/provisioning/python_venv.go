package provisioning

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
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

const (
	defaultUVVenvTimeout    = 300 * time.Second
	defaultUVInstallTimeout = 1800 * time.Second
	psUVPython              = "3.12"
)

var (
	psPreferredPythons       = [][2]int{{3, 12}, {3, 11}, {3, 13}, {3, 10}}
	psPythonCandidateNames   = []string{"python3.12", "python3.11", "python3.13", "python3.10", "python3", "python"}
	psPyVersionLineRE        = regexp.MustCompile(`^\s*(\d+)\.(\d+)\s*$`)
	droppedInstallGitEnvKeys = map[string]bool{
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_ASKPASS": true, "GIT_CEILING_DIRECTORIES": true,
		"GIT_COMMON_DIR": true, "GIT_CONFIG": true, "GIT_DIR": true, "GIT_EXEC_PATH": true,
		"GIT_INDEX_FILE": true, "GIT_NAMESPACE": true, "GIT_OBJECT_DIRECTORY": true, "GIT_PREFIX": true,
		"GIT_PROXY_COMMAND": true, "GIT_SSH": true, "GIT_SSH_COMMAND": true, "GIT_SUPER_PREFIX": true,
		"GIT_TEMPLATE_DIR": true, "GIT_TERMINAL_PROMPT": true, "GIT_WORK_TREE": true,
		"SSH_ASKPASS": true, "SSH_ASKPASS_REQUIRE": true,
	}
)

func SanitizeInstallGitEnv(environ []string) []string {
	out := make([]string, 0, len(environ)+4)
	for _, entry := range environ {
		if k, _, ok := strings.Cut(entry, "="); ok {
			if u := strings.ToUpper(strings.TrimSpace(k)); strings.HasPrefix(u, "GIT_CONFIG_") || droppedInstallGitEnvKeys[u] {
				continue
			}
		}
		out = append(out, entry)
	}
	return append(out, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=")
}

func MiseShimsDirs() []string {
	if d := strings.TrimSpace(os.Getenv("MISE_DATA_DIR")); d != "" {
		return []string{filepath.Join(d, "shims")}
	}
	var dirs []string
	if runtime.GOOS == "windows" {
		if d := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); d != "" {
			dirs = append(dirs, filepath.Join(d, "mise", "shims"))
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "share", "mise", "shims"))
	}
	return dirs
}

func isFileExecForSystem(info os.FileInfo, system string) bool {
	return info != nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || system == "Windows" || info.Mode().Perm()&0o111 != 0)
}

func runManagedCmd(ctx context.Context, cmdArgs []string, dir string, env []string, timeout time.Duration, stdoutW, stderrW io.Writer, streamInstaller, groupKill bool) (int, string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := proctree.ContextErr(ctx); err != nil {
		return -1, "", "", err
	}
	cCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cCtx, cmdArgs[0], cmdArgs[1:]...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, 500*time.Millisecond
	if groupKill {
		proctree.ConfigureGroup(cmd)
		cmd.Cancel = func() error { proctree.TerminateGroup(cmd, 0); return nil }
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
		if cCtx.Err() != nil {
			return -1, outBuf.String(), errBuf.String(), context.DeadlineExceeded
		}
		return -1, outBuf.String(), errBuf.String(), runErr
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
	exts := []string{""}
	if system == "Windows" && filepath.Ext(name) == "" {
		exts = []string{".exe", ".cmd", ".bat", ""}
	}
	for _, dir := range filepath.SplitList(searchPath) {
		for _, ext := range exts {
			if dir != "" {
				if cand := filepath.Join(dir, name+ext); func() bool { i, e := os.Stat(cand); return e == nil && isFileExecForSystem(i, system) }() {
					if abs, err := filepath.Abs(cand); err == nil {
						return abs
					}
					return cand
				}
			}
		}
	}
	return ""
}

func findUVExecutable(ctx context.Context, env map[string]string, system string, includeMise, verifyAll bool) string {
	system = firstNonEmpty(system, NativePlatform().System)
	isWin, exe, srcEnv := system == "Windows", "uv", psEnvMap(env)
	if isWin {
		exe = "uv.exe"
	}
	searchPath, okPath := psLookupEnv(srcEnv, "PATH", system)
	if !okPath {
		searchPath = os.Getenv("PATH")
	}
	home := ""
	if env == nil {
		home, _ = os.UserHomeDir()
	} else {
		if isWin {
			home, _ = psLookupEnv(srcEnv, "USERPROFILE", system)
		}
		if home == "" {
			home, _ = psLookupEnv(srcEnv, "HOME", system)
		}
	}
	var cands []string
	if d, _ := psLookupEnv(srcEnv, "INFERYARD_UV_DIR", system); strings.TrimSpace(d) != "" {
		cands = append(cands, filepath.Join(strings.TrimSpace(d), exe))
	}
	if home != "" {
		cands = append(cands, filepath.Join(home, ".local", "share", "inferyard", "bin", exe), filepath.Join(home, ".local", "bin", exe))
	}
	if found := psLookPathIn("uv", searchPath, system); found != "" {
		cands = append(cands, found)
	}
	if tools, _ := psLookupEnv(srcEnv, "INFERYARD_TOOLS_DIR", system); strings.TrimSpace(tools) != "" {
		if found := psLookPathIn("uv", strings.TrimSpace(tools), system); found != "" {
			cands = append(cands, found)
		}
		cands = append(cands, filepath.Join(strings.TrimSpace(tools), exe))
	}
	seen := map[string]bool{}
	tryCand := func(cand string, verify bool) string {
		p := cand
		if verify {
			if abs, err := filepath.Abs(cand); err == nil {
				p = abs
			}
		}
		key := p
		if isWin {
			key = strings.ToLower(p)
		}
		if seen[key] {
			return ""
		}
		seen[key] = true
		if info, err := os.Stat(p); err != nil || !isFileExecForSystem(info, system) {
			return ""
		}
		if verify {
			rc, out, ok := runProbeCmd(ctx, 10*time.Second, p, "--version")
			if !ok || rc != 0 {
				return ""
			}
			if includeMise {
				if f := strings.Fields(strings.TrimSpace(out)); len(f) < 2 || (!strings.EqualFold(f[0], "uv") && !strings.EqualFold(f[0], "uv.exe")) {
					return ""
				}
			}
		}
		return p
	}
	for _, cand := range cands {
		if p := tryCand(cand, verifyAll); p != "" {
			return p
		}
	}
	if includeMise {
		for _, dir := range MiseShimsDirs() {
			if p := tryCand(filepath.Join(dir, exe), true); p != "" {
				return p
			}
		}
	}
	return ""
}

type psVenvCreator struct {
	kind, executable string
	pythonVersion    *[2]int
	explicit         bool
}

func (c *psVenvCreator) buildVenvCommand(venvDir string) []string {
	if c.kind == "uv" {
		return []string{c.executable, "venv", "--no-project", "--seed", "--python", psUVPython, venvDir}
	}
	return []string{c.executable, "-m", "venv", venvDir}
}

type psPythonOpts struct {
	system, venvPython string
	env                map[string]string
	venvCheck          func(string) bool
	versionProbe       func(string) (*[2]int, bool)
}

func isSupportedPolystrataPython(ver *[2]int) bool {
	return ver != nil && ver[0] == 3 && ver[1] >= 10 && ver[1] <= 13
}

func probePythonInterpreter(ctx context.Context, executable, system string) (*[2]int, string, bool) {
	system = firstNonEmpty(system, NativePlatform().System)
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
	if len(lines) >= 2 {
		if info, err := os.Stat(lines[1]); err == nil && isFileExecForSystem(info, system) {
			if abs, err := filepath.Abs(lines[1]); err == nil {
				resolved = abs
			}
		}
	}
	return &[2]int{maj, minV}, resolved, true
}

func psInstallPythonFix(system string) string {
	return firstNonEmpty(map[string]string{"Linux": "sudo apt install python3.12 python3.12-venv", "Darwin": "brew install python@3.12", "Windows": "winget install --id Python.Python.3.12"}[system], "uv venv --seed --python 3.12")
}

func psVenvMissingFix(system string, ver *[2]int) string {
	if system != "Linux" {
		return psInstallPythonFix(system)
	}
	if ver != nil {
		return fmt.Sprintf("sudo apt install python%d.%d-venv", ver[0], ver[1])
	}
	return "sudo apt install python3-venv"
}

func resolvePolystrataVenvCreator(ctx context.Context, opts psPythonOpts) (*psVenvCreator, []map[string]any) {
	system, searchPath := firstNonEmpty(opts.system, NativePlatform().System), os.Getenv("PATH")
	if v, ok := psLookupEnv(opts.env, "PATH", system); opts.env != nil && ok {
		searchPath = v
	}
	checkVenv := opts.venvCheck
	if checkVenv == nil {
		checkVenv = func(p string) bool { rc, _, ok := runProbeCmd(ctx, 10*time.Second, p, "-c", "import venv, ensurepip"); return ok && rc == 0 }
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
		return nil, []map[string]any{psMakeBlocker(code, msg, fix, nil)}
	}
	if opts.venvPython != "" {
		text, resolved := strings.TrimSpace(opts.venvPython), ""
		if text != "" && !strings.ContainsAny(opts.venvPython, "\x00\r\n") {
			if strings.ContainsAny(text, "/\\") || strings.HasPrefix(text, "~") || filepath.IsAbs(text) {
				if exp, err := expandUserPath(text); err == nil {
					if info, err := os.Stat(exp); err == nil && isFileExecForSystem(info, system) {
						resolved, _ = filepath.Abs(exp)
					}
				}
			} else {
				resolved = psLookPathIn(text, searchPath, system)
			}
		}
		if resolved == "" {
			return blocked("polystrata_python_unsupported", fmt.Sprintf("Explicit --python '%s' was not found or is not executable; PolyStrata requires Python 3.10-3.13.", opts.venvPython), psInstallPythonFix(system))
		}
		ver, concrete := probe(resolved)
		if !isSupportedPolystrataPython(ver) {
			label := "unknown"
			if ver != nil {
				label = fmt.Sprintf("%d.%d", ver[0], ver[1])
			}
			return blocked("polystrata_python_unsupported", fmt.Sprintf("Explicit --python '%s' is Python %s; PolyStrata requires Python 3.10-3.13.", resolved, label), psInstallPythonFix(system))
		}
		if !checkVenv(concrete) {
			return blocked("polystrata_python_venv_missing", fmt.Sprintf("Python %d.%d at '%s' lacks venv/ensurepip support.", ver[0], ver[1], concrete), psVenvMissingFix(system, ver))
		}
		return &psVenvCreator{"python", concrete, ver, true}, nil
	}
	effEnv := map[string]string{}
	for k, v := range psEnvMap(opts.env) {
		effEnv[k] = v
	}
	effEnv["PATH"] = searchPath
	if uv := findUVExecutable(ctx, effEnv, system, false, true); uv != "" {
		return &psVenvCreator{"uv", uv, ptr([2]int{3, 12}), false}, nil
	}
	var rawCands []string
	for _, name := range psPythonCandidateNames {
		if found := psLookPathIn(name, searchPath, system); found != "" {
			rawCands = append(rawCands, found)
		}
	}
	if system == "Windows" {
		if py := psLookPathIn("py", searchPath, system); py != "" {
			for _, pv := range psPreferredPythons {
				if rc, out, ok := runProbeCmd(ctx, 5*time.Second, py, fmt.Sprintf("-%d.%d", pv[0], pv[1]), "-c", "import sys; print(sys.executable)"); ok && rc == 0 && strings.TrimSpace(out) != "" {
					rawCands = append(rawCands, strings.TrimSpace(out))
				}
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
	normKey := func(p string) string {
		if system == "Windows" {
			return strings.ToLower(p)
		}
		return p
	}
	for idx, raw := range rawCands {
		abs, _ := filepath.Abs(raw)
		if seenPath[normKey(abs)] {
			continue
		}
		seenPath[normKey(abs)] = true
		ver, concrete := probe(abs)
		if isSupportedPolystrataPython(ver) {
			rank := len(psPreferredPythons)
			for i, pv := range psPreferredPythons {
				if pv == *ver {
					rank = i
					break
				}
			}
			compat = append(compat, cand{rank, idx, concrete, *ver})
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
			if firstMissing == nil {
				firstMissing = &v
			}
		}
	}
	if firstMissing != nil {
		return blocked("polystrata_python_venv_missing", "Python venv support (with ensurepip) is required for PolyStrata.", psVenvMissingFix(system, firstMissing))
	}
	detail := ""
	if len(incomp) > 0 {
		detail = fmt.Sprintf(" (found unsupported Python %s)", strings.Join(incomp, ", "))
	}
	return blocked("polystrata_python_unsupported", fmt.Sprintf("No compatible Python 3.10-3.13 or uv was found%s; PolyStrata does not use Python 3.15.", detail), psInstallPythonFix(system))
}

func pickVenvPython(venvDir, preferred, system string) string {
	dirs, names := []string{filepath.Join(venvDir, "bin")}, []string{"python", "python3"}
	if system == "Windows" {
		dirs, names = []string{filepath.Join(venvDir, "Scripts"), venvDir}, []string{"python.exe", "python"}
	}
	var cands []string
	if preferred != "" {
		for _, d := range dirs {
			if filepath.Clean(filepath.Dir(preferred)) == filepath.Clean(d) {
				cands = append(cands, filepath.Clean(preferred))
				break
			}
		}
	}
	for _, d := range dirs {
		for _, n := range names {
			cands = append(cands, filepath.Join(d, n))
		}
	}
	for _, p := range cands {
		if info, err := os.Stat(p); err == nil && isFileExecForSystem(info, system) {
			return p
		}
	}
	return ""
}

type ManagedVenvOptions struct {
	OutDir, Family, Python, Version, ReleaseID, BuildID, SourceURL, ProxyOrigin, UVPath string
	Packages, WheelURLs                                                                 []string
	Upgrade                                                                             bool
	UVTimeout                                                                           time.Duration
	ProgressStream                                                                      io.Writer
	OnProgress                                                                          ProgressCallback
	Emitter                                                                             *ProgressEmitter
}

func managedVenvPython(venvDir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venvDir, "Scripts", "python.exe")
	}
	return filepath.Join(venvDir, "bin", "python3")
}

func ValidateManagedVenvTarget(unitDir, expectedFamily string) error {
	if expectedFamily == "" {
		return errors.New("family is required for managed_venv upgrade")
	}
	if !isRegularDir(unitDir) {
		return errors.New("managed_venv directory is missing or symlinked")
	}
	doc := readJSONMap(filepath.Join(unitDir, "installation.json"), false)
	if doc == nil {
		return errors.New("managed_venv installation.json not found or invalid")
	}
	if fam, _ := doc["family"].(string); strings.TrimSpace(fam) != expectedFamily {
		return errors.New("managed_venv family mismatch")
	}
	venvDir := filepath.Join(unitDir, "venv")
	unitReal, err := evidence.ResolvePathStrict(unitDir)
	if !isRegularDir(venvDir) || err != nil {
		return errors.New("managed_venv directory is missing or symlinked")
	}
	venvPy := managedVenvPython(venvDir)
	if parentReal, err := evidence.ResolvePathStrict(filepath.Dir(venvPy)); !fileio.IsRegularFile(venvPy) || err != nil || !fileio.IsWithinRoot(parentReal, unitReal) {
		return errors.New("managed_venv python is missing or outside engine directory")
	}
	return nil
}

func cleanVenvSpecs(raw []string) ([]string, error) {
	specs := make([]string, 0, len(raw))
	for _, item := range raw {
		t := strings.TrimSpace(item)
		if strings.ContainsAny(item, "\x00\r\n") || strings.HasPrefix(t, "-") {
			return nil, NewPrepError("invalid_input", 2, nil)
		}
		if t != "" {
			specs = append(specs, t)
		}
	}
	return specs, nil
}

func runUVCommand(ctx context.Context, uvBin string, args, env []string, timeout time.Duration) error {
	rc, _, stderr, err := runManagedCmd(ctx, append([]string{uvBin}, args...), "", env, timeout, nil, nil, false, false)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		cause := redaction.ExtractSubprocessError(stderr, 1, 0, 0)
		if errors.Is(err, context.DeadlineExceeded) {
			cause = "uv_timeout"
		}
		return NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": cause})
	}
	if rc != 0 {
		return NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": redaction.ExtractSubprocessError(stderr, rc, 0, 0)})
	}
	return nil
}

func PrepareManagedVenv(ctx context.Context, opts ManagedVenvOptions) (_ map[string]any, retErr error) {
	if err := proctree.ContextErr(ctx); err != nil {
		return nil, err
	}
	family := strings.TrimSpace(opts.Family)
	if _, ok := managedVenvFamilies[family]; !ok {
		return nil, NewPrepError("invalid_input", 2, map[string]any{"failure_cause": "unsupported_family"})
	}
	wheels, err := cleanVenvSpecs(opts.WheelURLs)
	if err != nil {
		return nil, err
	}
	pkgs, err := cleanVenvSpecs(opts.Packages)
	if err != nil {
		return nil, err
	}
	if len(wheels) == 0 && len(pkgs) == 0 {
		return nil, NewPrepError("invalid_input", 2, map[string]any{"failure_cause": "managed_venv_packages_required"})
	}
	pkgs = mergeManagedVenvCompanionPackages(opts.Family, wheels, pkgs)
	if opts.UVTimeout < 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	venvTimeout, installTimeout := defaultUVVenvTimeout, defaultUVInstallTimeout
	if opts.UVTimeout > 0 {
		venvTimeout, installTimeout = opts.UVTimeout, opts.UVTimeout
	}
	uvBin := firstNonEmpty(strings.TrimSpace(opts.UVPath), findUVExecutable(ctx, nil, NativePlatform().System, true, false))
	if uvBin == "" {
		return nil, NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": "uv_not_found"})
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
		if err := ValidateManagedVenvTarget(opts.OutDir, family); err != nil {
			return nil, NewPrepError("invalid_input", 2, map[string]any{"failure_cause": err.Error()})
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
			return nil, NewPrepError("unsafe_output_path", 2, nil)
		} else if errors.Is(lErr, os.ErrNotExist) {
			if err := os.MkdirAll(filepath.Dir(absTarget), 0o755); err != nil {
				return nil, diskErr(err)
			}
		}
		if target, err = validateNewPath(opts.OutDir, nil); err != nil {
			return nil, err
		}
		if err := os.Mkdir(target, 0o700); err != nil {
			return nil, mapOutputTreeErr(err)
		}
		if runtime.GOOS != "windows" {
			_ = os.Chmod(target, 0o700)
		}
		defer func() {
			if retErr != nil {
				_ = os.RemoveAll(target)
			}
		}()
	}
	venvDir := filepath.Join(target, "venv")
	if !opts.Upgrade {
		pyVer := firstNonEmpty(strings.TrimSpace(opts.Python), "3.12")
		if strings.ContainsAny(opts.Python, "\x00\r\n") || strings.HasPrefix(pyVer, "-") {
			return nil, NewPrepError("invalid_input", 2, nil)
		}
		if err := runUVCommand(ctx, uvBin, []string{"venv", "--python", pyVer, venvDir}, env, venvTimeout); err != nil {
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
	venvPy, pipArgs := managedVenvPython(venvDir), []string{"pip", "install"}
	if opts.Upgrade {
		pipArgs = append(pipArgs, "--upgrade")
	}
	if err := runUVCommand(ctx, uvBin, append(append(append(pipArgs, "--python", venvPy), installWheels...), pkgs...), env, installTimeout); err != nil {
		return nil, err
	}
	if len(findVenvDistInfos(venvDir, family)) == 0 {
		return nil, NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": "engine_package_missing:" + family})
	}
	emitter.Emit("registering_engine", 0, nil, nil, nil, nil, "", false)
	instPath := filepath.Join(target, "installation.json")
	if !(opts.Upgrade && fileio.IsRegularFile(instPath)) {
		execRes, err := engines.InitInstallation(ctx, engines.InitInstallationOptions{
			Family: family, Executable: venvPy, OutPath: instPath, WorkingDirectory: target, RuntimeRoots: []string{venvDir},
		})
		if err != nil || execRes.ExitCode != 0 {
			cause := "io_error"
			if err == nil && len(execRes.Limitations) > 0 && execRes.Limitations[0] != "" {
				cause = execRes.Limitations[0]
			}
			return nil, NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": cause})
		}
	}
	resolvedVer := firstNonEmpty(readVenvPackageVersion(venvDir, family), strings.TrimSpace(inferManagedVersion(family, opts.Version, "", pkgs, wheels, "")))
	if resolvedVer != "" {
		if doc := readJSONMap(instPath, false); doc != nil {
			doc["version"] = resolvedVer
			if raw, err := marshalIndentedJSON(doc); err == nil {
				_ = atomicWriteFile(instPath, raw)
			}
		}
	}
	rcptStr := func(val, key string) string {
		if t := strings.TrimSpace(val); t != "" {
			return t
		}
		s, _ := existingReceipt[key].(string)
		return strings.TrimSpace(s)
	}
	effSource := sanitizeReceiptSourceURL(opts.SourceURL)
	for _, w := range wheels {
		if effSource == "" && wheelMatchesManagedFamily(w, family) {
			effSource = sanitizeReceiptSourceURL(w)
		}
	}
	if effSource == "" && opts.Upgrade {
		effSource = sanitizeReceiptSourceURL(rcptStr("", "source_url"))
	}
	if effSource == "" && len(wheels) > 0 {
		effSource = sanitizeReceiptSourceURL(wheels[0])
	}
	installedAt := ""
	if opts.Upgrade {
		installedAt = rcptStr("", "installed_at")
	}
	receiptPath, err := writeManagedEngineReceipt(target, managedEngineReceiptOpts{
		family, ManagedVenvInstallMode, resolvedVer, rcptStr(opts.ReleaseID, "release_id"), rcptStr(opts.BuildID, "build_id"), effSource, installedAt,
	})
	if err != nil {
		return nil, err
	}
	if err := SyncDirectory(target); err != nil {
		return nil, diskErr(err)
	}
	return map[string]any{
		"out": target, "family": family, "installation_path": instPath, "managed_receipt": receiptPath,
		"install_mode": ManagedVenvInstallMode, "version": nilIfEmpty(resolvedVer), "status": "done",
	}, nil
}
