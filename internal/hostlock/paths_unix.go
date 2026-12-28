//go:build !windows

package hostlock

const unixDefaultDir = "/var/tmp"

func resolvePlatformDefaultDir() (string, error) {
	return unixDefaultDir, nil
}
