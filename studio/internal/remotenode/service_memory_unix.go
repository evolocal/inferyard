//go:build !windows

package remotenode

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"inferyard/internal/platforms"
)

func samplePIDsRSSBytes(ctx context.Context, pids []int) (int64, bool) {
	if len(pids) == 0 {
		return 0, false
	}
	if runtime.GOOS == "linux" {
		return sampleLinuxProcRSSBytes(pids)
	}
	if total, measured, supported := platforms.ProcessTreeRSSBytesNative(pids); supported {
		return total, measured
	}
	parts := make([]string, len(pids))
	for i, pid := range pids {
		parts[i] = strconv.Itoa(pid)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, memoryCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "ps", "-o", "rss=", "-p", strings.Join(parts, ","))
	var out bytes.Buffer
	cmd.Stdout = &out
	_ = cmd.Run()
	if cmdCtx.Err() != nil {
		return 0, false
	}
	var totalKB int64
	measured := false
	for _, line := range strings.Split(out.String(), "\n") {
		if kb, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64); err == nil && kb >= 0 {
			totalKB += kb
			measured = true
		}
	}
	if !measured {
		return 0, false
	}
	return totalKB * 1024, true
}

func sampleLinuxProcRSSBytes(pids []int) (int64, bool) {
	pageSize := int64(os.Getpagesize())
	var total int64
	measured := false
	for _, pid := range pids {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
		if err != nil {
			continue
		}
		fields := strings.Fields(string(raw))
		if len(fields) < 2 {
			continue
		}
		if pages, err := strconv.ParseInt(fields[1], 10, 64); err == nil && pages >= 0 {
			total += pages * pageSize
			measured = true
		}
	}
	return total, measured
}
