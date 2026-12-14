//go:build windows

package platforms

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const winWMClose = 0x0010

var (
	winUser32           = windows.NewLazySystemDLL("user32.dll")
	winEnumWindows      = winUser32.NewProc("EnumWindows")
	winGetWindowThread  = winUser32.NewProc("GetWindowThreadProcessId")
	winIsWindowVisible  = winUser32.NewProc("IsWindowVisible")
	winPostMessageW     = winUser32.NewProc("PostMessageW")
)

func gracefulCloseProcessPlatform(pid int) error {
	if pid <= 4 {
		return os.ErrInvalid
	}
	posted := postWMCloseToPID(uint32(pid))
	if posted > 0 {
		return nil
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return os.ErrNotExist
		}
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return os.ErrPermission
		}
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 0)
}

func postWMCloseToPID(targetPID uint32) int {
	posted := 0
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		var winPID uint32
		_, _, _ = winGetWindowThread.Call(hwnd, uintptr(unsafe.Pointer(&winPID)))
		if winPID == targetPID {
			vis, _, _ := winIsWindowVisible.Call(hwnd)
			if vis != 0 {
				_, _, _ = winPostMessageW.Call(hwnd, winWMClose, 0, 0)
				posted++
			}
		}
		return 1
	})
	_, _, _ = winEnumWindows.Call(cb, 0)
	return posted
}

func isSystemDaemonPathPlatform(exe string) bool {
	sysRoot := strings.ToLower(strings.TrimRight(os.Getenv("SystemRoot"), `\/`))
	return isWindowsSystemDaemonPath(exe, sysRoot)
}
