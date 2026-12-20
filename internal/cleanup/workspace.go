package cleanup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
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
	return lockPath, statePath, err
}

func CheckHostLockIdle(explicitLockPath string) error {
	lockPath, _, err := resolveHostLockPaths(explicitLockPath)
	if err != nil {
		return err
	}
	held, err := hostlock.ProbeLock(lockPath)
	if err != nil {
		var hlErr *hostlock.Error
		if errors.As(err, &hlErr) {
			return &BlockedError{Code: "run_active", Message: hlErr.Error()}
		}
		return err
	}
	if held {
		return &BlockedError{Code: "run_active", Message: "an active benchmark run currently holds the host lock"}
	}
	return nil
}

func isInitializedWorkspace(wsDir string) bool {
	prepPath := filepath.Join(wsDir, "preparation.json")
	raw, err := os.ReadFile(prepPath)
	var doc struct {
		Kind string `json:"kind"`
	}
	return isRegularNoSymlink(prepPath) && err == nil && json.Unmarshal(raw, &doc) == nil && doc.Kind == "community_init.v1"
}

func cleanWorkspace(opts Options) (Result, error) {
	wsPath := opts.Workspace
	if wsPath == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return Result{}, &BlockedError{Code: "workspace_uninitialized", Message: "unable to resolve default workspace directory (~/.inferyard/workspace)"}
		}
		wsPath = filepath.Join(home, ".inferyard", "workspace")
	}
	lockPath, statePath, err := resolveHostLockPaths(opts.HostLockPath)
	if err != nil {
		return Result{}, err
	}
	if opts.DryRun {
		if adm := hostlock.CheckAdmission(lockPath, statePath); !adm.Allowed {
			if adm.Dirty {
				return Result{}, &BlockedError{Code: "host_state_dirty", Message: "host state is dirty; recover before cleaning workspace"}
			}
			return Result{}, &BlockedError{Code: "run_active", Message: adm.Reason}
		}
	} else {
		lk, err := hostlock.Acquire(lockPath, statePath)
		if err != nil {
			var hlErr *hostlock.Error
			if errors.As(err, &hlErr) {
				return Result{}, &BlockedError{Code: "run_active", Message: hlErr.Error()}
			}
			return Result{}, err
		}
		defer func() { _ = lk.Release() }()
		if lk.State().Dirty {
			return Result{}, &BlockedError{Code: "host_state_dirty", Message: "host state is dirty; recover before cleaning workspace"}
		}
	}
	canonWS, err := canonicalExistingDir(wsPath)
	if err != nil {
		if be, ok := IsBlocked(err); ok && be.Code == "path_not_found" {
			return Result{}, &BlockedError{Code: "workspace_uninitialized", Message: "workspace directory does not exist"}
		}
		return Result{}, err
	}
	if !isInitializedWorkspace(canonWS) {
		return Result{}, &BlockedError{Code: "workspace_uninitialized", Message: "directory is not an initialized InferYard workspace (missing preparation.json)"}
	}
	protected := []string{filepath.Join(canonWS, "models"), filepath.Join(canonWS, "engines")}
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
	for _, cand := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		sym, info, err := isSymlink(cand)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if sym {
			return &BlockedError{Code: "symlink_refused", Message: filepath.Base(cand) + " cannot be a symlink"}
		}
		if !info.Mode().IsRegular() {
			return &BlockedError{Code: "invalid_input", Message: filepath.Base(cand) + " is not a regular file"}
		}
	}
	return nil
}

func clearWorkspaceDBArtifacts(canonWS string) error {
	if _, err := os.Lstat(filepath.Join(canonWS, store.WorkspaceDBFileName)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	wdb, err := store.OpenWorkspaceDB(canonWS, store.OpenOptions{RootDir: canonWS, AllowDeleteFallback: true})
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
	if ok, err := statOptionalDir(root, "workspace artifact directory cannot be a symlink", true); err != nil || !ok {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	if !pathWithin(canonWS, resolved) || overlapsAny(resolved, protected) {
		return nil, &BlockedError{Code: "protected_path", Message: "refusing to clean protected workspace path"}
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
			return nil, &BlockedError{Code: "symlink_refused", Message: "refusing to clean symlink inside workspace"}
		}
		item, err := inspectAndMeasure(child, cInfo.IsDir())
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func collectWorkspaceLogItems(canonWS, scope string, protected []string, ticksFn func(int) (int64, error)) ([]plannedTarget, error) {
	logsDir := filepath.Join(canonWS, "logs")
	if ok, err := statOptionalDir(logsDir, "workspace logs directory cannot be a symlink", true); err != nil || !ok {
		return nil, err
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
		if !strings.HasPrefix(name, "engine-") || !strings.HasSuffix(name, ".log") || len(name) <= len("engine-.log") {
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
			return nil, &BlockedError{Code: "symlink_refused", Message: "refusing to clean symlinked engine log"}
		}
		if _, isActive := activeLogs[name]; lInfo.Mode().IsRegular() && !isActive {
			out = append(out, plannedTarget{path: full, bytes: lInfo.Size()})
		}
	}
	return out, nil
}

type workspaceOwnerRecord struct {
	PID        int64  `json:"pid"`
	StartTicks int64  `json:"start_ticks"`
	LogFile    string `json:"log_file"`
}

func resolveOwnerLogName(wsDir, rawLogFile string) (string, bool) {
	name := strings.TrimSpace(rawLogFile)
	if name == "" {
		return "", false
	}
	if filepath.Base(name) == name && name != "." && name != ".." {
		return name, true
	}
	logsDir, cleaned := filepath.Clean(filepath.Join(wsDir, "logs")), filepath.Clean(name)
	if filepath.IsAbs(cleaned) {
		if filepath.Dir(cleaned) == logsDir {
			return filepath.Base(cleaned), true
		}
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && filepath.Dir(filepath.Clean(resolved)) == logsDir {
			return filepath.Base(resolved), true
		}
		return "", false
	}
	for _, base := range []string{wsDir, logsDir} {
		if joined := filepath.Clean(filepath.Join(base, cleaned)); filepath.Dir(joined) == logsDir {
			return filepath.Base(joined), true
		}
	}
	return "", false
}

func activeWorkspaceEngineLogs(wsDir string, ticksFn func(int) (int64, error)) (map[string]struct{}, error) {
	active := map[string]struct{}{}
	inspectJSON := func(raw []byte, source string) error {
		var rec workspaceOwnerRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return fmt.Errorf("parse engine owner %s: %w", source, err)
		}
		if name, ok := resolveOwnerLogName(wsDir, rec.LogFile); ok && isProcessPossiblyAlive(rec.PID, rec.StartTicks, ticksFn) {
			active[name] = struct{}{}
		}
		return nil
	}
	if err := readWorkspaceDBOwners(wsDir, inspectJSON); err != nil {
		return nil, err
	}
	if err := inspectOwnerFile(filepath.Join(wsDir, "logs", "engine-owner.json"), inspectJSON); err != nil {
		return nil, err
	}
	ownersDir := filepath.Join(wsDir, "engine-owners")
	if ok, err := statOptionalDir(ownersDir, "engine-owners directory cannot be a symlink", true); err != nil || !ok {
		return active, err
	}
	entries, err := os.ReadDir(ownersDir)
	if err != nil {
		return nil, err
	}
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".json") {
			if err := inspectOwnerFile(filepath.Join(ownersDir, ent.Name()), inspectJSON); err != nil {
				return nil, err
			}
		}
	}
	return active, nil
}

func readWorkspaceDBOwners(wsDir string, inspectJSON func([]byte, string) error) error {
	if err := validateWorkspaceDBForCleanup(wsDir); err != nil {
		return err
	}
	dbPath := filepath.Join(wsDir, store.WorkspaceDBFileName)
	if _, err := os.Lstat(dbPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", readOnlySQLiteURI(dbPath))
	if err != nil {
		return fmt.Errorf("open workspace.db for active owner check: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var exists int
	if err := db.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'service_owners' LIMIT 1;`).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return fmt.Errorf("open workspace.db for active owner check: %w", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT service_id, owner_json FROM service_owners ORDER BY is_primary DESC, service_id ASC;`)
	if err != nil {
		return fmt.Errorf("list service owners: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var owners [][2]string
	for rows.Next() {
		var sid, ojson string
		if err := rows.Scan(&sid, &ojson); err != nil {
			return fmt.Errorf("list service owners: %w", err)
		}
		owners = append(owners, [2]string{sid, ojson})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list service owners: %w", err)
	}
	for _, row := range owners {
		if err := inspectJSON([]byte(row[1]), "workspace.db/"+row[0]); err != nil {
			return err
		}
	}
	return nil
}

func readOnlySQLiteURI(absPath string) string {
	slash := filepath.ToSlash(absPath)
	prefix, rest := "file://", slash
	if strings.HasPrefix(slash, "//") {
		host, pathPart, _ := strings.Cut(strings.TrimPrefix(slash, "//"), "/")
		prefix, rest = "file://"+host+"/", pathPart
	} else if runtime.GOOS == "windows" || (len(slash) >= 2 && slash[1] == ':' && ((slash[0] >= 'A' && slash[0] <= 'Z') || (slash[0] >= 'a' && slash[0] <= 'z'))) {
		prefix, rest = "file:///", strings.TrimPrefix(slash, "/")
	}
	segs := strings.Split(rest, "/")
	for i, seg := range segs {
		if i == 0 && len(seg) == 2 && seg[1] == ':' {
			continue
		}
		segs[i] = url.PathEscape(seg)
	}
	return prefix + strings.Join(segs, "/") + "?mode=ro&_busy_timeout=5000&_pragma=temp_store=FILE&_pragma=mmap_size=0&_pragma=cache_size=-1024&_query_only=on"
}

func inspectOwnerFile(ownerFile string, inspectJSON func([]byte, string) error) error {
	sym, info, err := isSymlink(ownerFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if sym {
		return &BlockedError{Code: "symlink_refused", Message: "engine owner file cannot be a symlink"}
	}
	if !info.Mode().IsRegular() {
		return &BlockedError{Code: "invalid_input", Message: "engine owner file is not a regular file"}
	}
	raw, err := os.ReadFile(ownerFile)
	if err != nil {
		return err
	}
	return inspectJSON(raw, filepath.Base(ownerFile))
}
