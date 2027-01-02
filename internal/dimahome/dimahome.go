package dimahome

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const EnvKey = "DIMCODE_HOME"

type CloseOptions struct {
	GracefulTimeout time.Duration
	TermGrace       time.Duration
	KillGrace       time.Duration
}

type Handle struct {
	Dir          string
	canonicalDir string
}

type OrphanProcess struct {
	PID      int
	PPID     int
	Reason   string
	HomePath string
	Command  string
}

type procEntry struct {
	PID     int
	PPID    int
	Command string
	Argv    []string
}

func Open(prefix string) (*Handle, error) {
	dir, err := createShortTempDir(prefix)
	if err != nil {
		return nil, err
	}
	cleanDir := filepath.Clean(dir)
	canon, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		canon = cleanDir
	}
	return &Handle{
		Dir:          cleanDir,
		canonicalDir: filepath.Clean(canon),
	}, nil
}

func createShortTempDir(prefix string) (string, error) {
	if runtime.GOOS != "windows" {
		if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
			return os.MkdirTemp("/tmp", prefix)
		}
	}
	return os.MkdirTemp("", prefix)
}

func (h *Handle) EnvValue() string {
	if h == nil {
		return ""
	}
	return h.Dir
}

func (h *Handle) matchTargets() []string {
	if h == nil || strings.TrimSpace(h.Dir) == "" {
		return nil
	}
	targets := []string{filepath.Clean(h.Dir)}
	if h.canonicalDir != "" && h.canonicalDir != targets[0] {
		targets = append(targets, h.canonicalDir)
	}
	return targets
}

func (h *Handle) Close(binPath string, env []string) error {
	return h.CloseWithOptions(binPath, env, CloseOptions{})
}

type closeDeps struct {
	runStop       func(ctx context.Context, binPath, homeDir string, env []string) error
	findProcesses func(targets []string) ([]procEntry, error)
	signalTerm    func(pid int) error
	signalKill    func(pid int) error
	isPIDAlive    func(pid int) bool
}

func defaultCloseDeps() closeDeps {
	return closeDeps{
		runStop: func(ctx context.Context, binPath, homeDir string, env []string) error {
			stopCmd := exec.CommandContext(ctx, binPath, "--home", homeDir, "daemon", "stop")
			if len(env) > 0 {
				stopCmd.Env = env
			}
			return stopCmd.Run()
		},
		findProcesses: findProcessesForTargets,
		signalTerm:    signalTerminate,
		signalKill:    signalKill,
		isPIDAlive:    isPIDAlive,
	}
}

func (h *Handle) CloseWithOptions(binPath string, env []string, opts CloseOptions) error {
	return h.closeWithDeps(binPath, env, opts, defaultCloseDeps())
}

func (h *Handle) closeWithDeps(binPath string, env []string, opts CloseOptions, deps closeDeps) error {
	if h == nil || strings.TrimSpace(h.Dir) == "" {
		return nil
	}
	gracefulTimeout := opts.GracefulTimeout
	if gracefulTimeout <= 0 {
		gracefulTimeout = 10 * time.Second
	}
	termGrace := opts.TermGrace
	if termGrace <= 0 {
		termGrace = 2 * time.Second
	}
	killGrace := opts.KillGrace
	if killGrace <= 0 {
		killGrace = 2 * time.Second
	}

	targets := h.matchTargets()
	var preStopPIDs []int
	var stopErr error
	if strings.TrimSpace(binPath) != "" {
		if preStop, err := deps.findProcesses(targets); err == nil && len(preStop) > 0 {
			preStopPIDs = appendUniquePIDs(preStopPIDs, preStop)
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), gracefulTimeout)
		stopErr = deps.runStop(stopCtx, binPath, h.Dir, env)
		cancel()
	}

	remaining, scanErr := deps.findProcesses(targets)
	var trackedPIDs []int
	if scanErr == nil && len(remaining) > 0 {
		trackedPIDs = appendUniquePIDs(trackedPIDs, remaining)
		for _, proc := range remaining {
			_ = deps.signalTerm(proc.PID)
		}
		remaining, trackedPIDs, scanErr = waitProcessesGoneWithDeps(targets, trackedPIDs, termGrace, deps)
	}
	if scanErr == nil && (len(remaining) > 0 || len(trackedPIDs) > 0) {
		trackedPIDs = appendUniquePIDs(trackedPIDs, remaining)
		for _, pid := range trackedPIDs {
			_ = deps.signalKill(pid)
		}
		remaining, trackedPIDs, scanErr = waitProcessesGoneWithDeps(targets, trackedPIDs, killGrace, deps)
	}
	if scanErr == nil && len(remaining) == 0 && len(trackedPIDs) == 0 && len(preStopPIDs) > 0 {
		var waitOnlyRemaining []procEntry
		waitOnlyRemaining, _, scanErr = waitProcessesGoneWithDeps(targets, preStopPIDs, termGrace, deps)
		remaining = waitOnlyRemaining
	}
	if scanErr != nil {
		return fmt.Errorf("scan surviving dima processes for %s (stop_err=%v): %w", h.Dir, stopErr, scanErr)
	}
	survivingPIDs := appendUniquePIDs(trackedPIDs, remaining)
	if len(survivingPIDs) > 0 {
		return fmt.Errorf("dima processes still alive for %s after reaping (stop_err=%v): pids=%v", h.Dir, stopErr, survivingPIDs)
	}
	if err := os.RemoveAll(h.Dir); err != nil {
		return fmt.Errorf("remove isolated dima home %s: %w", h.Dir, err)
	}
	return nil
}

func appendUniquePIDs(existing []int, procs []procEntry) []int {
	seen := make(map[int]bool, len(existing)+len(procs))
	out := make([]int, 0, len(existing)+len(procs))
	for _, pid := range existing {
		if pid > 0 && !seen[pid] {
			seen[pid] = true
			out = append(out, pid)
		}
	}
	for _, proc := range procs {
		if proc.PID > 0 && !seen[proc.PID] {
			seen[proc.PID] = true
			out = append(out, proc.PID)
		}
	}
	return out
}

func waitProcessesGoneWithDeps(targets []string, trackedPIDs []int, timeout time.Duration, deps closeDeps) ([]procEntry, []int, error) {
	deadline := time.Now().Add(timeout)
	for {
		remaining, err := deps.findProcesses(targets)
		if err != nil {
			return remaining, trackedPIDs, err
		}
		var stillAlive []int
		for _, pid := range trackedPIDs {
			if deps.isPIDAlive(pid) {
				stillAlive = append(stillAlive, pid)
			}
		}
		if len(remaining) == 0 && len(stillAlive) == 0 {
			return nil, nil, nil
		}
		if time.Now().After(deadline) {
			return remaining, stillAlive, nil
		}
		trackedPIDs = appendUniquePIDs(stillAlive, remaining)
		time.Sleep(25 * time.Millisecond)
	}
}

func findProcessesForTargets(targets []string) ([]procEntry, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	procs, err := listProcesses()
	if err != nil {
		return nil, err
	}
	return filterProcessesForTargets(procs, os.Getpid(), targets), nil
}

func filterProcessesForTargets(procs []procEntry, selfPID int, targets []string) []procEntry {
	var matched []procEntry
	for _, proc := range procs {
		if proc.PID <= 0 || proc.PID == selfPID {
			continue
		}
		homePath, isDaemon := extractDimaDaemonHome(proc)
		if !isDaemon || homePath == "" {
			continue
		}
		for _, target := range targets {
			if homePathMatchesTarget(homePath, target) {
				matched = append(matched, proc)
				break
			}
		}
	}
	return matched
}

func homePathMatchesTarget(homePath, target string) bool {
	if homePath == "" || target == "" {
		return false
	}
	cleanHome := normalizePathForMatch(homePath)
	cleanTarget := normalizePathForMatch(target)
	if cleanHome == cleanTarget {
		return true
	}
	return strings.HasPrefix(cleanHome, cleanTarget+"/")
}

func normalizePathForMatch(raw string) string {
	cleaned := filepath.Clean(strings.Trim(raw, `"'`))
	return strings.ReplaceAll(cleaned, `\`, "/")
}

func FindDeletedHomeOrphans() ([]OrphanProcess, error) {
	procs, err := listProcesses()
	if err != nil {
		return nil, err
	}
	return classifyDeletedHomeOrphans(procs, os.Getpid(), os.Stat), nil
}

func classifyDeletedHomeOrphans(procs []procEntry, selfPID int, statFn func(string) (os.FileInfo, error)) []OrphanProcess {
	var orphans []OrphanProcess
	for _, proc := range procs {
		if proc.PID <= 0 || proc.PID == selfPID {
			continue
		}
		homePath, isDaemon := extractDimaDaemonHome(proc)
		if !isDaemon || homePath == "" {
			continue
		}
		if _, err := statFn(homePath); os.IsNotExist(err) {
			orphans = append(orphans, OrphanProcess{
				PID:      proc.PID,
				PPID:     proc.PPID,
				Reason:   "deleted-home",
				HomePath: homePath,
				Command:  proc.Command,
			})
		}
	}
	return orphans
}

func isDimaDaemonToken(tok string) bool {
	trimmed := strings.Trim(tok, `"'`)
	if trimmed == "" {
		return false
	}
	slashIdx := strings.LastIndexAny(trimmed, `/\`)
	base := trimmed
	if slashIdx >= 0 {
		base = trimmed[slashIdx+1:]
	}
	switch strings.ToLower(base) {
	case "dimcode-server", "dimcode-server.exe", "dim-sharing", "dim-sharing.exe":
		return true
	default:
		return false
	}
}

func extractDimaDaemonHome(proc procEntry) (string, bool) {
	var homePath string
	var isDaemon bool
	if len(proc.Argv) > 0 {
		homePath, isDaemon = extractDimaDaemonHomeFromArgv(proc.Argv)
	} else {
		homePath, isDaemon = extractDimaDaemonHomeFromCommand(proc.Command)
	}
	homePath = strings.TrimSpace(homePath)
	if homePath != "" {
		homePath = filepath.FromSlash(homePath)
	}
	return homePath, isDaemon
}

func extractDimaDaemonHomeFromArgv(argv []string) (string, bool) {
	isDaemon := false
	for _, tok := range argv {
		if isDimaDaemonToken(tok) {
			isDaemon = true
			break
		}
	}
	if !isDaemon {
		return "", false
	}
	var productHome, rustHome, sockParent string
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		switch {
		case tok == "--product-home" && i+1 < len(argv):
			productHome = strings.Trim(argv[i+1], `"'`)
			i++
		case strings.HasPrefix(tok, "--product-home="):
			productHome = strings.Trim(strings.TrimPrefix(tok, "--product-home="), `"'`)
		case tok == "--home" && i+1 < len(argv):
			rustHome = strings.Trim(argv[i+1], `"'`)
			i++
		case strings.HasPrefix(tok, "--home="):
			rustHome = strings.Trim(strings.TrimPrefix(tok, "--home="), `"'`)
		default:
			trimmed := strings.Trim(tok, `"'`)
			if strings.HasSuffix(trimmed, "/daemon.sock") || strings.HasSuffix(trimmed, `\daemon.sock`) {
				sockParent = filepath.Dir(trimmed)
			}
		}
	}
	if productHome != "" {
		return productHome, true
	}
	if rustHome != "" {
		return rustHome, true
	}
	return sockParent, true
}

func extractDimaDaemonHomeFromCommand(cmd string) (string, bool) {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return "", false
	}
	isDaemon := false
	for _, tok := range fields {
		if isDimaDaemonToken(tok) {
			isDaemon = true
			break
		}
	}
	if !isDaemon {
		return "", false
	}
	if val := extractDelimitedFlagValue(cmd, "--product-home"); val != "" {
		return val, true
	}
	if val := extractDelimitedFlagValue(cmd, "--home"); val != "" {
		return val, true
	}
	if sockPath := extractServeSocketPath(cmd); sockPath != "" {
		return filepath.Dir(sockPath), true
	}
	return "", true
}

func extractDelimitedFlagValue(cmd, flag string) string {
	for _, sep := range []string{" ", "="} {
		needle := " " + flag + sep
		idx := strings.Index(cmd, needle)
		if idx < 0 {
			if strings.HasPrefix(cmd, flag+sep) {
				idx = -1
			} else {
				continue
			}
		}
		rest := strings.TrimLeft(cmd[idx+len(needle):], " \t")
		if rest == "" {
			continue
		}
		end := len(rest)
		if nextFlag := strings.Index(rest, " --"); nextFlag >= 0 && nextFlag < end {
			end = nextFlag
		}
		if flag == "--home" {
			if serveIdx := strings.Index(rest, " serve "); serveIdx >= 0 && serveIdx < end {
				end = serveIdx
			}
		}
		return strings.Trim(strings.TrimSpace(rest[:end]), `"'`)
	}
	return ""
}

func extractServeSocketPath(cmd string) string {
	idx := strings.Index(cmd, " serve ")
	if idx < 0 {
		return ""
	}
	rest := strings.TrimLeft(cmd[idx+len(" serve "):], " \t")
	if nextFlag := strings.Index(rest, " --"); nextFlag >= 0 {
		rest = rest[:nextFlag]
	}
	trimmed := strings.Trim(strings.TrimSpace(rest), `"'`)
	if strings.HasSuffix(trimmed, "/daemon.sock") || strings.HasSuffix(trimmed, `\daemon.sock`) {
		return trimmed
	}
	return ""
}
