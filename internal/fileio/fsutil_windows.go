//go:build windows

package fileio

import (
	"os"
	"syscall"
)

const fileAttributeReparsePoint = 0x0400

// LstatLinked reports whether path is a symlink or Windows reparse point, returning any lstat error.
func LstatLinked(p string) (bool, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true, nil
	}
	if attr, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		return attr.FileAttributes&fileAttributeReparsePoint != 0, nil
	}
	return false, nil
}

// IsLinkedPath reports whether path is a symbolic link or Windows reparse point.
func IsLinkedPath(p string) bool {
	if p == "" {
		return false
	}
	linked, err := LstatLinked(p)
	return err == nil && linked
}

// IsWindowsRuntime reports whether the current binary targets Windows.
func IsWindowsRuntime() bool { return true }

// StatInodeMeta is unsupported on Windows.
func StatInodeMeta(_ string) (uint64, uint64, int64, int64, bool) {
	return 0, 0, 0, 0, false
}
