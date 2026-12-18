//go:build linux

package supervisor

import (
	"context"
	"os"
	"strconv"
	"strings"
)

func samplePIDsRSSBytesPlatform(_ context.Context, pids []int) (int64, bool) {
	pageSize := int64(os.Getpagesize())
	if pageSize <= 0 {
		pageSize = 4096
	}
	var total int64
	measured := false
	for _, pid := range pids {
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm")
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
