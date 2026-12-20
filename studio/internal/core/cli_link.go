package core

import (
	"bytes"
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type CLILinkState string

const (
	CLILinkNotBundled      CLILinkState = "not_bundled"
	CLILinkLinked          CLILinkState = "linked"
	CLILinkLinkedNotInPATH CLILinkState = "linked_not_in_path"
	CLILinkNotInstalled    CLILinkState = "not_installed"
	CLILinkStaleLink       CLILinkState = "stale_link"
	CLILinkConflict        CLILinkState = "conflict"
)

type CLIConflictEntry struct {
	Path         string `json:"path"`
	ResolvedPath string `json:"resolved_path,omitempty"`
	Kind         string `json:"kind"`
	CanTakeover  bool   `json:"can_takeover"`
}

type CLILinkStatus struct {
	State                CLILinkState       `json:"state"`
	BundledPath          string             `json:"bundled_path,omitempty"`
	LinkPath             string             `json:"link_path,omitempty"`
	ActivePath           string             `json:"active_path,omitempty"`
	ActiveVersion        string             `json:"active_version,omitempty"`
	InPATH               bool               `json:"in_path"`
	CanAutoConfigurePATH bool               `json:"can_auto_configure_path,omitempty"`
	PathConfigFile       string             `json:"path_config_file,omitempty"`
	Conflicts            []CLIConflictEntry `json:"conflicts,omitempty"`
	PathExportHint       string             `json:"path_export_hint,omitempty"`
}

type CLILinkEnv struct {
	GOOS           string
	ExecutablePath func() (string, error)
	PathEnv        func() string
	HomeDir        func() (string, error)
	LocalAppData   func() string
	ProbeVersion   func(ctx context.Context, binPath string) string
	ReadUserPath   func() (string, bool, error)
	WriteUserPath  func(string) error
	ShellEnv       func() string
	EnvLookup      func(string) (string, bool)
	ProbeShellPath func(context.Context) string
}

func (e CLILinkEnv) lookupEnv(key string) (string, bool) {
	if e.EnvLookup == nil {
		return "", false
	}
	return e.EnvLookup(key)
}

var (
	cliLinkEnvMu   sync.RWMutex
	cliLinkEnvTest *CLILinkEnv
)

func SetTestCLILinkEnv(env *CLILinkEnv) func() {
	cliLinkEnvMu.Lock()
	prev := cliLinkEnvTest
	if env == nil {
		cliLinkEnvTest = nil
	} else {
		cp := *env
		cliLinkEnvTest = &cp
	}
	cliLinkEnvMu.Unlock()
	return func() { cliLinkEnvMu.Lock(); cliLinkEnvTest = prev; cliLinkEnvMu.Unlock() }
}

func currentCLILinkEnv() CLILinkEnv {
	cliLinkEnvMu.RLock()
	ov := cliLinkEnvTest
	cliLinkEnvMu.RUnlock()
	env := CLILinkEnv{
		GOOS: runtime.GOOS, ExecutablePath: os.Executable,
		PathEnv: func() string { return os.Getenv("PATH") }, HomeDir: os.UserHomeDir,
		LocalAppData: func() string { return os.Getenv("LOCALAPPDATA") }, ProbeVersion: probeExternalCLIVersion,
		ReadUserPath: readPlatformUserPath, WriteUserPath: writePlatformUserPath,
		ShellEnv: func() string { return os.Getenv("SHELL") }, EnvLookup: os.LookupEnv,
	}
	if ov == nil {
		return env
	}
	env.GOOS = cmp.Or(strings.TrimSpace(ov.GOOS), env.GOOS)
	if ov.ExecutablePath != nil {
		env.ExecutablePath = ov.ExecutablePath
	}
	if ov.PathEnv != nil {
		env.PathEnv = ov.PathEnv
	}
	if ov.HomeDir != nil {
		env.HomeDir = ov.HomeDir
		if ov.EnvLookup == nil {
			env.EnvLookup = func(string) (string, bool) { return "", false }
		}
	}
	if ov.LocalAppData != nil {
		env.LocalAppData = ov.LocalAppData
	}
	if ov.ProbeVersion != nil {
		env.ProbeVersion = ov.ProbeVersion
	}
	if ov.ReadUserPath != nil {
		env.ReadUserPath = ov.ReadUserPath
	}
	if ov.WriteUserPath != nil {
		env.WriteUserPath = ov.WriteUserPath
	}
	if ov.ShellEnv != nil {
		env.ShellEnv = ov.ShellEnv
	} else if ov.HomeDir != nil || ov.PathEnv != nil {
		env.ShellEnv = func() string { return "" }
	}
	if ov.EnvLookup != nil {
		env.EnvLookup = ov.EnvLookup
	}
	env.ProbeShellPath = ov.ProbeShellPath
	return env
}

func (s *Service) CLILinkStatus() CLILinkStatus { return inspectPlatformCLILink(currentCLILinkEnv()) }

func (s *Service) publishCLILink(status CLILinkStatus) {
	if s != nil && s.Bus != nil {
		_ = s.Bus.Publish("cli_link.updated", status)
	}
}

func (s *Service) InstallCLILink() (CLILinkStatus, *ApiError) {
	st, err := installPlatformCLILink(currentCLILinkEnv())
	if err == nil {
		s.publishCLILink(st)
	}
	return st, err
}

func (s *Service) TakeoverStandaloneCLI() (CLILinkStatus, *ApiError) {
	st, err := takeoverPlatformCLILink(currentCLILinkEnv())
	if err == nil {
		s.publishCLILink(st)
	}
	return st, err
}

func (s *Service) RepairCLILinkIfNeeded() bool {
	repaired, st := repairPlatformCLILinkIfNeeded(currentCLILinkEnv())
	if repaired {
		s.publishCLILink(st)
	}
	return repaired
}

func (s *Service) StartBackgroundCLILinkRepair() {
	if s != nil {
		s.goPostSetup(func(context.Context) { s.RepairCLILinkIfNeeded() })
	}
}

func findBundledCLI(env CLILinkEnv) string {
	exePath, err := env.ExecutablePath()
	resolvedExe := evalSymlinksBestEffort(exePath)
	if err != nil || resolvedExe == "" {
		return ""
	}
	exeDir := filepath.Dir(resolvedExe)
	cands := []string{filepath.Join(exeDir, "inferyard")}
	if env.GOOS == "windows" {
		cands = []string{filepath.Join(exeDir, "bin", "inferyard.exe"), filepath.Join(exeDir, "inferyard.exe")}
	}
	for _, cand := range cands {
		st, statErr := os.Stat(cand)
		if statErr != nil || !st.Mode().IsRegular() || (env.GOOS != "windows" && st.Mode()&0o111 == 0) {
			continue
		}
		if resolved := evalSymlinksBestEffort(cand); resolved != "" && !sameCanonicalPath(resolved, resolvedExe, env.GOOS) {
			return resolved
		}
	}
	return ""
}

func isStudioBundledTarget(resolvedPath, goos string) bool {
	clean := strings.TrimSpace(resolvedPath)
	if clean == "" {
		return false
	}
	lower, base, dir := strings.ToLower(strings.ReplaceAll(clean, "\\", "/")), strings.ToLower(filepath.Base(clean)), filepath.Dir(clean)
	switch goos {
	case "darwin":
		return base == "inferyard" && (strings.HasSuffix(lower, "/inferyard studio.app/contents/macos/inferyard") ||
			strings.HasSuffix(lower, "/inferyard studio.app/contents/resources/bin/inferyard") || regularFileExists(filepath.Join(dir, "inferyard-studio")))
	case "windows":
		parent := filepath.Dir(dir)
		return base == "inferyard.exe" && (regularFileExists(filepath.Join(dir, "inferyard-studio.exe")) ||
			(strings.EqualFold(filepath.Base(dir), "bin") && parent != "" && parent != dir && regularFileExists(filepath.Join(parent, "inferyard-studio.exe"))))
	default:
		return base == "inferyard" && regularFileExists(filepath.Join(dir, "inferyard-studio"))
	}
}

func regularFileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func evalSymlinksBestEffort(p string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "" || clean == "." {
		return ""
	}
	if resolved, err := canonical(clean); err == nil && strings.TrimSpace(resolved) != "" {
		return filepath.Clean(resolved)
	}
	return clean
}

func canonicalPathKey(p, goos string) string {
	resolved := evalSymlinksBestEffort(p)
	if resolved == "" {
		return ""
	}
	if goos == "windows" {
		return strings.ToLower(normalizeWindowsPathEntry(resolved))
	}
	if len(resolved) > 1 {
		resolved = strings.TrimRight(resolved, "/")
	}
	return pickStr(goos == "darwin", strings.ToLower(resolved), resolved)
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
	sep := pickStr(goos == "windows", ";", ":")
	var out []string
	for part := range strings.SplitSeq(pathEnv, sep) {
		entry := strings.TrimSpace(strings.Trim(strings.TrimSpace(part), `"`))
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
		if rest, ok := strings.CutPrefix(dir, "~/"); ok {
			return filepath.Join(homeDir, rest)
		}
	}
	return dir
}

func mergeUnixPathLists(goos, homeDir string, lists ...string) string {
	seen, merged := map[string]bool{}, []string{}
	for _, list := range lists {
		for _, raw := range splitPathList(list, goos) {
			key := cmp.Or(canonicalPathKey(expandPathDir(raw, goos, homeDir), goos), raw)
			if !seen[key] {
				seen[key] = true
				merged = append(merged, raw)
			}
		}
	}
	return strings.Join(merged, ":")
}

func normalizeWindowsPathEntry(entry string) string {
	v := strings.ReplaceAll(strings.TrimSpace(strings.Trim(strings.TrimSpace(entry), `"`)), "/", `\`)
	for len(v) > 1 && strings.HasSuffix(v, `\`) && !(len(v) == 3 && v[1] == ':') {
		v = v[:len(v)-1]
	}
	return v
}

func mergeWindowsUserPath(existing, targetDir string) (string, bool) {
	normTarget := normalizeWindowsPathEntry(targetDir)
	if normTarget == "" {
		return existing, false
	}
	var cleaned []string
	for p := range strings.SplitSeq(existing, ";") {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			if strings.EqualFold(normalizeWindowsPathEntry(trimmed), normTarget) {
				return existing, false
			}
			cleaned = append(cleaned, trimmed)
		}
	}
	return strings.Join(append(cleaned, normTarget), ";"), true
}

func probeExternalCLIVersion(ctx context.Context, binPath string) string {
	if strings.TrimSpace(binPath) == "" {
		return ""
	}
	probeCtx, cancel := context.WithTimeout(cmp.Or(ctx, context.Background()), 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binPath, "--version")
	cmd.WaitDelay = 500 * time.Millisecond
	var out bytes.Buffer
	cmd.Stdout = &out
	if cmd.Run() != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.ReplaceAll(strings.TrimSpace(out.String()), "\r", "\n"), "\n")
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.EqualFold(strings.TrimSuffix(fields[0], ".exe"), "inferyard") {
		return ""
	}
	ver := strings.TrimPrefix(strings.TrimSpace(fields[1]), "v")
	return pickStr(ver != "" && !strings.ContainsAny(ver, "\r\n\t "), ver, "")
}
