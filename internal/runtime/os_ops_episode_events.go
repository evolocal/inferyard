package runtime

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"inferyard/internal/adapters"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

// osOpsEpisodeEmitter synthesizes a single-request-protocol-compliant event stream
// across multi-turn OS-ops tool-calling turns so evidence reduction, offline rescore,
// engine rate calculation, and verify remain strictly consistent without weakening
// single-request invariants.
type osOpsEpisodeEmitter struct {
	store          *evidence.TrialJournal
	phase          string
	key            string
	onFirstArrival func()

	emittedArrival bool
	emittedHTTP    bool
	httpStatusCode int64
	turnHTTPStatus int64
	blockIntervals *evidence.BlockIntervalCollector
	firstContentNS any
	firstAnswerNS  any
	lastTS         int64

	reasoning strings.Builder

	hasUsage                bool
	usageMissingTurn        bool
	promptTokensMissingTurn bool
	turnHasUsage            bool
	turnHasPrompt     bool
	turnPromptTokens  int64
	turnCompTokens    int64
	totalPromptTokens int64
	hasPromptTokens   bool
	totalCompTokens   int64
	usageSource       any
	usageScope        any

	turnLabUsage         map[string]any
	labUsageStarted      bool
	labUsageMissingTurn  bool
	labUsageTotals       [4]int64
	labUsageFieldMissing [4]bool
	labUsageFieldReason  [4]string

	turnHasTimings     bool
	turnTimingsData    map[string]any
	hasTimings         bool
	timingsMissingTurn bool
	timingsTurnCount   int
	timingsDecodeSteps int64
	timingsInvalid     bool
	timingsRawInvalid  map[string]any
	timingsDef         string
	timingsSpec        bool
	timingsCacheN      int64
	timingsPromptN     int64
	timingsPredN       int64
	timingsPromptMS    float64
	timingsPredMS      float64
	timingsHasPredPS   bool
	timingsHasPromptPS bool
}

func newOSOpsEpisodeEmitter(store *evidence.TrialJournal, phase, key string, streaming bool, onFirstArrival func()) *osOpsEpisodeEmitter {
	e := &osOpsEpisodeEmitter{
		store:          store,
		phase:          phase,
		key:            key,
		onFirstArrival: onFirstArrival,
	}
	if streaming {
		e.blockIntervals = evidence.NewBlockIntervalCollector()
	}
	return e
}

func (e *osOpsEpisodeEmitter) blockIntervalsSummary() map[string]any {
	if e.blockIntervals == nil {
		return nil
	}
	return e.blockIntervals.RequestSummary()
}

func (e *osOpsEpisodeEmitter) noteTS(ts int64) {
	if ts > e.lastTS {
		e.lastTS = ts
	}
}

func (e *osOpsEpisodeEmitter) turnEmit(turn int) adapters.EmitFunc {
	e.turnHasUsage = false
	e.turnHasPrompt = false
	e.turnPromptTokens = 0
	e.turnCompTokens = 0
	e.turnHTTPStatus = 0
	e.turnLabUsage = nil
	e.turnHasTimings = false
	e.turnTimingsData = nil
	return func(kind string, data map[string]any, ts int64) error {
		switch kind {
		case "finish", "protocol_end", "content", "block_arrived", "native_wire", "lab_wire":
			return nil
		case "arrival_capture":
			if e.emittedArrival {
				return nil
			}
			e.emittedArrival = true
			e.noteTS(ts)
			if err := appendJournalEvent(e.store, kind, e.phase, e.key, data, &ts); err != nil {
				return err
			}
			if turn == 1 && e.onFirstArrival != nil {
				e.onFirstArrival()
			}
			return nil
		case "http_response":
			code, hasCode := strictInt64(data["status_code"])
			if e.emittedHTTP {
				if hasCode && code != 200 {
					e.turnHTTPStatus = code
					e.noteTS(ts)
				}
				return nil
			}
			e.emittedHTTP = true
			if hasCode {
				e.httpStatusCode = code
			}
			e.noteTS(ts)
			return appendJournalEvent(e.store, kind, e.phase, e.key, data, &ts)
		case "reasoning":
			txt := asString(data["text"])
			e.reasoning.WriteString(txt)
			e.noteTS(ts)
			e.store.EmitLiveDelta("reasoning", e.phase, e.key, map[string]any{"text": txt}, ts)
			return nil
		case "usage":
			e.observeUsage(data)
			return nil
		case "lab_usage":
			e.observeLabUsage(data)
			return nil
		case "engine_timings":
			e.observeEngineTimings(data)
			return nil
		default:
			e.noteTS(ts)
			return appendJournalEvent(e.store, kind, e.phase, e.key, data, &ts)
		}
	}
}

func (e *osOpsEpisodeEmitter) observeUsage(data map[string]any) {
	if data == nil {
		return
	}
	// Adapters may emit usage more than once per turn (chunk update + stream close);
	// overwrite within the turn and commit once at turn end to avoid double-counting.
	if ct, ok := strictInt64(data["completion_tokens"]); ok {
		e.turnCompTokens = ct
		e.turnHasUsage = true
	}
	if pt, ok := strictInt64(data["prompt_tokens"]); ok {
		e.turnPromptTokens = pt
		e.turnHasPrompt = true
	} else {
		e.turnPromptTokens = 0
		e.turnHasPrompt = false
	}
	if src := data["source"]; src != nil {
		e.usageSource = src
	}
	if sc := data["scope"]; sc != nil {
		e.usageScope = sc
	}
}

var labUsageFieldKeys = [4]string{"prompt_tokens", "completion_tokens", "cached_tokens", "reasoning_tokens"}

func (e *osOpsEpisodeEmitter) observeLabUsage(data map[string]any) {
	if data == nil {
		return
	}
	cp := make(map[string]any, len(data))
	for k, v := range data {
		cp[k] = v
	}
	e.turnLabUsage = cp
}

func (e *osOpsEpisodeEmitter) observeEngineTimings(data map[string]any) {
	if data == nil {
		return
	}
	isFinal, _ := data["final"].(bool)
	if !isFinal {
		return
	}
	cp := make(map[string]any, len(data))
	for k, v := range data {
		cp[k] = v
	}
	e.turnHasTimings = true
	e.turnTimingsData = cp
}

// commitTurn folds the current turn's final usage, lab_usage, engine_timings, first-event
// timestamps, and block intervals into the episode totals exactly once. If any completed turn
// omits usage or timings, the corresponding episode-level metric stays null rather than publishing a partial total.
func (e *osOpsEpisodeEmitter) commitTurn(term map[string]any, turnState *adapters.ResponseState) {
	if term != nil {
		if e.firstContentNS == nil && term["t_first_content_ns"] != nil {
			e.firstContentNS = term["t_first_content_ns"]
		}
		if e.firstAnswerNS == nil && term["t_first_answer_ns"] != nil {
			e.firstAnswerNS = term["t_first_answer_ns"]
		}
		if ts, ok := strictInt64(term["t_terminal_ns"]); ok {
			e.noteTS(ts)
		}
	}
	if turnState != nil && turnState.BlockIntervals != nil {
		if e.blockIntervals != nil {
			e.blockIntervals.AppendTurn(turnState.BlockIntervals)
		}
		turnState.BlockIntervals.Reset()
	}
	if !e.turnHasUsage && term != nil {
		if ct, ok := strictInt64(term["completion_tokens"]); ok {
			e.observeUsage(map[string]any{
				"completion_tokens": ct,
				"source":            term["token_source"],
				"scope":             term["token_scope"],
			})
		}
	}
	if e.turnHasUsage {
		e.totalCompTokens += e.turnCompTokens
		e.hasUsage = true
		if e.turnHasPrompt {
			e.totalPromptTokens += e.turnPromptTokens
			e.hasPromptTokens = true
		} else {
			e.promptTokensMissingTurn = true
		}
	} else {
		e.usageMissingTurn = true
	}
	e.turnHasUsage = false
	e.turnHasPrompt = false
	e.turnPromptTokens = 0
	e.turnCompTokens = 0

	if e.turnLabUsage != nil {
		e.mergeTurnLabUsage(e.turnLabUsage)
	} else {
		e.labUsageMissingTurn = true
	}
	e.turnLabUsage = nil

	if e.turnHasTimings && e.turnTimingsData != nil {
		e.mergeTurnTimings(e.turnTimingsData)
	} else {
		e.timingsMissingTurn = true
	}
	e.turnHasTimings = false
	e.turnTimingsData = nil
}

func (e *osOpsEpisodeEmitter) mergeTurnLabUsage(data map[string]any) {
	e.labUsageStarted = true
	reasons, _ := data["usage_missing_reasons"].(map[string]any)
	for i, k := range labUsageFieldKeys {
		raw := data[k]
		if raw == nil {
			e.labUsageFieldMissing[i] = true
			if r := asString(reasons[k]); r != "" && e.labUsageFieldReason[i] == "" {
				e.labUsageFieldReason[i] = r
			}
			continue
		}
		if v, ok := strictInt64(raw); ok {
			e.labUsageTotals[i] += v
		} else {
			e.labUsageFieldMissing[i] = true
		}
	}
}

func (e *osOpsEpisodeEmitter) buildLabUsagePayload() map[string]any {
	if !e.labUsageStarted || e.labUsageMissingTurn {
		return nil
	}
	out := make(map[string]any, 5)
	reasons := make(map[string]any, 4)
	for i, k := range labUsageFieldKeys {
		if e.labUsageFieldMissing[i] {
			out[k] = nil
			reason := e.labUsageFieldReason[i]
			if reason == "" {
				reason = "not_reported"
			}
			reasons[k] = reason
		} else {
			out[k] = e.labUsageTotals[i]
			reasons[k] = nil
		}
	}
	out["usage_missing_reasons"] = reasons
	return out
}

func (e *osOpsEpisodeEmitter) mergeTurnTimings(data map[string]any) {
	e.hasTimings = true
	if data["missing_reason"] != nil {
		e.timingsInvalid = true
		e.timingsRawInvalid = data
		return
	}
	e.timingsTurnCount++
	if e.timingsDef == "" {
		e.timingsDef = asString(data["definition"])
	}
	if sp, _ := data["speculative"].(bool); sp {
		e.timingsSpec = true
	}
	if v, ok := strictInt64(data["cache_n"]); ok {
		e.timingsCacheN += v
	}
	if v, ok := strictInt64(data["prompt_n"]); ok {
		e.timingsPromptN += v
	}
	if v, ok := strictInt64(data["predicted_n"]); ok {
		e.timingsPredN += v
		if v > 1 {
			e.timingsDecodeSteps += v - 1
		}
	}
	if f, ok := toFloat64(data["prompt_ms"]); ok {
		e.timingsPromptMS += f
	}
	if f, ok := toFloat64(data["predicted_ms"]); ok {
		e.timingsPredMS += f
	}
	if _, ok := data["predicted_per_second"]; ok {
		e.timingsHasPredPS = true
	}
	if _, ok := data["prompt_per_second"]; ok {
		e.timingsHasPromptPS = true
	}
}

func (e *osOpsEpisodeEmitter) buildAggregatedTimings() map[string]any {
	if !e.hasTimings || !e.emittedArrival || e.timingsMissingTurn {
		return nil
	}
	if e.timingsInvalid && e.timingsRawInvalid != nil {
		return e.timingsRawInvalid
	}
	def := e.timingsDef
	if def == "" {
		def = timing.ServerDefinition
	}
	rec := map[string]any{
		"definition":     def,
		"final":          true,
		"speculative":    e.timingsSpec,
		"missing_reason": nil,
		"cache_n":        e.timingsCacheN,
		"prompt_n":       e.timingsPromptN,
		"predicted_n":    e.timingsPredN,
		"prompt_ms":      e.timingsPromptMS,
		"predicted_ms":   e.timingsPredMS,
	}
	if e.timingsTurnCount > 1 && def != timing.StrataDefinition && def != timing.OMLXDefinition {
		rec["decode_steps"] = e.timingsDecodeSteps
	}
	if e.timingsHasPredPS || def == timing.StrataDefinition || def == timing.OMLXDefinition {
		if e.timingsPredMS > 0 {
			rec["predicted_per_second"] = float64(e.timingsPredN) / (e.timingsPredMS / 1000.0)
		} else {
			rec["predicted_per_second"] = nil
		}
	}
	if e.timingsHasPromptPS || def == timing.OMLXDefinition {
		if e.timingsPromptMS > 0 {
			rec["prompt_per_second"] = float64(e.timingsPromptN) / (e.timingsPromptMS / 1000.0)
		} else {
			rec["prompt_per_second"] = nil
		}
	}
	return rec
}

func (e *osOpsEpisodeEmitter) effectiveUsage() (int64, bool, any, any) {
	if !e.hasUsage || e.usageMissingTurn {
		return 0, false, nil, nil
	}
	src := e.usageSource
	if asString(src) == "" {
		src = "response_usage"
	}
	return e.totalCompTokens, true, src, e.usageScope
}

func (e *osOpsEpisodeEmitter) buildUsagePayload() map[string]any {
	comp, ok, src, scope := e.effectiveUsage()
	if !ok {
		return nil
	}
	var pt any
	if e.hasPromptTokens && !e.promptTokensMissingTurn {
		pt = e.totalPromptTokens
	}
	return map[string]any{
		"completion_tokens": comp,
		"prompt_tokens":     pt,
		"source":            src,
		"scope":             scope,
	}
}

func (e *osOpsEpisodeEmitter) clampTS(now, sendNS int64) int64 {
	ts := now
	if ts < sendNS {
		ts = sendNS
	}
	if ts < e.lastTS {
		ts = e.lastTS
	}
	return ts
}

// emitCompletedClose writes aggregated usage, finish, aggregated final engine_timings
// (after finish), and protocol_end events (when finish reason is stop or length).
// Full content is recorded in request_finished.
func (e *osOpsEpisodeEmitter) emitCompletedClose(now, sendNS int64, rawFinish string) (int64, bool, error) {
	ts := e.clampTS(now, sendNS)
	if usage := e.buildUsagePayload(); usage != nil {
		if err := appendJournalEvent(e.store, "usage", e.phase, e.key, usage, &ts); err != nil {
			return ts, false, err
		}
	}
	if lu := e.buildLabUsagePayload(); lu != nil {
		if err := appendJournalEvent(e.store, "lab_usage", e.phase, e.key, lu, &ts); err != nil {
			return ts, false, err
		}
	}
	if err := appendJournalEvent(e.store, "finish", e.phase, e.key, map[string]any{"raw_finish_reason": rawFinish}, &ts); err != nil {
		return ts, false, err
	}
	if rec := e.buildAggregatedTimings(); rec != nil {
		if err := appendJournalEvent(e.store, "engine_timings", e.phase, e.key, rec, &ts); err != nil {
			return ts, false, err
		}
	}
	protoComplete := rawFinish == "stop" || rawFinish == "length"
	if protoComplete {
		if err := appendJournalEvent(e.store, "protocol_end", e.phase, e.key, map[string]any{}, &ts); err != nil {
			return ts, false, err
		}
	}
	e.noteTS(ts)
	return ts, protoComplete, nil
}

// emitFailedClose aligns protocol events for a failed episode while respecting
// the HTTP-error rule (no payload events after a non-200 HTTP response).
func (e *osOpsEpisodeEmitter) emitFailedClose(now, sendNS int64, content string, rawFinish any) (int64, string, bool, error) {
	ts := e.clampTS(now, sendNS)
	if e.emittedHTTP && e.httpStatusCode != 200 {
		return ts, "", false, nil
	}
	if usage := e.buildUsagePayload(); usage != nil {
		if err := appendJournalEvent(e.store, "usage", e.phase, e.key, usage, &ts); err != nil {
			return ts, content, false, err
		}
	}
	if lu := e.buildLabUsagePayload(); lu != nil {
		if err := appendJournalEvent(e.store, "lab_usage", e.phase, e.key, lu, &ts); err != nil {
			return ts, content, false, err
		}
	}
	if fr := asString(rawFinish); fr != "" {
		if err := appendJournalEvent(e.store, "finish", e.phase, e.key, map[string]any{"raw_finish_reason": fr}, &ts); err != nil {
			return ts, content, false, err
		}
	}
	e.noteTS(ts)
	_, ok, _, _ := e.effectiveUsage()
	return ts, content, ok, nil
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}
