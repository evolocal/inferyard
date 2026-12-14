//go:build windows

package matrix

import (
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configureServiceCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}
}

func terminateServiceTree(
	pid int,
	startTicks int64,
	exitedCh <-chan struct{},
	gracefulTimeout time.Duration,
) string {
	if !processIdentityMatches(pid, startTicks) {
		return ""
	}
	targets := collectWindowsTreePostorder(uint32(pid))
	for _, targetPID := range targets {
		if targetPID == uint32(pid) && !processIdentityMatches(pid, startTicks) {
			continue
		}
		terminateWinPID(targetPID)
	}
	if waitWinProcessGone(pid, startTicks, exitedCh, gracefulTimeout) {
		return ""
	}
	for _, targetPID := range collectWindowsTreePostorder(uint32(pid)) {
		if targetPID == uint32(pid) && !processIdentityMatches(pid, startTicks) {
			continue
		}
		terminateWinPID(targetPID)
	}
	_ = waitWinProcessGone(pid, startTicks, exitedCh, 2*time.Second)
	return "graceful_stop_timeout"
}

func terminateWinPID(pid uint32) {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return
	}
	defer func() { _ = windows.CloseHandle(h) }()
	_ = windows.TerminateProcess(h, 1)
}

func collectWindowsTreePostorder(root uint32) []uint32 {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return []uint32{root}
	}
	defer func() { _ = windows.CloseHandle(snap) }()

	children := make(map[uint32][]uint32)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err == nil {
		for {
			if entry.ProcessID != 0 && entry.ProcessID != entry.ParentProcessID {
				children[entry.ParentProcessID] = append(children[entry.ParentProcessID], entry.ProcessID)
			}
			if err := windows.Process32Next(snap, &entry); err != nil {
				break
			}
		}
	}
	visited := make(map[uint32]bool)
	var out []uint32
	var visit func(uint32)
	visit = func(cur uint32) {
		if visited[cur] {
			return
		}
		visited[cur] = true
		for _, child := range children[cur] {
			visit(child)
		}
		out = append(out, cur)
	}
	visit(root)
	return out
}

func waitWinProcessGone(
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
