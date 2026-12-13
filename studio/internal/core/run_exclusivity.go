package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/studio/internal/core/proctree"
	"os"
	"path/filepath"
	"runtime"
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
	store := exclusivityStore{
		Runs:    map[string]string{},
		Reports: map[string]string{},
		Details: map[string]ExclusivityEvidence{},
	}
	if path == "" {
		return store
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return store
	}
	var parsed exclusivityStore
	if json.Unmarshal(raw, &parsed) != nil {
		return store
	}
	if parsed.Runs != nil {
		store.Runs = parsed.Runs
	}
	if parsed.Reports != nil {
		store.Reports = parsed.Reports
	}
	if parsed.Details != nil {
		store.Details = parsed.Details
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
	store := readExclusivityStore(path)
	if !fn(&store) {
		return
	}
	if raw, err := json.MarshalIndent(store, "", "  "); err == nil {
		_ = writeFileAtomicPath(path, raw, 0o700, 0)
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
	return readExclusivityStore(path)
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
	if report, err := s.ReportIndex(ref); err == nil && report != nil && len(report.Runs) > 0 {
		ids := make([]string, 0, len(report.Runs))
		for _, r := range report.Runs {
			if r.Source.RunID != "" {
				ids = append(ids, r.Source.RunID)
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
	initDone    chan struct{}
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
	tr := &runExclusivityTracker{service: s, port: port, excludePIDs: excludePIDs}
	if port <= 0 {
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
	skip := tr.status == ExclusivityExternal || (!tr.lastProbe.IsZero() && time.Since(tr.lastProbe) < exclusivityPollInterval)
	tr.mu.Unlock()
	if !skip {
		tr.probeNow(ctx, t)
	}
}

func (tr *runExclusivityTracker) probeNow(ctx context.Context, t *runEntry) {
	res := ProbePortExternalConnections(ctx, tr.port, tr.excludePIDs)
	nowAt := time.Now()
	tr.mu.Lock()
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

func (s *Service) resolveRunProbeTarget(t *runEntry) (int, []int) {
	var port int
	var pids []int
	add := func(p, pid int) {
		if port <= 0 && p > 0 {
			port = p
		}
		if pid > 0 {
			pids = append(pids, pid)
		}
	}
	if t.probeEndpoint != "" {
		add(portFromEndpoint(t.probeEndpoint), t.probePID)
	} else if t.probePID > 0 {
		pids = append(pids, t.probePID)
	}
	if port <= 0 && t.local != nil && t.local.bound != nil {
		add(portFromEndpoint(t.local.bound.Endpoint), int(t.local.bound.Pid))
	}
	if port <= 0 && t.Task.ConfigPath != nil {
		add(readConfigEndpointTarget(*t.Task.ConfigPath))
	}
	if port <= 0 && t.Task.ResumeFrom != nil && *t.Task.ResumeFrom != "" {
		add(readInputsEndpointTarget(*t.Task.ResumeFrom))
	}
	if port <= 0 && t.Task.ContextSpeed != nil {
		eng := s.Engine()
		add(portFromEndpoint(eng.Endpoint), int(eng.Pid))
	}
	if port > 0 {
		pids = append(pids, s.managedPIDsOnPort(port)...)
	}
	return port, pids
}

func readInputsEndpointTarget(runDir string) (int, int) {
	if strings.TrimSpace(runDir) == "" {
		return 0, 0
	}
	raw, err := os.ReadFile(filepath.Join(runDir, "inputs.json"))
	if err != nil {
		return 0, 0
	}
	ep := obj(payload(raw, "config")["endpoint"])
	if ep == nil {
		return 0, 0
	}
	var serverPID int
	if p := integer(ep["server_pid"]); p != nil && *p > 0 {
		serverPID = int(*p)
	}
	return portFromEndpoint(str(text(ep["url"]))), serverPID
}

func readConfigEndpointTarget(configPath string) (int, int) {
	if configPath == "" {
		return 0, 0
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return 0, 0
	}
	fields, _ := scanTOMLFields(raw)
	var endpointURL string
	var p int64
	_ = json.Unmarshal(fields["endpoint.url"], &endpointURL)
	_ = json.Unmarshal(fields["endpoint.server_pid"], &p)
	if p < 0 {
		p = 0
	}
	return portFromEndpoint(endpointURL), int(p)
}

func descendantPIDsOf(rootPID int) []int {
	if runtime.GOOS == "windows" || rootPID <= 0 {
		return nil
	}
	rows, err := proctree.Table()
	if err != nil {
		return nil
	}
	children := map[int64][]int64{}
	for _, r := range rows {
		children[r.Parent] = append(children[r.Parent], r.PID)
	}
	var out []int
	queue := []int64{int64(rootPID)}
	seen := map[int64]bool{int64(rootPID): true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if !seen[ch] && ch > 0 {
				seen[ch] = true
				out = append(out, int(ch))
				queue = append(queue, ch)
			}
		}
	}
	return out
}
