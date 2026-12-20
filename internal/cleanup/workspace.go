package cleanup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/hostlock"
	"inferyard/internal/store"
)

const (
	hostLockDirEnv         = "INFERYARD_HOST_LOCK_DIR"
	exclusivitySidecarName = "benchmark-exclusivity.json"
)

var (
	workspaceIntermediateDirs = []string{"candidates", "bound", "context-speed-operations"}
	workspaceAllExtraDirs     = []string{"results", "reports", "sweeps"}
)

func defaultWorkspacePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", &BlockedError{
			Code:    "workspace_uninitialized",
			Message: "unable to resolve default workspace directory (~/.inferyard/workspace)",
		}
	}
	return filepath.Join(home, ".inferyard", "workspace"), nil
}

func resolveHostLockPaths(explicit string) (string, string, error) {
	if strings.TrimSpace(explicit) != "" {
		return explicit, filepath.Join(filepath.Dir(explicit), hostlock.StateFileName), nil
	}
	if dir := strings.TrimSpace(os.Getenv(hostLockDirEnv)); dir != "" {
		return filepath.Join(dir, hostlock.LockFileName), filepath.Join(dir, hostlock.StateFileName), nil
	}
	lockPath, err := hostlock.ResolveDefaultLockPath()
	if err != nil {
		return "", "", err
	}
	statePath, err := hostlock.ResolveDefaultStatePath()
	if err != nil {
		return "", "", err
	}
	return lockPath, statePath, nil
}

func resolveHostLockPath(explicit string) (string, error) {
	lockPath, _, err := resolveHostLockPaths(explicit)
	return lockPath, err
}

func checkWorkspaceAdmission(lockPath, statePath string) error {
	adm := hostlock.CheckAdmission(lockPath, statePath)
	if adm.Allowed {
		return nil
	}
	if adm.Dirty {
		return &BlockedError{
			Code:    "host_state_dirty",
			Message: "host state is dirty; recover before cleaning workspace",
		}
	}
	return &BlockedError{
		Code:    "run_active",
		Message: adm.Reason,
	}
}

// CheckHostLockIdle checks whether the host benchmark lock is idle. It returns a
// *BlockedError with Code "run_active" if held or if hostlock reports an unsafe lock,
// or an error if the lock path cannot be resolved or probed.
func CheckHostLockIdle(explicitLockPath string) error {
	lockPath, err := resolveHostLockPath(explicitLockPath)
	if err != nil {
		return err
	}
	held, err := hostlock.ProbeLock(lockPath)
	if err != nil {
		var hlErr *hostlock.Error
		if errors.As(err, &hlErr) {
			return &BlockedError{
				Code:    "run_active",
				Message: hlErr.Error(),
			}
		}
		return err
	}
	if held {
		return &BlockedError{
			Code:    "run_active",
			Message: "an active benchmark run currently holds the host lock",
		}
	}
	return nil
}

func isInitializedWorkspace(wsDir string) bool {
	prepPath := filepath.Join(wsDir, "preparation.json")
	if !isRegularNoSymlink(prepPath) {
		return false
	}
	raw, err := os.ReadFile(prepPath)
	if err != nil {
		return false
	}
	var doc struct {
		Kind string `json:"kind"`
	}
	return json.Unmarshal(raw, &doc) == nil && doc.Kind == "community_init.v1"
}

func isEngineLogFilename(name string) bool {
	return strings.HasPrefix(name, "engine-") && strings.HasSuffix(name, ".log") && len(name) > len("engine-.log")
}

func cleanWorkspace(opts Options) (Result, error) {
	wsPath := opts.Workspace
	if wsPath == "" {
		var err error
		wsPath, err = defaultWorkspacePath()
		if err != nil {
			return Result{}, err
		}
	}
	lockPath, statePath, err := resolveHostLockPaths(opts.HostLockPath)
	if err != nil {
		return Result{}, err
	}
	if opts.DryRun {
		if err := checkWorkspaceAdmission(lockPath, statePath); err != nil {
			return Result{}, err
		}
	} else {
		lk, err := hostlock.Acquire(lockPath, statePath)
		if err != nil {
			var hlErr *hostlock.Error
			if errors.As(err, &hlErr) {
				return Result{}, &BlockedError{
					Code:    "run_active",
					Message: hlErr.Error(),
				}
			}
			return Result{}, err
		}
		defer func() { _ = lk.Release() }()
		if lk.State().Dirty {
			return Result{}, &BlockedError{
				Code:    "host_state_dirty",
				Message: "host state is dirty; recover before cleaning workspace",
			}
		}
	}
	canonWS, err := canonicalExistingDir(wsPath)
	if err != nil {
		if be, ok := IsBlocked(err); ok && be.Code == "path_not_found" {
			return Result{}, &BlockedError{
				Code:    "workspace_uninitialized",
				Message: "workspace directory does not exist",
			}
		}
		return Result{}, err
	}
	if !isInitializedWorkspace(canonWS) {
		return Result{}, &BlockedError{
			Code:    "workspace_uninitialized",
			Message: "directory is not an initialized InferYard workspace (missing preparation.json)",
		}
	}

	protected := []string{
		filepath.Join(canonWS, "models"),
		filepath.Join(canonWS, "engines"),
	}
	dirs := append([]string(nil), workspaceIntermediateDirs...)
	if opts.Scope == ScopeAll {
		dirs = append(dirs, workspaceAllExtraDirs...)
	}

	var planned []plannedTarget
	for _, name := range dirs {
		items, err := collectWorkspaceDirChildren(canonWS, name, protected)
		if err != nil {
			return Result{}, err
		}
		planned = append(planned, items...)
	}
	logItems, err := collectWorkspaceLogItems(canonWS, opts.Scope, protected, opts.ProcessStartTicks)
	if err != nil {
		return Result{}, err
	}
	planned = append(planned, logItems...)

	if opts.Scope == ScopeAll {
		sidecar := filepath.Join(canonWS, exclusivitySidecarName)
		if _, statErr := os.Lstat(sidecar); statErr == nil {
			item, err := inspectAndMeasure(sidecar, false)
			if err != nil {
				return Result{}, err
			}
			planned = append(planned, item)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return Result{}, statErr
		}
		if err := validateWorkspaceDBForCleanup(canonWS); err != nil {
			return Result{}, err
		}
	}

	res, err := finalizePlannedResult(ModeWorkspace, canonWS, opts.Scope, opts.DryRun, planned)
	if err != nil {
		return res, err
	}
	if opts.Scope == ScopeAll && !opts.DryRun {
		if err := clearWorkspaceDBArtifacts(canonWS); err != nil {
			return res, err
		}
	}
	return res, nil
}

func validateWorkspaceDBForCleanup(canonWS string) error {
	dbPath := filepath.Join(canonWS, store.WorkspaceDBFileName)
	for _, candidate := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		sym, info, err := isSymlink(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if sym {
			return &BlockedError{
				Code:    "symlink_refused",
				Message: filepath.Base(candidate) + " cannot be a symlink",
			}
		}
		if !info.Mode().IsRegular() {
			return &BlockedError{
				Code:    "invalid_input",
				Message: filepath.Base(candidate) + " is not a regular file",
			}
		}
	}
	return nil
}

func clearWorkspaceDBArtifacts(canonWS string) error {
	dbPath := filepath.Join(canonWS, store.WorkspaceDBFileName)
	if _, err := os.Lstat(dbPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	wdb, err := store.OpenWorkspaceDB(canonWS, store.OpenOptions{
		RootDir:             canonWS,
		AllowDeleteFallback: true,
	})
	if err != nil {
		return err
	}
	defer func() { _ = wdb.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return wdb.ClearArtifacts(ctx)
}

func collectWorkspaceDirChildren(canonWS, name string, protected []string) ([]plannedTarget, error) {
	root := filepath.Join(canonWS, name)
	sym, info, err := isSymlink(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sym {
		return nil, &BlockedError{
			Code:    "symlink_refused",
			Message: "workspace artifact directory cannot be a symlink",
		}
	}
	if !info.IsDir() {
		return nil, &BlockedError{
			Code:    "invalid_input",
			Message: "workspace artifact path is not a directory",
		}
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	if !pathWithin(canonWS, resolved) || overlapsAny(resolved, protected) {
		return nil, &BlockedError{
			Code:    "protected_path",
			Message: "refusing to clean protected workspace path",
		}
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	out := make([]plannedTarget, 0, len(entries))
	for _, ent := range entries {
		child := filepath.Join(root, ent.Name())
		cSym, cInfo, cErr := isSymlink(child)
		if errors.Is(cErr, os.ErrNotExist) {
			continue
		}
		if cErr != nil {
			return nil, cErr
		}
		if cSym {
			return nil, &BlockedError{
				Code:    "symlink_refused",
				Message: "refusing to clean symlink inside workspace",
			}
		}
		item, err := inspectAndMeasure(child, cInfo.IsDir())
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func collectWorkspaceLogItems(
	canonWS, scope string,
	protected []string,
	ticksFn func(int) (int64, error),
) ([]plannedTarget, error) {
	logsDir := filepath.Join(canonWS, "logs")
	sym, info, err := isSymlink(logsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sym {
		return nil, &BlockedError{
			Code:    "symlink_refused",
			Message: "workspace logs directory cannot be a symlink",
		}
	}
	if !info.IsDir() {
		return nil, &BlockedError{
			Code:    "invalid_input",
			Message: "workspace logs path is not a directory",
		}
	}

	var out []plannedTarget
	if scope == ScopeAll {
		csTasks := filepath.Join(logsDir, "context-speed-tasks")
		if _, statErr := os.Lstat(csTasks); statErr == nil {
			if overlapsAny(csTasks, protected) {
				return nil, &BlockedError{Code: "protected_path", Message: "refusing to clean protected path"}
			}
			item, err := inspectAndMeasure(csTasks, true)
			if err != nil {
				return nil, err
			}
			out = append(out, item)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
	}

	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return nil, err
	}
	activeLogs, err := activeWorkspaceEngineLogs(canonWS, ticksFn)
	if err != nil {
		return nil, err
	}
	for _, ent := range entries {
		name := ent.Name()
		if !isEngineLogFilename(name) {
			continue
		}
		full := filepath.Join(logsDir, name)
		lSym, lInfo, lErr := isSymlink(full)
		if errors.Is(lErr, os.ErrNotExist) {
			continue
		}
		if lErr != nil {
			return nil, lErr
		}
		if lSym {
			return nil, &BlockedError{
				Code:    "symlink_refused",
				Message: "refusing to clean symlinked engine log",
			}
		}
		if !lInfo.Mode().IsRegular() {
			continue
		}
		if _, isActive := activeLogs[name]; isActive {
			continue
		}
		out = append(out, plannedTarget{path: full, isDir: false, bytes: lInfo.Size()})
	}
	return out, nil
}
