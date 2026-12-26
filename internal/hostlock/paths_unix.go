//go:build !windows

package hostlock

const unixDefaultDir = "/var/tmp"

func ResolveDefaultDir() (string, error) {
	return unixDefaultDir, nil
}
