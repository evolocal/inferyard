//go:build windows

package fsutil

import (
	"os"
	"syscall"
)

const fileAttributeReparsePoint = 0x0400

// IsLinkedPath reports whether path is a symbolic link or Windows reparse point.
func IsLinkedPath(p string) bool {
	if p == "" {
		return false
	}
	info, err := os.Lstat(p)
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	if attr, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		return attr.FileAttributes&fileAttributeReparsePoint != 0
	}
	return false
}

// IsWindowsRuntime reports whether the current binary targets Windows.
func IsWindowsRuntime() bool { return true }
