package platforms

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"inferyard/internal/evidence"
)

type rootSpec struct {
	raw      string
	resolved string
}

type walkedDir struct {
	rootReal   string
	currentDir string
	files      []fs.DirEntry
}

func uniqueRoots(rawRoots []string) []rootSpec {
	items := make([]rootSpec, 0, len(rawRoots))
	seen := make(map[string]bool, len(rawRoots))
	for _, raw := range rawRoots {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		key := safeResolveText(raw)
		if !seen[key] {
			seen[key] = true
			items = append(items, rootSpec{raw: raw, resolved: key})
		}
	}
	return items
}

func nonBlankRoots(rawRoots []string) []string {
	out := make([]string, 0, len(rawRoots))
	for _, raw := range rawRoots {
		if strings.TrimSpace(raw) != "" {
			out = append(out, raw)
		}
	}
	return out
}

func pathBaseName(p string) string {
	base := filepath.Base(p)
	if base == "." || base == "/" || base == string(os.PathSeparator) {
		return ""
	}
	if runtime.GOOS == "windows" && strings.HasSuffix(base, `\`) {
		return ""
	}
	return base
}

func hasDotDotSegment(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool {
		if runtime.GOOS == "windows" {
			return r == '/' || r == '\\'
		}
		return r == '/'
	}) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isPathRelativeTo(target, base string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

func isPathWithinRoots(path string, allowedRoots []string) bool {
	if len(allowedRoots) == 0 {
		return false
	}
	resolved, err := evidence.ResolvePathStrict(path)
	if err != nil {
		return false
	}
	for _, root := range allowedRoots {
		rootResolved, err := evidence.ResolvePathStrict(root)
		if err != nil {
			continue
		}
		if isPathRelativeTo(resolved, rootResolved) {
			return true
		}
	}
	return false
}

func isDirNoSymlink(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSymlink == 0 && st.IsDir()
}

func isFileNoSymlink(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSymlink == 0 && st.Mode().IsRegular()
}

func isDirFollow(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func isFileFollow(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func isExecutableMode(mode fs.FileMode) bool {
	if runtime.GOOS == "windows" {
		return true
	}
	return mode.Perm()&0o111 != 0
}

func hfHubCacheRoots() []string {
	var candidates []string
	if v := os.Getenv("HF_HUB_CACHE"); v != "" {
		candidates = append(candidates, v)
	}
	if v := os.Getenv("HF_HOME"); v != "" {
		candidates = append(candidates, evidence.JoinRaw(v, "hub"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".cache", "huggingface", "hub"))
	}
	var roots []string
	seen := map[string]bool{}
	for _, cand := range candidates {
		resolved, err := evidence.ResolvePathStrict(cand)
		if err != nil || !isDirFollow(resolved) {
			continue
		}
		if !seen[resolved] {
			seen[resolved] = true
			roots = append(roots, resolved)
		}
	}
	return roots
}

func allowedRootsForDir(currentDir, rootReal string, hubRoots []string) []string {
	allowed := make([]string, 0, 2+len(hubRoots)+2)
	allowed = append(allowed, rootReal, currentDir)
	allowed = append(allowed, hubRoots...)
	for anc := currentDir; ; {
		if strings.HasPrefix(pathBaseName(anc), "models--") {
			snapshots := evidence.JoinRaw(anc, "snapshots")
			if filepath.Clean(currentDir) == filepath.Clean(snapshots) || isPathRelativeTo(currentDir, snapshots) {
				if blobs, err := evidence.ResolvePathStrict(evidence.JoinRaw(anc, "blobs")); err == nil && isDirFollow(blobs) {
					allowed = append(allowed, blobs)
				}
				allowed = append(allowed, anc)
				break
			}
		}
		parent := filepath.Dir(anc)
		if parent == anc {
			break
		}
		anc = parent
	}
	return dedupeStrings(allowed)
}

// AllowedModelFileRoots returns canonical roots allowed as symlink targets for
// model files in modelDir, matching the controlled-file scanner boundary.
func AllowedModelFileRoots(modelDir string, roots []string) []string {
	allowed := make([]string, 0, len(roots)+4)
	for _, r := range roots {
		if resolved, err := evidence.ResolvePathStrict(r); err == nil && isDirFollow(resolved) {
			allowed = append(allowed, resolved)
		}
	}
	hubRoots := hfHubCacheRoots()
	dirReal := strings.TrimSpace(modelDir)
	if dirReal != "" {
		if resolved, err := evidence.ResolvePathStrict(dirReal); err == nil {
			dirReal = resolved
		}
		allowed = append(allowed, allowedRootsForDir(dirReal, dirReal, hubRoots)...)
	} else {
		allowed = append(allowed, hubRoots...)
	}
	return dedupeStrings(allowed)
}

func resolveControlledFile(entryPath string, allowedRoots []string) (string, bool) {
	lstat, err := os.Lstat(entryPath)
	if err != nil {
		return "", false
	}
	if lstat.Mode().IsRegular() {
		return entryPath, true
	}
	if lstat.Mode()&os.ModeSymlink == 0 {
		return "", false
	}
	target, err := evidence.ResolvePathStrict(entryPath)
	if err != nil {
		return "", false
	}
	st, err := os.Stat(target)
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	for _, root := range allowedRoots {
		if isPathRelativeTo(target, root) {
			return target, true
		}
	}
	return "", false
}

func scanRootDiskFreeBytes(root string) any {
	resolved, err := evidence.ResolvePathStrict(root)
	if err != nil || !isDirFollow(resolved) {
		return nil
	}
	free, err := DiskFreeBytes(resolved)
	if err != nil {
		return nil
	}
	return free
}

var errRootNotDirectory = errors.New("not a directory")

// walkBounded mirrors asset_scan.py:_walk_bounded with ctx cancellation.
// Missing root (os.ErrNotExist on lstat) returns nil with no visited dirs.
// Existing non-directory root or unreadable depth-0 ReadDir returns an error (mapped to exit 4 io_error).
func walkBounded(ctx context.Context, root string, maxDepth int, visit func(walkedDir) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := os.Lstat(root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	rootReal, err := evidence.ResolvePathStrict(root)
	if err != nil {
		return err
	}
	st, err := os.Stat(rootReal)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errRootNotDirectory
	}

	type queueItem struct {
		dir   string
		depth int
	}
	pending := []queueItem{{dir: rootReal, depth: 0}}
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		cur := pending[0]
		pending = pending[1:]
		entries, err := os.ReadDir(cur.dir)
		if err != nil {
			if cur.depth == 0 {
				return err
			}
			continue
		}
		files := make([]fs.DirEntry, 0, len(entries))
		for _, ent := range entries {
			isSymlink := ent.Type()&os.ModeSymlink != 0
			isDir := !isSymlink && ent.IsDir()
			if isDir {
				name := ent.Name()
				if cur.depth < maxDepth && !strings.HasPrefix(name, ".") && !SkipDirectories[name] {
					pending = append(pending, queueItem{
						dir:   evidence.JoinRaw(cur.dir, name),
						depth: cur.depth + 1,
					})
				}
			} else {
				files = append(files, ent)
			}
		}
		if err := visit(walkedDir{rootReal: rootReal, currentDir: cur.dir, files: files}); err != nil {
			return err
		}
	}
	return nil
}
