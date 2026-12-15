package runtime

import (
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
	nextBlockIdx   int
	firstContentNS any
	firstAnswerNS  any
	lastTS         int64

	reasoning strings.Builder

	hasUsage          bool
	turnHasUsage      bool
	turnHasPrompt     bool
	turnPromptTokens  int64
	turnCompTokens    int64
	totalPromptTokens int64
	hasPromptTokens   bool
	totalCompTokens   int64
	usageSource       any
	usageScope        any

	turnHasTimings     bool
	turnTimingsData    map[string]any
	hasTimings         bool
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

func newOSOpsEpisodeEmitter(store *evidence.TrialJournal, phase, key string, onFirstArrival func()) *osOpsEpisodeEmitter {
	return &osOpsEpisodeEmitter{
		store:          store,
		phase:          phase,
		key:            key,
		onFirstArrival: onFirstArrival,
	}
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
	e.turnHasTimings = false
	e.turnTimingsData = nil
	return func(kind string, data map[string]any, ts int64) error {
		switch kind {
		case "finish", "protocol_end", "content":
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
			if e.emittedHTTP {
				return nil
			}
			e.emittedHTTP = true
			if code, ok := strictInt64(data["status_code"]); ok {
				e.httpStatusCode = code
			}
			e.noteTS(ts)
			return appendJournalEvent(e.store, kind, e.phase, e.key, data, &ts)
		case "block_arrived":
			e.nextBlockIdx++
			ch := asString(data["channel"])
			if e.firstContentNS == nil {
				e.firstContentNS = ts
			}
			if ch == "content" && e.firstAnswerNS == nil {
				e.firstAnswerNS = ts
			}
			e.noteTS(ts)
			evData := map[string]any{"index": e.nextBlockIdx, "channel": ch}
			return appendJournalEvent(e.store, kind, e.phase, e.key, evData, &ts)
		case "reasoning":
			txt := asString(data["text"])
			e.reasoning.WriteString(txt)
			e.noteTS(ts)
			return appendJournalEvent(e.store, kind, e.phase, e.key, map[string]any{"text": txt}, &ts)
		case "usage":
			e.observeUsage(data)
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
	}
	if src := data["source"]; src != nil {
		e.usageSource = src
	}
	if sc := data["scope"]; sc != nil {
		e.usageScope = sc
	}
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

// commitTurn folds the current turn's final usage and engine_timings into the
// episode totals exactly once, preventing duplicate per-turn emissions from doubling counts.
func (e *osOpsEpisodeEmitter) commitTurn(term map[string]any) {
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
	}
	if e.turnHasPrompt {
		e.totalPromptTokens += e.turnPromptTokens
		e.hasPromptTokens = true
	}
	e.turnHasUsage = false
	e.turnHasPrompt = false
	e.turnPromptTokens = 0
	e.turnCompTokens = 0

	if e.turnHasTimings && e.turnTimingsData != nil {
		e.mergeTurnTimings(e.turnTimingsData)
	}
	e.turnHasTimings = false
	e.turnTimingsData = nil
}

func (e *osOpsEpisodeEmitter) mergeTurnTimings(data map[string]any) {
	e.hasTimings = true
	if data["missing_reason"] != nil {
		e.timingsInvalid = true
		e.timingsRawInvalid = data
		return
	}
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
	if !e.hasTimings || !e.emittedArrival {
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

func (e *osOpsEpisodeEmitter) buildUsagePayload() map[string]any {
	if !e.hasUsage {
		return nil
	}
	src := e.usageSource
	if asString(src) == "" {
		src = "response_usage"
	}
	var pt any
	if e.hasPromptTokens {
		pt = e.totalPromptTokens
	}
	return map[string]any{
		"completion_tokens": e.totalCompTokens,
		"prompt_tokens":     pt,
		"source":            src,
		"scope":             e.usageScope,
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

// emitCompletedClose writes the single episode content, aggregated usage, finish,
// aggregated final engine_timings (after finish), and protocol_end events.
func (e *osOpsEpisodeEmitter) emitCompletedClose(now, sendNS int64, content, rawFinish string) (int64, error) {
	ts := e.clampTS(now, sendNS)
	if content != "" {
		if err := appendJournalEvent(e.store, "content", e.phase, e.key, map[string]any{"text": content}, &ts); err != nil {
			return ts, err
		}
	}
	if usage := e.buildUsagePayload(); usage != nil {
		if err := appendJournalEvent(e.store, "usage", e.phase, e.key, usage, &ts); err != nil {
			return ts, err
		}
	}
	if err := appendJournalEvent(e.store, "finish", e.phase, e.key, map[string]any{"raw_finish_reason": rawFinish}, &ts); err != nil {
		return ts, err
	}
	if rec := e.buildAggregatedTimings(); rec != nil {
		if err := appendJournalEvent(e.store, "engine_timings", e.phase, e.key, rec, &ts); err != nil {
			return ts, err
		}
	}
	if err := appendJournalEvent(e.store, "protocol_end", e.phase, e.key, map[string]any{}, &ts); err != nil {
		return ts, err
	}
	e.noteTS(ts)
	return ts, nil
}

// emitFailedClose aligns protocol events for a failed episode while respecting
// the HTTP-error rule (no payload events after a non-200 HTTP response).
func (e *osOpsEpisodeEmitter) emitFailedClose(now, sendNS int64, content string, rawFinish any) (int64, string, bool, error) {
	ts := e.clampTS(now, sendNS)
	if e.emittedHTTP && e.httpStatusCode != 200 {
		return ts, "", false, nil
	}
	if content != "" {
		if err := appendJournalEvent(e.store, "content", e.phase, e.key, map[string]any{"text": content}, &ts); err != nil {
			return ts, content, e.hasUsage, err
		}
	}
	if usage := e.buildUsagePayload(); usage != nil {
		if err := appendJournalEvent(e.store, "usage", e.phase, e.key, usage, &ts); err != nil {
			return ts, content, e.hasUsage, err
		}
	}
	if fr := asString(rawFinish); fr != "" {
		if err := appendJournalEvent(e.store, "finish", e.phase, e.key, map[string]any{"raw_finish_reason": fr}, &ts); err != nil {
			return ts, content, e.hasUsage, err
		}
	}
	e.noteTS(ts)
	return ts, content, e.hasUsage, nil
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}
