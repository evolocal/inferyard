//go:build !windows

package fsutil

import "os"

// IsLinkedPath reports whether path itself is a symbolic link.
func IsLinkedPath(p string) bool {
	if p == "" {
		return false
	}
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// IsWindowsRuntime reports whether the current binary targets Windows.
func IsWindowsRuntime() bool { return false }
