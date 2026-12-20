//go:build !darwin

package platforms

// ProcessTreeRSSBytesNative is only supported natively on macOS.
func ProcessTreeRSSBytesNative(_ []int) (int64, bool, bool) {
	return 0, false, false
}
