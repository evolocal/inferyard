//go:build windows

package proctree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

const (
	windowsCreateNewProcessGroup = 0x00000200
	windowsCreateNoWindow        = 0x08000000
	WindowsDetachedFlags         = windowsCreateNewProcessGroup | windowsCreateNoWindow
)

var (
	ownerKernel = syscall.NewLazyDLL("kernel32.dll")
	ownerLock   = ownerKernel.NewProc("LockFileEx")
	ownerUnlock = ownerKernel.NewProc("UnlockFileEx")
)

func LockFile(f *os.File) error {
	var overlap syscall.Overlapped
	if result, _, err := ownerLock.Call(f.Fd(), 2, 0, 1, 0, uintptr(unsafe.Pointer(&overlap))); result == 0 {
		return err
	}
	return nil
}

func UnlockFile(f *os.File) {
	var overlap syscall.Overlapped
	ownerUnlock.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&overlap)))
}

func IsolateProcess(cmd *exec.Cmd) error {
	InvalidateTableCache()
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: WindowsDetachedFlags}
	return nil
}

func ConfigureSubprocessGroup(cmd *exec.Cmd) {
	InvalidateTableCache()
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.WaitDelay = 3 * time.Second
}

func ConfigureGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= WindowsDetachedFlags
}

func ApplyNoWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windowsCreateNoWindow
}

func TerminateGroup(cmd *exec.Cmd, _ int) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tk := exec.CommandContext(ctx, "taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	ApplyNoWindow(tk)
	_ = tk.Run()
	_ = cmd.Process.Kill()
}

func tableRaw() ([]Row, error) {
	snapshot, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(snapshot)
	var entry syscall.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := syscall.Process32First(snapshot, &entry); err != nil {
		if err == syscall.ERROR_NO_MORE_FILES {
			return nil, nil
		}
		return nil, err
	}
	var rows []Row
	for {
		if entry.ProcessID > 0 {
			rows = append(rows, Row{PID: int64(entry.ProcessID), Parent: int64(entry.ParentProcessID)})
		}
		entry.Size = uint32(unsafe.Sizeof(entry))
		if err := syscall.Process32Next(snapshot, &entry); err != nil {
			if err == syscall.ERROR_NO_MORE_FILES {
				break
			}
			return nil, err
		}
	}
	return rows, nil
}

func ReadGroup(int64) (int64, error) { return 0, os.ErrInvalid }

func SignalGroup(int64, os.Signal) error { return os.ErrInvalid }

func ReadParent(pid int64) (int64, error) {
	if pid <= 0 {
		return 0, os.ErrInvalid
	}
	if _, err := StartTicks(pid); errors.Is(err, os.ErrNotExist) {
		return 0, os.ErrNotExist
	}
	rows, err := TableFresh()
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		if row.PID == pid {
			return row.Parent, nil
		}
	}
	return 0, os.ErrNotExist
}

func StartTicks(pid int64) (int64, error) {
	if pid <= 0 || pid > 1<<32-1 {
		return 0, os.ErrNotExist
	}
	handle, err := syscall.OpenProcess(0x1000, false, uint32(pid))
	if err != nil {
		if errors.Is(err, syscall.Errno(87)) {
			return 0, os.ErrNotExist
		}
		return 0, err
	}
	defer syscall.CloseHandle(handle)
	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return 0, err
	}
	if exit.HighDateTime != 0 || exit.LowDateTime != 0 {
		return 0, os.ErrNotExist
	}
	return int64(uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime)), nil
}
