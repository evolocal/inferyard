package catalogue

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	embeddeddata "inferyard/internal/embedded/data"
	"inferyard/internal/scoring"
)

// ContractError aliases bundles.ContractError so CLI error mapping handles both uniformly.
type ContractError = bundles.ContractError

type staticComponent struct {
	id    string
	kind  string
	scope string
}

var (
	identifierRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	hashRe       = regexp.MustCompile(`^[a-f0-9]{64}$`)
	fieldNameRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

	validLayers       = []string{"request", "process", "device", "engine", "host", "experiment"}
	validImplStatuses = []string{"planned", "implemented", "verified"}
	validScopes       = []string{"core", "conditional"}
	validInputNames   = []string{"run", "plan", "selection", "config", "bundle"}
	metricOrderedKeys = []string{
		"schema_version", "metric_id", "name", "definition_version", "unit", "layer",
		"source", "window", "applicability", "required_capabilities", "aggregation",
		"comparison_policy", "implementation_status", "scope", "evidence_refs",
	}

	scoringCategories = []string{
		"instruction",
		"extraction",
		"qa",
		"math",
		"classification",
		"structured",
		"performance",
		"svg",
		"os_windows",
		"os_linux",
		"os_macos",
	}

	staticComponents = []staticComponent{
		{"prism_llama_server_v1", "adapter", "Linux/Windows/macOS CPU, Windows CUDA and macOS Metal; Prism b10743-adfffbe41, one slot"},
		{"llama_cpp_b11146_v1", "adapter", "Linux CPU, upstream b11146-7fe450e19, one slot; cache disabled"},
		{"linux-resource.v2", "collector", "Linux memory, bound-process CPU, host swap, thermal zones and CPUFreq policies"},
		{"windows-resource.v1", "collector", "Windows Prism batch available memory and bound-process RSS; CPU, swap, temperature, frequency, GPU and energy not collected"},
		{"macos-resource.v1", "collector", "macOS available memory, bound-process RSS/CPU and host swap; read-only AppleSMC temperature; frequency and GPU/energy unavailable"},
		{"closed_concurrency.v1", "extension_protocol", "closed load 1/2/4; separate contract from serial trials"},
		{"native_tools.v1", "extension_protocol", "deterministic mock functions; ordinary and tool SSE"},
		{"total_observer_control.v1", "extension_protocol", "full observer ABBA with independent common guardian"},
		{"same_base_quantization.v1", "extension_protocol", "receipt and actual artifact verification; performance gate separate"},
		{"conditional_events.v1", "extension_protocol", "true token/queue/startup event imports; no inferred events"},
		{"linux-memory.v1", "collector", "MemAvailable and process RSS; expanded CPU metrics pending"},
		{"windows-memory.v1", "collector", "Windows available physical memory and bound-process working set; single execution"},
		{"macos-memory.v1", "collector", "macOS available memory estimate and bound-process RSS; single execution"},
	}

	metricRequiredKeys = map[string]struct{}{
		"schema_version":        {},
		"metric_id":             {},
		"name":                  {},
		"definition_version":    {},
		"unit":                  {},
		"layer":                 {},
		"source":                {},
		"window":                {},
		"applicability":         {},
		"required_capabilities": {},
		"aggregation":           {},
		"comparison_policy":     {},
		"implementation_status": {},
		"scope":                 {},
		"evidence_refs":         {},
	}
)

// ByKind returns the catalogue for kind ("methods", "metrics", or "components").
func ByKind(kind string) (map[string]any, error) {
	switch kind {
	case "methods":
		return Methods()
	case "metrics":
		return Metrics()
	case "components":
		return Components(), nil
	default:
		return nil, &ContractError{Field: "catalogue.kind", Reason: "unsupported catalogue"}
	}
}

// Methods loads and validates embedded methods.json matching Python catalogue("methods").
func Methods() (map[string]any, error) {
	doc, err := loadDataJSON("methods.json")
	if err != nil {
		return nil, err
	}
	if err := validateMethodsDoc(doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// Metrics loads and validates embedded metrics.json matching Python catalogue("metrics").
func Metrics() (map[string]any, error) {
	doc, err := loadDataJSON("metrics.json")
	if err != nil {
		return nil, err
	}
	if err := validateMetricsDoc(doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// Components returns the static implemented component registry matching Python registry.components().
func Components() map[string]any {
	identity := scoring.ScorerHash(scoring.ScorerVersion)
	items := make([]map[string]any, 0, 2+len(staticComponents)+len(scoringCategories))
	for _, lab := range [][2]string{{"kvmem", "GGUF"}, {"ninfer", "native container"}} {
		items = append(items, map[string]any{
			"component_id":               lab[0],
			"kind":                       "adapter",
			"status":                     "implemented",
			"scope":                      fmt.Sprintf("Windows serial text; %s; lab_observation.v1 patch required", lab[1]),
			"collector":                  "windows-memory.v1",
			"live_verification_required": true,
		})
	}
	for _, c := range staticComponents {
		items = append(items, map[string]any{
			"component_id":               c.id,
			"kind":                       c.kind,
			"status":                     "implemented",
			"scope":                      c.scope,
			"live_verification_required": true,
		})
	}
	for _, cat := range scoringCategories {
		items = append(items, map[string]any{
			"component_id":               cat + "." + scoring.ScorerVersion,
			"kind":                       "scorer",
			"status":                     "implemented",
			"category":                   cat,
			"sha256":                     identity,
			"live_verification_required": false,
		})
	}
	return map[string]any{
		"schema_version": scoring.SchemaVersion,
		"items":          items,
	}
}

func loadDataJSON(filename string) (map[string]any, error) {
	raw, err := fs.ReadFile(embeddeddata.FS(), filename)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, &ContractError{Field: "document", Reason: "invalid JSON syntax or nesting"}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &ContractError{Field: "document", Reason: fmt.Sprintf("invalid JSON: %v", err)}
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		return nil, &ContractError{Field: "catalogue", Reason: "invalid type or non-finite number"}
	}
	return doc, nil
}

func validateMethodsDoc(doc map[string]any) error {
	items, ok := doc["items"].([]any)
	if !ok {
		return &ContractError{Field: "catalogue.items", Reason: "invalid type or non-finite number"}
	}
	seen := make(map[string]struct{}, len(items))
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			return &ContractError{Field: "catalogue.items", Reason: "invalid type or non-finite number"}
		}
		id, ok := item["method_id"].(string)
		if !ok || id == "" {
			return &ContractError{Field: "catalogue.items", Reason: "required field missing"}
		}
		if _, dup := seen[id]; dup {
			return &ContractError{Field: "catalogue.items", Reason: "duplicate method identifier"}
		}
		seen[id] = struct{}{}
	}
	return nil
}

func validateMetricsDoc(doc map[string]any) error {
	items, ok := doc["items"].([]any)
	if !ok {
		return &ContractError{Field: "catalogue.items", Reason: "invalid type or non-finite number"}
	}
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			return &ContractError{Field: "metric_definition", Reason: "invalid type or non-finite number"}
		}
		if err := validateMetricDefinition(item); err != nil {
			return err
		}
	}
	return nil
}

func validateMetricDefinition(item map[string]any) error {
	sv, ok := item["schema_version"]
	if !ok {
		return &ContractError{Field: "metric_definition.schema_version", Reason: "unsupported schema version; explicit migration required"}
	}
	if n, ok := strictInt(sv); !ok || n != scoring.SchemaVersion {
		return &ContractError{Field: "metric_definition.schema_version", Reason: "unsupported schema version; explicit migration required"}
	}
	for _, k := range metricOrderedKeys {
		if _, exists := item[k]; !exists {
			return &ContractError{Field: "metric_definition." + k, Reason: "required field missing"}
		}
	}
	keys := make([]string, 0, len(item))
	for k := range item {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, allowed := metricRequiredKeys[k]; !allowed {
			return &ContractError{Field: safeFieldPath("metric_definition", k), Reason: "unknown field"}
		}
	}
	if id, ok := item["metric_id"].(string); !ok || !identifierRe.MatchString(id) {
		return &ContractError{Field: "metric_definition.metric_id", Reason: "invalid format"}
	}
	for _, labelKey := range []string{"name", "definition_version", "unit", "source", "window", "applicability", "aggregation", "comparison_policy"} {
		if s, ok := item[labelKey].(string); !ok || len(s) == 0 {
			return &ContractError{Field: "metric_definition." + labelKey, Reason: "must not be empty"}
		}
	}
	if layer, ok := item["layer"].(string); !ok || !slices.Contains(validLayers, layer) {
		return &ContractError{Field: "metric_definition.layer", Reason: "unsupported enum value"}
	}
	implStatus, ok := item["implementation_status"].(string)
	if !ok || !slices.Contains(validImplStatuses, implStatus) {
		return &ContractError{Field: "metric_definition.implementation_status", Reason: "unsupported enum value"}
	}
	if scope, ok := item["scope"].(string); !ok || !slices.Contains(validScopes, scope) {
		return &ContractError{Field: "metric_definition.scope", Reason: "unsupported enum value"}
	}
	caps, ok := item["required_capabilities"].([]any)
	if !ok {
		return &ContractError{Field: "metric_definition.required_capabilities", Reason: "invalid type or non-finite number"}
	}
	seenCaps := make(map[string]struct{}, len(caps))
	for _, rawCap := range caps {
		c, ok := rawCap.(string)
		if !ok || !identifierRe.MatchString(c) {
			return &ContractError{Field: "metric_definition.required_capabilities", Reason: "invalid format"}
		}
		if _, dup := seenCaps[c]; dup {
			return &ContractError{Field: "metric_definition.required_capabilities", Reason: "duplicate identifier"}
		}
		seenCaps[c] = struct{}{}
	}
	refs, ok := item["evidence_refs"].([]any)
	if !ok {
		return &ContractError{Field: "metric_definition.evidence_refs", Reason: "invalid type or non-finite number"}
	}
	for _, rawRef := range refs {
		if err := validateEvidenceRef(rawRef); err != nil {
			return err
		}
	}
	if implStatus == "verified" && len(refs) == 0 {
		return &ContractError{Field: "metric_definition.evidence_refs", Reason: "verification requires evidence"}
	}
	return nil
}

func validateEvidenceRef(raw any) error {
	ref, ok := raw.(map[string]any)
	if !ok {
		return &ContractError{Field: "metric_definition.evidence_refs", Reason: "invalid type or non-finite number"}
	}
	keys := make([]string, 0, len(ref))
	for k := range ref {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k != "path" && k != "sha256" && k != "member" {
			return &ContractError{Field: safeFieldPath("metric_definition.evidence_refs", k), Reason: "unknown field"}
		}
	}
	p, ok := ref["path"].(string)
	if !ok || len(p) == 0 {
		return &ContractError{Field: "metric_definition.evidence_refs.path", Reason: "must not be empty"}
	}
	if err := validateArtifactPath(p, "metric_definition.evidence_refs"); err != nil {
		return err
	}
	if h, ok := ref["sha256"].(string); !ok || !hashRe.MatchString(h) {
		return &ContractError{Field: "metric_definition.evidence_refs.sha256", Reason: "invalid format"}
	}
	if member, exists := ref["member"]; exists {
		if err := validateEvidenceMember(member); err != nil {
			return err
		}
	}
	return nil
}

func validateArtifactPath(name, field string) error {
	if strings.HasPrefix(name, "/") || strings.Contains(name, `\`) || strings.Contains(name, ":") {
		return &ContractError{Field: field, Reason: "requires a relative contained artifact path"}
	}
	var parts []string
	for _, p := range strings.Split(name, "/") {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return &ContractError{Field: field, Reason: "requires a relative contained artifact path"}
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return &ContractError{Field: field, Reason: "invalid artifact path"}
	}
	for _, p := range parts {
		if strings.HasPrefix(p, ".") {
			return &ContractError{Field: field, Reason: "invalid artifact path"}
		}
	}
	return nil
}

func validateEvidenceMember(raw any) error {
	m, ok := raw.(map[string]any)
	if !ok {
		return &ContractError{Field: "metric_definition.evidence_refs.member", Reason: "does not match the allowed types or variants"}
	}
	kind, _ := m["kind"].(string)
	h, okHash := m["sha256"].(string)
	if !okHash || !hashRe.MatchString(h) || len(m) != 3 {
		return &ContractError{Field: "metric_definition.evidence_refs.member", Reason: "does not match the allowed types or variants"}
	}
	switch kind {
	case "input":
		if name, ok := m["name"].(string); !ok || !slices.Contains(validInputNames, name) {
			return &ContractError{Field: "metric_definition.evidence_refs.member", Reason: "does not match the allowed types or variants"}
		}
	case "observation":
		if seq, ok := strictInt(m["seq"]); !ok || seq < 1 {
			return &ContractError{Field: "metric_definition.evidence_refs.member", Reason: "does not match the allowed types or variants"}
		}
	case "request":
		if rid, ok := m["request_id"].(string); !ok || !identifierRe.MatchString(rid) {
			return &ContractError{Field: "metric_definition.evidence_refs.member", Reason: "does not match the allowed types or variants"}
		}
	default:
		return &ContractError{Field: "metric_definition.evidence_refs.member", Reason: "does not match the allowed types or variants"}
	}
	return nil
}

func safeFieldPath(prefix, key string) string {
	if fieldNameRe.MatchString(key) {
		return prefix + "." + key
	}
	return prefix + ".<unknown-field>"
}

func strictInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		s := string(n)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		if _, ok := new(big.Int).SetString(s, 10); !ok {
			return 0, false
		}
		i, err := strconv.ParseInt(s, 10, 64)
		return i, err == nil
	default:
		return 0, false
	}
}
