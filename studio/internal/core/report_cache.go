package core

import (
	"inferyard/internal/evidence"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// serviceCaches caches parsed reports, run inputs/scans, speed results,
// candidate descriptions, and workspace progress snapshots.
// Invariant: cached payloads are deep-cloned before insertion and treated as
// strictly immutable while stored, allowing readers to clone outside mu.
type serviceCaches struct {
	mu           sync.Mutex
	reports      map[string]cachedStudioReport
	runInputs    map[string]cachedRunInputs
	speedResults map[string]cachedSpeedResult
	candidates   map[string]cachedCandidateDesc
	runs         map[string]cachedRunScan
	progress     *cachedProgressEntry
}

func (c *serviceCaches) clearAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports, c.runInputs, c.speedResults, c.candidates, c.runs, c.progress = nil, nil, nil, nil, nil, nil
}

func (s *Service) evictProgressCache() {
	s.caches.mu.Lock()
	s.caches.progress = nil
	s.caches.mu.Unlock()
}

type cachedStudioReport struct {
	size, modTime int64
	report        inferyard.StudioReport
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

func (s *Service) loadStudioReport(studioJSONPath string) (inferyard.StudioReport, os.FileInfo, error) {
	cleanPath := reportCacheKey(studioJSONPath)
	st, err := os.Stat(cleanPath)
	if err != nil {
		s.evictStudioReportCache(cleanPath)
		return inferyard.StudioReport{}, nil, err
	}
	if !st.Mode().IsRegular() {
		s.evictStudioReportCache(cleanPath)
		return inferyard.StudioReport{}, nil, os.ErrInvalid
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	s.caches.mu.Lock()
	entry, hit := s.caches.reports[cleanPath]
	s.caches.mu.Unlock()
	if hit && entry.size == size && entry.modTime == modTime {
		return cloneStudioReport(entry.report), st, nil
	}

	raw, err := os.ReadFile(cleanPath)
	if err != nil {
		s.evictStudioReportCache(cleanPath)
		return inferyard.StudioReport{}, st, err
	}
	report, err := inferyard.ParseStudioReport(raw)
	if err != nil {
		s.evictStudioReportCache(cleanPath)
		return inferyard.StudioReport{}, st, err
	}
	s.enrichStudioReportFromInputs(&report, filepath.Dir(cleanPath))
	stored := cachedStudioReport{size: size, modTime: modTime, report: cloneStudioReport(report)}
	s.caches.mu.Lock()
	if s.caches.reports == nil {
		s.caches.reports = map[string]cachedStudioReport{}
	} else if len(s.caches.reports) >= 512 {
		clear(s.caches.reports)
	}
	s.caches.reports[cleanPath] = stored
	s.caches.mu.Unlock()
	return report, st, nil
}

func (s *Service) evictStudioReportCache(cleanPath string) {
	key := reportCacheKey(cleanPath)
	s.caches.mu.Lock()
	delete(s.caches.reports, key)
	s.caches.mu.Unlock()
}

func (s *Service) CachedReportIndex(reference string) (*ReportIndex, bool) {
	path, e := s.resolveReportStudioJSON(reference)
	if e != nil {
		return nil, false
	}
	cleanPath := reportCacheKey(path)
	st, err := os.Stat(cleanPath)
	if err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	s.caches.mu.Lock()
	entry, ok := s.caches.reports[cleanPath]
	s.caches.mu.Unlock()
	if !ok || entry.size != st.Size() || entry.modTime != st.ModTime().UnixNano() {
		return nil, false
	}
	copied := cloneStudioReport(entry.report)
	return &copied, true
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

func lstatLogSig(dir, logicalName string) (fileStatSig, error) {
	phys, compressed, exists, err := evidence.ResolveLogName(dir, logicalName)
	if err != nil {
		return fileStatSig{}, err
	}
	if !exists {
		return fileStatSig{}, nil
	}
	sig, err := lstatSig(filepath.Join(dir, phys))
	if err != nil {
		return fileStatSig{}, err
	}
	sig.compressed = compressed
	return sig, nil
}

func readHostDirtyRunID(path string) (string, error) { return evidence.ReadDirtyRunID(path) }

func (s *Service) scanRunCached(dir, batch string) (cachedRunScan, bool) {
	inSig, inErr := lstatSig(filepath.Join(dir, "inputs.json"))
	if inErr != nil || !inSig.exists || !inSig.regular {
		return cachedRunScan{}, false
	}
	manSig, manErr := lstatSig(filepath.Join(dir, "manifest.json"))
	if manErr != nil || (manSig.exists && !manSig.regular) {
		return cachedRunScan{}, false
	}
	evSig, evErr := lstatLogSig(dir, "events.jsonl")
	if evErr != nil || (evSig.exists && !evSig.regular) {
		return cachedRunScan{}, false
	}
	s.caches.mu.Lock()
	entry, hit := s.caches.runs[dir]
	s.caches.mu.Unlock()
	if hit && entry.batchPath == batch && entry.inputsSig == inSig && entry.manifestSig == manSig && entry.eventsSig == evSig {
		return cloneCachedRunScan(entry), true
	}

	r, err := evidence.ReadRun(dir, batch)
	if err != nil {
		return cachedRunScan{}, false
	}
	if evidence.IsContextSpeedRun(r.Inputs) {
		entry := cachedRunScan{batchPath: batch, inputsSig: inSig, manifestSig: manSig, eventsSig: evSig, isContextSpeed: true, id: r.ID, path: dir}
		s.storeCachedRunScan(dir, entry)
		return entry, true
	}

	a := newAggregate(r.Inputs)
	rows, _, tailErr := evidence.TailLog(r.Path, "events.jsonl", evidence.Cursor{})
	if tailErr != nil && !os.IsNotExist(tailErr) {
		return cachedRunScan{}, false
	}
	a.events(rows)

	resumableByEvents := a.Progress.Total != nil && a.Progress.Done < *a.Progress.Total
	if !resumableByEvents {
		durationStarted, durationComplete := false, false
		for _, rec := range rows {
			if rec.EventType == "duration_started" {
				durationStarted = true
			} else if rec.EventType == "duration_closed" {
				durationComplete = str(text(obj(document(rec.Raw)["data"])["reason"])) == "duration_elapsed"
			}
		}
		resumableByEvents = durationStarted && !durationComplete
	}

	docs := obj(document(r.Inputs)["documents"])
	runDoc, configDoc, bundleDoc, planDoc := obj(obj(docs["run"])["payload"]), obj(obj(docs["config"])["payload"]), obj(obj(docs["bundle"])["payload"]), obj(obj(docs["plan"])["payload"])
	var planTrials []string
	if rawTrials, ok := planDoc["trials"].([]any); ok {
		planTrials = make([]string, 0, len(rawTrials))
		for _, tr := range rawTrials {
			planTrials = append(planTrials, str(text(obj(tr)["trial_id"])))
		}
	}

	modelDoc, engineDoc := obj(configDoc["model"]), obj(configDoc["engine"])
	v := RunSummary{
		RunId: r.ID, Path: r.Path, Status: "partial", Sealed: r.State == evidence.Sealed,
		StopReason: a.stop, StartedAt: a.started, FinishedAt: a.finished,
		Relation: text(runDoc["relation"]), ParentRunId: text(runDoc["parent_run_id"]),
		ModelName: text(modelDoc["display_name"]), ModelPath: text(modelDoc["local_path"]),
		Engine: text(engineDoc["adapter"]), EngineFamily: text(engineDoc["family"]),
		Backend: text(engineDoc["backend"]), ServedModel: text(engineDoc["served_model"]),
		Bundle: text(bundleDoc["bundle_id"]),
	}
	if r.BatchPath != "" {
		v.BatchId = ptr(filepath.Base(r.BatchPath))
	}
	if a.stop != nil {
		if runComplete(a.Progress, r, runDoc, a.stop) {
			v.Completeness = ptr("complete")
		} else {
			v.Completeness = ptr("incomplete")
		}
	}
	if score, ok := runScore(a.Progress.Cases, caseCategories(r.Inputs), str(v.Completeness) == "complete"); ok {
		v.Score = &score
	}
	entry = cachedRunScan{
		batchPath: batch, inputsSig: inSig, manifestSig: manSig, eventsSig: evSig, id: r.ID, path: r.Path, sealed: v.Sealed,
		trialID: str(text(runDoc["trial_id"])), relation: str(text(runDoc["relation"])), parentRunID: str(text(runDoc["parent_run_id"])),
		planTrialIDs: planTrials, baseSummary: v, resumableByEvents: resumableByEvents,
	}
	s.storeCachedRunScan(dir, entry)
	return entry, true
}

func (s *Service) storeCachedRunScan(dir string, entry cachedRunScan) {
	copied := cloneCachedRunScan(entry)
	s.caches.mu.Lock()
	defer s.caches.mu.Unlock()
	if s.caches.runs == nil {
		s.caches.runs = map[string]cachedRunScan{}
	} else if len(s.caches.runs) >= 2048 {
		clear(s.caches.runs)
	}
	s.caches.runs[dir] = copied
}
