package remotenode

import (
	"bytes"
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"inferyard/studio/internal/core/proctree"
)

const (
	defaultMemoryInterval = 3 * time.Second
	memoryDeltaThreshold  = 16 * 1024 * 1024
	memoryCmdTimeout      = 1500 * time.Millisecond
)

func sampleServiceTreeMemoryBytes(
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
	clean := proctree.UniquePositivePIDs(pids)
	rssBytes, measured := samplePIDsRSSBytes(ctx, clean)
	if !measured {
		return nil
	}
	total := rssBytes
	if includeVRAM {
		total += sampleNvidiaVRAMBytes(ctx, clean)
	}
	return &total
}

func sampleNvidiaVRAMBytes(ctx context.Context, pids []int) int64 {
	if len(pids) == 0 {
		return 0
	}
	smi, err := exec.LookPath("nvidia-smi")
	if err != nil || smi == "" {
		return 0
	}
	pidSet := make(map[int]struct{}, len(pids))
	for _, p := range pids {
		pidSet[p] = struct{}{}
	}
	cmdCtx, cancel := context.WithTimeout(ctx, memoryCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, smi, "--query-compute-apps=pid,used_memory", "--format=csv,noheader,nounits")
	var out bytes.Buffer
	cmd.Stdout = &out
	if cmd.Run() != nil {
		return 0
	}
	var total int64
	for _, line := range strings.Split(out.String(), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) != 2 {
			continue
		}
		p, errP := strconv.Atoi(strings.TrimSpace(parts[0]))
		mib, errM := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if errP == nil && errM == nil && mib > 0 {
			if _, ok := pidSet[p]; ok {
				total += int64(mib * 1024 * 1024)
			}
		}
	}
	return total
}

func hasNvidiaSMI() bool {
	_, err := exec.LookPath("nvidia-smi")
	return err == nil
}
