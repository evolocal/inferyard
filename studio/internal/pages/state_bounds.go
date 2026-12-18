package pages

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
)

const (
	maxDynamicPageScrolls     = 32
	maxPageWindowStateEntries = 512
)

func isFixedPageScrollKey(key string) bool {
	switch key {
	case "overview", "chat", "services",
		"models", "models/installed", "models/downloadable",
		"engines",
		"benchmarks", "benchmarks/history", "detail",
		"reports", "reports/speed", "reports/speed-detail", "reports/sweeps", "reports/compare",
		"leaderboard", "space",
		"settings", "settings/about":
		return true
	default:
		return false
	}
}

func (s *viewState) touchPageScroll(key string) *ui.ScrollState {
	if s.scrolls == nil {
		s.scrolls = map[string]*ui.ScrollState{}
	}
	sc := s.scrolls[key]
	if sc == nil {
		sc = ui.NewScrollState()
		s.scrolls[key] = sc
	}
	if isFixedPageScrollKey(key) {
		return sc
	}
	if idx := slices.Index(s.scrollOrder, key); idx >= 0 {
		if idx != len(s.scrollOrder)-1 {
			copy(s.scrollOrder[idx:], s.scrollOrder[idx+1:])
			s.scrollOrder[len(s.scrollOrder)-1] = key
		}
	} else {
		s.scrollOrder = append(s.scrollOrder, key)
	}
	for len(s.scrollOrder) > maxDynamicPageScrolls {
		evict := s.scrollOrder[0]
		s.scrollOrder = s.scrollOrder[1:]
		if evict != key {
			delete(s.scrolls, evict)
		}
	}
	return sc
}

type pageCtxEntry struct {
	val      any
	lastUsed uint64
}

func isPinnedPageWindowKey(key any) bool {
	s, ok := key.(string)
	return ok && strings.HasPrefix(s, "pages.")
}

func (b *pageCtxBucket) evictIfOverLimitLocked(limit int) {
	if len(b.values) < limit {
		return
	}
	type candidate struct {
		key      any
		lastUsed uint64
	}
	cands := make([]candidate, 0, len(b.values))
	for k, e := range b.values {
		if isPinnedPageWindowKey(k) {
			continue
		}
		cands = append(cands, candidate{key: k, lastUsed: e.lastUsed})
	}
	if len(cands) == 0 {
		return
	}
	slices.SortFunc(cands, func(a, b candidate) int {
		if a.lastUsed < b.lastUsed {
			return -1
		}
		if a.lastUsed > b.lastUsed {
			return 1
		}
		return 0
	})
	dropCount := max(1, len(cands)/4)
	for i := range dropCount {
		delete(b.values, cands[i].key)
	}
}
