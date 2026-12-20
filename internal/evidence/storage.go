package evidence

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/fileio"
)

// SHA256Bytes computes the lowercase hex SHA-256 digest of data.
func SHA256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// SHA256File streams path to compute its lowercase hex SHA-256 digest and byte size.
func SHA256File(path string) (string, int64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, NewEvidenceError("unsafe_evidence_symlink")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := fileio.CopyHashFile(nil, h, f, info.Size())
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func resolveExistingBase(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}
	var tail []string
	cur := filepath.Clean(abs)
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{filepath.Clean(resolved)}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

func isWithinRoot(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func hasWindowsDrive(name string) bool {
	return len(name) >= 2 && ((name[0] >= 'A' && name[0] <= 'Z') || (name[0] >= 'a' && name[0] <= 'z')) && name[1] == ':'
}

// LocalFile validates that name is a safe relative path under root, rejecting
// absolute paths, parent traversal, backslashes, symlinks, and symlink escapes.
func LocalFile(root, name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '\x00') || strings.Contains(name, `\`) ||
		strings.HasPrefix(name, "/") || hasWindowsDrive(name) || filepath.IsAbs(name) {
		return "", NewEvidenceError("unsafe_evidence_path")
	}
	rawParts := strings.Split(name, "/")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", NewEvidenceError("unsafe_evidence_path")
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return "", NewEvidenceError("unsafe_evidence_path")
	}
	resolvedRoot, err := resolveExistingBase(root)
	if err != nil {
		return "", NewEvidenceError("unsafe_evidence_path")
	}
	cur := resolvedRoot
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		info, lErr := os.Lstat(cur)
		if lErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", NewEvidenceError("unsafe_evidence_symlink")
		}
		if lErr != nil && !os.IsNotExist(lErr) {
			return "", NewEvidenceError("unsafe_evidence_symlink")
		}
	}
	resolvedTarget, err := resolveExistingBase(cur)
	if err != nil || !isWithinRoot(resolvedTarget, resolvedRoot) {
		return "", NewEvidenceError("unsafe_evidence_symlink")
	}
	return cur, nil
}

// AtomicBytes writes data to a 0o600 temp file in path's parent dir, fsyncs, and renames.
func AtomicBytes(path string, data []byte) error {
	return AtomicBytesWithOverwrite(path, data, true)
}

// AtomicBytesWithOverwrite atomically publishes data to path with optional overwrite protection.
func AtomicBytesWithOverwrite(path string, data []byte, overwrite bool) error {
	return atomicBytesWithOptions(path, data, overwrite, true)
}

func atomicBytesWithOptions(path string, data []byte, overwrite, syncDisk bool) error {
	if !overwrite {
		if _, err := os.Lstat(path); err == nil {
			return NewEvidenceError("atomic_write_failed")
		}
	}
	dir := filepath.Dir(path)
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return NewEvidenceError("atomic_write_failed")
	}
	tmp := filepath.Join(dir, "."+hex.EncodeToString(rnd[:])+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return NewEvidenceError("atomic_write_failed")
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return NewEvidenceError("atomic_write_failed")
	}
	if syncDisk {
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return NewEvidenceError("atomic_write_failed")
		}
	}
	if err := f.Close(); err != nil {
		return NewEvidenceError("atomic_write_failed")
	}
	if !overwrite {
		if _, err := os.Lstat(path); err == nil {
			return NewEvidenceError("atomic_write_failed")
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return NewEvidenceError("atomic_write_failed")
	}
	cleanup = false
	if syncDisk {
		if df, err := os.Open(dir); err == nil {
			_ = df.Sync()
			_ = df.Close()
		}
	}
	return nil
}

// NewOutput creates a brand-new 0o700 output directory that is never inside any input root
// and rejects any existing path (including empty directories, files, or symlinks).
func NewOutput(path string, inputs []string) error {
	if path == "" {
		return NewEvidenceError("unsafe_evidence_path")
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return NewEvidenceError("unsafe_evidence_symlink")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	resolvedOut, err := resolveExistingBase(path)
	if err != nil {
		return err
	}
	for _, input := range inputs {
		if input == "" {
			continue
		}
		resolvedIn, err := resolveExistingBase(input)
		if err != nil {
			continue
		}
		if isWithinRoot(resolvedOut, resolvedIn) {
			return NewEvidenceError("report_output_inside_original_evidence")
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.Mkdir(path, 0o700)
}

// ReadJSON reads a regular UTF-8 JSON file using strict canonical parsing.
func ReadJSON(path string) (any, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, NewEvidenceError("invalid_json_evidence")
	}
	raw, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(raw) {
		return nil, NewEvidenceError("invalid_json_evidence")
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, NewEvidenceError("invalid_json_evidence")
	}
	return val, nil
}

// ReadJSONObject reads a regular UTF-8 JSON file that must decode to a JSON object.
func ReadJSONObject(path string) (map[string]any, error) {
	val, err := ReadJSON(path)
	if err != nil {
		return nil, err
	}
	obj, ok := asMap(val)
	if !ok {
		return nil, NewEvidenceError("invalid_json_evidence")
	}
	return obj, nil
}

// ReadJSONL reads newline-delimited JSON objects from path, transparently handling *.jsonl.gz.
func ReadJSONL(path string, allowTruncated bool) ([]map[string]any, bool, error) {
	return readJSONLPath(path, strings.HasSuffix(path, ".jsonl.gz"), allowTruncated)
}

// RelativeSource returns a POSIX relative path from out to path, or an absolute fallback.
func RelativeSource(path, out string) string {
	rel, err := filepath.Rel(out, path)
	if err != nil {
		resolved, rErr := resolveExistingBase(path)
		if rErr != nil {
			return path
		}
		return resolved
	}
	return filepath.ToSlash(rel)
}

// ResolveSource resolves path and remaps it across configured (old, new) source root pairs.
func ResolveSource(path string, remaps [][2]string) (string, error) {
	if path == "" || strings.ContainsRune(path, '\x00') {
		return "", NewEvidenceError("invalid_source_locator")
	}
	resolved, err := resolveExistingBase(path)
	if err != nil {
		return "", NewEvidenceError("invalid_source_locator")
	}
	type match struct{ oldRoot, newRoot string }
	var matches []match
	for _, pair := range remaps {
		oldRoot, err := resolveExistingBase(pair[0])
		if err != nil {
			continue
		}
		if isWithinRoot(resolved, oldRoot) {
			newRoot, nErr := resolveExistingBase(pair[1])
			if nErr != nil {
				newRoot = filepath.Clean(pair[1])
			}
			matches = append(matches, match{oldRoot: oldRoot, newRoot: newRoot})
		}
	}
	if len(matches) > 1 {
		return "", NewEvidenceError("ambiguous_source_root")
	}
	if len(matches) == 1 {
		rel, err := filepath.Rel(matches[0].oldRoot, resolved)
		if err != nil {
			return "", NewEvidenceError("invalid_source_locator")
		}
		return filepath.Clean(filepath.Join(matches[0].newRoot, rel)), nil
	}
	return resolved, nil
}

// ResolveSourceFrom resolves value relative to root (if not absolute) and applies remaps.
func ResolveSourceFrom(root, value string, remaps [][2]string) (string, error) {
	if value == "" || strings.ContainsRune(value, '\x00') {
		return "", NewEvidenceError("invalid_source_locator")
	}
	target := value
	if !filepath.IsAbs(target) && !hasWindowsDrive(target) {
		target = filepath.Join(root, target)
	}
	return ResolveSource(target, remaps)
}
