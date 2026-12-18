package core

import (
	"context"
	"encoding/json"
	"inferyard/studio/internal/inferyard"
	"path/filepath"
	"strings"
	"time"
)

const remoteDBCacheKeyPrefix = "remote-db://"

func (s *Service) remoteReportsScopeKey() string {
	return normalizeStudioScopeKey(s.currentWorkspaceRoot())
}

func remoteDBReportCacheKey(scopeKey, nodeID, remoteReportID string) string {
	return remoteDBCacheKeyPrefix + scopeKey + "/" + nodeID + "/" + remoteReportID
}

func parseUpdatedAtNano(ts string) int64 {
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t.UnixNano()
	}
	return 0
}

func (s *Service) putRemoteReportLRU(scopeKey, nodeID, remoteReportID, updatedAt string, blobLen int, report ReportIndex) {
	key := remoteDBReportCacheKey(scopeKey, nodeID, remoteReportID)
	meta := buildStudioReportMeta(report)
	stored := cachedStudioReport{
		size:    int64(blobLen),
		modTime: parseUpdatedAtNano(updatedAt),
		report:  cloneStudioReport(report),
		meta:    meta,
	}
	s.caches.mu.Lock()
	s.caches.putReportBodyLocked(key, stored)
	s.caches.mu.Unlock()
}

func (s *Service) lookupRemoteReportLRU(scopeKey, nodeID, remoteReportID, updatedAt string) (*ReportIndex, bool) {
	key := remoteDBReportCacheKey(scopeKey, nodeID, remoteReportID)
	wantMod := parseUpdatedAtNano(updatedAt)
	s.caches.mu.Lock()
	entry, ok := s.caches.reports[key]
	if ok && entry.modTime == wantMod {
		s.caches.reportAccessSeq++
		entry.lastUsed = s.caches.reportAccessSeq
		s.caches.reports[key] = entry
		s.caches.mu.Unlock()
		copied := cloneStudioReport(entry.report)
		return &copied, true
	}
	s.caches.mu.Unlock()
	return nil, false
}

func (s *Service) evictRemoteDBReportCaches(scopeKey, nodeID string) {
	prefix := remoteDBCacheKeyPrefix + scopeKey + "/"
	if nodeID != "" {
		prefix += nodeID + "/"
	}
	s.caches.mu.Lock()
	for k := range s.caches.reports {
		if strings.HasPrefix(k, prefix) {
			delete(s.caches.reports, k)
		}
	}
	s.caches.mu.Unlock()
}

func (s *Service) saveRemoteReportToDB(meta RemoteReportImportMeta, report ReportIndex, studioRaw []byte) *ApiError {
	sdb, err := s.studioDB(true)
	if err != nil || sdb == nil {
		return Err("internal_error")
	}
	runs := make([]ReportListRun, len(report.Runs))
	for i, run := range report.Runs {
		runs[i] = ReportListRunFromStudioRun(run)
	}
	metaRaw, err := json.Marshal(meta)
	if err != nil {
		return Err("internal_error")
	}
	summaryRunsRaw, err := json.Marshal(runs)
	if err != nil {
		return Err("internal_error")
	}
	scopeKey := s.remoteReportsScopeKey()
	updatedAt := now()
	row := remoteReportCacheRow{
		ScopeKey:        scopeKey,
		NodeID:          meta.NodeID,
		RemoteReportID:  meta.RemoteReportID,
		ModifiedAt:      meta.ImportedAt.UTC().Format(time.RFC3339Nano),
		MetaJSON:        string(metaRaw),
		SummaryRunsJSON: string(summaryRunsRaw),
		StudioJSON:      studioRaw,
		UpdatedAt:       updatedAt,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sdb.upsertRemoteReport(ctx, row); err != nil {
		return Err("internal_error")
	}
	s.putRemoteReportLRU(scopeKey, meta.NodeID, meta.RemoteReportID, updatedAt, len(studioRaw), report)
	return nil
}

func (s *Service) loadRemoteReportMetadataFromDB(nodeID, remoteReportID string) (RemoteReportImportMeta, bool, *ApiError) {
	sdb, err := s.studioDB(false)
	if err != nil || sdb == nil {
		return RemoteReportImportMeta{}, false, nil
	}
	scopeKey := s.remoteReportsScopeKey()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	metaJSON, _, found, qErr := sdb.getRemoteReportMeta(ctx, scopeKey, nodeID, remoteReportID)
	cancel()
	if qErr != nil {
		return RemoteReportImportMeta{}, false, Err("internal_error")
	}
	if !found {
		return RemoteReportImportMeta{}, false, nil
	}
	var meta RemoteReportImportMeta
	if json.Unmarshal([]byte(metaJSON), &meta) != nil || meta.NodeID != nodeID || meta.RemoteReportID != remoteReportID {
		return RemoteReportImportMeta{}, true, Err("report_unreadable")
	}
	return meta, true, nil
}

func (s *Service) loadRemoteReportIndexFromDB(nodeID, remoteReportID string) (*ReportIndex, bool, *ApiError) {
	sdb, err := s.studioDB(false)
	if err != nil || sdb == nil {
		return nil, false, nil
	}
	scopeKey := s.remoteReportsScopeKey()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	blob, updatedAt, found, qErr := sdb.getRemoteReportBlob(ctx, scopeKey, nodeID, remoteReportID)
	cancel()
	if qErr != nil {
		return nil, false, Err("internal_error")
	}
	if !found {
		return nil, false, nil
	}
	if cached, ok := s.lookupRemoteReportLRU(scopeKey, nodeID, remoteReportID, updatedAt); ok {
		return cached, true, nil
	}
	report, err := inferyard.ParseStudioReport(blob)
	if err != nil {
		return nil, true, reportUnreadable()
	}
	s.putRemoteReportLRU(scopeKey, nodeID, remoteReportID, updatedAt, len(blob), report)
	return &report, true, nil
}

func (s *Service) loadRemoteReportSummariesFromDB(root, nodeID string) ([]UnifiedReportSummary, map[string]bool) {
	seen := map[string]bool{}
	sdb, err := s.studioDB(false)
	if err != nil || sdb == nil {
		return nil, seen
	}
	scopeKey := s.remoteReportsScopeKey()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	rows, qErr := sdb.listRemoteReportSummaries(ctx, scopeKey, nodeID)
	cancel()
	if qErr != nil || len(rows) == 0 {
		return nil, seen
	}
	out := make([]UnifiedReportSummary, 0, len(rows))
	for _, row := range rows {
		seen[row.NodeID+"/"+row.RemoteReportID] = true
		var meta RemoteReportImportMeta
		if json.Unmarshal([]byte(row.MetaJSON), &meta) != nil || meta.NodeID != row.NodeID || meta.RemoteReportID != row.RemoteReportID {
			continue
		}
		var runSummaries []ReportListRun
		if row.SummaryRunsJSON != "" {
			_ = json.Unmarshal([]byte(row.SummaryRunsJSON), &runSummaries)
		}
		modified := meta.ImportedAt
		if parsed, err := time.Parse(time.RFC3339Nano, row.ModifiedAt); err == nil {
			modified = parsed
		}
		studioPath := filepath.Join(root, row.NodeID, row.RemoteReportID, "studio.json")
		out = append(out, s.remoteSummaryFromRuns(meta, runSummaries, studioPath, modified))
	}
	return out, seen
}
