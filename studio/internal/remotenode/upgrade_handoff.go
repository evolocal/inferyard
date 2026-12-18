package remotenode

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"inferyard/studio/internal/remote"
)

const autostartHandoffTimeout = 15 * time.Second

type pendingAutostartHandoff struct {
	mode string
	path string
}

func (a *Agent) isUpgrading() bool {
	a.upgradeMu.Lock()
	defer a.upgradeMu.Unlock()
	return a.upgrading
}

func (a *Agent) rejectIfUpgrading() *remote.RPCError {
	if a.isUpgrading() {
		return &remote.RPCError{Code: "upgrade_in_progress", Message: "upgrade already in progress"}
	}
	return nil
}

func (a *Agent) tryBeginUpgrade() *remote.RPCError {
	a.upgradeMu.Lock()
	defer a.upgradeMu.Unlock()
	if a.jobsPreparing > 0 || a.hasActiveJobs() {
		return &remote.RPCError{Code: "run_active", Message: "cannot upgrade while a benchmark job is active"}
	}
	if a.downloadsPreparing > 0 || (a.downloads != nil && a.downloads.HasActive()) {
		return &remote.RPCError{Code: "run_active", Message: "cannot upgrade while a download is active"}
	}
	if a.upgrading {
		return &remote.RPCError{Code: "upgrade_in_progress", Message: "upgrade already in progress"}
	}
	a.upgrading = true
	a.pendingHandoff = nil
	return nil
}

func (a *Agent) endUpgrade() {
	a.upgradeMu.Lock()
	a.upgrading = false
	a.pendingHandoff = nil
	a.upgradeMu.Unlock()
}

func (a *Agent) beginJobStart() *remote.RPCError {
	a.upgradeMu.Lock()
	defer a.upgradeMu.Unlock()
	if a.upgrading {
		return &remote.RPCError{Code: "upgrade_in_progress", Message: "upgrade already in progress"}
	}
	a.jobsPreparing++
	return nil
}

func (a *Agent) endJobStart() {
	a.upgradeMu.Lock()
	if a.jobsPreparing > 0 {
		a.jobsPreparing--
	}
	a.upgradeMu.Unlock()
}

func (a *Agent) beginDownloadStart() *remote.RPCError {
	a.upgradeMu.Lock()
	defer a.upgradeMu.Unlock()
	if a.upgrading {
		return &remote.RPCError{Code: "upgrade_in_progress", Message: "upgrade already in progress"}
	}
	a.downloadsPreparing++
	return nil
}

func (a *Agent) endDownloadStart() {
	a.upgradeMu.Lock()
	if a.downloadsPreparing > 0 {
		a.downloadsPreparing--
	}
	a.upgradeMu.Unlock()
}

func (a *Agent) recordPendingAutostartHandoff() {
	handoff := detectPendingAutostartHandoffWithRef(a.dbRef, a.creds.StateDir)
	a.upgradeMu.Lock()
	a.pendingHandoff = handoff
	a.upgradeMu.Unlock()
}

func (a *Agent) takePendingAutostartHandoff() *pendingAutostartHandoff {
	a.upgradeMu.Lock()
	handoff := a.pendingHandoff
	a.pendingHandoff = nil
	a.upgradeMu.Unlock()
	return handoff
}

func detectPendingAutostartHandoff(stateDir string) *pendingAutostartHandoff {
	return detectPendingAutostartHandoffWithRef(nil, stateDir)
}

func detectPendingAutostartHandoffWithRef(ref *agentDBRef, stateDir string) *pendingAutostartHandoff {
	doc, ok := readAutostartMarkerMap(ref, stateDir)
	if !ok || len(doc) == 0 {
		return nil
	}
	mode, _ := doc["mode"].(string)
	rawPath, _ := doc["path"].(string)
	mode = strings.TrimSpace(mode)
	cleanPath := strings.TrimSpace(rawPath)
	if cleanPath == "" || strings.ContainsAny(cleanPath, "\r\n\x00") {
		return nil
	}
	switch mode {
	case "launch_agent":
		if !isPlainRegularFile(cleanPath) {
			return nil
		}
		return &pendingAutostartHandoff{mode: mode, path: cleanPath}
	case "systemd_user":
		if !validSystemdUnitName(cleanPath) {
			return nil
		}
		return &pendingAutostartHandoff{mode: mode, path: cleanPath}
	default:
		return nil
	}
}

func validSystemdUnitName(cleanPath string) bool {
	unit := filepath.Base(cleanPath)
	return unit != "" && unit != "." && unit != ".." && unit != string(filepath.Separator) && !strings.HasPrefix(unit, "-")
}

func (a *Agent) finalizeUpgradeAutostartHandoff() {
	handoff := a.takePendingAutostartHandoff()
	if handoff == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), autostartHandoffTimeout)
	defer cancel()

	switch handoff.mode {
	case "launch_agent":
		if runtime.GOOS == "darwin" || a.opts.AutostartHandoffRunner != nil {
			a.runLaunchAgentHandoff(ctx, handoff.path)
		}
	case "systemd_user":
		if runtime.GOOS == "linux" || a.opts.AutostartHandoffRunner != nil {
			a.runSystemdUserHandoff(ctx, handoff.path)
		}
	}
}

func (a *Agent) runLaunchAgentHandoff(ctx context.Context, plistPath string) {
	if err := a.runHandoffCommand(ctx, []string{"plutil", "-lint", plistPath}, false); err != nil {
		return
	}
	uid := os.Getuid()
	quoted := shellSingleQuote(plistPath)
	script := fmt.Sprintf(
		"trap '' TERM HUP; launchctl bootout gui/%d %s >/dev/null 2>&1 || true; launchctl bootstrap gui/%d %s",
		uid, quoted, uid, quoted,
	)
	_ = a.runHandoffCommand(ctx, []string{"/bin/sh", "-c", script}, true)
}

func (a *Agent) runSystemdUserHandoff(ctx context.Context, unitPath string) {
	if err := a.runHandoffCommand(ctx, []string{"systemctl", "--user", "daemon-reload"}, false); err != nil {
		return
	}
	_ = a.runHandoffCommand(ctx, []string{"systemctl", "--user", "restart", filepath.Base(unitPath)}, true)
}

func (a *Agent) runHandoffCommand(ctx context.Context, argv []string, detached bool) error {
	if a.opts.AutostartHandoffRunner != nil {
		return a.opts.AutostartHandoffRunner(ctx, argv)
	}
	if len(argv) == 0 {
		return nil
	}
	if detached {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin = nil
		configureDetachedUpgradeCmd(cmd)
		return cmd.Start()
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = nil
	return cmd.Run()
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
