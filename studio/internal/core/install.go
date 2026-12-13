package core

import (
	"context"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	uvRelease           = "0.13.6"
	maxFetchBytes       = 64 << 20
	cnPyPIDefaultIndex  = "https://mirrors.aliyun.com/pypi/simple/"
	cnPyPIIndexStrategy = "unsafe-first-match"
)

type installDownloadSourceCtxKey struct{}

func withInstallDownloadSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, installDownloadSourceCtxKey{}, NormalizeDownloadSource(source))
}

func installDownloadSourceFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(installDownloadSourceCtxKey{}).(string)
	return v
}

func hasNonEmptyEnv(environ []string, keys ...string) bool {
	for _, entry := range environ {
		if k, v, ok := strings.Cut(entry, "="); ok && strings.TrimSpace(v) != "" && slices.ContainsFunc(keys, func(w string) bool { return strings.EqualFold(k, w) }) {
			return true
		}
	}
	return false
}

func stripEmptyEnvKeys(environ []string, keys ...string) []string {
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		if k, v, ok := strings.Cut(entry, "="); ok && strings.TrimSpace(v) == "" && slices.ContainsFunc(keys, func(w string) bool { return strings.EqualFold(k, w) }) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func applyInstallMirrorEnv(environ []string, source, explicitProxy string) []string {
	return applyInstallMirrorEnvWithIndex(environ, source, explicitProxy, cnPyPIDefaultIndex)
}

func applyInstallMirrorEnvWithIndex(environ []string, source, explicitProxy, mirrorIndex string) []string {
	if NormalizeDownloadSource(source) != DownloadSourceModelScope || strings.TrimSpace(explicitProxy) != "" {
		return environ
	}
	if hasNonEmptyEnv(environ, "UV_DEFAULT_INDEX", "UV_INDEX_URL", "UV_INDEX", "UV_EXTRA_INDEX_URL") {
		return environ
	}
	out := stripEmptyEnvKeys(environ, "UV_INDEX", "UV_INDEX_STRATEGY")
	out = append(out, "UV_INDEX="+mirrorIndex)
	if !hasNonEmptyEnv(environ, "UV_INDEX_STRATEGY") {
		out = append(out, "UV_INDEX_STRATEGY="+cnPyPIIndexStrategy)
	}
	return out
}

var (
	installHTTPDo        = sysproxy.DefaultInstallHTTPDo
	installLookPath      = exec.LookPath
	installStat          = os.Stat
	installCommandOutput = func(ctx context.Context, path string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, path, args...)
		proctree.ConfigureSubprocessGroup(cmd)
		proxy := sysproxy.InstallProxyFromContext(ctx)
		env := sysproxy.StripInstallColorEnv(sysproxy.ApplyInstallProxyConfigEnv(os.Environ(), sysproxy.EffectiveSubprocessConfig(proxy)))
		cmd.Env = applyInstallMirrorEnv(env, installDownloadSourceFromContext(ctx), proxy)
		return runCombinedOutput(ctx, cmd)
	}
)

func (s *Service) runTrackedCommandOutput(
	ctx context.Context, fn func(context.Context, string, ...string) ([]byte, error), path string, args ...string,
) ([]byte, error) {
	if s != nil {
		if !s.beginExec() {
			return nil, context.Canceled
		}
		defer s.execWG.Done()
	}
	return fn(ctx, path, args...)
}

func exeName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func uvBinaryName() string { return exeName("uv") }

func extraBinDirs() []string {
	if runtime.GOOS == "darwin" {
		return []string{"/opt/homebrew/bin", "/usr/local/bin"}
	}
	return nil
}

func dedupExistingFiles(prechecked, candidates []string, returnAbs bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		if seen[abs] {
			return
		}
		seen[abs] = true
		if returnAbs {
			out = append(out, abs)
		} else {
			out = append(out, p)
		}
	}
	for _, p := range prechecked {
		add(p)
	}
	for _, p := range candidates {
		if st, err := installStat(p); err == nil && !st.IsDir() {
			add(p)
		}
	}
	return out
}

func miseShimsDirs() []string {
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

func uvCandidatePaths(toolsDir string) []string {
	var cands []string
	if p, err := installLookPath(uvBinaryName()); err == nil {
		cands = append(cands, p)
	}
	if strings.TrimSpace(toolsDir) != "" {
		cands = append(cands, filepath.Join(toolsDir, uvBinaryName()))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands, filepath.Join(home, ".local", "bin", uvBinaryName()), filepath.Join(home, ".cargo", "bin", uvBinaryName()))
	}
	for _, dir := range extraBinDirs() {
		cands = append(cands, filepath.Join(dir, uvBinaryName()))
	}
	for _, dir := range miseShimsDirs() {
		cands = append(cands, filepath.Join(dir, uvBinaryName()))
	}
	return dedupExistingFiles(nil, cands, false)
}

func FindUV(toolsDir string) string {
	if paths := uvCandidatePaths(toolsDir); len(paths) > 0 {
		return paths[0]
	}
	return ""
}

func parseUVVersion(raw string) (version.Semver, bool) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) < 2 {
		return version.Semver{}, false
	}
	if exe := strings.ToLower(fields[0]); exe != "uv" && exe != "uv.exe" {
		return version.Semver{}, false
	}
	verToken, _, _ := strings.Cut(fields[1], "+")
	return version.ParseSemver(verToken)
}

func probeUVVersion(ctx context.Context, path string) (version.Semver, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := installCommandOutput(probeCtx, path, "--version")
	if err != nil {
		return version.Semver{}, false
	}
	return parseUVVersion(string(out))
}

func findCompatibleUV(ctx context.Context, toolsDir string) (string, bool) {
	minVer, hasMin := version.ParseSemver(uvRelease)
	sawIncompatible := false
	for _, cand := range uvCandidatePaths(toolsDir) {
		if !hasMin {
			return cand, false
		}
		if ver, ok := probeUVVersion(ctx, cand); ok && version.CompareSemver(ver, minVer) >= 0 {
			return cand, sawIncompatible
		}
		sawIncompatible = true
	}
	return "", sawIncompatible
}
