package tuning

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/supervisor/proctree"
)

var (
	hostTotalRAMOnce sync.Once
	cachedTotalRAM   int64
)

func sampleUnixPSRSSBytes(ctx context.Context, pids []int) (int64, bool) {
	if len(pids) == 0 {
		return 0, false
	}
	parts := make([]string, len(pids))
	for i, pid := range pids {
		parts[i] = strconv.Itoa(pid)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "ps", "-o", "rss=", "-p", strings.Join(parts, ","))
	var out proctree.BoundedOutput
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

func defaultDetectHostTotalRAM() int64 {
	hostTotalRAMOnce.Do(func() {
		switch runtime.GOOS {
		case "darwin":
			if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
				if n, parseErr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); parseErr == nil && n > 0 {
					cachedTotalRAM = n
				}
			}
		case "linux":
			if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
				for _, line := range strings.Split(string(raw), "\n") {
					if strings.HasPrefix(line, "MemTotal:") {
						fields := strings.Fields(line)
						if len(fields) >= 2 {
							if kb, parseErr := strconv.ParseInt(fields[1], 10, 64); parseErr == nil && kb > 0 {
								cachedTotalRAM = kb * 1024
								break
							}
						}
					}
				}
			}
		}
	})
	return cachedTotalRAM
}
