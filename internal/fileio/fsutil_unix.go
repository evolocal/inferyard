//go:build !windows

package fileio

import (
	"os"
	"syscall"
)

// LstatLinked reports whether path itself is a symbolic link, returning any lstat error.
func LstatLinked(p string) (bool, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return false, err
	}
	return info.Mode()&os.ModeSymlink != 0, nil
}

// IsLinkedPath reports whether path itself is a symbolic link.
func IsLinkedPath(p string) bool {
	if p == "" {
		return false
	}
	linked, err := LstatLinked(p)
	return err == nil && linked
}

// IsWindowsRuntime reports whether the current binary targets Windows.
func IsWindowsRuntime() bool { return false }

// StatInodeMeta returns (dev, ino, size, mtimeNS, true) for a file on Unix.
func StatInodeMeta(p string) (dev, ino uint64, size, mtimeNS int64, ok bool) {
	info, err := os.Stat(p)
	if err != nil {
		return 0, 0, 0, 0, false
	}
	st, valid := info.Sys().(*syscall.Stat_t)
	if !valid || st.Ino == 0 {
		return 0, 0, 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), info.Size(), info.ModTime().UnixNano(), true
}
