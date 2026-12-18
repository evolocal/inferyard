//go:build !windows

package supervisor

import (
	"context"
	"os/exec"
	"strconv"
	"strings"

	"inferyard/internal/supervisor/proctree"
)

func samplePSRSSBytes(ctx context.Context, pids []int) (int64, bool) {
	if len(pids) == 0 {
		return 0, false
	}
	parts := make([]string, len(pids))
	for i, pid := range pids {
		parts[i] = strconv.Itoa(pid)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, memoryCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "ps", "-o", "rss=", "-p", strings.Join(parts, ","))
	var out proctree.BoundedOutput
	cmd.Stdout = &out
	_ = cmd.Run()
	if cmdCtx.Err() != nil {
		return 0, false
	}
	return ParsePSRSSOutputBytes(out.Bytes())
}
