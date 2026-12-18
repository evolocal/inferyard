package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
)

var (
	// ErrInvalidPath indicates an empty, NUL-containing, or traversal DB path.
	ErrInvalidPath = errors.New("store: invalid database path")
	// ErrSymlinkRefused indicates a database file, sidecar, or parent path is a symlink.
	ErrSymlinkRefused = errors.New("store: symlink path refused")
	// ErrWALUnsupported indicates SQLite WAL mode is not supported on the host filesystem.
	ErrWALUnsupported = errors.New("store: WAL journal mode unsupported on filesystem")
	// ErrIntegrityFailed indicates PRAGMA quick_check / integrity_check did not return ok.
	ErrIntegrityFailed = errors.New("store: database integrity check failed")
	// ErrBudgetExceeded indicates a query or payload exceeded its configured row or byte budget.
	ErrBudgetExceeded = errors.New("store: query budget exceeded")
	// ErrClosed indicates an operation was attempted on a closed DB.
	ErrClosed = errors.New("store: database is closed")
)

// IsClosedError reports whether err indicates the underlying store or database/sql pool was closed.
func IsClosedError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrClosed) {
		return true
	}
	return strings.Contains(err.Error(), "sql: database is closed")
}

// Budget enforces explicit upper bounds on rows and bytes loaded from SQLite to prevent OOM.
type Budget struct {
	MaxRows  int
	MaxBytes int64
}

// BudgetTracker tracks accumulated rows and bytes across a scan loop and fails fast.
type BudgetTracker struct {
	budget Budget
	rows   int
	bytes  int64
}

// NewBudgetTracker returns a tracker enforcing the given positive limits.
func NewBudgetTracker(b Budget) *BudgetTracker {
	return &BudgetTracker{budget: b}
}

// AddRow accounts for one scanned row of approxBytes bytes and returns ErrBudgetExceeded if over limit.
func (t *BudgetTracker) AddRow(approxBytes int64) error {
	if t == nil {
		return nil
	}
	t.rows++
	if approxBytes > 0 {
		t.bytes += approxBytes
	}
	if err := CheckRowBudget(t.rows, t.budget.MaxRows); err != nil {
		return err
	}
	return CheckByteBudget(t.bytes, t.budget.MaxBytes)
}

// Rows returns the count of tracked rows.
func (t *BudgetTracker) Rows() int {
	if t == nil {
		return 0
	}
	return t.rows
}

// Bytes returns the count of tracked bytes.
func (t *BudgetTracker) Bytes() int64 {
	if t == nil {
		return 0
	}
	return t.bytes
}

// CheckRowBudget fails fast when count exceeds maxRows (when maxRows > 0).
func CheckRowBudget(count, maxRows int) error {
	if maxRows > 0 && count > maxRows {
		return fmt.Errorf("%w: rows %d > max %d", ErrBudgetExceeded, count, maxRows)
	}
	return nil
}

// CheckByteBudget fails fast when size exceeds maxBytes (when maxBytes > 0).
func CheckByteBudget(size, maxBytes int64) error {
	if maxBytes > 0 && size > maxBytes {
		return fmt.Errorf("%w: bytes %d > max %d", ErrBudgetExceeded, size, maxBytes)
	}
	return nil
}

// ReleaseMemoryForModel checkpoints WAL, shrinks SQLite caches, drops idle reader
// connections, and returns freed pages to the OS at cold boundaries (e.g., before
// loading a large model or after a sweep). Never call during active benchmark requests.
func ReleaseMemoryForModel(ctx context.Context, dbs ...*DB) error {
	var firstErr error
	for _, db := range dbs {
		if db == nil {
			continue
		}
		if err := db.ReleaseMemoryForModel(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	debug.FreeOSMemory()
	return firstErr
}

// validateDBPath rejects empty paths, NUL bytes, symlinked DB/sidecar/parent entries,
// and (when rootDir is set) path traversal or intermediate symlinks beneath rootDir.
// It returns the cleaned absolute path to open.
func validateDBPath(dbPath, rootDir string) (string, error) {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", ErrInvalidPath
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	absPath = filepath.Clean(absPath)

	// Reject symlinks on the target file itself, its WAL/SHM sidecars, and immediate parent.
	for _, candidate := range []string{absPath, absPath + "-wal", absPath + "-shm"} {
		if err := checkNonSymlinkRegularOrMissing(candidate); err != nil {
			return "", err
		}
	}
	parent := filepath.Dir(absPath)
	if err := checkNonSymlinkDirOrMissing(parent); err != nil {
		return "", err
	}

	if strings.TrimSpace(rootDir) != "" {
		if err := validateWithinRoot(absPath, rootDir); err != nil {
			return "", err
		}
	}
	return absPath, nil
}

func checkNonSymlinkRegularOrMissing(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlinkRefused, path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: not a regular file: %s", ErrInvalidPath, path)
	}
	return nil
}

func checkNonSymlinkDirOrMissing(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlinkRefused, path)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: parent is not a directory: %s", ErrInvalidPath, path)
	}
	return nil
}

func validateWithinRoot(absTarget, rootDir string) error {
	if strings.ContainsRune(rootDir, 0) {
		return ErrInvalidPath
	}
	absRoot, err := filepath.Abs(strings.TrimSpace(rootDir))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	absRoot = filepath.Clean(absRoot)
	if err := checkNonSymlinkDirOrMissing(absRoot); err != nil {
		return err
	}

	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: %s escapes root %s", ErrInvalidPath, absTarget, absRoot)
	}

	// Verify no intermediate segment between absRoot and absTarget is a symlink.
	parts := strings.Split(rel, string(filepath.Separator))
	cur := absRoot
	for i, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if i < len(parts)-1 {
			if err := checkNonSymlinkDirOrMissing(cur); err != nil {
				return err
			}
		} else {
			if err := checkNonSymlinkRegularOrMissing(cur); err != nil {
				return err
			}
		}
	}

	canonRoot, err := canonicalPath(absRoot)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	canonTarget, err := canonicalPath(absTarget)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	canonRel, err := filepath.Rel(canonRoot, canonTarget)
	if err != nil || canonRel == "." || canonRel == ".." || strings.HasPrefix(canonRel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: %s resolves outside %s", ErrInvalidPath, absTarget, absRoot)
	}
	return nil
}

// canonicalPath resolves symlinks on the longest existing prefix, preserving missing tail components.
func canonicalPath(p string) (string, error) {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	var tail []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
}

// buildSQLiteURI constructs a cross-platform SQLite file: URI preserving special characters
// (?, #, %, spaces) and Windows drive letters or UNC paths.
func buildSQLiteURI(absPath string, params []string) string {
	slash := filepath.ToSlash(absPath)
	var prefix string
	var rest string
	if strings.HasPrefix(slash, "//") {
		// Windows UNC path: //host/share/path -> file://host/share/path
		trimmed := strings.TrimPrefix(slash, "//")
		host, pathPart, _ := strings.Cut(trimmed, "/")
		prefix = "file://" + host + "/"
		rest = pathPart
	} else if runtime.GOOS == "windows" || (len(slash) >= 2 && slash[1] == ':' && ((slash[0] >= 'A' && slash[0] <= 'Z') || (slash[0] >= 'a' && slash[0] <= 'z'))) {
		prefix = "file:///"
		rest = strings.TrimPrefix(slash, "/")
	} else {
		prefix = "file://"
		rest = slash
	}

	segs := strings.Split(rest, "/")
	for i, seg := range segs {
		if i == 0 && len(seg) == 2 && seg[1] == ':' {
			// Keep Windows drive letter unescaped (e.g., C:).
			continue
		}
		segs[i] = url.PathEscape(seg)
	}
	uri := prefix + strings.Join(segs, "/")
	if len(params) > 0 {
		uri += "?" + strings.Join(params, "&")
	}
	return uri
}
