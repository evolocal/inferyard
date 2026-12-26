package proctree

import (
	"slices"
	"sync"
	"time"
)

const tableCacheTTL = time.Second

var (
	tableCacheMu   sync.Mutex
	tableCacheRows []Row
	tableCacheAt   time.Time
)

func Table() ([]Row, error) {
	tableCacheMu.Lock()
	defer tableCacheMu.Unlock()
	if !tableCacheAt.IsZero() && time.Since(tableCacheAt) < tableCacheTTL {
		return slices.Clone(tableCacheRows), nil
	}
	rows, err := tableRaw()
	if err != nil {
		return nil, err
	}
	tableCacheRows = slices.Clone(rows)
	tableCacheAt = time.Now()
	return rows, nil
}

func TableFresh() ([]Row, error) {
	tableCacheMu.Lock()
	defer tableCacheMu.Unlock()
	rows, err := tableRaw()
	if err != nil {
		return nil, err
	}
	tableCacheRows = slices.Clone(rows)
	tableCacheAt = time.Now()
	return rows, nil
}

func InvalidateTableCache() {
	tableCacheMu.Lock()
	tableCacheRows = nil
	tableCacheAt = time.Time{}
	tableCacheMu.Unlock()
}
