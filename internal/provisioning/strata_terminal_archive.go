package provisioning

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/enginekit/fsutil"
	"inferyard/internal/enginekit/logutil"
	"inferyard/internal/enginekit/proc"
	"inferyard/internal/evidence"
)

const (
	StrataPinnedRelease            = "v0.2.26"
	StrataPinnedFeed               = "https://github.com/Niko1221/Strata/releases/download/v0.2.26"
	StrataRuntimeReceiptDefinition = "strata-runtime.v1"
	StrataMinDiskHeadroom    int64 = 2 * 1024 * 1024 * 1024

	strataSignCheckTimeout = 120 * time.Second
	strataEnsureShapePy    = "import sys\nfrom strata_control import shape_engine\nexe = shape_engine.ensure(sys.argv[1], sys.argv[2], components=sys.argv[3], emit=lambda message: None)\nprint(exe or '')\n"
)

func strataReadReceipt(outPath string) map[string]any {
	p := filepath.Join(outPath, RuntimeReceiptName)
	if !fsutil.IsRegularNonSymlink(p) {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil
	}
	if m, ok := val.(map[string]any); ok && m["definition"] == StrataRuntimeReceiptDefinition {
		return m
	}
	return nil
}

func strataErr(stage, reason, outputText string) *PreparationError {
	details := FailureDetails(stage, reason)
	if clean := logutil.SanitizeLine(strings.TrimSpace(outputText)); clean != "" {
		if len(clean) > 300 {
			clean = clean[len(clean)-300:]
		}
		details["detail"] = clean
	}
	return NewPrepError(reason, 2, details)
}

func strataCheckFeed(ctx context.Context, terminalPath, feedURL string, timeout time.Duration, proxyOrigin string, runner func(context.Context, []string) (int, string, error)) error {
	names := []string{"strata"}
	if fsutil.IsWindowsRuntime() {
		names = []string{"strata.cmd", "strata.exe", "strata"}
	}
	binary := ""
	for _, n := range names {
		if cand := filepath.Join(terminalPath, "bin", n); fsutil.IsRegularFile(cand) {
			binary = cand
			break
		}
	}
	if binary == "" {
		return strataErr("verifying", "strata_terminal_invalid", "")
	}
	cmdArgs := []string{binary, "update", "--check", "--no-engine", "--feed", feedURL}
	var rc int
	var outText string
	if runner != nil {
		var err error
		if rc, outText, err = runner(ctx, cmdArgs); err != nil {
			return strataErr("verifying", "strata_feed_check_failed", "")
		}
	} else {
		if err := proc.ContextErr(ctx); err != nil {
			return err
		}
		cCtx, cancel := context.WithTimeout(ctx, min(timeout, strataSignCheckTimeout))
		defer cancel()
		cmd := exec.CommandContext(cCtx, cmdArgs[0], cmdArgs[1:]...)
		proc.ConfigureGroup(cmd)
		cmd.Cancel = func() error {
			proc.TerminateGroup(cmd, 0)
			return nil
		}
		cmd.WaitDelay = 200 * time.Millisecond
		env, err := ApplySubprocessProxyEnv(os.Environ(), proxyOrigin, feedURL)
		if err != nil {
			return err
		}
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if runErr := cmd.Run(); runErr != nil {
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) && cCtx.Err() == nil {
				rc = exitErr.ExitCode()
			} else {
				return strataErr("verifying", "strata_feed_check_failed", "")
			}
		}
		outText = firstNonEmpty(stderr.String(), stdout.String())
	}
	if rc != 0 {
		return strataErr("verifying", "strata_feed_signature_invalid", outText)
	}
	return nil
}

func strataInstallShapeEngine(ctx context.Context, outPath, terminalPath, pyExec, feedURL string, timeout time.Duration, proxyOrigin string) (string, error) {
	if err := proc.ContextErr(ctx); err != nil {
		return "", err
	}
	components := filepath.Join(outPath, "components")
	if err := os.MkdirAll(components, 0o755); err != nil {
		return "", diskErr(err)
	}
	cCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cCtx, pyExec, "-c", strataEnsureShapePy, "q4_lite", feedURL, components)
	cmd.Dir = terminalPath
	proc.ConfigureGroup(cmd)
	cmd.Cancel = func() error {
		proc.TerminateGroup(cmd, 0)
		return nil
	}
	cmd.WaitDelay = 200 * time.Millisecond
	env, err := ApplySubprocessProxyEnv(os.Environ(), proxyOrigin, feedURL)
	if err != nil {
		return "", err
	}
	cmd.Env = append(env, "STRATA_COMPONENTS_DIR="+components, "PYTHONPATH="+terminalPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if runErr := cmd.Run(); runErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return "", ctx.Err()
		}
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) || cCtx.Err() != nil {
			return "", strataErr("setup_engine", "strata_engine_install_failed", "")
		}
		return "", strataErr("setup_engine", "strata_engine_install_failed", firstNonEmpty(stdout.String(), stderr.String()))
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	exe := strings.TrimSpace(lines[len(lines)-1])
	if exe == "" {
		return "", strataErr("setup_engine", "strata_engine_install_failed", firstNonEmpty(stdout.String(), stderr.String()))
	}
	resolved, err := evidence.ResolvePathStrict(exe)
	if err != nil {
		return "", strataErr("setup_engine", "strata_engine_install_failed", exe)
	}
	return filepath.Dir(resolved), nil
}

func strataLinkCurrent(outPath, termVer, system string) {
	if fsutil.IsWindowsRuntime() || system == "Windows" {
		return
	}
	link := filepath.Join(outPath, "terminal", "current")
	staged := filepath.Join(outPath, "terminal", ".current-"+strconv.Itoa(os.Getpid()))
	_ = os.Remove(staged)
	if os.Symlink(termVer, staged) == nil && os.Rename(staged, link) != nil {
		_ = os.Remove(staged)
	}
}

func strataWriteReceipt(path string, receipt map[string]any, overwrite bool) error {
	if fsutil.ExistsLstat(path) && (fsutil.IsLinkedPath(path) || !overwrite) {
		return NewPrepError("output_exists", 2, nil)
	}
	raw, err := managedMarshalIndentedJSON(receipt)
	if err != nil {
		return NewPrepError("io_error", 4, FailureDetails("disk_write", "io_error"))
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return NewPrepError("io_error", 4, FailureDetails("disk_write", "io_error"))
	}
	_ = os.Chmod(path, 0o600)
	return nil
}

// strataRuntimeRoots computes the runtime closure roots exclusively for
// official Strata Terminal installations (excluding PolyStrata build paths).
func strataRuntimeRoots(root, exePath, system string) []string {
	dirs := []string{
		filepath.Join(root, "serve"),
		filepath.Join(root, "terminal", "serve"),
		filepath.Join(root, "terminal", "tools"),
		filepath.Join(root, "terminal", "strata_control"),
		filepath.Join(root, "terminal", "strata_cli"),
	}
	if exePath != "" {
		venvCand := filepath.Dir(filepath.Dir(exePath))
		if fsutil.IsRegularFile(filepath.Join(venvCand, "pyvenv.cfg")) {
			dirs = append(dirs, venvCand)
		}
	}
	if term := config.VersionedTerminal(root); term != "" {
		for _, n := range []string{"serve", "tools", "strata_control", "strata_cli", "python"} {
			dirs = append(dirs, filepath.Join(term, n))
		}
	}
	dirs = append(dirs, config.Q4LiteEngineDirs(root, system)...)
	seen, out := map[string]bool{}, []string{}
	for _, d := range dirs {
		if !fsutil.IsDir(d) || fsutil.IsLinkedPath(d) || fsutil.IsLinkedPath(filepath.Dir(d)) {
			continue
		}
		if res, err := evidence.ResolvePathStrict(d); err == nil && !seen[res] {
			seen[res] = true
			out = append(out, res)
		}
	}
	if len(out) == 0 {
		if res, err := evidence.ResolvePathStrict(root); err == nil {
			out = append(out, res)
		}
	}
	sort.Strings(out)
	return out
}

func buildStrataInstallation(executable, workingDir, dataDir, system string) (map[string]any, error) {
	cwdRes, err := evidence.ResolvePathStrict(workingDir)
	if err != nil || !fsutil.IsDir(cwdRes) {
		return nil, &evidence.PreflightError{Code: "local_engine_cwd_invalid"}
	}
	roots := strataRuntimeRoots(cwdRes, executable, system)
	return managedBuildInstallationDecl("strata", executable, workingDir, dataDir, roots)
}
