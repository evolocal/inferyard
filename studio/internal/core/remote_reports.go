package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const remoteReportRefPrefix = "remote://"

type RemoteReportImportMeta struct {
	NodeID             string    `json:"node_id"`
	NodeName           string    `json:"node_name"`
	Platform           string    `json:"platform"`
	RemoteReportID     string    `json:"remote_report_id"`
	RemoteRunIDs       []string  `json:"remote_run_ids"`
	RemoteRunPaths     []string  `json:"remote_run_paths"`
	ResumableRunPaths  *[]string `json:"resumable_run_paths,omitempty"`
	RerunnableRunPaths *[]string `json:"rerunnable_run_paths,omitempty"`
	VerifiedFromRaw    bool      `json:"verified_from_raw"`
	Exclusivity        string    `json:"exclusivity,omitempty"`
	ImportedAt         time.Time `json:"imported_at"`
}

type UnifiedReportSummary struct {
	ReportSummary
	ReportRef       string   `json:"report_ref"`
	NodeID          string   `json:"node_id"`
	NodeName        string   `json:"node_name"`
	IsRemote        bool     `json:"is_remote"`
	RemoteReportID  string   `json:"remote_report_id,omitempty"`
	VerifiedFromRaw bool     `json:"verified_from_raw"`
	Exclusivity     string   `json:"exclusivity,omitempty"`
	SourceOnline    bool     `json:"source_online"`
	CanResume       bool     `json:"can_resume"`
	CanRerun        bool     `json:"can_rerun"`
	RemoteRunPaths  []string `json:"remote_run_paths,omitempty"`
}

type remoteReportExport struct {
	Report             json.RawMessage `json:"report"`
	RemoteRunIDs       []string        `json:"remote_run_ids"`
	RemoteRunPaths     []string        `json:"remote_run_paths"`
	ResumableRunPaths  *[]string       `json:"resumable_run_paths,omitempty"`
	RerunnableRunPaths *[]string       `json:"rerunnable_run_paths,omitempty"`
	VerifiedFromRaw    bool            `json:"verified_from_raw"`
	Exclusivity        string          `json:"exclusivity,omitempty"`
}

func RemoteReportReference(nodeID, remoteReportID string) string {
	return remoteReportRefPrefix + nodeID + "/" + remoteReportID
}

func (s *Service) SyncNodeReport(ctx context.Context, nodeID, remoteReportID string) (UnifiedReportSummary, *ApiError) {
	if s.nodes == nil || !validNodeID(nodeID) || !validRemoteCacheID(remoteReportID) {
		return UnifiedReportSummary{}, Err("invalid_request")
	}
	root, apiErr := s.remoteReportsRoot()
	if apiErr != nil {
		return UnifiedReportSummary{}, apiErr
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodReportExport, map[string]any{"remote_report_id": remoteReportID, "report_id": remoteReportID}, &raw); err != nil {
		return UnifiedReportSummary{}, err
	}
	studioRaw, envelope, err := decodeRemoteReportExport(raw)
	if err != nil {
		return UnifiedReportSummary{}, Err("report_unreadable")
	}
	report, err := inferyard.ParseStudioReport(studioRaw)
	if err != nil {
		return UnifiedReportSummary{}, Err("report_unreadable")
	}
	s.nodes.mu.RLock()
	record := s.nodes.records[nodeID]
	s.nodes.mu.RUnlock()
	meta := RemoteReportImportMeta{
		NodeID: nodeID, NodeName: record.DisplayName, Platform: record.Platform, RemoteReportID: remoteReportID,
		RemoteRunIDs: envelope.RemoteRunIDs, RemoteRunPaths: envelope.RemoteRunPaths,
		ResumableRunPaths: envelope.ResumableRunPaths, RerunnableRunPaths: envelope.RerunnableRunPaths,
		VerifiedFromRaw: envelope.VerifiedFromRaw, Exclusivity: envelope.Exclusivity, ImportedAt: time.Now().UTC(),
	}
	if len(meta.RemoteRunIDs) == 0 {
		for _, run := range report.Runs {
			meta.RemoteRunIDs = append(meta.RemoteRunIDs, run.Source.RunID)
		}
	}
	if len(meta.RemoteRunPaths) == 0 {
		for _, run := range report.Runs {
			meta.RemoteRunPaths = append(meta.RemoteRunPaths, run.Source.Path)
		}
	}
	if saveErr := s.saveRemoteReportToDB(meta, report, studioRaw); saveErr != nil {
		return UnifiedReportSummary{}, saveErr
	}
	studioPath := filepath.Join(root, nodeID, remoteReportID, "studio.json")
	s.evictStudioReportCache(studioPath)
	s.evictRemoteMetaCache(filepath.Join(root, nodeID, remoteReportID, "import_meta.json"))
	summary := s.remoteSummary(meta, report, studioPath, meta.ImportedAt)
	s.Bus.Publish("remote_report.imported", map[string]any{"node_id": nodeID, "report": summary})
	return summary, nil
}

func (s *Service) remoteSummary(meta RemoteReportImportMeta, report ReportIndex, studioPath string, modified time.Time) UnifiedReportSummary {
	runs := make([]ReportListRun, len(report.Runs))
	for i, run := range report.Runs {
		runs[i] = ReportListRunFromStudioRun(run)
	}
	return s.remoteSummaryFromRuns(meta, runs, studioPath, modified)
}

func (s *Service) remoteSummaryFromRuns(meta RemoteReportImportMeta, runSummaries []ReportListRun, studioPath string, modified time.Time) UnifiedReportSummary {
	summary := ReportSummary{
		ReportId:     meta.RemoteReportID,
		Path:         filepath.Dir(studioPath),
		ModifiedAt:   ptr(modified.UTC().Format(time.RFC3339Nano)),
		RunIds:       slices.Clone(meta.RemoteRunIDs),
		RunPaths:     make([]*string, len(runSummaries)),
		RunSummaries: runSummaries,
	}
	online, nodeName := false, meta.NodeName
	if s.nodes != nil {
		s.nodes.mu.RLock()
		rt := s.nodes.runtimes[meta.NodeID]
		nodeName = cmp.Or(s.nodes.records[meta.NodeID].DisplayName, nodeName)
		s.nodes.mu.RUnlock()
		if rt != nil {
			rt.mu.RLock()
			online = rt.Online
			rt.mu.RUnlock()
		}
	}
	canResume := online && meta.ResumableRunPaths != nil && len(*meta.ResumableRunPaths) == 1 && validRemoteRunPaths(*meta.ResumableRunPaths)
	rerunPaths := meta.RemoteRunPaths
	if meta.RerunnableRunPaths != nil {
		rerunPaths = *meta.RerunnableRunPaths
	}
	return UnifiedReportSummary{
		ReportSummary: summary, ReportRef: RemoteReportReference(meta.NodeID, meta.RemoteReportID),
		NodeID: meta.NodeID, NodeName: nodeName, IsRemote: true, RemoteReportID: meta.RemoteReportID,
		VerifiedFromRaw: meta.VerifiedFromRaw, Exclusivity: meta.Exclusivity, SourceOnline: online,
		CanResume: canResume, CanRerun: online && validRemoteRunPaths(rerunPaths),
		RemoteRunPaths: slices.Clone(meta.RemoteRunPaths),
	}
}

func (s *Service) AllReports() ([]UnifiedReportSummary, *ApiError) {
	var (
		remoteSummaries []UnifiedReportSummary
		remoteErr       *ApiError
		wg              sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		remoteSummaries, remoteErr = s.remoteReportSummaries("")
	}()
	_, local, apiErr := s.Reports()
	wg.Wait()
	if apiErr != nil {
		return nil, apiErr
	}
	if remoteErr != nil && remoteErr.Code != "settings_incomplete" {
		return nil, remoteErr
	}
	out := make([]UnifiedReportSummary, 0, len(local)+len(remoteSummaries))
	localName := s.localNodeName()
	for _, summary := range local {
		out = append(out, UnifiedReportSummary{
			ReportSummary: summary, ReportRef: summary.ReportId, NodeID: LocalNodeID, NodeName: localName,
			SourceOnline: true, CanResume: slices.ContainsFunc(summary.RunPaths, func(p *string) bool { return p != nil }),
			CanRerun: len(summary.RunIds) > 0,
		})
	}
	out = append(out, remoteSummaries...)
	sort.SliceStable(out, func(i, j int) bool {
		if str(out[i].ModifiedAt) != str(out[j].ModifiedAt) {
			return str(out[i].ModifiedAt) > str(out[j].ModifiedAt)
		}
		return out[i].ReportRef < out[j].ReportRef
	})
	return out, nil
}

func validRemoteRunPaths(paths []string) bool {
	return len(paths) > 0 && !slices.ContainsFunc(paths, func(p string) bool { return !validOpaqueRemotePath(p) })
}

func (s *Service) remoteReportPeerMeta(nodeID, remoteReportID string) (RemoteReportImportMeta, *ApiError) {
	meta, apiErr := s.RemoteReportMetadata(nodeID, remoteReportID)
	if apiErr != nil {
		return RemoteReportImportMeta{}, apiErr
	}
	if s.nodes == nil {
		return RemoteReportImportMeta{}, Err("invalid_request")
	}
	if _, apiErr := s.nodes.peer(nodeID); apiErr != nil {
		return RemoteReportImportMeta{}, apiErr
	}
	return meta, nil
}

func (s *Service) ResumeRemoteReport(ctx context.Context, nodeID, remoteReportID string) ([]RunTask, *ApiError) {
	meta, apiErr := s.remoteReportPeerMeta(nodeID, remoteReportID)
	if apiErr != nil {
		return nil, apiErr
	}
	if meta.ResumableRunPaths == nil || len(*meta.ResumableRunPaths) != 1 || !validRemoteRunPaths(*meta.ResumableRunPaths) {
		return nil, Conflict("not_resumable")
	}
	return s.startNodeBenchmark(ctx, nodeID, "resume", map[string]any{
		"remote_report_id": remoteReportID, "remote_run_ids": meta.RemoteRunIDs, "from_run": (*meta.ResumableRunPaths)[0],
	})
}

func (s *Service) RerunRemoteReport(ctx context.Context, nodeID, remoteReportID string) ([]RunTask, *ApiError) {
	meta, apiErr := s.remoteReportPeerMeta(nodeID, remoteReportID)
	if apiErr != nil {
		return nil, apiErr
	}
	paths := meta.RemoteRunPaths
	if meta.RerunnableRunPaths != nil {
		paths = *meta.RerunnableRunPaths
	}
	if !validRemoteRunPaths(paths) {
		return nil, Err("invalid_request")
	}
	return s.startNodeBenchmark(ctx, nodeID, "rerun", map[string]any{
		"remote_report_id": remoteReportID, "remote_run_ids": meta.RemoteRunIDs, "remote_run_paths": paths,
	})
}

func (s *Service) remoteReportsRoot() (string, *ApiError) {
	workspace := workspaceRoot(s.userSettings())
	if s.paths != nil && strings.TrimSpace(s.paths.Workspace) != "" {
		workspace = &s.paths.Workspace
	}
	if workspace == nil || strings.TrimSpace(*workspace) == "" {
		return "", Err("settings_incomplete")
	}
	return filepath.Join(*workspace, "remote_reports"), nil
}

func ensureCacheDirectory(path string) error {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return os.ErrInvalid
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Mkdir(path, 0o700)
}

func (s *Service) remoteReportDir(nodeID, reportID string, create bool) (string, *ApiError) {
	if !validNodeID(nodeID) || !validRemoteCacheID(reportID) {
		return "", Err("invalid_request")
	}
	root, apiErr := s.remoteReportsRoot()
	if apiErr != nil {
		return "", apiErr
	}
	nodeDir := filepath.Join(root, nodeID)
	reportDir := filepath.Join(nodeDir, reportID)
	if create {
		if os.MkdirAll(filepath.Dir(root), 0o700) != nil {
			return "", Err("internal_error")
		}
		for _, dir := range []string{root, nodeDir, reportDir} {
			if ensureCacheDirectory(dir) != nil {
				return "", Err("internal_error")
			}
		}
		return reportDir, nil
	}
	for _, dir := range []string{root, nodeDir, reportDir} {
		if !isNonSymlinkDir(dir) {
			return "", Err("not_found")
		}
	}
	return reportDir, nil
}

func writeRemoteCacheFile(dir, name string, raw []byte) error {
	return writeFileAtomic(dir, filepath.Join(dir, name), raw, 0o600)
}

func decodeRemoteReportExport(raw json.RawMessage) ([]byte, remoteReportExport, error) {
	var envelope remoteReportExport
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, envelope, err
	}
	studioRaw := envelope.Report
	if len(studioRaw) == 0 {
		var doc map[string]json.RawMessage
		if json.Unmarshal(raw, &doc) == nil && doc["schema_version"] != nil {
			studioRaw = raw
		}
	}
	if len(studioRaw) == 0 {
		return nil, envelope, os.ErrInvalid
	}
	return studioRaw, envelope, nil
}

func (s *Service) RemoteReportMetadata(nodeID, remoteReportID string) (RemoteReportImportMeta, *ApiError) {
	if !validNodeID(nodeID) || !validRemoteCacheID(remoteReportID) {
		return RemoteReportImportMeta{}, Err("invalid_request")
	}
	if meta, found, apiErr := s.loadRemoteReportMetadataFromDB(nodeID, remoteReportID); found || apiErr != nil {
		return meta, apiErr
	}
	dir, apiErr := s.remoteReportDir(nodeID, remoteReportID, false)
	if apiErr != nil {
		return RemoteReportImportMeta{}, apiErr
	}
	return s.readRemoteMetaCached(filepath.Join(dir, "import_meta.json"), nodeID, remoteReportID, false)
}

func (s *Service) RemoteReportIndex(nodeID, remoteReportID string) (*ReportIndex, *ApiError) {
	if !validNodeID(nodeID) || !validRemoteCacheID(remoteReportID) {
		return nil, Err("invalid_request")
	}
	if report, found, apiErr := s.loadRemoteReportIndexFromDB(nodeID, remoteReportID); found || apiErr != nil {
		return report, apiErr
	}
	dir, apiErr := s.remoteReportDir(nodeID, remoteReportID, false)
	if apiErr != nil {
		return nil, apiErr
	}
	studioPath := filepath.Join(dir, "studio.json")
	st, err := os.Lstat(studioPath)
	if err != nil {
		s.evictStudioReportCache(studioPath)
		return nil, Err("not_found")
	}
	if !st.Mode().IsRegular() {
		s.evictStudioReportCache(studioPath)
		return nil, reportUnreadable()
	}
	report, _, err := s.loadStudioReportWithOptions(studioPath, st, false, false)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, Err("not_found")
		}
		return nil, reportUnreadable()
	}
	return &report, nil
}

type remoteReportCandidate struct {
	nodeID          string
	reportID        string
	studioPath      string
	canonStudioPath string
	canonMetaPath   string
	isCanonical     bool
}

func (s *Service) remoteReportSummaries(nodeID string) ([]UnifiedReportSummary, *ApiError) {
	root, apiErr := s.remoteReportsRoot()
	if apiErr != nil {
		return nil, apiErr
	}
	if nodeID != "" && !validNodeID(nodeID) {
		return nil, Err("invalid_request")
	}
	out, seen := s.loadRemoteReportSummariesFromDB(root, nodeID)
	if out == nil {
		out = []UnifiedReportSummary{}
	}
	if !isNonSymlinkDir(root) {
		return out, nil
	}
	nodeEntries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, Err("internal_error")
	}
	canonRoot, canonErr := canonical(root)
	candidates := make([]remoteReportCandidate, 0, len(nodeEntries)*2)
	for _, nodeEntry := range nodeEntries {
		id := nodeEntry.Name()
		if (nodeID != "" && id != nodeID) || !validNodeID(id) || !nodeEntry.IsDir() || nodeEntry.Type()&os.ModeSymlink != 0 {
			continue
		}
		nodeDir := filepath.Join(root, id)
		if !isNonSymlinkDir(nodeDir) {
			continue
		}
		reportEntries, err := os.ReadDir(nodeDir)
		if err != nil {
			continue
		}
		for _, reportEntry := range reportEntries {
			reportID := reportEntry.Name()
			if !reportEntry.IsDir() || reportEntry.Type()&os.ModeSymlink != 0 || !validRemoteCacheID(reportID) || seen[id+"/"+reportID] {
				continue
			}
			reportDir := filepath.Join(nodeDir, reportID)
			if !isNonSymlinkDir(reportDir) {
				continue
			}
			c := remoteReportCandidate{
				nodeID:          id,
				reportID:        reportID,
				studioPath:      filepath.Join(reportDir, "studio.json"),
				canonStudioPath: filepath.Join(reportDir, "studio.json"),
				canonMetaPath:   filepath.Join(reportDir, "import_meta.json"),
			}
			if canonErr == nil {
				canonDir := filepath.Join(canonRoot, id, reportID)
				c.canonStudioPath = filepath.Join(canonDir, "studio.json")
				c.canonMetaPath = filepath.Join(canonDir, "import_meta.json")
				c.isCanonical = true
			}
			candidates = append(candidates, c)
		}
	}
	if len(candidates) == 0 {
		return out, nil
	}
	type remoteLoadResult struct {
		summary UnifiedReportSummary
		ok      bool
	}
	results := make([]remoteLoadResult, len(candidates))
	loadOne := func(i int) {
		c := candidates[i]
		meta, metaErr := s.readRemoteMetaCached(c.canonMetaPath, c.nodeID, c.reportID, c.isCanonical)
		if metaErr != nil {
			return
		}
		st, err := os.Lstat(c.canonStudioPath)
		if err != nil || !st.Mode().IsRegular() {
			s.evictStudioReportCache(c.canonStudioPath)
			return
		}
		reportMeta, _, loadErr := s.loadStudioReportMeta(c.canonStudioPath, st, c.isCanonical, false)
		if loadErr != nil {
			return
		}
		results[i] = remoteLoadResult{
			summary: s.remoteSummaryFromRuns(meta, reportMeta.summaryRuns, c.studioPath, st.ModTime()),
			ok:      true,
		}
	}
	if len(candidates) >= 4 {
		runParallelBounded(len(candidates), 6, loadOne)
	} else {
		for i := range candidates {
			loadOne(i)
		}
	}
	for _, r := range results {
		if r.ok {
			out = append(out, r.summary)
		}
	}
	return out, nil
}
