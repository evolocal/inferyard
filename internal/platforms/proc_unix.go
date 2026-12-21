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
func durabilityMeta() map[string]any {
	return map[string]any{"file_contents": "fsync", "snapshot_publication": "link_or_replace", "directory_fsync": true}
}
func utsStr(buf []byte) string {
	s, _, _ := bytes.Cut(buf, []byte{0})
	return strings.TrimSpace(string(s))
}
func kernelRelease() string {
	var uts unix.Utsname
	if unix.Uname(&uts) == nil {
		return utsStr(uts.Release[:])
	}
	return ""
}
func ArchitectureName() string {
	var uts unix.Utsname
	if unix.Uname(&uts) == nil {
		if s := utsStr(uts.Machine[:]); s != "" {
			return s
		}
	}
	return pick(runtime.GOARCH == "amd64", "x86_64", pick(runtime.GOOS == "linux" && runtime.GOARCH == "arm64", "aarch64", runtime.GOARCH))
}
func gracefulCloseProcessPlatform(pid int) error {
	if pid <= 1 {
		return os.ErrInvalid
	}
	err := syscall.Kill(pid, syscall.SIGTERM)
	return pick(errors.Is(err, syscall.ESRCH), os.ErrNotExist, pick(errors.Is(err, syscall.EPERM), os.ErrPermission, err))
}
