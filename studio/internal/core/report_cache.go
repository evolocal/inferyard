package core

import (
	"context"
	"inferyard/internal/evidence"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxCachedFullReports       = 6
	maxCachedReportMetas       = 1024
	maxCachedSweepCaseQuality  = 512
)

type cachedSweepCaseQualities struct {
	size, modTime int64
	runIDs        []string
	qualities     []map[string]string
}

// serviceCaches caches parsed reports, run inputs/scans, speed results,
// candidate descriptions, and workspace progress snapshots.
// Invariant: cached payloads are deep-cloned before insertion and treated as
// strictly immutable while stored, allowing readers to clone outside mu.
type serviceCaches struct {
	mu                 sync.Mutex
	reports            map[string]cachedStudioReport
	reportAccessSeq    uint64
	reportMetas        map[string]cachedStudioReportMetaEntry
	sweepCaseQualities map[string]cachedSweepCaseQualities
	remoteMetas        map[string]cachedRemoteMeta
	runInputs          map[string]cachedRunInputs
	speedResults       map[string]cachedSpeedResult
	candidates         map[string]cachedCandidateDesc
	runs               map[string]cachedRunScan
	batchMeta          map[string]cachedBatchMeta
	sweeps             map[string]cachedSweepEntry
	speedTasks         map[string]cachedSpeedTask
	speedPlans         map[string]cachedSpeedPlan
	speedFrozenConfigs map[string]cachedSpeedFrozenConfig
	servePlans         map[string]inferyard.ServePlan
	exclusivity        *cachedExclusivityEntry
	progress           *cachedProgressEntry
	registry           *cachedRegistryEntry
	enginesSnap        *cachedEnginesSnapshot
}

func (c *serviceCaches) clearAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports, c.reportAccessSeq, c.reportMetas, c.sweepCaseQualities, c.remoteMetas = nil, 0, nil, nil, nil
	c.runInputs, c.speedResults = nil, nil
	c.candidates, c.runs, c.batchMeta, c.sweeps = nil, nil, nil, nil
	c.speedTasks, c.speedPlans, c.speedFrozenConfigs, c.servePlans = nil, nil, nil, nil
	c.exclusivity, c.progress, c.registry, c.enginesSnap = nil, nil, nil, nil
}

func (s *Service) evictProgressCache() {
	s.caches.mu.Lock()
	s.caches.progress = nil
	s.caches.mu.Unlock()
}

type cachedRunInputs struct {
	size, modTime                          int64
	engineFamily, modelPath, reasoningMode string
	contextSize                            int64
}

type cachedSpeedResult struct {
	size, modTime    int64
	cliPath, planSHA string
	result           inferyard.ContextSpeedResult
}

type cachedCandidateDesc struct {
	size, modTime             int64
	cliKey, installsKey       string
	enginePath                string
	engineSize, engineMTime   int64
	installPath               string
	installSize, installMTime int64
	workDir                   string
	modelPath                 string
	modelSize, modelMTime     int64
	desc                      inferyard.CandidateDescription
}

type fileStatSig struct {
	exists, regular, compressed bool
	size, modTime               int64
}

type cachedRunScan struct {
	batchPath         string
	inputsSig         fileStatSig
	manifestSig       fileStatSig
	eventsSig         fileStatSig
	isContextSpeed    bool
	id, path          string
	sealed            bool
	trialID           string
	relation          string
	parentRunID       string
	planTrialIDs      []string
	baseSummary       RunSummary
	resumableByEvents bool
}

func reportCacheKey(p string) string {
	if resolved, err := canonical(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

func (s *Service) loadStudioReportEntry(
	studioJSONPath string,
	knownInfo os.FileInfo,
	pathIsCanonical bool,
	enrichFromInputs bool,
) (cachedStudioReport, os.FileInfo, error) {
	cleanPath := studioJSONPath
	if !pathIsCanonical {
		cleanPath = reportCacheKey(studioJSONPath)
	}
	st := knownInfo
	if st == nil {
		var err error
		st, err = os.Stat(cleanPath)
		if err != nil {
			s.evictStudioReportCache(cleanPath)
			return cachedStudioReport{}, nil, err
		}
	}
	if !st.Mode().IsRegular() {
		s.evictStudioReportCache(cleanPath)
		return cachedStudioReport{}, nil, os.ErrInvalid
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	s.caches.mu.Lock()
	entry, hit := s.caches.reports[cleanPath]
	if hit && entry.size == size && entry.modTime == modTime {
		s.caches.reportAccessSeq++
		entry.lastUsed = s.caches.reportAccessSeq
		s.caches.reports[cleanPath] = entry
		s.caches.mu.Unlock()
		return entry, st, nil
	}
	s.caches.mu.Unlock()

	reportID := filepath.Base(filepath.Dir(cleanPath))
	isLocalWorkspaceReport := s.isLocalWorkspaceReportPath(cleanPath)
	var raw []byte
	fromDB := false
	if isLocalWorkspaceReport {
		if dbRaw, ok := s.loadReportPayloadFromWorkspaceDB(reportID, size, modTime); ok {
			raw = dbRaw
			fromDB = true
		}
	}
	if !fromDB {
		var err error
		raw, err = os.ReadFile(cleanPath)
		if err != nil {
			s.evictStudioReportCache(cleanPath)
			return cachedStudioReport{}, st, err
		}
	}
	report, err := inferyard.ParseStudioReport(raw)
	if err != nil {
		s.evictStudioReportCache(cleanPath)
		return cachedStudioReport{}, st, err
	}
	if enrichFromInputs {
		s.enrichStudioReportFromInputs(&report, filepath.Dir(cleanPath))
	}
	meta := buildStudioReportMeta(report)
	if isLocalWorkspaceReport && !fromDB {
		if wdb := s.workspaceDBForRead(); wdb != nil {
			s.upsertReportInWorkspaceDB(wdb, filepath.Dir(cleanPath), raw, meta, st)
		}
	}
	stored := cachedStudioReport{
		size:    size,
		modTime: modTime,
		report:  report,
		meta:    meta,
	}
	s.caches.mu.Lock()
	s.caches.putReportMetaLocked(cleanPath, size, modTime, meta)
	s.caches.putReportBodyLocked(cleanPath, stored)
	s.caches.mu.Unlock()
	return stored, st, nil
}

func (s *Service) isLocalWorkspaceReportPath(cleanStudioJSONPath string) bool {
	if s == nil {
		return false
	}
	root := s.reportsRoot(s.userSettings())
	if root == nil || *root == "" {
		return false
	}
	canonRoot, err := canonical(*root)
	if err != nil {
		canonRoot = filepath.Clean(*root)
	}
	return isPathUnderDir(filepath.Dir(cleanStudioJSONPath), canonRoot)
}

func (s *Service) loadStudioReport(studioJSONPath string) (inferyard.StudioReport, os.FileInfo, error) {
	return s.loadStudioReportWithOptions(studioJSONPath, nil, false, true)
}

func (s *Service) loadStudioReportWithOptions(
	studioJSONPath string,
	knownInfo os.FileInfo,
	pathIsCanonical bool,
	enrichFromInputs bool,
) (inferyard.StudioReport, os.FileInfo, error) {
	entry, st, err := s.loadStudioReportEntry(studioJSONPath, knownInfo, pathIsCanonical, enrichFromInputs)
	if err != nil {
		return inferyard.StudioReport{}, st, err
	}
	return cloneStudioReport(entry.report), st, nil
}

func (s *Service) loadStudioReportMeta(
	studioJSONPath string,
	knownInfo os.FileInfo,
	pathIsCanonical bool,
	enrichFromInputs bool,
) (cachedStudioReportMeta, os.FileInfo, error) {
	cleanPath := studioJSONPath
	if !pathIsCanonical {
		cleanPath = reportCacheKey(studioJSONPath)
	}
	st := knownInfo
	if st == nil {
		var err error
		st, err = os.Stat(cleanPath)
		if err != nil {
			s.evictStudioReportCache(cleanPath)
			return cachedStudioReportMeta{}, nil, err
		}
	}
	if !st.Mode().IsRegular() {
		s.evictStudioReportCache(cleanPath)
		return cachedStudioReportMeta{}, nil, os.ErrInvalid
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	s.caches.mu.Lock()
	if metaEntry, hit := s.caches.reportMetas[cleanPath]; hit && metaEntry.size == size && metaEntry.modTime == modTime {
		s.caches.mu.Unlock()
		return cloneStudioReportMeta(metaEntry.meta), st, nil
	}
	s.caches.mu.Unlock()

	if s.isLocalWorkspaceReportPath(cleanPath) {
		if dbMeta, ok := s.lookupReportMetaFromWorkspaceDB(filepath.Base(filepath.Dir(cleanPath)), cleanPath, size, modTime); ok {
			return dbMeta, st, nil
		}
	}

	entry, st, err := s.loadStudioReportEntry(cleanPath, st, true, enrichFromInputs)
	if err != nil {
		return cachedStudioReportMeta{}, st, err
	}
	return cloneStudioReportMeta(entry.meta), st, nil
}

func (s *Service) reportMeta(reference string) (cachedStudioReportMeta, *ApiError) {
	path, e := s.resolveReportStudioJSON(reference)
	if e != nil {
		return cachedStudioReportMeta{}, e
	}
	meta, _, err := s.loadStudioReportMeta(path, nil, false, true)
	if err != nil {
		return cachedStudioReportMeta{}, reportUnreadable()
	}
	return meta, nil
}

func (s *Service) evictStudioReportCache(cleanPath string) {
	key := reportCacheKey(cleanPath)
	clean := filepath.Clean(cleanPath)
	s.caches.mu.Lock()
	delete(s.caches.reports, key)
	delete(s.caches.reports, clean)
	delete(s.caches.reportMetas, key)
	delete(s.caches.reportMetas, clean)
	s.caches.mu.Unlock()
}

func (s *Service) CachedReportIndex(reference string) (*ReportIndex, bool) {
	var path string
	var st os.FileInfo
	if strings.HasPrefix(reference, remoteReportRefPrefix) {
		parts := strings.Split(strings.TrimPrefix(reference, remoteReportRefPrefix), "/")
		if len(parts) != 2 || !validNodeID(parts[0]) || !validRemoteCacheID(parts[1]) {
			return nil, false
		}
		if sdb, err := s.studioDB(false); err == nil && sdb != nil {
			scopeKey := s.remoteReportsScopeKey()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, updatedAt, found, qErr := sdb.getRemoteReportMeta(ctx, scopeKey, parts[0], parts[1])
			cancel()
			if qErr == nil && found {
				return s.lookupRemoteReportLRU(scopeKey, parts[0], parts[1], updatedAt)
			}
		}
		dir, apiErr := s.remoteReportDir(parts[0], parts[1], false)
		if apiErr != nil {
			return nil, false
		}
		path = filepath.Join(dir, "studio.json")
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			s.evictStudioReportCache(path)
			return nil, false
		}
		st = info
	} else {
		var e *ApiError
		path, e = s.resolveReportStudioJSON(reference)
		if e != nil {
			return nil, false
		}
	}
	cleanPath := reportCacheKey(path)
	if st == nil {
		var err error
		st, err = os.Stat(cleanPath)
		if err != nil || !st.Mode().IsRegular() {
			return nil, false
		}
	}
	s.caches.mu.Lock()
	entry, ok := s.caches.reports[cleanPath]
	if ok && entry.size == st.Size() && entry.modTime == st.ModTime().UnixNano() {
		s.caches.reportAccessSeq++
		entry.lastUsed = s.caches.reportAccessSeq
		s.caches.reports[cleanPath] = entry
		s.caches.mu.Unlock()
		copied := cloneStudioReport(entry.report)
		return &copied, true
	}
	s.caches.mu.Unlock()
	return nil, false
}

func (s *Service) enrichStudioReportFromInputs(report *inferyard.StudioReport, reportDir string) {
	if report == nil {
		return
	}
	for i := range report.Runs {
		run := &report.Runs[i]
		needFamily := run.Profile.Engine.Family == nil || strings.TrimSpace(*run.Profile.Engine.Family) == ""
		needContext := run.ContextSize == nil
		if !needFamily && !needContext {
			continue
		}
		inputs := s.readRunInputsConfigCached(run.Source.Path, reportDir)
		fam, ctxSize := inputs.engineFamily, inputs.contextSize
		if needFamily && fam != "" {
			run.Profile.Engine.Family = ptr(fam)
		}
		if needContext && ctxSize > 0 {
			run.ContextSize = ptr(ctxSize)
		}
	}
}

func (s *Service) primeRunInputsConfigCache(inputsPath string, sig fileStatSig, entry cachedRunInputs) {
	if !sig.exists || !sig.regular {
		return
	}
	entry.size, entry.modTime = sig.size, sig.modTime
	clean := filepath.Clean(inputsPath)
	s.caches.mu.Lock()
	if s.caches.runInputs == nil {
		s.caches.runInputs = map[string]cachedRunInputs{}
	} else if len(s.caches.runInputs) >= 1024 {
		clear(s.caches.runInputs)
	}
	s.caches.runInputs[clean] = entry
	s.caches.mu.Unlock()
}

func (s *Service) readRunInputsConfigCached(sourcePath, reportDir string) cachedRunInputs {
	p := strings.TrimSpace(sourcePath)
	if p == "" {
		return cachedRunInputs{}
	}
	if !filepath.IsAbs(p) && reportDir != "" {
		p = filepath.Join(reportDir, p)
	}
	inputsPath := filepath.Clean(filepath.Join(p, "inputs.json"))
	st, err := os.Stat(inputsPath)
	if err != nil || !st.Mode().IsRegular() {
		return cachedRunInputs{}
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	s.caches.mu.Lock()
	if entry, ok := s.caches.runInputs[inputsPath]; ok && entry.size == size && entry.modTime == modTime {
		s.caches.mu.Unlock()
		return entry
	}
	s.caches.mu.Unlock()

	if canonPath := reportCacheKey(inputsPath); canonPath != inputsPath {
		s.caches.mu.Lock()
		if entry, ok := s.caches.runInputs[canonPath]; ok && entry.size == size && entry.modTime == modTime {
			if len(s.caches.runInputs) >= 1024 {
				clear(s.caches.runInputs)
			}
			s.caches.runInputs[inputsPath] = entry
			s.caches.mu.Unlock()
			return entry
		}
		s.caches.mu.Unlock()
	}

	if dbEntry, ok := s.lookupRunInputsFromWorkspaceDB(p); ok {
		dbEntry.size, dbEntry.modTime = size, modTime
		s.caches.mu.Lock()
		if s.caches.runInputs == nil {
			s.caches.runInputs = map[string]cachedRunInputs{}
		} else if len(s.caches.runInputs) >= 1024 {
			clear(s.caches.runInputs)
		}
		s.caches.runInputs[inputsPath] = dbEntry
		s.caches.mu.Unlock()
		return dbEntry
	}

	entry := readRunInputsConfig(inputsPath)
	entry.size, entry.modTime = size, modTime
	s.caches.mu.Lock()
	if s.caches.runInputs == nil {
		s.caches.runInputs = map[string]cachedRunInputs{}
	} else if len(s.caches.runInputs) >= 1024 {
		clear(s.caches.runInputs)
	}
	s.caches.runInputs[inputsPath] = entry
	s.caches.mu.Unlock()
	return entry
}

func (s *Service) cachedSpeedResultGet(batchPath, cliPath, planSHA string) (inferyard.ContextSpeedResult, bool) {
	st, err := os.Stat(filepath.Join(batchPath, "batch.json"))
	if err != nil || !st.Mode().IsRegular() {
		return inferyard.ContextSpeedResult{}, false
	}
	s.caches.mu.Lock()
	entry, ok := s.caches.speedResults[batchPath]
	s.caches.mu.Unlock()
	if !ok || entry.size != st.Size() || entry.modTime != st.ModTime().UnixNano() || entry.cliPath != cliPath || entry.planSHA != planSHA {
		return inferyard.ContextSpeedResult{}, false
	}
	return cloneContextSpeedResult(entry.result), true
}

func (s *Service) cachedSpeedResultPut(batchPath, cliPath, planSHA string, result inferyard.ContextSpeedResult) {
	st, err := os.Stat(filepath.Join(batchPath, "batch.json"))
	if err != nil || !st.Mode().IsRegular() {
		return
	}
	stored := cachedSpeedResult{
		size: st.Size(), modTime: st.ModTime().UnixNano(), cliPath: cliPath, planSHA: planSHA, result: cloneContextSpeedResult(result),
	}
	s.caches.mu.Lock()
	defer s.caches.mu.Unlock()
	if s.caches.speedResults == nil {
		s.caches.speedResults = map[string]cachedSpeedResult{}
	} else if len(s.caches.speedResults) >= 256 {
		clear(s.caches.speedResults)
	}
	s.caches.speedResults[batchPath] = stored
}

func lstatSig(path string) (fileStatSig, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return fileStatSig{}, nil
	}
	if err != nil {
		return fileStatSig{}, err
	}
	return fileStatSig{exists: true, regular: info.Mode().IsRegular(), size: info.Size(), modTime: info.ModTime().UnixNano()}, nil
}

func readHostDirtyRunID(path string) (string, error) { return evidence.ReadDirtyRunID(path) }
