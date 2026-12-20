package remotenode

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"inferyard/internal/evidence"
	"inferyard/studio/internal/remote"
)

const (
	maxLiveCaseResponseBytes   = 512 * 1024
	maxLiveTailReadBytes       = 4 * 1024 * 1024
	maxLiveCoalesceQueue       = 4096
	maxLivePendingScoreTargets = 64
	liveResourceWindow         = 600
	liveTailInterval           = 250 * time.Millisecond
	liveCoalesceInterval       = 100 * time.Millisecond
)

type liveRunTailer struct {
	runDir         string
	runID          string
	eventsOffset   int64
	memoryOffset   int64
	maxGapNS       int64
	casePrompts    map[string]string
	caseRefs       map[string]string
	requests       map[string]int
	scoreTargets   map[string]int
	scoreOrder     []string
	partials       map[string][]string
	partialBytes   map[string]int
	cpuPrevious    map[liveSourceKey]map[string]any
	cpuSourceOrder []liveSourceKey
	stopReason     string
	progress       map[string]any
	inputsLoaded   bool
}

func newLiveRunTailer(runDir string) *liveRunTailer {
	t := &liveRunTailer{
		runDir:       runDir,
		runID:        filepath.Base(runDir),
		maxGapNS:     2_000_000_000,
		casePrompts:  make(map[string]string),
		caseRefs:     make(map[string]string),
		requests:     make(map[string]int),
		scoreTargets: make(map[string]int),
		partials:     make(map[string][]string),
		partialBytes: make(map[string]int),
		cpuPrevious:  make(map[liveSourceKey]map[string]any),
		progress: map[string]any{
			"phase":           nil,
			"done":            0,
			"total":           nil,
			"current_case_id": nil,
			"last_seq":        0,
			"cases":           []map[string]any{},
		},
	}
	t.tryLoadInputs()
	return t
}

func (t *liveRunTailer) applyLiveBatch(evRows, memRows []map[string]any) (bool, map[string]any, []map[string]any) {
	t.tryLoadInputs()
	if len(evRows) == 0 && len(memRows) == 0 {
		return false, t.snapshotProgress(), nil
	}
	if len(evRows) > 0 {
		t.applyEvents(evRows)
	}
	var points []map[string]any
	if len(memRows) > 0 {
		points = t.parseResources(memRows)
	}
	return true, t.snapshotProgress(), points
}

func (t *liveRunTailer) poll() (bool, map[string]any, []map[string]any) {
	t.tryLoadInputs()
	var evRows, memRows []map[string]any
	evRows, t.eventsOffset = readJSONLLinesOffset(t.runDir, "events.jsonl", t.eventsOffset)
	memRows, t.memoryOffset = readJSONLLinesOffset(t.runDir, "memory.jsonl", t.memoryOffset)
	if len(evRows) == 0 && len(memRows) == 0 {
		return false, t.snapshotProgress(), nil
	}
	if len(evRows) > 0 {
		t.applyEvents(evRows)
	}
	var points []map[string]any
	if len(memRows) > 0 {
		points = t.parseResources(memRows)
	}
	return true, t.snapshotProgress(), points
}

func (t *liveRunTailer) tryLoadInputs() {
	if t.inputsLoaded {
		return
	}
	inputsPath := filepath.Join(t.runDir, "inputs.json")
	if !isPlainRegularFile(inputsPath) {
		return
	}
	doc, err := readExistingJSONMap(inputsPath)
	if err != nil || len(doc) == 0 {
		return
	}
	t.inputsLoaded = true
	cfg := inputsDocPayload(doc, "config")
	if tel, ok := cfg["telemetry"].(map[string]any); ok {
		if iv, okNum := jsonNumberFloat(tel["interval_ms"]); okNum && iv > 0 {
			t.maxGapNS = int64(iv * 2 * 1_000_000)
		}
	}
	t.loadInputBundleCases(inputsDocPayload(doc, "bundle"))
	t.loadInputSelection(inputsDocPayload(doc, "selection"))
}

func (t *liveRunTailer) loadInputBundleCases(bundle map[string]any) {
	for _, c := range extractAnyMapSlice(bundle["cases"]) {
		cid := stringField(c, "case_id")
		if cid == "" {
			continue
		}
		if prompt := stringField(c, "prompt"); prompt != "" {
			t.casePrompts[cid] = prompt
		}
		cat := stringField(c, "category")
		if cat != "performance" && cat != "svg" {
			if ref := stringField(c, "reference_answer"); ref != "" {
				t.caseRefs[cid] = ref
			}
		}
	}
}

func (t *liveRunTailer) loadInputSelection(sel map[string]any) {
	ids, ok := extractStringSlice(sel["case_ids"])
	if !ok {
		return
	}
	cases, _ := t.progress["cases"].([]map[string]any)
	existingByID := make(map[string]map[string]any, len(cases))
	for _, c := range cases {
		if cid := stringField(c, "case_id"); cid != "" {
			existingByID[cid] = c
		}
	}
	rows := make([]map[string]any, 0, max(len(ids), len(cases)))
	inSelection := make(map[string]struct{}, len(ids))
	total := 0
	for _, cid := range ids {
		if cid == "" {
			continue
		}
		if _, dup := inSelection[cid]; dup {
			continue
		}
		inSelection[cid] = struct{}{}
		total++
		if existing, found := existingByID[cid]; found {
			if _, hasPrompt := existing["prompt"]; !hasPrompt && t.casePrompts[cid] != "" {
				existing["prompt"] = t.casePrompts[cid]
			}
			if _, hasRef := existing["reference_answer"]; !hasRef && t.caseRefs[cid] != "" {
				existing["reference_answer"] = t.caseRefs[cid]
			}
			rows = append(rows, existing)
			continue
		}
		rows = append(rows, newLiveCaseRow(cid, "pending", "", t.casePrompts[cid], t.caseRefs[cid]))
	}
	// Preserve any case rows created by early events that are not listed in case_ids.
	for _, c := range cases {
		cid := stringField(c, "case_id")
		if _, seen := inSelection[cid]; !seen {
			rows = append(rows, c)
		}
	}
	t.progress["total"] = total
	t.progress["cases"] = rows
	if len(t.requests) > 0 || len(t.scoreTargets) > 0 {
		idxByID := make(map[string]int, len(rows))
		for i, c := range rows {
			if cid := stringField(c, "case_id"); cid != "" {
				idxByID[cid] = i
			}
		}
		for reqID, oldIdx := range t.requests {
			if oldIdx >= 0 && oldIdx < len(cases) {
				if newIdx, ok := idxByID[stringField(cases[oldIdx], "case_id")]; ok {
					t.requests[reqID] = newIdx
				}
			}
		}
		for reqID, oldIdx := range t.scoreTargets {
			if oldIdx >= 0 && oldIdx < len(cases) {
				if newIdx, ok := idxByID[stringField(cases[oldIdx], "case_id")]; ok {
					t.scoreTargets[reqID] = newIdx
				}
			}
		}
	}
}

func (t *liveRunTailer) applyEvents(rows []map[string]any) {
	cases, _ := t.progress["cases"].([]map[string]any)
	for _, row := range rows {
		if seq, ok := jsonNumberInt(row["seq"]); ok && seq > 0 {
			cur, _ := t.progress["last_seq"].(int)
			if seq > cur {
				t.progress["last_seq"] = seq
			}
		}
		if phase := stringField(row, "phase"); phase != "" {
			t.progress["phase"] = phase
		}
		utc := stringField(row, "utc")
		reqID := stringField(row, "request_id")
		data, _ := row["data"].(map[string]any)
		switch stringField(row, "event_type") {
		case "request_started":
			cases = t.applyRequestStarted(cases, reqID, utc, data)
		case "content":
			t.applyContentChunk(cases, reqID, data)
		case "request_finished":
			t.applyRequestFinished(cases, reqID, utc, data)
		case "score":
			t.applyScoreEvent(cases, reqID, data)
		case "run_stopped":
			t.stopReason = stringField(data, "reason")
		}
	}
	t.progress["cases"] = cases
	done := 0
	for _, c := range cases {
		switch stringField(c, "state") {
		case "completed", "failed", "cancelled", "invalid":
			done++
		}
	}
	t.progress["done"] = done
}

func (t *liveRunTailer) applyRequestStarted(cases []map[string]any, reqID, utc string, data map[string]any) []map[string]any {
	cid := stringField(data, "case_id")
	if cid == "" {
		return cases
	}
	idx := -1
	for j, c := range cases {
		if stringField(c, "case_id") == cid {
			idx = j
			break
		}
	}
	if idx < 0 {
		idx = len(cases)
		cases = append(cases, newLiveCaseRow(cid, "running", utc, "", ""))
	}
	if reqID != "" {
		t.requests[reqID] = idx
		delete(t.scoreTargets, reqID)
	}
	delete(t.partials, reqID)
	delete(t.partialBytes, reqID)
	item := cases[idx]
	item["state"] = "running"
	item["started_at"] = nullableString(utc)
	if pidx, ok := jsonNumberFloat(data["plan_index"]); ok {
		item["plan_index"] = int(pidx)
	} else {
		item["plan_index"] = nil
	}
	if _, hasPrompt := item["prompt"]; !hasPrompt && t.casePrompts[cid] != "" {
		item["prompt"] = t.casePrompts[cid]
	}
	if _, hasRef := item["reference_answer"]; !hasRef && t.caseRefs[cid] != "" {
		item["reference_answer"] = t.caseRefs[cid]
	}
	t.progress["current_case_id"] = cid
	return cases
}

func (t *liveRunTailer) applyContentChunk(cases []map[string]any, reqID string, data map[string]any) {
	idx, ok := t.requests[reqID]
	if !ok || idx < 0 || idx >= len(cases) {
		return
	}
	chunk, _ := data["text"].(string)
	if chunk == "" {
		return
	}
	used := t.partialBytes[reqID]
	if used < maxLiveCaseResponseBytes {
		rem := maxLiveCaseResponseBytes - used
		raw := []byte(chunk)
		if len(raw) > rem {
			raw = trimInvalidUTF8Suffix(raw[:rem])
		}
		t.partials[reqID] = append(t.partials[reqID], string(raw))
		t.partialBytes[reqID] = used + len(raw)
	}
	if joined := strings.Join(t.partials[reqID], ""); joined != "" {
		cases[idx]["response"] = joined
	}
}

func (t *liveRunTailer) applyRequestFinished(cases []map[string]any, reqID, utc string, data map[string]any) {
	idx, ok := t.requests[reqID]
	if !ok || idx < 0 || idx >= len(cases) {
		return
	}
	delete(t.requests, reqID)
	t.recordScoreTarget(reqID, idx)
	item := cases[idx]
	item["state"] = stringField(data, "execution_state")
	item["finished_at"] = nullableString(utc)
	item["error_category"] = nullableString(stringField(data, "error_category"))
	partialText := strings.Join(t.partials[reqID], "")
	delete(t.partials, reqID)
	delete(t.partialBytes, reqID)
	if content := stringField(data, "content"); content != "" {
		item["response"] = content
	} else if partialText != "" {
		item["response"] = partialText
	} else {
		delete(item, "response")
	}
	tSend, okSend := jsonNumberFloat(data["t_send_ns"])
	tTerm, okTerm := jsonNumberFloat(data["t_terminal_ns"])
	if okSend && okTerm && tTerm >= tSend {
		item["duration_ms"] = (tTerm - tSend) / 1e6
	}
	t.progress["current_case_id"] = nil
}

func (t *liveRunTailer) recordScoreTarget(reqID string, idx int) {
	if reqID == "" {
		return
	}
	if _, exists := t.scoreTargets[reqID]; !exists {
		if len(t.scoreTargets) >= maxLivePendingScoreTargets {
			for len(t.scoreOrder) > 0 {
				oldest := t.scoreOrder[0]
				t.scoreOrder = t.scoreOrder[1:]
				if _, ok := t.scoreTargets[oldest]; ok {
					delete(t.scoreTargets, oldest)
					break
				}
			}
		}
		t.scoreOrder = append(t.scoreOrder, reqID)
	}
	t.scoreTargets[reqID] = idx
}

func (t *liveRunTailer) applyScoreEvent(cases []map[string]any, reqID string, data map[string]any) {
	idx, ok := t.requests[reqID]
	if !ok {
		idx, ok = t.scoreTargets[reqID]
		if ok {
			delete(t.scoreTargets, reqID)
		}
	}
	if !ok || idx < 0 || idx >= len(cases) {
		return
	}
	cases[idx]["category"] = nullableString(stringField(data, "category"))
	cases[idx]["quality_state"] = nullableString(stringField(data, "quality_state"))
}

func (t *liveRunTailer) snapshotProgress() map[string]any {
	cases, _ := t.progress["cases"].([]map[string]any)
	copied := make([]map[string]any, len(cases))
	for i, c := range cases {
		copied[i] = cloneMapShallow(c)
	}
	snap := cloneMapShallow(t.progress)
	snap["cases"] = copied
	return snap
}

func newLiveCaseRow(cid, state, startedAt, prompt, ref string) map[string]any {
	row := map[string]any{
		"case_id":        cid,
		"plan_index":     nil,
		"state":          state,
		"category":       nil,
		"quality_state":  nil,
		"started_at":     nullableString(startedAt),
		"finished_at":    nil,
		"duration_ms":    nil,
		"error_category": nil,
	}
	if prompt != "" {
		row["prompt"] = prompt
	}
	if ref != "" {
		row["reference_answer"] = ref
	}
	return row
}

func inputsDocPayload(doc map[string]any, name string) map[string]any {
	docs, _ := doc["documents"].(map[string]any)
	entry, _ := docs[name].(map[string]any)
	inner, _ := entry["payload"].(map[string]any)
	if inner == nil {
		return map[string]any{}
	}
	return inner
}

func readJSONLLinesOffset(dir, logicalName string, offset int64) ([]map[string]any, int64) {
	if offset < 0 {
		offset = 0
	}
	var chunk []byte
	f, err := os.Open(filepath.Join(dir, logicalName))
	if err == nil {
		defer func() { _ = f.Close() }()
		if info, statErr := f.Stat(); statErr == nil && info.Size() < offset {
			offset = 0
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, offset
		}
		chunk, err = io.ReadAll(io.LimitReader(f, maxLiveTailReadBytes))
		if err != nil || len(chunk) == 0 {
			return nil, offset
		}
	} else if os.IsNotExist(err) {
		chunk, offset = readCompressedLogLinesOffset(dir, logicalName, offset)
		if len(chunk) == 0 {
			return nil, offset
		}
	} else {
		return nil, offset
	}
	lastNL := bytes.LastIndexByte(chunk, '\n')
	if lastNL < 0 {
		if len(chunk) >= maxLiveTailReadBytes {
			return nil, offset + int64(len(chunk))
		}
		return nil, offset
	}
	complete := chunk[:lastNL+1]
	lines := bytes.Split(complete, []byte{'\n'})
	records := make([]map[string]any, 0, len(lines))
	for _, rawLine := range lines {
		trimmed := bytes.TrimSpace(rawLine)
		if len(trimmed) == 0 {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var parsed map[string]any
		if dec.Decode(&parsed) == nil && parsed != nil {
			records = append(records, parsed)
		}
	}
	return records, offset + int64(len(complete))
}

func readCompressedLogLinesOffset(dir, logicalName string, offset int64) ([]byte, int64) {
	for range 2 {
		rc, _, oErr := evidence.OpenLog(dir, logicalName)
		if oErr != nil {
			return nil, offset
		}
		if offset > 0 {
			if _, sErr := io.CopyN(io.Discard, rc, offset); sErr != nil {
				_ = rc.Close()
				if errors.Is(sErr, io.EOF) || errors.Is(sErr, io.ErrUnexpectedEOF) {
					offset = 0
					continue
				}
				return nil, offset
			}
		}
		chunk, rErr := io.ReadAll(io.LimitReader(rc, maxLiveTailReadBytes))
		cErr := rc.Close()
		if rErr != nil || cErr != nil || len(chunk) == 0 {
			return nil, offset
		}
		return chunk, offset
	}
	return nil, offset
}

func trimInvalidUTF8Suffix(b []byte) []byte {
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return b
}

type jobLiveTrackerConfig struct {
	jobID            string
	resultsRoot      string
	seenRunDirs      map[string]struct{}
	record           map[string]any
	recordMu         *sync.Mutex
	rollingResources *[]map[string]any
}

type queuedLiveEvent struct {
	eventType string
	payload   map[string]any
}

func appendBoundedLiveEvent(queue []queuedLiveEvent, item queuedLiveEvent) []queuedLiveEvent {
	if len(queue) < maxLiveCoalesceQueue {
		return append(queue, item)
	}
	if item.eventType == "memory_sample" {
		return queue
	}
	dropIdx := -1
	for i, existing := range queue {
		if existing.eventType == "memory_sample" {
			dropIdx = i
			break
		}
	}
	if dropIdx < 0 {
		for i, existing := range queue {
			if existing.eventType != "run_created" {
				dropIdx = i
				break
			}
		}
	}
	if dropIdx < 0 {
		dropIdx = 0
	}
	copy(queue[dropIdx:], queue[dropIdx+1:])
	queue[len(queue)-1] = item
	return queue
}

// startJobLiveTracker wires an in-process LiveEventEmitter callback to live job progress
// and resource telemetry updates. Once live events stream in-process, the fallback disk
// tail ticker is stopped completely (zero 250ms events.jsonl/memory.jsonl polling); if
// an execution path emits no live callbacks, the fallback poll protects progress visibility.
func (m *JobManager) startJobLiveTracker(cfg jobLiveTrackerConfig) (*evidence.LiveEventEmitter, func()) {
	var (
		queueMu      sync.Mutex
		queue        []queuedLiveEvent
		hasLive      bool
		lastEventSeq int
		lastMemSeq   int
		tailer       *liveRunTailer
	)
	notifyCh := make(chan struct{}, 1)
	signalNotify := func() {
		select {
		case notifyCh <- struct{}{}:
		default:
		}
	}

	emitter := evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		switch eventType {
		case "run_created", "trial_event", "memory_sample":
		default:
			return
		}
		queueMu.Lock()
		hasLive = true
		queue = appendBoundedLiveEvent(queue, queuedLiveEvent{eventType: eventType, payload: payload})
		queueMu.Unlock()
		signalNotify()
	})
	emitter.SetWorkerMode(true)

	publishUpdate := func(activeTailer *liveRunTailer, prog map[string]any, pts []map[string]any) {
		cfg.recordMu.Lock()
		if len(pts) > 0 && cfg.rollingResources != nil {
			*cfg.rollingResources = appendRollingResources(*cfg.rollingResources, pts)
		}
		cfg.record["progress"] = prog
		if cfg.rollingResources != nil {
			cfg.record["resources"] = *cfg.rollingResources
		}
		_ = m.saveJobRecord(cfg.jobID, cfg.record)
		cfg.recordMu.Unlock()
		m.emitJobEvent(remote.EventJobProgress, map[string]any{
			"job_id":    cfg.jobID,
			"task_id":   cfg.jobID,
			"run_id":    activeTailer.runID,
			"progress":  prog,
			"resources": pts,
		})
	}

	switchTailer := func(runDir string) {
		if runDir == "" {
			return
		}
		if tailer != nil && tailer.runDir == runDir {
			return
		}
		tailer = newLiveRunTailer(runDir)
		lastEventSeq = 0
		lastMemSeq = 0
		cfg.recordMu.Lock()
		if cfg.seenRunDirs != nil {
			cfg.seenRunDirs[runDir] = struct{}{}
		}
		cfg.record["run_id"] = filepath.Base(runDir)
		cfg.record["run_path"] = runDir
		cfg.recordMu.Unlock()
	}

	flushLiveBatches := func(items []queuedLiveEvent) {
		var (
			evBatch  []map[string]any
			memBatch []map[string]any
		)
		applyPending := func() {
			if tailer == nil || (len(evBatch) == 0 && len(memBatch) == 0) {
				evBatch = nil
				memBatch = nil
				return
			}
			changed, prog, pts := tailer.applyLiveBatch(evBatch, memBatch)
			evBatch = nil
			memBatch = nil
			if changed {
				publishUpdate(tailer, prog, pts)
			}
		}

		for _, item := range items {
			switch item.eventType {
			case "run_created":
				if rp := stringField(item.payload, "run_path"); rp != "" {
					applyPending()
					switchTailer(rp)
				}
			case "trial_event":
				row, ok := item.payload["row"].(map[string]any)
				if !ok {
					continue
				}
				if tailer == nil && cfg.resultsRoot != "" {
					if found := discoverLatestRunDir(cfg.resultsRoot, cfg.seenRunDirs); found != "" {
						switchTailer(found)
					}
				}
				if tailer == nil {
					continue
				}
				if seq, okSeq := jsonNumberInt(row["seq"]); okSeq && seq > 0 {
					if seq <= lastEventSeq {
						continue
					}
					lastEventSeq = seq
				}
				evBatch = append(evBatch, row)
			case "memory_sample":
				row, ok := item.payload["row"].(map[string]any)
				if !ok {
					continue
				}
				if tailer == nil && cfg.resultsRoot != "" {
					if found := discoverLatestRunDir(cfg.resultsRoot, cfg.seenRunDirs); found != "" {
						switchTailer(found)
					}
				}
				if tailer == nil {
					continue
				}
				if seq, okSeq := jsonNumberInt(row["seq"]); okSeq && seq > 0 {
					if seq <= lastMemSeq {
						continue
					}
					lastMemSeq = seq
				}
				memBatch = append(memBatch, row)
			}
		}
		applyPending()
	}

	flushOnce := func(allowFallbackPoll bool) bool {
		queueMu.Lock()
		items := queue
		queue = nil
		streamActive := hasLive
		queueMu.Unlock()

		if len(items) > 0 {
			flushLiveBatches(items)
			return streamActive
		}
		if streamActive || !allowFallbackPoll {
			return streamActive
		}
		if tailer == nil && cfg.resultsRoot != "" {
			if found := discoverLatestRunDir(cfg.resultsRoot, cfg.seenRunDirs); found != "" {
				switchTailer(found)
			}
		}
		if tailer == nil {
			return false
		}
		if changed, prog, pts := tailer.poll(); changed {
			publishUpdate(tailer, prog, pts)
		}
		return false
	}

	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		fallbackTicker := time.NewTicker(liveTailInterval)
		defer fallbackTicker.Stop()
		fallbackCh := fallbackTicker.C

		var (
			coalesceTimer *time.Timer
			coalesceCh    <-chan time.Time
			lastFlush     time.Time
		)
		stopCoalesce := func() {
			if coalesceTimer != nil {
				if !coalesceTimer.Stop() {
					select {
					case <-coalesceTimer.C:
					default:
					}
				}
				coalesceTimer = nil
				coalesceCh = nil
			}
		}
		defer stopCoalesce()

		for {
			select {
			case <-stopCh:
				return
			case <-notifyCh:
				if fallbackCh != nil {
					fallbackTicker.Stop()
					fallbackCh = nil
				}
				if lastFlush.IsZero() || time.Since(lastFlush) >= liveCoalesceInterval {
					stopCoalesce()
					flushOnce(false)
					lastFlush = time.Now()
				} else if coalesceTimer == nil {
					coalesceTimer = time.NewTimer(liveCoalesceInterval - time.Since(lastFlush))
					coalesceCh = coalesceTimer.C
				}
			case <-coalesceCh:
				coalesceTimer = nil
				coalesceCh = nil
				flushOnce(false)
				lastFlush = time.Now()
			case <-fallbackCh:
				if flushOnce(true) && fallbackCh != nil {
					fallbackTicker.Stop()
					fallbackCh = nil
				}
			}
		}
	}()

	var stopOnce sync.Once
	return emitter, func() {
		stopOnce.Do(func() {
			close(stopCh)
			<-doneCh
			flushOnce(false)
		})
	}
}
