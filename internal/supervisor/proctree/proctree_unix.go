//go:build darwin || linux

package proctree

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func LockFile(f *os.File) error {
	for {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != syscall.EINTR {
			return err
		}
	}
}

func UnlockFile(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

func IsolateProcess(cmd *exec.Cmd) error {
	InvalidateTableCache()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return nil
}

func ConfigureSubprocessGroup(cmd *exec.Cmd) {
	InvalidateTableCache()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			killErr := cmd.Process.Kill()
			if errors.Is(err, syscall.ESRCH) && errors.Is(killErr, os.ErrProcessDone) {
				return nil
			}
			return killErr
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
}
