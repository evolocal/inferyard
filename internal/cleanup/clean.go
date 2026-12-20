package cleanup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const (
	ScopeIntermediates = "intermediates"
	ScopeAll           = "all"
	ModeWorkspace      = "workspace"
	ModeMatrix         = "matrix"
)

type Options struct {
	Workspace         string
	MatrixDir         string
	Scope             string
	DryRun            bool
	Yes               bool
	HostLockPath      string
	ProcessStartTicks func(pid int) (int64, error)
}

type Result struct {
	Mode           string   `json:"mode"`
	Root           string   `json:"root"`
	Scope          string   `json:"scope"`
	DryRun         bool     `json:"dry_run"`
	Targets        []string `json:"targets"`
	TargetCount    int      `json:"target_count"`
	Removed        []string `json:"removed"`
	RemovedCount   int      `json:"removed_count"`
	ReclaimedBytes int64    `json:"reclaimed_bytes"`
}

func (r Result) ToDetails() map[string]any {
	targets, removed := r.Targets, r.Removed
	if targets == nil {
		targets = []string{}
	}
	if removed == nil {
		removed = []string{}
	}
	return map[string]any{
		"mode": r.Mode, "root": r.Root, "scope": r.Scope, "dry_run": r.DryRun,
		"targets": targets, "target_count": len(targets), "removed": removed, "removed_count": len(removed),
		"reclaimed_bytes": r.ReclaimedBytes,
	}
}

type BlockedError struct {
	Code    string
	Field   string
	Message string
}

func (e *BlockedError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Message) != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

func IsBlocked(err error) (*BlockedError, bool) {
	var target *BlockedError
	if errors.As(err, &target) && target != nil {
		return target, true
	}
	return nil, false
}

func Run(opts Options) (Result, error) {
	opts.Workspace, opts.MatrixDir = strings.TrimSpace(opts.Workspace), strings.TrimSpace(opts.MatrixDir)
	if opts.Workspace != "" && opts.MatrixDir != "" {
		return Result{}, &BlockedError{Code: "invalid_input", Message: "--workspace and --matrix-dir are mutually exclusive"}
	}
	if opts.Scope = strings.TrimSpace(opts.Scope); opts.Scope == "" {
		opts.Scope = ScopeIntermediates
	}
	if opts.Scope != ScopeIntermediates && opts.Scope != ScopeAll {
		return Result{}, &BlockedError{Code: "invalid_input", Field: "scope", Message: fmt.Sprintf("invalid --scope %q: choose from 'intermediates' or 'all'", opts.Scope)}
	}
	if opts.Scope == ScopeAll && !opts.DryRun && !opts.Yes {
		return Result{}, &BlockedError{Code: "confirmation_required", Field: "yes", Message: "--scope all requires --yes (or pass --dry-run to preview)"}
	}
	if opts.MatrixDir != "" {
		return cleanMatrixDir(opts)
	}
	return cleanWorkspace(opts)
}

type plannedTarget struct {
	path  string
	isDir bool
	bytes int64
}

func isSymlink(path string) (bool, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, nil, err
	}
	return info.Mode()&os.ModeSymlink != 0, info, nil
}

func isRegularNoSymlink(path string) bool {
	sym, info, err := isSymlink(path)
	return err == nil && !sym && info.Mode().IsRegular()
}

func statOptionalDir(path, symlinkMsg string, requireDir bool) (bool, error) {
	sym, info, err := isSymlink(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if sym {
		return false, &BlockedError{Code: "symlink_refused", Message: symlinkMsg}
	}
	if !info.IsDir() {
		if requireDir {
			return false, &BlockedError{Code: "invalid_input", Message: filepath.Base(path) + " is not a directory"}
		}
		return false, nil
	}
	return true, nil
}

func canonicalExistingDir(path string) (string, error) {
	cleaned := filepath.Clean(path)
	sym, info, err := isSymlink(cleaned)
	if errors.Is(err, os.ErrNotExist) {
		return "", &BlockedError{Code: "path_not_found", Message: "target directory does not exist"}
	}
	if err != nil {
		return "", err
	}
	if sym {
		return "", &BlockedError{Code: "symlink_refused", Message: "target directory cannot be a symlink"}
	}
	if !info.IsDir() {
		return "", &BlockedError{Code: "invalid_input", Message: "target path must be a directory"}
	}
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func pathWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func overlapsAny(target string, protected []string) bool {
	for _, root := range protected {
		ca, cb := filepath.Clean(target), filepath.Clean(root)
		same := ca == cb
		if !same {
			ia, errA := os.Lstat(ca)
			ib, errB := os.Lstat(cb)
			same = errA == nil && errB == nil && os.SameFile(ia, ib)
		}
		if same || pathWithin(target, root) || pathWithin(root, target) {
			return true
		}
	}
	return false
}

func inspectAndMeasure(path string, expectDir bool) (plannedTarget, error) {
	sym, info, err := isSymlink(path)
	if err != nil {
		return plannedTarget{}, err
	}
	if sym {
		return plannedTarget{}, &BlockedError{Code: "symlink_refused", Message: "refusing to clean symlink path"}
	}
	if expectDir != info.IsDir() || (!expectDir && !info.Mode().IsRegular()) {
		return plannedTarget{}, &BlockedError{Code: "invalid_input", Message: "unexpected cleanup target type"}
	}
	if !info.IsDir() {
		return plannedTarget{path: path, bytes: info.Size()}, nil
	}
	var totalBytes int64
	var blockedErr *BlockedError
	walkErr := filepath.WalkDir(path, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			blockedErr = &BlockedError{Code: "symlink_refused", Message: "refusing to clean directory containing symlink"}
			return fs.SkipAll
		}
		lInfo, lErr := os.Lstat(p)
		if lErr != nil {
			return lErr
		}
		if lInfo.Mode()&os.ModeSymlink != 0 {
			blockedErr = &BlockedError{Code: "symlink_refused", Message: "refusing to clean directory containing symlink"}
			return fs.SkipAll
		}
		if lInfo.Mode().IsRegular() {
			totalBytes += lInfo.Size()
		}
		return nil
	})
	if blockedErr != nil {
		return plannedTarget{}, blockedErr
	}
	if walkErr != nil {
		return plannedTarget{}, walkErr
	}
	return plannedTarget{path: path, isDir: true, bytes: totalBytes}, nil
}

func finalizePlannedResult(mode, root, scope string, dryRun bool, planned []plannedTarget) (Result, error) {
	sort.Slice(planned, func(i, j int) bool { return planned[i].path < planned[j].path })
	targets := make([]string, len(planned))
	var totalBytes, reclaimed int64
	for i, item := range planned {
		targets[i], totalBytes = item.path, totalBytes+item.bytes
	}
	if dryRun {
		return Result{Mode: mode, Root: root, Scope: scope, DryRun: true, Targets: targets, TargetCount: len(targets), Removed: []string{}, ReclaimedBytes: totalBytes}, nil
	}
	removed := make([]string, 0, len(planned))
	makeRes := func() Result {
		return Result{Mode: mode, Root: root, Scope: scope, Targets: targets, TargetCount: len(targets), Removed: removed, RemovedCount: len(removed), ReclaimedBytes: reclaimed}
	}
	for _, item := range planned {
		if err := verifyNoSymlinkAncestors(root, item.path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return makeRes(), err
		}
		rm := os.Remove
		if item.isDir {
			rm = os.RemoveAll
		}
		if err := rm(item.path); err != nil {
			return makeRes(), err
		}
		removed, reclaimed = append(removed, item.path), reclaimed+item.bytes
	}
	return makeRes(), nil
}

func verifyNoSymlinkAncestors(root, target string) error {
	cleanRoot, cleanTarget := filepath.Clean(root), filepath.Clean(target)
	if !pathWithin(cleanRoot, cleanTarget) {
		return &BlockedError{Code: "protected_path", Message: "refusing to delete path outside root"}
	}
	if sym, _, err := isSymlink(cleanRoot); err != nil {
		return err
	} else if sym {
		return &BlockedError{Code: "symlink_refused", Message: "refusing to traverse symlink root"}
	}
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil {
		return err
	}
	cur := cleanRoot
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if sym, _, err := isSymlink(cur); err != nil {
			return err
		} else if sym {
			return &BlockedError{Code: "symlink_refused", Message: "refusing to traverse or delete symlink"}
		}
	}
	return nil
}

func isProcessPossiblyAlive(pid, startTicks int64, ticksFn func(int) (int64, error)) bool {
	if pid <= 0 || startTicks <= 0 {
		return true
	}
	if ticksFn == nil {
		ticksFn = platforms.ProcessStartTicks
	}
	curTicks, err := ticksFn(int(pid))
	if err == nil {
		return curTicks == startTicks
	}
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	var pe *evidence.PreflightError
	return !(errors.As(err, &pe) && pe.Code == "service_process_unavailable")
}
