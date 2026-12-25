package matrix

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/agentbench"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
)

var (
	matrixPlanSchemaOnce    sync.Once
	matrixPlanSchema        *jsonschema.Schema
	matrixPlanSchemaErr     error
	matrixSummarySchemaOnce sync.Once
	matrixSummarySchema     *jsonschema.Schema
	matrixSummarySchemaErr  error
)

func validateSchemaDocument(name string, sch *jsonschema.Schema, doc any) error {
	raw, err := canonicaljson.Marshal(doc, canonicaljson.Options{})
	if err != nil {
		return &evidence.ContractError{Field: name, Reason: "invalid type or non-finite number"}
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return &evidence.ContractError{Field: name, Reason: "invalid JSON"}
	}
	if err := sch.Validate(inst); err != nil {
		return &evidence.ContractError{Field: name, Reason: err.Error()}
	}
	return nil
}

// ValidateSummaryDocument validates summary against the embedded matrix_summary schema.
func ValidateSummaryDocument(summary map[string]any) error {
	matrixSummarySchemaOnce.Do(func() { matrixSummarySchema, matrixSummarySchemaErr = schemas.Compile("matrix_summary") })
	if matrixSummarySchemaErr != nil {
		return matrixSummarySchemaErr
	}
	return validateSchemaDocument("matrix_summary", matrixSummarySchema, summary)
}

// LoadPlan reads, strictly parses, and validates a matrix_plan JSON file.
func LoadPlan(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, &evidence.ContractError{Field: "matrix_plan", Reason: "invalid UTF-8 JSON"}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &evidence.ContractError{Field: "matrix_plan", Reason: err.Error()}
	}
	return CheckPlan(parsed)
}

func isAgentBenchSuite(suite string) bool {
	return strings.TrimSpace(suite) == agentbench.SuiteID
}

func isAgentBenchTrialParams(params map[string]any) bool {
	suiteList, _ := asStringSlice(params["bundles"])
	for _, s := range suiteList {
		if isAgentBenchSuite(s) {
			return true
		}
	}
	return false
}

func effectiveReasoningMode(plan map[string]any) string {
	if r := asString(plan["reasoning_mode"]); r != "" {
		return r
	}
	if isAgentBenchSuite(asString(plan["suite"])) {
		return "off"
	}
	return "on"
}

// CheckPlan validates a decoded matrix_plan document against schema and semantic constraints.
func CheckPlan(raw any) (map[string]any, error) {
	matrixPlanSchemaOnce.Do(func() { matrixPlanSchema, matrixPlanSchemaErr = schemas.Compile("matrix_plan") })
	if matrixPlanSchemaErr != nil {
		return nil, matrixPlanSchemaErr
	}
	if err := validateSchemaDocument("matrix_plan", matrixPlanSchema, raw); err != nil {
		return nil, err
	}
	plan, ok := raw.(map[string]any)
	if !ok {
		return nil, &evidence.ContractError{Field: "matrix_plan", Reason: "must be an object"}
	}
	if sv, exists := plan["schema_version"]; exists {
		if _, ok := strictInt64(sv); !ok {
			return nil, &evidence.ContractError{Field: "matrix_plan.schema_version", Reason: "invalid type or non-finite number"}
		}
	}
	groups, ok := asSliceOfMaps(plan["groups"])
	if !ok {
		return nil, &evidence.ContractError{Field: "matrix_plan.groups", Reason: "must be an array of objects"}
	}
	if smoke := asMap(plan["smoke"]); smoke != nil && isAgentBenchSuite(asString(smoke["suite"])) {
		return nil, &evidence.ContractError{Field: "matrix_plan.smoke.suite", Reason: "smoke_agent_bench_unsupported"}
	}
	isAgentBench := isAgentBenchSuite(asString(plan["suite"]))
	if isAgentBench {
		if aid := strings.TrimSpace(asString(plan["agent_id"])); aid != "" {
			if _, err := agentbench.LookupDriver(aid); err != nil {
				return nil, &evidence.ContractError{Field: "matrix_plan.agent_id", Reason: "agent_id_unsupported"}
			}
		}
		if sid := strings.TrimSpace(asString(plan["scenario_id"])); sid != "" {
			if _, err := agentbench.ValidateScenarioID(sid); err != nil {
				return nil, &evidence.ContractError{Field: "matrix_plan.scenario_id", Reason: "scenario_id_unsupported"}
			}
		}
	}
	seenGroups := make(map[string]bool, len(groups))
	for gi, group := range groups {
		gid := asString(group["id"])
		if seenGroups[gid] {
			return nil, &evidence.ContractError{Field: "matrix_plan.groups", Reason: "group ids must be unique"}
		}
		seenGroups[gid] = true
		contexts, err := extractIntSlice(group["context_sizes"], fmt.Sprintf("matrix_plan.groups[%d].context_sizes", gi))
		if err != nil {
			return nil, err
		}
		if gl, exists := group["gpu_layers"]; exists && gl != nil {
			if _, ok := strictInt64(gl); !ok {
				return nil, &evidence.ContractError{Field: fmt.Sprintf("matrix_plan.groups[%d].gpu_layers", gi), Reason: "invalid type or non-finite number"}
			}
		}
		engines, _ := asSliceOfMaps(group["engines"])
		if isAgentBench {
			if aid := strings.TrimSpace(asString(group["agent_id"])); aid != "" {
				if _, err := agentbench.LookupDriver(aid); err != nil {
					return nil, &evidence.ContractError{Field: fmt.Sprintf("matrix_plan.groups[%d].agent_id", gi), Reason: "agent_id_unsupported"}
				}
			}
			if sid := strings.TrimSpace(asString(group["scenario_id"])); sid != "" {
				if _, err := agentbench.ValidateScenarioID(sid); err != nil {
					return nil, &evidence.ContractError{Field: fmt.Sprintf("matrix_plan.groups[%d].scenario_id", gi), Reason: "scenario_id_unsupported"}
				}
			}
			for ei, eng := range engines {
				fam := strings.TrimSpace(asString(eng["family"]))
				if fam == "" {
					fam, _ = engine.InferFamilyFromBinary(asString(eng["path"]))
				}
				if caps, ok := engine.CapabilitiesOf(fam); !ok || !caps.SupportsAgentBench {
					return nil, &evidence.ContractError{Field: fmt.Sprintf("matrix_plan.groups[%d].engines[%d].family", gi, ei), Reason: "agent_bench_engine_unsupported"}
				}
			}
			for ci, ctxSize := range contexts {
				if !agentbench.ValidContextTier(int64(ctxSize)) {
					return nil, &evidence.ContractError{Field: fmt.Sprintf("matrix_plan.groups[%d].context_sizes[%d]", gi, ci), Reason: "context_unsupported"}
				}
			}
		}
		variants, _ := asSliceOfMaps(group["variants"])
		seenLabels := make(map[string]bool, len(variants))
		for _, variant := range variants {
			label := asString(variant["label"])
			if seenLabels[label] {
				return nil, &evidence.ContractError{Field: "matrix_plan.groups.variants", Reason: "variant labels must be unique"}
			}
			seenLabels[label] = true
			args, ok := asStringSlice(variant["args"])
			if !ok {
				return nil, &evidence.ContractError{Field: "matrix_plan.groups.variants.args", Reason: "invalid_extra_args"}
			}
			if _, err := preparation.SanitizeExtraArgsWithLAN(args, false); err != nil {
				return nil, &evidence.ContractError{Field: "matrix_plan.groups.variants.args", Reason: err.Error()}
			}
		}
	}
	return plan, nil
}

// Expand expands a validated matrix plan into ordered, uniquely named trials.
func Expand(plan map[string]any) ([]Trial, error) {
	basePreflight := asMap(plan["preflight"])
	groups, _ := asSliceOfMaps(plan["groups"])
	trials := make([]Trial, 0)
	seenIDs := make(map[string]bool)
	for gi, group := range groups {
		gid := asString(group["id"])
		variants := []VariantSpec{{Label: "default", Args: []string{}}}
		if rawVars, ok := asSliceOfMaps(group["variants"]); ok && len(rawVars) > 0 {
			variants = make([]VariantSpec, 0, len(rawVars))
			for _, v := range rawVars {
				args, _ := asStringSlice(v["args"])
				if args == nil {
					args = []string{}
				}
				variants = append(variants, VariantSpec{Label: asString(v["label"]), Args: args})
			}
		}
		merged := make(map[string]any, len(basePreflight)+4)
		for k, v := range basePreflight {
			merged[k] = v
		}
		for k, v := range asMap(group["preflight"]) {
			merged[k] = v
		}
		forbid, _ := asStringSlice(merged["forbid_processes"])
		policy := PreflightPolicy{
			MinAvailableRAMGiB: optionalFloat(merged["min_available_ram_gib"]),
			MinFreeVRAMGiB:     optionalFloat(merged["min_free_vram_gib"]),
			ForbidProcesses:    forbid,
		}
		gpuLayers, minSpeed := optionalInt(group["gpu_layers"]), optionalFloat(group["min_speed_tps"])
		agentID := strings.TrimSpace(asString(group["agent_id"]))
		if agentID == "" {
			agentID = strings.TrimSpace(asString(plan["agent_id"]))
		}
		scenarioID := strings.TrimSpace(asString(group["scenario_id"]))
		if scenarioID == "" {
			scenarioID = strings.TrimSpace(asString(plan["scenario_id"]))
		}
		repeats := 1
		if r := optionalInt(group["repeats"]); r != nil && *r > 0 {
			repeats = *r
		} else if r := optionalInt(plan["repeats"]); r != nil && *r > 0 {
			repeats = *r
		}
		engines, _ := asSliceOfMaps(group["engines"])
		models, _ := asSliceOfMaps(group["models"])
		contexts, err := extractIntSlice(group["context_sizes"], fmt.Sprintf("matrix_plan.groups[%d].context_sizes", gi))
		if err != nil {
			return nil, err
		}
		for ei, eng := range engines {
			engSpec := EngineSpec{Name: asString(eng["name"]), Path: asString(eng["path"]), Family: asString(eng["family"])}
			for mi, mod := range models {
				modSpec := ModelSpec{Name: asString(mod["name"]), Path: asString(mod["path"])}
				for _, ctxSize := range contexts {
					for _, variant := range variants {
						tid := fmt.Sprintf("%s--e%dm%d--c%d--%s", gid, ei, mi, ctxSize, variant.Label)
						if seenIDs[tid] {
							return nil, &evidence.ContractError{Field: "matrix_plan.groups", Reason: "context sizes must be unique within a group"}
						}
						seenIDs[tid] = true
						trials = append(trials, Trial{
							TrialID: tid, Group: gid, Engine: engSpec, Model: modSpec, ContextSize: ctxSize,
							Variant: variant.Label, ExtraArgs: append([]string{}, variant.Args...),
							GPULayers: gpuLayers, MinSpeedTPS: minSpeed,
							AgentID: agentID, ScenarioID: scenarioID, Repeats: repeats,
							Preflight: policy,
						})
					}
				}
			}
		}
	}
	return trials, nil
}

// Shared map/type helpers across internal/matrix.

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asString(v any) string      { s, _ := v.(string); return s }
func asBool(v any) bool          { b, _ := v.(bool); return b }

func asSliceOfMaps(v any) ([]map[string]any, bool) {
	if rows, ok := v.([]map[string]any); ok {
		return rows, true
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		out = append(out, m)
	}
	return out, true
}

func asStringSlice(v any) ([]string, bool) {
	if ss, ok := v.([]string); ok {
		return append([]string(nil), ss...), true
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func strictInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return 0, false
		}
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil
	}
	return 0, false
}

func asFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case float32:
		f := float64(x)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

func optionalInt(v any) *int {
	if n, ok := strictInt64(v); ok {
		i := int(n)
		return &i
	}
	return nil
}

func optionalFloat(v any) *float64 {
	if f, ok := asFloat64(v); ok {
		return &f
	}
	return nil
}

func optionalInt64(v any) (int64, bool) {
	if n, ok := strictInt64(v); ok {
		return n, true
	}
	if f, ok := v.(float64); ok && isFiniteFloat(f) && math.Trunc(f) == f && f >= math.MinInt64 && f <= float64(math.MaxInt64) {
		return int64(f), true
	}
	return 0, false
}

func optionalInt64Ptr(v any) *int64 {
	if n, ok := optionalInt64(v); ok {
		return &n
	}
	return nil
}

func optionalInt64Val(v any) int64 {
	n, _ := optionalInt64(v)
	return n
}

func isFiniteFloat(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func extractIntSlice(v any, field string) ([]int, error) {
	switch x := v.(type) {
	case []int:
		return append([]int(nil), x...), nil
	case []int64:
		out := make([]int, len(x))
		for i, n := range x {
			out[i] = int(n)
		}
		return out, nil
	case []any:
		out := make([]int, 0, len(x))
		for i, item := range x {
			n, ok := strictInt64(item)
			if !ok {
				return nil, &evidence.ContractError{Field: fmt.Sprintf("%s[%d]", field, i), Reason: "invalid type or non-finite number"}
			}
			out = append(out, int(n))
		}
		return out, nil
	}
	return nil, &evidence.ContractError{Field: field, Reason: "must be an array of integers"}
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	return append([]string(nil), in...)
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
