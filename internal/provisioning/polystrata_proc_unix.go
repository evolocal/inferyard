//go:build !windows

package provisioning

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"inferyard/internal/fileio"
	"inferyard/internal/supervisor/proctree"
)

type psFileFingerprint struct {
	ino     uint64
	mtimeNS int64
	size    int64
}

func psConfigureProcGroup(cmd *exec.Cmd) { proctree.ConfigureGroup(cmd) }

func psApplyNoWindow(cmd *exec.Cmd) { proctree.ApplyNoWindow(cmd) }

func psPGIDAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func psPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func psTerminateProcessGroup(cmd *exec.Cmd, pgid int) {
	proctree.TerminateGroup(cmd, pgid)
}

func psIsLinkedPath(path string) bool {
	return fileio.IsLinkedPath(path)
}

func psStatDeviceID(path string) (uint64, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Dev), true
}

func psStatFingerprint(path string) (psFileFingerprint, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return psFileFingerprint{}, false
	}
	var ino uint64
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		ino = uint64(st.Ino)
	}
	return psFileFingerprint{
		ino:     ino,
		mtimeNS: info.ModTime().UnixNano(),
		size:    info.Size(),
	}, true
}

func psCurrentMacOSVersion(ctx context.Context) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(c, "sw_vers", "-productVersion").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func psSetConfigEnv(env map[string]string, configDir string) {
	env["XDG_CONFIG_HOME"] = configDir
}

func psFileExecutable(info os.FileInfo, system string) bool {
	if info == nil || !info.Mode().IsRegular() {
		return false
	}
	if system == "Windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

func psIsWindowsRuntime() bool { return fileio.IsWindowsRuntime() }
