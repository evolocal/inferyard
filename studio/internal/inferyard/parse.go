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

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
)

type strictField struct {
	name, tag string
	opt       bool
	typ       reflect.Type
}

var (
	rawMsgType       = reflect.TypeOf(json.RawMessage{})
	errInvalidShape  = errors.New("invalid JSON shape")
	errSpeedResult   = errors.New("invalid context speed result")
	errStudioReport  = errors.New("invalid studio report")
	fieldCache       sync.Map
	studioBackends   = []string{"cpu", "cuda", "hip", "metal"}
	studioStates     = []string{"completed", "failed", "cancelled", "invalid", "not_executed"}
	studioQualities  = []string{"pass", "fail", "unscorable", "not_applicable", "not_scored"}
	studioSVGStatus  = []string{"ok", "not_found", "malformed", "too_large"}
	studioCategories = []string{"instruction", "extraction", "qa", "math", "classification", "structured", "os_windows", "os_linux", "os_macos"}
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
	if typ == rawMsgType {
		return !hasTag(tag, "nonnull") || v != nil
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

func ParseContextSpeedDocument(raw []byte) (out ContextSpeedResult, err error) {
	if data, obj, e := parseStrictObj(raw); e != nil || decodeStrictParsed(data, obj, &out) != nil || !validSpeedDoc(out) {
		return ContextSpeedResult{}, errSpeedResult
	}
	return out, nil
}

func ParseContextSpeed(raw []byte, exitCode int) (out ContextSpeedResult, err error) {
	data, obj, err := parseStrictObj(raw)
	var env struct{ Details json.RawMessage }
	dObj, ok := obj["details"].(map[string]any)
	_, hasLim := obj["limitations"].([]any)
	if err != nil || !ok || !hasLim || len(obj) != 7 || obj["run_id"] != nil || obj["command"] != "speed-results" || json.Unmarshal(data, &env) != nil {
		return out, errSpeedResult
	}
	if dObj["read_state"] == "error" {
		var w struct {
			SchemaVersion int                     `json:"schema_version"`
			Error         analysis.SpeedReadError `json:"error"`
		}
		if dObj["kind"] != "context_speed_result.v1" || (exitCode != 2 && exitCode != 4) || obj["status"] != "error" || obj["completeness"] != "incomplete" || json.Unmarshal(env.Details, &w) != nil || w.SchemaVersion != 3 {
			return out, errSpeedResult
		}
		return ContextSpeedResult{SchemaVersion: 3, Kind: "context_speed_result.v1", ReadState: "error", ReadError: &w.Error}, nil
	}
	if evDir, _ := obj["evidence_dir"].(string); evDir == "" || decodeStrictParsed(env.Details, dObj, &out) != nil || !validSpeedDoc(out) ||
		(exitCode == 0 && (obj["status"] != "finished" || obj["completeness"] != "complete" || out.Execution.StopReason.Value == nil || *out.Execution.StopReason.Value != "plan_finished")) ||
		(exitCode == 3 && (obj["status"] != "partial" || obj["completeness"] != "incomplete")) || (exitCode != 0 && exitCode != 3) {
		return ContextSpeedResult{}, errSpeedResult
	}
	return out, nil
}

func validSpeedDoc(v ContextSpeedResult) bool {
	return v.SchemaVersion == 3 && v.Kind == "context_speed_result.v1" && v.ReadState == "readable" && v.Profile == "context-speed.v1" &&
		(v.Metadata.Engine.Adapter == "prism_llama_server_v1" || v.Metadata.Engine.Adapter == "local_openai_v1") && v.Metadata.Bundle.BundleID == ContextSpeedBundleID && v.Metadata.Bundle.Version == "2026.10.1" &&
		ValidContextSpeedContext(v.Metadata.SelectedContextTokens) && len(v.Samples) == ContextSpeedSamples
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
