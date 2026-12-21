package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
	"inferyard/internal/store"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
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
	object                     map[string]any
	studioReportMeta           struct {
		summaryRuns            []ReportListRun
		runIDs, runSourcePaths []string
		evidenceRuns           []inferyard.StudioRun
		caseQualities          []map[string]string
	}
	RemoteReportImportMeta struct {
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
	UnifiedReportSummary struct {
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
	ReportCompareMetrics struct {
		Passed                *int64           `json:"passed"`
		Valid                 *int64           `json:"valid"`
		Rate                  *float64         `json:"rate"`
		QualityComplete       *bool            `json:"quality_complete,omitempty"`
		LatencyP50Ms          *float64         `json:"latency_p50_ms"`
		LatencyP95Ms          *float64         `json:"latency_p95_ms"`
		DecodeTokensPerSecond *float64         `json:"decode_tokens_per_second"`
		OutputTokensPerSecond *float64         `json:"output_tokens_per_second"`
		PeakMemoryBytes       *float64         `json:"peak_memory_bytes"`
		Categories            []ReportCategory `json:"categories,omitempty"`
	}
	ReportCompareRun struct {
		LeftRunID    string                `json:"left_run_id,omitempty"`
		RightRunID   string                `json:"right_run_id,omitempty"`
		Model        string                `json:"model,omitempty"`
		LeftModel    string                `json:"left_model,omitempty"`
		RightModel   string                `json:"right_model,omitempty"`
		LeftBackend  string                `json:"left_backend,omitempty"`
		RightBackend string                `json:"right_backend,omitempty"`
		Left         *ReportCompareMetrics `json:"left"`
		Right        *ReportCompareMetrics `json:"right"`
		SpeedupRatio *float64              `json:"speedup_ratio"`
		SpeedMetric  string                `json:"speed_metric,omitempty"`
	}
	ReportCompareCase struct {
		RunID      string         `json:"run_id,omitempty"`
		CaseID     string         `json:"case_id"`
		LeftRunID  string         `json:"left_run_id,omitempty"`
		RightRunID string         `json:"right_run_id,omitempty"`
		Left       *ReportRequest `json:"left"`
		Right      *ReportRequest `json:"right"`
	}
	ReportComparison struct {
		LeftRef       string               `json:"left_ref"`
		RightRef      string               `json:"right_ref"`
		LeftBackend   string               `json:"left_backend,omitempty"`
		RightBackend  string               `json:"right_backend,omitempty"`
		LeftBackends  []string             `json:"left_backends,omitempty"`
		RightBackends []string             `json:"right_backends,omitempty"`
		LeftQuality   ReportCompareMetrics `json:"left_quality"`
		RightQuality  ReportCompareMetrics `json:"right_quality"`
		Runs          []ReportCompareRun   `json:"runs"`
		Cases         []ReportCompareCase  `json:"cases"`
	}
	aggregate struct {
		Progress                    RunProgress
		caseIndex, requests         map[string]int
		casePrompts, caseRefAnswers map[string]string
		partials                    map[string]*strings.Builder
		stop, started, finished     *string
		cpuPrevious                 map[ResourceSource]object
		resourceGap                 time.Duration
	}
	scannedRun struct {
		batchPath, id, path, trialID, relation, parentRunID string
		isContextSpeed, sealed, resumableByEvents           bool
		planTrialIDs                                        []string
		baseSummary                                         RunSummary
	}
)

const remoteReportRefPrefix, remoteDBCacheKeyPrefix, CompareSpeedDecode, CompareSpeedOutput, maxLiveCaseResponseBytes = "remote://", "remote-db://", "decode", "output", 512 * 1024

func obj(v any) object           { m, _ := v.(map[string]any); return m }
func document(raw []byte) object { var m object; _ = json.Unmarshal(raw, &m); return m }
func payload(raw []byte, name string) object {
	return obj(obj(obj(document(raw)["documents"])[name])["payload"])
}
func text(v any) *string { s, ok := v.(string); return pick(ok && s != "", &s, (*string)(nil)) }
func number(v any) *float64 {
	if n, ok := v.(json.Number); ok {
		f, err := n.Float64()
		return pick(err == nil, &f, (*float64)(nil))
	}
	if rv := reflect.ValueOf(v); rv.CanFloat() {
		return ptr(rv.Float())
	} else if rv.CanInt() {
		return ptr(float64(rv.Int()))
	} else if rv.CanUint() {
		return ptr(float64(rv.Uint()))
	}
	return nil
}
func integer(v any) *int64 {
	if n, ok := v.(json.Number); ok {
		if x, err := n.Int64(); err == nil {
			return &x
		}
	}
	if rv := reflect.ValueOf(v); rv.CanInt() {
		return ptr(rv.Int())
	} else if f := number(v); f != nil {
		return ptr(int64(*f))
	}
	return nil
}
func newAggregate(raw []byte) *aggregate {
	docs := obj(document(raw)["documents"])
	doc := func(k string) object { return obj(obj(docs[k])["payload"]) }
	prompts, refAnswers := map[string]string{}, map[string]string{}
	cases, _ := doc("bundle")["cases"].([]any)
	for _, entry := range cases {
		m := obj(entry)
		id, cat, p, ref := str(text(m["case_id"])), str(text(m["category"])), str(text(m["prompt"])), str(text(m["reference_answer"]))
		if id != "" && p != "" {
			prompts[id] = p
		}
		if id != "" && cat != "performance" && cat != "svg" && ref != "" {
			refAnswers[id] = ref
		}
	}
	a := &aggregate{Progress: RunProgress{Cases: []CaseProgress{}}, caseIndex: map[string]int{}, requests: map[string]int{}, casePrompts: prompts, caseRefAnswers: refAnswers, partials: map[string]*strings.Builder{}, cpuPrevious: map[ResourceSource]object{}, resourceGap: 2 * time.Second}
	if iv := number(obj(doc("config")["telemetry"])["interval_ms"]); iv != nil && *iv > 0 {
		a.resourceGap = time.Duration(*iv * 2 * float64(time.Millisecond))
	}
	if ids, ok := doc("selection")["case_ids"].([]any); ok {
		for _, rawID := range ids {
			if cid := str(text(rawID)); cid != "" && !hasKey(a.caseIndex, cid) {
				a.caseIndex[cid], a.Progress.Cases = len(a.Progress.Cases), append(a.Progress.Cases, CaseProgress{CaseId: cid, State: "pending", Prompt: optStrPtr(prompts[cid]), ReferenceAnswer: optStrPtr(refAnswers[cid])})
			}
		}
		a.Progress.Total = ptr(int64(len(a.Progress.Cases)))
	}
	return a
}
func (a *aggregate) applyBatch(n int, at func(int) (int64, string, string, object)) {
	dirty := map[string]int{}
	for k := range n {
		seq, phase, eventType, m := at(k)
		utc, d, req := text(m["utc"]), obj(m["data"]), str(text(m["request_id"]))
		a.started, a.Progress.LastSeq, a.Progress.Phase = cmp.Or(a.started, utc), pick(seq > 0, seq, a.Progress.LastSeq), cmp.Or(optStrPtr(phase), a.Progress.Phase)
		switch eventType {
		case "request_started":
			if id := str(text(d["case_id"])); id != "" {
				if !hasKey(a.caseIndex, id) {
					a.caseIndex[id], a.Progress.Cases = len(a.Progress.Cases), append(a.Progress.Cases, CaseProgress{CaseId: id})
				}
				i := a.caseIndex[id]
				a.requests[req] = i
				delete(a.partials, req)
				delete(dirty, req)
				c := &a.Progress.Cases[i]
				c.State, c.StartedAt, c.PlanIndex, c.Prompt, c.ReferenceAnswer, a.Progress.CurrentCaseId = "running", utc, integer(d["plan_index"]), cmp.Or(c.Prompt, optStrPtr(a.casePrompts[id])), cmp.Or(c.ReferenceAnswer, optStrPtr(a.caseRefAnswers[id])), &c.CaseId
			}
		case "content":
			if i, ok := a.requests[req]; ok && str(text(d["text"])) != "" {
				if a.partials[req] == nil {
					a.partials[req] = &strings.Builder{}
				}
				if buf := a.partials[req]; maxLiveCaseResponseBytes > buf.Len() {
					buf.WriteString(truncateUTF8Bytes(str(text(d["text"])), maxLiveCaseResponseBytes-buf.Len()))
				}
				dirty[req] = i
			}
		case "request_finished":
			if i, ok := a.requests[req]; ok {
				c := &a.Progress.Cases[i]
				c.State, c.FinishedAt, c.ErrorCategory, c.Response, a.Progress.CurrentCaseId = str(text(d["execution_state"])), utc, text(d["error_category"]), nil, nil
				if content := str(text(d["content"])); content != "" {
					c.Response = ptr(truncateUTF8Bytes(content, maxLiveCaseResponseBytes))
				} else if buf := a.partials[req]; buf != nil && buf.Len() > 0 {
					c.Response = ptr(buf.String())
				}
				delete(a.partials, req)
				delete(dirty, req)
				if start, end := number(d["t_send_ns"]), number(d["t_terminal_ns"]); start != nil && end != nil && *end >= *start {
					c.DurationMs = ptr((*end - *start) / 1e6)
				}
			}
		case "score":
			if i, ok := a.requests[req]; ok {
				a.Progress.Cases[i].Category, a.Progress.Cases[i].QualityState = text(d["category"]), text(d["quality_state"])
			}
		case "run_stopped":
			a.stop, a.finished = text(d["reason"]), utc
		}
	}
	for req, idx := range dirty {
		if buf := a.partials[req]; buf != nil && buf.Len() > 0 {
			a.Progress.Cases[idx].Response = ptr(buf.String())
		}
	}
	a.Progress.Done = 0
	for _, c := range a.Progress.Cases {
		a.Progress.Done += pick(slices.Contains([]string{"completed", "failed", "cancelled", "invalid"}, c.State), int64(1), 0)
	}
	if a.Progress.Total != nil && *a.Progress.Total < a.Progress.Done {
		a.Progress.Total = ptr(a.Progress.Done)
	}
}
func (a *aggregate) eventMap(seq int64, phase, eventType string, m object) {
	a.applyBatch(1, func(int) (int64, string, string, object) { return seq, phase, eventType, m })
}
func (a *aggregate) events(rs []evidence.Record) {
	a.applyBatch(len(rs), func(i int) (int64, string, string, object) {
		return rs[i].Seq, rs[i].Phase, rs[i].EventType, document(rs[i].Raw)
	})
}
func (s *Service) scan(u UserSettings) (RunHistoryResponse, *ApiError) {
	results := s.resultsRoot(u)
	h := RunHistoryResponse{ResultsRoot: results, ScannedAt: now(), Batches: []BatchSummary{}, StandaloneRuns: []RunSummary{}}
	if results == nil {
		return h, nil
	} else if _, e := os.Stat(*results); e != nil {
		return h, pick(os.IsNotExist(e), (*ApiError)(nil), Err("internal_error"))
	}
	host, err := s.hostStatePath, error(nil)
	if host == "" {
		host, err = evidence.HostStatePath()
	}
	scanRoot, cErr := canonical(*results)
	dirtyRunID, dErr := evidence.ReadDirtyRunID(host)
	if cmp.Or(err, cErr, dErr) != nil {
		return h, Err("internal_error")
	}
	runs, batchPaths, batchSpans, walkErr := [][2]string(nil), []string(nil), [][2]int(nil), error(nil)
	var walk func(string, string)
	walk = func(dir, batch string) {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			if err != nil && !os.IsNotExist(err) {
				walkErr = cmp.Or(walkErr, err)
			}
			return
		}
		if _, err := os.Lstat(filepath.Join(dir, "inputs.json")); !os.IsNotExist(err) {
			runs = append(runs, [2]string{dir, batch})
		} else if _, err := os.Lstat(filepath.Join(dir, "batch.json")); !os.IsNotExist(err) {
			if _, err := evidence.ReadRegularJSONObject(filepath.Join(dir, "batch.json")); err == nil {
				start := len(runs)
				walk(filepath.Join(dir, "runs"), dir)
				batchPaths, batchSpans = append(batchPaths, dir), append(batchSpans, [2]int{start, len(runs)})
			}
		} else if entries, err := os.ReadDir(dir); err != nil && !os.IsNotExist(err) {
			walkErr = cmp.Or(walkErr, err)
		} else {
			for _, e := range entries {
				if e.IsDir() {
					walk(filepath.Join(dir, e.Name()), batch)
				}
			}
		}
	}
	if walk(scanRoot, ""); walkErr != nil {
		return h, Err("internal_error")
	}
	slots, seenDisk := make([]scannedRun, len(runs)), make(map[string]bool, len(runs))
	runParallelBounded(len(runs), 6, func(i int) {
		r, err := evidence.ReadRun(runs[i][0], runs[i][1])
		if err != nil {
			return
		}
		if evidence.IsContextSpeedRun(r.Inputs) {
			slots[i] = scannedRun{batchPath: runs[i][1], isContextSpeed: true, id: r.ID, path: runs[i][0]}
			return
		}
		rows, _, tailErr := evidence.TailLog(r.Path, "events.jsonl", evidence.Cursor{})
		if tailErr != nil && !os.IsNotExist(tailErr) {
			return
		}
		docs := obj(document(r.Inputs)["documents"])
		runDoc, cfgDoc, bundleDoc, planDoc := obj(obj(docs["run"])["payload"]), obj(obj(docs["config"])["payload"]), obj(obj(docs["bundle"])["payload"]), obj(obj(docs["plan"])["payload"])
		modelDoc, engineDoc, a := obj(cfgDoc["model"]), obj(cfgDoc["engine"]), newAggregate(r.Inputs)
		a.events(rows)
		durStart, durDone := false, false
		for _, rec := range rows {
			durStart = durStart || rec.EventType == "duration_started"
			if rec.EventType == "duration_closed" {
				durDone = str(text(obj(document(rec.Raw)["data"])["reason"])) == "duration_elapsed"
			}
		}
		rawTrials, _ := planDoc["trials"].([]any)
		planTrials := make([]string, 0, len(rawTrials))
		for _, tr := range rawTrials {
			planTrials = append(planTrials, str(text(obj(tr)["trial_id"])))
		}
		v := RunSummary{RunId: r.ID, Path: r.Path, Status: "partial", Sealed: r.State == evidence.Sealed, StopReason: a.stop, StartedAt: a.started, FinishedAt: a.finished, Relation: text(runDoc["relation"]), ParentRunId: text(runDoc["parent_run_id"]), ModelName: text(modelDoc["display_name"]), ModelPath: text(modelDoc["local_path"]), Engine: text(engineDoc["adapter"]), EngineFamily: text(engineDoc["family"]), Backend: text(engineDoc["backend"]), ServedModel: text(engineDoc["served_model"]), Bundle: text(bundleDoc["bundle_id"]), BatchId: pick(r.BatchPath != "", ptr(filepath.Base(r.BatchPath)), (*string)(nil)), Completeness: pick(a.stop != nil, ptr(pickStr(a.stop != nil && runComplete(a.Progress, r, runDoc, a.stop), "complete", "incomplete")), (*string)(nil))}
		sc, hasScore := runScore(a.Progress.Cases, caseCategories(r.Inputs), str(v.Completeness) == "complete")
		v.Score = pick(hasScore, &sc, (*RunScore)(nil))
		slots[i] = scannedRun{batchPath: runs[i][1], id: r.ID, path: r.Path, sealed: v.Sealed, trialID: str(text(runDoc["trial_id"])), relation: str(text(runDoc["relation"])), parentRunID: str(text(runDoc["parent_run_id"])), planTrialIDs: planTrials, baseSummary: v, resumableByEvents: (a.Progress.Total != nil && a.Progress.Done < *a.Progress.Total) || (durStart && !durDone)}
	})
	for i := range slots {
		seenDisk[cleanOrCanonical(runs[i][0])] = true
		if sl := &slots[i]; sl.path != "" && !sl.isContextSpeed {
			sl.baseSummary.Status = evidence.RunStatus(sl.baseSummary.Sealed, str(sl.baseSummary.Completeness), str(sl.baseSummary.StopReason), dirtyRunID != "" && sl.id == dirtyRunID)
			if sl.batchPath == "" {
				h.StandaloneRuns = append(h.StandaloneRuns, sl.baseSummary)
			}
		}
	}
	_ = s.withWorkspaceDBRead(func(ctx context.Context, wdb *store.WorkspaceDB) error {
		rows, _ := wdb.ListRuns(ctx, store.RunListOptions{Budget: store.Budget{MaxRows: 10000, MaxBytes: 64 << 20}})
		for _, row := range rows {
			if row.SourceMTimeNS == 0 && strings.HasPrefix(row.RunPath, "db://") && !row.IsContextSpeed && !seenDisk[row.RunPath] {
				h.StandaloneRuns = append(h.StandaloneRuns, RunSummary{RunId: row.RunID, Path: row.RunPath, Status: evidence.RunStatus(row.Sealed, row.Completeness, row.StopReason, dirtyRunID != "" && row.RunID == dirtyRunID), Sealed: row.Sealed, Completeness: optStrPtr(row.Completeness), StopReason: optStrPtr(row.StopReason), StartedAt: optStrPtr(row.StartedAt), FinishedAt: optStrPtr(row.FinishedAt), Relation: optStrPtr(row.Relation), ParentRunId: optStrPtr(row.ParentRunID), ModelName: optStrPtr(row.ModelName), ModelPath: optStrPtr(row.ModelPath), Engine: optStrPtr(row.EngineName), EngineFamily: optStrPtr(row.EngineFamily), Backend: optStrPtr(row.Backend), ServedModel: optStrPtr(row.ServedModel), Bundle: optStrPtr(row.BundleID), BatchId: optStrPtr(row.BatchID), Score: pick(row.ValidCases > 0, &RunScore{Valid: row.ValidCases, Passed: row.PassedCases, Rate: cmp.Or(cloneValPtr(row.PassRate), pick(row.Completeness == "complete", ptr(float64(row.PassedCases)/float64(max(row.ValidCases, 1))), (*float64)(nil)))}, (*RunScore)(nil))})
			}
		}
		return nil
	})
	cmpDesc := func(a, b RunSummary) int { return compareRFC3339(str(b.StartedAt), str(a.StartedAt)) }
	for bi, bp := range batchPaths {
		if evidence.IsContextSpeedBatch(bp) {
			continue
		}
		bs, okInBatch, validRuns := BatchSummary{BatchId: filepath.Base(bp), Path: bp, Runs: []RunSummary{}}, 0, []scannedRun(nil)
		for _, sl := range slots[batchSpans[bi][0]:batchSpans[bi][1]] {
			if sl.path != "" {
				if okInBatch++; !sl.isContextSpeed {
					bs.Runs, validRuns = append(bs.Runs, sl.baseSummary), append(validRuns, sl)
				}
			}
		}
		if len(bs.Runs) == 0 && okInBatch > 0 {
			continue
		}
		if len(validRuns) > 0 {
			for _, id := range validRuns[0].planTrialIDs {
				latest, count, anomalous, childOf := -1, 0, false, map[string]int{}
				for i, r := range validRuns {
					if r.trialID == id {
						if count++; r.relation != "resume" {
							anomalous, latest = anomalous || latest != -1, i
						} else {
							anomalous, childOf[r.parentRunID] = anomalous || hasKey(childOf, r.parentRunID), i
						}
					}
				}
				visited := map[int]bool{latest: true}
				for next, ok := childOf[validRuns[max(latest, 0)].id]; !anomalous && latest >= 0 && ok && !visited[next]; next, ok = childOf[validRuns[latest].id] {
					latest, visited[next] = next, true
				}
				if !anomalous && latest >= 0 && len(visited) == count && validRuns[latest].resumableByEvents {
					bs.Runs[latest].Resumable = true
					break
				}
			}
		}
		slices.SortStableFunc(bs.Runs, cmpDesc)
		h.Batches = append(h.Batches, bs)
	}
	slices.SortStableFunc(h.StandaloneRuns, cmpDesc)
	firstStart := func(b BatchSummary) string {
		if len(b.Runs) > 0 {
			return str(b.Runs[0].StartedAt)
		}
		return ""
	}
	slices.SortStableFunc(h.Batches, func(a, b BatchSummary) int { return compareRFC3339(firstStart(b), firstStart(a)) })
	return h, nil
}
func compareRFC3339(a, b string) int {
	if ta, ea := time.Parse(time.RFC3339Nano, strings.TrimSpace(a)); ea == nil {
		if tb, eb := time.Parse(time.RFC3339Nano, strings.TrimSpace(b)); eb == nil {
			return ta.Compare(tb)
		}
	}
	return strings.Compare(a, b)
}
func (s *Service) scanAndStore(u UserSettings, clearRebuilding bool) (RunHistoryResponse, *ApiError) {
	h, err := s.scan(u)
	s.mu.Lock()
	if str(s.resultsRoot(s.settings)) == str(s.resultsRoot(u)) {
		s.history, s.rebuilding = pick(err == nil, h, s.history), s.rebuilding && !clearRebuilding
	}
	s.mu.Unlock()
	return h, err
}
func (s *Service) rebuild(u UserSettings) { _, _ = s.scanAndStore(u, true) }
func (s *Service) History() (RunHistoryResponse, *ApiError) {
	s.mu.Lock()
	if s.rebuilding {
		h := clone(s.history)
		s.mu.Unlock()
		return h, nil
	}
	u := clone(s.settings)
	s.mu.Unlock()
	return s.scanAndStore(u, false)
}
func RemoteReportReference(n, r string) string { return remoteReportRefPrefix + n + "/" + r }
func reportCacheKey(p string) string           { return cleanOrCanonical(p) }
func reportUnreadable() *ApiError {
	return errWithMsg("report_unreadable", l10n.TR("core.report.err.unreadable"))
}
func parseRemoteReportRef(ref string) (string, string, bool) {
	rest, ok := strings.CutPrefix(ref, remoteReportRefPrefix)
	n, r, cut := strings.Cut(rest, "/")
	return n, r, ok && cut && !strings.Contains(r, "/")
}
func ReportListRunFromStudioRun(run ReportRun) ReportListRun {
	var outTPS, decTPS *float64
	if tp := run.Dashboard.Throughput; tp != nil {
		outTPS, decTPS = cloneValPtr(tp.OutputTokensPerSecond), cloneValPtr(tp.DecodeTokensPerSecond)
	}
	return ReportListRun{RunID: run.Source.RunID, Model: run.Model, Engine: ReportEngineDisplay(run.Profile.Engine), BundleLabel: run.Facets.BundleLabel, Backend: run.Profile.Engine.Backend, ContextSize: cloneValPtr(run.ContextSize), Title: cloneValPtr(run.Profile.Title), Quality: clone(run.Dashboard.Quality), Categories: clone(run.Dashboard.Categories), DecodeTPS: decTPS, OutputTPS: outTPS, LatencyP50MS: cloneValPtr(run.Dashboard.Latency.P50), PeakRSSBytes: cloneValPtr(run.Dashboard.SampledPeakRSSBytes)}
}
func studioReportListRuns(runs []ReportRun) []ReportListRun {
	out := make([]ReportListRun, len(runs))
	for i, r := range runs {
		out[i] = ReportListRunFromStudioRun(r)
	}
	return out
}
func buildStudioReportMeta(report inferyard.StudioReport) studioReportMeta {
	n := len(report.Runs)
	meta := studioReportMeta{summaryRuns: studioReportListRuns(report.Runs), runIDs: make([]string, n), runSourcePaths: make([]string, n), evidenceRuns: make([]inferyard.StudioRun, n), caseQualities: make([]map[string]string, n)}
	for i, run := range report.Runs {
		meta.runIDs[i], meta.runSourcePaths[i] = run.Source.RunID, run.Source.Path
		for _, req := range run.Requests {
			if cid, qs := strings.TrimSpace(req.CaseID), strings.TrimSpace(str(req.Quality)); cid != "" && qs != "" {
				mapPut(&meta.caseQualities[i], cid, qs)
			}
		}
		run.Requests, run.SVGOutputs = nil, nil
		meta.evidenceRuns[i] = run
	}
	return meta
}
func buildReportSummaryFromMeta(reportDir, reportID, modifiedAt string, meta studioReportMeta) ReportSummary {
	r := ReportSummary{ReportId: reportID, Path: reportDir, ModifiedAt: ptr(modifiedAt), RunIds: pick(len(meta.runIDs) > 0, meta.runIDs, []string{}), RunPaths: make([]*string, len(meta.runSourcePaths)), RunSummaries: meta.summaryRuns}
	for i, src := range meta.runSourcePaths {
		if src != "" && !filepath.IsAbs(src) && reportDir != "" && !strings.HasPrefix(reportDir, "db://") {
			src = filepath.Join(reportDir, src)
		}
		if src != "" && regularFileExists(filepath.Join(src, "inputs.json")) {
			abs, _ := filepath.Abs(src)
			r.RunPaths[i] = &abs
		}
	}
	return r
}
func (s *Service) readRunInputsConfigCached(sourcePath, reportDir string) (out cachedRunInputs) {
	if p := strings.TrimSpace(sourcePath); p != "" {
		p, ok := pickStr(!filepath.IsAbs(p) && reportDir != "", filepath.Join(reportDir, p), p), false
		_ = s.withWorkspaceDBRead(func(ctx context.Context, wdb *store.WorkspaceDB) error {
			if row, found, err := wdb.GetRunByPath(ctx, cleanOrCanonical(p)); err == nil && found && (row.EngineFamily != "" || row.ContextSize != 0 || row.ModelPath != "" || row.ModelName != "") {
				out, ok = cachedRunInputs{strings.TrimSpace(row.EngineFamily), cmp.Or(strings.TrimSpace(row.ModelPath), strings.TrimSpace(row.ModelName)), strings.TrimSpace(row.ReasoningMode), row.ContextSize}, true
			}
			return nil
		})
		if !ok {
			out = readRunInputsConfig(filepath.Clean(filepath.Join(p, "inputs.json")))
		}
	}
	return out
}
func (s *Service) loadStudioReport(studioJSONPath string) (inferyard.StudioReport, os.FileInfo, error) {
	cleanPath := reportCacheKey(studioJSONPath)
	st, err := os.Stat(cleanPath)
	if err != nil || !st.Mode().IsRegular() {
		s.evictStudioReportCache(cleanPath)
		return inferyard.StudioReport{}, nil, cmp.Or(err, os.ErrInvalid)
	}
	if cached, ok := s.caches.getReport(cleanPath, st.Size(), st.ModTime().UnixNano()); ok {
		return cached, st, nil
	}
	raw, err := os.ReadFile(cleanPath)
	var report inferyard.StudioReport
	if err == nil {
		report, err = inferyard.ParseStudioReport(raw)
	}
	if err != nil {
		s.evictStudioReportCache(cleanPath)
		return inferyard.StudioReport{}, st, err
	}
	for i := range report.Runs {
		run := &report.Runs[i]
		if needFam := strings.TrimSpace(str(run.Profile.Engine.Family)) == ""; needFam || run.ContextSize == nil {
			in := s.readRunInputsConfigCached(run.Source.Path, filepath.Dir(cleanPath))
			run.Profile.Engine.Family, run.ContextSize = pick(needFam && in.engineFamily != "", optStrPtr(in.engineFamily), run.Profile.Engine.Family), pick(run.ContextSize == nil && in.contextSize > 0, ptr(in.contextSize), run.ContextSize)
		}
	}
	s.caches.putReport(cleanPath, st.Size(), st.ModTime().UnixNano(), report)
	return report, st, nil
}
func (s *Service) loadStudioReportMeta(studioJSONPath string, knownInfo os.FileInfo, pathIsCanonical, _ bool) (studioReportMeta, os.FileInfo, error) {
	report, st, err := s.loadStudioReport(pickStr(pathIsCanonical, studioJSONPath, reportCacheKey(studioJSONPath)))
	return pick(err == nil, buildStudioReportMeta(report), studioReportMeta{}), cmp.Or(st, knownInfo), err
}
func (s *Service) reportMeta(reference string) (studioReportMeta, *ApiError) {
	p, e := s.resolveReportStudioJSON(reference)
	if e != nil {
		return studioReportMeta{}, e
	}
	meta, _, err := s.loadStudioReportMeta(p, nil, false, true)
	return meta, pick(err != nil, reportUnreadable(), (*ApiError)(nil))
}
func (s *Service) remoteDiskPath(nodeID, repID, file string) string {
	if root, err := s.remoteReportsRoot(); err == nil {
		return filepath.Join(root, nodeID, repID, file)
	}
	return ""
}
func (s *Service) CachedReportIndex(reference string) (cached *ReportIndex, ok bool) {
	studioPath := ""
	if nodeID, repID, isRem := parseRemoteReportRef(reference); isRem {
		if !validNodeID(nodeID) || !validRemoteCacheID(repID) {
			return nil, false
		}
		scopeKey := s.remoteReportsScopeKey()
		_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
			if _, updatedAt, found, err := sdb.getRemoteReportMeta(ctx, scopeKey, nodeID, repID); err == nil && found {
				if rep, hit := s.caches.getReport(remoteDBCacheKeyPrefix+scopeKey+"/"+nodeID+"/"+repID, -1, parseUpdatedAtNano(updatedAt)); hit {
					cached = &rep
				}
			}
			return nil
		})
		if cached == nil {
			studioPath = s.remoteDiskPath(nodeID, repID, "studio.json")
		}
	} else if p, e := s.resolveReportStudioJSON(reference); e == nil {
		studioPath = p
	}
	if cached == nil && studioPath != "" {
		cleanPath := reportCacheKey(studioPath)
		if st, err := os.Stat(cleanPath); err == nil && st.Mode().IsRegular() {
			if rep, hit := s.caches.getReport(cleanPath, st.Size(), st.ModTime().UnixNano()); hit {
				cached = &rep
			}
		}
	}
	return cached, cached != nil
}
func (s *Service) reportSummary(path string) (ReportSummary, error) {
	studioPath := filepath.Join(path, "studio.json")
	file, e := os.Stat(studioPath)
	if e != nil {
		s.evictStudioReportCache(filepath.Clean(studioPath))
		return ReportSummary{ReportId: filepath.Base(path), Path: path, RunIds: []string{}, RunPaths: []*string{}, Unreadable: true}, e
	}
	modStr := file.ModTime().UTC().Format(time.RFC3339Nano)
	meta, _, err := s.loadStudioReportMeta(studioPath, file, false, true)
	return pick(err == nil, buildReportSummaryFromMeta(path, filepath.Base(path), modStr, meta), ReportSummary{ReportId: filepath.Base(path), Path: path, ModifiedAt: ptr(modStr), RunIds: []string{}, RunPaths: []*string{}, Unreadable: true}), err
}
func (s *Service) readPureDBReport(reportID string) (out *ReportIndex, ok bool) {
	if reportID == "" || strings.ContainsAny(reportID, `/\`) || reportID == "." || reportID == ".." {
		return nil, false
	}
	_ = s.withWorkspaceDBRead(func(ctx context.Context, wdb *store.WorkspaceDB) error {
		if rec, found, err := wdb.GetReport(ctx, reportID); err == nil && found && len(rec.PayloadJSON) > 0 && (rec.SourceMTimeNS == 0 || rec.ReportPath == "" || strings.HasPrefix(rec.ReportPath, "db://")) {
			if report, pErr := inferyard.ParseStudioReport(rec.PayloadJSON); pErr == nil {
				out = &report
			}
		}
		return nil
	})
	return out, out != nil
}
func (s *Service) Reports() (*string, []ReportSummary, *ApiError) {
	root := s.reportsRoot(s.userSettings())
	if root == nil {
		return nil, []ReportSummary{}, nil
	}
	entries, e := os.ReadDir(*root)
	if e != nil && !os.IsNotExist(e) {
		return root, nil, Err("internal_error")
	}
	seenDisk, dirs := map[string]bool{}, []string{}
	for _, entry := range entries {
		dir := filepath.Join(*root, entry.Name())
		if _, serr := os.Lstat(filepath.Join(dir, "studio.json")); entry.IsDir() && serr == nil {
			seenDisk[entry.Name()], dirs = true, append(dirs, dir)
		}
	}
	out := make([]ReportSummary, len(dirs))
	runParallelBounded(len(dirs), 6, func(i int) { out[i], _ = s.reportSummary(dirs[i]) })
	_ = s.withWorkspaceDBRead(func(ctx context.Context, wdb *store.WorkspaceDB) error {
		rows, _ := wdb.ListReportSummaries(ctx, store.Budget{MaxRows: 10000, MaxBytes: 64 << 20})
		for _, row := range rows {
			if row.SourceMTimeNS == 0 && !seenDisk[row.ReportID] {
				if rep, ok := s.readPureDBReport(row.ReportID); ok {
					out = append(out, buildReportSummaryFromMeta(row.ReportPath, row.ReportID, row.ModifiedAt, buildStudioReportMeta(*rep)))
				}
			}
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b ReportSummary) int { return strings.Compare(str(b.ModifiedAt), str(a.ModifiedAt)) })
	return root, out, nil
}
func (s *Service) CreateReport(req CreateReportRequest) (ReportSummary, *ApiError) {
	sum, _, err := s.createReportDetailed(s.ctx, req, "")
	return sum, err
}
func (s *Service) CreateManualReport(req CreateReportRequest) (ReportSummary, *ApiError) {
	sum, _, err := s.createReportDetailed(s.ctx, req, ReportEventSourceManual)
	return sum, err
}
func (s *Service) createReportDetailed(ctx context.Context, req CreateReportRequest, source string) (r ReportSummary, repRes reporting.StudioReportResult, apiErr *ApiError) {
	u := s.userSettings()
	results := s.resultsRoot(u)
	if len(req.RunPaths) < 1 || len(req.RunPaths) > 100 || results == nil {
		return r, repRes, pick(len(req.RunPaths) < 1 || len(req.RunPaths) > 100, Err("invalid_request"), Conflict("settings_incomplete"))
	}
	paths, seen := make([]string, 0, len(req.RunPaths)), map[string]bool{}
	for _, rawPath := range req.RunPaths {
		p, e := Resolve(*results, rawPath)
		if !filepath.IsAbs(rawPath) || e != nil || seen[p] {
			return r, repRes, Err("invalid_request")
		}
		if raw, rerr := os.ReadFile(filepath.Join(p, "inputs.json")); rerr == nil && evidence.IsContextSpeedRun(raw) {
			return r, repRes, Err("context_speed_report_forbidden")
		}
		seen[p], paths = true, append(paths, p)
	}
	h, scanErr := s.scan(u)
	if scanErr != nil {
		return r, repRes, scanErr
	}
	known := map[string]bool{}
	for _, b := range append([]BatchSummary{{Runs: h.StandaloneRuns}}, h.Batches...) {
		for _, run := range b.Runs {
			known[run.Path] = true
		}
	}
	if slices.ContainsFunc(paths, func(p string) bool { return !known[p] }) {
		return r, repRes, Err("not_found")
	} else if ctx.Err() != nil {
		return r, repRes, Err("cancelled")
	}
	select {
	case s.reportSem <- struct{}{}:
		defer func() { <-s.reportSem }()
	case <-ctx.Done():
		return r, repRes, Err("cancelled")
	}
	root, base, outPath, err := *s.reportsRoot(u), "report-"+time.Now().UTC().Format("20060102T150405Z"), "", error(nil)
	if os.MkdirAll(root, 0o700) != nil {
		return r, repRes, Err("internal_error")
	}
	for n := 1; ; n++ {
		outPath = filepath.Join(root, pickStr(n == 1, base, fmt.Sprintf("%s-%d", base, n)))
		if _, err = os.Lstat(outPath); os.IsNotExist(err) {
			break
		} else if err != nil {
			return r, repRes, Err("internal_error")
		}
	}
	if repRes, _, err = reporting.WriteStudioReportWithStoreContext(ctx, s.workspaceDBForWrite(), paths, outPath); err != nil {
		return r, repRes, Err(pickStr(isContextCancelled(ctx, err), "cancelled", "cli_error"))
	} else if r, err = s.reportSummary(outPath); err != nil {
		return r, repRes, Err("internal_error")
	}
	s.recordReportExclusivity(r.ReportId, r.RunIds)
	s.Bus.Publish("report.created", pick(source != "", map[string]any{"report": r, "source": source}, map[string]any{"report": r}))
	return r, repRes, nil
}
func classifyWizardReportError(err error) (int, []string) {
	if _, ok := errors.AsType[*evidence.UnsupportedFormatError](err); ok {
		return 2, []string{"unsupported_format"}
	} else if _, ok := errors.AsType[*analysis.UnsupportedFormatError](err); ok {
		return 2, []string{"unsupported_format"}
	} else if _, ok := errors.AsType[*bundles.ContractError](err); ok {
		return 2, []string{"invalid_input"}
	} else if ee, ok := errors.AsType[*evidence.EvidenceError](err); ok && strings.TrimSpace(ee.Code) != "" {
		return 4, []string{strings.TrimSpace(ee.Code)}
	} else if aee, ok := errors.AsType[*analysis.EvidenceError](err); ok && strings.TrimSpace(aee.Code) != "" {
		return 4, []string{strings.TrimSpace(aee.Code)}
	}
	return 4, []string{"io_error"}
}
func (s *Service) ReportFile(relative string) (string, *ApiError) {
	root, parts := s.reportsRoot(s.userSettings()), strings.Split(relative, "/")
	if root == nil {
		return "", Err("not_found")
	} else if relative == "" || strings.Contains(relative, "\\") || strings.ContainsRune(relative, 0) || len(parts) < 2 || slices.ContainsFunc(parts, func(p string) bool { return p == "" || p == "." || p == ".." }) {
		return "", Err("invalid_request")
	} else if p, e := Resolve(filepath.Join(*root, parts[0]), filepath.Join(*root, relative)); e != nil {
		return "", Err("invalid_request")
	} else if _, e = Resolve(*root, p); e != nil {
		return "", Err("invalid_request")
	} else {
		return pickStr(regularFileExists(p), p, ""), pick(regularFileExists(p), (*ApiError)(nil), Err("not_found"))
	}
}
func (s *Service) resolveReportStudioJSON(reference string) (string, *ApiError) {
	if filepath.IsAbs(reference) {
		root := s.reportsRoot(s.userSettings())
		if root == nil {
			return "", Err("not_found")
		}
		resolvedRoot, err := canonical(*root)
		resolved, rerr := Resolve(resolvedRoot, reference)
		rel, relErr := filepath.Rel(resolvedRoot, resolved)
		if cmp.Or(err, rerr, relErr) != nil {
			return "", Err("invalid_request")
		}
		reference = filepath.ToSlash(rel)
	}
	p, e := s.ReportFile(reference + "/studio.json")
	if e != nil && e.Code == "not_found" && slices.ContainsFunc([]string{"index.json", "report.html"}, func(name string) bool { _, le := s.ReportFile(reference + "/" + name); return le == nil }) {
		return "", errWithMsg("unsupported_report_format", l10n.TR("core.report.err.unsupported_format"))
	}
	return p, e
}
func (s *Service) ReportIndex(reference string) (*ReportIndex, *ApiError) {
	if p, e := s.resolveReportStudioJSON(reference); e != nil {
		if dbReport, ok := s.readPureDBReport(reference); e.Code == "not_found" && ok {
			return dbReport, nil
		}
		return nil, e
	} else if report, _, err := s.loadStudioReport(p); err != nil {
		return nil, reportUnreadable()
	} else {
		return &report, nil
	}
}
func (s *Service) remoteReportsScopeKey() string {
	return normalizeStudioScopeKey(s.currentWorkspaceRoot())
}
func parseUpdatedAtNano(ts string) int64 {
	t, _ := time.Parse(time.RFC3339Nano, ts)
	return pick(t.IsZero(), int64(0), t.UnixNano())
}
func (s *Service) remoteReportsRoot() (string, *ApiError) {
	ws := s.currentWorkspaceRoot()
	return pickStr(ws != "", filepath.Join(ws, "remote_reports"), ""), pick(ws != "", (*ApiError)(nil), Err("settings_incomplete"))
}
func (s *Service) SyncNodeReport(ctx context.Context, nodeID, remoteReportID string) (UnifiedReportSummary, *ApiError) {
	if s.nodes == nil || !validNodeID(nodeID) || !validRemoteCacheID(remoteReportID) {
		return UnifiedReportSummary{}, Err("invalid_request")
	}
	root, apiErr := s.remoteReportsRoot()
	var raw json.RawMessage
	if apiErr == nil {
		apiErr = s.nodes.call(ctx, nodeID, remote.MethodReportExport, map[string]any{"remote_report_id": remoteReportID, "report_id": remoteReportID}, &raw)
	}
	if apiErr != nil {
		return UnifiedReportSummary{}, apiErr
	}
	var env struct {
		RemoteReportImportMeta
		Report        json.RawMessage `json:"report"`
		SchemaVersion json.RawMessage `json:"schema_version"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return UnifiedReportSummary{}, Err("report_unreadable")
	}
	studioRaw := pick(len(env.Report) > 0, env.Report, pick(len(env.SchemaVersion) > 0, raw, json.RawMessage(nil)))
	report, err := inferyard.ParseStudioReport(studioRaw)
	if len(studioRaw) == 0 || err != nil {
		return UnifiedReportSummary{}, Err("report_unreadable")
	}
	s.nodes.mu.RLock()
	record := s.nodes.records[nodeID]
	s.nodes.mu.RUnlock()
	meta := env.RemoteReportImportMeta
	meta.NodeID, meta.NodeName, meta.Platform, meta.RemoteReportID, meta.ImportedAt = nodeID, record.DisplayName, record.Platform, remoteReportID, time.Now().UTC()
	for _, run := range report.Runs {
		if len(env.RemoteRunIDs) == 0 {
			meta.RemoteRunIDs = append(meta.RemoteRunIDs, run.Source.RunID)
		}
		if len(env.RemoteRunPaths) == 0 {
			meta.RemoteRunPaths = append(meta.RemoteRunPaths, run.Source.Path)
		}
	}
	runs, scopeKey, updatedAt, saved := studioReportListRuns(report.Runs), s.remoteReportsScopeKey(), now(), false
	metaRaw, _ := json.Marshal(meta)
	summaryRunsRaw, _ := json.Marshal(runs)
	if err := s.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
		saved = true
		return sdb.execWrite(ctx, `INSERT INTO remote_reports_cache (scope_key, node_id, remote_report_id, modified_at, meta_json, summary_runs_json, studio_json, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(scope_key, node_id, remote_report_id) DO UPDATE SET modified_at=excluded.modified_at, meta_json=excluded.meta_json, summary_runs_json=excluded.summary_runs_json, studio_json=excluded.studio_json, updated_at=excluded.updated_at;`, scopeKey, meta.NodeID, meta.RemoteReportID, meta.ImportedAt.UTC().Format(time.RFC3339Nano), string(metaRaw), cmp.Or(string(summaryRunsRaw), "[]"), studioRaw, updatedAt)
	}); err != nil || !saved {
		return UnifiedReportSummary{}, Err("internal_error")
	}
	s.caches.putReport(remoteDBCacheKeyPrefix+scopeKey+"/"+meta.NodeID+"/"+meta.RemoteReportID, int64(len(studioRaw)), parseUpdatedAtNano(updatedAt), report)
	summary := s.remoteSummaryFromRuns(meta, runs, filepath.Join(root, nodeID, remoteReportID, "studio.json"), meta.ImportedAt)
	s.Bus.Publish("remote_report.imported", map[string]any{"node_id": nodeID, "report": summary})
	return summary, nil
}
func (s *Service) remoteSummaryFromRuns(meta RemoteReportImportMeta, runSummaries []ReportListRun, studioPath string, modified time.Time) UnifiedReportSummary {
	online, nodeName := false, meta.NodeName
	if s.nodes != nil {
		s.nodes.mu.RLock()
		rt, rec := s.nodes.runtimes[meta.NodeID], s.nodes.records[meta.NodeID]
		s.nodes.mu.RUnlock()
		if nodeName = cmp.Or(rec.DisplayName, nodeName); rt != nil {
			rt.mu.RLock()
			online = rt.Online
			rt.mu.RUnlock()
		}
	}
	return UnifiedReportSummary{ReportSummary: ReportSummary{ReportId: meta.RemoteReportID, Path: filepath.Dir(studioPath), ModifiedAt: ptr(modified.UTC().Format(time.RFC3339Nano)), RunIds: slices.Clone(meta.RemoteRunIDs), RunPaths: make([]*string, len(runSummaries)), RunSummaries: runSummaries}, ReportRef: RemoteReportReference(meta.NodeID, meta.RemoteReportID), NodeID: meta.NodeID, NodeName: nodeName, IsRemote: true, RemoteReportID: meta.RemoteReportID, VerifiedFromRaw: meta.VerifiedFromRaw, Exclusivity: meta.Exclusivity, SourceOnline: online, CanResume: online && meta.ResumableRunPaths != nil && len(*meta.ResumableRunPaths) == 1 && validRemoteRunPaths(*meta.ResumableRunPaths), CanRerun: online && validRemoteRunPaths(*cmp.Or(meta.RerunnableRunPaths, &meta.RemoteRunPaths)), RemoteRunPaths: slices.Clone(meta.RemoteRunPaths)}
}
func (s *Service) RemoteReportMetadata(nodeID, remoteReportID string) (meta RemoteReportImportMeta, apiErr *ApiError) {
	if !validNodeID(nodeID) || !validRemoteCacheID(remoteReportID) {
		return meta, Err("invalid_request")
	}
	var raw []byte
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		if s, _, found, err := sdb.getRemoteReportMeta(ctx, s.remoteReportsScopeKey(), nodeID, remoteReportID); err != nil {
			apiErr = Err("internal_error")
		} else if found {
			raw = []byte(s)
		}
		return nil
	})
	if apiErr == nil && len(raw) == 0 {
		raw, _ = os.ReadFile(s.remoteDiskPath(nodeID, remoteReportID, "import_meta.json"))
	}
	if apiErr != nil || len(raw) == 0 {
		return meta, cmp.Or(apiErr, Err("not_found"))
	} else if json.Unmarshal(raw, &meta) != nil || meta.NodeID != nodeID || meta.RemoteReportID != remoteReportID {
		return RemoteReportImportMeta{}, Err("report_unreadable")
	}
	return meta, nil
}
func (s *Service) RemoteReportIndex(nodeID, remoteReportID string) (out *ReportIndex, apiErr *ApiError) {
	if !validNodeID(nodeID) || !validRemoteCacheID(remoteReportID) {
		return nil, Err("invalid_request")
	}
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		scopeKey := s.remoteReportsScopeKey()
		blob, updatedAt, found, qErr := queryRemoteReportField[[]byte](sdb, ctx, "studio_json", scopeKey, nodeID, remoteReportID)
		if qErr != nil {
			apiErr = Err("internal_error")
		} else if found {
			key, modNS := remoteDBCacheKeyPrefix+scopeKey+"/"+nodeID+"/"+remoteReportID, parseUpdatedAtNano(updatedAt)
			if cached, ok := s.caches.getReport(key, -1, modNS); ok {
				out = &cached
			} else if report, pErr := inferyard.ParseStudioReport(blob); pErr != nil {
				apiErr = reportUnreadable()
			} else {
				s.caches.putReport(key, int64(len(blob)), modNS, report)
				out = &report
			}
		}
		return nil
	})
	if apiErr == nil && out == nil {
		if p := s.remoteDiskPath(nodeID, remoteReportID, "studio.json"); p != "" && regularFileExists(p) {
			report, _, err := s.loadStudioReport(p)
			return pick(err == nil, &report, (*ReportIndex)(nil)), pick(err == nil, (*ApiError)(nil), reportUnreadable())
		}
		return nil, Err("not_found")
	}
	return out, apiErr
}
func (s *Service) remoteReportSummaries(nodeID string) ([]UnifiedReportSummary, *ApiError) {
	root, apiErr := s.remoteReportsRoot()
	if apiErr != nil || (nodeID != "" && !validNodeID(nodeID)) {
		return nil, cmp.Or(apiErr, Err("invalid_request"))
	}
	out, seen := []UnifiedReportSummary{}, map[string]bool{}
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		rows, _ := sdb.listRemoteReportSummaries(ctx, s.remoteReportsScopeKey(), nodeID)
		for _, row := range rows {
			var meta RemoteReportImportMeta
			var runSummaries []ReportListRun
			if json.Unmarshal([]byte(row.MetaJSON), &meta) == nil && meta.NodeID == row.NodeID && meta.RemoteReportID == row.RemoteReportID {
				_ = json.Unmarshal([]byte(row.SummaryRunsJSON), &runSummaries)
				mod, err := time.Parse(time.RFC3339Nano, row.ModifiedAt)
				seen[row.NodeID+"/"+row.RemoteReportID], out = true, append(out, s.remoteSummaryFromRuns(meta, runSummaries, filepath.Join(root, row.NodeID, row.RemoteReportID, "studio.json"), pick(err == nil, mod, meta.ImportedAt)))
			}
		}
		return nil
	})
	nodeDirs, _ := os.ReadDir(root)
	for _, nd := range nodeDirs {
		if !nd.IsDir() || !validNodeID(nd.Name()) || (nodeID != "" && nd.Name() != nodeID) {
			continue
		}
		repDirs, _ := os.ReadDir(filepath.Join(root, nd.Name()))
		for _, rd := range repDirs {
			dir, key := filepath.Join(root, nd.Name(), rd.Name()), nd.Name()+"/"+rd.Name()
			var meta RemoteReportImportMeta
			if rd.IsDir() && validRemoteCacheID(rd.Name()) && !seen[key] && readJSONFile(filepath.Join(dir, "import_meta.json"), &meta) && meta.NodeID == nd.Name() && meta.RemoteReportID == rd.Name() {
				studioPath := filepath.Join(dir, "studio.json")
				if report, info, lerr := s.loadStudioReport(studioPath); lerr == nil {
					seen[key], out = true, append(out, s.remoteSummaryFromRuns(meta, studioReportListRuns(report.Runs), studioPath, pick(meta.ImportedAt.IsZero(), info.ModTime(), meta.ImportedAt)))
				}
			}
		}
	}
	return out, nil
}
func (s *Service) AllReports() ([]UnifiedReportSummary, *ApiError) {
	remoteSummaries, remoteErr := []UnifiedReportSummary(nil), (*ApiError)(nil)
	var wg sync.WaitGroup
	wg.Go(func() { remoteSummaries, remoteErr = s.remoteReportSummaries("") })
	_, local, apiErr := s.Reports()
	wg.Wait()
	if apiErr != nil || (remoteErr != nil && remoteErr.Code != "settings_incomplete") {
		return nil, cmp.Or(apiErr, remoteErr)
	}
	out, localName := make([]UnifiedReportSummary, 0, len(local)+len(remoteSummaries)), s.localNodeName()
	for _, summary := range local {
		out = append(out, UnifiedReportSummary{ReportSummary: summary, ReportRef: summary.ReportId, NodeID: LocalNodeID, NodeName: localName, SourceOnline: true, CanResume: slices.ContainsFunc(summary.RunPaths, func(p *string) bool { return p != nil }), CanRerun: len(summary.RunIds) > 0})
	}
	out = append(out, remoteSummaries...)
	slices.SortStableFunc(out, func(a, b UnifiedReportSummary) int {
		return cmp.Or(strings.Compare(str(b.ModifiedAt), str(a.ModifiedAt)), strings.Compare(a.ReportRef, b.ReportRef))
	})
	return out, nil
}
func validRemoteRunPaths(paths []string) bool {
	return len(paths) > 0 && !slices.ContainsFunc(paths, func(p string) bool { return !validOpaqueRemotePath(p) })
}
func (s *Service) remoteReportAction(ctx context.Context, nodeID, remoteReportID, mode string) ([]RunTask, *ApiError) {
	meta, apiErr := s.RemoteReportMetadata(nodeID, remoteReportID)
	if apiErr == nil && s.nodes != nil {
		_, apiErr = s.nodes.peer(nodeID)
	}
	if apiErr != nil || s.nodes == nil {
		return nil, cmp.Or(apiErr, Err("invalid_request"))
	}
	req := map[string]any{"remote_report_id": remoteReportID, "remote_run_ids": meta.RemoteRunIDs}
	if mode == "resume" {
		if meta.ResumableRunPaths == nil || len(*meta.ResumableRunPaths) != 1 || !validRemoteRunPaths(*meta.ResumableRunPaths) {
			return nil, Conflict("not_resumable")
		}
		req["from_run"] = (*meta.ResumableRunPaths)[0]
	} else if paths := cmp.Or(meta.RerunnableRunPaths, &meta.RemoteRunPaths); !validRemoteRunPaths(*paths) {
		return nil, Err("invalid_request")
	} else {
		req["remote_run_paths"] = *paths
	}
	return s.startNodeBenchmark(ctx, nodeID, mode, req)
}
func (s *Service) ResumeRemoteReport(ctx context.Context, nodeID, repID string) ([]RunTask, *ApiError) {
	return s.remoteReportAction(ctx, nodeID, repID, "resume")
}
func (s *Service) RerunRemoteReport(ctx context.Context, nodeID, repID string) ([]RunTask, *ApiError) {
	return s.remoteReportAction(ctx, nodeID, repID, "rerun")
}
func metricsForReportRun(run ReportRun) ReportCompareMetrics {
	q, tp := run.Dashboard.Quality, run.Dashboard.Throughput
	m := ReportCompareMetrics{Passed: q.Numerator, Valid: q.Denominator, QualityComplete: ptr(q.Complete), LatencyP50Ms: run.Dashboard.Latency.P50, LatencyP95Ms: run.Dashboard.Latency.P95, PeakMemoryBytes: run.Dashboard.SampledPeakRSSBytes, Categories: clone(run.Dashboard.Categories)}
	if q.Complete && q.Numerator != nil && q.Denominator != nil && *q.Denominator > 0 {
		m.Rate = ptr(float64(*q.Numerator) / float64(*q.Denominator))
	}
	if tp != nil {
		m.DecodeTokensPerSecond, m.OutputTokensPerSecond = tp.DecodeTokensPerSecond, tp.OutputTokensPerSecond
	}
	return m
}
func pairOrdered[T any](left, right []T, key func(T) string) [][2]*T {
	byKey, used, out := map[string][]int{}, make([]bool, len(right)), make([][2]*T, 0, len(left)+len(right))
	for j, r := range right {
		k := key(r)
		byKey[k] = append(byKey[k], j)
	}
	for i := range left {
		k, other := key(left[i]), (*T)(nil)
		if q := byKey[k]; len(q) > 0 {
			other, used[q[0]], byKey[k] = &right[q[0]], true, q[1:]
		}
		out = append(out, [2]*T{&left[i], other})
	}
	for j := range right {
		if !used[j] {
			out = append(out, [2]*T{nil, &right[j]})
		}
	}
	return out
}
func (s *Service) CompareReports(leftRef, rightRef string) (*ReportComparison, *ApiError) {
	reps, quals := [2]*ReportIndex{}, [2]ReportCompareMetrics{}
	for i, ref := range [2]string{leftRef, rightRef} {
		err := Err("invalid_request")
		if nodeID, repID, ok := parseRemoteReportRef(ref); ok {
			reps[i], err = s.RemoteReportIndex(nodeID, repID)
		} else if !strings.HasPrefix(ref, remoteReportRefPrefix) {
			reps[i], err = s.ReportIndex(ref)
		}
		if err != nil {
			return nil, err
		}
		p, v, hp, hv := int64(0), int64(0), false, false
		for _, r := range reps[i].Runs {
			if r.Dashboard.Quality.Numerator != nil {
				p, hp = p+*r.Dashboard.Quality.Numerator, true
			}
			if r.Dashboard.Quality.Denominator != nil {
				v, hv = v+*r.Dashboard.Quality.Denominator, true
			}
		}
		quals[i] = ReportCompareMetrics{Passed: pick(hp, &p, (*int64)(nil)), Valid: pick(hv, &v, (*int64)(nil)), Rate: pick(hp && hv && v > 0, ptr(float64(p)/float64(max(v, 1))), (*float64)(nil))}
	}
	left, right := reps[0], reps[1]
	pairs := pairOrdered(left.Runs, right.Runs, func(r ReportRun) string {
		return NormalizeModelEvidenceKey(r.Model) + "\x00" + strings.ToLower(strings.TrimSpace(r.Facets.BundleLabel))
	})
	if len(left.Runs) == 1 && len(right.Runs) == 1 {
		pairs = [][2]*ReportRun{{&left.Runs[0], &right.Runs[0]}}
	}
	comp := &ReportComparison{LeftRef: leftRef, RightRef: rightRef, LeftQuality: quals[0], RightQuality: quals[1], Runs: []ReportCompareRun{}, Cases: []ReportCompareCase{}}
	for _, runs := range pairs {
		p, leftReqs, rightReqs := ReportCompareRun{}, []ReportRequest(nil), []ReportRequest(nil)
		if runs[0] != nil {
			m, b := metricsForReportRun(*runs[0]), NormalizeComputeBackend(runs[0].Profile.Engine.Backend)
			leftReqs, p.Left, p.LeftRunID, p.Model, p.LeftModel, p.LeftBackend, comp.LeftBackend, comp.LeftBackends = runs[0].Requests, &m, runs[0].Source.RunID, runs[0].Model, runs[0].Model, b, cmp.Or(comp.LeftBackend, b), appendUniqueStr(comp.LeftBackends, b)
		}
		if runs[1] != nil {
			m, b := metricsForReportRun(*runs[1]), NormalizeComputeBackend(runs[1].Profile.Engine.Backend)
			rightReqs, p.Right, p.RightRunID, p.Model, p.RightModel, p.RightBackend, comp.RightBackend, comp.RightBackends = runs[1].Requests, &m, runs[1].Source.RunID, cmp.Or(p.Model, runs[1].Model), runs[1].Model, b, cmp.Or(comp.RightBackend, b), appendUniqueStr(comp.RightBackends, b)
		}
		for _, metric := range []string{CompareSpeedDecode, CompareSpeedOutput} {
			if l, r := CompareSpeed(p.Left, metric), CompareSpeed(p.Right, metric); p.Left != nil && p.Right != nil && l != nil && r != nil {
				p.SpeedMetric, p.SpeedupRatio = metric, pick(*l > 0, ptr(*r/max(*l, 1e-300)), (*float64)(nil))
				break
			}
		}
		comp.Runs = append(comp.Runs, p)
		runID := cmp.Or(p.LeftRunID, p.RightRunID)
		for _, cp := range pairOrdered(leftReqs, rightReqs, func(r ReportRequest) string { return r.CaseID }) {
			comp.Cases = append(comp.Cases, ReportCompareCase{RunID: runID, CaseID: cmp.Or(cp[0], cp[1]).CaseID, LeftRunID: p.LeftRunID, RightRunID: p.RightRunID, Left: clone(cp[0]), Right: clone(cp[1])})
		}
	}
	return comp, nil
}
func CompareSpeed(m *ReportCompareMetrics, metric string) *float64 {
	if m == nil {
		return nil
	}
	return map[string]*float64{CompareSpeedDecode: m.DecodeTokensPerSecond, CompareSpeedOutput: m.OutputTokensPerSecond}[metric]
}
