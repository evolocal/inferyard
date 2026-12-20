//go:build !linux && !windows

package platforms

func nvmlAvailablePlatform() bool                                  { return false }
func queryNVMLComputeProcessesPlatform() ([]nvmlComputeProc, bool) { return nil, false }
