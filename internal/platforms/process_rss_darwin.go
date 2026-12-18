//go:build darwin

package platforms

import (
	"encoding/binary"
	"math"
	"unsafe"
)

// ProcessTreeRSSBytesNative sums resident memory bytes across pids on macOS using
// libproc PROC_PIDTASKINFO directly (avoiding spawning ps). Returns (totalBytes, measured, supported).
func ProcessTreeRSSBytesNative(pids []int) (int64, bool, bool) {
	if len(pids) == 0 {
		return 0, false, true
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return 0, false, false
	}
	var total uint64
	measured := false
	var taskBuf [darwinProcTaskInfoSize]byte
	for _, pid := range pids {
		if pid <= 0 || pid > math.MaxInt32 {
			continue
		}
		if fn.pidinfo(int32(pid), darwinProcPIDTaskInfo, 0, unsafe.Pointer(&taskBuf[0]), darwinProcTaskInfoSize) != darwinProcTaskInfoSize {
			continue
		}
		rss := binary.LittleEndian.Uint64(taskBuf[8:16])
		if rss > math.MaxInt64 || total > uint64(math.MaxInt64)-rss {
			continue
		}
		total += rss
		measured = true
	}
	return int64(total), measured, true
}
