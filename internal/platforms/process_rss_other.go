//go:build !darwin

package platforms

// ProcessTreeRSSBytesNative reports unsupported on non-Darwin platforms (Linux uses /proc/<pid>/statm,
// Windows uses GetProcessMemoryInfo).
func ProcessTreeRSSBytesNative([]int) (int64, bool, bool) {
	return 0, false, false
}
