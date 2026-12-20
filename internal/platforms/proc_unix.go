//go:build !windows

package platforms

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func applyNoWindow(_ *exec.Cmd) {}

func statDeviceID(path string) (uint64, bool) {
	dev, _, ok := fileDeviceInodePlatform(path)
	return dev, ok
}

func durabilityMeta() map[string]any {
	return map[string]any{"file_contents": "fsync", "snapshot_publication": "link_or_replace", "directory_fsync": true}
}

func utsFieldToString(buf []byte) string {
	if i := bytes.IndexByte(buf, 0); i >= 0 {
		return string(buf[:i])
	}
	return string(buf)
}

// ArchitectureName returns the OS hardware machine string.
func ArchitectureName() string {
	var uts unix.Utsname
	if unix.Uname(&uts) == nil {
		if s := strings.TrimSpace(utsFieldToString(uts.Machine[:])); s != "" {
			return s
		}
	}
	if runtime.GOARCH == "amd64" {
		return "x86_64"
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "arm64" {
		return "aarch64"
	}
	return runtime.GOARCH
}

func kernelRelease() string {
	var uts unix.Utsname
	if unix.Uname(&uts) == nil {
		return strings.TrimSpace(utsFieldToString(uts.Release[:]))
	}
	return ""
}

func gracefulCloseProcessPlatform(pid int) error {
	if pid <= 1 {
		return os.ErrInvalid
	}
	err := syscall.Kill(pid, syscall.SIGTERM)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrNotExist
	}
	if errors.Is(err, syscall.EPERM) {
		return os.ErrPermission
	}
	return err
}
