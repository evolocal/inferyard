package analysis

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

const (
	SchemaVersion           = 3
	PowerPolicySource       = "macos.iokit.power-policy.v1"
	PowerPolicyLegacySource = "macos.pmset.power-policy.v1"
	PrismTemplateProfile    = "prism.adfffbe41.lexer_source.v1"
)

var ExecutionStates = []string{"completed", "failed", "invalid", "cancelled", "not_executed"}

type ContractError = bundles.ContractError
type EvidenceError struct{ Code string }

func (e *EvidenceError) Error() string { return e.Code }

type UnsupportedFormatError struct {
	Artifact  string
	Found     any
	Supported []any
}

func (e *UnsupportedFormatError) Error() string {
	return fmt.Sprintf("unsupported %s format: %v", e.Artifact, e.Found)
}

type ReadTrialOptions struct{ AllowUnsealed, Projection bool }

type TrialData struct {
	Root                                               string
	Run, Plan, Selection, Config, Bundle, Summary      map[string]any
	Manifest, Identity, EnvironmentStart, ServiceDrain map[string]any
	SourceRef                                          map[string]any
	Requests, Samples                                  []map[string]any
	EventsSHA256, ManifestSHA256                       string
	HasEventsSHA256, HasManifestSHA256, ManifestSealed bool
	Evidence                                           *evidence.TrialEvidence
	FirstEventUTC                                      any
}

func (d *TrialData) RawMap() map[string]any {
	var eventsSHA any
	if d.HasEventsSHA256 {
		eventsSHA = d.EventsSHA256
	}
	return map[string]any{
		"run": d.Run, "plan": d.Plan, "selection": d.Selection, "config": d.Config, "bundle": d.Bundle,
		"requests": nonNilMapSlice(d.Requests), "samples": nonNilMapSlice(d.Samples), "summary": d.Summary, "events_sha256": eventsSHA,
	}
}
func (d *TrialData) ComparisonMap() map[string]any {
	out := d.RawMap()
	out["identity"], out["environment_start"], out["first_event_utc"] = nonNilMap(d.Identity), nonNilMap(d.EnvironmentStart), d.FirstEventUTC
	return out
}

type RunVerifyResult struct {
	ExitCode             int
	Status, Completeness string
	Limitations          []string
	Details              map[string]any
}

func (r RunVerifyResult) CommandPayload() map[string]any {
	return map[string]any{"command": "verify", "status": r.Status, "completeness": r.Completeness, "run_id": nil, "evidence_dir": nil, "limitations": nonNilStrs(r.Limitations), "details": r.Details}
}

func VerifyRun(root string) (RunVerifyResult, error) {
	data, err := ReadTrial(root, ReadTrialOptions{AllowUnsealed: true})
	if err != nil {
		return RunVerifyResult{}, err
	}
	sealed, integrity, status, exitCode := data.Manifest != nil, "unsealed", "partial", 3
	if sealed {
		integrity, status, exitCode = "sealed", "verified", 0
	}
	comp := asString(data.Summary["completeness"])
	return RunVerifyResult{
		ExitCode: exitCode, Status: status, Completeness: comp, Limitations: []string{},
		Details: map[string]any{
			"verified": sealed, "sealed": sealed, "integrity": integrity, "semantic_validation": true,
			"execution_completeness": comp, "stop_reason": data.Summary["stop_reason"], "run_id": data.Run["run_id"],
			"summary": data.Summary, "requests": nonNilMapSlice(data.Requests), "artifact_type": "run",
		},
	}, nil
}

type SVGRequestOutput struct {
	CaseID, Status string
	SVG            *string
	Bytes          int
}

func InspectSVGRequests(data *TrialData) []SVGRequestOutput {
	out := []SVGRequestOutput{}
	for _, req := range data.Requests {
		if asString(req["category"]) == "svg" {
			insp := scoring.InspectSVGContent(asString(req["content"]))
			out = append(out, SVGRequestOutput{asString(req["case_id"]), insp.Status, insp.SVG, insp.Bytes})
		}
	}
	return out
}

func EnvironmentGPUSummary(raw any) string {
	if s, ok := raw.(string); ok {
		return strings.TrimSpace(s)
	}
	v := asMap(raw)
	if v == nil || slices.Contains([]string{"not_observed", "not_used", "none"}, strings.ToLower(strings.TrimSpace(asString(v["backend"])))) {
		return ""
	}
	if st := strings.ToLower(strings.TrimSpace(asString(v["status"]))); st != "" && st != "observed" {
		return ""
	}
	devName := func(m map[string]any) string {
		for _, k := range []string{"name", "model", "chipset"} {
			if n := strings.TrimSpace(asString(m[k])); n != "" {
				return n
			}
		}
		return ""
	}
	var names []string
	for _, dev := range asMapSlice(v["devices"]) {
		if n := devName(dev); n != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		if _, has := v["devices"]; !has {
			return devName(v)
		}
		return ""
	}
	var order []string
	counts, labels := map[string]int{}, map[string]string{}
	for _, n := range names {
		if k := strings.ToLower(n); counts[k] == 0 {
			order, labels[k] = append(order, k), n
		}
		counts[strings.ToLower(n)]++
	}
	parts := make([]string, len(order))
	for i, k := range order {
		if counts[k] > 1 {
			parts[i] = fmt.Sprintf("%dx %s", counts[k], labels[k])
		} else {
			parts[i] = labels[k]
		}
	}
	return strings.Join(parts, " + ")
}

func MatchesTemplate(model, properties, binding map[string]any) bool {
	templateSHA, okT := model["template_sha256"].(string)
	service, okS := properties["chat_template"].(string)
	if !okT || !okS || !utf8.ValidString(service) {
		return false
	}
	if binding == nil {
		return evidence.SHA256Bytes([]byte(service)) == templateSHA
	}
	buildInfo, okB := properties["build_info"].(string)
	profile, okP := binding["profile"].(string)
	source, okSrc := binding["source"].(string)
	if !okB || buildInfo == "" || len(binding) != 2 || !okP || !okSrc || profile != PrismTemplateProfile || !utf8.ValidString(source) || evidence.SHA256Bytes([]byte(source)) != templateSHA {
		return false
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n")
	if strings.HasSuffix(source, "\n") {
		norm = norm[:len(norm)-1]
	}
	return norm == service || (buildInfo != evidence.PrismBuild && source == service)
}

func Rate(numerator, denominator, excluded int, reason string) map[string]any {
	if reason == "" && denominator == 0 {
		reason = "zero_denominator"
	}
	var val, reasonOut any
	if reason == "" {
		val = float64(numerator) / float64(denominator)
	} else {
		reasonOut = reason
	}
	return map[string]any{"numerator": numerator, "denominator": denominator, "excluded": excluded, "value": val, "reason": reasonOut}
}

func IsHex(v any, length int) bool {
	if length <= 0 {
		length = 64
	}
	s, ok := v.(string)
	if !ok || len(s) != length {
		return false
	}
	for i := range len(s) {
		if c := s[i]; !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
func IsNonNegInt(v any, maxVal ...int64) bool {
	n, ok := strictInt(v)
	return ok && n >= 0 && (len(maxVal) == 0 || n <= maxVal[0])
}
func ValidPowerPolicy(v any) bool {
	m := asMap(v)
	src, okS := m["source"].(string)
	_, okAC := m["ac_online"].(bool)
	lpm, okL := strictInt(m["low_power_mode"])
	sup, okSup := m["power_mode_supported"].(bool)
	if len(m) != 5 || !okS || (src != PowerPolicySource && src != PowerPolicyLegacySource) || !okAC || !okL || (lpm != 0 && lpm != 1) || !okSup {
		return false
	}
	if sup {
		pm, okPM := strictInt(m["power_mode"])
		return okPM && pm >= 0 && pm <= 2
	}
	return asString(m["power_mode"]) == "unsupported"
}

func strictInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case json.Number:
		if s := string(n); !strings.ContainsAny(s, ".eE") {
			if bi, ok := new(big.Int).SetString(s, 10); ok && bi.IsInt64() {
				return bi.Int64(), true
			}
		}
	}
	return 0, false
}
func strictFiniteFloat(v any) (float64, bool) {
	if i, ok := strictInt(v); ok {
		return float64(i), true
	}
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}
func normalizeScalar(v any) any {
	if i, ok := strictInt(v); ok {
		return i
	}
	if f, ok := strictFiniteFloat(v); ok {
		return f
	}
	return v
}
func deepEqualJSON(a, b any) bool { return evidence.ValuesEqual(a, b) }
func asMap(v any) map[string]any  { m, _ := v.(map[string]any); return m }
func asString(v any) string       { s, _ := v.(string); return s }
func asBool(v any) bool           { b, _ := v.(bool); return b }
func intPtr(v int) *int           { return &v }
func boolPtr(v bool) *bool        { return &v }
func strOrNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}
func nonNilStrs(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
func nonNilMapSlice(rows []map[string]any) []map[string]any {
	if rows == nil {
		return []map[string]any{}
	}
	return rows
}
func asMapSlice(v any) []map[string]any {
	if s, ok := v.([]map[string]any); ok {
		return s
	}
	raw, _ := v.([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
func sliceOfMaps(raw any) ([]map[string]any, bool) {
	if s, ok := raw.([]map[string]any); ok {
		return s, true
	}
	s, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	out := make([]map[string]any, len(s))
	for i, item := range s {
		m, okM := item.(map[string]any)
		if !okM {
			return nil, false
		}
		out[i] = m
	}
	return out, true
}
func stringSlice(v any) []string {
	if s, ok := v.([]string); ok {
		return slices.Clone(s)
	}
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if str, ok := item.(string); ok {
			out = append(out, str)
		}
	}
	return out
}
func toAnySlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, true
	case []string:
		return mapSliceAny(s), true
	case []map[string]any:
		return mapSliceAny(s), true
	case []int64:
		return mapSliceAny(s), true
	case []int:
		out := make([]any, len(s))
		for i, x := range s {
			out[i] = int64(x)
		}
		return out, true
	}
	return nil, false
}
func mapSliceAny[T any](s []T) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}
func isTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case map[string]any:
		return len(x) > 0
	default:
		if f, ok := strictFiniteFloat(v); ok {
			return f != 0
		}
		if s, ok := toAnySlice(v); ok {
			return len(s) > 0
		}
		return true
	}
}
func dedupeStrings(items []string) []string {
	out, seen := make([]string, 0, len(items)), make(map[string]struct{}, len(items))
	for _, s := range items {
		if _, ok := seen[s]; !ok {
			seen[s], out = struct{}{}, append(out, s)
		}
	}
	return out
}
func sortedKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func hasDupStrings(items []string) bool {
	seen := make(map[string]bool, len(items))
	for _, s := range items {
		if seen[s] {
			return true
		}
		seen[s] = true
	}
	return false
}
func hasExactMapKeys(m map[string]any, keys ...string) bool {
	if len(m) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}
func pathGet(data map[string]any, path string) any {
	var cur any = data
	for _, key := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[key]
	}
	return cur
}
func mapGetDefault(m map[string]any, key string, def any) any {
	if v, ok := m[key]; m != nil && ok {
		return v
	}
	return def
}
func shallowCopyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if s, ok := v.([]string); ok {
			out[k] = slices.Clone(s)
		} else {
			out[k] = v
		}
	}
	return out
}
func deepCopyAny(v any) any {
	raw, err := canonicaljson.MarshalCompact(v)
	if err != nil {
		return v
	}
	if parsed, err := canonicaljson.ParseStrict(raw); err == nil {
		return parsed
	}
	return v
}
func pythonMedian(values []any) any {
	if len(values) == 0 {
		return nil
	}
	norm := make([]any, len(values))
	for i, v := range values {
		norm[i] = normalizeScalar(v)
	}
	slices.SortStableFunc(norm, func(a, b any) int {
		fa, _ := strictFiniteFloat(a)
		fb, _ := strictFiniteFloat(b)
		if fa < fb {
			return -1
		}
		if fa > fb {
			return 1
		}
		return 0
	})
	mid := len(norm) / 2
	if len(norm)%2 == 1 {
		return norm[mid]
	}
	a, _ := strictFiniteFloat(norm[mid-1])
	b, _ := strictFiniteFloat(norm[mid])
	return (a + b) / 2.0
}
func subScalar(a, b any) any {
	if ia, okA := strictInt(a); okA {
		if ib, okB := strictInt(b); okB {
			return ia - ib
		}
	}
	fa, _ := strictFiniteFloat(a)
	fb, _ := strictFiniteFloat(b)
	return fa - fb
}
func fmtScalarStr(v any) string {
	if v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(normalizeScalar(v))
}
func structToCanonicalMap(v any) map[string]any {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	parsed, _ := canonicaljson.ParseStrict(raw)
	m, _ := parsed.(map[string]any)
	return m
}
