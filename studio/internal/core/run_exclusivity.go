package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/studio/internal/core/proctree"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	exclusivityPollInterval = 3 * time.Second
	exclusivitySidecarName  = "benchmark-exclusivity.json"
)

type ExclusivityEvidence struct {
	DetectedAt  string               `json:"detected_at,omitempty"`
	Source      string               `json:"source,omitempty"`
	Port        int                  `json:"port,omitempty"`
	SelfPID     int                  `json:"self_pid,omitempty"`
	ExcludePIDs []int                `json:"exclude_pids,omitempty"`
	Clients     []string             `json:"clients,omitempty"`
	Connections []ExternalConnDetail `json:"connections,omitempty"`
}

type exclusivityStore struct {
	Runs    map[string]string              `json:"runs,omitempty"`
	Reports map[string]string              `json:"reports,omitempty"`
	Details map[string]ExclusivityEvidence `json:"details,omitempty"`
}

func validExclusivityStatus(status string) bool {
	return status == ExclusivityExclusive || status == ExclusivityExternal || status == ExclusivityUnknown
}

func normalizeInitialExclusivity(raw string) string {
	if strings.TrimSpace(raw) == ExclusivityExternal {
		return ExclusivityExternal
	}
	return ""
}

func mergeExclusivityStatus(current, next string) string {
	if current == ExclusivityExternal || next == ExclusivityExternal {
		return ExclusivityExternal
	}
	if current == "" {
		if validExclusivityStatus(next) {
			return next
		}
		return ExclusivityUnknown
	}
	if current == ExclusivityExclusive && next == ExclusivityExclusive {
		return ExclusivityExclusive
	}
	return ExclusivityUnknown
}

func (s *Service) exclusivityFilePath() string {
	if w := workspaceRoot(s.userSettings()); w != nil && strings.TrimSpace(*w) != "" {
		return filepath.Join(*w, exclusivitySidecarName)
	}
	return ""
}

func readExclusivityStore(path string) exclusivityStore {
	var store exclusivityStore
	if path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			var parsed exclusivityStore
			if json.Unmarshal(raw, &parsed) == nil {
				store = parsed
			}
		}
	}
	if store.Runs == nil {
		store.Runs = map[string]string{}
	}
	if store.Reports == nil {
		store.Reports = map[string]string{}
	}
	if store.Details == nil {
		store.Details = map[string]ExclusivityEvidence{}
	}
	return store
}

func (s *Service) updateExclusivityStore(fn func(*exclusivityStore) bool) {
	path := s.exclusivityFilePath()
	if path == "" {
		return
	}
	s.exclusivityMu.Lock()
	defer s.exclusivityMu.Unlock()
	store := s.readExclusivityStoreCachedLocked(path)
	if !fn(&store) {
		return
	}
	if raw, err := json.MarshalIndent(store, "", "  "); err == nil {
		_ = writeFileAtomicPath(path, raw, 0o700, 0)
		s.evictExclusivityCache()
	}
}

func (s *Service) recordRunExclusivity(runID, status string) {
	s.recordRunExclusivityWithEvidence(runID, status, nil)
}

func (s *Service) recordRunExclusivityWithEvidence(runID, status string, evidence *ExclusivityEvidence) {
	if id := strings.TrimSpace(runID); id != "" && validExclusivityStatus(status) {
		s.updateExclusivityStore(func(st *exclusivityStore) bool {
			st.Runs[id] = status
			if status == ExclusivityExternal && evidence != nil {
				if st.Details == nil {
					st.Details = map[string]ExclusivityEvidence{}
				}
				st.Details[id] = cloneExclusivityEvidence(*evidence)
			} else if st.Details != nil {
				delete(st.Details, id)
			}
			return true
		})
	}
}

func cloneExclusivityEvidence(in ExclusivityEvidence) ExclusivityEvidence {
	out := in
	out.ExcludePIDs = slices.Clone(in.ExcludePIDs)
	out.Clients = slices.Clone(in.Clients)
	out.Connections = slices.Clone(in.Connections)
	return out
}

func cloneExclusivityEvidencePtr(in *ExclusivityEvidence) *ExclusivityEvidence {
	if in == nil {
		return nil
	}
	ev := cloneExclusivityEvidence(*in)
	return &ev
}

func buildInitialExclusivityEvidence(in *ExclusivityEvidence, fallbackPort int, fallbackExcludePIDs []int) *ExclusivityEvidence {
	var ev ExclusivityEvidence
	if in != nil && (fallbackPort <= 0 || in.Port <= 0 || in.Port == fallbackPort) {
		ev = cloneExclusivityEvidence(*in)
	}
	ev.Source = "initial"
	ev.Port = cmp.Or(ev.Port, fallbackPort)
	ev.SelfPID = cmp.Or(ev.SelfPID, os.Getpid())
	ev.DetectedAt = cmp.Or(ev.DetectedAt, time.Now().UTC().Format(time.RFC3339Nano))
	if len(ev.ExcludePIDs) == 0 {
		ev.ExcludePIDs = proctree.UniquePositivePIDs(append([]int{ev.SelfPID}, fallbackExcludePIDs...))
		slices.Sort(ev.ExcludePIDs)
	}
	return &ev
}

func buildProbeExclusivityEvidence(res ExternalConnProbe, fallbackPort int, fallbackExcludePIDs []int, at time.Time) *ExclusivityEvidence {
	port := cmp.Or(res.Port, fallbackPort)
	selfPID := cmp.Or(res.SelfPID, os.Getpid())
	excludePIDs := slices.Clone(res.ExcludePIDs)
	if len(excludePIDs) == 0 {
		excludePIDs = proctree.UniquePositivePIDs(append([]int{selfPID}, fallbackExcludePIDs...))
		slices.Sort(excludePIDs)
	}
	return &ExclusivityEvidence{
		DetectedAt:  cmp.Or(res.DetectedAt, at.UTC().Format(time.RFC3339Nano)),
		Source:      "probe",
		Port:        port,
		SelfPID:     selfPID,
		ExcludePIDs: excludePIDs,
		Clients:     slices.Clone(res.Clients),
		Connections: slices.Clone(res.Connections),
	}
}

func (s *Service) recordReportExclusivity(reportID string, runIDs []string) {
	if id := strings.TrimSpace(reportID); id != "" && len(runIDs) > 0 {
		s.updateExclusivityStore(func(st *exclusivityStore) bool {
			status := aggregateRunExclusivity(st.Runs, runIDs)
			if status == ExclusivityUnknown {
				return false
			}
			st.Reports[id] = status
			return true
		})
	}
}

func aggregateRunExclusivity(runs map[string]string, runIDs []string) string {
	if len(runIDs) == 0 {
		return ExclusivityUnknown
	}
	status := ""
	for _, id := range runIDs {
		st, ok := runs[strings.TrimSpace(id)]
		if !ok || !validExclusivityStatus(st) {
			st = ExclusivityUnknown
		}
		status = mergeExclusivityStatus(status, st)
	}
	return cmp.Or(status, ExclusivityUnknown)
}

func (s *Service) loadExclusivityStore() exclusivityStore {
	path := s.exclusivityFilePath()
	s.exclusivityMu.Lock()
	defer s.exclusivityMu.Unlock()
	return s.readExclusivityStoreCachedLocked(path)
}

func (s *Service) ReportExclusivity(reportRef string) string {
	ref := strings.TrimSpace(reportRef)
	if ref == "" {
		return ExclusivityUnknown
	}
	store := s.loadExclusivityStore()
	for _, st := range []string{store.Reports[ref], store.Reports[filepath.Base(ref)], store.Runs[ref]} {
		if validExclusivityStatus(st) {
			return st
		}
	}
	if meta, err := s.reportMeta(ref); err == nil && len(meta.runIDs) > 0 {
		ids := make([]string, 0, len(meta.runIDs))
		for _, id := range meta.runIDs {
			if id != "" {
				ids = append(ids, id)
			}
		}
		return aggregateRunExclusivity(store.Runs, ids)
	}
	return ExclusivityUnknown
}

func (s *Service) ReportExclusivities(reports []ReportSummary) map[string]string {
	out := make(map[string]string, len(reports))
	if len(reports) == 0 {
		return out
	}
	store := s.loadExclusivityStore()
	for _, rep := range reports {
		id := strings.TrimSpace(rep.ReportId)
		if id == "" {
			continue
		}
		if st, ok := store.Reports[id]; ok && validExclusivityStatus(st) {
			out[id] = st
			continue
		}
		runIDs := rep.RunIds
		if len(runIDs) == 0 && len(rep.RunSummaries) > 0 {
			runIDs = make([]string, 0, len(rep.RunSummaries))
			for _, rs := range rep.RunSummaries {
				if rs.RunID != "" {
					runIDs = append(runIDs, rs.RunID)
				}
			}
		}
		out[id] = aggregateRunExclusivity(store.Runs, runIDs)
	}
	return out
}

type runExclusivityTracker struct {
	service     *Service
	port        int
	excludePIDs []int
	mu          sync.Mutex
	status      string
	evidence    *ExclusivityEvidence
	lastProbe   time.Time
	probing     bool
	stopped     bool
	initDone    chan struct{}
	pollCtx     context.Context
	pollCancel  context.CancelFunc
	wg          sync.WaitGroup
}

func (s *Service) startRunExclusivity(ctx context.Context, t *runEntry) *runExclusivityTracker {
	if t != nil && t.initialExclusivity == ExclusivityExternal {
		port, excludePIDs := s.resolveRunProbeTarget(t)
		tr := &runExclusivityTracker{
			service:  s,
			port:     port,
			status:   ExclusivityExternal,
			evidence: buildInitialExclusivityEvidence(t.initialEvidence, port, excludePIDs),
		}
		s.mu.Lock()
		t.Task.Exclusivity = ExclusivityExternal
		s.mu.Unlock()
		return tr
	}
	port, excludePIDs := s.resolveRunProbeTarget(t)
	pollCtx, pollCancel := context.WithCancel(cmp.Or[context.Context](ctx, context.Background()))
	tr := &runExclusivityTracker{
		service:     s,
		port:        port,
		excludePIDs: excludePIDs,
		pollCtx:     pollCtx,
		pollCancel:  pollCancel,
	}
	if port <= 0 {
		pollCancel()
		tr.status = ExclusivityUnknown
		s.mu.Lock()
		t.Task.Exclusivity = ExclusivityUnknown
		s.mu.Unlock()
		return tr
	}
	tr.initDone = make(chan struct{})
	go func() {
		defer close(tr.initDone)
		tr.probeNow(ctx, t)
	}()
	return tr
}

func (tr *runExclusivityTracker) poll(ctx context.Context, t *runEntry) {
	if tr == nil || tr.port <= 0 {
		return
	}
	if tr.initDone != nil {
		select {
		case <-tr.initDone:
		default:
			return
		}
	}
	tr.mu.Lock()
	skip := tr.stopped || tr.probing || tr.status == ExclusivityExternal ||
		(!tr.lastProbe.IsZero() && time.Since(tr.lastProbe) < exclusivityPollInterval)
	if skip {
		tr.mu.Unlock()
		return
	}
	tr.probing = true
	tr.wg.Add(1)
	probeCtx := tr.pollCtx
	if probeCtx == nil {
		probeCtx = ctx
	}
	tr.mu.Unlock()
	go func() {
		defer tr.wg.Done()
		defer func() {
			tr.mu.Lock()
			tr.probing = false
			tr.mu.Unlock()
		}()
		tr.probeNow(probeCtx, t)
	}()
}

func (tr *runExclusivityTracker) probeNow(ctx context.Context, t *runEntry) {
	res := ProbePortExternalConnections(ctx, tr.port, tr.excludePIDs)
	if ctx != nil && ctx.Err() != nil && res.Status == ExclusivityUnknown {
		return
	}
	nowAt := time.Now()
	tr.mu.Lock()
	if tr.stopped {
		tr.mu.Unlock()
		return
	}
	if tr.status == "" {
		tr.status = res.Status
	} else {
		tr.status = mergeExclusivityStatus(tr.status, res.Status)
	}
	if res.Status == ExclusivityExternal && tr.evidence == nil {
		tr.evidence = buildProbeExclusivityEvidence(res, tr.port, tr.excludePIDs, nowAt)
	}
	tr.lastProbe = nowAt
	status := tr.status
	tr.mu.Unlock()

	tr.service.mu.Lock()
	t.Task.Exclusivity = status
	tr.service.mu.Unlock()
}

func (tr *runExclusivityTracker) finish(t *runEntry) {
	if tr == nil {
		return
	}
	if tr.initDone != nil {
		<-tr.initDone
	}
	tr.mu.Lock()
	tr.stopped = true
	pollCancel := tr.pollCancel
	tr.mu.Unlock()
	if pollCancel != nil {
		pollCancel()
	}
	tr.wg.Wait()

	tr.mu.Lock()
	status := tr.status
	var evidence *ExclusivityEvidence
	if tr.evidence != nil {
		ev := cloneExclusivityEvidence(*tr.evidence)
		evidence = &ev
	}
	tr.mu.Unlock()
	if !validExclusivityStatus(status) {
		status = ExclusivityUnknown
	}
	tr.service.mu.Lock()
	t.Task.Exclusivity = status
	runID := str(t.Task.RunId)
	var batchRunIDs []string
	if t.Task.ContextSpeed != nil && t.Task.ContextSpeed.Batch != nil {
		for _, r := range t.Task.ContextSpeed.Batch.Runs {
			if r.RunID != "" {
				batchRunIDs = append(batchRunIDs, r.RunID)
			}
		}
	}
	tr.service.mu.Unlock()
	if runID != "" {
		tr.service.recordRunExclusivityWithEvidence(runID, status, evidence)
	}
	for _, id := range batchRunIDs {
		tr.service.recordRunExclusivityWithEvidence(id, status, evidence)
	}
}
