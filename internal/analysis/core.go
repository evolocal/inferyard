package analysis

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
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

type dict = map[string]any
type ContractError = bundles.ContractError
type EvidenceError struct{ Code string }
type UnsupportedFormatError struct {
	Artifact  string
	Found     any
	Supported []any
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
type RunVerifyResult struct {
	ExitCode             int
	Status, Completeness string
	Limitations          []string
	Details              map[string]any
}
type SVGRequestOutput struct {
	CaseID, Status string
	SVG            *string
	Bytes          int
}

func (e *EvidenceError) Error() string { return e.Code }
func (e *UnsupportedFormatError) Error() string {
	return fmt.Sprintf("unsupported %s format: %v", e.Artifact, e.Found)
}
func (d *TrialData) RawMap() map[string]any {
	return dict{
		"run": d.Run, "plan": d.Plan, "selection": d.Selection, "config": d.Config, "bundle": d.Bundle,
		"requests": nonNilSlice(d.Requests), "samples": nonNilSlice(d.Samples), "summary": d.Summary,
		"events_sha256": pick[any](d.HasEventsSHA256, d.EventsSHA256, nil),
	}
}
func (d *TrialData) ComparisonMap() map[string]any {
	out := d.RawMap()
	out["identity"], out["environment_start"], out["first_event_utc"] = nonNilMap(d.Identity), nonNilMap(d.EnvironmentStart), d.FirstEventUTC
	return out
}
func (r RunVerifyResult) CommandPayload() map[string]any {
	return dict{"command": "verify", "status": r.Status, "completeness": r.Completeness, "run_id": nil, "evidence_dir": nil, "limitations": nonNilSlice(r.Limitations), "details": r.Details}
}

func VerifyRun(root string) (RunVerifyResult, error) {
	data, err := ReadTrial(root, ReadTrialOptions{AllowUnsealed: true})
	if err != nil {
		return RunVerifyResult{}, err
	}
	sealed, comp := data.Manifest != nil, asString(data.Summary["completeness"])
	return RunVerifyResult{
		ExitCode: pick(sealed, 0, 3), Status: pick(sealed, "verified", "partial"), Completeness: comp, Limitations: []string{},
		Details: dict{
			"verified": sealed, "sealed": sealed, "integrity": pick(sealed, "sealed", "unsealed"), "semantic_validation": true,
			"execution_completeness": comp, "stop_reason": data.Summary["stop_reason"], "run_id": data.Run["run_id"],
			"summary": data.Summary, "requests": nonNilSlice(data.Requests), "artifact_type": "run",
		},
	}, nil
}

func InspectSVGRequests(data *TrialData) []SVGRequestOutput {
	return mapSlice(filterSlice(data.Requests, func(r dict) bool { return asString(r["category"]) == "svg" }), func(req dict) SVGRequestOutput {
		insp := scoring.InspectSVGContent(asString(req["content"]))
		return SVGRequestOutput{asString(req["case_id"]), insp.Status, insp.SVG, insp.Bytes}
	})
}

func EnvironmentGPUSummary(raw any) string {
	if s, ok := raw.(string); ok {
		return strings.TrimSpace(s)
	}
	v := asMap(raw)
	norm := func(k string) string { return strings.ToLower(strings.TrimSpace(asString(v[k]))) }
	if v == nil || strIn(norm("backend"), "not_observed", "not_used", "none") || (norm("status") != "" && norm("status") != "observed") {
		return ""
	}
	devName := func(m dict) string {
		return strings.TrimSpace(firstStr(strings.TrimSpace(asString(m["name"])), strings.TrimSpace(asString(m["model"])), strings.TrimSpace(asString(m["chipset"]))))
	}
	var order []string
	counts, labels := map[string]int{}, map[string]string{}
	for _, dev := range asMapSlice(v["devices"]) {
		if n := devName(dev); n != "" {
			k := strings.ToLower(n)
			if counts[k] == 0 {
				order, labels[k] = append(order, k), n
			}
			counts[k]++
		}
	}
	if len(order) == 0 {
		_, has := v["devices"]
		return pick(has, "", devName(v))
	}
	return strings.Join(mapSlice(order, func(k string) string {
		return pick(counts[k] > 1, fmt.Sprintf("%dx %s", counts[k], labels[k]), labels[k])
	}), " + ")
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
	source, okSrc := binding["source"].(string)
	if asString(properties["build_info"]) == "" || len(binding) != 2 || asString(binding["profile"]) != PrismTemplateProfile || !okSrc || !utf8.ValidString(source) || evidence.SHA256Bytes([]byte(source)) != templateSHA {
		return false
	}
	norm := strings.TrimSuffix(strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n"), "\n")
	if !strings.HasSuffix(source, "\n") {
		norm = strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n")
	}
	return norm == service || (asString(properties["build_info"]) != evidence.PrismBuild && source == service)
}

func Rate(numerator, denominator, excluded int, reason string) map[string]any {
	reason = firstStr(reason, pick(denominator == 0, "zero_denominator", ""))
	return dict{"numerator": numerator, "denominator": denominator, "excluded": excluded, "value": pick[any](reason == "", float64(numerator)/float64(max(1, denominator)), nil), "reason": strOrNil(reason)}
}

func IsHex(v any, length int) bool {
	s, ok := v.(string)
	return ok && len(s) == pick(length <= 0, 64, length) && !strings.ContainsFunc(s, func(r rune) bool { return !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) })
}
func IsNonNegInt(v any, maxVal ...int64) bool {
	n, ok := strictInt(v)
	return ok && n >= 0 && (len(maxVal) == 0 || n <= maxVal[0])
}
func ValidPowerPolicy(v any) bool {
	m := asMap(v)
	_, okAC := m["ac_online"].(bool)
	lpm, okL := strictInt(m["low_power_mode"])
	sup, okSup := m["power_mode_supported"].(bool)
	pm, okPM := strictInt(m["power_mode"])
	return len(m) == 5 && strIn(asString(m["source"]), PowerPolicySource, PowerPolicyLegacySource) && okAC && okL && (lpm == 0 || lpm == 1) && okSup &&
		pick(sup, okPM && pm >= 0 && pm <= 2, asString(m["power_mode"]) == "unsupported")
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
		if !math.IsNaN(n) && !math.IsInf(n, 0) {
			return n, true
		}
	case float32:
		f := float64(n)
		if !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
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

func deepEqualJSON(a, b any) bool               { return evidence.ValuesEqual(a, b) }
func asMap(v any) map[string]any                { m, _ := v.(map[string]any); return m }
func asString(v any) string                     { s, _ := v.(string); return s }
func asBool(v any) bool                         { b, _ := v.(bool); return b }
func intOf(v any) int64                         { n, _ := strictInt(v); return n }
func floatOf(v any) float64                     { f, _ := strictFiniteFloat(v); return f }
func ptr[T any](v T) *T                         { return &v }
func intPtrOf(v any) *int64                     { n, ok := strictInt(v); return valPtr(n, ok) }
func strPtr(v any) *string                      { s := asString(v); return valPtr(s, s != "") }
func posFloatPtr(v any) *float64                { f, ok := strictFiniteFloat(v); return valPtr(f, ok && f > 0) }
func nonNegFloatPtr(v any) *float64             { f, ok := strictFiniteFloat(v); return valPtr(f, ok && f >= 0) }
func strOrNil(s string) any                     { return pick[any](s != "", s, nil) }
func nonNilMap(m dict) dict                     { return pick(m != nil, m, dict{}) }
func valPtr[T any](v T, ok bool) *T             { return pick(ok, &v, nil) }
func nonNilSlice[T any](s []T) []T              { return pick(s != nil, s, []T{}) }
func strIn(s string, vs ...string) bool         { return slices.Contains(vs, s) }
func firstStr(vals ...string) string            { return cmp.Or(vals...) }
func firstNonNil(vals ...any) any               { return cmp.Or(vals...) }
func firstErr(errs ...error) error              { return cmp.Or(errs...) }
func sortedKeys[V any](m map[string]V) []string { return nonNilSlice(slices.Sorted(maps.Keys(m))) }
func hasDupStrings(items []string) bool         { return len(dedupeStrings(items)) != len(items) }
func asMapSlice(v any) []map[string]any         { return typedSlice[dict](v) }
func stringSlice(v any) []string                { return typedSlice[string](v) }
func incMap(m dict, k string)                   { prev, _ := m[k].(int); m[k] = prev + 1 }
func isErrType[T error](err error) bool         { _, ok := errors.AsType[T](err); return ok }
func anyEmptyStr(m dict, keys ...string) bool {
	return slices.ContainsFunc(keys, func(k string) bool { return asString(m[k]) == "" })
}
func setIf(m dict, cond bool, k string, v any) {
	if cond {
		m[k] = v
	}
}
func errReasonMap(err error) any {
	if err == nil {
		return nil
	}
	return dict{"reason": err.Error()}
}
func intPair(m dict, k1, k2 string) (int64, int64, bool) {
	a, okA := strictInt(m[k1])
	b, okB := strictInt(m[k2])
	return a, b, okA && okB
}
func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func deref[T any](p *T) (z T) {
	if p != nil {
		return *p
	}
	return z
}
func ptrVal[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

type errGuard struct{ err error }

func (g *errGuard) do(fn func() error) {
	if g.err == nil {
		g.err = fn()
	}
}
func guard[T any](g *errGuard, fn func() (T, error)) (v T) {
	if g.err == nil {
		v, g.err = fn()
	}
	return
}
func guard2[A, B any](g *errGuard, fn func() (A, B, error)) (a A, b B) {
	if g.err == nil {
		a, b, g.err = fn()
	}
	return
}

type condTag struct {
	ok  bool
	tag string
}

func firstCond(conds ...condTag) string {
	for _, c := range conds {
		if c.ok {
			return c.tag
		}
	}
	return ""
}
func firstEvidenceErr(conds ...condTag) error {
	if code := firstCond(conds...); code != "" {
		return evidence.NewEvidenceError(code)
	}
	return nil
}
func appendConds(dst []string, conds ...condTag) []string {
	for _, c := range conds {
		if c.ok {
			dst = append(dst, c.tag)
		}
	}
	return dst
}

type strSet map[string]struct{}

func toStrSet(ks ...string) strSet {
	s := make(strSet, len(ks))
	for _, k := range ks {
		s[k] = struct{}{}
	}
	return s
}
func (s strSet) has(k string) bool { _, ok := s[k]; return ok }
func (s strSet) add(ks ...string) {
	for _, k := range ks {
		if k != "" {
			s[k] = struct{}{}
		}
	}
}
func (s strSet) addIf(ok bool, k string) {
	if ok {
		s[k] = struct{}{}
	}
}
func (s strSet) addConds(conds ...condTag) {
	for _, c := range conds {
		s.addIf(c.ok, c.tag)
	}
}
func (s strSet) sorted() []string { return sortedKeys(s) }
func updateMaxInt64(dst **int64, v int64) {
	if *dst == nil || v > **dst {
		*dst = &v
	}
}
func validCompletionTokens(row dict) (int64, bool) {
	c, ok := strictInt(row["completion_tokens"])
	return c, ok && c >= 0 && asString(row["token_source"]) == "endpoint.usage" && asString(row["token_scope"]) == "completion_tokens"
}
func isActiveSample(s dict) bool {
	return asString(s["phase"]) != "residual" && !strings.HasSuffix(asString(s["source"]), ":cycle_confirmed_idle")
}
func mapSlice[T, U any](s []T, fn func(T) U) []U {
	out := make([]U, len(s))
	for i, x := range s {
		out[i] = fn(x)
	}
	return out
}
func filterSlice[T any](s []T, fn func(T) bool) []T {
	out := make([]T, 0, len(s))
	for _, x := range s {
		if fn(x) {
			out = append(out, x)
		}
	}
	return out
}
func indexMapsBy(rows []dict, field string) map[string]dict {
	out := make(map[string]dict, len(rows))
	for _, r := range rows {
		if k, ok := r[field].(string); ok {
			out[k] = r
		}
	}
	return out
}
func groupMapsBy(rows []dict, keyFn func(dict) string) map[string][]dict {
	out := map[string][]dict{}
	for _, r := range rows {
		k := keyFn(r)
		out[k] = append(out[k], r)
	}
	return out
}
func findMapBy(rows []dict, field, want string) dict {
	if i := slices.IndexFunc(rows, func(r dict) bool { return asString(r[field]) == want }); i >= 0 {
		return rows[i]
	}
	return nil
}
func samePlanIdentity(run, plan dict) bool {
	exp := asMap(plan["experiment"])
	return deepEqualJSON(run["plan_sha256"], plan["plan_sha256"]) &&
		deepEqualJSON(run["experiment_id"], exp["experiment_id"]) &&
		deepEqualJSON(run["definition_versions"], exp["definition_versions"])
}
func stripFlags(args []string, drop map[string]bool) []string {
	out, skip := make([]string, 0, len(args)), false
	for _, arg := range args {
		if name, _, _ := strings.Cut(arg, "="); skip {
			skip = false
		} else if drop[arg] {
			skip = true
		} else if !drop[name] {
			out = append(out, arg)
		}
	}
	return out
}
func typedSlice[T any](v any) []T {
	if s, ok := v.([]T); ok && s != nil {
		return slices.Clone(s)
	}
	raw, _ := v.([]any)
	out := make([]T, 0, len(raw))
	for _, item := range raw {
		if x, ok := item.(T); ok {
			out = append(out, x)
		}
	}
	return out
}
func sliceOfMaps(raw any) ([]dict, bool) {
	if s, ok := raw.([]dict); ok {
		return s, true
	}
	s, ok := raw.([]any)
	out := asMapSlice(s)
	return out, ok && len(out) == len(s)
}
func toAnySlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, true
	case []string:
		return mapSlice(s, func(x string) any { return x }), true
	case []dict:
		return mapSlice(s, func(x dict) any { return x }), true
	case []int64:
		return mapSlice(s, func(x int64) any { return x }), true
	case []int:
		return mapSlice(s, func(x int) any { return int64(x) }), true
	}
	return nil, false
}
func isTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case dict:
		return len(x) > 0
	default:
		if f, ok := strictFiniteFloat(v); ok {
			return f != 0
		}
		s, ok := toAnySlice(v)
		return !ok || len(s) > 0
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
func hasExactMapKeys(m dict, keys ...string) bool {
	return len(m) == len(keys) && !slices.ContainsFunc(keys, func(k string) bool { _, ok := m[k]; return !ok })
}
func pathGet(data dict, path string) any {
	var cur any = data
	for _, key := range strings.Split(path, ".") {
		m, ok := cur.(dict)
		if !ok {
			return nil
		}
		cur = m[key]
	}
	return cur
}
func mapGetDefault(m dict, key string, def any) any {
	if v, ok := m[key]; m != nil && ok {
		return v
	}
	return def
}
func shallowCopyMap(m dict) dict {
	out := make(dict, len(m))
	for k, v := range m {
		if s, ok := v.([]string); ok {
			v = slices.Clone(s)
		}
		out[k] = v
	}
	return out
}
func parseCanonical(raw []byte, err error, fallback any) any {
	if err == nil {
		if parsed, pErr := canonicaljson.ParseStrict(raw); pErr == nil {
			return parsed
		}
	}
	return fallback
}
func deepCopyAny(v any) any {
	raw, err := canonicaljson.MarshalCompact(v)
	return parseCanonical(raw, err, v)
}
func pythonMedian(values []any) any {
	type item struct {
		raw any
		f   float64
	}
	valid := make([]item, 0, len(values))
	for _, v := range values {
		f, ok := strictFiniteFloat(v)
		if !ok {
			continue
		}
		valid = append(valid, item{raw: normalizeScalar(v), f: f})
	}
	if len(valid) == 0 {
		return nil
	}
	slices.SortStableFunc(valid, func(a, b item) int { return cmp.Compare(a.f, b.f) })
	mid := len(valid) / 2
	if len(valid)%2 == 1 {
		return valid[mid].raw
	}
	avg := (valid[mid-1].f + valid[mid].f) / 2.0
	if math.IsInf(avg, 0) {
		avg = valid[mid-1].f/2.0 + valid[mid].f/2.0
	}
	return avg
}
func subScalar(a, b any) any {
	if ia, okA := strictInt(a); okA {
		if ib, okB := strictInt(b); okB {
			return ia - ib
		}
	}
	return floatOf(a) - floatOf(b)
}
func fmtScalarStr(v any) string {
	return pick(v == nil, "None", firstStr(asString(v), fmt.Sprint(normalizeScalar(v))))
}
func structToCanonicalMap(v any) dict {
	raw, err := json.Marshal(v)
	return asMap(parseCanonical(raw, err, nil))
}
