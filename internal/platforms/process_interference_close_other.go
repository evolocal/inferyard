//go:build !darwin && !linux && !windows

package platforms

import "errors"

func gracefulCloseProcessPlatform(int) error {
	return errors.New("unsupported_platform")
}

func isSystemDaemonPathPlatform(string) bool {
	return false
}
