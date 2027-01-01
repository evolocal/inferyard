package dimahome

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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

func (h *Handle) CloseWithOptions(binPath string, env []string, opts CloseOptions) error {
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

	var stopErr error
	if strings.TrimSpace(binPath) != "" {
		stopCtx, cancel := context.WithTimeout(context.Background(), gracefulTimeout)
		stopCmd := exec.CommandContext(stopCtx, binPath, "--home", h.Dir, "daemon", "stop")
		if len(env) > 0 {
			stopCmd.Env = env
		}
		stopErr = stopCmd.Run()
		cancel()
	}

	targets := h.matchTargets()
	remaining, scanErr := findProcessesForTargets(targets)
	if scanErr == nil && len(remaining) > 0 {
		for _, proc := range remaining {
			_ = signalTerminate(proc.PID)
		}
		remaining, scanErr = waitProcessesGone(targets, termGrace)
	}
	if scanErr == nil && len(remaining) > 0 {
		for _, proc := range remaining {
			_ = signalKill(proc.PID)
		}
		remaining, scanErr = waitProcessesGone(targets, killGrace)
	}
	if scanErr != nil {
		return fmt.Errorf("scan surviving dima processes for %s (stop_err=%v): %w", h.Dir, stopErr, scanErr)
	}
	if len(remaining) > 0 {
		pids := make([]int, 0, len(remaining))
		for _, proc := range remaining {
			pids = append(pids, proc.PID)
		}
		return fmt.Errorf("dima processes still alive for %s after reaping (stop_err=%v): pids=%v", h.Dir, stopErr, pids)
	}
	if err := os.RemoveAll(h.Dir); err != nil {
		return fmt.Errorf("remove isolated dima home %s: %w", h.Dir, err)
	}
	return nil
}

func waitProcessesGone(targets []string, timeout time.Duration) ([]procEntry, error) {
	deadline := time.Now().Add(timeout)
	for {
		remaining, err := findProcessesForTargets(targets)
		if err != nil || len(remaining) == 0 {
			return remaining, err
		}
		if time.Now().After(deadline) {
			return remaining, nil
		}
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
		for _, target := range targets {
			if commandMatchesTarget(proc.Command, target) {
				matched = append(matched, proc)
				break
			}
		}
	}
	return matched
}

func commandMatchesTarget(cmd, target string) bool {
	if cmd == "" || target == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(cmd[start:], target)
		if idx < 0 {
			return false
		}
		absStart := start + idx
		absEnd := absStart + len(target)
		leftOK := absStart == 0 || isPathBoundaryLeft(cmd[absStart-1])
		rightOK := absEnd == len(cmd) || isPathBoundaryRight(cmd[absEnd])
		if leftOK && rightOK {
			return true
		}
		start = absStart + 1
	}
}

func isPathBoundaryLeft(b byte) bool {
	return b == ' ' || b == '\t' || b == '=' || b == ':' || b == '"' || b == '\''
}

func isPathBoundaryRight(b byte) bool {
	return b == ' ' || b == '\t' || b == '/' || b == '\\' || b == ':' || b == '"' || b == '\''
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
		homePath, isDaemon := extractDimaDaemonHome(proc.Command)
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

func extractDimaDaemonHome(cmd string) (string, bool) {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return "", false
	}
	isDaemon := false
	for _, tok := range fields {
		base := filepath.Base(strings.Trim(tok, `"'`))
		lower := strings.ToLower(base)
		if lower == "dimcode-server" || lower == "dimcode-server.exe" || lower == "dim-sharing" || lower == "dim-sharing.exe" {
			isDaemon = true
			break
		}
	}
	if !isDaemon {
		return "", false
	}
	var productHome, rustHome, sockParent string
	for i := 0; i < len(fields); i++ {
		tok := fields[i]
		switch {
		case tok == "--product-home" && i+1 < len(fields):
			productHome = strings.Trim(fields[i+1], `"'`)
			i++
		case strings.HasPrefix(tok, "--product-home="):
			productHome = strings.Trim(strings.TrimPrefix(tok, "--product-home="), `"'`)
		case tok == "--home" && i+1 < len(fields):
			rustHome = strings.Trim(fields[i+1], `"'`)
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
	if sockParent != "" {
		return sockParent, true
	}
	return "", true
}

func ResolveUpdateLockPath(binPath string) (string, bool) {
	if strings.TrimSpace(binPath) == "" {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(binPath)
	if err != nil {
		resolved = binPath
	}
	dir := filepath.Dir(filepath.Clean(resolved))
	var visited []string
	for depth := 0; depth < 10; depth++ {
		if slices.Contains(visited, dir) {
			break
		}
		visited = append(visited, dir)
		candidate := filepath.Join(dir, ".dimcode-update.lock")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", false
}
