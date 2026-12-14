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
	if postWMCloseToPID(uint32(pid)) > 0 {
		return nil
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return os.ErrNotExist
		}
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return os.ErrPermission
		}
		return err
	}
	_ = windows.CloseHandle(h)
	return errGracefulCloseUnavailable
}

func postWMCloseToPID(targetPID uint32) int {
	posted := 0
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		var winPID uint32
		_, _, _ = winGetWindowThread.Call(hwnd, uintptr(unsafe.Pointer(&winPID)))
		if winPID == targetPID {
			vis, _, _ := winIsWindowVisible.Call(hwnd)
			if vis != 0 {
				ret, _, _ := winPostMessageW.Call(hwnd, winWMClose, 0, 0)
				if ret != 0 {
					posted++
				}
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
