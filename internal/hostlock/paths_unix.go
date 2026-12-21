//go:build !windows

package hostlock

const unixDefaultDir = "/var/tmp"

// ResolveDefaultDir returns the fixed host-wide lock directory on Unix systems.
func ResolveDefaultDir() (string, error) {
	return unixDefaultDir, nil
}
