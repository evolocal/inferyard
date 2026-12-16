package core

import (
	"encoding/json"
	"errors"
	"inferyard/internal/evidence"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

// Cached metadata entries stored in serviceCaches (guarded by serviceCaches.mu).
// All cached payloads are treated as immutable after insertion and deep-cloned
// on return outside serviceCaches.mu.

type cachedRemoteMeta struct {
	size, modTime int64
	meta          RemoteReportImportMeta
}

type cachedSweepEntry struct {
	size, modTime int64
	rec           SweepRecord
}

type cachedBatchMeta struct {
	hasBatchValid  bool
	batchSig       fileStatSig
	batchValid     bool
	hasSpeedCheck  bool
	planSig        fileStatSig
	isContextSpeed bool
}

type cachedExclusivityEntry struct {
	path          string
	size, modTime int64
	store         exclusivityStore
}

// runParallelBounded executes fn(0..n-1) across up to min(GOMAXPROCS, maxWorkers)
// goroutines using dynamic work-stealing. Each index i is executed once.
func runParallelBounded(n, maxWorkers int, fn func(i int)) {
	if n <= 0 {
		return
	}
	workers := min(n, max(1, min(runtime.GOMAXPROCS(0), maxWorkers)))
	if workers <= 1 {
		for i := range n {
			fn(i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				fn(i)
			}
		}()
	}
	wg.Wait()
}

func (s *Service) readRemoteMetaCached(metaPath, nodeID, remoteReportID string, isCanonical bool) (RemoteReportImportMeta, *ApiError) {
	st, err := os.Lstat(metaPath)
	if err != nil {
		s.evictRemoteMetaCache(metaPath)
		return RemoteReportImportMeta{}, Err("not_found")
	}
	if !st.Mode().IsRegular() {
		s.evictRemoteMetaCache(metaPath)
		return RemoteReportImportMeta{}, Err("report_unreadable")
	}
	cleanPath := metaPath
	if !isCanonical {
		cleanPath = reportCacheKey(metaPath)
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	s.caches.mu.Lock()
	entry, hit := s.caches.remoteMetas[cleanPath]
	s.caches.mu.Unlock()
	if hit && entry.size == size && entry.modTime == modTime {
		if entry.meta.NodeID != nodeID || entry.meta.RemoteReportID != remoteReportID {
			return RemoteReportImportMeta{}, Err("report_unreadable")
		}
		return cloneRemoteReportImportMeta(entry.meta), nil
	}

	raw, err := os.ReadFile(cleanPath)
	if err != nil {
		s.evictRemoteMetaCache(cleanPath)
		return RemoteReportImportMeta{}, Err("not_found")
	}
	var meta RemoteReportImportMeta
	if json.Unmarshal(raw, &meta) != nil || meta.NodeID != nodeID || meta.RemoteReportID != remoteReportID {
		s.evictRemoteMetaCache(cleanPath)
		return RemoteReportImportMeta{}, Err("report_unreadable")
	}
	stored := cachedRemoteMeta{size: size, modTime: modTime, meta: cloneRemoteReportImportMeta(meta)}
	s.caches.mu.Lock()
	if s.caches.remoteMetas == nil {
		s.caches.remoteMetas = map[string]cachedRemoteMeta{}
	} else if len(s.caches.remoteMetas) >= 1024 {
		clear(s.caches.remoteMetas)
	}
	s.caches.remoteMetas[cleanPath] = stored
	s.caches.mu.Unlock()
	return meta, nil
}

func (s *Service) evictRemoteMetaCache(path string) {
	key := reportCacheKey(path)
	parentKey := filepath.Join(reportCacheKey(filepath.Dir(path)), filepath.Base(path))
	s.caches.mu.Lock()
	delete(s.caches.remoteMetas, key)
	delete(s.caches.remoteMetas, parentKey)
	delete(s.caches.remoteMetas, filepath.Clean(path))
	s.caches.mu.Unlock()
}

func (s *Service) evictRemoteCachesUnder(target string) {
	clean := filepath.Clean(target)
	canon, err := canonical(target)
	matches := func(k string) bool {
		if k == clean || strings.HasPrefix(k, clean+string(filepath.Separator)) {
			return true
		}
		return err == nil && (k == canon || strings.HasPrefix(k, canon+string(filepath.Separator)))
	}
	s.caches.mu.Lock()
	defer s.caches.mu.Unlock()
	for k := range s.caches.reports {
		if matches(k) {
			delete(s.caches.reports, k)
		}
	}
	for k := range s.caches.remoteMetas {
		if matches(k) {
			delete(s.caches.remoteMetas, k)
		}
	}
}

func (s *Service) readSweepRecordCached(path, id string) (SweepRecord, *ApiError) {
	s.sweepIOMu.RLock()
	st, statErr := os.Stat(path)
	if statErr != nil {
		s.sweepIOMu.RUnlock()
		s.evictSweepCache(path)
		if errors.Is(statErr, os.ErrNotExist) {
			return SweepRecord{}, Err("not_found")
		}
		return SweepRecord{}, Err("io_error")
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	if st.Mode().IsRegular() {
		s.caches.mu.Lock()
		entry, hit := s.caches.sweeps[path]
		s.caches.mu.Unlock()
		if hit && entry.size == size && entry.modTime == modTime && entry.rec.ID == id {
			s.sweepIOMu.RUnlock()
			return cloneSweepRecord(entry.rec), nil
		}
	}
	raw, err := readFileRetryWindows(path)
	s.sweepIOMu.RUnlock()
	if errors.Is(err, os.ErrNotExist) {
		s.evictSweepCache(path)
		return SweepRecord{}, Err("not_found")
	}
	if err != nil {
		s.evictSweepCache(path)
		return SweepRecord{}, Err("io_error")
	}
	var rec SweepRecord
	if json.Unmarshal(raw, &rec) != nil || !validSweepRecord(rec, id) {
		s.evictSweepCache(path)
		return SweepRecord{}, Err("sweep_corrupt")
	}
	if !rec.CanRecommend() {
		rec.Recommendation = nil
	}
	if st.Mode().IsRegular() {
		stored := cachedSweepEntry{size: size, modTime: modTime, rec: cloneSweepRecord(rec)}
		s.caches.mu.Lock()
		if s.caches.sweeps == nil {
			s.caches.sweeps = map[string]cachedSweepEntry{}
		} else if len(s.caches.sweeps) >= 512 {
			clear(s.caches.sweeps)
		}
		s.caches.sweeps[path] = stored
		s.caches.mu.Unlock()
	}
	return rec, nil
}

func (s *Service) evictSweepCache(path string) {
	s.caches.mu.Lock()
	delete(s.caches.sweeps, path)
	s.caches.mu.Unlock()
}

func (s *Service) checkBatchValidCached(dir string) bool {
	batchFile := filepath.Join(dir, "batch.json")
	sig, err := lstatSig(batchFile)
	if err != nil || !sig.exists || !sig.regular {
		return false
	}
	s.caches.mu.Lock()
	entry, hit := s.caches.batchMeta[dir]
	s.caches.mu.Unlock()
	if hit && entry.hasBatchValid && entry.batchSig == sig {
		return entry.batchValid
	}
	_, err = evidence.ReadRegularJSONObject(batchFile)
	valid := err == nil
	s.caches.mu.Lock()
	if s.caches.batchMeta == nil {
		s.caches.batchMeta = map[string]cachedBatchMeta{}
	} else if len(s.caches.batchMeta) >= 1024 {
		clear(s.caches.batchMeta)
	}
	cur := s.caches.batchMeta[dir]
	cur.hasBatchValid, cur.batchSig, cur.batchValid = true, sig, valid
	s.caches.batchMeta[dir] = cur
	s.caches.mu.Unlock()
	return valid
}

func (s *Service) isContextSpeedBatchCached(dir string) bool {
	frozenDir := filepath.Join(dir, "frozen-plan")
	dirInfo, dirErr := os.Lstat(frozenDir)
	if os.IsNotExist(dirErr) {
		return false
	}
	if dirErr != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return evidence.IsContextSpeedBatch(dir)
	}
	planFile := filepath.Join(frozenDir, "plan.json")
	sig, err := lstatSig(planFile)
	if err != nil {
		return false
	}
	if !sig.exists {
		return false
	}
	if !sig.regular {
		return evidence.IsContextSpeedBatch(dir)
	}
	s.caches.mu.Lock()
	entry, hit := s.caches.batchMeta[dir]
	s.caches.mu.Unlock()
	if hit && entry.hasSpeedCheck && entry.planSig == sig {
		return entry.isContextSpeed
	}
	res := evidence.IsContextSpeedBatch(dir)
	s.caches.mu.Lock()
	if s.caches.batchMeta == nil {
		s.caches.batchMeta = map[string]cachedBatchMeta{}
	} else if len(s.caches.batchMeta) >= 1024 {
		clear(s.caches.batchMeta)
	}
	cur := s.caches.batchMeta[dir]
	cur.hasSpeedCheck, cur.planSig, cur.isContextSpeed = true, sig, res
	s.caches.batchMeta[dir] = cur
	s.caches.mu.Unlock()
	return res
}

// readExclusivityStoreCachedLocked reads the exclusivity sidecar with stat-based caching.
// Caller must hold s.exclusivityMu.
func (s *Service) readExclusivityStoreCachedLocked(path string) exclusivityStore {
	if path == "" {
		return emptyExclusivityStore()
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		s.evictExclusivityCache()
		return emptyExclusivityStore()
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	s.caches.mu.Lock()
	entry := s.caches.exclusivity
	s.caches.mu.Unlock()
	if entry != nil && entry.path == path && entry.size == size && entry.modTime == modTime {
		return cloneExclusivityStore(entry.store)
	}
	store := readExclusivityStore(path)
	cloned := cloneExclusivityStore(store)
	s.caches.mu.Lock()
	s.caches.exclusivity = &cachedExclusivityEntry{path: path, size: size, modTime: modTime, store: cloned}
	s.caches.mu.Unlock()
	return store
}

func (s *Service) evictExclusivityCache() {
	s.caches.mu.Lock()
	s.caches.exclusivity = nil
	s.caches.mu.Unlock()
}

func emptyExclusivityStore() exclusivityStore {
	return exclusivityStore{
		Runs:    map[string]string{},
		Reports: map[string]string{},
		Details: map[string]ExclusivityEvidence{},
	}
}
