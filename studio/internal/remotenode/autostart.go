package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"inferyard/studio/internal/core/proctree"
)

const (
	LaunchAgentLabel        = "io.inferyard.agent"
	LaunchAgentFilename     = "io.inferyard.agent.plist"
	SystemdUnitFilename     = "inferyard-agent.service"
	FallbackScriptFilename  = "start-agent.sh"
	WindowsRunKeyDefault    = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	WindowsRunValue         = "InferYardAgent"
	AutostartMarkerFilename = "autostart.json"
	AgentPIDFilename        = "agent.pid"
	WindowsRunKeyEnvVar     = "INFERYARD_WINDOWS_RUN_KEY"
	AutostartNoSpawnEnvVar  = "INFERYARD_AUTOSTART_NO_SPAWN"

	autostartCmdTimeout = 30 * time.Second
	agentPIDStopTimeout = 2 * time.Second
)

// AutostartInstallOptions configures AutostartManager.Install.
type AutostartInstallOptions struct {
	Activate bool
	Command  []string
	NoSpawn  bool
}

// AutostartResult describes an installed per-user autostart entry.
type AutostartResult struct {
	Mode    string   `json:"mode"`
	Path    string   `json:"path,omitempty"`
	Key     string   `json:"key,omitempty"`
	Value   string   `json:"value,omitempty"`
	Command []string `json:"command,omitempty"`
	PID     *int     `json:"pid,omitempty"`
}

// AutostartUninstallResult describes an autostart uninstall outcome.
type AutostartUninstallResult struct {
	Removed bool   `json:"removed"`
	Path    string `json:"path,omitempty"`
}

// AutostartManager manages per-user autostart manifests across macOS, Linux, and Windows.
type AutostartManager struct {
	StateDir    string
	GOOS        string
	Runner      CommandRunner
	Directories map[string]string
	RegistryKey string
	Spawner     func(stateDir string, command []string) (int, error)
	UID         *int
	HasSystemd  *bool
}

// NewAutostartManager constructs an AutostartManager targeting the current OS.
func NewAutostartManager(stateDir string) *AutostartManager {
	return &AutostartManager{
		StateDir: stateDir,
		GOOS:     runtime.GOOS,
	}
}

// WriteAutostartMarker persists the autostart configuration into remote-agent.db's
// agent_config_kv table (replacing legacy autostart.json).
func WriteAutostartMarker(stateDir string, result AutostartResult) error {
	resolved, err := ResolveStateDir(stateDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(resolved, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return withEphemeralAgentDB(resolved, true, func(db *agentDB) error {
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return db.SetConfigKV(ctx, kvKeyAutostart, string(raw))
	})
}

func readAutostartMarkerMap(ref *agentDBRef, stateDir string) (map[string]any, bool) {
	var doc map[string]any
	foundInDB := false
	_ = withAgentDB(ref, stateDir, false, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		raw, ok, err := db.GetConfigKV(ctx, kvKeyAutostart)
		if err != nil || !ok {
			return nil
		}
		var parsed map[string]any
		if json.Unmarshal([]byte(raw), &parsed) == nil && len(parsed) > 0 {
			doc = parsed
			foundInDB = true
		}
		return nil
	})
	if foundInDB {
		return doc, true
	}
	legacyPath := filepath.Join(stateDir, AutostartMarkerFilename)
	if !isPlainRegularFile(legacyPath) {
		return nil, false
	}
	legacyDoc, err := readExistingJSONMap(legacyPath)
	if err != nil || len(legacyDoc) == 0 {
		return nil, false
	}
	if raw, mErr := json.Marshal(legacyDoc); mErr == nil {
		_ = withAgentDB(ref, stateDir, true, func(db *agentDB) error {
			if db == nil {
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
			defer cancel()
			return db.ImportConfigKVIfAbsent(ctx, kvKeyAutostart, string(raw))
		})
	}
	return legacyDoc, true
}

func (m *AutostartManager) targetGOOS() string {
	if trimmed := strings.ToLower(strings.TrimSpace(m.GOOS)); trimmed != "" {
		return trimmed
	}
	return runtime.GOOS
}

func (m *AutostartManager) effectiveUID() int {
	if m.UID != nil {
		return *m.UID
	}
	return currentUID()
}

func (m *AutostartManager) runCommand(ctx context.Context, argv []string) error {
	runner := m.Runner
	if runner == nil {
		runner = defaultCommandRunner
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, autostartCmdTimeout)
	defer cancel()
	_, err := runner(cmdCtx, argv)
	return err
}

func (m *AutostartManager) directory(key, fallback string) string {
	if m.Directories != nil {
		if dir := strings.TrimSpace(m.Directories[key]); dir != "" {
			return dir
		}
	}
	return fallback
}

func (m *AutostartManager) darwinPlistPath() (string, error) {
	if m.Directories != nil && strings.TrimSpace(m.Directories["launch_agents"]) != "" {
		return filepath.Join(strings.TrimSpace(m.Directories["launch_agents"]), LaunchAgentFilename), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", LaunchAgentFilename), nil
}

func (m *AutostartManager) linuxPaths(resolvedStateDir string) (string, string, error) {
	sdDir := ""
	if m.Directories != nil {
		sdDir = strings.TrimSpace(m.Directories["systemd"])
	}
	if sdDir == "" {
		xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
		if xdg == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", "", err
			}
			xdg = filepath.Join(home, ".config")
		}
		sdDir = filepath.Join(xdg, "systemd", "user")
	}
	fbDir := m.directory("fallback", resolvedStateDir)
	return filepath.Join(sdDir, SystemdUnitFilename), filepath.Join(fbDir, FallbackScriptFilename), nil
}

func (m *AutostartManager) hasSystemd() bool {
	if m.HasSystemd != nil {
		return *m.HasSystemd
	}
	if m.Directories != nil && strings.TrimSpace(m.Directories["systemd"]) != "" {
		return true
	}
	if len(m.Directories) > 0 {
		return false
	}
	if !isExistingDir("/run/systemd/system") {
		return false
	}
	_, err := exec.LookPath("systemctl")
	return err == nil
}

// Install writes and optionally activates the per-user autostart entry.
func (m *AutostartManager) Install(
	ctx context.Context, opts AutostartInstallOptions,
) (AutostartResult, error) {
	stateDir, err := ResolveStateDir(m.StateDir)
	if err != nil {
		return AutostartResult{}, err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return AutostartResult{}, err
	}
	argv, err := resolveAutostartCommand(stateDir, opts.Command)
	if err != nil {
		return AutostartResult{}, err
	}
	switch m.targetGOOS() {
	case "darwin":
		return m.installDarwin(ctx, stateDir, argv, opts.Activate)
	case "linux":
		return m.installLinux(ctx, stateDir, argv, opts.Activate)
	case "windows":
		return m.installWindows(ctx, stateDir, argv, opts)
	default:
		return AutostartResult{}, errors.New("unsupported autostart platform")
	}
}

func (m *AutostartManager) installDarwin(
	ctx context.Context, stateDir string, argv []string, activate bool,
) (AutostartResult, error) {
	path, err := m.darwinPlistPath()
	if err != nil {
		return AutostartResult{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return AutostartResult{}, err
	}
	plist, err := RenderLaunchAgentPlist(stateDir, argv)
	if err != nil {
		return AutostartResult{}, err
	}
	if err := writeAtomicPrivateBytes(path, plist, 0o644); err != nil {
		return AutostartResult{}, err
	}
	if activate {
		domain := fmt.Sprintf("gui/%d", m.effectiveUID())
		_ = m.runCommand(ctx, []string{"launchctl", "bootout", domain, path})
		if err := m.runCommand(ctx, []string{"launchctl", "bootstrap", domain, path}); err != nil {
			return AutostartResult{}, err
		}
	}
	return AutostartResult{Mode: "launch_agent", Path: path}, nil
}

func (m *AutostartManager) installLinux(
	ctx context.Context, stateDir string, argv []string, activate bool,
) (AutostartResult, error) {
	servicePath, scriptPath, err := m.linuxPaths(stateDir)
	if err != nil {
		return AutostartResult{}, err
	}
	if m.hasSystemd() {
		res, ok, sdErr := m.tryInstallSystemd(ctx, stateDir, servicePath, argv, activate)
		if sdErr != nil {
			return AutostartResult{}, sdErr
		}
		if ok {
			return res, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(scriptPath), 0o700); err != nil {
		return AutostartResult{}, err
	}
	script, err := RenderFallbackScript(stateDir, argv)
	if err != nil {
		return AutostartResult{}, err
	}
	if err := writeAtomicPrivateBytes(scriptPath, []byte(script), 0o700); err != nil {
		return AutostartResult{}, err
	}
	if activate {
		stopBackgroundAgentPID(ctx, stateDir)
		if err := m.runCommand(ctx, []string{scriptPath}); err != nil {
			return AutostartResult{}, err
		}
	}
	return AutostartResult{Mode: "background_script", Path: scriptPath}, nil
}

func (m *AutostartManager) tryInstallSystemd(
	ctx context.Context, stateDir, servicePath string, argv []string, activate bool,
) (AutostartResult, bool, error) {
	if err := os.MkdirAll(filepath.Dir(servicePath), 0o755); err != nil {
		return AutostartResult{}, false, err
	}
	unit, err := RenderSystemdUnit(stateDir, argv)
	if err != nil {
		return AutostartResult{}, false, err
	}
	if err := writeAtomicPrivateBytes(servicePath, []byte(unit), 0o644); err != nil {
		return AutostartResult{}, false, err
	}
	if !activate {
		return AutostartResult{Mode: "systemd_user", Path: servicePath}, true, nil
	}
	unitName := filepath.Base(servicePath)
	if err := m.runCommand(ctx, []string{"systemctl", "--user", "daemon-reload"}); err != nil {
		return m.handleSystemdActivateError(servicePath, err)
	}
	if err := m.runCommand(ctx, []string{"systemctl", "--user", "enable", unitName}); err != nil {
		return m.handleSystemdActivateError(servicePath, err)
	}
	if err := m.runCommand(ctx, []string{"systemctl", "--user", "restart", unitName}); err != nil {
		return m.handleSystemdActivateError(servicePath, err)
	}
	return AutostartResult{Mode: "systemd_user", Path: servicePath}, true, nil
}

func (m *AutostartManager) handleSystemdActivateError(
	servicePath string, err error,
) (AutostartResult, bool, error) {
	if len(m.Directories) > 0 {
		return AutostartResult{}, false, err
	}
	_ = os.Remove(servicePath)
	return AutostartResult{}, false, nil
}

func (m *AutostartManager) installWindows(
	ctx context.Context, stateDir string, argv []string, opts AutostartInstallOptions,
) (AutostartResult, error) {
	key := WindowsRunKey(m.RegistryKey)
	regCmd, err := WindowsRunCommand(stateDir, key, argv)
	if err != nil {
		return AutostartResult{}, err
	}
	var pidPtr *int
	if opts.Activate {
		if err := m.runCommand(ctx, regCmd); err != nil {
			return AutostartResult{}, err
		}
		if !opts.NoSpawn && os.Getenv(AutostartNoSpawnEnvVar) != "1" {
			pid, err := m.spawnWindowsAgent(ctx, stateDir, argv)
			if err != nil {
				return AutostartResult{}, err
			}
			if pid > 0 {
				pidPtr = &pid
			}
		}
	}
	return AutostartResult{
		Mode:    "registry_run",
		Key:     key,
		Value:   WindowsRunValue,
		Command: regCmd,
		PID:     pidPtr,
	}, nil
}

func (m *AutostartManager) spawnWindowsAgent(
	ctx context.Context, stateDir string, argv []string,
) (int, error) {
	if m.Spawner != nil {
		return m.Spawner(stateDir, argv)
	}
	if m.Runner == nil && runtime.GOOS == "windows" {
		stopBackgroundAgentPID(ctx, stateDir)
		return startWindowsBackgroundAgent(stateDir, argv)
	}
	return 0, nil
}

// Uninstall removes the per-user autostart manifest, stops any managed background
// process when activate is true, and removes autostart.json.
func (m *AutostartManager) Uninstall(
	ctx context.Context, activate bool,
) (AutostartUninstallResult, error) {
	stateDir, err := ResolveStateDir(m.StateDir)
	if err != nil {
		return AutostartUninstallResult{}, err
	}
	var manifestPath string
	switch m.targetGOOS() {
	case "darwin":
		manifestPath, err = m.uninstallDarwin(ctx, activate)
	case "linux":
		manifestPath, err = m.uninstallLinux(ctx, stateDir, activate)
	case "windows":
		err = m.uninstallWindows(ctx, stateDir, activate)
	default:
		return AutostartUninstallResult{}, errors.New("unsupported autostart platform")
	}
	if err != nil {
		return AutostartUninstallResult{}, err
	}
	_ = withEphemeralAgentDB(stateDir, false, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		c, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return db.DeleteConfigKV(c, kvKeyAutostart)
	})
	_ = os.Remove(filepath.Join(stateDir, AutostartMarkerFilename))
	return AutostartUninstallResult{Removed: true, Path: manifestPath}, nil
}

func (m *AutostartManager) uninstallDarwin(ctx context.Context, activate bool) (string, error) {
	path, err := m.darwinPlistPath()
	if err != nil {
		return "", err
	}
	if activate {
		if _, statErr := os.Lstat(path); statErr == nil {
			domain := fmt.Sprintf("gui/%d", m.effectiveUID())
			_ = m.runCommand(ctx, []string{"launchctl", "bootout", domain, path})
		}
	}
	_ = os.Remove(path)
	return path, nil
}

func (m *AutostartManager) uninstallLinux(
	ctx context.Context, stateDir string, activate bool,
) (string, error) {
	servicePath, scriptPath, err := m.linuxPaths(stateDir)
	if err != nil {
		return "", err
	}
	if activate {
		if _, statErr := os.Lstat(servicePath); statErr == nil {
			_ = m.runCommand(ctx, []string{"systemctl", "--user", "disable", "--now", filepath.Base(servicePath)})
		}
		stopBackgroundAgentPID(ctx, stateDir)
	}
	_ = os.Remove(servicePath)
	_ = os.Remove(scriptPath)
	return servicePath, nil
}

func (m *AutostartManager) uninstallWindows(
	ctx context.Context, stateDir string, activate bool,
) error {
	key := WindowsRunKey(m.RegistryKey)
	if activate {
		_ = m.runCommand(ctx, []string{"reg", "delete", key, "/v", WindowsRunValue, "/f"})
		if runtime.GOOS == "windows" {
			stopBackgroundAgentPID(ctx, stateDir)
		} else {
			_ = os.Remove(filepath.Join(stateDir, AgentPIDFilename))
		}
	}
	return nil
}

func readAgentPIDIdentity(pidPath string) (proctree.Identity, bool) {
	info, err := os.Lstat(pidPath)
	if err != nil || isLinkOrReparse(info) || !info.Mode().IsRegular() {
		return proctree.Identity{}, false
	}
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		return proctree.Identity{}, false
	}
	return parseAgentPIDJSON(raw, int64(os.Getpid()))
}

func parseAgentPIDJSON(raw []byte, selfPID int64) (proctree.Identity, bool) {
	var doc struct {
		PID        int64 `json:"pid"`
		StartTicks int64 `json:"start_ticks"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return proctree.Identity{}, false
	}
	if doc.PID <= 1 || doc.PID == selfPID || doc.StartTicks <= 0 {
		return proctree.Identity{}, false
	}
	return proctree.Identity{PID: doc.PID, StartTicks: doc.StartTicks}, true
}

func stopBackgroundAgentPID(ctx context.Context, stateDir string) {
	pidPath := filepath.Join(stateDir, AgentPIDFilename)
	if _, err := os.Lstat(pidPath); errors.Is(err, os.ErrNotExist) {
		return
	}
	if id, ok := readAgentPIDIdentity(pidPath); ok {
		store := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir})
		_ = store.terminateVerifiedProcess(ctx, id.PID, id.StartTicks, agentPIDStopTimeout)
	}
	_ = os.Remove(pidPath)
}
