//go:build !darwin

package platforms

func ProcessTreeRSSBytesNative(_ []int) (int64, bool, bool) { return 0, false, false }
