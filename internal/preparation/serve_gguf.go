package preparation

import (
	"context"

	"inferyard/internal/config"
	"inferyard/internal/fileio"
)

type preloadedGGUF struct {
	path           string
	meta           map[string]any
	tensorCount    int64
	hasTensorCount bool
}

func preloadServeGGUF(ctx context.Context, model string) *preloadedGGUF {
	if !fileio.IsRegularFile(model) || !config.IsGGUFPath(model) {
		return nil
	}
	md, tc, hasTC, err := config.ReadGGUFMetadataWithTensorCount(ctx, model)
	if err != nil {
		return nil
	}
	return &preloadedGGUF{
		path:           model,
		meta:           md,
		tensorCount:    tc,
		hasTensorCount: hasTC,
	}
}

func (p *preloadedGGUF) matches(model string) bool {
	return p != nil && p.path == model
}
