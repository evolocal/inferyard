package analysis

import "slices"

var (
	validScoreCategories = []string{
		"instruction", "extraction", "qa", "math",
		"classification", "structured", "performance", "svg",
		"os_windows", "os_linux", "os_macos",
	}
	validScoreQualityStates = []string{"pass", "fail", "unscorable", "not_applicable"}
	scoreRequiredKeys       = []string{
		"schema_version", "category", "scorer_id", "scorer_version", "scorer_sha256",
		"quality_state", "format_ok", "content_ok", "json_parse_ok", "schema_ok",
		"rule_results", "field_results", "constraint_results",
		"expected_label", "predicted_label", "explanation", "reason",
	}
)

// ValidateScoreDocument validates a score object against the frozen SCORE schema and semantics.
func ValidateScoreDocument(score map[string]any) error {
	if score == nil {
		return &ContractError{Field: "score.schema_version", Reason: "unsupported schema version; explicit migration required"}
	}
	if sv, ok := strictInt(score["schema_version"]); !ok || sv != SchemaVersion {
		return &ContractError{Field: "score.schema_version", Reason: "unsupported schema version; explicit migration required"}
	}
	for _, k := range scoreRequiredKeys {
		if _, exists := score[k]; !exists {
			return &ContractError{Field: "score." + k, Reason: "required field missing"}
		}
	}
	if len(score) != len(scoreRequiredKeys) {
		return &ContractError{Field: "score", Reason: "unknown field"}
	}
	cat, ok := score["category"].(string)
	if !ok || !slices.Contains(validScoreCategories, cat) {
		return &ContractError{Field: "score.category", Reason: "unsupported enum value"}
	}
	for _, k := range []string{"scorer_id", "scorer_version"} {
		if s, ok := score[k].(string); !ok || s == "" {
			return &ContractError{Field: "score." + k, Reason: "must not be empty"}
		}
	}
	if !IsHex(score["scorer_sha256"], 64) {
		return &ContractError{Field: "score.scorer_sha256", Reason: "invalid format"}
	}
	qState, ok := score["quality_state"].(string)
	if !ok || !slices.Contains(validScoreQualityStates, qState) {
		return &ContractError{Field: "score.quality_state", Reason: "unsupported enum value"}
	}
	for _, k := range []string{"format_ok", "content_ok", "json_parse_ok", "schema_ok"} {
		if v := score[k]; v != nil {
			if _, ok := v.(bool); !ok {
				return &ContractError{Field: "score." + k, Reason: "invalid type"}
			}
		}
	}
	for _, k := range []string{"expected_label", "predicted_label", "reason"} {
		if v := score[k]; v != nil {
			if s, ok := v.(string); !ok || s == "" {
				return &ContractError{Field: "score." + k, Reason: "invalid label"}
			}
		}
	}
	if _, ok := score["explanation"].(string); !ok {
		return &ContractError{Field: "score.explanation", Reason: "invalid type"}
	}
	if err := validateRuleResults(score["rule_results"]); err != nil {
		return err
	}
	if err := validateNamedBoolResults(score["field_results"], "field_results", "path", true); err != nil {
		return err
	}
	if err := validateNamedBoolResults(score["constraint_results"], "constraint_results", "rule", false); err != nil {
		return err
	}
	if qState == "unscorable" && asString(score["reason"]) == "" {
		return &ContractError{Field: "score.reason", Reason: "unscorable output requires reason"}
	}
	isUnscored := slices.Contains(nonQualityCategories, cat)
	if isUnscored != (qState == "not_applicable") {
		return &ContractError{Field: "score.quality_state", Reason: "unscored category must be not applicable"}
	}
	return nil
}

func validateRuleResults(raw any) error {
	items, ok := sliceOfMaps(raw)
	if !ok {
		return &ContractError{Field: "score.rule_results", Reason: "invalid type"}
	}
	for _, m := range items {
		if len(m) != 5 {
			return &ContractError{Field: "score.rule_results", Reason: "invalid rule result"}
		}
		if s, ok := m["rule"].(string); !ok || s == "" {
			return &ContractError{Field: "score.rule_results.rule", Reason: "must not be empty"}
		}
		if _, ok := m["passed"].(bool); !ok {
			return &ContractError{Field: "score.rule_results.passed", Reason: "invalid type"}
		}
		for _, k := range []string{"expected", "observed", "reason"} {
			if _, ok := m[k].(string); !ok {
				return &ContractError{Field: "score.rule_results." + k, Reason: "invalid type"}
			}
		}
	}
	return nil
}

func validateNamedBoolResults(raw any, field, key string, allowEmpty bool) error {
	items, ok := sliceOfMaps(raw)
	if !ok {
		return &ContractError{Field: "score." + field, Reason: "invalid type"}
	}
	for _, m := range items {
		if len(m) != 2 {
			return &ContractError{Field: "score." + field, Reason: "invalid entry"}
		}
		s, ok := m[key].(string)
		if !ok || (!allowEmpty && s == "") {
			return &ContractError{Field: "score." + field + "." + key, Reason: "invalid value"}
		}
		if _, ok := m["passed"].(bool); !ok {
			return &ContractError{Field: "score." + field + ".passed", Reason: "invalid type"}
		}
	}
	return nil
}

func sliceOfMaps(raw any) ([]map[string]any, bool) {
	switch s := raw.(type) {
	case []map[string]any:
		return s, true
	case []any:
		out := make([]map[string]any, len(s))
		for i, item := range s {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out[i] = m
		}
		return out, true
	default:
		return nil, false
	}
}
