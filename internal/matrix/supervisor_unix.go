//go:build !windows

package matrix

import (
	"os/exec"
	"syscall"
	"time"
)

func configureServiceCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func terminateServiceTree(
	pid int,
	startTicks int64,
	exitedCh <-chan struct{},
	gracefulTimeout time.Duration,
) string {
	if !processIdentityMatches(pid, startTicks) {
		if pid <= 0 {
			return ""
		}
		if err := syscall.Kill(pid, 0); err != nil {
			return ""
		}
		return "process_identity_mismatch"
	}

	// Because the child was started with Setsid: true, pgid == pid.
	// Send SIGTERM to the entire process group, falling back to pid directly.
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	if waitProcessGone(pid, startTicks, exitedCh, gracefulTimeout) {
		return ""
	}

	// Escalate to SIGKILL on the process group after verifying root identity.
	if processIdentityMatches(pid, startTicks) {
		if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		_ = waitProcessGone(pid, startTicks, exitedCh, 2*time.Second)
	}
	return "graceful_stop_timeout"
}

func waitProcessGone(
	pid int,
	startTicks int64,
	exitedCh <-chan struct{},
	timeout time.Duration,
) bool {
	if exitedCh != nil {
		if timeout <= 0 {
			select {
			case <-exitedCh:
				return true
			default:
				return false
			}
		}
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-exitedCh:
			return true
		case <-timer.C:
			return false
		}
	}
	deadline := time.Now().Add(timeout)
	for {
		if !processIdentityMatches(pid, startTicks) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
}
