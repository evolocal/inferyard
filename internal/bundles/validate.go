package bundles

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/osenv"
	"inferyard/internal/scoring"
)

var (
	validNameRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	fieldNameRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	jsonPointerRe = regexp.MustCompile(`^(?:/(?:[^~/]|~[01])*)*$`)
	arrayIndexRe  = regexp.MustCompile(`^(?:0|[1-9][0-9]*)$`)

	instructionRuleKeys = []string{
		"literal_contains",
		"literal_forbidden",
		"nonempty_line_count",
		"min_chars",
		"max_chars",
		"regex_matches",
		"regex_forbidden",
		"line_prefixes",
		"line_suffixes",
	}
)

// ContentHash computes the canonical SHA-256 digest of a bundle with review_records stripped.
func ContentHash(doc map[string]any) (string, error) {
	if doc == nil {
		return "", &ContractError{Field: "bundle", Reason: "bundle must be a JSON object"}
	}
	cleaned := make(map[string]any, len(doc))
	for k, v := range doc {
		if k == "review_records" {
			continue
		}
		cleaned[k] = v
	}
	return canonicaljson.Digest(cleaned, false)
}

// ValidateBundleBytes strictly parses raw UTF-8 JSON, checks bundle.schema.json,
// and validates all semantic bundle invariants.
func ValidateBundleBytes(raw []byte) (map[string]any, error) {
	return validateBundleBytesWithName(raw, "")
}

func validateBundleBytesWithName(raw []byte, name string) (map[string]any, error) {
	doc, err := parseStrictObject(raw, bundleJSONField(name))
	if err != nil {
		return nil, err
	}
	if err := validateBundleSchema(doc); err != nil {
		return nil, err
	}
	if err := validateBundleSemantics(doc, name); err != nil {
		return nil, err
	}
	return doc, nil
}

// ValidateBundleSemantics validates all non-schema semantic invariants of a parsed bundle.
func ValidateBundleSemantics(doc map[string]any) error {
	return validateBundleSemantics(doc, "")
}

func validateBundleSemantics(doc map[string]any, name string) error {
	if doc == nil {
		return &ContractError{Field: "bundle", Reason: "bundle must be a JSON object"}
	}
	cases, ok := asSlice(doc["cases"])
	if !ok || len(cases) == 0 {
		return &ContractError{Field: "bundle.cases", Reason: "too few items"}
	}
	protocol, ok := doc["task_protocol"].(string)
	if !ok || (protocol != "quality" && protocol != "performance") {
		return &ContractError{Field: "bundle.task_protocol", Reason: "unsupported enum value"}
	}
	seen := make(map[string]struct{}, len(cases))
	for idx, rawCase := range cases {
		cm, ok := rawCase.(map[string]any)
		if !ok {
			return &ContractError{Field: fmt.Sprintf("bundle.cases[%d]", idx), Reason: "invalid type or non-finite number"}
		}
		if err := validateCaseSemantics(cm, fmt.Sprintf("bundle.cases[%d]", idx)); err != nil {
			return err
		}
		cid, ok := cm["case_id"].(string)
		if !ok || cid == "" {
			return &ContractError{Field: fmt.Sprintf("bundle.cases[%d].case_id", idx), Reason: "required field missing"}
		}
		if _, dup := seen[cid]; dup {
			return &ContractError{Field: "bundle.cases", Reason: "duplicate case_id"}
		}
		seen[cid] = struct{}{}
		cat, _ := cm["category"].(string)
		if (cat == "performance") != (protocol == "performance") {
			return &ContractError{Field: "bundle.task_protocol", Reason: "mixed quality and performance tasks"}
		}
	}
	return checkContextSpeedProfile(doc, name, "")
}

func checkContextSpeedProfile(doc map[string]any, name, precomputedDigest string) error {
	hints := EffectiveExecutionHints(doc, name)
	if profile, _ := hints["profile"].(string); profile != ContextSpeedProfile {
		return nil
	}
	digest := precomputedDigest
	if digest == "" {
		var err error
		digest, err = ContentHash(doc)
		if err != nil {
			return err
		}
	}
	protocol, _ := doc["task_protocol"].(string)
	bundleID, _ := doc["bundle_id"].(string)
	version, _ := doc["version"].(string)
	if protocol != "performance" ||
		bundleID != ContextSpeedBundleID ||
		version != ContextSpeedBundleVersion ||
		digest != ContextSpeedContentSHA256 {
		field := "bundle.execution_hints.profile"
		if name != "" {
			field = fmt.Sprintf("bundle.%s.execution_hints.profile", name)
		}
		return &ContractError{
			Field:  field,
			Reason: "context-speed.v1 profile requires the frozen zh-context-speed bundle identity",
		}
	}
	return nil
}

func validateCaseSemantics(cm map[string]any, path string) error {
	cat, _ := cm["category"].(string)
	rules, ok := cm["rules"].(map[string]any)
	if !ok {
		return &ContractError{Field: path + ".rules", Reason: "invalid type or non-finite number"}
	}
	switch cat {
	case "svg", "performance", "qa":
		return nil
	case "instruction":
		return validateInstructionCase(path, rules)
	case "extraction":
		return validateExtractionCase(path, rules)
	case "math":
		return validateMathCase(rules)
	case "classification":
		return validateClassificationCase(rules)
	case "structured":
		return validateStructuredCase(rules)
	case "os_windows", "os_linux", "os_macos":
		return validateOSOpsCase(path, cat, rules)
	default:
		return &ContractError{Field: path + ".category", Reason: "unsupported enum value"}
	}
}

func validateOSOpsCase(path, cat string, rules map[string]any) error {
	wantOS := map[string]osenv.OSKind{
		"os_windows": osenv.OSWindows,
		"os_linux":   osenv.OSLinux,
		"os_macos":   osenv.OSMacOS,
	}[cat]
	rawState, err := json.Marshal(rules["initial_state"])
	if err != nil {
		return &ContractError{Field: path + ".rules.initial_state", Reason: "invalid initial_state object"}
	}
	var st osenv.State
	if err := json.Unmarshal(rawState, &st); err != nil {
		return &ContractError{Field: path + ".rules.initial_state", Reason: "cannot decode virtual OS state"}
	}
	if st.OS != wantOS {
		return &ContractError{Field: path + ".rules.initial_state.os", Reason: fmt.Sprintf("expected os %q for category %q", wantOS, cat)}
	}
	if strings.TrimSpace(st.Cwd) == "" || strings.TrimSpace(st.HomeDir) == "" {
		return &ContractError{Field: path + ".rules.initial_state", Reason: "cwd and home_dir must be non-empty"}
	}
	assertions, ok := asSlice(rules["assertions"])
	if !ok || len(assertions) == 0 {
		return &ContractError{Field: path + ".rules.assertions", Reason: "at least one assertion is required"}
	}
	return nil
}

func validateInstructionCase(path string, rules map[string]any) error {
	hasRule := false
	for _, key := range instructionRuleKeys {
		v, exists := rules[key]
		if !exists || v == nil {
			continue
		}
		if s, ok := asSlice(v); ok {
			if len(s) > 0 {
				hasRule = true
				break
			}
			continue
		}
		hasRule = true
		break
	}
	if !hasRule {
		return &ContractError{Field: path + ".rules", Reason: "at least one rule required"}
	}
	lo, hasLo, loErr := optionalInt64(rules, "min_chars", path+".rules.min_chars")
	if loErr != nil {
		return loErr
	}
	hi, hasHi, hiErr := optionalInt64(rules, "max_chars", path+".rules.max_chars")
	if hiErr != nil {
		return hiErr
	}
	if hasLo && hasHi && lo > hi {
		return &ContractError{Field: path + ".rules", Reason: "min_chars must not exceed max_chars"}
	}
	for _, key := range []string{"regex_matches", "regex_forbidden"} {
		pats, err := optionalStringSlice(rules, key, path+".rules."+key)
		if err != nil {
			return err
		}
		for _, pat := range pats {
			if _, err := scoring.CompilePythonRegex(pat); err != nil {
				return &ContractError{Field: path + ".rules." + key, Reason: "invalid regex pattern"}
			}
		}
	}
	lineCount, hasLineCount, lcErr := optionalInt64(rules, "nonempty_line_count", path+".rules.nonempty_line_count")
	if lcErr != nil {
		return lcErr
	}
	for _, key := range []string{"line_prefixes", "line_suffixes"} {
		items, err := optionalStringSlice(rules, key, path+".rules."+key)
		if err != nil {
			return err
		}
		if hasLineCount && len(items) > 0 && int64(len(items)) != lineCount {
			return &ContractError{Field: path + ".rules." + key, Reason: "line rule count differs from nonempty_line_count"}
		}
	}
	return nil
}

func validateExtractionCase(path string, rules map[string]any) error {
	fields, ok := rules["fields"].(map[string]any)
	if !ok || len(fields) == 0 {
		return &ContractError{Field: path + ".rules.fields", Reason: "too few fields"}
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fm, ok := fields[k].(map[string]any)
		if !ok {
			return &ContractError{Field: fieldPath(path+".rules.fields", k), Reason: "invalid type or non-finite number"}
		}
		kind, _ := fm["type"].(string)
		if !matchesJSONType(fm["value"], kind) {
			return &ContractError{Field: fieldPath(path+".rules.fields", k), Reason: "reference value does not match declared type"}
		}
	}
	return nil
}

func validateMathCase(rules map[string]any) error {
	aliases, err := optionalStringSlice(rules, "unit_aliases", "case.rules.unit_aliases")
	if err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(aliases))
	for _, u := range aliases {
		if _, dup := seen[u]; dup {
			return &ContractError{Field: "case.rules.unit_aliases", Reason: "duplicate unit alias"}
		}
		seen[u] = struct{}{}
	}
	for _, u := range aliases {
		if u != strings.TrimSpace(u) {
			return &ContractError{Field: "case.rules.unit_aliases", Reason: "unit aliases must not have edge whitespace"}
		}
	}
	return nil
}

func validateClassificationCase(rules map[string]any) error {
	labels, err := optionalStringSlice(rules, "labels", "case.rules.labels")
	if err != nil {
		return err
	}
	expected, _ := rules["expected"].(string)
	seen := make(map[string]struct{}, len(labels))
	for _, lbl := range labels {
		if _, dup := seen[lbl]; dup {
			return &ContractError{Field: "case.rules.labels", Reason: "duplicate label or unknown reference"}
		}
		seen[lbl] = struct{}{}
	}
	if !slices.Contains(labels, expected) {
		return &ContractError{Field: "case.rules.labels", Reason: "duplicate label or unknown reference"}
	}
	for _, lbl := range labels {
		if lbl != strings.TrimSpace(lbl) {
			return &ContractError{Field: "case.rules.labels", Reason: "labels must not have edge whitespace"}
		}
	}
	return nil
}
