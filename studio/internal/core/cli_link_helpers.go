package core

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func evalSymlinksBestEffort(p string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "" || clean == "." {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && strings.TrimSpace(resolved) != "" {
		return filepath.Clean(resolved)
	}
	var tail []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil && strings.TrimSpace(resolved) != "" {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, filepath.Clean(resolved))
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...)
		}
	}
}

func canonicalPathKey(p, goos string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	resolved := evalSymlinksBestEffort(trimmed)
	if resolved == "" {
		return ""
	}
	if goos == "windows" {
		resolved = normalizeWindowsPathEntry(resolved)
		return strings.ToLower(resolved)
	}
	if len(resolved) > 1 {
		resolved = strings.TrimRight(resolved, "/")
	}
	if goos == "darwin" {
		return strings.ToLower(resolved)
	}
	return resolved
}

func sameCanonicalPath(a, b, goos string) bool {
	ka, kb := canonicalPathKey(a, goos), canonicalPathKey(b, goos)
	return ka != "" && ka == kb
}

func sameCLITarget(a, b, goos string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	if stA, errA := os.Stat(a); errA == nil {
		if stB, errB := os.Stat(b); errB == nil && os.SameFile(stA, stB) {
			return true
		}
	}
	return sameCanonicalPath(a, b, goos)
}

func linkLocationKey(p, goos string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	dirKey := canonicalPathKey(filepath.Dir(trimmed), goos)
	if dirKey == "" {
		return ""
	}
	base := filepath.Base(trimmed)
	if goos == "windows" || goos == "darwin" {
		base = strings.ToLower(base)
	}
	return dirKey + "/" + base
}

func sameLinkLocation(a, b, goos string) bool {
	ka, kb := linkLocationKey(a, goos), linkLocationKey(b, goos)
	return ka != "" && ka == kb
}

func splitPathList(pathEnv, goos string) []string {
	sep := ":"
	if goos == "windows" {
		sep = ";"
	}
	parts := strings.Split(pathEnv, sep)
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		entry := strings.TrimSpace(part)
		if len(entry) >= 2 && entry[0] == '"' && entry[len(entry)-1] == '"' {
			entry = strings.TrimSpace(entry[1 : len(entry)-1])
		}
		if entry != "" {
			out = append(out, entry)
		}
	}
	return out
}

func expandPathDir(dir, goos, homeDir string) string {
	if goos != "windows" && homeDir != "" {
		if dir == "~" {
			return homeDir
		}
		if strings.HasPrefix(dir, "~/") {
			return filepath.Join(homeDir, dir[2:])
		}
	}
	return dir
}

func isDirInPath(targetDir, pathEnv, goos, homeDir string) bool {
	if strings.TrimSpace(targetDir) == "" {
		return false
	}
	for _, raw := range splitPathList(pathEnv, goos) {
		cand := expandPathDir(raw, goos, homeDir)
		if sameCanonicalPath(cand, targetDir, goos) {
			return true
		}
	}
	return false
}

func mergeUnixPathLists(goos, homeDir string, lists ...string) string {
	seen := map[string]bool{}
	var merged []string
	for _, list := range lists {
		for _, raw := range splitPathList(list, goos) {
			expanded := expandPathDir(raw, goos, homeDir)
			key := canonicalPathKey(expanded, goos)
			if key == "" {
				key = raw
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, raw)
		}
	}
	return strings.Join(merged, ":")
}

func normalizeWindowsPathEntry(entry string) string {
	v := strings.TrimSpace(entry)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	v = strings.ReplaceAll(v, "/", `\`)
	for len(v) > 1 && strings.HasSuffix(v, `\`) {
		if len(v) == 3 && v[1] == ':' {
			break
		}
		v = v[:len(v)-1]
	}
	return v
}

func mergeWindowsUserPath(existing, targetDir string) (string, bool) {
	normTarget := normalizeWindowsPathEntry(targetDir)
	if normTarget == "" {
		return existing, false
	}
	parts := strings.Split(existing, ";")
	cleaned := make([]string, 0, len(parts)+1)
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		if strings.EqualFold(normalizeWindowsPathEntry(trimmed), normTarget) {
			return existing, false
		}
		cleaned = append(cleaned, trimmed)
	}
	cleaned = append(cleaned, normTarget)
	return strings.Join(cleaned, ";"), true
}

const cliVersionProbeTimeout = 1500 * time.Millisecond

type limitedWriter struct {
	w *bytes.Buffer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		return len(p), nil
	}
	if len(p) > l.n {
		_, _ = l.w.Write(p[:l.n])
		l.n = 0
		return len(p), nil
	}
	l.n -= len(p)
	return l.w.Write(p)
}

func probeExternalCLIVersion(ctx context.Context, binPath string) string {
	if strings.TrimSpace(binPath) == "" {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, cliVersionProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binPath, "--version")
	cmd.WaitDelay = 500 * time.Millisecond
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &out, n: 4096}
	if err := cmd.Run(); err != nil {
		return ""
	}
	return parseCLIVersionOutput(out.String())
}

func parseCLIVersionOutput(raw string) string {
	line := strings.TrimSpace(raw)
	if idx := strings.IndexAny(line, "\r\n"); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return ""
	}
	if !strings.EqualFold(strings.TrimSuffix(fields[0], ".exe"), "inferyard") {
		return ""
	}
	ver := strings.TrimPrefix(strings.TrimSpace(fields[1]), "v")
	if ver == "" || strings.ContainsAny(ver, "\r\n\t ") {
		return ""
	}
	return ver
}
