package fileio

import (
	"os"
	"path/filepath"
	"strings"
)

// ExistsLstat reports whether path exists without following a trailing symlink.
func ExistsLstat(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	_, err := os.Lstat(p)
	return err == nil
}

// IsRegularFile reports whether path resolves to a regular file.
func IsRegularFile(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

// IsDir reports whether path resolves to a directory.
func IsDir(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// IsRegularNonSymlink reports whether path is a regular file and not a symlink.
func IsRegularNonSymlink(p string) bool {
	return !IsLinkedPath(p) && IsRegularFile(p)
}

// IsWithinRoot reports whether target is equal to or nested beneath root.
func IsWithinRoot(target, root string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
