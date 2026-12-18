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

// Table returns a process-table snapshot, reusing a short-lived shared cache
// across concurrent engine monitors and adoption checks within tableCacheTTL.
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

// TableFresh always queries the OS process table directly and refreshes the
// shared cache on success.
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

// InvalidateTableCache drops any cached OS process table snapshot.
func InvalidateTableCache() {
	tableCacheMu.Lock()
	tableCacheRows = nil
	tableCacheAt = time.Time{}
	tableCacheMu.Unlock()
}
