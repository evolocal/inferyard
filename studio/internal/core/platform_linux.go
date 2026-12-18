//go:build linux

package core

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func sampleProcessTreeRSSNativeGB(pids []int) (*float64, bool) {
	if len(pids) == 0 {
		return nil, true
	}
	pageSize := int64(os.Getpagesize())
	if pageSize <= 0 {
		pageSize = 4096
	}
	var totalBytes int64
	found := false
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm")
		if err != nil {
			continue
		}
		fields := strings.Fields(string(raw))
		if len(fields) < 2 {
			continue
		}
		rssPages, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || rssPages <= 0 {
			continue
		}
		totalBytes += rssPages * pageSize
		found = true
	}
	if !found || totalBytes <= 0 {
		return nil, true
	}
	rounded := max(math.Round((float64(totalBytes)/bytesPerGiB)*100)/100, 0.01)
	return &rounded, true
}

func inspectPlatformInstallTarget(exePath string) updateInstallTarget {
	return inspectWritableDirInstallTarget(exePath)
}

func applyPlatformUpdate(_ context.Context, plan platformApplyPlan) error {
	if _, err := requireWritableInstallDir(plan); err != nil {
		return err
	}
	extractDir := filepath.Join(plan.StagingDir, "extract")
	extractedRoot, err := extractUpdateTarGz(plan.ArtifactPath, extractDir)
	if err != nil {
		return newUpdateErr("update_extract_failed", "core.update.err.linux_extract_failed", err)
	}
	defer func() { _ = os.RemoveAll(extractDir) }()
	if err := applyLinuxExtracted(extractedRoot, plan.ExePath); err != nil {
		return err
	}
	if plan.StagingDir != "" {
		_ = os.RemoveAll(plan.StagingDir)
	}
	if plan.Shutdown != nil {
		_ = plan.Shutdown()
	}
	if !plan.SkipRelaunch {
		if err := spawnLinuxRelaunch(os.Getpid(), plan.ExePath); err != nil {
			return newUpdateErr("update_relaunch_failed", "core.update.err.relaunch_failed_restart", err)
		}
	}
	if plan.RequestQuit != nil {
		plan.RequestQuit()
	}
	return nil
}

func spawnLinuxRelaunch(pid int, exePath string) error {
	script := `pid="$1"; exe="$2"; i=0; while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 150 ]; do sleep 0.1; i=$((i+1)); done; exec "$exe"`
	cmd := exec.Command("/bin/sh", "-c", script, "relaunch", strconv.Itoa(pid), exePath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}
