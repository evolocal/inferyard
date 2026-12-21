//go:build !windows

package provisioning

func isWindowsTransientRenameErr(error) bool { return false }
