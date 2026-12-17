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

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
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

func compiledMatrixPlanSchema() (*jsonschema.Schema, error) {
	matrixPlanSchemaOnce.Do(func() {
		matrixPlanSchema, matrixPlanSchemaErr = schemas.Compile("matrix_plan")
	})
	return matrixPlanSchema, matrixPlanSchemaErr
}

func compiledMatrixSummarySchema() (*jsonschema.Schema, error) {
	matrixSummarySchemaOnce.Do(func() {
		matrixSummarySchema, matrixSummarySchemaErr = schemas.Compile("matrix_summary")
	})
	return matrixSummarySchema, matrixSummarySchemaErr
}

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
	sch, err := compiledMatrixSummarySchema()
	if err != nil {
		return err
	}
	return validateSchemaDocument("matrix_summary", sch, summary)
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

// CheckPlan validates a decoded matrix_plan document against schema and semantic constraints.
func CheckPlan(raw any) (map[string]any, error) {
	sch, err := compiledMatrixPlanSchema()
	if err != nil {
		return nil, err
	}
	if err := validateSchemaDocument("matrix_plan", sch, raw); err != nil {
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
	if smoke := asMap(plan["smoke"]); smoke != nil {
		if isContextSpeedSuite(asString(smoke["suite"])) {
			return nil, &evidence.ContractError{
				Field:  "matrix_plan.smoke.suite",
				Reason: "smoke_context_speed_unsupported",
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
		if _, err := extractIntSlice(group["context_sizes"], fmt.Sprintf("matrix_plan.groups[%d].context_sizes", gi)); err != nil {
			return nil, err
		}
		if gl, exists := group["gpu_layers"]; exists && gl != nil {
			if _, ok := strictInt64(gl); !ok {
				return nil, &evidence.ContractError{
					Field:  fmt.Sprintf("matrix_plan.groups[%d].gpu_layers", gi),
					Reason: "invalid type or non-finite number",
				}
			}
		}

		variants, hasVariants := asSliceOfMaps(group["variants"])
		if !hasVariants {
			continue
		}
		seenLabels := make(map[string]bool, len(variants))
		for _, variant := range variants {
			label := asString(variant["label"])
			if seenLabels[label] {
				return nil, &evidence.ContractError{
					Field:  "matrix_plan.groups.variants",
					Reason: "variant labels must be unique",
				}
			}
			seenLabels[label] = true

			args, ok := asStringSlice(variant["args"])
			if !ok {
				return nil, &evidence.ContractError{
					Field:  "matrix_plan.groups.variants.args",
					Reason: "invalid_extra_args",
				}
			}
			if _, err := preparation.SanitizeExtraArgsWithLAN(args, false); err != nil {
				return nil, &evidence.ContractError{
					Field:  "matrix_plan.groups.variants.args",
					Reason: err.Error(),
				}
			}
		}
	}
	if isContextSpeedSuite(asString(plan["suite"])) {
		if err := validateContextSpeedPlan(plan, groups); err != nil {
			return nil, err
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
		variants := extractVariants(group)
		mergedPreflight := mergeMaps(basePreflight, asMap(group["preflight"]))
		policy := parsePreflightPolicy(mergedPreflight)
		gpuLayers := optionalInt(group["gpu_layers"])
		minSpeed := optionalFloat(group["min_speed_tps"])

		engines, _ := asSliceOfMaps(group["engines"])
		models, _ := asSliceOfMaps(group["models"])
		contexts, err := extractIntSlice(group["context_sizes"], fmt.Sprintf("matrix_plan.groups[%d].context_sizes", gi))
		if err != nil {
			return nil, err
		}

		for ei, eng := range engines {
			engSpec := EngineSpec{
				Name:   asString(eng["name"]),
				Path:   asString(eng["path"]),
				Family: asString(eng["family"]),
			}
			for mi, mod := range models {
				modSpec := ModelSpec{
					Name: asString(mod["name"]),
					Path: asString(mod["path"]),
				}
				for _, ctxSize := range contexts {
					for _, variant := range variants {
						tid := fmt.Sprintf("%s--e%dm%d--c%d--%s", gid, ei, mi, ctxSize, variant.Label)
						if seenIDs[tid] {
							return nil, &evidence.ContractError{
								Field:  "matrix_plan.groups",
								Reason: "context sizes must be unique within a group",
							}
						}
						seenIDs[tid] = true
						extra := make([]string, len(variant.Args))
						copy(extra, variant.Args)
						trials = append(trials, Trial{
							TrialID:     tid,
							Group:       gid,
							Engine:      engSpec,
							Model:       modSpec,
							ContextSize: ctxSize,
							Variant:     variant.Label,
							ExtraArgs:   extra,
							GPULayers:   gpuLayers,
							MinSpeedTPS: minSpeed,
							Preflight:   policy,
						})
					}
				}
			}
		}
	}
	return trials, nil
}

func extractVariants(group map[string]any) []VariantSpec {
	rawVars, ok := asSliceOfMaps(group["variants"])
	if !ok || len(rawVars) == 0 {
		return []VariantSpec{{Label: "default", Args: []string{}}}
	}
	out := make([]VariantSpec, 0, len(rawVars))
	for _, v := range rawVars {
		args, _ := asStringSlice(v["args"])
		if args == nil {
			args = []string{}
		}
		out = append(out, VariantSpec{Label: asString(v["label"]), Args: args})
	}
	return out
}

func parsePreflightPolicy(m map[string]any) PreflightPolicy {
	if m == nil {
		return PreflightPolicy{}
	}
	forbid, _ := asStringSlice(m["forbid_processes"])
	return PreflightPolicy{
		MinAvailableRAMGiB: optionalFloat(m["min_available_ram_gib"]),
		MinFreeVRAMGiB:     optionalFloat(m["min_free_vram_gib"]),
		ForbidProcesses:    forbid,
	}
}

func mergeMaps(base, override map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asSliceOfMaps(v any) ([]map[string]any, bool) {
	switch x := v.(type) {
	case []map[string]any:
		return x, true
	case []any:
		out := make([]map[string]any, 0, len(x))
		for _, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, m)
		}
		return out, true
	default:
		return nil, false
	}
}

func asStringSlice(v any) ([]string, bool) {
	switch x := v.(type) {
	case []string:
		out := make([]string, len(x))
		copy(out, x)
		return out, true
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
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
	default:
		return 0, false
	}
}

func optionalInt(v any) *int {
	if v == nil {
		return nil
	}
	if n, ok := strictInt64(v); ok {
		i := int(n)
		return &i
	}
	return nil
}

func optionalFloat(v any) *float64 {
	if v == nil {
		return nil
	}
	if f, ok := asFloat64(v); ok {
		return &f
	}
	return nil
}

func extractIntSlice(v any, field string) ([]int, error) {
	switch x := v.(type) {
	case []int:
		out := make([]int, len(x))
		copy(out, x)
		return out, nil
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
				return nil, &evidence.ContractError{
					Field:  fmt.Sprintf("%s[%d]", field, i),
					Reason: "invalid type or non-finite number",
				}
			}
			out = append(out, int(n))
		}
		return out, nil
	default:
		return nil, &evidence.ContractError{Field: field, Reason: "must be an array of integers"}
	}
}
