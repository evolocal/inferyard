package provisioning

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// MiseShimsDirs returns candidate mise shims directories for the current OS.
func MiseShimsDirs() []string {
	if dataDir := strings.TrimSpace(os.Getenv("MISE_DATA_DIR")); dataDir != "" {
		return []string{filepath.Join(dataDir, "shims")}
	}
	var dirs []string
	if runtime.GOOS == "windows" {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			dirs = append(dirs, filepath.Join(localAppData, "mise", "shims"))
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "share", "mise", "shims"))
	}
	return dirs
}

func probeWorkingUV(cand string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, cand, "--version").Output()
	if err != nil {
		return false
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	return len(fields) >= 2 && (strings.EqualFold(fields[0], "uv") || strings.EqualFold(fields[0], "uv.exe"))
}

// FindUV locates a usable `uv` binary in INFERYARD_UV_DIR, user bin dirs, PATH, INFERYARD_TOOLS_DIR, or mise shims.
func FindUV() string {
	isWin := runtime.GOOS == "windows"
	exe := "uv"
	if isWin {
		exe = "uv.exe"
	}
	var cands []string
	if uvDir := os.Getenv("INFERYARD_UV_DIR"); uvDir != "" {
		cands = append(cands, filepath.Join(uvDir, exe))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands,
			filepath.Join(home, ".local", "share", "inferyard", "bin", exe),
			filepath.Join(home, ".local", "bin", exe),
		)
	}
	if found, err := exec.LookPath("uv"); err == nil && found != "" {
		cands = append(cands, found)
	}
	if toolsDir := strings.TrimSpace(os.Getenv("INFERYARD_TOOLS_DIR")); toolsDir != "" {
		cands = append(cands, filepath.Join(toolsDir, exe))
	}
	seen := map[string]bool{}
	check := func(cand string, verify bool) bool {
		key := cand
		if isWin {
			key = strings.ToLower(cand)
		}
		if seen[key] {
			return false
		}
		seen[key] = true
		info, err := os.Stat(cand)
		if err != nil || !info.Mode().IsRegular() || (!isWin && info.Mode().Perm()&0o111 == 0) {
			return false
		}
		return !verify || probeWorkingUV(cand)
	}
	for _, cand := range cands {
		if check(cand, false) {
			return cand
		}
	}
	for _, dir := range MiseShimsDirs() {
		if check(filepath.Join(dir, exe), true) {
			return filepath.Join(dir, exe)
		}
	}
	return ""
}
