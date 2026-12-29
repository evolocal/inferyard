package inferyard

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"inferyard/internal/agentbench"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/proxy"
)

type strictField struct {
	name, tag string
	opt       bool
	typ       reflect.Type
}

var (
	rawMsgType          = reflect.TypeOf(json.RawMessage{})
	errInvalidShape     = errors.New("invalid JSON shape")
	errAgentResult      = errors.New("invalid agent interaction result")
	errStudioReport     = errors.New("invalid studio report")
	fieldCache          sync.Map
	studioBackends      = []string{"cpu", "cuda", "hip", "metal"}
	studioStates        = []string{"completed", "failed", "cancelled", "invalid", "not_executed"}
	studioQualities     = []string{"pass", "fail", "unscorable", "not_applicable", "not_scored"}
	studioSVGStatus     = []string{"ok", "not_found", "malformed", "too_large"}
	studioCategories    = []string{"instruction", "extraction", "qa", "math", "classification", "structured", "os_windows", "os_linux", "os_macos", "vision_ocr", "vision_chart", "vision_struct", "vision_spatial", "vision_dev_multi"}
	agentProtocolModes  = []proxy.ProtocolMode{proxy.ProtocolModeNativeChat, proxy.ProtocolModeNativeResponses, proxy.ProtocolModeResponsesToChatBridge}
	agentPrefillSources = []string{agentbench.PrefillSourceEngine, agentbench.PrefillSourceClientTTFT}
	agentCalSources     = []string{agentbench.CalibrationSourceTokenize, agentbench.CalibrationSourceChatProbe, agentbench.CalibrationSourceHeuristic}
	agentCompStatuses   = []string{
		agentbench.CompletionStatusCompleted, agentbench.CompletionStatusTaskFailed, agentbench.CompletionStatusToolProtocolError,
		agentbench.CompletionStatusContextOverflow, agentbench.CompletionStatusTimeout, agentbench.CompletionStatusCancelled, agentbench.CompletionStatusEngineError,
	}
)

func hasTag(tag, flag string) bool { return strings.Contains(","+tag+",", ","+flag+",") }

func parseStrictObj(raw []byte) ([]byte, map[string]any, error) {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || data[0] != '{' {
		return nil, nil, errors.New("stdout must be one JSON object")
	}
	if !utf8.Valid(data) {
		return nil, nil, errors.New("invalid UTF-8")
	}
	val, err := canonicaljson.ParseStrict(data)
	if err != nil {
		if m := err.Error(); strings.Contains(m, "duplicate JSON object key") {
			return nil, nil, errors.New("duplicate JSON key")
		} else if strings.Contains(m, "trailing data") {
			return nil, nil, errors.New("trailing JSON")
		}
		return nil, nil, err
	}
	if obj, ok := val.(map[string]any); ok {
		return data, obj, nil
	}
	return nil, nil, errors.New("stdout must be one JSON object")
}

func decodeStrictParsed(data []byte, obj, dst any) error {
	if t := reflect.TypeOf(dst); t == nil || t.Kind() != reflect.Pointer || !strictValue(obj, t.Elem(), "") || json.Unmarshal(data, dst) != nil {
		return errInvalidShape
	}
	return nil
}

func cachedFields(typ reflect.Type) []strictField {
	if c, ok := fieldCache.Load(typ); ok {
		return c.([]strictField)
	}
	var fields []strictField
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for i := range t.NumField() {
			if f := t.Field(i); f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("json") == "" {
				walk(f.Type)
			} else if name, opt, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
				st := strings.ReplaceAll(f.Tag.Get("strict"), " ", "")
				fields = append(fields, strictField{name, st, opt == "omitempty" || hasTag(st, "opt"), f.Type})
			}
		}
	}
	walk(typ)
	actual, _ := fieldCache.LoadOrStore(typ, fields)
	return actual.([]strictField)
}

func strictValue(v any, typ reflect.Type, tag string) bool {
	if typ == rawMsgType || (typ.Kind() == reflect.Interface && typ.NumMethod() == 0) {
		return (!hasTag(tag, "nonnull") || v != nil) && (typ == rawMsgType || strictAnyValue(v))
	}
	if typ.Kind() == reflect.Pointer {
		return (v == nil && !hasTag(tag, "nonnull")) || (v != nil && strictValue(v, typ.Elem(), tag))
	}
	if v == nil {
		return (typ.Kind() == reflect.Slice || typ.Kind() == reflect.Map) && hasTag(tag, "nullable")
	}
	switch typ.Kind() {
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok {
			return false
		}
		matched := 0
		for _, f := range cachedFields(typ) {
			if fv, exists := m[f.name]; !exists {
				if !f.opt {
					return false
				}
			} else if !strictValue(fv, f.typ, f.tag) {
				return false
			} else {
				matched++
			}
		}
		return matched == len(m)
	case reflect.Slice:
		arr, ok := v.([]any)
		return ok && (!hasTag(tag, "nonempty") || len(arr) > 0) && !slices.ContainsFunc(arr, func(e any) bool { return !strictValue(e, typ.Elem(), tag) })
	case reflect.Map:
		m, ok := v.(map[string]any)
		for _, mv := range m {
			if !strictValue(mv, typ.Elem(), tag) {
				return false
			}
		}
		return ok
	case reflect.String:
		s, ok := v.(string)
		return ok && ((hasTag(tag, "trim") && strings.TrimSpace(s) != "") || (!hasTag(tag, "trim") && (hasTag(tag, "empty") || s != "")))
	case reflect.Bool:
		_, ok := v.(bool)
		return ok
	case reflect.Int, reflect.Int64:
		num, ok := v.(json.Number)
		n, err := num.Int64()
		return ok && err == nil && (n >= 1 || (!hasTag(tag, "pos") && n >= 0))
	case reflect.Float64:
		f, ok := v.(float64)
		if !ok {
			num, okNum := v.(json.Number)
			var err error
			f, err = num.Float64()
			ok = okNum && err == nil
		}
		return ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0
	}
	return false
}

func ParseAssetScan(raw []byte) (AssetScan, error) {
	if data, obj, err := parseStrictObj(raw); err == nil {
		if _, hasDef := obj["definition"]; !hasDef {
			var env struct{ Details json.RawMessage }
			if dObj, ok := obj["details"].(map[string]any); ok && obj["command"] == "assets scan" && obj["status"] == "scanned" && obj["completeness"] == "complete" && json.Unmarshal(data, &env) == nil {
				data, obj = bytes.TrimSpace(env.Details), dObj
			} else {
				return AssetScan{}, errors.New("invalid asset scan result")
			}
		}
		var out AssetScan
		if decodeStrictParsed(data, obj, &out) == nil && out.Validate() == nil {
			return out, nil
		}
	}
	return AssetScan{}, errors.New("invalid asset scan result")
}

func ParseServePlan(raw []byte) (plan ServePlan, err error) {
	data, obj, err := parseStrictObj(raw)
	if err != nil {
		return plan, err
	}
	if decodeStrictParsed(data, obj, &plan) != nil {
		return ServePlan{}, errors.New("invalid serve plan fields")
	}
	return plan, plan.Validate()
}

var (
	agentReadableTopKeys = []string{
		"schema_version", "kind", "read_state", "profile", "suite", "run_id", "started_at", "finished_at",
		"manifest_sha256", "sealed", "model", "engine", "agent", "scenario", "calibration",
		"metrics", "turns_summary", "verification", "resources", "execution",
	}
	agentErrorTopKeys = []string{"schema_version", "kind", "read_state", "error"}
)

func exactKeys(obj map[string]any, want []string) bool {
	if len(obj) != len(want) {
		return false
	}
	for _, k := range want {
		if _, ok := obj[k]; !ok {
			return false
		}
	}
	return true
}

func isLowerHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range 64 {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func validNullableSHA256(p *string) bool {
	return p == nil || isLowerHexSHA256(*p)
}

func isAgentID(s string) bool {
	if len(s) == 0 || len(s) > 32 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) && (i == 0 || (c != '.' && c != '_' && c != '-')) {
			return false
		}
	}
	return true
}

func validNullIntRange(p *int64, lo, hi int64) bool {
	return p == nil || (*p >= lo && (hi < 0 || *p <= hi))
}

func validNullFloatRange(p *float64, lo float64, strictLo bool, hi float64) bool {
	if p == nil {
		return true
	}
	v := *p
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return false
	}
	if strictLo {
		return v > lo && v <= hi
	}
	return v >= lo && v <= hi
}

func validNullNonEmptyString(p *string) bool {
	return p == nil || *p != ""
}

func ParseAgentInteractionResult(raw []byte) (out AgentInteractionResult, err error) {
	data, obj, err := parseStrictObj(raw)
	if err != nil {
		return AgentInteractionResult{}, errAgentResult
	}
	rs, _ := obj["read_state"].(string)
	switch rs {
	case agentbench.ReadStateError:
		if !exactKeys(obj, agentErrorTopKeys) {
			return AgentInteractionResult{}, errAgentResult
		}
		errObj, ok := obj["error"].(map[string]any)
		if !ok || !exactKeys(errObj, []string{"code", "source_path"}) {
			return AgentInteractionResult{}, errAgentResult
		}
		if json.Unmarshal(data, &out) != nil || out.SchemaVersion != agentbench.SchemaVersion ||
			out.Kind != AgentInteractionResultKind || out.ReadState != agentbench.ReadStateError ||
			out.Error == nil || out.Error.Code == "" || !validNullNonEmptyString(out.Error.SourcePath) {
			return AgentInteractionResult{}, errAgentResult
		}
		return out, nil
	case agentbench.ReadStateReadable:
		if !exactKeys(obj, agentReadableTopKeys) {
			return AgentInteractionResult{}, errAgentResult
		}
		if !validAgentReadableShapes(obj) || json.Unmarshal(data, &out) != nil || !validAgentReadableSemantics(out) {
			return AgentInteractionResult{}, errAgentResult
		}
		return out, nil
	default:
		return AgentInteractionResult{}, errAgentResult
	}
}

func validAgentReadableShapes(obj map[string]any) bool {
	sub := func(key string, keys []string) (map[string]any, bool) {
		m, ok := obj[key].(map[string]any)
		return m, ok && exactKeys(m, keys)
	}
	if _, ok := sub("model", []string{"display_name", "served_model"}); !ok {
		return false
	}
	if _, ok := sub("engine", []string{"adapter", "release", "base_url"}); !ok {
		return false
	}
	if _, ok := sub("agent", []string{"id", "display_name", "version", "binary_sha256", "protocol_mode", "protocol_modes_observed"}); !ok {
		return false
	}
	if _, ok := sub("scenario", []string{"id", "version", "context_tier", "target_start_tokens", "target_max_tokens", "sweet_spot_min_peak_tokens"}); !ok {
		return false
	}
	if _, ok := sub("calibration", []string{"source", "sample_bytes", "sample_tokens", "bytes_per_token", "driver_base_overhead_bytes", "seed_prompt_bytes"}); !ok {
		return false
	}
	metricsObj, ok := sub("metrics", []string{
		"agent_id", "agent_version", "protocol_mode", "scenario_id", "context_tier",
		"actual_context_min_tokens", "actual_context_median_tokens", "actual_context_max_tokens",
		"sweet_spot_reached", "cold_prefill_tps", "cold_ttft_s", "prefill_source",
		"warm_ttft_p50_ms", "warm_ttft_p95_ms", "incremental_prefill_tps",
		"cache_hit_rate", "agent_prefix_stability", "decode_tps_median", "decode_curve",
		"primary_turns", "total_tool_calls", "valid_tool_call_rate", "protocol_errors",
		"compaction_count", "completion_status", "wall_time_s", "model_time_s", "agent_overhead_s",
	})
	if !ok {
		return false
	}
	curveRaw, ok := metricsObj["decode_curve"].([]any)
	if !ok || len(curveRaw) > 12 {
		return false
	}
	for _, pt := range curveRaw {
		pm, ok := pt.(map[string]any)
		if !ok || !exactKeys(pm, []string{"bucket", "min_tokens", "max_tokens", "turns", "decode_tps_median", "warm_ttft_median_ms"}) {
			return false
		}
	}
	if _, ok := sub("turns_summary", []string{
		"total_requests", "primary_turns", "auxiliary_turns", "compaction_turns", "http_errors",
		"total_prompt_tokens", "total_cached_tokens", "total_completion_tokens", "total_reasoning_tokens",
		"decode_tps_p50", "decode_tps_p95", "decode_tps_min", "decode_tps_max", "first_answer_ttft_p50_ms",
	}); !ok {
		return false
	}
	verifObj, ok := sub("verification", []string{"passed", "passed_count", "total_count", "score", "assertions", "diff_sha256", "diff_bytes"})
	if !ok {
		return false
	}
	assertRaw, ok := verifObj["assertions"].([]any)
	if !ok {
		return false
	}
	for _, a := range assertRaw {
		am, ok := a.(map[string]any)
		if !ok || !exactKeys(am, []string{"id", "passed", "message"}) {
			return false
		}
	}
	if _, ok := sub("resources", []string{"samples_count", "peak_rss_bytes", "peak_vram_bytes", "min_mem_available_bytes"}); !ok {
		return false
	}
	if _, ok := sub("execution", []string{"driver_exit_code", "timed_out", "cancelled", "stop_reason", "error_message", "session_id"}); !ok {
		return false
	}
	return true
}

func validAgentReadableSemantics(v AgentInteractionResult) bool {
	if v.SchemaVersion != agentbench.SchemaVersion || v.Kind != AgentInteractionResultKind || v.ReadState != agentbench.ReadStateReadable ||
		v.Profile != AgentInteractionProfileID || v.Suite != AgentInteractionSuiteID || !isStudioID(v.RunID) ||
		v.StartedAt == "" || v.FinishedAt == "" || !validNullableSHA256(v.ManifestSHA256) ||
		v.Model == nil || v.Engine == nil || v.Agent == nil || v.Scenario == nil || v.Calibration == nil ||
		v.Metrics == nil || v.TurnsSummary == nil || v.Verification == nil || v.Resources == nil || v.Execution == nil {
		return false
	}
	if v.Model.DisplayName == "" || v.Model.ServedModel == "" ||
		v.Engine.Adapter == "" || v.Engine.Release == "" || v.Engine.BaseURL == "" {
		return false
	}
	if !isAgentID(v.Agent.ID) || v.Agent.DisplayName == "" || v.Agent.Version == "" || len(v.Agent.Version) > 64 ||
		!validNullableSHA256(v.Agent.BinarySHA256) || !slices.Contains(agentProtocolModes, v.Agent.ProtocolMode) {
		return false
	}
	for _, pm := range v.Agent.ProtocolModesObserved {
		if !slices.Contains(agentProtocolModes, pm) {
			return false
		}
	}
	sc := v.Scenario
	if sc.ID == "" || len(sc.ID) > 128 || sc.Version == "" ||
		sc.ContextTier < 1 || sc.ContextTier > 10_000_000 ||
		sc.TargetStartTokens < 1 || sc.TargetStartTokens > 10_000_000 ||
		sc.TargetMaxTokens < 1 || sc.TargetMaxTokens > 10_000_000 ||
		sc.SweetSpotMinPeakTokens < 1 || sc.SweetSpotMinPeakTokens > 10_000_000 {
		return false
	}
	cal := v.Calibration
	if !slices.Contains(agentCalSources, cal.Source) || cal.SampleBytes < 0 || !validNullIntRange(cal.SampleTokens, 0, -1) ||
		math.IsNaN(cal.BytesPerToken) || math.IsInf(cal.BytesPerToken, 0) || cal.BytesPerToken <= 0 ||
		cal.DriverBaseOverheadBytes < 0 || cal.SeedPromptBytes < 0 {
		return false
	}
	m := v.Metrics
	if !isAgentID(m.AgentID) || m.AgentVersion == "" || len(m.AgentVersion) > 64 ||
		!slices.Contains(agentProtocolModes, m.ProtocolMode) ||
		m.ScenarioID == "" || len(m.ScenarioID) > 128 || m.ContextTier < 1 || m.ContextTier > 10_000_000 ||
		!validNullIntRange(m.ActualContextMinTokens, 0, 10_000_000) ||
		!validNullIntRange(m.ActualContextMedianTokens, 0, 10_000_000) ||
		!validNullIntRange(m.ActualContextMaxTokens, 0, 10_000_000) ||
		!validNullFloatRange(m.ColdPrefillTPS, 0, true, 10_000_000) ||
		!validNullFloatRange(m.ColdTTFTS, 0, false, 604_800) ||
		(m.PrefillSource != nil && !slices.Contains(agentPrefillSources, *m.PrefillSource)) ||
		!validNullFloatRange(m.WarmTTFTP50MS, 0, false, 86_400_000) ||
		!validNullFloatRange(m.WarmTTFTP95MS, 0, false, 86_400_000) ||
		!validNullFloatRange(m.IncrementalPrefillTPS, 0, true, 10_000_000) ||
		!validNullFloatRange(m.CacheHitRate, 0, false, 1) ||
		!validNullFloatRange(m.AgentPrefixStability, 0, false, 1) ||
		!validNullFloatRange(m.DecodeTPSMedian, 0, true, 100_000) ||
		m.PrimaryTurns < 0 || m.PrimaryTurns > 100_000 ||
		m.TotalToolCalls < 0 || m.TotalToolCalls > 1_000_000 ||
		!validNullFloatRange(m.ValidToolCallRate, 0, false, 1) ||
		m.ProtocolErrors < 0 || m.ProtocolErrors > 1_000_000 ||
		m.CompactionCount < 0 || m.CompactionCount > 100_000 ||
		!slices.Contains(agentCompStatuses, m.CompletionStatus) ||
		!validNullFloatRange(m.WallTimeS, 0, false, 604_800) ||
		!validNullFloatRange(m.ModelTimeS, 0, false, 604_800) ||
		!validNullFloatRange(m.AgentOverheadS, 0, false, 604_800) ||
		len(m.DecodeCurve) > 12 {
		return false
	}
	for _, pt := range m.DecodeCurve {
		if pt.Bucket == "" || len(pt.Bucket) > 32 ||
			pt.MinTokens < 0 || pt.MinTokens > 10_000_000 ||
			pt.MaxTokens < 0 || pt.MaxTokens > 10_000_000 ||
			pt.Turns < 1 || pt.Turns > 100_000 ||
			!validNullFloatRange(pt.DecodeTPSMedian, 0, true, 100_000) ||
			!validNullFloatRange(pt.WarmTTFTMedianMS, 0, false, 86_400_000) {
			return false
		}
	}
	ts := v.TurnsSummary
	if ts.TotalRequests < 0 || ts.PrimaryTurns < 0 || ts.AuxiliaryTurns < 0 || ts.CompactionTurns < 0 || ts.HTTPErrors < 0 ||
		!validNullIntRange(ts.TotalPromptTokens, 0, -1) || !validNullIntRange(ts.TotalCachedTokens, 0, -1) ||
		!validNullIntRange(ts.TotalCompletionTokens, 0, -1) || !validNullIntRange(ts.TotalReasoningTokens, 0, -1) ||
		!validNullFloatRange(ts.DecodeTPSP50, 0, true, 100_000) || !validNullFloatRange(ts.DecodeTPSP95, 0, true, 100_000) ||
		!validNullFloatRange(ts.DecodeTPSMin, 0, true, 100_000) || !validNullFloatRange(ts.DecodeTPSMax, 0, true, 100_000) ||
		!validNullFloatRange(ts.FirstAnswerTTFTP50MS, 0, false, 86_400_000) {
		return false
	}
	vf := v.Verification
	if vf.PassedCount < 0 || vf.TotalCount < 0 || vf.Score < 0 || vf.Score > 1 || math.IsNaN(vf.Score) ||
		!validNullableSHA256(vf.DiffSHA256) || vf.DiffBytes < 0 {
		return false
	}
	for _, a := range vf.Assertions {
		if a.ID == "" {
			return false
		}
	}
	res := v.Resources
	if res.SamplesCount < 0 || !validNullIntRange(res.PeakRSSBytes, 0, -1) ||
		!validNullIntRange(res.PeakVRAMBytes, 0, -1) || !validNullIntRange(res.MinMemAvailableBytes, 0, -1) {
		return false
	}
	ex := v.Execution
	return validNullNonEmptyString(ex.StopReason) && validNullNonEmptyString(ex.ErrorMessage) && validNullNonEmptyString(ex.SessionID)
}

func isStudioID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i := range len(s) {
		if c := s[i]; !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) && (i == 0 || (c != '_' && c != '.' && c != ':' && c != '-')) {
			return false
		}
	}
	return true
}

func ParseStudioReport(raw []byte) (rep StudioReport, err error) {
	data, rootObj, err := parseStrictObj(raw)
	if err != nil {
		if slices.Contains([]string{"stdout must be one JSON object", "invalid UTF-8", "duplicate JSON key", "trailing JSON"}, err.Error()) {
			return rep, err
		}
		return rep, errStudioReport
	}
	if decodeStrictParsed(data, rootObj, &rep) != nil || rep.SchemaVersion != StudioReportSchemaVersion || rep.Kind != StudioReportKind || len(rep.Runs) < 1 || len(rep.Runs) > 100 {
		return StudioReport{}, errStudioReport
	}
	rawRuns, _ := rootObj["runs"].([]any)
	seen := make(map[string]bool, len(rep.Runs))
	for i := range rep.Runs {
		run := &rep.Runs[i]
		if !isStudioID(run.Source.RunID) || seen[run.Source.RunID] {
			return StudioReport{}, errors.New("invalid or duplicate studio report run id")
		}
		seen[run.Source.RunID] = true
		if rawRun, _ := rawRuns[i].(map[string]any); validateStudioRun(run, rawRun) != nil {
			return StudioReport{}, validateStudioRun(run, rawRun)
		}
	}
	return rep, nil
}

func validateStudioRun(run *StudioRun, rawRun map[string]any) error {
	if !slices.Contains(studioBackends, run.Profile.Engine.Backend) || *run.Summary.CompletionRate.Numerator > *run.Summary.CompletionRate.Denominator {
		return errors.New("invalid studio report backend or completion rate")
	}
	for i := range run.Requests {
		if r := &run.Requests[i]; !isStudioID(r.CaseID) || !slices.Contains(studioStates, r.State) || (r.Quality != nil && !slices.Contains(studioQualities, *r.Quality)) {
			return errStudioReport
		}
	}
	d := &run.Dashboard
	seenCat, sumN, sumD, sumE := make(map[string]bool, len(d.Categories)), int64(0), int64(0), int64(0)
	for i := range d.Categories {
		if c := &d.Categories[i]; !slices.Contains(studioCategories, c.ID) || seenCat[c.ID] || *c.Rate.Numerator > *c.Rate.Denominator {
			return errStudioReport
		} else {
			seenCat[c.ID], sumN, sumD, sumE = true, sumN+*c.Rate.Numerator, sumD+*c.Rate.Denominator, sumE+*c.Rate.Excluded
		}
	}
	if *d.Quality.Numerator > *d.Quality.Denominator || (d.Quality.Reason == nil) != d.Quality.Complete || *d.Quality.Numerator != sumN || *d.Quality.Denominator != sumD || *d.Quality.Excluded != sumE {
		return errors.New("studio report quality must equal the sum of category counts")
	}
	if *d.Latency.SampleCount+*d.Latency.Excluded != int64(len(run.Requests)) || !validQuantiles(*d.Latency.SampleCount, d.Latency.Min, d.Latency.P50, d.Latency.P95, d.Latency.Max, false, nil, nil) {
		return errors.New("studio report latency quantiles not ordered or incomplete")
	}
	if (d.SampledPeakRSSBytes == nil) != (d.SampledPeakRSSReason != nil) || (d.SampledMinimumAvailableBytes == nil) != (d.MinimumAvailableReason != nil) || (d.SampledPeakGPUMemoryBytes != nil && d.SampledPeakGPUMemoryReason != nil) {
		return errors.New("studio report resource reason mismatch")
	}
	if tp := d.Throughput; tp != nil {
		rawDash, _ := rawRun["dashboard"].(map[string]any)
		rawTP, _ := rawDash["throughput"].(map[string]any)
		_, hv := rawTP["decode_tokens_per_second"]
		_, hr := rawTP["decode_tokens_per_second_reason"]
		if hv != hr {
			return errors.New("studio report decode speed and reason must appear together")
		}
		if (tp.RequestsPerSecond == nil) != (tp.RequestsPerSecondReason != nil) || (tp.OutputTokensPerSecond == nil) != (tp.OutputTokensPerSecondReason != nil) ||
			(tp.GoodputPerSecond == nil) != (tp.GoodputPerSecondReason != nil) || (hv && (tp.DecodeTokensPerSecond == nil) != (tp.DecodeTokensPerSecondReason != nil)) {
			return errStudioReport
		}
	}
	if iv := d.OutputBlockIntervals; iv != nil && !validQuantiles(iv.IntervalCount, iv.Min, iv.P50, iv.P95, iv.Max, true, iv.Reason, iv.P95Reason) {
		return errors.New("studio report interval quantiles not ordered or incomplete")
	}
	for i := range run.SVGOutputs {
		if it := &run.SVGOutputs[i]; !isStudioID(it.CaseID) || !slices.Contains(studioSVGStatus, it.Status) || (it.Status == "ok") != (it.SVG != nil) ||
			(it.Status == "ok" && (int64(len(*it.SVG)) != it.Bytes || it.Bytes > StudioMaxSVGBytes)) ||
			(it.Status == "not_found" && it.Bytes != 0) || (it.Status == "too_large" && it.Bytes <= StudioMaxSVGBytes) {
			return errStudioReport
		}
	}
	return nil
}

func validQuantiles(n int64, minV, p50, p95, maxV *float64, hasReasons bool, reason, p95Reason *string) bool {
	if hasReasons && ((n < 20 && (p95 != nil || p95Reason == nil || *p95Reason != "insufficient_samples")) || (n >= 20 && (p95 == nil || p95Reason != nil))) {
		return false
	}
	if n == 0 {
		return minV == nil && p50 == nil && p95 == nil && maxV == nil && (!hasReasons || reason != nil)
	}
	return minV != nil && p50 != nil && maxV != nil && (!hasReasons || reason == nil) && (hasReasons || (p95 == nil) == (n < 20)) &&
		*minV <= *p50 && *p50 <= *maxV && (p95 == nil || (*p50 <= *p95 && *p95 <= *maxV))
}
