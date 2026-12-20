//go:build windows

package provisioning

import (
	"context"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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

func psPGIDAlive(_ int) bool { return false }

func psTerminateProcessGroup(cmd *exec.Cmd, pgid int) {
	proctree.TerminateGroup(cmd, pgid)
}

func psIsLinkedPath(path string) bool {
	return fileio.IsLinkedPath(path)
}

func psStatDeviceID(path string) (uint64, bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return 0, false
	}
	vol := strings.ToUpper(filepath.VolumeName(abs))
	if vol == "" {
		return 0, false
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(vol))
	return h.Sum64(), true
}

func psStatFingerprint(path string) (psFileFingerprint, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return psFileFingerprint{}, false
	}
	return psFileFingerprint{
		mtimeNS: info.ModTime().UnixNano(),
		size:    info.Size(),
	}, true
}

func psCurrentMacOSVersion(_ context.Context) string { return "" }

func psSetConfigEnv(env map[string]string, configDir string) {
	env["APPDATA"] = configDir
}

func psFileExecutable(info os.FileInfo, _ string) bool {
	return info != nil && info.Mode().IsRegular()
}

func psPIDAlive(_ int) bool { return false }

func psIsWindowsRuntime() bool { return fileio.IsWindowsRuntime() }
