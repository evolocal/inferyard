package engines

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"

	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	detectDefinition     = "local-engine-detect.v1"
	initDefinition       = "local-engine-init.v1"
	localCheckDefinition = "local-engine-check.v2"
	installationDef      = "local-engine-installation.v1"
)

func currentPlatform() (string, string) {
	sys := map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}[runtime.GOOS]
	if sys == "" {
		sys = runtime.GOOS
	}
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	return sys, arch
}

func isLocalFamily(family string) bool { return engine.Has(family) }

func isDirectoryFamily(family string) bool {
	caps, ok := engine.CapabilitiesOf(family)
	return ok && caps.DirectoryModel
}

func isStrataFamily(family string) bool {
	caps, ok := engine.CapabilitiesOf(family)
	return ok && caps.RequiresRuntimeConfig
}

func supportsDataDir(family string) bool {
	caps, ok := engine.CapabilitiesOf(family)
	return ok && caps.SupportsDataDir
}

func hasStandardStandalonePaths(family string) bool {
	det, ok := engine.DetectionOf(family)
	return ok && len(det.StandardPaths) > 0
}

func usesServeSubcommand(family string) bool {
	det, ok := engine.DetectionOf(family)
	return ok && len(det.CommandPreviewPrefix) >= 2 && strings.EqualFold(det.CommandPreviewPrefix[1], "serve")
}

func standardPathsForDriver(family, goos string) []string {
	det, ok := engine.DetectionOf(family)
	if !ok {
		return nil
	}
	return append([]string(nil), det.StandardPaths[goos]...)
}

func caseFold(s string) string   { return cases.Fold().String(s) }
func ctxCancelled(c context.Context) bool { return c != nil && c.Err() != nil }

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// splitParentBaseRaw splits the last path component without calling filepath.Clean,
// preserving preceding "symlink/.." segments for OS traversal order.
func splitParentBaseRaw(p string) (parent, base string) {
	if p == "" {
		return "", ""
	}
	vol := filepath.VolumeName(p)
	rest := p[len(vol):]
	end := len(rest)
	for end > 0 && os.IsPathSeparator(rest[end-1]) {
		end--
	}
	if end == 0 {
		if len(rest) > 0 {
			return vol + rest[:1], ""
		}
		return vol, ""
	}
	rest = rest[:end]
	idx := -1
	for i := len(rest) - 1; i >= 0; i-- {
		if os.IsPathSeparator(rest[i]) {
			idx = i
			break
		}
	}
	if idx < 0 {
		if vol != "" {
			return vol + ".", rest
		}
		return ".", rest
	}
	base = rest[idx+1:]
	parentEnd := idx
	for parentEnd > 0 && os.IsPathSeparator(rest[parentEnd-1]) {
		parentEnd--
	}
	if parentEnd == 0 {
		return vol + rest[:1], base
	}
	r := rest[:parentEnd]
	for {
		e := len(r)
		for e > 0 && os.IsPathSeparator(r[e-1]) {
			e--
		}
		if e == 0 {
			return vol + r[:1], base
		}
		trimmed := r[:e]
		if trimmed == "." {
			return vol + ".", base
		}
		if len(trimmed) >= 2 && trimmed[len(trimmed)-1] == '.' && os.IsPathSeparator(trimmed[len(trimmed)-2]) {
			r = trimmed[:len(trimmed)-2]
			if r == "" {
				return vol + trimmed[:1], base
			}
			continue
		}
		return vol + trimmed, base
	}
}

func safeResolve(p string) (string, bool) {
	resolved, err := evidence.ResolvePathStrict(p)
	return resolved, err == nil
}

func isPythonBinaryName(name string) bool {
	low := strings.ToLower(name)
	return strings.HasPrefix(low, "python") && !strings.Contains(low, "config")
}

func isUsableBinary(p, system string) bool {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	return system == "Windows" || runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0
}

func childDirs(ctx context.Context, parent, prefix string, followSymlinks bool) []string {
	if ctxCancelled(ctx) || !fileio.IsDir(parent) || (!followSymlinks && fileio.IsLinkedPath(parent)) {
		return nil
	}
	entries, err := os.ReadDir(parent)
	if err != nil || ctxCancelled(ctx) {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		if ctxCancelled(ctx) {
			return nil
		}
		name := entry.Name()
		if prefix != "" && !strings.HasPrefix(strings.ToLower(name), prefix) {
			continue
		}
		typ := entry.Type()
		if typ.IsRegular() {
			continue
		}
		full := filepath.Join(parent, name)
		if followSymlinks {
			if !entry.IsDir() && !fileio.IsDir(full) {
				continue
			}
		} else if typ&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		out = append(out, full)
	}
	sort.Slice(out, func(i, j int) bool { return filepath.Base(out[i]) < filepath.Base(out[j]) })
	return out
}

func readPyvenvCfg(cfgPath string, rejectDuplicates bool) map[string]string {
	if !fileio.IsRegularFile(cfgPath) {
		return nil
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil || !utf8.Valid(raw) {
		return nil
	}
	text := strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\r", "\n")
	values := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		normKey := strings.ToLower(strings.TrimSpace(key))
		if _, exists := values[normKey]; exists {
			if rejectDuplicates {
				return nil
			}
			continue
		}
		values[normKey] = strings.TrimSpace(val)
	}
	return values
}

func pickVenvPython(venvDir, preferred, system string, crossPlatform, requireExecutable bool) string {
	type dirNames struct {
		dir   string
		names []string
	}
	var search []dirNames
	switch {
	case crossPlatform:
		search = []dirNames{
			{filepath.Join(venvDir, "bin"), []string{"python", "python3"}},
			{filepath.Join(venvDir, "Scripts"), []string{"python.exe", "python"}},
			{venvDir, []string{"python.exe"}},
		}
	case system == "Windows":
		search = []dirNames{
			{filepath.Join(venvDir, "Scripts"), []string{"python.exe", "python"}},
			{venvDir, []string{"python.exe", "python"}},
		}
	default:
		search = []dirNames{{filepath.Join(venvDir, "bin"), []string{"python", "python3"}}}
	}
	allowedParents := make(map[string]bool, len(search))
	for _, item := range search {
		allowedParents[filepath.Clean(item.dir)] = true
	}
	candidates := make([]string, 0, 8)
	seen := map[string]bool{}
	addCand := func(p string) {
		if clean := filepath.Clean(p); !seen[clean] {
			seen[clean] = true
			candidates = append(candidates, clean)
		}
	}
	if preferred != "" {
		if prefParent, prefBase := splitParentBaseRaw(preferred); prefBase != "" && (!crossPlatform || isPythonBinaryName(prefBase)) {
			if cleanParent := filepath.Clean(prefParent); allowedParents[cleanParent] {
				addCand(filepath.Join(cleanParent, prefBase))
			}
		}
	}
	for _, item := range search {
		for _, name := range item.names {
			addCand(filepath.Join(item.dir, name))
		}
	}
	existing := make([]string, 0, len(candidates))
	for _, cand := range candidates {
		if fileio.IsRegularFile(cand) {
			existing = append(existing, cand)
		}
	}
	for _, cand := range existing {
		if isUsableBinary(cand, system) {
			return cand
		}
	}
	if requireExecutable || len(existing) == 0 {
		return ""
	}
	return existing[0]
}

func binaryRuntimeRoots(executable, resolved string) []string {
	parent := filepath.Dir(resolved)
	roots := []string{parent}
	if fileio.IsLinkedPath(executable) && filepath.Base(parent) == "bin" {
		siblingLib := filepath.Join(filepath.Dir(parent), "lib")
		if fileio.IsDir(siblingLib) && !fileio.IsLinkedPath(siblingLib) {
			if libResolved, ok := safeResolve(siblingLib); ok && libResolved != parent {
				roots = append(roots, libResolved)
			}
		}
	}
	return roots
}

func stringsToAny(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}
