package platforms

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"
)

const interferenceNvidiaTimeout = 1500 * time.Millisecond

func sampleNVIDIAComputeApps(ctx context.Context) map[int]int64 {
	exe := FindNVIDIASMI()
	if exe == "" {
		return nil
	}
	qCtx, cancel := context.WithTimeout(ctx, interferenceNvidiaTimeout)
	defer cancel()
	stdout, exitCode, err := defaultNvidiaGPURun(qCtx, exe, nvidiaGPUQueryArgs)
	if err != nil || exitCode != 0 {
		return nil
	}
	return parseNVIDIAComputeAppsByPID(stdout)
}

func parseNVIDIAComputeAppsByPID(stdout string) map[int]int64 {
	out := make(map[int]int64)
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) != 2 {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil || pid <= 0 {
			continue
		}
		mib, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err != nil || math.IsNaN(mib) || math.IsInf(mib, 0) || mib <= 0 {
			continue
		}
		bytesF := mib * float64(MIB)
		if bytesF > float64(math.MaxInt64) {
			continue
		}
		out[pid] += int64(bytesF)
	}
	return out
}
