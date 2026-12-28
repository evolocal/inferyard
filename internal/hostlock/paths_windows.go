//go:build windows

package hostlock

import (
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const csidlCommonAppData = 0x0023

var (
	shell32DLL          = windows.NewLazySystemDLL("shell32.dll")
	procSHGetFolderPath = shell32DLL.NewProc("SHGetFolderPathW")
)

func resolvePlatformDefaultDir() (string, error) {
	var buf [windows.MAX_PATH]uint16
	r, _, _ := procSHGetFolderPath.Call(0, uintptr(csidlCommonAppData), 0, 0, uintptr(unsafe.Pointer(&buf[0])))
	if r != 0 {
		return "", newError(ErrCodeCommonDataUnavailable, "SHGetFolderPathW(CSIDL_COMMON_APPDATA) failed", nil)
	}
	dir := syscall.UTF16ToString(buf[:])
	if dir == "" {
		return "", newError(ErrCodeCommonDataUnavailable, "SHGetFolderPathW returned empty path", nil)
	}
	return filepath.Clean(dir), nil
}
