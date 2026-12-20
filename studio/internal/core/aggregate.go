package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/evidence"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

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
		f := float64(n)
		return &f
	case int:
		f := float64(n)
		return &f
	case int64:
		f := float64(n)
		return &f
	case int32:
		f := float64(n)
		return &f
	case uint:
		f := float64(n)
		return &f
	case uint64:
		f := float64(n)
		return &f
	case uint32:
		f := float64(n)
		return &f
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return &f
		}
	}
	return nil
}

func integer(v any) *int64 {
	switch n := v.(type) {
	case int64:
		return &n
	case int:
		x := int64(n)
		return &x
	case int32:
		x := int64(n)
		return &x
	case uint64:
		x := int64(n)
		return &x
	case uint32:
		x := int64(n)
		return &x
	case uint:
		x := int64(n)
		return &x
	case float64:
		x := int64(n)
		return &x
	case json.Number:
		if x, err := n.Int64(); err == nil {
			return &x
		}
		if f, err := n.Float64(); err == nil {
			x := int64(f)
			return &x
		}
	}
	return nil
}

func document(raw []byte) object         { var m object; _ = json.Unmarshal(raw, &m); return m }
func payload(raw []byte, name string) object { return obj(obj(obj(document(raw)["documents"])[name])["payload"]) }

const maxLiveCaseResponseBytes = 512 * 1024

type aggregate struct {
	Progress          RunProgress
	caseIndex         map[string]int
	requests          map[string]int
	casePrompts       map[string]string
	caseRefAnswers    map[string]string
	partials          map[string]*strings.Builder
	stop              *string
	started, finished *string
	cpuPrevious       map[ResourceSource]object
	resourceGap       time.Duration
}

func bundleCaseMetadata(raw []byte) (map[string]string, map[string]string) {
	prompts, refAnswers := map[string]string{}, map[string]string{}
	cases, _ := payload(raw, "bundle")["cases"].([]any)
	for _, entry := range cases {
		m := obj(entry)
		id, _ := m["case_id"].(string)
		if id == "" {
			continue
		}
		if prompt, _ := m["prompt"].(string); prompt != "" {
			prompts[id] = prompt
		}
		if cat, _ := m["category"].(string); cat != "performance" && cat != "svg" {
			if ref, _ := m["reference_answer"].(string); ref != "" {
				refAnswers[id] = ref
			}
		}
	}
	return prompts, refAnswers
}

func newAggregate(raw []byte) *aggregate {
	prompts, refAnswers := bundleCaseMetadata(raw)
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
			if !ok || cid == "" {
				continue
			}
			if _, exists := a.caseIndex[cid]; exists {
				continue
			}
			item := CaseProgress{CaseId: cid, State: "pending"}
			if p := prompts[cid]; p != "" {
				item.Prompt = ptr(p)
			}
			if ref := refAnswers[cid]; ref != "" {
				item.ReferenceAnswer = ptr(ref)
			}
			a.caseIndex[cid] = len(a.Progress.Cases)
			a.Progress.Cases = append(a.Progress.Cases, item)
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
	d, request := obj(m["data"]), str(text(m["request_id"]))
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
		a.requests[request] = i
		delete(a.partials, request)
		if *dirtyPartials != nil {
			delete(*dirtyPartials, request)
		}
		c := &a.Progress.Cases[i]
		c.State, c.StartedAt, c.PlanIndex = "running", utc, integer(d["plan_index"])
		if c.Prompt == nil && a.casePrompts[id] != "" {
			c.Prompt = ptr(a.casePrompts[id])
		}
		if c.ReferenceAnswer == nil && a.caseRefAnswers[id] != "" {
			c.ReferenceAnswer = ptr(a.caseRefAnswers[id])
		}
		a.Progress.CurrentCaseId = &c.CaseId
	case "content":
		i, ok := a.requests[request]
		chunk, _ := d["text"].(string)
		if !ok || chunk == "" {
			return
		}
		buf := a.partials[request]
		if buf == nil {
			buf = &strings.Builder{}
			a.partials[request] = buf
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
			(*dirtyPartials)[request] = i
		}
	case "request_finished":
		i, ok := a.requests[request]
		if !ok {
			return
		}
		c := &a.Progress.Cases[i]
		c.State, c.FinishedAt, c.ErrorCategory = str(text(d["execution_state"])), utc, text(d["error_category"])
		if content, ok := d["content"].(string); ok && content != "" {
			c.Response = ptr(truncateUTF8Bytes(content, maxLiveCaseResponseBytes))
		} else if buf := a.partials[request]; buf != nil && buf.Len() > 0 {
			c.Response = ptr(buf.String())
		} else {
			c.Response = nil
		}
		delete(a.partials, request)
		if *dirtyPartials != nil {
			delete(*dirtyPartials, request)
		}
		if start, end := number(d["t_send_ns"]), number(d["t_terminal_ns"]); start != nil && end != nil && *end >= *start {
			c.DurationMs = ptr((*end - *start) / 1e6)
		}
		a.Progress.CurrentCaseId = nil
	case "score":
		if i, ok := a.requests[request]; ok {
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
		switch c.State {
		case "completed", "failed", "cancelled", "invalid":
			a.Progress.Done++
		}
	}
	if a.Progress.Total != nil && *a.Progress.Total < a.Progress.Done {
		a.Progress.Total = ptr(a.Progress.Done)
	}
}

func (a *aggregate) eventMap(seq int64, phase, eventType string, m object) {
	var dirtyPartials map[string]int
	a.applyEventMap(seq, phase, eventType, m, &dirtyPartials)
	a.finalizeEventBatch(dirtyPartials)
}

func (a *aggregate) events(records []evidence.Record) {
	var dirtyPartials map[string]int
	for _, record := range records {
		m := document(record.Raw)
		a.applyEventMap(record.Seq, record.Phase, record.EventType, m, &dirtyPartials)
	}
	a.finalizeEventBatch(dirtyPartials)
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
	scanRoot, resolveErr := canonical(*results)
	if resolveErr != nil {
		return h, Err("internal_error")
	}
	host := s.hostStatePath
	if host == "" {
		var e error
		if host, e = evidence.HostStatePath(); e != nil {
			return h, Err("internal_error")
		}
	}
	dirtyRunID, dirtyErr := readHostDirtyRunID(host)
	if dirtyErr != nil {
		return h, Err("internal_error")
	}

	type discoveredRun struct {
		dir, batch string
	}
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
			discoveredRuns = append(discoveredRuns, discoveredRun{dir: dir, batch: batch})
			return
		}
		if _, err := os.Lstat(filepath.Join(dir, "batch.json")); !os.IsNotExist(err) {
			if !s.checkBatchValidCached(dir) {
				skipped++
				return
			}
			start := len(discoveredRuns)
			walk(filepath.Join(dir, "runs"), dir)
			discoveredBatches = append(discoveredBatches, discoveredBatch{path: dir, start: start, end: len(discoveredRuns)})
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

	wdb := s.workspaceDBForRead()
	dbRuns := s.listDBRunsByPath(wdb)
	canonDBRunKeys := make(map[string]string, len(dbRuns))
	for rawPath := range dbRuns {
		key := canonicalRunPathKey(rawPath)
		if _, exists := canonDBRunKeys[key]; !exists || filepath.Clean(rawPath) == key {
			canonDBRunKeys[key] = rawPath
		}
	}

	type scanSlot struct {
		entry cachedRunScan
		sigs  runScanSigs
		ok    bool
	}
	slots := make([]scanSlot, len(discoveredRuns))
	seenDiskPaths := make(map[string]bool, len(discoveredRuns))
	var missIdx []int
	for i, dr := range discoveredRuns {
		diskKey := canonicalRunPathKey(dr.dir)
		seenDiskPaths[diskKey] = true
		entry, sigs, hit, valid := s.lookupCachedRunScan(dr.dir, dr.batch)
		if !valid {
			continue
		}
		if hit {
			slots[i] = scanSlot{entry: entry, ok: true}
			continue
		}
		if wdb != nil {
			if rawKey, ok := canonDBRunKeys[diskKey]; ok {
				row := dbRuns[rawKey]
				mtime := runScanSigsMaxMTime(sigs)
				if row.SourceMTimeNS > 0 && row.SourceMTimeNS == mtime && row.Sealed == sigs.manifestSig.exists && row.RunID != "" {
					dbEntry := runScanFromStoreRow(row, dr.dir, dr.batch, sigs)
					s.storeCachedRunScan(dr.dir, dbEntry)
					slots[i] = scanSlot{entry: dbEntry, ok: true}
					continue
				}
			}
		}
		slots[i].sigs = sigs
		missIdx = append(missIdx, i)
	}
	scanMissAt := func(k int) {
		i := missIdx[k]
		dr := discoveredRuns[i]
		if entry, cfgInfo, ok := s.scanRunMissWithCfg(dr.dir, dr.batch, slots[i].sigs); ok {
			slots[i].entry, slots[i].ok = entry, true
			if wdb != nil {
				s.backfillScannedRunToDB(wdb, entry, slots[i].sigs, cfgInfo)
			}
		}
	}
	if len(missIdx) >= 4 {
		runParallelBounded(len(missIdx), 6, scanMissAt)
	} else {
		for k := range missIdx {
			scanMissAt(k)
		}
	}

	allRuns := make([]cachedRunScan, 0, len(slots))
	for _, sl := range slots {
		if sl.ok {
			allRuns = append(allRuns, sl.entry)
		} else {
			skipped++
		}
	}
	// Reconcile pure DB-only runs and prune deleted disk-backed rows under scanRoot.
	for rawPath, row := range dbRuns {
		canonPath := canonicalRunPathKey(rawPath)
		if seenDiskPaths[canonPath] {
			continue
		}
		if row.SourceMTimeNS == 0 && strings.HasPrefix(row.RunPath, "db://") && !row.IsContextSpeed {
			allRuns = append(allRuns, runScanFromStoreRow(row, row.RunPath, "", runScanSigs{}))
			continue
		}
		if wdb != nil && row.SourceMTimeNS > 0 && isPathUnderDir(canonPath, scanRoot) {
			delCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = wdb.DeleteRun(delCtx, row.RunID)
			cancel()
		}
	}
	defer func() {
		if skipped > 0 {
			log.Printf("history scan: skipped %d entries", skipped)
		}
	}()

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
		if s.isContextSpeedBatchCached(b.path) {
			continue
		}
		bs := BatchSummary{BatchId: filepath.Base(b.path), Path: b.path, Runs: []RunSummary{}}
		var validRuns []cachedRunScan
		okInBatch := 0
		for _, sl := range slots[b.start:b.end] {
			if !sl.ok {
				continue
			}
			okInBatch++
			if summary, ok := summaries[sl.entry.path]; ok {
				bs.Runs = append(bs.Runs, summary)
				validRuns = append(validRuns, sl.entry)
			}
		}
		if len(bs.Runs) == 0 && okInBatch > 0 {
			continue
		}
		markResumableCached(bs.Runs, validRuns)
		sort.SliceStable(bs.Runs, func(i, j int) bool { return compareRFC3339(str(bs.Runs[i].StartedAt), str(bs.Runs[j].StartedAt)) > 0 })
		h.Batches = append(h.Batches, bs)
	}
	sort.SliceStable(h.StandaloneRuns, func(i, j int) bool { return compareRFC3339(str(h.StandaloneRuns[i].StartedAt), str(h.StandaloneRuns[j].StartedAt)) > 0 })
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

func parseRFC3339(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func compareRFC3339(a, b string) int {
	ta, okA := parseRFC3339(a)
	tb, okB := parseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func canonicalRunPathKey(raw string) string {
	if raw == "" || strings.HasPrefix(raw, "db://") {
		return raw
	}
	if canon, err := canonical(raw); err == nil {
		return filepath.Clean(canon)
	}
	return filepath.Clean(raw)
}

func markResumableCached(summaries []RunSummary, runs []cachedRunScan) {
	if len(runs) == 0 {
		return
	}
	for _, id := range runs[0].planTrialIDs {
		var group []int
		latest := -1
		anomalous := false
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
		if anomalous || len(visited) != len(group) {
			continue
		}
		if runs[latest].resumableByEvents {
			summaries[latest].Resumable = true
			return
		}
	}
}

func (s *Service) rebuild(u UserSettings) {
	h, e := s.scan(u)
	s.mu.Lock()
	defer s.mu.Unlock()
	if str(s.resultsRoot(s.settings)) != str(s.resultsRoot(u)) {
		return
	}
	if e == nil {
		s.history = h
	}
	s.rebuilding = false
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
