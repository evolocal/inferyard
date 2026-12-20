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
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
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

const (
	remoteReportRefPrefix    = "remote://"
	remoteDBCacheKeyPrefix   = "remote-db://"
	CompareSpeedDecode       = "decode"
	CompareSpeedOutput       = "output"
	maxLiveCaseResponseBytes = 512 * 1024
)

type studioReportMeta struct {
	summaryRuns    []ReportListRun
	runIDs         []string
	runSourcePaths []string
	evidenceRuns   []inferyard.StudioRun
	caseQualities  []map[string]string
}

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

type ReportCompareMetrics struct {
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

type ReportCompareRun struct {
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

type ReportCompareCase struct {
	RunID      string         `json:"run_id,omitempty"`
	CaseID     string         `json:"case_id"`
	LeftRunID  string         `json:"left_run_id,omitempty"`
	RightRunID string         `json:"right_run_id,omitempty"`
	Left       *ReportRequest `json:"left"`
	Right      *ReportRequest `json:"right"`
}

type ReportComparison struct {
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

// --- JSON Map Helpers & Live Run Event Aggregator ---

type object map[string]any

func obj(v any) object { m, _ := v.(map[string]any); return m }

func text(v any) *string {
	if s, ok := v.(string); ok && s != "" {
		return &s
	}
	return nil
}

func number(v any) *float64 {
	switch n := v.(type) {
	case float64:
		return &n
	case float32:
		return ptr(float64(n))
	case int:
		return ptr(float64(n))
	case int64:
		return ptr(float64(n))
	case int32:
		return ptr(float64(n))
	case uint:
		return ptr(float64(n))
	case uint64:
		return ptr(float64(n))
	case uint32:
		return ptr(float64(n))
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return &f
		}
	}
	return nil
}

func integer(v any) *int64 {
	if i, ok := v.(int64); ok {
		return &i
	}
	if n, ok := v.(json.Number); ok {
		if x, err := n.Int64(); err == nil {
			return &x
		}
	}
	if f := number(v); f != nil {
		return ptr(int64(*f))
	}
	return nil
}

func document(raw []byte) object { var m object; _ = json.Unmarshal(raw, &m); return m }
func payload(raw []byte, name string) object {
	return obj(obj(obj(document(raw)["documents"])[name])["payload"])
}

type aggregate struct {
	Progress                    RunProgress
	caseIndex, requests         map[string]int
	casePrompts, caseRefAnswers map[string]string
	partials                    map[string]*strings.Builder
	stop, started, finished     *string
	cpuPrevious                 map[ResourceSource]object
	resourceGap                 time.Duration
}

type scannedRun struct {
	batchPath, id, path, trialID, relation, parentRunID string
	isContextSpeed, sealed, resumableByEvents           bool
	planTrialIDs                                        []string
	baseSummary                                         RunSummary
}

func newAggregate(raw []byte) *aggregate {
	prompts, refAnswers := map[string]string{}, map[string]string{}
	if cases, _ := payload(raw, "bundle")["cases"].([]any); len(cases) > 0 {
		for _, entry := range cases {
			m := obj(entry)
			id, _ := m["case_id"].(string)
			if id == "" {
				continue
			}
			if p, _ := m["prompt"].(string); p != "" {
				prompts[id] = p
			}
			if cat, _ := m["category"].(string); cat != "performance" && cat != "svg" {
				if ref, _ := m["reference_answer"].(string); ref != "" {
					refAnswers[id] = ref
				}
			}
		}
	}
	a := &aggregate{
		Progress: RunProgress{Cases: []CaseProgress{}}, caseIndex: map[string]int{}, requests: map[string]int{},
		casePrompts: prompts, caseRefAnswers: refAnswers, partials: map[string]*strings.Builder{},
		cpuPrevious: map[ResourceSource]object{}, resourceGap: 2 * time.Second,
	}
	if interval := number(obj(payload(raw, "config")["telemetry"])["interval_ms"]); interval != nil && *interval > 0 {
		a.resourceGap = time.Duration(*interval * 2 * float64(time.Millisecond))
	}
	if ids, ok := payload(raw, "selection")["case_ids"].([]any); ok {
		for _, id := range ids {
			cid, ok := id.(string)
			if !ok || cid == "" || func() bool { _, exists := a.caseIndex[cid]; return exists }() {
				continue
			}
			a.caseIndex[cid] = len(a.Progress.Cases)
			a.Progress.Cases = append(a.Progress.Cases, CaseProgress{CaseId: cid, State: "pending", Prompt: optStrPtr(prompts[cid]), ReferenceAnswer: optStrPtr(refAnswers[cid])})
		}
		a.Progress.Total = ptr(int64(len(a.Progress.Cases)))
	}
	return a
}

func (a *aggregate) applyEventMap(seq int64, phase, eventType string, m object, dirtyPartials *map[string]int) {
	utc := text(m["utc"])
	if a.started == nil && utc != nil {
		a.started = utc
	}
	if seq > 0 {
		a.Progress.LastSeq = seq
	}
	if phase != "" {
		a.Progress.Phase = ptr(phase)
	}
	d, req := obj(m["data"]), str(text(m["request_id"]))
	switch eventType {
	case "request_started":
		id := str(text(d["case_id"]))
		if id == "" {
			return
		}
		i, ok := a.caseIndex[id]
		if !ok {
			i = len(a.Progress.Cases)
			a.Progress.Cases = append(a.Progress.Cases, CaseProgress{CaseId: id})
			a.caseIndex[id] = i
		}
		a.requests[req] = i
		delete(a.partials, req)
		if *dirtyPartials != nil {
			delete(*dirtyPartials, req)
		}
		c := &a.Progress.Cases[i]
		c.State, c.StartedAt, c.PlanIndex = "running", utc, integer(d["plan_index"])
		c.Prompt, c.ReferenceAnswer = cmp.Or(c.Prompt, optStrPtr(a.casePrompts[id])), cmp.Or(c.ReferenceAnswer, optStrPtr(a.caseRefAnswers[id]))
		a.Progress.CurrentCaseId = &c.CaseId
	case "content":
		i, ok := a.requests[req]
		chunk, _ := d["text"].(string)
		if !ok || chunk == "" {
			return
		}
		buf := a.partials[req]
		if buf == nil {
			buf = &strings.Builder{}
			a.partials[req] = buf
		}
		if remain := maxLiveCaseResponseBytes - buf.Len(); remain > 0 {
			if len(chunk) > remain {
				cut := remain
				for cut > 0 && !utf8.RuneStart(chunk[cut]) {
					cut--
				}
				chunk = chunk[:cut]
			}
			buf.WriteString(chunk)
		}
		if buf.Len() > 0 {
			if *dirtyPartials == nil {
				*dirtyPartials = map[string]int{}
			}
			(*dirtyPartials)[req] = i
		}
	case "request_finished":
		i, ok := a.requests[req]
		if !ok {
			return
		}
		c := &a.Progress.Cases[i]
		c.State, c.FinishedAt, c.ErrorCategory = str(text(d["execution_state"])), utc, text(d["error_category"])
		if content, ok := d["content"].(string); ok && content != "" {
			c.Response = ptr(truncateUTF8Bytes(content, maxLiveCaseResponseBytes))
		} else if buf := a.partials[req]; buf != nil && buf.Len() > 0 {
			c.Response = ptr(buf.String())
		} else {
			c.Response = nil
		}
		delete(a.partials, req)
		if *dirtyPartials != nil {
			delete(*dirtyPartials, req)
		}
		if start, end := number(d["t_send_ns"]), number(d["t_terminal_ns"]); start != nil && end != nil && *end >= *start {
			c.DurationMs = ptr((*end - *start) / 1e6)
		}
		a.Progress.CurrentCaseId = nil
	case "score":
		if i, ok := a.requests[req]; ok {
			a.Progress.Cases[i].Category, a.Progress.Cases[i].QualityState = text(d["category"]), text(d["quality_state"])
		}
	case "run_stopped":
		a.stop, a.finished = text(d["reason"]), utc
	}
}

func (a *aggregate) finalizeEventBatch(dirtyPartials map[string]int) {
	for req, idx := range dirtyPartials {
		if buf := a.partials[req]; buf != nil && buf.Len() > 0 {
			a.Progress.Cases[idx].Response = ptr(buf.String())
		}
	}
	a.Progress.Done = 0
	for _, c := range a.Progress.Cases {
		if c.State == "completed" || c.State == "failed" || c.State == "cancelled" || c.State == "invalid" {
			a.Progress.Done++
		}
	}
	if a.Progress.Total != nil && *a.Progress.Total < a.Progress.Done {
		a.Progress.Total = ptr(a.Progress.Done)
	}
}

func (a *aggregate) eventMap(seq int64, phase, eventType string, m object) {
	var dirty map[string]int
	a.applyEventMap(seq, phase, eventType, m, &dirty)
	a.finalizeEventBatch(dirty)
}

func (a *aggregate) events(records []evidence.Record) {
	var dirty map[string]int
	for _, r := range records {
		a.applyEventMap(r.Seq, r.Phase, r.EventType, document(r.Raw), &dirty)
	}
	a.finalizeEventBatch(dirty)
}

// --- Run History Scanning ---

func scanRunFromDisk(dir, batch string) (scannedRun, bool) {
	r, err := evidence.ReadRun(dir, batch)
	if err != nil {
		return scannedRun{}, false
	}
	if evidence.IsContextSpeedRun(r.Inputs) {
		return scannedRun{batchPath: batch, isContextSpeed: true, id: r.ID, path: dir}, true
	}
	docs := obj(document(r.Inputs)["documents"])
	runDoc, configDoc, bundleDoc, planDoc := obj(obj(docs["run"])["payload"]), obj(obj(docs["config"])["payload"]), obj(obj(docs["bundle"])["payload"]), obj(obj(docs["plan"])["payload"])
	modelDoc, engineDoc := obj(configDoc["model"]), obj(configDoc["engine"])
	a := newAggregate(r.Inputs)
	rows, _, tailErr := evidence.TailLog(r.Path, "events.jsonl", evidence.Cursor{})
	if tailErr != nil && !os.IsNotExist(tailErr) {
		return scannedRun{}, false
	}
	a.events(rows)
	resumable := a.Progress.Total != nil && a.Progress.Done < *a.Progress.Total
	if !resumable {
		var durStart, durDone bool
		for _, rec := range rows {
			if rec.EventType == "duration_started" {
				durStart = true
			} else if rec.EventType == "duration_closed" {
				durDone = str(text(obj(document(rec.Raw)["data"])["reason"])) == "duration_elapsed"
			}
		}
		resumable = durStart && !durDone
	}
	var planTrials []string
	if rawTrials, ok := planDoc["trials"].([]any); ok {
		for _, tr := range rawTrials {
			planTrials = append(planTrials, str(text(obj(tr)["trial_id"])))
		}
	}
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
		v.Completeness = ptr(pickStr(runComplete(a.Progress, r, runDoc, a.stop), "complete", "incomplete"))
	}
	if score, ok := runScore(a.Progress.Cases, caseCategories(r.Inputs), str(v.Completeness) == "complete"); ok {
		v.Score = &score
	}
	return scannedRun{
		batchPath: batch, id: r.ID, path: r.Path, sealed: v.Sealed,
		trialID: str(text(runDoc["trial_id"])), relation: str(text(runDoc["relation"])), parentRunID: str(text(runDoc["parent_run_id"])),
		planTrialIDs: planTrials, baseSummary: v, resumableByEvents: resumable,
	}, true
}

func runScanFromStoreRow(row store.RunRecord, dir, batch string) scannedRun {
	if row.IsContextSpeed {
		return scannedRun{batchPath: batch, isContextSpeed: true, id: row.RunID, path: dir}
	}
	planMeta := analysis.ParseCompactPlanMeta(row.PlanTrialsJSON)
	planTrials := make([]string, 0, len(planMeta.Trials))
	for _, t := range planMeta.Trials {
		if t.TrialID != "" {
			planTrials = append(planTrials, t.TrialID)
		}
	}
	v := RunSummary{
		RunId: row.RunID, Path: dir, Status: "partial", Sealed: row.Sealed,
		Completeness: optStrPtr(row.Completeness), StopReason: optStrPtr(row.StopReason),
		StartedAt: optStrPtr(row.StartedAt), FinishedAt: optStrPtr(row.FinishedAt),
		Relation: optStrPtr(row.Relation), ParentRunId: optStrPtr(row.ParentRunID),
		ModelName: optStrPtr(row.ModelName), ModelPath: optStrPtr(row.ModelPath),
		Engine: optStrPtr(row.EngineName), EngineFamily: optStrPtr(row.EngineFamily),
		Backend: optStrPtr(row.Backend), ServedModel: optStrPtr(row.ServedModel),
		Bundle: optStrPtr(row.BundleID), BatchId: optStrPtr(cmp.Or(func() string {
			if batch != "" {
				return filepath.Base(batch)
			}
			return ""
		}(), row.BatchID)),
	}
	if row.ValidCases > 0 {
		sc := RunScore{Valid: row.ValidCases, Passed: row.PassedCases, Rate: cloneValPtr(row.PassRate)}
		if sc.Rate == nil && row.Completeness == "complete" {
			sc.Rate = ptr(float64(sc.Passed) / float64(sc.Valid))
		}
		v.Score = &sc
	}
	return scannedRun{
		batchPath: batch, id: row.RunID, path: dir, sealed: row.Sealed,
		trialID: row.TrialID, relation: row.Relation, parentRunID: row.ParentRunID,
		planTrialIDs: planTrials, baseSummary: v, resumableByEvents: row.ResumableByEvents,
	}
}

func (s *Service) scan(u UserSettings) (RunHistoryResponse, *ApiError) {
	results := s.resultsRoot(u)
	h := RunHistoryResponse{ResultsRoot: results, ScannedAt: now(), Batches: []BatchSummary{}, StandaloneRuns: []RunSummary{}}
	if results == nil {
		return h, nil
	}
	if _, e := os.Stat(*results); e != nil {
		if os.IsNotExist(e) {
			return h, nil
		}
		return h, Err("internal_error")
	}
	scanRoot, err := canonical(*results)
	if err != nil {
		return h, Err("internal_error")
	}
	host := s.hostStatePath
	if host == "" {
		if host, err = evidence.HostStatePath(); err != nil {
			return h, Err("internal_error")
		}
	}
	dirtyRunID, err := evidence.ReadDirtyRunID(host)
	if err != nil {
		return h, Err("internal_error")
	}
	type discoveredRun struct{ dir, batch string }
	type discoveredBatch struct {
		path       string
		start, end int
	}
	var discoveredRuns []discoveredRun
	var discoveredBatches []discoveredBatch
	skipped := 0
	var walkErr error
	var walk func(string, string)
	walk = func(dir, batch string) {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			skipped++
			if err != nil && !os.IsNotExist(err) && walkErr == nil {
				walkErr = err
			}
			return
		}
		if _, err := os.Lstat(filepath.Join(dir, "inputs.json")); !os.IsNotExist(err) {
			discoveredRuns = append(discoveredRuns, discoveredRun{dir, batch})
			return
		}
		if _, err := os.Lstat(filepath.Join(dir, "batch.json")); !os.IsNotExist(err) {
			if _, bErr := evidence.ReadRegularJSONObject(filepath.Join(dir, "batch.json")); bErr != nil {
				skipped++
				return
			}
			start := len(discoveredRuns)
			walk(filepath.Join(dir, "runs"), dir)
			discoveredBatches = append(discoveredBatches, discoveredBatch{dir, start, len(discoveredRuns)})
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			skipped++
			if !os.IsNotExist(err) && walkErr == nil {
				walkErr = err
			}
			return
		}
		children := 0
		for _, entry := range entries {
			if entry.IsDir() {
				children++
				walk(filepath.Join(dir, entry.Name()), batch)
			} else if entry.Type()&os.ModeSymlink != 0 {
				skipped++
			}
		}
		if children == 0 {
			skipped++
		}
	}
	walk(scanRoot, "")
	if walkErr != nil {
		return h, Err("internal_error")
	}

	type scanSlot struct {
		entry scannedRun
		ok    bool
	}
	slots := make([]scanSlot, len(discoveredRuns))
	runParallelBounded(len(discoveredRuns), 6, func(i int) {
		slots[i].entry, slots[i].ok = scanRunFromDisk(discoveredRuns[i].dir, discoveredRuns[i].batch)
	})
	allRuns := make([]scannedRun, 0, len(slots))
	seenDisk := make(map[string]bool, len(slots))
	for i, sl := range slots {
		seenDisk[cleanOrCanonical(discoveredRuns[i].dir)] = true
		if sl.ok {
			allRuns = append(allRuns, sl.entry)
		} else {
			skipped++
		}
	}
	_ = s.withWorkspaceDBRead(func(ctx context.Context, wdb *store.WorkspaceDB) error {
		rows, qErr := wdb.ListRuns(ctx, store.RunListOptions{Budget: store.Budget{MaxRows: 10000, MaxBytes: 64 << 20}})
		if qErr == nil {
			for _, row := range rows {
				if row.SourceMTimeNS == 0 && strings.HasPrefix(row.RunPath, "db://") && !row.IsContextSpeed && !seenDisk[row.RunPath] {
					allRuns = append(allRuns, runScanFromStoreRow(row, row.RunPath, ""))
				}
			}
		}
		return nil
	})
	if skipped > 0 {
		log.Printf("history scan: skipped %d entries", skipped)
	}

	summaries := make(map[string]RunSummary, len(allRuns))
	for _, entry := range allRuns {
		if entry.isContextSpeed {
			continue
		}
		v := entry.baseSummary
		v.Status = evidence.RunStatus(v.Sealed, str(v.Completeness), str(v.StopReason), dirtyRunID != "" && entry.id == dirtyRunID)
		summaries[entry.path] = v
		if entry.batchPath == "" {
			h.StandaloneRuns = append(h.StandaloneRuns, v)
		}
	}
	for _, b := range discoveredBatches {
		if evidence.IsContextSpeedBatch(b.path) {
			continue
		}
		bs := BatchSummary{BatchId: filepath.Base(b.path), Path: b.path, Runs: []RunSummary{}}
		var validRuns []scannedRun
		okInBatch := 0
		for _, sl := range slots[b.start:b.end] {
			if !sl.ok {
				continue
			}
			okInBatch++
			if summary, ok := summaries[sl.entry.path]; ok {
				bs.Runs, validRuns = append(bs.Runs, summary), append(validRuns, sl.entry)
			}
		}
		if len(bs.Runs) == 0 && okInBatch > 0 {
			continue
		}
		markResumableCached(bs.Runs, validRuns)
		sort.SliceStable(bs.Runs, func(i, j int) bool { return compareRFC3339(str(bs.Runs[i].StartedAt), str(bs.Runs[j].StartedAt)) > 0 })
		h.Batches = append(h.Batches, bs)
	}
	sort.SliceStable(h.StandaloneRuns, func(i, j int) bool {
		return compareRFC3339(str(h.StandaloneRuns[i].StartedAt), str(h.StandaloneRuns[j].StartedAt)) > 0
	})
	sort.SliceStable(h.Batches, func(i, j int) bool {
		a, b := "", ""
		if len(h.Batches[i].Runs) > 0 {
			a = str(h.Batches[i].Runs[0].StartedAt)
		}
		if len(h.Batches[j].Runs) > 0 {
			b = str(h.Batches[j].Runs[0].StartedAt)
		}
		return compareRFC3339(a, b) > 0
	})
	return h, nil
}

func compareRFC3339(a, b string) int {
	parse := func(raw string) (time.Time, bool) {
		raw = strings.TrimSpace(raw)
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return t, true
		}
		t, err := time.Parse(time.RFC3339, raw)
		return t, err == nil
	}
	if ta, okA := parse(a); okA {
		if tb, okB := parse(b); okB {
			return ta.Compare(tb)
		}
	}
	return strings.Compare(a, b)
}

func markResumableCached(summaries []RunSummary, runs []scannedRun) {
	if len(runs) == 0 {
		return
	}
	for _, id := range runs[0].planTrialIDs {
		var group []int
		latest, anomalous := -1, false
		for i, r := range runs {
			if r.trialID == id {
				group = append(group, i)
				if r.relation != "resume" {
					if latest != -1 {
						anomalous = true
						break
					}
					latest = i
				}
			}
		}
		if anomalous || latest < 0 {
			continue
		}
		visited := map[int]bool{}
		for {
			if visited[latest] {
				anomalous = true
				break
			}
			visited[latest] = true
			child := -1
			for _, i := range group {
				if runs[i].parentRunID == runs[latest].id {
					if child != -1 {
						anomalous = true
						break
					}
					child = i
				}
			}
			if anomalous || child < 0 {
				break
			}
			latest = child
		}
		if !anomalous && len(visited) == len(group) && runs[latest].resumableByEvents {
			summaries[latest].Resumable = true
			return
		}
	}
}

func (s *Service) rebuild(u UserSettings) {
	h, e := s.scan(u)
	s.mu.Lock()
	if str(s.resultsRoot(s.settings)) == str(s.resultsRoot(u)) {
		if e == nil {
			s.history = h
		}
		s.rebuilding = false
	}
	s.mu.Unlock()
}

func (s *Service) History() (RunHistoryResponse, *ApiError) {
	s.mu.Lock()
	if s.rebuilding {
		h := clone(s.history)
		s.mu.Unlock()
		return h, nil
	}
	u := clone(s.settings)
	s.mu.Unlock()
	h, e := s.scan(u)
	if e == nil {
		s.mu.Lock()
		if str(s.resultsRoot(s.settings)) == str(s.resultsRoot(u)) {
			s.history = h
		}
		s.mu.Unlock()
	}
	return h, e
}

// --- Local Reports ---

func RemoteReportReference(nodeID, remoteReportID string) string {
	return remoteReportRefPrefix + nodeID + "/" + remoteReportID
}

func reportCacheKey(p string) string { return cleanOrCanonical(p) }

func ReportListRunFromStudioRun(run ReportRun) ReportListRun {
	var outputTPS, decodeTPS *float64
	if tp := run.Dashboard.Throughput; tp != nil {
		outputTPS, decodeTPS = cloneValPtr(tp.OutputTokensPerSecond), cloneValPtr(tp.DecodeTokensPerSecond)
	}
	return ReportListRun{
		RunID: run.Source.RunID, Model: run.Model, Engine: ReportEngineDisplay(run.Profile.Engine),
		BundleLabel: run.Facets.BundleLabel, Backend: run.Profile.Engine.Backend,
		ContextSize: cloneValPtr(run.ContextSize), Title: cloneValPtr(run.Profile.Title),
		Quality: clone(run.Dashboard.Quality), Categories: clone(run.Dashboard.Categories),
		DecodeTPS: decodeTPS, OutputTPS: outputTPS,
		LatencyP50MS: cloneValPtr(run.Dashboard.Latency.P50), PeakRSSBytes: cloneValPtr(run.Dashboard.SampledPeakRSSBytes),
	}
}

func buildStudioReportMeta(report inferyard.StudioReport) studioReportMeta {
	n := len(report.Runs)
	meta := studioReportMeta{
		summaryRuns: make([]ReportListRun, n), runIDs: make([]string, n),
		runSourcePaths: make([]string, n), evidenceRuns: make([]inferyard.StudioRun, n),
		caseQualities: make([]map[string]string, n),
	}
	for i, run := range report.Runs {
		meta.summaryRuns[i], meta.runIDs[i], meta.runSourcePaths[i] = ReportListRunFromStudioRun(run), run.Source.RunID, run.Source.Path
		light := run
		light.Requests, light.SVGOutputs = nil, nil
		meta.evidenceRuns[i] = light
		if len(run.Requests) > 0 {
			q := make(map[string]string, len(run.Requests))
			for _, req := range run.Requests {
				if cid := strings.TrimSpace(req.CaseID); cid != "" && strings.TrimSpace(str(req.Quality)) != "" {
					q[cid] = strings.TrimSpace(*req.Quality)
				}
			}
			if len(q) > 0 {
				meta.caseQualities[i] = q
			}
		}
	}
	return meta
}

func buildReportSummaryFromMeta(reportDir, reportID, modifiedAt string, meta studioReportMeta) ReportSummary {
	r := ReportSummary{
		ReportId: reportID, Path: reportDir, ModifiedAt: ptr(modifiedAt),
		RunIds: []string{}, RunPaths: make([]*string, len(meta.runSourcePaths)), RunSummaries: meta.summaryRuns,
	}
	if len(meta.runIDs) > 0 {
		r.RunIds = meta.runIDs
	}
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

func (s *Service) enrichStudioReportFromInputs(report *inferyard.StudioReport, reportDir string) {
	if report == nil {
		return
	}
	for i := range report.Runs {
		run := &report.Runs[i]
		needFamily := strings.TrimSpace(str(run.Profile.Engine.Family)) == ""
		if !needFamily && run.ContextSize != nil {
			continue
		}
		inputs := s.readRunInputsConfigCached(run.Source.Path, reportDir)
		if needFamily && inputs.engineFamily != "" {
			run.Profile.Engine.Family = ptr(inputs.engineFamily)
		}
		if run.ContextSize == nil && inputs.contextSize > 0 {
			run.ContextSize = ptr(inputs.contextSize)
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
	var out cachedRunInputs
	var ok bool
	_ = s.withWorkspaceDBRead(func(ctx context.Context, wdb *store.WorkspaceDB) error {
		row, found, err := wdb.GetRunByPath(ctx, cleanOrCanonical(p))
		if err == nil && found && (row.EngineFamily != "" || row.ContextSize != 0 || row.ModelPath != "" || row.ModelName != "") {
			out, ok = cachedRunInputs{
				engineFamily: strings.TrimSpace(row.EngineFamily), reasoningMode: strings.TrimSpace(row.ReasoningMode),
				contextSize: row.ContextSize, modelPath: cmp.Or(strings.TrimSpace(row.ModelPath), strings.TrimSpace(row.ModelName)),
			}, true
		}
		return nil
	})
	if ok {
		return out
	}
	return readRunInputsConfig(filepath.Clean(filepath.Join(p, "inputs.json")))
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
	s.caches.putReport(cleanPath, st.Size(), st.ModTime().UnixNano(), report)
	return report, st, nil
}

func (s *Service) loadStudioReportMeta(studioJSONPath string, knownInfo os.FileInfo, pathIsCanonical, _ bool) (studioReportMeta, os.FileInfo, error) {
	report, st, err := s.loadStudioReport(pickStr(pathIsCanonical, studioJSONPath, reportCacheKey(studioJSONPath)))
	if err != nil {
		return studioReportMeta{}, cmp.Or(st, knownInfo), err
	}
	return buildStudioReportMeta(report), st, nil
}

func (s *Service) reportMeta(reference string) (studioReportMeta, *ApiError) {
	path, e := s.resolveReportStudioJSON(reference)
	if e != nil {
		return studioReportMeta{}, e
	}
	meta, _, err := s.loadStudioReportMeta(path, nil, false, true)
	if err != nil {
		return studioReportMeta{}, reportUnreadable()
	}
	return meta, nil
}

func (s *Service) CachedReportIndex(reference string) (*ReportIndex, bool) {
	checkFile := func(studioPath string) (*ReportIndex, bool) {
		cleanPath := reportCacheKey(studioPath)
		if st, err := os.Stat(cleanPath); err == nil && st.Mode().IsRegular() {
			if rep, ok := s.caches.getReport(cleanPath, st.Size(), st.ModTime().UnixNano()); ok {
				return &rep, true
			}
		}
		return nil, false
	}
	if strings.HasPrefix(reference, remoteReportRefPrefix) {
		parts := strings.Split(strings.TrimPrefix(reference, remoteReportRefPrefix), "/")
		if len(parts) == 2 && validNodeID(parts[0]) && validRemoteCacheID(parts[1]) {
			var cached *ReportIndex
			_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
				scopeKey := s.remoteReportsScopeKey()
				if _, updatedAt, found, err := sdb.getRemoteReportMeta(ctx, scopeKey, parts[0], parts[1]); err == nil && found {
					if rep, ok := s.caches.getReport(remoteDBReportCacheKey(scopeKey, parts[0], parts[1]), -1, parseUpdatedAtNano(updatedAt)); ok {
						cached = &rep
					}
				}
				return nil
			})
			if cached != nil {
				return cached, true
			}
			if root, err := s.remoteReportsRoot(); err == nil {
				return checkFile(filepath.Join(root, parts[0], parts[1], "studio.json"))
			}
		}
		return nil, false
	}
	if path, e := s.resolveReportStudioJSON(reference); e == nil {
		return checkFile(path)
	}
	return nil, false
}

func (s *Service) reportSummary(path string) (ReportSummary, error) {
	studioPath := filepath.Join(path, "studio.json")
	file, e := os.Stat(studioPath)
	if e != nil {
		s.evictStudioReportCache(filepath.Clean(studioPath))
		return ReportSummary{ReportId: filepath.Base(path), Path: path, RunIds: []string{}, RunPaths: []*string{}, Unreadable: true}, e
	}
	modStr := file.ModTime().UTC().Format(time.RFC3339Nano)
	meta, _, e := s.loadStudioReportMeta(studioPath, file, false, true)
	if e != nil {
		return ReportSummary{ReportId: filepath.Base(path), Path: path, ModifiedAt: ptr(modStr), RunIds: []string{}, RunPaths: []*string{}, Unreadable: true}, e
	}
	return buildReportSummaryFromMeta(path, filepath.Base(path), modStr, meta), nil
}

func (s *Service) readPureDBReport(reportID string) (*ReportIndex, bool) {
	if reportID == "" || strings.ContainsAny(reportID, `/\`) || reportID == "." || reportID == ".." {
		return nil, false
	}
	var out *ReportIndex
	_ = s.withWorkspaceDBRead(func(ctx context.Context, wdb *store.WorkspaceDB) error {
		rec, found, err := wdb.GetReport(ctx, reportID)
		if err == nil && found && len(rec.PayloadJSON) > 0 && (rec.SourceMTimeNS == 0 || rec.ReportPath == "" || strings.HasPrefix(rec.ReportPath, "db://")) {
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
	out := []ReportSummary{}
	if root == nil {
		return nil, out, nil
	}
	entries, e := os.ReadDir(*root)
	seenDisk := map[string]bool{}
	if e != nil && !os.IsNotExist(e) {
		return root, nil, Err("internal_error")
	}
	var dirs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(*root, entry.Name())
		if _, serr := os.Lstat(filepath.Join(dir, "studio.json")); serr == nil {
			seenDisk[entry.Name()] = true
			dirs = append(dirs, dir)
		}
	}
	out = make([]ReportSummary, len(dirs))
	runParallelBounded(len(dirs), 6, func(i int) { out[i], _ = s.reportSummary(dirs[i]) })
	_ = s.withWorkspaceDBRead(func(ctx context.Context, wdb *store.WorkspaceDB) error {
		rows, qErr := wdb.ListReportSummaries(ctx, store.Budget{MaxRows: 10000, MaxBytes: 64 << 20})
		if qErr == nil {
			for _, row := range rows {
				if row.SourceMTimeNS == 0 && !seenDisk[row.ReportID] {
					if rep, ok := s.readPureDBReport(row.ReportID); ok {
						out = append(out, buildReportSummaryFromMeta(row.ReportPath, row.ReportID, row.ModifiedAt, buildStudioReportMeta(*rep)))
					}
				}
			}
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return str(out[i].ModifiedAt) > str(out[j].ModifiedAt) })
	return root, out, nil
}

func (s *Service) CreateReport(req CreateReportRequest) (ReportSummary, *ApiError) {
	summary, _, err := s.createReportDetailed(s.ctx, req, "")
	return summary, err
}

func (s *Service) CreateManualReport(req CreateReportRequest) (ReportSummary, *ApiError) {
	summary, _, err := s.createReportDetailed(s.ctx, req, ReportEventSourceManual)
	return summary, err
}

func (s *Service) createReportDetailed(ctx context.Context, req CreateReportRequest, source string) (ReportSummary, reporting.StudioReportResult, *ApiError) {
	u := s.userSettings()
	if len(req.RunPaths) < 1 || len(req.RunPaths) > 100 {
		return ReportSummary{}, reporting.StudioReportResult{}, Err("invalid_request")
	}
	results := s.resultsRoot(u)
	if results == nil {
		return ReportSummary{}, reporting.StudioReportResult{}, Conflict("settings_incomplete")
	}
	paths, seen := make([]string, 0, len(req.RunPaths)), map[string]bool{}
	for _, rawPath := range req.RunPaths {
		p, e := Resolve(*results, rawPath)
		if !filepath.IsAbs(rawPath) || e != nil || seen[p] {
			return ReportSummary{}, reporting.StudioReportResult{}, Err("invalid_request")
		}
		if raw, rerr := os.ReadFile(filepath.Join(p, "inputs.json")); rerr == nil && evidence.IsContextSpeedRun(raw) {
			return ReportSummary{}, reporting.StudioReportResult{}, Err("context_speed_report_forbidden")
		}
		seen[p], paths = true, append(paths, p)
	}
	h, scanErr := s.scan(u)
	if scanErr != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, scanErr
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
		return ReportSummary{}, reporting.StudioReportResult{}, Err("not_found")
	}
	if ctx.Err() != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, Err("cancelled")
	}
	select {
	case s.reportSem <- struct{}{}:
		defer func() { <-s.reportSem }()
	case <-ctx.Done():
		return ReportSummary{}, reporting.StudioReportResult{}, Err("cancelled")
	}
	root := *s.reportsRoot(u)
	if os.MkdirAll(root, 0o700) != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, Err("internal_error")
	}
	base := "report-" + time.Now().UTC().Format("20060102T150405Z")
	path := filepath.Join(root, base)
	for n := 2; ; n++ {
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			break
		} else if err != nil {
			return ReportSummary{}, reporting.StudioReportResult{}, Err("internal_error")
		}
		path = filepath.Join(root, fmt.Sprintf("%s-%d", base, n))
	}
	if ctx.Err() != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, Err("cancelled")
	}
	repRes, _, err := reporting.WriteStudioReportWithStoreContext(ctx, s.workspaceDBForWrite(), paths, path)
	if err != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, Err(pickStr(isContextCancelled(ctx, err), "cancelled", "cli_error"))
	}
	r, err := s.reportSummary(path)
	if err != nil {
		return ReportSummary{}, reporting.StudioReportResult{}, Err("internal_error")
	}
	s.recordReportExclusivity(r.ReportId, r.RunIds)
	evPayload := map[string]any{"report": r}
	if source != "" {
		evPayload["source"] = source
	}
	s.Bus.Publish("report.created", evPayload)
	return r, repRes, nil
}

func classifyWizardReportError(err error) (int, []string) {
	var uf *evidence.UnsupportedFormatError
	var auf *analysis.UnsupportedFormatError
	var ce *bundles.ContractError
	var ee *evidence.EvidenceError
	var aee *analysis.EvidenceError
	switch {
	case errors.As(err, &uf) || errors.As(err, &auf):
		return 2, []string{"unsupported_format"}
	case errors.As(err, &ce):
		return 2, []string{"invalid_input"}
	case errors.As(err, &ee) && strings.TrimSpace(ee.Code) != "":
		return 4, []string{strings.TrimSpace(ee.Code)}
	case errors.As(err, &aee) && strings.TrimSpace(aee.Code) != "":
		return 4, []string{strings.TrimSpace(aee.Code)}
	}
	return 4, []string{"io_error"}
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
	if !regularFileExists(path) {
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
		rel, err := filepath.Rel(resolvedRoot, resolved)
		if err != nil {
			return "", Err("invalid_request")
		}
		reference = filepath.ToSlash(rel)
	}
	path, e := s.ReportFile(reference + "/studio.json")
	if e != nil && e.Code == "not_found" {
		for _, name := range []string{"index.json", "report.html"} {
			if _, le := s.ReportFile(reference + "/" + name); le == nil {
				return "", &ApiError{Code: "unsupported_report_format", Message: l10n.TR("core.report.err.unsupported_format")}
			}
		}
	}
	return path, e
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

func reportUnreadable() *ApiError {
	return &ApiError{Code: "report_unreadable", Message: l10n.TR("core.report.err.unreadable")}
}

// --- Remote Reports (studio.db single source of truth) ---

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

func (s *Service) remoteReportsRoot() (string, *ApiError) {
	ws := s.currentWorkspaceRoot()
	if ws == "" {
		return "", Err("settings_incomplete")
	}
	return filepath.Join(ws, "remote_reports"), nil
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
	var envelope remoteReportExport
	if json.Unmarshal(raw, &envelope) != nil {
		return UnifiedReportSummary{}, Err("report_unreadable")
	}
	studioRaw := envelope.Report
	if len(studioRaw) == 0 {
		var doc map[string]json.RawMessage
		if json.Unmarshal(raw, &doc) == nil && doc["schema_version"] != nil {
			studioRaw = raw
		}
	}
	report, err := inferyard.ParseStudioReport(studioRaw)
	if len(studioRaw) == 0 || err != nil {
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
	for _, run := range report.Runs {
		if len(envelope.RemoteRunIDs) == 0 {
			meta.RemoteRunIDs = append(meta.RemoteRunIDs, run.Source.RunID)
		}
		if len(envelope.RemoteRunPaths) == 0 {
			meta.RemoteRunPaths = append(meta.RemoteRunPaths, run.Source.Path)
		}
	}
	runs := make([]ReportListRun, len(report.Runs))
	for i, run := range report.Runs {
		runs[i] = ReportListRunFromStudioRun(run)
	}
	metaRaw, _ := json.Marshal(meta)
	summaryRunsRaw, _ := json.Marshal(runs)
	scopeKey, updatedAt, saved := s.remoteReportsScopeKey(), now(), false
	if err := s.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
		saved = true
		return sdb.execWrite(ctx, `INSERT INTO remote_reports_cache (scope_key, node_id, remote_report_id, modified_at, meta_json, summary_runs_json, studio_json, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(scope_key, node_id, remote_report_id) DO UPDATE SET
			modified_at=excluded.modified_at, meta_json=excluded.meta_json, summary_runs_json=excluded.summary_runs_json, studio_json=excluded.studio_json, updated_at=excluded.updated_at;`,
			scopeKey, meta.NodeID, meta.RemoteReportID, meta.ImportedAt.UTC().Format(time.RFC3339Nano), string(metaRaw), cmp.Or(string(summaryRunsRaw), "[]"), studioRaw, updatedAt)
	}); err != nil || !saved {
		return UnifiedReportSummary{}, Err("internal_error")
	}
	s.caches.putReport(remoteDBReportCacheKey(scopeKey, meta.NodeID, meta.RemoteReportID), int64(len(studioRaw)), parseUpdatedAtNano(updatedAt), report)
	summary := s.remoteSummaryFromRuns(meta, runs, filepath.Join(root, nodeID, remoteReportID, "studio.json"), meta.ImportedAt)
	s.Bus.Publish("remote_report.imported", map[string]any{"node_id": nodeID, "report": summary})
	return summary, nil
}

func (s *Service) remoteSummaryFromRuns(meta RemoteReportImportMeta, runSummaries []ReportListRun, studioPath string, modified time.Time) UnifiedReportSummary {
	summary := ReportSummary{
		ReportId: meta.RemoteReportID, Path: filepath.Dir(studioPath),
		ModifiedAt: ptr(modified.UTC().Format(time.RFC3339Nano)),
		RunIds:     slices.Clone(meta.RemoteRunIDs), RunPaths: make([]*string, len(runSummaries)), RunSummaries: runSummaries,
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
	rerunPaths := meta.RemoteRunPaths
	if meta.RerunnableRunPaths != nil {
		rerunPaths = *meta.RerunnableRunPaths
	}
	return UnifiedReportSummary{
		ReportSummary: summary, ReportRef: RemoteReportReference(meta.NodeID, meta.RemoteReportID),
		NodeID: meta.NodeID, NodeName: nodeName, IsRemote: true, RemoteReportID: meta.RemoteReportID,
		VerifiedFromRaw: meta.VerifiedFromRaw, Exclusivity: meta.Exclusivity, SourceOnline: online,
		CanResume: online && meta.ResumableRunPaths != nil && len(*meta.ResumableRunPaths) == 1 && validRemoteRunPaths(*meta.ResumableRunPaths),
		CanRerun:  online && validRemoteRunPaths(rerunPaths), RemoteRunPaths: slices.Clone(meta.RemoteRunPaths),
	}
}

func (s *Service) RemoteReportMetadata(nodeID, remoteReportID string) (RemoteReportImportMeta, *ApiError) {
	if !validNodeID(nodeID) || !validRemoteCacheID(remoteReportID) {
		return RemoteReportImportMeta{}, Err("invalid_request")
	}
	var metaRaw []byte
	var qErr error
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		var metaJSON string
		var found bool
		if metaJSON, _, found, qErr = sdb.getRemoteReportMeta(ctx, s.remoteReportsScopeKey(), nodeID, remoteReportID); qErr == nil && found {
			metaRaw = []byte(metaJSON)
		}
		return nil
	})
	if qErr != nil {
		return RemoteReportImportMeta{}, Err("internal_error")
	}
	if len(metaRaw) == 0 {
		if root, err := s.remoteReportsRoot(); err == nil {
			if raw, rerr := os.ReadFile(filepath.Join(root, nodeID, remoteReportID, "import_meta.json")); rerr == nil {
				metaRaw = raw
			}
		}
	}
	if len(metaRaw) == 0 {
		return RemoteReportImportMeta{}, Err("not_found")
	}
	var meta RemoteReportImportMeta
	if json.Unmarshal(metaRaw, &meta) != nil || meta.NodeID != nodeID || meta.RemoteReportID != remoteReportID {
		return RemoteReportImportMeta{}, Err("report_unreadable")
	}
	return meta, nil
}

func (s *Service) RemoteReportIndex(nodeID, remoteReportID string) (*ReportIndex, *ApiError) {
	if !validNodeID(nodeID) || !validRemoteCacheID(remoteReportID) {
		return nil, Err("invalid_request")
	}
	var dbReport *ReportIndex
	var dbErr *ApiError
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		scopeKey := s.remoteReportsScopeKey()
		blob, updatedAt, found, qErr := queryRemoteReportField[[]byte](sdb, ctx, "studio_json", scopeKey, nodeID, remoteReportID)
		if qErr != nil {
			dbErr = Err("internal_error")
			return nil
		}
		if !found {
			return nil
		}
		key, modNS := remoteDBReportCacheKey(scopeKey, nodeID, remoteReportID), parseUpdatedAtNano(updatedAt)
		if cached, ok := s.caches.getReport(key, -1, modNS); ok {
			dbReport = &cached
			return nil
		}
		report, pErr := inferyard.ParseStudioReport(blob)
		if pErr != nil {
			dbErr = reportUnreadable()
			return nil
		}
		s.caches.putReport(key, int64(len(blob)), modNS, report)
		dbReport = &report
		return nil
	})
	if dbErr != nil || dbReport != nil {
		return dbReport, dbErr
	}
	if root, err := s.remoteReportsRoot(); err == nil {
		studioPath := filepath.Join(root, nodeID, remoteReportID, "studio.json")
		if regularFileExists(studioPath) {
			report, _, loadErr := s.loadStudioReport(studioPath)
			if loadErr != nil {
				return nil, reportUnreadable()
			}
			return &report, nil
		}
	}
	return nil, Err("not_found")
}

func (s *Service) remoteReportSummaries(nodeID string) ([]UnifiedReportSummary, *ApiError) {
	root, apiErr := s.remoteReportsRoot()
	if apiErr != nil {
		return nil, apiErr
	}
	if nodeID != "" && !validNodeID(nodeID) {
		return nil, Err("invalid_request")
	}
	out, seen := []UnifiedReportSummary{}, map[string]bool{}
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		rows, qErr := sdb.listRemoteReportSummaries(ctx, s.remoteReportsScopeKey(), nodeID)
		if qErr != nil {
			return nil
		}
		for _, row := range rows {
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
			seen[row.NodeID+"/"+row.RemoteReportID] = true
			out = append(out, s.remoteSummaryFromRuns(meta, runSummaries, filepath.Join(root, row.NodeID, row.RemoteReportID, "studio.json"), modified))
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
			if !rd.IsDir() || !validRemoteCacheID(rd.Name()) || seen[nd.Name()+"/"+rd.Name()] {
				continue
			}
			dir := filepath.Join(root, nd.Name(), rd.Name())
			metaRaw, err := os.ReadFile(filepath.Join(dir, "import_meta.json"))
			var meta RemoteReportImportMeta
			if err != nil || json.Unmarshal(metaRaw, &meta) != nil || meta.NodeID != nd.Name() || meta.RemoteReportID != rd.Name() {
				continue
			}
			studioPath := filepath.Join(dir, "studio.json")
			if report, info, lerr := s.loadStudioReport(studioPath); lerr == nil {
				runs := make([]ReportListRun, len(report.Runs))
				for i, r := range report.Runs {
					runs[i] = ReportListRunFromStudioRun(r)
				}
				mod := meta.ImportedAt
				if mod.IsZero() && info != nil {
					mod = info.ModTime()
				}
				seen[nd.Name()+"/"+rd.Name()] = true
				out = append(out, s.remoteSummaryFromRuns(meta, runs, studioPath, mod))
			}
		}
	}
	return out, nil
}

func (s *Service) AllReports() ([]UnifiedReportSummary, *ApiError) {
	var remoteSummaries []UnifiedReportSummary
	var remoteErr *ApiError
	var wg sync.WaitGroup
	wg.Go(func() { remoteSummaries, remoteErr = s.remoteReportSummaries("") })
	_, local, apiErr := s.Reports()
	wg.Wait()
	if apiErr != nil {
		return nil, apiErr
	}
	if remoteErr != nil && remoteErr.Code != "settings_incomplete" {
		return nil, remoteErr
	}
	out, localName := make([]UnifiedReportSummary, 0, len(local)+len(remoteSummaries)), s.localNodeName()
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
	_, apiErr = s.nodes.peer(nodeID)
	return meta, apiErr
}

func (s *Service) ResumeRemoteReport(ctx context.Context, nodeID, remoteReportID string) ([]RunTask, *ApiError) {
	meta, apiErr := s.remoteReportPeerMeta(nodeID, remoteReportID)
	if apiErr != nil {
		return nil, apiErr
	}
	if meta.ResumableRunPaths == nil || len(*meta.ResumableRunPaths) != 1 || !validRemoteRunPaths(*meta.ResumableRunPaths) {
		return nil, Conflict("not_resumable")
	}
	return s.startNodeBenchmark(ctx, nodeID, "resume", map[string]any{"remote_report_id": remoteReportID, "remote_run_ids": meta.RemoteRunIDs, "from_run": (*meta.ResumableRunPaths)[0]})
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
	return s.startNodeBenchmark(ctx, nodeID, "rerun", map[string]any{"remote_report_id": remoteReportID, "remote_run_ids": meta.RemoteRunIDs, "remote_run_paths": paths})
}

// --- Report Comparison ---

func metricsForReportRun(run ReportRun) ReportCompareMetrics {
	complete := run.Dashboard.Quality.Complete
	m := ReportCompareMetrics{
		Passed: run.Dashboard.Quality.Numerator, Valid: run.Dashboard.Quality.Denominator, QualityComplete: &complete,
		LatencyP50Ms: run.Dashboard.Latency.P50, LatencyP95Ms: run.Dashboard.Latency.P95,
		PeakMemoryBytes: run.Dashboard.SampledPeakRSSBytes, Categories: clone(run.Dashboard.Categories),
	}
	if complete && m.Passed != nil && m.Valid != nil && *m.Valid > 0 {
		m.Rate = ptr(float64(*m.Passed) / float64(*m.Valid))
	}
	if tp := run.Dashboard.Throughput; tp != nil {
		m.DecodeTokensPerSecond, m.OutputTokensPerSecond = tp.DecodeTokensPerSecond, tp.OutputTokensPerSecond
	}
	return m
}

func aggregateReportQuality(runs []ReportRun) ReportCompareMetrics {
	var passed, valid int64
	var hasP, hasV bool
	for _, run := range runs {
		if n := run.Dashboard.Quality.Numerator; n != nil {
			passed, hasP = passed+*n, true
		}
		if d := run.Dashboard.Quality.Denominator; d != nil {
			valid, hasV = valid+*d, true
		}
	}
	var out ReportCompareMetrics
	if hasP {
		out.Passed = &passed
	}
	if hasV {
		out.Valid = &valid
	}
	if hasP && hasV && valid > 0 {
		out.Rate = ptr(float64(passed) / float64(valid))
	}
	return out
}

func (s *Service) reportForCompare(reference string) (*ReportIndex, *ApiError) {
	if strings.HasPrefix(reference, remoteReportRefPrefix) {
		parts := strings.Split(strings.TrimPrefix(reference, remoteReportRefPrefix), "/")
		if len(parts) != 2 {
			return nil, Err("invalid_request")
		}
		return s.RemoteReportIndex(parts[0], parts[1])
	}
	return s.ReportIndex(reference)
}

func compareReportCases(left, right *ReportRun) []ReportCompareCase {
	var leftReqs, rightReqs []ReportRequest
	var leftRunID, rightRunID, runID string
	if left != nil {
		leftReqs, leftRunID, runID = left.Requests, left.Source.RunID, left.Source.RunID
	}
	if right != nil {
		rightReqs, rightRunID = right.Requests, right.Source.RunID
		runID = cmp.Or(runID, rightRunID)
	}
	rightByCase := map[string][]int{}
	for i := range rightReqs {
		rightByCase[rightReqs[i].CaseID] = append(rightByCase[rightReqs[i].CaseID], i)
	}
	matched, occs, out := make([]bool, len(rightReqs)), map[string]int{}, []ReportCompareCase{}
	for i := range leftReqs {
		req := &leftReqs[i]
		occ := occs[req.CaseID]
		occs[req.CaseID]++
		var other *ReportRequest
		if indices := rightByCase[req.CaseID]; occ < len(indices) {
			other, matched[indices[occ]] = &rightReqs[indices[occ]], true
		}
		out = append(out, ReportCompareCase{RunID: runID, CaseID: req.CaseID, LeftRunID: leftRunID, RightRunID: rightRunID, Left: clone(req), Right: clone(other)})
	}
	for i := range rightReqs {
		if !matched[i] {
			out = append(out, ReportCompareCase{RunID: runID, CaseID: rightReqs[i].CaseID, LeftRunID: leftRunID, RightRunID: rightRunID, Right: clone(&rightReqs[i])})
		}
	}
	return out
}

func reportRunComparisonKey(run ReportRun) string {
	return NormalizeModelEvidenceKey(run.Model) + "\x00" + strings.ToLower(strings.TrimSpace(run.Facets.BundleLabel))
}

func (s *Service) CompareReports(leftRef, rightRef string) (*ReportComparison, *ApiError) {
	left, apiErr := s.reportForCompare(leftRef)
	if apiErr != nil {
		return nil, apiErr
	}
	right, apiErr := s.reportForCompare(rightRef)
	if apiErr != nil {
		return nil, apiErr
	}
	type pair struct{ left, right *ReportRun }
	var pairs []pair
	if len(left.Runs) == 1 && len(right.Runs) == 1 {
		pairs = []pair{{&left.Runs[0], &right.Runs[0]}}
	} else {
		rightUsed := make([]bool, len(right.Runs))
		for i := range left.Runs {
			p, key := pair{left: &left.Runs[i]}, reportRunComparisonKey(left.Runs[i])
			for j := range right.Runs {
				if !rightUsed[j] && reportRunComparisonKey(right.Runs[j]) == key {
					p.right, rightUsed[j] = &right.Runs[j], true
					break
				}
			}
			pairs = append(pairs, p)
		}
		for j := range right.Runs {
			if !rightUsed[j] {
				pairs = append(pairs, pair{right: &right.Runs[j]})
			}
		}
	}
	comp := &ReportComparison{
		LeftRef: leftRef, RightRef: rightRef, LeftQuality: aggregateReportQuality(left.Runs), RightQuality: aggregateReportQuality(right.Runs),
		Runs: []ReportCompareRun{}, Cases: []ReportCompareCase{},
	}
	recBackend := func(b string, primary *string, list *[]string) {
		if b != "" {
			*primary = cmp.Or(*primary, b)
			if !slices.Contains(*list, b) {
				*list = append(*list, b)
			}
		}
	}
	for _, runs := range pairs {
		p := ReportCompareRun{}
		if runs.left != nil {
			m := metricsForReportRun(*runs.left)
			p.Left, p.LeftRunID, p.Model, p.LeftModel, p.LeftBackend = &m, runs.left.Source.RunID, runs.left.Model, runs.left.Model, NormalizeComputeBackend(runs.left.Profile.Engine.Backend)
			recBackend(p.LeftBackend, &comp.LeftBackend, &comp.LeftBackends)
		}
		if runs.right != nil {
			m := metricsForReportRun(*runs.right)
			p.Right, p.RightRunID, p.RightModel, p.RightBackend = &m, runs.right.Source.RunID, runs.right.Model, NormalizeComputeBackend(runs.right.Profile.Engine.Backend)
			recBackend(p.RightBackend, &comp.RightBackend, &comp.RightBackends)
			p.Model = cmp.Or(p.Model, runs.right.Model)
		}
		if p.Left != nil && p.Right != nil {
			for _, metric := range []string{CompareSpeedDecode, CompareSpeedOutput} {
				if l, r := CompareSpeed(p.Left, metric), CompareSpeed(p.Right, metric); l != nil && r != nil {
					p.SpeedMetric = metric
					if *l > 0 {
						p.SpeedupRatio = ptr(*r / *l)
					}
					break
				}
			}
		}
		comp.Runs = append(comp.Runs, p)
		comp.Cases = append(comp.Cases, compareReportCases(runs.left, runs.right)...)
	}
	return comp, nil
}

func CompareSpeed(m *ReportCompareMetrics, metric string) *float64 {
	if m == nil {
		return nil
	}
	return map[string]*float64{CompareSpeedDecode: m.DecodeTokensPerSecond, CompareSpeedOutput: m.OutputTokensPerSecond}[metric]
}
