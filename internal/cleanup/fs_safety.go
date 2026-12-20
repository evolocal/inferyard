package cleanup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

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

func canonicalExistingDir(path string) (string, error) {
	cleaned := filepath.Clean(path)
	sym, info, err := isSymlink(cleaned)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &BlockedError{
				Code:    "path_not_found",
				Message: "target directory does not exist",
			}
		}
		return "", err
	}
	if sym {
		return "", &BlockedError{
			Code:    "symlink_refused",
			Message: "target directory cannot be a symlink",
		}
	}
	if !info.IsDir() {
		return "", &BlockedError{
			Code:    "invalid_input",
			Message: "target path must be a directory",
		}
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
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func samePath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	if ia, errA := os.Lstat(ca); errA == nil {
		if ib, errB := os.Lstat(cb); errB == nil {
			return os.SameFile(ia, ib)
		}
	}
	return false
}

func pathsOverlap(a, b string) bool {
	return samePath(a, b) || pathWithin(a, b) || pathWithin(b, a)
}

func overlapsAny(target string, protected []string) bool {
	for _, root := range protected {
		if pathsOverlap(target, root) {
			return true
		}
	}
	return false
}

// inspectAndMeasure verifies target and its entire subtree contain no symlinks
// and returns the total size of regular files in bytes.
func inspectAndMeasure(path string, expectDir bool) (plannedTarget, error) {
	sym, info, err := isSymlink(path)
	if err != nil {
		return plannedTarget{}, err
	}
	if sym {
		return plannedTarget{}, &BlockedError{
			Code:    "symlink_refused",
			Message: "refusing to clean symlink path",
		}
	}
	if expectDir && !info.IsDir() {
		return plannedTarget{}, &BlockedError{
			Code:    "invalid_input",
			Message: "expected directory cleanup target",
		}
	}
	if !expectDir && !info.Mode().IsRegular() {
		return plannedTarget{}, &BlockedError{
			Code:    "invalid_input",
			Message: "expected regular file cleanup target",
		}
	}
	if !info.IsDir() {
		return plannedTarget{path: path, isDir: false, bytes: info.Size()}, nil
	}

	var totalBytes int64
	var blockedErr *BlockedError
	walkErr := filepath.WalkDir(path, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			blockedErr = &BlockedError{
				Code:    "symlink_refused",
				Message: "refusing to clean directory containing symlink",
			}
			return fs.SkipAll
		}
		lInfo, lErr := os.Lstat(p)
		if lErr != nil {
			return lErr
		}
		if lInfo.Mode()&os.ModeSymlink != 0 {
			blockedErr = &BlockedError{
				Code:    "symlink_refused",
				Message: "refusing to clean directory containing symlink",
			}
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
	targets := make([]string, 0, len(planned))
	var totalBytes int64
	for _, item := range planned {
		targets = append(targets, item.path)
		totalBytes += item.bytes
	}
	if dryRun {
		return Result{
			Mode:           mode,
			Root:           root,
			Scope:          scope,
			DryRun:         true,
			Targets:        targets,
			TargetCount:    len(targets),
			Removed:        []string{},
			RemovedCount:   0,
			ReclaimedBytes: totalBytes,
		}, nil
	}

	removed := make([]string, 0, len(planned))
	var reclaimed int64
	buildResult := func() Result {
		return Result{
			Mode:           mode,
			Root:           root,
			Scope:          scope,
			DryRun:         false,
			Targets:        targets,
			TargetCount:    len(targets),
			Removed:        removed,
			RemovedCount:   len(removed),
			ReclaimedBytes: reclaimed,
		}
	}
	for _, item := range planned {
		if err := verifyNoSymlinkAncestors(root, item.path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return buildResult(), err
		}
		if item.isDir {
			if err := os.RemoveAll(item.path); err != nil {
				return buildResult(), err
			}
		} else {
			if err := os.Remove(item.path); err != nil {
				return buildResult(), err
			}
		}
		removed = append(removed, item.path)
		reclaimed += item.bytes
	}
	return buildResult(), nil
}

func verifyNoSymlinkAncestors(root, target string) error {
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	if !pathWithin(cleanRoot, cleanTarget) {
		return &BlockedError{
			Code:    "protected_path",
			Message: "refusing to delete path outside root",
		}
	}
	sym, _, err := isSymlink(cleanRoot)
	if err != nil {
		return err
	}
	if sym {
		return &BlockedError{
			Code:    "symlink_refused",
			Message: "refusing to traverse symlink root",
		}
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
		sym, _, err := isSymlink(cur)
		if err != nil {
			return err
		}
		if sym {
			msg := "refusing to traverse symlink ancestor"
			if cur == cleanTarget {
				msg = "refusing to delete symlink path"
			}
			return &BlockedError{
				Code:    "symlink_refused",
				Message: msg,
			}
		}
	}
	return nil
}

func isProcessGoneErr(err error) bool {
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	var pe *evidence.PreflightError
	return errors.As(err, &pe) && pe.Code == "service_process_unavailable"
}

// isProcessPossiblyAlive returns true when the recorded (pid, startTicks) matches
// a currently running process, or when liveness cannot be ruled out safely.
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
	return !isProcessGoneErr(err)
}
