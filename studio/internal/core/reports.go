package core

import (
	"context"
	"errors"
	"fmt"
	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

type (
	ReportIndex                = inferyard.StudioReport
	ReportRun                  = inferyard.StudioRun
	ReportSource               = inferyard.StudioSource
	ReportFacets               = inferyard.StudioFacets
	ReportProfile              = inferyard.StudioProfile
	ReportEngine               = inferyard.StudioEngine
	ReportMachine              = inferyard.StudioMachine
	ReportCounts               = inferyard.StudioCounts
	ReportQuality              = inferyard.StudioQuality
	ReportCategory             = inferyard.StudioCategory
	ReportLatency              = inferyard.StudioLatency
	ReportDashboard            = inferyard.StudioDashboard
	ReportRequest              = inferyard.StudioRequest
	ReportSVGOutput            = inferyard.StudioSVGOutput
	ReportThroughput           = inferyard.StudioThroughput
	ReportOutputBlockIntervals = inferyard.StudioOutputBlockIntervals
)

func ReportListRunFromStudioRun(run ReportRun) ReportListRun {
	var outputTPS, decodeTPS *float64
	if tp := run.Dashboard.Throughput; tp != nil {
		outputTPS, decodeTPS = cloneValPtr(tp.OutputTokensPerSecond), cloneValPtr(tp.DecodeTokensPerSecond)
	}
	return ReportListRun{
		RunID: run.Source.RunID, Model: run.Model, Engine: ReportEngineDisplay(run.Profile.Engine),
		BundleLabel: run.Facets.BundleLabel, Backend: run.Profile.Engine.Backend,
		ContextSize: cloneValPtr(run.ContextSize), Title: cloneValPtr(run.Profile.Title),
		Quality: cloneStudioQuality(run.Dashboard.Quality), Categories: cloneStudioCategories(run.Dashboard.Categories),
		DecodeTPS: decodeTPS, OutputTPS: outputTPS,
		LatencyP50MS: cloneValPtr(run.Dashboard.Latency.P50), PeakRSSBytes: cloneValPtr(run.Dashboard.SampledPeakRSSBytes),
	}
}

func (s *Service) reportSummary(path string) (ReportSummary, error) {
	r := ReportSummary{ReportId: filepath.Base(path), Path: path, RunIds: []string{}, RunPaths: []*string{}}
	if _, e := os.Stat(path); e != nil {
		return r, e
	}
	studioPath := filepath.Join(path, "studio.json")
	file, e := os.Stat(studioPath)
	if e != nil {
		s.evictStudioReportCache(filepath.Clean(studioPath))
		r.Unreadable = true
		return r, e
	}
	return s.reportSummaryWithInfo(path, studioPath, file, false)
}

func (s *Service) reportSummaryWithInfo(path, studioPath string, file os.FileInfo, pathIsCanonical bool) (ReportSummary, error) {
	r := ReportSummary{
		ReportId:   filepath.Base(path),
		Path:       path,
		ModifiedAt: ptr(file.ModTime().UTC().Format(time.RFC3339Nano)),
		RunIds:     []string{},
		RunPaths:   []*string{},
	}
	meta, _, e := s.loadStudioReportMeta(studioPath, file, pathIsCanonical, true)
	if e != nil {
		r.Unreadable = true
		return r, e
	}
	return buildReportSummaryFromMeta(path, filepath.Base(path), file.ModTime().UTC().Format(time.RFC3339Nano), meta), nil
}

type localReportCandidate struct {
	path        string
	studioPath  string
	file        os.FileInfo
	isCanonical bool
}

func (s *Service) Reports() (*string, []ReportSummary, *ApiError) {
	root := s.reportsRoot(s.userSettings())
	out := []ReportSummary{}
	if root == nil {
		return nil, out, nil
	}
	wdb := s.workspaceDBForRead()
	dbRows := s.listDBReportSummaries(wdb)

	entries, e := os.ReadDir(*root)
	if os.IsNotExist(e) {
		// Serve any pure DB-only reports when disk reports dir does not exist yet.
		for _, row := range dbRows {
			if row.SourceMTimeNS == 0 {
				if meta, ok := unmarshalPersistedReportSummary(row.SummaryJSON); ok {
					out = append(out, buildReportSummaryFromMeta(row.ReportPath, row.ReportID, row.ModifiedAt, meta))
				}
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return str(out[i].ModifiedAt) > str(out[j].ModifiedAt) })
		return root, out, nil
	}
	if e != nil {
		return root, nil, Err("internal_error")
	}
	canonRoot, canonErr := canonical(*root)
	candidates := make([]localReportCandidate, 0, len(entries))
	seenDiskIDs := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(*root, entry.Name())
		studioPath := filepath.Join(path, "studio.json")
		linfo, lerr := os.Lstat(studioPath)
		if lerr != nil {
			continue
		}
		seenDiskIDs[entry.Name()] = true
		if linfo.Mode().IsRegular() && entry.Type()&os.ModeSymlink == 0 && canonErr == nil {
			candidates = append(candidates, localReportCandidate{
				path:        path,
				studioPath:  filepath.Join(canonRoot, entry.Name(), "studio.json"),
				file:        linfo,
				isCanonical: true,
			})
			continue
		}
		if info, err := os.Stat(studioPath); err == nil {
			candidates = append(candidates, localReportCandidate{
				path:        path,
				studioPath:  studioPath,
				file:        info,
				isCanonical: false,
			})
		}
	}
	out = make([]ReportSummary, len(candidates))
	var missIdx []int
	for i, c := range candidates {
		id := filepath.Base(c.path)
		if row, hit := dbRows[id]; hit && row.SourceSize == c.file.Size() && row.SourceMTimeNS == c.file.ModTime().UnixNano() {
			if meta, ok := unmarshalPersistedReportSummary(row.SummaryJSON); ok {
				cleanStudio := c.studioPath
				if !c.isCanonical {
					cleanStudio = reportCacheKey(c.studioPath)
				}
				s.caches.mu.Lock()
				s.caches.putReportMetaLocked(cleanStudio, c.file.Size(), c.file.ModTime().UnixNano(), meta)
				s.caches.mu.Unlock()
				out[i] = buildReportSummaryFromMeta(c.path, id, c.file.ModTime().UTC().Format(time.RFC3339Nano), meta)
				continue
			}
		}
		missIdx = append(missIdx, i)
	}
	loadMiss := func(k int) {
		i := missIdx[k]
		c := candidates[i]
		r, _ := s.reportSummaryWithInfo(c.path, c.studioPath, c.file, c.isCanonical)
		out[i] = r
	}
	if len(missIdx) >= 4 {
		runParallelBounded(len(missIdx), 6, loadMiss)
	} else {
		for k := range missIdx {
			loadMiss(k)
		}
	}

	// Reconcile pure DB-only reports and prune deleted disk-backed rows under canonRoot.
	for id, row := range dbRows {
		if seenDiskIDs[id] {
			continue
		}
		if row.SourceMTimeNS == 0 {
			if meta, ok := unmarshalPersistedReportSummary(row.SummaryJSON); ok {
				out = append(out, buildReportSummaryFromMeta(row.ReportPath, row.ReportID, row.ModifiedAt, meta))
			}
			continue
		}
		if wdb != nil && canonErr == nil && isPathUnderDir(row.ReportPath, canonRoot) {
			delCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = wdb.DeleteReport(delCtx, id)
			cancel()
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return str(out[i].ModifiedAt) > str(out[j].ModifiedAt) })
	return root, out, nil
}

func (s *Service) CreateReport(req CreateReportRequest) (ReportSummary, *ApiError) {
	return s.createReport(s.ctx, req, "")
}

func (s *Service) CreateManualReport(req CreateReportRequest) (ReportSummary, *ApiError) {
	return s.createReport(s.ctx, req, ReportEventSourceManual)
}

func (s *Service) validateReportRunPaths(u UserSettings, req CreateReportRequest) ([]string, *ApiError) {
	if len(req.RunPaths) < 1 || len(req.RunPaths) > 100 {
		return nil, Err("invalid_request")
	}
	results := s.resultsRoot(u)
	if results == nil {
		return nil, Conflict("settings_incomplete")
	}
	wdb := s.workspaceDBForRead()
	paths, seen := make([]string, 0, len(req.RunPaths)), map[string]bool{}
	for _, rawPath := range req.RunPaths {
		if !filepath.IsAbs(rawPath) {
			return nil, Err("invalid_request")
		}
		p, e := Resolve(*results, rawPath)
		if e != nil || seen[p] {
			return nil, Err("invalid_request")
		}
		isSpeed := false
		checkedDB := false
		if wdb != nil {
			qCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if row, found, qErr := wdb.GetRunByPath(qCtx, p); qErr == nil && found {
				isSpeed = row.IsContextSpeed
				checkedDB = true
			}
			cancel()
		}
		if !checkedDB {
			if raw, readErr := os.ReadFile(filepath.Join(p, "inputs.json")); readErr == nil && evidence.IsContextSpeedRun(raw) {
				isSpeed = true
			}
		}
		if isSpeed {
			return nil, Err("context_speed_report_forbidden")
		}
		seen[p] = true
		paths = append(paths, p)
	}
	return paths, nil
}

func (s *Service) ensureKnownReportRuns(u UserSettings, paths []string) *ApiError {
	h, e := s.scan(u)
	if e != nil {
		return e
	}
	known := map[string]bool{}
	for _, r := range h.StandaloneRuns {
		known[r.Path] = true
	}
	for _, b := range h.Batches {
		for _, r := range b.Runs {
			known[r.Path] = true
		}
	}
	if slices.ContainsFunc(paths, func(p string) bool { return !known[p] }) {
		return Err("not_found")
	}
	return nil
}

func nextReportOutputPath(root string) (string, *ApiError) {
	if os.MkdirAll(root, 0700) != nil {
		return "", Err("internal_error")
	}
	base := "report-" + time.Now().UTC().Format("20060102T150405Z")
	path := filepath.Join(root, base)
	for n := 2; ; n++ {
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return path, nil
		} else if err != nil {
			return "", Err("internal_error")
		}
		path = filepath.Join(root, fmt.Sprintf("%s-%d", base, n))
	}
}

func (s *Service) createReport(ctx context.Context, req CreateReportRequest, source string) (ReportSummary, *ApiError) {
	summary, _, apiErr := s.createReportDetailed(ctx, req, source)
	return summary, apiErr
}

func (s *Service) createReportDetailed(ctx context.Context, req CreateReportRequest, source string) (ReportSummary, reporting.StudioReportResult, *ApiError) {
	u := s.userSettings()
	paths, apiErr := s.validateReportRunPaths(u, req)
	if apiErr != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, apiErr
	}
	if apiErr := s.ensureKnownReportRuns(u, paths); apiErr != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, apiErr
	}
	if apiErr := s.lockReports(ctx); apiErr != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, apiErr
	}
	defer s.unlockReports()
	path, apiErr := nextReportOutputPath(*s.reportsRoot(u))
	if apiErr != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, apiErr
	}
	if ctx.Err() != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, Err("cancelled")
	}
	wdb := s.workspaceDBForWrite()
	repRes, rawJSON, err := reporting.WriteStudioReportWithStoreContext(ctx, wdb, paths, path)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return ReportSummary{}, reporting.StudioReportResult{}, Err("cancelled")
		}
		return ReportSummary{}, reporting.StudioReportResult{}, Err("cli_error")
	}
	var r ReportSummary
	if parsed, pErr := inferyard.ParseStudioReport(rawJSON); pErr == nil {
		s.enrichStudioReportFromInputs(&parsed, path)
		meta := buildStudioReportMeta(parsed)
		studioPath := filepath.Join(path, "studio.json")
		st, _ := os.Stat(studioPath)
		if wdb != nil {
			s.upsertReportInWorkspaceDB(wdb, path, rawJSON, meta, st)
		}
		modStr := time.Now().UTC().Format(time.RFC3339Nano)
		if st != nil {
			modStr = st.ModTime().UTC().Format(time.RFC3339Nano)
			cleanStudio := reportCacheKey(studioPath)
			s.caches.mu.Lock()
			s.caches.putReportMetaLocked(cleanStudio, st.Size(), st.ModTime().UnixNano(), meta)
			s.caches.mu.Unlock()
		}
		r = buildReportSummaryFromMeta(path, filepath.Base(path), modStr, meta)
	} else {
		r, err = s.reportSummary(path)
		if err != nil {
			return ReportSummary{}, reporting.StudioReportResult{}, Err("internal_error")
		}
	}
	s.recordReportExclusivity(r.ReportId, r.RunIds)
	payload := map[string]any{"report": r}
	if source != "" {
		payload["source"] = source
	}
	s.Bus.Publish("report.created", payload)
	return r, repRes, nil
}

func classifyWizardReportError(err error) (int, []string) {
	var uf *evidence.UnsupportedFormatError
	var auf *analysis.UnsupportedFormatError
	if errors.As(err, &uf) || errors.As(err, &auf) {
		return 2, []string{"unsupported_format"}
	}
	var ce *bundles.ContractError
	if errors.As(err, &ce) {
		return 2, []string{"invalid_input"}
	}
	var ee *evidence.EvidenceError
	if errors.As(err, &ee) && strings.TrimSpace(ee.Code) != "" {
		return 4, []string{strings.TrimSpace(ee.Code)}
	}
	var aee *analysis.EvidenceError
	if errors.As(err, &aee) && strings.TrimSpace(aee.Code) != "" {
		return 4, []string{strings.TrimSpace(aee.Code)}
	}
	return 4, []string{"io_error"}
}

func (s *Service) lockReports(ctx context.Context) *ApiError {
	select {
	case <-ctx.Done():
		return Err("cancelled")
	default:
	}
	select {
	case s.reportSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return Err("cancelled")
	}
}

func (s *Service) unlockReports() {
	<-s.reportSem
}

func (s *Service) ReportFile(relative string) (string, *ApiError) {
	root := s.reportsRoot(s.userSettings())
	if root == nil {
		return "", Err("not_found")
	}
	if relative == "" || strings.Contains(relative, "\\") || strings.ContainsRune(relative, 0) {
		return "", Err("invalid_request")
	}
	parts := strings.Split(relative, "/")
	if len(parts) < 2 || slices.ContainsFunc(parts, func(p string) bool { return p == "" || p == "." || p == ".." }) {
		return "", Err("invalid_request")
	}
	path, e := Resolve(filepath.Join(*root, parts[0]), filepath.Join(*root, relative))
	if e != nil {
		return "", Err("invalid_request")
	}
	if _, e = Resolve(*root, path); e != nil {
		return "", Err("invalid_request")
	}
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return "", Err("not_found")
	}
	return path, nil
}

func (s *Service) resolveReportStudioJSON(reference string) (string, *ApiError) {
	if filepath.IsAbs(reference) {
		root := s.reportsRoot(s.userSettings())
		if root == nil {
			return "", Err("not_found")
		}
		resolvedRoot, err := canonical(*root)
		if err != nil {
			return "", Err("invalid_request")
		}
		resolved, err := Resolve(resolvedRoot, reference)
		if err != nil {
			return "", Err("invalid_request")
		}
		relative, err := filepath.Rel(resolvedRoot, resolved)
		if err != nil {
			return "", Err("invalid_request")
		}
		reference = filepath.ToSlash(relative)
	}
	path, e := s.ReportFile(reference + "/studio.json")
	if e != nil {
		if e.Code == "not_found" && s.legacyReport(reference) {
			return "", &ApiError{Code: "unsupported_report_format", Message: l10n.TR("core.report.err.unsupported_format")}
		}
		return "", e
	}
	return path, nil
}

func (s *Service) ReadReport(reference string) (*ReportIndex, *ApiError) {
	return s.ReportIndex(reference)
}

func (s *Service) ReportIndex(reference string) (*ReportIndex, *ApiError) {
	path, e := s.resolveReportStudioJSON(reference)
	if e != nil {
		if e.Code == "not_found" {
			if dbReport, ok := s.readPureDBReport(reference); ok {
				return dbReport, nil
			}
		}
		return nil, e
	}
	report, _, err := s.loadStudioReport(path)
	if err != nil {
		return nil, reportUnreadable()
	}
	return &report, nil
}

func (s *Service) legacyReport(reference string) bool {
	for _, name := range []string{"index.json", "report.html"} {
		if _, e := s.ReportFile(reference + "/" + name); e == nil {
			return true
		}
	}
	return false
}

func reportUnreadable() *ApiError {
	return &ApiError{Code: "report_unreadable", Message: l10n.TR("core.report.err.unreadable")}
}
