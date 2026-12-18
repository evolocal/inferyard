package supervisor

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/supervisor/proctree"
)

const (
	bytesPerGiB      = 1024.0 * 1024.0 * 1024.0
	memoryCmdTimeout = 2 * time.Second
)

// HasNvidiaGPUQuery reports whether NVIDIA per-process GPU memory can be queried
// via native NVML or nvidia-smi.
func HasNvidiaGPUQuery() bool {
	return platforms.HasNvidiaGPUQuery()
}

// SamplePIDsRSSBytes sums resident memory bytes across clean positive PIDs using
// native OS APIs (macOS libproc, Linux /proc/<pid>/statm, Windows GetProcessMemoryInfo),
// falling back to ps on Unix when native probing is unavailable.
func SamplePIDsRSSBytes(ctx context.Context, pids []int) (int64, bool) {
	clean := proctree.UniquePositivePIDs(pids)
	if len(clean) == 0 {
		return 0, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return samplePIDsRSSBytesPlatform(ctx, clean)
}

// SampleProcessTreeMemoryBytes returns total RSS bytes (plus NVIDIA compute VRAM
// bytes when includeVRAM is true) across pids.
func SampleProcessTreeMemoryBytes(ctx context.Context, pids []int, includeVRAM bool) (int64, bool) {
	clean := proctree.UniquePositivePIDs(pids)
	if len(clean) == 0 {
		return 0, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rssBytes, measured := samplePIDsRSSBytesPlatform(ctx, clean)
	if !measured {
		return 0, false
	}
	total := rssBytes
	if includeVRAM {
		total += platforms.QueryNvidiaProcessTreeVRAMBytes(ctx, clean)
	}
	return total, true
}

// SampleProcessTreeMemoryGB samples total RSS (+ optional NVIDIA VRAM) across
// pids and returns the rounded value in GiB (minimum 0.01 GiB when > 0), or nil
// if no process memory could be measured.
func SampleProcessTreeMemoryGB(ctx context.Context, pids []int, includeVRAM bool) *float64 {
	totalBytes, measured := SampleProcessTreeMemoryBytes(ctx, pids, includeVRAM)
	if !measured || totalBytes <= 0 {
		return nil
	}
	rounded := max(math.Round((float64(totalBytes)/bytesPerGiB)*100)/100, 0.01)
	return &rounded
}

// SampleVerifiedTreeMemoryBytes verifies root (pid, startTicks), discovers live
// worker descendants via ops, and samples total RSS (+ optional NVIDIA VRAM).
func SampleVerifiedTreeMemoryBytes(
	ctx context.Context, ops proctree.Ops, pid, startTicks int64, includeVRAM bool,
) *int64 {
	if pid <= 0 || startTicks <= 0 {
		return nil
	}
	root := proctree.Identity{PID: pid, StartTicks: startTicks}
	same, err := ops.SameProcess(root)
	if err != nil || !same {
		return nil
	}
	var pgid int64
	readGroup := ops.ReadGroup
	if readGroup == nil {
		readGroup = proctree.ReadGroup
	}
	if g, gErr := readGroup(pid); gErr == nil && g == pid {
		pgid = g
	}
	workers, _ := ops.DiscoverWorkers(root, pgid, nil, false)
	pids := make([]int, 0, len(workers)+1)
	pids = append(pids, int(pid))
	for _, w := range workers {
		pids = append(pids, int(w.PID))
	}
	total, measured := SampleProcessTreeMemoryBytes(ctx, pids, includeVRAM)
	if !measured {
		return nil
	}
	return &total
}

// ParsePSRSSOutputBytes parses newline-delimited KiB values from `ps -o rss=`.
func ParsePSRSSOutputBytes(output []byte) (int64, bool) {
	var totalKB int64
	measured := false
	for _, line := range strings.Split(string(output), "\n") {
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
