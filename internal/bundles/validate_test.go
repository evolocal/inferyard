package bundles

import (
	"errors"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
)

func baseQualityBundle(cases ...map[string]any) map[string]any {
	caseList := make([]any, len(cases))
	for i, c := range cases {
		caseList[i] = c
	}
	return map[string]any{
		"schema_version": 3,
		"bundle_id":      "en-test-v1",
		"version":        "1.0.0",
		"language":       "en-US",
		"license_note":   "Synthetic unit test bundle.",
		"task_protocol":  "quality",
		"answer_policy": map[string]any{
			"instruction_newlines":  "crlf_to_lf",
			"strip_line_edges":      true,
			"ignore_empty_lines":    true,
			"unicode_normalization": "none",
			"reasoning":             "separate_channel_excluded_content_unchanged",
		},
		"cases": caseList,
	}
}

func validInstructionCase(id string) map[string]any {
	return map[string]any{
		"case_id":          id,
		"category":         "instruction",
		"prompt":           "Say hello.",
		"reference_answer": "hello",
		"rules": map[string]any{
			"literal_contains":    []any{"hello"},
			"literal_forbidden":   []any{},
			"nonempty_line_count": 1,
		},
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := canonicaljson.MarshalCompact(v)
	if err != nil {
		t.Fatalf("marshal test doc: %v", err)
	}
	return b
}

func assertContractFail(t *testing.T, name string, raw []byte, wantFieldSubstr, wantReasonSubstr string) {
	t.Helper()
	_, err := ValidateBundleBytes(raw)
	if err == nil {
		t.Fatalf("%s: expected ContractError, got nil", name)
	}
	var ce *ContractError
	if !errors.As(err, &ce) {
		t.Fatalf("%s: expected *ContractError, got %T (%v)", name, err, err)
	}
	if wantFieldSubstr != "" && !strings.Contains(ce.Field, wantFieldSubstr) {
		t.Fatalf("%s: ContractError.Field = %q, want substring %q (reason=%q)", name, ce.Field, wantFieldSubstr, ce.Reason)
	}
	if wantReasonSubstr != "" && !strings.Contains(ce.Reason, wantReasonSubstr) {
		t.Fatalf("%s: ContractError.Reason = %q, want substring %q (field=%q)", name, ce.Reason, wantReasonSubstr, ce.Field)
	}
}

func TestValidateBundleStrictJSONErrors(t *testing.T) {
	assertContractFail(t, "invalid_utf8", []byte{0xff, 0xfe, 0x00}, "document", "invalid JSON")
	assertContractFail(t, "duplicate_key", []byte(`{"a":1,"a":2}`), "document", "duplicate")
	assertContractFail(t, "nan_literal", []byte(`{"a":NaN}`), "document", "invalid JSON")
	assertContractFail(t, "overflow_float", []byte(`{"a":1e309}`), "document", "non-finite")
	assertContractFail(t, "trailing_tokens", []byte(`{}{} `), "document", "trailing")
	assertContractFail(t, "root_array", []byte(`[1,2,3]`), "bundle", "")
	// Float 3.0 is NOT integer 3 in strict Python validation.
	raw := strings.Replace(string(mustMarshal(t, baseQualityBundle(validInstructionCase("c1")))), `"schema_version":3`, `"schema_version":3.0`, 1)
	assertContractFail(t, "float_schema_version", []byte(raw), "bundle.schema_version", "")
}

func TestValidateBundleProtocolAndDuplicateCaseID(t *testing.T) {
	dup := baseQualityBundle(validInstructionCase("dup-1"), validInstructionCase("dup-1"))
	assertContractFail(t, "duplicate_case_id", mustMarshal(t, dup), "bundle.cases", "duplicate case_id")

	mixedQuality := baseQualityBundle(map[string]any{
		"case_id":          "perf-1",
		"category":         "performance",
		"prompt":           "Generate text.",
		"reference_answer": "",
		"rules":            map[string]any{"output_target_tokens": 256},
	})
	assertContractFail(t, "quality_with_perf_case", mustMarshal(t, mixedQuality), "bundle.task_protocol", "mixed quality and performance")

	mixedPerf := baseQualityBundle(validInstructionCase("inst-1"))
	mixedPerf["task_protocol"] = "performance"
	assertContractFail(t, "perf_with_quality_case", mustMarshal(t, mixedPerf), "bundle.task_protocol", "mixed quality and performance")
}

func TestValidateInstructionInvariants(t *testing.T) {
	// Empty rules rejected
	empty := validInstructionCase("inst-empty")
	empty["rules"] = map[string]any{
		"literal_contains":    []any{},
		"literal_forbidden":   []any{},
		"nonempty_line_count": nil,
	}
	assertContractFail(t, "empty_rules", mustMarshal(t, baseQualityBundle(empty)), "rules", "at least one rule required")

	// nonempty_line_count == 0 counts as a rule (matching Python 0 not in (None, [], ()))
	zeroLine := validInstructionCase("inst-zero")
	zeroLine["rules"] = map[string]any{
		"literal_contains":    []any{},
		"literal_forbidden":   []any{},
		"nonempty_line_count": 0,
	}
	if _, err := ValidateBundleBytes(mustMarshal(t, baseQualityBundle(zeroLine))); err != nil {
		t.Fatalf("nonempty_line_count=0 should be valid, got: %v", err)
	}

	// min_chars > max_chars rejected
	badChars := validInstructionCase("inst-chars")
	badChars["rules"].(map[string]any)["min_chars"] = 20
	badChars["rules"].(map[string]any)["max_chars"] = 10
	assertContractFail(t, "min_gt_max", mustMarshal(t, baseQualityBundle(badChars)), "rules", "min_chars must not exceed max_chars")

	// Invalid regex in regex_matches and regex_forbidden
	badRe := validInstructionCase("inst-re")
	badRe["rules"].(map[string]any)["regex_matches"] = []any{"[unclosed"}
	assertContractFail(t, "bad_regex_matches", mustMarshal(t, baseQualityBundle(badRe)), "regex_matches", "invalid regex pattern")

	badReForb := validInstructionCase("inst-re-forb")
	badReForb["rules"].(map[string]any)["regex_forbidden"] = []any{"(unclosed"}
	assertContractFail(t, "bad_regex_forbidden", mustMarshal(t, baseQualityBundle(badReForb)), "regex_forbidden", "invalid regex pattern")

	// line_prefixes / line_suffixes length mismatch with nonempty_line_count
	badPref := validInstructionCase("inst-pref")
	badPref["rules"].(map[string]any)["nonempty_line_count"] = 2
	badPref["rules"].(map[string]any)["line_prefixes"] = []any{"A:"}
	assertContractFail(t, "line_prefixes_mismatch", mustMarshal(t, baseQualityBundle(badPref)), "line_prefixes", "line rule count differs")

	badSuff := validInstructionCase("inst-suff")
	badSuff["rules"].(map[string]any)["nonempty_line_count"] = 2
	badSuff["rules"].(map[string]any)["line_suffixes"] = []any{".", "!", "?"}
	assertContractFail(t, "line_suffixes_mismatch", mustMarshal(t, baseQualityBundle(badSuff)), "line_suffixes", "line rule count differs")

	// Empty line_prefixes with nonempty_line_count set is allowed (matches Python `if line_count is not None and items`)
	okEmptyPref := validInstructionCase("inst-empty-pref")
	okEmptyPref["rules"].(map[string]any)["nonempty_line_count"] = 2
	okEmptyPref["rules"].(map[string]any)["line_prefixes"] = []any{}
	if _, err := ValidateBundleBytes(mustMarshal(t, baseQualityBundle(okEmptyPref))); err != nil {
		t.Fatalf("empty line_prefixes should be allowed, got: %v", err)
	}
}

func TestValidateExtractionTypeStrictness(t *testing.T) {
	makeExt := func(declaredType string, val any) map[string]any {
		return baseQualityBundle(map[string]any{
			"case_id":          "ext-1",
			"category":         "extraction",
			"prompt":           "Extract JSON.",
			"reference_answer": `{"x":1}`,
			"rules": map[string]any{
				"fields": map[string]any{
					"x": map[string]any{"type": declaredType, "value": val},
				},
				"allow_extra_fields": false,
			},
		})
	}
	// Valid combinations
	for _, tc := range []struct {
		typ string
		val any
	}{
		{"string", "abc"},
		{"integer", 42},
		{"number", 42},
		{"number", 3.14},
		{"boolean", true},
		{"null", nil},
	} {
		if _, err := ValidateBundleBytes(mustMarshal(t, makeExt(tc.typ, tc.val))); err != nil {
			t.Fatalf("extraction (%s, %#v) should be valid: %v", tc.typ, tc.val, err)
		}
	}
	// Invalid strict type mismatches (bool != int, float 1.0 != int, bool != number, string != int)
	assertContractFail(t, "bool_as_int", mustMarshal(t, makeExt("integer", true)), "rules.fields.x", "does not match declared type")
	assertContractFail(t, "bool_as_number", mustMarshal(t, makeExt("number", false)), "rules.fields.x", "does not match declared type")
	assertContractFail(t, "float_as_int", mustMarshal(t, makeExt("integer", 1.0)), "rules.fields.x", "does not match declared type")
	assertContractFail(t, "str_as_int", mustMarshal(t, makeExt("integer", "1")), "rules.fields.x", "does not match declared type")
	assertContractFail(t, "null_as_str", mustMarshal(t, makeExt("string", nil)), "rules.fields.x", "does not match declared type")
}

func TestValidateMathAndClassificationInvariants(t *testing.T) {
	makeMath := func(aliases []any) map[string]any {
		return baseQualityBundle(map[string]any{
			"case_id":          "math-1",
			"category":         "math",
			"prompt":           "Compute.",
			"reference_answer": "5 m",
			"rules": map[string]any{
				"expected":           5,
				"absolute_tolerance": 0,
				"relative_tolerance": 0,
				"unit":               "m",
				"unit_aliases":       aliases,
			},
		})
	}
	assertContractFail(t, "dup_unit_alias", mustMarshal(t, makeMath([]any{"米", "米"})), "unit_aliases", "duplicate unit alias")
	assertContractFail(t, "padded_unit_alias", mustMarshal(t, makeMath([]any{" 米"})), "unit_aliases", "edge whitespace")

	makeCls := func(labels []any, expected string) map[string]any {
		return baseQualityBundle(map[string]any{
			"case_id":          "cls-1",
			"category":         "classification",
			"prompt":           "Classify.",
			"reference_answer": expected,
			"rules": map[string]any{
				"labels":   labels,
				"expected": expected,
			},
		})
	}
	assertContractFail(t, "dup_labels", mustMarshal(t, makeCls([]any{"A", "A"}, "A")), "labels", "duplicate label or unknown reference")
	assertContractFail(t, "unknown_expected", mustMarshal(t, makeCls([]any{"A", "B"}, "C")), "labels", "duplicate label or unknown reference")
	assertContractFail(t, "padded_label", mustMarshal(t, makeCls([]any{"A ", "B"}, "B")), "labels", "edge whitespace")
}

func TestValidateStructuredInvariants(t *testing.T) {
	makeStruct := func(sch map[string]any, exp any, fields []any) map[string]any {
		return baseQualityBundle(map[string]any{
			"case_id":          "struct-1",
			"category":         "structured",
			"prompt":           "Return JSON.",
			"reference_answer": `{}`,
			"rules": map[string]any{
				"json_schema":    sch,
				"expected":       exp,
				"fields":         fields,
				"array_matching": "ordered",
			},
		})
	}
	validSch := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"a":  map[string]any{"type": "object", "properties": map[string]any{"b": map[string]any{"type": "integer"}}},
			"ab": map[string]any{"type": "string"},
		},
		"required":             []any{"a", "ab"},
		"additionalProperties": false,
	}
	validExp := map[string]any{"a": map[string]any{"b": 1}, "ab": "ok"}

	// Non-overlapping prefix-sharing sibling names (/a and /ab) must be valid.
	if _, err := ValidateBundleBytes(mustMarshal(t, makeStruct(validSch, validExp, []any{"/a", "/ab"}))); err != nil {
		t.Fatalf("/a and /ab should not overlap: %v", err)
	}

	// Forbidden $ref / $dynamicRef / $recursiveRef
	for _, refKey := range []string{"$ref", "$dynamicRef", "$recursiveRef"} {
		badRefSch := map[string]any{
			"type":       "object",
			"properties": map[string]any{"a": map[string]any{refKey: "#/$defs/x"}},
		}
		assertContractFail(t, "forbidden_"+refKey, mustMarshal(t, makeStruct(badRefSch, validExp, []any{"/a"})), "json_schema", "references are not supported")
	}

	// Invalid Draft 2020-12 schema
	assertContractFail(t, "invalid_schema", mustMarshal(t, makeStruct(map[string]any{"type": "bogus"}, validExp, []any{"/a"})), "json_schema", "invalid JSON Schema")
	assertContractFail(t, "invalid_minimum_schema", mustMarshal(t, makeStruct(map[string]any{"minimum": "nope"}, validExp, []any{"/a"})), "json_schema", "invalid JSON Schema")

	// Expected violates schema
	assertContractFail(t, "expected_violates_schema", mustMarshal(t, makeStruct(validSch, map[string]any{"a": map[string]any{"b": "not-int"}, "ab": "ok"}, []any{"/a"})), "expected", "reference violates schema")

	// Duplicate, invalid pointer, absent path, overlapping paths
	assertContractFail(t, "dup_fields", mustMarshal(t, makeStruct(validSch, validExp, []any{"/ab", "/ab"})), "fields", "duplicate scored path")
	assertContractFail(t, "bad_pointer_no_slash", mustMarshal(t, makeStruct(validSch, validExp, []any{"ab"})), "fields", "invalid JSON pointer")
	assertContractFail(t, "bad_pointer_escape", mustMarshal(t, makeStruct(validSch, validExp, []any{"/a~2b"})), "fields", "invalid JSON pointer")
	assertContractFail(t, "absent_path", mustMarshal(t, makeStruct(validSch, validExp, []any{"/missing"})), "fields", "reference path absent")
	assertContractFail(t, "overlap_nested", mustMarshal(t, makeStruct(validSch, validExp, []any{"/a", "/a/b"})), "fields", "overlapping scored paths")
	assertContractFail(t, "overlap_root", mustMarshal(t, makeStruct(validSch, validExp, []any{"", "/ab"})), "fields", "overlapping scored paths")

	// Nesting depth > 64 rejected, depth == 64 allowed
	deep64 := buildNestedArray(64)
	deep65 := buildNestedArray(65)
	anySch := map[string]any{"type": "array"}
	if _, err := ValidateBundleBytes(mustMarshal(t, makeStruct(anySch, deep64, []any{""}))); err != nil {
		t.Fatalf("depth 64 should be allowed: %v", err)
	}
	assertContractFail(t, "depth_65", mustMarshal(t, makeStruct(anySch, deep65, []any{""})), "case.rules", "nesting limit exceeded")
}

func buildNestedArray(depth int) any {
	var cur any = []any{}
	for i := 0; i < depth; i++ {
		cur = []any{cur}
	}
	return cur
}

func TestValidateBundleSchemaErrorSanitization(t *testing.T) {
	// Missing required field maps cleanly to bundle.bundle_id
	missingID := baseQualityBundle(validInstructionCase("c1"))
	delete(missingID, "bundle_id")
	assertContractFail(t, "missing_bundle_id", mustMarshal(t, missingID), "bundle.bundle_id", "required field missing")

	// Rejected sensitive value must never appear in ContractError.Error()
	const secret = "secret_token_do_not_leak!"
	badLang := baseQualityBundle(validInstructionCase("c1"))
	badLang["language"] = secret
	_, err := ValidateBundleBytes(mustMarshal(t, badLang))
	var ce *ContractError
	if !errors.As(err, &ce) || ce.Field != "bundle.language" || ce.Reason != "invalid format" {
		t.Fatalf("bad language err = %v, want bundle.language: invalid format", err)
	}
	if strings.Contains(ce.Error(), secret) {
		t.Fatalf("ContractError leaked rejected value: %s", ce.Error())
	}

	// Duplicate JSON key with secret key name must not leak key name
	_, err = ValidateBundleBytes([]byte(`{"` + secret + `":1,"` + secret + `":2}`))
	if !errors.As(err, &ce) || strings.Contains(ce.Error(), secret) {
		t.Fatalf("duplicate key leaked secret or wrong error: %v", err)
	}

	// Unknown field with invalid identifier name maps to <unknown-field>
	extraField := baseQualityBundle(validInstructionCase("c1"))
	extraField["bad-key-secret!"] = "x"
	_, err = ValidateBundleBytes(mustMarshal(t, extraField))
	if !errors.As(err, &ce) || ce.Field != "bundle.<unknown-field>" || ce.Reason != "unknown field" {
		t.Fatalf("unknown field err = %v, want bundle.<unknown-field>: unknown field", err)
	}
}
