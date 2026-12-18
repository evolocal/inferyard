package provisioning

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	PolystrataMinPython         = [2]int{3, 10}
	PolystrataMaxPython         = [2]int{3, 13}
	PolystrataPreferredVersions = [][2]int{{3, 12}, {3, 11}, {3, 13}, {3, 10}}
	PolystrataUVPython          = "3.12"

	psPythonCandidateNames = []string{"python3.12", "python3.11", "python3.13", "python3.10", "python3", "python"}
	psPyVersionLineRE      = regexp.MustCompile(`^\s*(\d+)\.(\d+)\s*$`)
)

// PolystrataVenvCreator represents a resolved `uv` or Python 3.10-3.13 executable for creating `.venv`.
type PolystrataVenvCreator struct {
	Kind          string // "uv" or "python"
	Executable    string
	PythonVersion *[2]int
	Explicit      bool
}

// ToMap serializes the creator to the Python VenvCreator.to_dict() shape.
func (c *PolystrataVenvCreator) ToMap() map[string]any {
	if c == nil {
		return nil
	}
	var ver any
	if c.PythonVersion != nil {
		ver = []int{c.PythonVersion[0], c.PythonVersion[1]}
	}
	return map[string]any{"kind": c.Kind, "executable": c.Executable, "python_version": ver, "explicit": c.Explicit}
}

// BuildVenvCommand constructs the subprocess command to create PolyStrata's `.venv`.
func (c *PolystrataVenvCreator) BuildVenvCommand(venvDir string) []string {
	if c.Kind == "uv" {
		return []string{c.Executable, "venv", "--no-project", "--seed", "--python", PolystrataUVPython, venvDir}
	}
	return []string{c.Executable, "-m", "venv", venvDir}
}

// PolystrataPythonOptions configures ResolvePolystrataVenvCreator.
type PolystrataPythonOptions struct {
	System       string
	VenvPython   string
	Env          map[string]string
	VenvCheck    func(string) bool
	VersionProbe func(string) (*[2]int, bool)
}

// IsSupportedPolystrataPythonVersion returns true iff version is within Python 3.10..3.13 (rejecting 3.15+).
func IsSupportedPolystrataPythonVersion(ver *[2]int) bool {
	return ver != nil && ver[0] == PolystrataMinPython[0] && ver[1] >= PolystrataMinPython[1] && ver[1] <= PolystrataMaxPython[1]
}

func psRunProbe(ctx context.Context, timeout time.Duration, args ...string) (int, string, bool) {
	cCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cCtx, args[0], args[1:]...)
	psApplyNoWindow(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && cCtx.Err() == nil {
			return exitErr.ExitCode(), out.String(), true
		}
		return -1, "", false
	}
	return 0, out.String(), true
}

// ProbePythonInterpreter returns ((major, minor), concreteExecutable, ok).
func ProbePythonInterpreter(ctx context.Context, executable, system string) (*[2]int, string, bool) {
	system = firstNonEmpty(system, NativePlatform().System)
	rc, stdout, ok := psRunProbe(ctx, 10*time.Second, executable, "-c",
		"import sys; print(f'{sys.version_info[0]}.{sys.version_info[1]}\\n{sys.executable}')")
	if !ok || rc != 0 {
		return nil, "", false
	}
	var lines []string
	for _, ln := range strings.Split(stdout, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 {
		return nil, "", false
	}
	m := psPyVersionLineRE.FindStringSubmatch(lines[0])
	if len(m) != 3 {
		return nil, "", false
	}
	maj, _ := strconv.Atoi(m[1])
	minV, _ := strconv.Atoi(m[2])
	ver := [2]int{maj, minV}
	resolved, _ := filepath.Abs(executable)
	if len(lines) >= 2 {
		if info, err := os.Stat(lines[1]); err == nil && psFileExecutable(info, system) {
			if abs, aErr := filepath.Abs(lines[1]); aErr == nil {
				resolved = abs
			}
		}
	}
	return &ver, resolved, true
}

// ProbePythonVersion returns (major, minor) for an executable, or (nil, false).
func ProbePythonVersion(ctx context.Context, executable string) (*[2]int, bool) {
	ver, _, ok := ProbePythonInterpreter(ctx, executable, NativePlatform().System)
	return ver, ok
}

// CheckPythonVenv reports whether pythonExec supports `python -m venv` with `ensurepip`.
func CheckPythonVenv(ctx context.Context, pythonExec string) bool {
	rc, _, ok := psRunProbe(ctx, 10*time.Second, pythonExec, "-c", "import venv, ensurepip")
	return ok && rc == 0
}

func psFindUVExecutable(ctx context.Context, env map[string]string, system string, includeUserBins, verify bool) string {
	system = firstNonEmpty(system, NativePlatform().System)
	exe := "uv"
	if system == "Windows" {
		exe = "uv.exe"
	}
	srcEnv := psEnvMap(env)
	searchPath := psSearchPath(srcEnv, system)
	var cands []string
	if includeUserBins {
		if d, ok := psLookupEnv(srcEnv, "INFERYARD_UV_DIR", system); ok && strings.TrimSpace(d) != "" {
			cands = append(cands, filepath.Join(strings.TrimSpace(d), exe))
		}
		home := ""
		if env == nil {
			home, _ = os.UserHomeDir()
		} else {
			if system == "Windows" {
				home, _ = psLookupEnv(srcEnv, "USERPROFILE", system)
			}
			if home == "" {
				home, _ = psLookupEnv(srcEnv, "HOME", system)
			}
		}
		if home != "" {
			cands = append(cands, filepath.Join(home, ".local", "share", "inferyard", "bin", exe), filepath.Join(home, ".local", "bin", exe))
		}
	}
	if found := psLookPathIn("uv", searchPath, system); found != "" {
		cands = append(cands, found)
	}
	if tools, ok := psLookupEnv(srcEnv, "INFERYARD_TOOLS_DIR", system); ok && strings.TrimSpace(tools) != "" {
		if found := psLookPathIn("uv", strings.TrimSpace(tools), system); found != "" {
			cands = append(cands, found)
		}
		cands = append(cands, filepath.Join(strings.TrimSpace(tools), exe))
	}
	seen := map[string]bool{}
	for _, cand := range cands {
		p := cand
		if verify {
			if abs, err := filepath.Abs(cand); err == nil {
				p = abs
			}
		}
		key := p
		if system == "Windows" {
			key = strings.ToLower(p)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		if info, err := os.Stat(p); err != nil || !psFileExecutable(info, system) {
			continue
		}
		if verify {
			if rc, _, ok := psRunProbe(ctx, 10*time.Second, p, "--version"); !ok || rc != 0 {
				continue
			}
		}
		return p
	}
	return ""
}

func psInstallPythonFix(system string) string {
	switch system {
	case "Linux":
		return "sudo apt install python3.12 python3.12-venv"
	case "Darwin":
		return "brew install python@3.12"
	case "Windows":
		return "winget install --id Python.Python.3.12"
	default:
		return "uv venv --seed --python 3.12"
	}
}

func psVenvMissingFix(system string, ver *[2]int) string {
	if system == "Linux" {
		if ver != nil {
			return fmt.Sprintf("sudo apt install python%d.%d-venv", ver[0], ver[1])
		}
		return "sudo apt install python3-venv"
	}
	return psInstallPythonFix(system)
}

func psResolveExplicitPython(raw, searchPath, system string) string {
	text := strings.TrimSpace(raw)
	if text == "" || strings.ContainsAny(raw, "\x00\r\n") {
		return ""
	}
	if strings.ContainsAny(text, "/\\") || strings.HasPrefix(text, "~") || filepath.IsAbs(text) {
		exp, err := expandUserPath(text)
		if err != nil {
			return ""
		}
		if info, err := os.Stat(exp); err != nil || !psFileExecutable(info, system) {
			return ""
		}
		abs, _ := filepath.Abs(exp)
		return abs
	}
	return psLookPathIn(text, searchPath, system)
}

// ResolvePolystrataVenvCreator resolves explicit `--python`, `uv`, or Python 3.10-3.13 (never 3.15).
func ResolvePolystrataVenvCreator(ctx context.Context, opts PolystrataPythonOptions) (*PolystrataVenvCreator, []map[string]any) {
	system := firstNonEmpty(opts.System, NativePlatform().System)
	searchPath := psSearchPath(opts.Env, system)
	checkVenv := opts.VenvCheck
	if checkVenv == nil {
		checkVenv = func(p string) bool { return CheckPythonVenv(ctx, p) }
	}
	probe := func(exe string) (*[2]int, string) {
		abs, _ := filepath.Abs(exe)
		if opts.VersionProbe != nil {
			v, _ := opts.VersionProbe(exe)
			return v, abs
		}
		if v, c, ok := ProbePythonInterpreter(ctx, exe, system); ok {
			return v, c
		}
		return nil, abs
	}
	blocked := func(code, msg, fix string) (*PolystrataVenvCreator, []map[string]any) {
		return nil, []map[string]any{psMakeBlocker(code, msg, fix, nil)}
	}
	if opts.VenvPython != "" {
		resolved := psResolveExplicitPython(opts.VenvPython, searchPath, system)
		if resolved == "" {
			return blocked("polystrata_python_unsupported",
				fmt.Sprintf("Explicit --python '%s' was not found or is not executable; PolyStrata requires Python 3.10-3.13.", opts.VenvPython),
				psInstallPythonFix(system))
		}
		ver, concrete := probe(resolved)
		if !IsSupportedPolystrataPythonVersion(ver) {
			label := "unknown"
			if ver != nil {
				label = fmt.Sprintf("%d.%d", ver[0], ver[1])
			}
			return blocked("polystrata_python_unsupported",
				fmt.Sprintf("Explicit --python '%s' is Python %s; PolyStrata requires Python 3.10-3.13.", resolved, label),
				psInstallPythonFix(system))
		}
		if !checkVenv(concrete) {
			return blocked("polystrata_python_venv_missing",
				fmt.Sprintf("Python %d.%d at '%s' lacks venv/ensurepip support.", ver[0], ver[1], concrete),
				psVenvMissingFix(system, ver))
		}
		return &PolystrataVenvCreator{Kind: "python", Executable: concrete, PythonVersion: ver, Explicit: true}, nil
	}
	effEnv := make(map[string]string, len(psEnvMap(opts.Env))+2)
	for k, v := range psEnvMap(opts.Env) {
		effEnv[k] = v
	}
	if opts.Env == nil {
		if _, hasHome := psLookupEnv(effEnv, "HOME", system); !hasHome {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				effEnv["HOME"] = home
			}
		}
	}
	effEnv["PATH"] = searchPath
	if uv := psFindUVExecutable(ctx, effEnv, system, true, true); uv != "" {
		v := [2]int{3, 12}
		return &PolystrataVenvCreator{Kind: "uv", Executable: uv, PythonVersion: &v}, nil
	}
	var rawCands []string
	for _, name := range psPythonCandidateNames {
		if found := psLookPathIn(name, searchPath, system); found != "" {
			rawCands = append(rawCands, found)
		}
	}
	if system == "Windows" {
		if py := psLookPathIn("py", searchPath, system); py != "" {
			for _, pv := range PolystrataPreferredVersions {
				if rc, out, ok := psRunProbe(ctx, 5*time.Second, py, fmt.Sprintf("-%d.%d", pv[0], pv[1]), "-c", "import sys; print(sys.executable)"); ok && rc == 0 {
					if exe := strings.TrimSpace(out); exe != "" {
						rawCands = append(rawCands, exe)
					}
				}
			}
		}
	}
	type candidate struct {
		rank, order int
		exe         string
		ver         [2]int
	}
	var compat []candidate
	var incomp []string
	seenPath, seenIncomp := map[string]bool{}, map[string]bool{}
	normKey := func(p string) string {
		if system == "Windows" {
			return strings.ToLower(p)
		}
		return p
	}
	for idx, cand := range rawCands {
		abs, _ := filepath.Abs(cand)
		if seenPath[normKey(abs)] {
			continue
		}
		seenPath[normKey(abs)] = true
		ver, concrete := probe(abs)
		if IsSupportedPolystrataPythonVersion(ver) {
			rank := len(PolystrataPreferredVersions)
			for i, pv := range PolystrataPreferredVersions {
				if pv == *ver {
					rank = i
					break
				}
			}
			compat = append(compat, candidate{rank: rank, order: idx, exe: concrete, ver: *ver})
		} else if ver != nil {
			if txt := fmt.Sprintf("%d.%d", ver[0], ver[1]); !seenIncomp[txt] {
				seenIncomp[txt] = true
				incomp = append(incomp, txt)
			}
		}
	}
	sort.Slice(compat, func(i, j int) bool {
		if compat[i].rank != compat[j].rank {
			return compat[i].rank < compat[j].rank
		}
		return compat[i].order < compat[j].order
	})
	var deduped []candidate
	seenConc := map[string]bool{}
	for _, c := range compat {
		if !seenConc[normKey(c.exe)] {
			seenConc[normKey(c.exe)] = true
			deduped = append(deduped, c)
		}
	}
	for _, c := range deduped {
		if checkVenv(c.exe) {
			v := c.ver
			return &PolystrataVenvCreator{Kind: "python", Executable: c.exe, PythonVersion: &v}, nil
		}
	}
	if len(deduped) > 0 {
		v := deduped[0].ver
		return blocked("polystrata_python_venv_missing",
			"Python venv support (with ensurepip) is required for PolyStrata.",
			psVenvMissingFix(system, &v))
	}
	detail := ""
	if len(incomp) > 0 {
		detail = fmt.Sprintf(" (found unsupported Python %s)", strings.Join(incomp, ", "))
	}
	return blocked("polystrata_python_unsupported",
		fmt.Sprintf("No compatible Python 3.10-3.13 or uv was found%s; PolyStrata does not use Python 3.15.", detail),
		psInstallPythonFix(system))
}
