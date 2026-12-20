//go:build !darwin && !windows

package platforms

import "context"

func memPlatformSupported() bool { return false }

func memPlatformIsWindows() bool { return false }

func memCollectPlatformSnapshot(_ context.Context, _ int) (*memSnapshot, error) {
	return nil, errMemUnsupported
}
