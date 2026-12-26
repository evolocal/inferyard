//go:build !windows

package proctree

import (
	"errors"
	"math"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// SignalGroup sends sig to POSIX process group pgid.
func SignalGroup(pgid int64, sig os.Signal) error {
	if pgid <= 0 || pgid > math.MaxInt32 {
		return os.ErrInvalid
	}
	sysSig, ok := sig.(syscall.Signal)
	if !ok {
		if sig == os.Kill {
			sysSig = syscall.SIGKILL
		} else {
			return os.ErrInvalid
		}
	}
	return syscall.Kill(-int(pgid), sysSig)
}

// ConfigureGroup isolates cmd into its own Unix process group.
func ConfigureGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// ApplyNoWindow is a no-op on non-Windows platforms.
func ApplyNoWindow(_ *exec.Cmd) {}

func pgidAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// TerminateGroup sends SIGTERM then SIGKILL to the subprocess group.
func TerminateGroup(cmd *exec.Cmd, pgid int) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	groupID := pgid
	if groupID <= 0 {
		if g, err := syscall.Getpgid(cmd.Process.Pid); err == nil && g > 0 {
			groupID = g
		}
	}
	if groupID > 0 {
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
			if sig == syscall.SIGKILL && !pgidAlive(groupID) {
				break
			}
			_ = syscall.Kill(-groupID, sig)
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) && pgidAlive(groupID) {
				time.Sleep(50 * time.Millisecond)
			}
		}
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
}
