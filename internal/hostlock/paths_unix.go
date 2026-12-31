//go:build !windows

package hostlock

import "runtime"

const (
	unixDefaultDir      = "/var/tmp"
	darwinSharedLockDir = "/Users/Shared/inferyard-host-lock"
)

func resolvePlatformDefaultDir() (string, error) {
	if runtime.GOOS == "darwin" {
		if _, ok := isSharedGroupDir(darwinSharedLockDir); ok {
			return darwinSharedLockDir, nil
		}
	}
	return unixDefaultDir, nil
}
