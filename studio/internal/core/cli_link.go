package core

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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
	ShellEnv       func() string
	EnvLookup      func(string) (string, bool)
	ProbeShellPath func(context.Context) string
}

type resolvedCLILinkEnv struct {
	goos            string
	executablePath  func() (string, error)
	pathEnv         func() string
	homeDir         func() (string, error)
	localAppData    func() string
	probeVersion    func(ctx context.Context, binPath string) string
	readUserPath    func() (string, bool, error)
	writeUserPath   func(string) error
	shellEnv        func() string
	envLookup       func(string) (string, bool)
	probeShellPath  func(context.Context) string
	shellOverridden bool
}

func (e resolvedCLILinkEnv) lookupEnv(key string) (string, bool) {
	if e.envLookup == nil {
		return "", false
	}
	return e.envLookup(key)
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
		shellEnv:       func() string { return os.Getenv("SHELL") },
		envLookup:      os.LookupEnv,
	}
	if override == nil {
		captured := env
		env.probeShellPath = func(ctx context.Context) string {
			return probePlatformShellPath(ctx, captured)
		}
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
		if override.EnvLookup == nil {
			env.envLookup = func(string) (string, bool) { return "", false }
		}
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
	if override.ShellEnv != nil {
		env.shellEnv = override.ShellEnv
		env.shellOverridden = true
	} else if override.HomeDir != nil || override.PathEnv != nil {
		env.shellEnv = func() string { return "" }
		env.shellOverridden = true
	}
	if override.EnvLookup != nil {
		env.envLookup = override.EnvLookup
	}
	switch {
	case override.ProbeShellPath != nil:
		env.probeShellPath = override.ProbeShellPath
	case override.PathEnv != nil:
		env.probeShellPath = nil
	default:
		captured := env
		env.probeShellPath = func(ctx context.Context) string {
			return probePlatformShellPath(ctx, captured)
		}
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
