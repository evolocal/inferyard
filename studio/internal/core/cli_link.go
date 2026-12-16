package core

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// CLILinkState describes how Studio's bundled inferyard CLI relates to PATH.
type CLILinkState string

const (
	CLILinkNotBundled      CLILinkState = "not_bundled"        // dev build without bundled CLI
	CLILinkLinked          CLILinkState = "linked"             // managed link active & first on PATH
	CLILinkLinkedNotInPATH CLILinkState = "linked_not_in_path" // link points to bundled CLI, but dir not in PATH
	CLILinkNotInstalled    CLILinkState = "not_installed"      // bundled CLI exists, canonical link absent
	CLILinkStaleLink       CLILinkState = "stale_link"         // canonical symlink points to old/moved/broken Studio bundle
	CLILinkConflict        CLILinkState = "conflict"           // standalone binary or shadowing copy on PATH
)

// CLIConflictEntry identifies an inferyard executable that shadows or duplicates
// Studio's bundled CLI.
type CLIConflictEntry struct {
	Path         string `json:"path"`
	ResolvedPath string `json:"resolved_path,omitempty"`
	Kind         string `json:"kind"` // "standalone", "other_studio", "custom"
	CanTakeover  bool   `json:"can_takeover"`
}

// CLILinkStatus reports the current bundled CLI link status and PATH conflicts.
type CLILinkStatus struct {
	State          CLILinkState       `json:"state"`
	BundledPath    string             `json:"bundled_path,omitempty"`
	LinkPath       string             `json:"link_path,omitempty"`
	ActivePath     string             `json:"active_path,omitempty"`
	ActiveVersion  string             `json:"active_version,omitempty"`
	InPATH         bool               `json:"in_path"`
	Conflicts      []CLIConflictEntry `json:"conflicts,omitempty"`
	PathExportHint string             `json:"path_export_hint,omitempty"`
}

// CLILinkEnv overrides platform/environment lookups for deterministic tests.
type CLILinkEnv struct {
	GOOS           string
	ExecutablePath func() (string, error)
	PathEnv        func() string
	HomeDir        func() (string, error)
	LocalAppData   func() string
	ProbeVersion   func(ctx context.Context, binPath string) string
	ReadUserPath   func() (string, bool, error)
	WriteUserPath  func(string) error
}

type resolvedCLILinkEnv struct {
	goos           string
	executablePath func() (string, error)
	pathEnv        func() string
	homeDir        func() (string, error)
	localAppData   func() string
	probeVersion   func(ctx context.Context, binPath string) string
	readUserPath   func() (string, bool, error)
	writeUserPath  func(string) error
}

var (
	cliLinkEnvMu   sync.RWMutex
	cliLinkEnvTest *CLILinkEnv
)

// SetTestCLILinkEnv overrides environment hooks for CLILinkStatus / InstallCLILink / RepairCLILinkIfNeeded in tests.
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
	return func() {
		cliLinkEnvMu.Lock()
		cliLinkEnvTest = prev
		cliLinkEnvMu.Unlock()
	}
}

func currentCLILinkEnv() resolvedCLILinkEnv {
	cliLinkEnvMu.RLock()
	override := cliLinkEnvTest
	cliLinkEnvMu.RUnlock()

	env := resolvedCLILinkEnv{
		goos:           runtime.GOOS,
		executablePath: os.Executable,
		pathEnv:        func() string { return os.Getenv("PATH") },
		homeDir:        os.UserHomeDir,
		localAppData:   func() string { return os.Getenv("LOCALAPPDATA") },
		probeVersion:   probeExternalCLIVersion,
		readUserPath:   readPlatformUserPath,
		writeUserPath:  writePlatformUserPath,
	}
	if override == nil {
		return env
	}
	if strings.TrimSpace(override.GOOS) != "" {
		env.goos = strings.TrimSpace(override.GOOS)
	}
	if override.ExecutablePath != nil {
		env.executablePath = override.ExecutablePath
	}
	if override.PathEnv != nil {
		env.pathEnv = override.PathEnv
	}
	if override.HomeDir != nil {
		env.homeDir = override.HomeDir
	}
	if override.LocalAppData != nil {
		env.localAppData = override.LocalAppData
	}
	if override.ProbeVersion != nil {
		env.probeVersion = override.ProbeVersion
	}
	if override.ReadUserPath != nil {
		env.readUserPath = override.ReadUserPath
	}
	if override.WriteUserPath != nil {
		env.writeUserPath = override.WriteUserPath
	}
	return env
}

// CLILinkStatus inspects the bundled CLI, canonical link location, and PATH conflicts.
func (s *Service) CLILinkStatus() CLILinkStatus {
	return inspectPlatformCLILink(currentCLILinkEnv())
}

// InstallCLILink links Studio's bundled CLI into the canonical PATH location
// when no conflicting file occupies the canonical target.
func (s *Service) InstallCLILink() (CLILinkStatus, *ApiError) {
	status, apiErr := installPlatformCLILink(currentCLILinkEnv())
	if apiErr == nil && s != nil && s.Bus != nil {
		_ = s.Bus.Publish("cli_link.updated", status)
	}
	return status, apiErr
}

// TakeoverStandaloneCLI replaces a confirmed canonical standalone inferyard binary
// with Studio's bundled CLI link.
func (s *Service) TakeoverStandaloneCLI() (CLILinkStatus, *ApiError) {
	status, apiErr := takeoverPlatformCLILink(currentCLILinkEnv())
	if apiErr == nil && s != nil && s.Bus != nil {
		_ = s.Bus.Publish("cli_link.updated", status)
	}
	return status, apiErr
}

// RepairCLILinkIfNeeded safely repairs a moved or dangling canonical symlink
// that already pointed to a Studio bundle without executing external PATH binaries.
func (s *Service) RepairCLILinkIfNeeded() bool {
	repaired, status := repairPlatformCLILinkIfNeeded(currentCLILinkEnv())
	if repaired && s != nil && s.Bus != nil {
		_ = s.Bus.Publish("cli_link.updated", status)
	}
	return repaired
}

// StartBackgroundCLILinkRepair runs RepairCLILinkIfNeeded asynchronously on startup.
func (s *Service) StartBackgroundCLILinkRepair() {
	if s == nil {
		return
	}
	s.goPostSetup(func(context.Context) {
		s.RepairCLILinkIfNeeded()
	})
}

func findBundledCLI(env resolvedCLILinkEnv) string {
	exePath, err := env.executablePath()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return ""
	}
	resolvedExe := evalSymlinksBestEffort(exePath)
	if resolvedExe == "" {
		return ""
	}
	exeDir := filepath.Dir(resolvedExe)
	var candidates []string
	if env.goos == "windows" {
		candidates = []string{
			filepath.Join(exeDir, "bin", "inferyard.exe"),
			filepath.Join(exeDir, "inferyard.exe"),
		}
	} else {
		candidates = []string{
			filepath.Join(exeDir, "inferyard"),
		}
	}
	for _, cand := range candidates {
		st, statErr := os.Stat(cand)
		if statErr != nil || !st.Mode().IsRegular() {
			continue
		}
		if env.goos != "windows" && st.Mode()&0o111 == 0 {
			continue
		}
		resolved := evalSymlinksBestEffort(cand)
		if resolved == "" || sameCanonicalPath(resolved, resolvedExe, env.goos) {
			continue
		}
		return resolved
	}
	return ""
}

func isStudioBundledTarget(resolvedPath, goos string) bool {
	clean := strings.TrimSpace(resolvedPath)
	if clean == "" {
		return false
	}
	slash := strings.ReplaceAll(clean, "\\", "/")
	lower := strings.ToLower(slash)
	base := strings.ToLower(filepath.Base(clean))
	dir := filepath.Dir(clean)
	switch goos {
	case "darwin":
		if base != "inferyard" {
			return false
		}
		if strings.HasSuffix(lower, "/inferyard studio.app/contents/macos/inferyard") ||
			strings.HasSuffix(lower, "/inferyard studio.app/contents/resources/bin/inferyard") {
			return true
		}
		return regularFileExists(filepath.Join(dir, "inferyard-studio"))
	case "windows":
		if base != "inferyard.exe" {
			return false
		}
		if regularFileExists(filepath.Join(dir, "inferyard-studio.exe")) {
			return true
		}
		if strings.EqualFold(filepath.Base(dir), "bin") {
			parent := filepath.Dir(dir)
			return parent != "" && parent != dir && regularFileExists(filepath.Join(parent, "inferyard-studio.exe"))
		}
		return false
	default:
		if base != "inferyard" {
			return false
		}
		return regularFileExists(filepath.Join(dir, "inferyard-studio"))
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
