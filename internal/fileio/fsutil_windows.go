//go:build windows

package fileio

import (
	"os"
	"syscall"
)

const fileAttributeReparsePoint = 0x0400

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

func IsLinkedPath(p string) bool {
	if p == "" {
		return false
	}
	linked, err := LstatLinked(p)
	return err == nil && linked
}

func IsWindowsRuntime() bool { return true }

func StatInodeMeta(_ string) (uint64, uint64, int64, int64, bool) {
	return 0, 0, 0, 0, false
}
