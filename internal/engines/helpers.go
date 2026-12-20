package engines

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"

	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

const (
	detectDefinition     = "local-engine-detect.v1"
	initDefinition       = "local-engine-init.v1"
	localCheckDefinition = "local-engine-check.v2"
	installationDef      = "local-engine-installation.v1"
)

var (
	ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

	redactSecretFlagRe = regexp.MustCompile(
		`(?i)(^|[^\w-])(--[A-Za-z0-9_-]*(?:token|key|secret|password|passwd|auth|credential)[A-Za-z0-9_-]*|-hft|-k)(=|\s+)(?:"[^"\n]*"|'[^'\n]*'|[^\s'"]+)`,
	)
	redactURLCredRe   = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)([^/\s@'"]+@)`)
	redactAuthHdrRe   = regexp.MustCompile(`(?i)\b(Authorization\s*:\s*(?:(?:Bearer|Basic)\s+)?)([^\s,'";]+)`)
	redactBearerRe    = regexp.MustCompile(`(?i)\b(Bearer|Basic)(\s+)([^\s,'";]+)`)
	redactTokenPrefRe = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{8,}|hf_[A-Za-z0-9]{8,}|gh[pousr]_[A-Za-z0-9]{8,})\b`)
)

func currentPlatform() (string, string) {
	sys := runtime.GOOS
	switch sys {
	case "darwin":
		sys = "Darwin"
	case "linux":
		sys = "Linux"
	case "windows":
		sys = "Windows"
	}
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x64"
	case "arm64":
		arch = "arm64"
	}
	return sys, arch
}

func isLocalFamily(family string) bool {
	if engine.Has(family) {
		return true
	}
	switch family {
	case "llama-cpp", "mlx-lm", "vllm", "omlx", "polystrata", "strata", "ninfer":
		return true
	default:
		return false
	}
}

func isDirectoryFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.DirectoryModel
	}
	return family == "mlx-lm" || family == "vllm" || family == "omlx"
}

func isStrataFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.RequiresRuntimeConfig
	}
	return family == "polystrata" || family == "strata"
}

func caseFold(s string) string {
	return cases.Fold().String(s)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func ctxCancelled(ctx context.Context) bool {
	return ctx != nil && ctx.Err() != nil
}

func isRawPathSep(b byte) bool {
	return os.IsPathSeparator(b)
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
	for end > 0 && isRawPathSep(rest[end-1]) {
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
		if isRawPathSep(rest[i]) {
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
	for parentEnd > 0 && isRawPathSep(rest[parentEnd-1]) {
		parentEnd--
	}
	if parentEnd == 0 {
		return vol + rest[:1], base
	}
	return stripTrailingDotParentRaw(vol, rest[:parentEnd]), base
}

func stripTrailingDotParentRaw(vol, rest string) string {
	for {
		end := len(rest)
		for end > 0 && isRawPathSep(rest[end-1]) {
			end--
		}
		if end == 0 {
			return vol + rest[:1]
		}
		trimmed := rest[:end]
		if trimmed == "." {
			return vol + "."
		}
		if len(trimmed) >= 2 && trimmed[len(trimmed)-1] == '.' && isRawPathSep(trimmed[len(trimmed)-2]) {
			rest = trimmed[:len(trimmed)-2]
			if rest == "" {
				return vol + trimmed[:1]
			}
			continue
		}
		return vol + trimmed
	}
}

func safeResolve(p string) (string, bool) {
	resolved, err := evidence.ResolvePathStrict(p)
	if err != nil {
		return "", false
	}
	return resolved, true
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func isSymlink(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func lexists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func isWithinDir(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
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
	if system == "Windows" || runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

func childDirs(ctx context.Context, parent, prefix string, followSymlinks bool) []string {
	if ctxCancelled(ctx) || !isDir(parent) || (!followSymlinks && isSymlink(parent)) {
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
			if !entry.IsDir() && !isDir(full) {
				continue
			}
		} else {
			if typ&os.ModeSymlink != 0 || !entry.IsDir() {
				continue
			}
		}
		out = append(out, full)
	}
	sort.Slice(out, func(i, j int) bool {
		return filepath.Base(out[i]) < filepath.Base(out[j])
	})
	return out
}

func readPyvenvCfg(cfgPath string, rejectDuplicates bool) map[string]string {
	if !isRegularFile(cfgPath) {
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

func pickVenvPython(
	venvDir, preferred, system string,
	crossPlatform, requireExecutable bool,
) string {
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
		search = []dirNames{
			{filepath.Join(venvDir, "bin"), []string{"python", "python3"}},
		}
	}
	allowedParents := make(map[string]bool, len(search))
	for _, item := range search {
		allowedParents[filepath.Clean(item.dir)] = true
	}
	candidates := make([]string, 0, 8)
	seen := map[string]bool{}
	addCand := func(p string) {
		clean := filepath.Clean(p)
		if !seen[clean] {
			seen[clean] = true
			candidates = append(candidates, clean)
		}
	}
	if preferred != "" {
		prefParentRaw, prefBase := splitParentBaseRaw(preferred)
		if prefBase != "" && (!crossPlatform || isPythonBinaryName(prefBase)) {
			prefParentClean := filepath.Clean(prefParentRaw)
			if allowedParents[prefParentClean] {
				addCand(filepath.Join(prefParentClean, prefBase))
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
		if isRegularFile(cand) {
			existing = append(existing, cand)
		}
	}
	if len(existing) == 0 {
		return ""
	}
	for _, cand := range existing {
		if isUsableBinary(cand, system) {
			return cand
		}
	}
	if requireExecutable {
		return ""
	}
	return existing[0]
}

func binaryRuntimeRoots(executable, resolved string) []string {
	parent := filepath.Dir(resolved)
	roots := []string{parent}
	if isSymlink(executable) && filepath.Base(parent) == "bin" {
		siblingLib := filepath.Join(filepath.Dir(parent), "lib")
		if isDir(siblingLib) && !isSymlink(siblingLib) {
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

func redactSensitiveText(text string) string {
	if text == "" {
		return ""
	}
	text = redactSecretFlagRe.ReplaceAllString(text, "${1}${2}${3}***")
	text = redactURLCredRe.ReplaceAllString(text, "${1}***@")
	text = redactAuthHdrRe.ReplaceAllString(text, "${1}***")
	text = redactBearerRe.ReplaceAllString(text, "${1}${2}***")
	text = redactTokenPrefRe.ReplaceAllString(text, "***")
	return text
}

func sanitizeStderrTail(raw []byte, limit int) string {
	if len(raw) == 0 {
		return ""
	}
	text := strings.ToValidUTF8(string(raw), "\ufffd")
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	text = ansiEscapeRe.ReplaceAllString(text, "")
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r == '\n' || r == '\t' || !unicode.Is(unicode.Cc, r) {
			b.WriteRune(r)
		}
	}
	cleaned := strings.TrimSpace(redactSensitiveText(b.String()))
	runes := []rune(cleaned)
	if limit > 0 && len(runes) > limit {
		return string(runes[len(runes)-limit:])
	}
	return cleaned
}
