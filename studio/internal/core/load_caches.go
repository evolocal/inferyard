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

type cachedBatchMeta struct {
	hasBatchValid  bool
	batchSig       fileStatSig
	batchValid     bool
	hasSpeedCheck  bool
	planSig        fileStatSig
	isContextSpeed bool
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

// readRemoteMetaFile reads legacy disk import_meta.json directly when a remote report
// has not yet been imported into studio.db (no redundant in-memory cache).
func readRemoteMetaFile(metaPath, nodeID, remoteReportID string) (RemoteReportImportMeta, *ApiError) {
	st, err := os.Lstat(metaPath)
	if err != nil {
		return RemoteReportImportMeta{}, Err("not_found")
	}
	if !st.Mode().IsRegular() {
		return RemoteReportImportMeta{}, Err("report_unreadable")
	}
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return RemoteReportImportMeta{}, Err("not_found")
	}
	var meta RemoteReportImportMeta
	if json.Unmarshal(raw, &meta) != nil || meta.NodeID != nodeID || meta.RemoteReportID != remoteReportID {
		return RemoteReportImportMeta{}, Err("report_unreadable")
	}
	return meta, nil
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
}

// readSweepRecordFile reads legacy disk sweeps/<id>.json directly when not served from
// workspace.db (no redundant in-memory cache).
func (s *Service) readSweepRecordFile(path, id string) (SweepRecord, *ApiError) {
	s.sweepIOMu.RLock()
	raw, err := readFileRetryWindows(path)
	s.sweepIOMu.RUnlock()
	if errors.Is(err, os.ErrNotExist) {
		return SweepRecord{}, Err("not_found")
	}
	if err != nil {
		return SweepRecord{}, Err("io_error")
	}
	var rec SweepRecord
	if json.Unmarshal(raw, &rec) != nil || !validSweepRecord(rec, id) {
		return SweepRecord{}, Err("sweep_corrupt")
	}
	if !rec.CanRecommend() {
		rec.Recommendation = nil
	}
	return rec, nil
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

func emptyExclusivityStore() exclusivityStore {
	return exclusivityStore{
		Runs:    map[string]string{},
		Reports: map[string]string{},
		Details: map[string]ExclusivityEvidence{},
	}
}
