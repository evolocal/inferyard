//go:build !darwin && !linux && !windows

package platforms

import (
	"context"
	"errors"
)

func sampleProcessesPlatform(_ context.Context, _ bool) ([]rawProcSample, error) {
	return nil, errors.New("unsupported_platform")
}
