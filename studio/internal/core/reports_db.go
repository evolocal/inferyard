package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/store"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// persistedReportSummary is stored inside workspace.db `reports.summary_json`.
// It carries strictly lightweight list/evidence metadata (zero request bodies or SVGs).
type persistedReportSummary struct {
	Version        int                   `json:"v"`
	SummaryRuns    []ReportListRun       `json:"summary_runs,omitempty"`
	EvidenceRuns   []inferyard.StudioRun `json:"evidence_runs,omitempty"`
	RunIDs         []string              `json:"run_ids,omitempty"`
	RunSourcePaths []string              `json:"run_source_paths,omitempty"`
	CaseQualities  []map[string]string   `json:"case_qualities,omitempty"`
}

const persistedReportSummaryVersion = 1

func marshalPersistedReportSummary(meta cachedStudioReportMeta) string {
	doc := persistedReportSummary{
		Version:        persistedReportSummaryVersion,
		SummaryRuns:    meta.summaryRuns,
		EvidenceRuns:   meta.evidenceRuns,
		RunIDs:         meta.runIDs,
		RunSourcePaths: meta.runSourcePaths,
		CaseQualities:  meta.caseQualities,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func unmarshalPersistedReportSummary(raw string) (cachedStudioReportMeta, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return cachedStudioReportMeta{}, false
	}
	var doc persistedReportSummary
	if err := json.Unmarshal([]byte(trimmed), &doc); err != nil || doc.Version != persistedReportSummaryVersion {
		return cachedStudioReportMeta{}, false
	}
	return cachedStudioReportMeta{
		summaryRuns:    doc.SummaryRuns,
		evidenceRuns:   doc.EvidenceRuns,
		runIDs:         doc.RunIDs,
		runSourcePaths: doc.RunSourcePaths,
		caseQualities:  doc.CaseQualities,
	}, true
}

func buildReportSummaryFromMeta(reportDir, reportID, modifiedAt string, meta cachedStudioReportMeta) ReportSummary {
	r := ReportSummary{
		ReportId:     reportID,
		Path:         reportDir,
		ModifiedAt:   ptr(modifiedAt),
		RunIds:       []string{},
		RunPaths:     []*string{},
		RunSummaries: meta.summaryRuns,
	}
	if len(meta.runIDs) > 0 {
		r.RunIds = meta.runIDs
	}
	r.RunPaths = make([]*string, len(meta.runSourcePaths))
	for i, srcPath := range meta.runSourcePaths {
		if srcPath == "" {
			continue
		}
		v := srcPath
		if !filepath.IsAbs(v) && reportDir != "" && !strings.HasPrefix(reportDir, "db://") {
			v = filepath.Join(reportDir, v)
		}
		if st, err := os.Stat(filepath.Join(v, "inputs.json")); err == nil && st.Mode().IsRegular() {
			v, _ = filepath.Abs(v)
			r.RunPaths[i] = &v
		}
	}
	return r
}

func (s *Service) upsertReportInWorkspaceDB(
	wdb *store.WorkspaceDB,
	reportDir string,
	rawJSON []byte,
	meta cachedStudioReportMeta,
	st os.FileInfo,
) {
	if wdb == nil || strings.TrimSpace(reportDir) == "" {
		return
	}
	reportID := filepath.Base(reportDir)
	canonDir := reportCacheKey(reportDir)
	modifiedAt := time.Now().UTC().Format(time.RFC3339Nano)
	var srcMTime, srcSize int64
	if st != nil {
		modifiedAt = st.ModTime().UTC().Format(time.RFC3339Nano)
		srcMTime = st.ModTime().UnixNano()
		srcSize = st.Size()
	}
	resolvedRunPaths := make([]string, len(meta.runSourcePaths))
	for i, src := range meta.runSourcePaths {
		if src == "" {
			continue
		}
		p := src
		if !filepath.IsAbs(p) && !strings.HasPrefix(reportDir, "db://") {
			p = filepath.Join(reportDir, p)
		}
		if canon, err := canonical(p); err == nil {
			resolvedRunPaths[i] = canon
		} else {
			resolvedRunPaths[i] = filepath.Clean(p)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = wdb.UpsertReport(ctx, store.ReportRecord{
		ReportID:      reportID,
		ReportPath:    canonDir,
		SchemaVersion: 3,
		ModifiedAt:    modifiedAt,
		RunCount:      len(meta.runIDs),
		SummaryJSON:   marshalPersistedReportSummary(meta),
		PayloadJSON:   rawJSON,
		SourceMTimeNS: srcMTime,
		SourceSize:    srcSize,
		RunIDs:        meta.runIDs,
		RunPaths:      resolvedRunPaths,
	})
}

func (s *Service) lookupReportMetaFromWorkspaceDB(
	reportID string,
	studioPath string,
	size, modTime int64,
) (cachedStudioReportMeta, bool) {
	wdb := s.workspaceDBForRead()
	if wdb == nil || reportID == "" {
		return cachedStudioReportMeta{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	row, found, err := wdb.GetReportSummary(ctx, reportID)
	if err != nil || !found {
		return cachedStudioReportMeta{}, false
	}
	if size > 0 && modTime > 0 && (row.SourceSize != size || row.SourceMTimeNS != modTime) {
		return cachedStudioReportMeta{}, false
	}
	meta, ok := unmarshalPersistedReportSummary(row.SummaryJSON)
	if !ok {
		return cachedStudioReportMeta{}, false
	}
	if studioPath != "" && size > 0 && modTime > 0 {
		s.caches.mu.Lock()
		s.caches.putReportMetaLocked(studioPath, size, modTime, meta)
		s.caches.mu.Unlock()
	}
	return cloneStudioReportMeta(meta), true
}

func (s *Service) loadReportPayloadFromWorkspaceDB(
	reportID string,
	size, modTime int64,
) ([]byte, bool) {
	wdb := s.workspaceDBForRead()
	if wdb == nil || reportID == "" {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rec, found, err := wdb.GetReport(ctx, reportID)
	if err != nil || !found || len(rec.PayloadJSON) == 0 {
		return nil, false
	}
	if size > 0 && modTime > 0 && (rec.SourceSize != size || rec.SourceMTimeNS != modTime) {
		return nil, false
	}
	return rec.PayloadJSON, true
}

func (s *Service) readPureDBReport(reportID string) (*ReportIndex, bool) {
	if reportID == "" || strings.ContainsAny(reportID, `/\`) || reportID == "." || reportID == ".." {
		return nil, false
	}
	wdb := s.workspaceDBForRead()
	if wdb == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rec, found, err := wdb.GetReport(ctx, reportID)
	if err != nil || !found || len(rec.PayloadJSON) == 0 {
		return nil, false
	}
	// Only use pure-DB path when not backed by a disk file (or disk file doesn't exist).
	if rec.SourceMTimeNS > 0 && rec.ReportPath != "" && !strings.HasPrefix(rec.ReportPath, "db://") {
		if _, statErr := os.Lstat(filepath.Join(rec.ReportPath, "studio.json")); statErr == nil {
			return nil, false
		}
		// Disk file was deleted; do not serve stale disk-backed report.
		return nil, false
	}
	report, pErr := inferyard.ParseStudioReport(rec.PayloadJSON)
	if pErr != nil {
		return nil, false
	}
	return &report, true
}

func (s *Service) listDBReportSummaries(wdb *store.WorkspaceDB) map[string]store.ReportSummaryRow {
	out := map[string]store.ReportSummaryRow{}
	if wdb == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rows, err := wdb.ListReportSummaries(ctx, store.Budget{MaxRows: 10000, MaxBytes: 64 << 20})
	if err != nil {
		return out
	}
	for _, row := range rows {
		out[row.ReportID] = row
	}
	return out
}

func isPathUnderDir(target, dir string) bool {
	if target == "" || dir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
