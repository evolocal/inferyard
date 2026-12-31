package localnode

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const EnvDaemonBinary = "INFERYARD_DAEMON_BINARY"

func daemonBinaryName(goos string) string {
	if goos == "windows" {
		return "inferyardd.exe"
	}
	return "inferyardd"
}

func ResolveDaemonBinary(explicit string) string {
	exePath, _ := os.Executable()
	return resolveDaemonBinaryWith(explicit, os.Getenv(EnvDaemonBinary), exePath, runtime.GOOS, exec.LookPath)
}

func resolveDaemonBinaryWith(explicit, envVal, exePath, goos string, lookPath func(string) (string, error)) string {
	resolvedExe := canonicalBinaryPath(exePath)
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return resolveOverrideCandidate(trimmed, resolvedExe, goos, lookPath)
	}
	if trimmed := strings.TrimSpace(envVal); trimmed != "" {
		return resolveOverrideCandidate(trimmed, resolvedExe, goos, lookPath)
	}
	if resolvedExe != "" {
		dir := filepath.Dir(resolvedExe)
		var cands []string
		if goos == "windows" {
			cands = []string{
				filepath.Join(dir, "bin", "inferyardd.exe"),
				filepath.Join(dir, "inferyardd.exe"),
			}
		} else {
			cands = []string{filepath.Join(dir, "inferyardd")}
		}
		for _, cand := range cands {
			if found := validDaemonCandidate(cand, resolvedExe, goos); found != "" {
				return found
			}
		}
	}
	if lookPath != nil {
		if lp, err := lookPath(daemonBinaryName(goos)); err == nil {
			if found := validDaemonCandidate(lp, resolvedExe, goos); found != "" {
				return found
			}
		}
	}
	return ""
}

func resolveOverrideCandidate(raw, resolvedExe, goos string, lookPath func(string) (string, error)) string {
	hasSep := strings.ContainsRune(raw, '/') || strings.ContainsRune(raw, filepath.Separator)
	if !hasSep && raw != "." && raw != ".." {
		if lookPath == nil {
			return ""
		}
		lp, err := lookPath(raw)
		if err != nil {
			return ""
		}
		return validDaemonCandidate(lp, resolvedExe, goos)
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return ""
	}
	return validDaemonCandidate(abs, resolvedExe, goos)
}

func canonicalBinaryPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	if cleaned == "." {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && strings.TrimSpace(resolved) != "" {
		return filepath.Clean(resolved)
	}
	if abs, err := filepath.Abs(cleaned); err == nil {
		return filepath.Clean(abs)
	}
	return cleaned
}

func sameBinaryPath(a, b, goos string) bool {
	if a == "" || b == "" {
		return false
	}
	if goos == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func validDaemonCandidate(cand, resolvedExe, goos string) string {
	st, err := os.Stat(cand)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	if goos != "windows" && st.Mode()&0o111 == 0 {
		return ""
	}
	resolved := canonicalBinaryPath(cand)
	if resolved == "" || sameBinaryPath(resolved, resolvedExe, goos) {
		return ""
	}
	return resolved
}
