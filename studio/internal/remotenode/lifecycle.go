package remotenode

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"inferyard/internal/provisioning"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/remote"
)

const (
	LaunchAgentLabel                    = "io.inferyard.agent"
	LaunchAgentFilename                 = "io.inferyard.agent.plist"
	SystemdUnitFilename                 = "inferyard-agent.service"
	FallbackScriptFilename              = "start-agent.sh"
	WindowsRunKeyDefault                = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	WindowsRunValue                     = "InferYardAgent"
	AutostartMarkerFilename             = "autostart.json"
	AgentPIDFilename                    = "agent.pid"
	WindowsRunKeyEnvVar                 = "INFERYARD_WINDOWS_RUN_KEY"
	AutostartNoSpawnEnvVar              = "INFERYARD_AUTOSTART_NO_SPAWN"
	officialPrimaryReleaseBaseURL       = "https://updates.evolocal.ai/releases"
	officialReleaseBaseURL              = "https://github.com/evolocal/inferyard/releases/download"
	maxUpgradeBinaryBytes         int64 = 256 * 1024 * 1024
)

// SupportedInferyarddTargets lists all release (GOOS, GOARCH) pairs published for inferyardd.
var SupportedInferyarddTargets = [][2]string{
	{"darwin", "arm64"},
	{"darwin", "amd64"},
	{"linux", "amd64"},
	{"linux", "arm64"},
	{"windows", "amd64"},
}

const (
)

var (
	upgradeSemverRE     = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	sha256LineRE        = regexp.MustCompile(`^([0-9a-fA-F]{64})\s+\*?(\S+)$`)
	trustedUpgradeHosts = map[string]struct{}{
		"updates.evolocal.ai": {}, "github.com": {}, "api.github.com": {},
		"objects.githubusercontent.com": {}, "release-assets.githubusercontent.com": {}, "github-releases.githubusercontent.com": {},
	}
	userBinSymlinkSeq atomic.Uint64
)

type AutostartInstallOptions struct {
	Activate bool
	Command  []string
	NoSpawn  bool
}

type AutostartResult struct {
	Mode    string   `json:"mode"`
	Path    string   `json:"path,omitempty"`
	Key     string   `json:"key,omitempty"`
	Value   string   `json:"value,omitempty"`
	Command []string `json:"command,omitempty"`
	PID     *int     `json:"pid,omitempty"`
}

type AutostartUninstallResult struct {
	Removed bool   `json:"removed"`
	Path    string `json:"path,omitempty"`
}

type AutostartManager struct {
	StateDir, GOOS, RegistryKey string
	Runner                      CommandRunner
	Directories                 map[string]string
	Spawner                     func(stateDir string, command []string) (int, error)
	UID                         *int
	HasSystemd                  *bool
}

func NewAutostartManager(stateDir string) *AutostartManager {
	return &AutostartManager{StateDir: stateDir, GOOS: runtime.GOOS}
}

func WriteAutostartMarker(stateDir string, result AutostartResult) error {
	resolved, err := ResolveStateDir(stateDir)
	if err != nil || os.MkdirAll(resolved, 0o700) != nil {
		return cmp.Or(err, errors.New("mkdir state dir failed"))
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return withAgentDBCtx(nil, resolved, true, func(ctx context.Context, db *agentDB) error {
		return db.SetConfigKV(ctx, kvKeyAutostart, string(raw))
	})
}

func readAutostartMarkerMap(ref *agentDBRef, stateDir string) (map[string]any, bool) {
	raw, ok := getConfigKV(ref, stateDir, kvKeyAutostart)
	var doc map[string]any
	return doc, ok && json.Unmarshal([]byte(raw), &doc) == nil && len(doc) > 0
}

func (m *AutostartManager) runCommand(ctx context.Context, argv []string) error {
	runner := m.Runner
	if runner == nil {
		runner = defaultCommandRunner
	}
	cCtx, cancel := context.WithTimeout(cmp.Or(ctx, context.Background()), 30*time.Second)
	defer cancel()
	_, err := runner(cCtx, argv)
	return err
}

func (m *AutostartManager) autostartPaths(stateDir string) (plist, unit, script string, err error) {
	if d := strings.TrimSpace(m.Directories["launch_agents"]); d != "" {
		plist = filepath.Join(d, LaunchAgentFilename)
	} else if home, hErr := os.UserHomeDir(); hErr == nil {
		plist = filepath.Join(home, "Library", "LaunchAgents", LaunchAgentFilename)
	} else if cmp.Or(strings.ToLower(strings.TrimSpace(m.GOOS)), runtime.GOOS) == "darwin" {
		return "", "", "", hErr
	}
	sdDir := strings.TrimSpace(m.Directories["systemd"])
	if sdDir == "" {
		xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
		if xdg == "" {
			if home, hErr := os.UserHomeDir(); hErr == nil {
				xdg = filepath.Join(home, ".config")
			} else if cmp.Or(strings.ToLower(strings.TrimSpace(m.GOOS)), runtime.GOOS) == "linux" {
				return "", "", "", hErr
			}
		}
		sdDir = filepath.Join(xdg, "systemd", "user")
	}
	return plist, filepath.Join(sdDir, SystemdUnitFilename), filepath.Join(cmp.Or(strings.TrimSpace(m.Directories["fallback"]), stateDir), FallbackScriptFilename), nil
}

func (m *AutostartManager) Install(ctx context.Context, opts AutostartInstallOptions) (AutostartResult, error) {
	stateDir, err := ResolveStateDir(m.StateDir)
	if err != nil || os.MkdirAll(stateDir, 0o700) != nil {
		return AutostartResult{}, cmp.Or(err, errors.New("mkdir state dir failed"))
	}
	argv, err := resolveAutostartCommand(stateDir, opts.Command)
	if err != nil {
		return AutostartResult{}, err
	}
	plistPath, servicePath, scriptPath, err := m.autostartPaths(stateDir)
	if err != nil {
		return AutostartResult{}, err
	}
	uid := currentUID()
	if m.UID != nil {
		uid = *m.UID
	}
	writeChecked := func(p string, data []byte, dm, fm os.FileMode) error {
		if err := os.MkdirAll(filepath.Dir(p), dm); err != nil {
			return err
		}
		return writeAtomicPrivateFile(p, data, fm)
	}
	switch cmp.Or(strings.ToLower(strings.TrimSpace(m.GOOS)), runtime.GOOS) {
	case "darwin":
		plist, err := RenderLaunchAgentPlist(stateDir, argv)
		if err != nil || writeChecked(plistPath, plist, 0o755, 0o644) != nil {
			return AutostartResult{}, cmp.Or(err, errors.New("write launch agent plist failed"))
		}
		if opts.Activate {
			domain := fmt.Sprintf("gui/%d", uid)
			_ = m.runCommand(ctx, []string{"launchctl", "bootout", domain, plistPath})
			if err := m.runCommand(ctx, []string{"launchctl", "bootstrap", domain, plistPath}); err != nil {
				return AutostartResult{}, err
			}
		}
		return AutostartResult{Mode: "launch_agent", Path: plistPath}, nil
	case "linux":
		hasSD := (m.HasSystemd != nil && *m.HasSystemd) ||
			(m.HasSystemd == nil && (strings.TrimSpace(m.Directories["systemd"]) != "" || (len(m.Directories) == 0 && isExistingDir("/run/systemd/system") && func() bool { _, e := exec.LookPath("systemctl"); return e == nil }())))
		if hasSD {
			unit, err := RenderSystemdUnit(stateDir, argv)
			if err != nil || writeChecked(servicePath, []byte(unit), 0o755, 0o644) != nil {
				return AutostartResult{}, cmp.Or(err, errors.New("write systemd unit failed"))
			}
			if !opts.Activate {
				return AutostartResult{Mode: "systemd_user", Path: servicePath}, nil
			}
			unitName := filepath.Base(servicePath)
			var sdErr error
			for _, cmd := range [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", unitName}, {"systemctl", "--user", "restart", unitName}} {
				if sdErr = m.runCommand(ctx, cmd); sdErr != nil {
					break
				}
			}
			if sdErr == nil {
				return AutostartResult{Mode: "systemd_user", Path: servicePath}, nil
			}
			if len(m.Directories) > 0 {
				return AutostartResult{}, sdErr
			}
			_ = os.Remove(servicePath)
		}
		script, err := RenderFallbackScript(stateDir, argv)
		if err != nil || writeChecked(scriptPath, []byte(script), 0o700, 0o700) != nil {
			return AutostartResult{}, cmp.Or(err, errors.New("write fallback script failed"))
		}
		if opts.Activate {
			stopBackgroundAgentPID(ctx, stateDir)
			if err := m.runCommand(ctx, []string{scriptPath}); err != nil {
				return AutostartResult{}, err
			}
		}
		return AutostartResult{Mode: "background_script", Path: scriptPath}, nil
	case "windows":
		key := cmp.Or(strings.TrimSpace(m.RegistryKey), strings.TrimSpace(os.Getenv(WindowsRunKeyEnvVar)), WindowsRunKeyDefault)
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
				var pid int
				if m.Spawner != nil {
					pid, err = m.Spawner(stateDir, argv)
				} else if m.Runner == nil && runtime.GOOS == "windows" {
					stopBackgroundAgentPID(ctx, stateDir)
					pid, err = startWindowsBackgroundAgent(stateDir, argv)
				}
				if err != nil {
					return AutostartResult{}, err
				}
				if pid > 0 {
					pidPtr = &pid
				}
			}
		}
		return AutostartResult{Mode: "registry_run", Key: key, Value: WindowsRunValue, Command: regCmd, PID: pidPtr}, nil
	default:
		return AutostartResult{}, errors.New("unsupported autostart platform")
	}
}

func (m *AutostartManager) Uninstall(ctx context.Context, activate bool) (AutostartUninstallResult, error) {
	stateDir, err := ResolveStateDir(m.StateDir)
	if err != nil {
		return AutostartUninstallResult{}, err
	}
	plistPath, servicePath, scriptPath, err := m.autostartPaths(stateDir)
	if err != nil {
		return AutostartUninstallResult{}, err
	}
	uid := currentUID()
	if m.UID != nil {
		uid = *m.UID
	}
	var manifestPath string
	switch cmp.Or(strings.ToLower(strings.TrimSpace(m.GOOS)), runtime.GOOS) {
	case "darwin":
		manifestPath = plistPath
		if activate {
			if _, sErr := os.Lstat(manifestPath); sErr == nil {
				_ = m.runCommand(ctx, []string{"launchctl", "bootout", fmt.Sprintf("gui/%d", uid), manifestPath})
			}
		}
		_ = os.Remove(manifestPath)
	case "linux":
		manifestPath = servicePath
		if activate {
			if _, sErr := os.Lstat(servicePath); sErr == nil {
				_ = m.runCommand(ctx, []string{"systemctl", "--user", "disable", "--now", filepath.Base(servicePath)})
			}
			stopBackgroundAgentPID(ctx, stateDir)
		}
		_ = os.Remove(servicePath)
		_ = os.Remove(scriptPath)
	case "windows":
		if activate {
			key := cmp.Or(strings.TrimSpace(m.RegistryKey), strings.TrimSpace(os.Getenv(WindowsRunKeyEnvVar)), WindowsRunKeyDefault)
			_ = m.runCommand(ctx, []string{"reg", "delete", key, "/v", WindowsRunValue, "/f"})
			if runtime.GOOS == "windows" {
				stopBackgroundAgentPID(ctx, stateDir)
			} else {
				_ = os.Remove(filepath.Join(stateDir, AgentPIDFilename))
			}
		}
	default:
		return AutostartUninstallResult{}, errors.New("unsupported autostart platform")
	}
	_ = withAgentDBCtx(nil, stateDir, false, func(c context.Context, db *agentDB) error {
		if db == nil {
			return nil
		}
		return db.execWrite(c, `DELETE FROM agent_config_kv WHERE key = ?;`, kvKeyAutostart)
	})
	_ = os.Remove(filepath.Join(stateDir, AutostartMarkerFilename))
	return AutostartUninstallResult{Removed: true, Path: manifestPath}, nil
}

func readAgentPIDIdentity(pidPath string) (proctree.Identity, bool) {
	raw, err := readRegularNoSymlink(pidPath)
	var doc struct {
		PID        int64 `json:"pid"`
		StartTicks int64 `json:"start_ticks"`
	}
	if err != nil || json.Unmarshal(raw, &doc) != nil || doc.PID <= 1 || doc.PID == int64(os.Getpid()) || doc.StartTicks <= 0 {
		return proctree.Identity{}, false
	}
	return proctree.Identity{PID: doc.PID, StartTicks: doc.StartTicks}, true
}

func stopBackgroundAgentPID(ctx context.Context, stateDir string) {
	pidPath := filepath.Join(stateDir, AgentPIDFilename)
	if id, ok := readAgentPIDIdentity(pidPath); ok {
		_ = NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir}).terminateVerifiedProcess(ctx, id.PID, id.StartTicks, 2*time.Second, nil)
	}
	_ = os.Remove(pidPath)
}

func resolveAutostartCommand(stateDir string, command []string) ([]string, error) {
	if len(command) == 0 {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("resolve inferyardd executable: %w", err)
		}
		command = []string{filepath.Clean(exe), "node", "connect", "--state-dir", stateDir}
	}
	for _, arg := range command {
		if arg == "" || strings.ContainsRune(arg, 0) {
			return nil, errors.New("invalid autostart command")
		}
	}
	return append([]string(nil), command...), nil
}

func RenderLaunchAgentPlist(stateDir string, command []string) ([]byte, error) {
	if stateDir == "" || strings.ContainsRune(stateDir, 0) {
		return nil, errors.New("invalid state directory for launch agent")
	}
	argv, err := resolveAutostartCommand(stateDir, command)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	esc := func(s string) { _ = xml.EscapeText(&b, []byte(s)) }
	kv := func(k, v string) {
		b.WriteString("\t<key>")
		esc(k)
		b.WriteString("</key>\n\t<string>")
		esc(v)
		b.WriteString("</string>\n")
	}
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\">\n<dict>\n")
	kv("Label", LaunchAgentLabel)
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, arg := range argv {
		b.WriteString("\t\t<string>")
		esc(arg)
		b.WriteString("</string>\n")
	}
	b.WriteString("\t</array>\n\t<key>RunAtLoad</key>\n\t<true/>\n\t<key>KeepAlive</key>\n\t<true/>\n")
	logPath := filepath.Join(stateDir, "agent.log")
	kv("ProcessType", "Background")
	kv("StandardOutPath", logPath)
	kv("StandardErrorPath", logPath)
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes(), nil
}

func RenderSystemdUnit(stateDir string, command []string) (string, error) {
	argv, err := resolveAutostartCommand(stateDir, command)
	if err != nil {
		return "", err
	}
	if stateDir == "" || strings.ContainsFunc(stateDir, func(r rune) bool { return r < 0x20 || r == 0x7f }) || strings.TrimSpace(stateDir) != stateDir || !strings.HasPrefix(stateDir, "/") {
		return "", errors.New("invalid systemd WorkingDirectory")
	}
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		if strings.ContainsAny(arg, "\r\n\x00") {
			return "", errors.New("invalid systemd ExecStart argument")
		}
		esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(arg)
		if i > 0 {
			esc = strings.ReplaceAll(esc, `$`, `$$`)
		}
		quoted[i] = `"` + esc + `"`
	}
	return "[Unit]\nDescription=InferYard Node Agent\nAfter=network-online.target\n\n[Service]\nType=simple\nKillMode=process\nExecStart=" +
		strings.Join(quoted, " ") + "\nRestart=on-failure\nRestartSec=5\nWorkingDirectory=" + strings.ReplaceAll(stateDir, `%`, `%%`) + "\n\n[Install]\nWantedBy=default.target\n", nil
}

func posixShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.ContainsFunc(s, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("_@%+=:,./-", r))
	}) {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

const fallbackScriptTemplate = `#!/bin/sh
set -eu
PID_FILE=%s
LOG_FILE=%s
_read_ticks() { case "${1:-}" in ''|*[!0-9]*) return 1;; esac; [ -r "/proc/$1/stat" ] || return 1; LC_ALL=C awk '{s=(NR==1?$0:s"\n"$0)} END{i=length(s);while(i>0&&substr(s,i,1)!=")")i--;if(i<=0)exit 1;n=split(substr(s,i+1),f);if(n<20||f[1]=="Z"||f[1]=="X"||f[20]!~/^[1-9][0-9]*$/)exit 1;print f[20]}' "/proc/$1/stat" 2>/dev/null; }
if [ ! -L "$PID_FILE" ] && [ -f "$PID_FILE" ]; then
  OLD_ID=$(LC_ALL=C awk '{s=s $0} END{p="";t="";if(match(s,/"pid"[ \t\r\n]*:[ \t\r\n]*[1-9][0-9]*[ \t\r\n]*[,}]/)){v=substr(s,RSTART,RLENGTH);sub(/^.*:[ \t\r\n]*/,"",v);sub(/[ \t\r\n]*[,}]$/,"",v);p=v}if(match(s,/"start_ticks"[ \t\r\n]*:[ \t\r\n]*[1-9][0-9]*[ \t\r\n]*[,}]/)){v=substr(s,RSTART,RLENGTH);sub(/^.*:[ \t\r\n]*/,"",v);sub(/[ \t\r\n]*[,}]$/,"",v);t=v}if(p!=""&&p+0>1&&t!="")print p,t}' "$PID_FILE" 2>/dev/null || true)
  if [ -n "$OLD_ID" ]; then LIVE_TICKS=$(_read_ticks "${OLD_ID%%%% *}" 2>/dev/null || true); [ -n "$LIVE_TICKS" ] && [ "$LIVE_TICKS" = "${OLD_ID#* }" ] && exit 0; fi
fi
nohup %s >> "$LOG_FILE" 2>&1 </dev/null &
CHILD_PID=$!; CHILD_TICKS=$(_read_ticks "$CHILD_PID" 2>/dev/null || true)
case "$CHILD_TICKS" in ''|0|*[!0-9]*) ;; *) if [ ! -L "$PID_FILE" ]; then umask 077; TMP_PID="${PID_FILE}.tmp.$$"; printf '{"pid":%%s,"start_ticks":%%s}\n' "$CHILD_PID" "$CHILD_TICKS" > "$TMP_PID"; mv -f "$TMP_PID" "$PID_FILE" || { rm -f "$TMP_PID"; exit 1; }; fi ;; esac
`

func RenderFallbackScript(stateDir string, command []string) (string, error) {
	argv, err := resolveAutostartCommand(stateDir, command)
	if err != nil {
		return "", err
	}
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = posixShellQuote(arg)
	}
	return fmt.Sprintf(fallbackScriptTemplate, posixShellQuote(filepath.Join(stateDir, AgentPIDFilename)), posixShellQuote(filepath.Join(stateDir, "agent.log")), strings.Join(quoted, " ")), nil
}

func WindowsRunCommand(stateDir, registryKey string, command []string) ([]string, error) {
	argv, err := resolveAutostartCommand(stateDir, command)
	if err != nil {
		return nil, err
	}
	key := cmp.Or(strings.TrimSpace(registryKey), strings.TrimSpace(os.Getenv(WindowsRunKeyEnvVar)), WindowsRunKeyDefault)
	if strings.ContainsAny(key, "\r\n\x00") {
		return nil, errors.New("invalid Windows registry key")
	}
	parts := make([]string, len(argv))
	for i, arg := range argv {
		if arg != "" && !strings.ContainsAny(arg, " \t\"") {
			parts[i] = arg
			continue
		}
		var b strings.Builder
		b.WriteByte('"')
		bs := 0
		for j := range len(arg) {
			switch arg[j] {
			case '\\':
				bs++
			case '"':
				b.WriteString(strings.Repeat(`\`, bs*2+1) + `"`)
				bs = 0
			default:
				b.WriteString(strings.Repeat(`\`, bs))
				b.WriteByte(arg[j])
				bs = 0
			}
		}
		parts[i] = b.String() + strings.Repeat(`\`, bs*2) + `"`
	}
	return []string{"reg", "add", key, "/v", WindowsRunValue, "/t", "REG_SZ", "/d", strings.Join(parts, " "), "/f"}, nil
}

// --- Single-hop self-upgrade & autostart handoff ---

type pendingAutostartHandoff struct{ mode, path string }

func (a *Agent) LastUpgradedProcess() (int64, int64) {
	return a.upgradedPID.Load(), a.upgradedStartTicks.Load()
}
func (a *Agent) rejectIfUpgrading() *remote.RPCError { return a.beginPrepGuard(nil) }
func (a *Agent) beginPrepGuard(counter *int) *remote.RPCError {
	a.upgradeMu.Lock()
	defer a.upgradeMu.Unlock()
	if a.upgrading {
		return &remote.RPCError{Code: "upgrade_in_progress", Message: "upgrade already in progress"}
	}
	if counter != nil {
		*counter++
	}
	return nil
}
func (a *Agent) endPrepGuard(counter *int) {
	a.upgradeMu.Lock()
	if *counter > 0 {
		*counter--
	}
	a.upgradeMu.Unlock()
}

func (a *Agent) handleNodeCLIUpgrade(ctx context.Context, rawParams json.RawMessage) (any, *remote.RPCError) {
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	rawVer, ok := params["version"].(string)
	ver := strings.TrimPrefix(strings.TrimSpace(rawVer), "v")
	if !ok || !upgradeSemverRE.MatchString(ver) {
		return nil, rpcErrInvalid("invalid version")
	}
	proxyOrigin := ""
	rawProxy := params["proxy_origin"]
	if rawProxy == nil {
		rawProxy = params["proxy"]
	}
	if rawProxy != nil && rawProxy != "" {
		if s, ok := rawProxy.(string); !ok {
			return nil, rpcErrInvalid("invalid proxy_origin")
		} else if norm, err := provisioning.ValidateProxyOrigin(s); err != nil {
			return nil, rpcErrInvalid("invalid proxy_origin")
		} else {
			proxyOrigin = norm
		}
	}
	a.upgradeMu.Lock()
	var busyErr *remote.RPCError
	switch {
	case a.jobsPreparing > 0 || a.hasActiveJobs():
		busyErr = &remote.RPCError{Code: "run_active", Message: "cannot upgrade while a benchmark job is active"}
	case a.downloadsPreparing > 0 || (a.downloads != nil && a.downloads.HasActive()):
		busyErr = &remote.RPCError{Code: "run_active", Message: "cannot upgrade while a download is active"}
	case a.upgrading:
		busyErr = &remote.RPCError{Code: "upgrade_in_progress", Message: "upgrade already in progress"}
	default:
		a.upgrading, a.pendingHandoff = true, nil
	}
	a.upgradeMu.Unlock()
	if busyErr != nil {
		return nil, busyErr
	}
	endUpgrade := func() { a.upgradeMu.Lock(); a.upgrading, a.pendingHandoff = false, nil; a.upgradeMu.Unlock() }
	succeeded := false
	defer func() {
		if !succeeded {
			endUpgrade()
		}
	}()
	binBytes, rpcErr := a.downloadVerifiedUpgradeBinary(ctx, ver, proxyOrigin)
	if rpcErr != nil {
		return nil, rpcErr
	}
	stagedBin, rpcErr := stageUpgradeBinary(a.creds.StateDir, ver, binBytes)
	if rpcErr != nil {
		return nil, rpcErr
	}
	refreshUserBinEntryBestEffort(a.creds.StateDir, stagedBin, binBytes, a.opts.UpgradeSkipHostRefresh)
	args := []string{"node", "connect", "--state-dir", a.creds.StateDir}
	if len(a.opts.HubAddrs) > 0 {
		for _, addr := range a.hubAddrs {
			args = append(args, "--hub", addr)
		}
	}
	a.refreshAutostartAndRecordHandoff(ctx, stagedBin, args)
	cmd := exec.Command(stagedBin, args...)
	cmd.Env, cmd.Stdin = os.Environ(), nil
	configureDetachedUpgradeCmd(cmd)
	if err := cmd.Start(); err != nil {
		return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	pid := int64(cmd.Process.Pid)
	a.upgradedPID.Store(pid)
	ticks, _ := proctree.StartTicks(pid)
	a.upgradedStartTicks.Store(max(ticks, 0))
	go func() {
		_ = cmd.Wait()
		if !a.superseded.Load() {
			endUpgrade()
		}
	}()
	succeeded = true
	return map[string]any{"state": "restarting", "version": ver}, nil
}

func (a *Agent) downloadVerifiedUpgradeBinary(ctx context.Context, ver, proxyOrigin string) ([]byte, *remote.RPCError) {
	assetName := fmt.Sprintf("inferyardd-v%s-%s-%s", ver, runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		assetName += ".exe"
	}
	fetcher := fetchTrustedUpgradeBytes
	if a.opts.UpgradeFetcher != nil {
		fetcher = a.opts.UpgradeFetcher
	}
	fetch := func(rawURL string) ([]byte, *remote.RPCError) {
		if rpcErr := validateTrustedUpgradeURL(rawURL); rpcErr != nil {
			return nil, rpcErr
		}
		data, err := fetcher(ctx, rawURL, proxyOrigin)
		if err != nil {
			if rpcErr, ok := errors.AsType[*remote.RPCError](err); ok {
				return nil, rpcErr
			}
			if ctx != nil && ctx.Err() != nil {
				return nil, cancelledRPCError()
			}
			return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
		}
		if int64(len(data)) > maxUpgradeBinaryBytes {
			return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: "downloaded runtime exceeds maximum allowed size"}
		}
		return data, nil
	}
	var lastErr *remote.RPCError
	for _, baseURL := range []string{officialPrimaryReleaseBaseURL, officialReleaseBaseURL} {
		if ctx != nil && ctx.Err() != nil {
			return nil, cancelledRPCError()
		}
		base := fmt.Sprintf("%s/v%s", baseURL, ver)
		sumsBytes, rpcErr := fetch(base + "/SHA256SUMS")
		if rpcErr == nil {
			var expected string
			if expected, rpcErr = parseUpgradeSHA256Sums(sumsBytes, assetName); rpcErr == nil {
				var binBytes []byte
				if binBytes, rpcErr = fetch(base + "/" + assetName); rpcErr == nil {
					sum := sha256.Sum256(binBytes)
					if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(expected)) == 1 {
						return binBytes, nil
					}
					rpcErr = &remote.RPCError{Code: "runtime_checksum_mismatch", Message: "SHA-256 mismatch for " + assetName}
				}
			}
		}
		lastErr = rpcErr
		if rpcErr.Code == "cancelled" || (ctx != nil && ctx.Err() != nil) {
			return nil, rpcErr
		}
	}
	return nil, lastErr
}

func validateTrustedUpgradeURL(rawURL string) *remote.RPCError {
	parsed, err := url.Parse(rawURL)
	if rawURL == "" || strings.ContainsFunc(rawURL, func(r rune) bool { return r < 32 || r == 127 }) || err != nil {
		return &remote.RPCError{Code: "untrusted_download_host", Message: "invalid download URL"}
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if _, trusted := trustedUpgradeHosts[host]; !strings.EqualFold(parsed.Scheme, "https") || parsed.User != nil || strings.Contains(parsed.Host, "@") || !trusted {
		return &remote.RPCError{Code: "untrusted_download_host", Message: "untrusted download host: " + cmp.Or(host, "<empty>")}
	}
	return nil
}

func fetchTrustedUpgradeBytes(ctx context.Context, rawURL, proxyOrigin string) ([]byte, error) {
	if rpcErr := validateTrustedUpgradeURL(rawURL); rpcErr != nil {
		return nil, rpcErr
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	if proxyOrigin != "" {
		proxyURL, err := url.Parse(proxyOrigin)
		if err != nil {
			return nil, rpcErrInvalid("invalid proxy_origin")
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	client := &http.Client{
		Transport: transport, Timeout: 120 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return &remote.RPCError{Code: "cli_upgrade_failed", Message: "too many redirects"}
			}
			if rpcErr := validateTrustedUpgradeURL(req.URL.String()); rpcErr != nil {
				return rpcErr
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	req.Header.Set("User-Agent", "inferyardd")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.Request != nil && resp.Request.URL != nil {
		if rpcErr := validateTrustedUpgradeURL(resp.Request.URL.String()); rpcErr != nil {
			return nil, rpcErr
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: fmt.Sprintf("download returned HTTP %d", resp.StatusCode)}
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxUpgradeBinaryBytes+1))
}

func parseUpgradeSHA256Sums(raw []byte, assetName string) (string, *remote.RPCError) {
	if !utf8.Valid(raw) {
		return "", &remote.RPCError{Code: "runtime_checksum_mismatch", Message: "SHA256SUMS is not valid UTF-8"}
	}
	found := ""
	for _, line := range strings.Split(string(raw), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			if m := sha256LineRE.FindStringSubmatch(trimmed); m != nil && strings.TrimPrefix(m[2], "./") == assetName {
				if digest := strings.ToLower(m[1]); found != "" && found != digest {
					return "", &remote.RPCError{Code: "runtime_checksum_mismatch", Message: "conflicting checksum entries for " + assetName}
				}
				found = strings.ToLower(m[1])
			}
		}
	}
	if found == "" {
		return "", &remote.RPCError{Code: "cli_upgrade_failed", Message: "checksum missing for " + assetName}
	}
	return found, nil
}

func stageUpgradeBinary(stateDir, ver string, binBytes []byte) (string, *remote.RPCError) {
	if err := requireRealDir(stateDir); err != nil {
		return "", &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	binName := "inferyardd"
	if runtime.GOOS == "windows" {
		binName = "inferyardd.exe"
	}
	versionDir := filepath.Join(stateDir, "runtime", ver)
	destPath := filepath.Join(versionDir, binName)
	if checkNoSymlinkAncestors(destPath, stateDir, "runtime_symlink_refused") != nil {
		return "", &remote.RPCError{Code: "runtime_symlink_refused", Message: "runtime_symlink_refused"}
	}
	if err := os.MkdirAll(versionDir, 0o700); err != nil {
		return "", &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	info, err := os.Lstat(versionDir)
	realState, errS := filepath.EvalSymlinks(stateDir)
	realVer, errV := filepath.EvalSymlinks(versionDir)
	if err != nil || isLinkOrReparse(info) || !info.IsDir() || errS != nil || errV != nil || !isPathStrictlyWithin(realVer, realState) ||
		checkNoSymlinkAncestors(destPath, stateDir, "runtime_symlink_refused") != nil || isSymlinkPath(destPath) {
		return "", &remote.RPCError{Code: "runtime_symlink_refused", Message: "runtime_symlink_refused"}
	}
	if err := writeAtomicPrivateFile(destPath, binBytes, 0o700); err != nil {
		return "", &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	return destPath, nil
}

func refreshUserBinEntryBestEffort(stateDir, stagedBin string, binBytes []byte, skipHostRefresh bool) {
	if runtime.GOOS == "windows" {
		localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
		if localAppData == "" || (skipHostRefresh && !isPathStrictlyWithin(resolvePathLikePython(localAppData), resolvePathLikePython(os.TempDir()))) {
			return
		}
		destPath := filepath.Join(localAppData, "inferyard", "bin", "inferyardd.exe")
		if dInfo, err := os.Lstat(filepath.Dir(destPath)); err == nil && !isLinkOrReparse(dInfo) && dInfo.IsDir() && isPlainRegularFile(destPath) {
			_ = writeAtomicPrivateFile(destPath, binBytes, 0o700)
		}
		return
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return
	}
	linkPath := filepath.Join(home, ".local", "bin", "inferyardd")
	if info, err := os.Lstat(linkPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		return
	}
	target, err := os.Readlink(linkPath)
	if err != nil {
		return
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(linkPath), target)
	}
	if !isPathStrictlyWithin(resolvePathLikePython(target), resolvePathLikePython(filepath.Join(stateDir, "runtime"))) {
		return
	}
	tmpLink := filepath.Join(filepath.Dir(linkPath), fmt.Sprintf(".inferyardd-%d-%d.tmp", os.Getpid(), userBinSymlinkSeq.Add(1)))
	if os.Symlink(stagedBin, tmpLink) == nil && os.Rename(tmpLink, linkPath) != nil {
		_ = os.Remove(tmpLink)
	}
}

func (a *Agent) refreshAutostartAndRecordHandoff(ctx context.Context, stagedBin string, args []string) {
	if !a.opts.UpgradeSkipHostRefresh && a.autostartInstalled() {
		rCtx, cancel := context.WithTimeout(cmp.Or(ctx, context.Background()), 15*time.Second)
		mgr := cmp.Or(a.opts.AutostartRefreshManager, NewAutostartManager(a.creds.StateDir))
		if res, err := mgr.Install(rCtx, AutostartInstallOptions{
			Activate: cmp.Or(strings.ToLower(strings.TrimSpace(mgr.GOOS)), runtime.GOOS) == "windows", Command: append([]string{stagedBin}, args...), NoSpawn: true,
		}); err == nil {
			_ = WriteAutostartMarker(a.creds.StateDir, res)
		}
		cancel()
	}
	var handoff *pendingAutostartHandoff
	if doc, ok := readAutostartMarkerMap(a.dbRef, a.creds.StateDir); ok {
		mode, p := strings.TrimSpace(stringField(doc, "mode")), strings.TrimSpace(stringField(doc, "path"))
		if p != "" && !strings.ContainsAny(p, "\r\n\x00") {
			u := filepath.Base(p)
			if (mode == "launch_agent" && isPlainRegularFile(p)) ||
				(mode == "systemd_user" && u != "" && u != "." && u != ".." && u != string(filepath.Separator) && !strings.HasPrefix(u, "-")) {
				handoff = &pendingAutostartHandoff{mode: mode, path: p}
			}
		}
	}
	a.upgradeMu.Lock()
	a.pendingHandoff = handoff
	a.upgradeMu.Unlock()
}

func (a *Agent) finalizeUpgradeAutostartHandoff() {
	a.upgradeMu.Lock()
	handoff := a.pendingHandoff
	a.pendingHandoff = nil
	a.upgradeMu.Unlock()
	if handoff == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	runCmd := func(argv []string, detached bool) error {
		if a.opts.AutostartHandoffRunner != nil {
			return a.opts.AutostartHandoffRunner(ctx, argv)
		}
		if detached {
			cmd := exec.Command(argv[0], argv[1:]...)
			configureDetachedUpgradeCmd(cmd)
			return cmd.Start()
		}
		return exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
	}
	switch handoff.mode {
	case "launch_agent":
		if (runtime.GOOS == "darwin" || a.opts.AutostartHandoffRunner != nil) && runCmd([]string{"plutil", "-lint", handoff.path}, false) == nil {
			uid, q := os.Getuid(), posixShellQuote(handoff.path)
			_ = runCmd([]string{"/bin/sh", "-c", fmt.Sprintf("trap '' TERM HUP; launchctl bootout gui/%d %s >/dev/null 2>&1 || true; launchctl bootstrap gui/%d %s", uid, q, uid, q)}, true)
		}
	case "systemd_user":
		if (runtime.GOOS == "linux" || a.opts.AutostartHandoffRunner != nil) && runCmd([]string{"systemctl", "--user", "daemon-reload"}, false) == nil {
			_ = runCmd([]string{"systemctl", "--user", "restart", filepath.Base(handoff.path)}, true)
		}
	}
}
