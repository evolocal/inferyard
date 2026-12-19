package pages

import (
	"sync"
	"time"
)

const (
	logTailRefreshInterval = 750 * time.Millisecond
	logTailCacheLimit      = 32
)

type logTailEntry struct {
	text      string
	err       error
	loaded    bool
	loading   bool
	fetchedAt time.Time
}

type logTailCache struct {
	mu      sync.Mutex
	entries map[string]logTailEntry
}

func sameLogTailErr(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Error() == b.Error()
}

func (s *viewState) cachedLogTail(key string, read func() (string, error)) (string, error, bool) {
	if key == "" || read == nil {
		return "", nil, true
	}
	now := time.Now()
	s.logTails.mu.Lock()
	entry := s.logTails.entries[key]
	if entry.loaded && now.Sub(entry.fetchedAt) < logTailRefreshInterval {
		s.logTails.mu.Unlock()
		return entry.text, entry.err, true
	}
	if entry.loading {
		s.logTails.mu.Unlock()
		return entry.text, entry.err, entry.loaded
	}
	if s.win == nil && s.updateWindow == nil {
		s.logTails.mu.Unlock()
		tail, err := read()
		s.logTails.mu.Lock()
		s.storeLogTailLocked(key, tail, err, now)
		s.logTails.mu.Unlock()
		return tail, err, true
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		s.logTails.mu.Unlock()
		return entry.text, entry.err, entry.loaded
	}
	entry.loading = true
	s.setLogTailEntryLocked(key, entry)
	s.logTails.mu.Unlock()
	go func() {
		tail, err := read()
		fetchedAt := time.Now()
		s.logTails.mu.Lock()
		prev := s.logTails.entries[key]
		if prev.loaded && prev.text == tail && sameLogTailErr(prev.err, err) {
			prev.loading = false
			prev.fetchedAt = fetchedAt
			s.setLogTailEntryLocked(key, prev)
			s.logTails.mu.Unlock()
			return
		}
		s.logTails.mu.Unlock()
		s.updateViewIfActive(func() {
			s.storeLogTail(key, tail, err, fetchedAt)
			s.backfillFeedbackLogTail(key, tail)
		})
	}()
	return entry.text, entry.err, entry.loaded
}

func (s *viewState) peekLoadedLogTail(key string) (string, bool) {
	if key == "" {
		return "", false
	}
	s.logTails.mu.Lock()
	defer s.logTails.mu.Unlock()
	entry, ok := s.logTails.entries[key]
	if !ok || !entry.loaded {
		return "", false
	}
	return entry.text, true
}

func (s *viewState) storeLogTail(key, text string, err error, at time.Time) {
	s.logTails.mu.Lock()
	defer s.logTails.mu.Unlock()
	s.storeLogTailLocked(key, text, err, at)
}

func (s *viewState) storeLogTailLocked(key, text string, err error, at time.Time) {
	s.setLogTailEntryLocked(key, logTailEntry{
		text:      text,
		err:       err,
		loaded:    true,
		loading:   false,
		fetchedAt: at,
	})
}

func (s *viewState) setLogTailEntryLocked(key string, entry logTailEntry) {
	if s.logTails.entries == nil {
		s.logTails.entries = map[string]logTailEntry{}
	}
	if _, exists := s.logTails.entries[key]; !exists && len(s.logTails.entries) >= logTailCacheLimit {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range s.logTails.entries {
			if v.loading {
				continue
			}
			if oldestKey == "" || v.fetchedAt.Before(oldestAt) {
				oldestKey, oldestAt = k, v.fetchedAt
			}
		}
		if oldestKey != "" {
			delete(s.logTails.entries, oldestKey)
		}
	}
	s.logTails.entries[key] = entry
}
