package scoring

import (
	"regexp"
	"slices"
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"

	"inferyard/internal/contracts/canonicaljson"
)

var mathExactNumberRe = regexp.MustCompile(`^` + numPatternStr + `$`)

func finalizeStandardCategory(res map[string]any) {
	rr, _ := res["rule_results"].([]map[string]any)
	passed := len(rr) > 0 && allRulesPassed(rr)
	if passed {
		res["quality_state"] = "pass"
		res["explanation"] = "all_required_rules_matched"
	} else {
		res["quality_state"] = "fail"
		res["explanation"] = "required_rule_failed"
	}
	res["content_ok"] = passed
}

func scoreRuleCategory(pc preparedCase, answer string, policy, res map[string]any, declaredLine bool) error {
	spec := mapField(pc.data, "rules")
	var (
		rules     []map[string]any
		formatOK  any
		contentOK bool
		err       error
	)
	if stringField(pc.data, "category") == "instruction" {
		rules, err = scoreInstructionRules(spec, answer, policy, declaredLine, pc.regexes)
		if err != nil {
			return err
		}
		formatOK = nil
		contentOK = allRulesPassed(rules)
		constraints := make([]map[string]any, 0, len(rules))
		for _, r := range rules {
			if r["rule"] != "nonempty_final_answer" {
				constraints = append(constraints, map[string]any{"rule": r["rule"], "passed": r["passed"]})
			}
		}
		res["constraint_results"] = constraints
	} else {
		parsed, okFmt, extRules, fieldResults := scoreExtractionRules(spec, answer, pc.fieldOrder)
		rules = extRules
		formatOK = okFmt
		contentOK = okFmt && allRulesPassed(rules)
		res["json_parse_ok"] = parsed
		res["schema_ok"] = okFmt
		res["field_results"] = fieldResults
	}
	passed := allRulesPassed(rules)
	if passed {
		res["quality_state"] = "pass"
		res["explanation"] = "all_required_rules_matched"
	} else {
		res["quality_state"] = "fail"
		res["explanation"] = "required_rule_failed"
	}
	res["format_ok"] = formatOK
	res["content_ok"] = contentOK
	res["rule_results"] = rules
	res["reason"] = nil
	return nil
}

func scoreExtractionRules(spec map[string]any, answer string, fieldOrder []string) (bool, bool, []map[string]any, []map[string]any) {
	nonEmpty := strings.TrimSpace(answer) != ""
	rules := []map[string]any{makeRule("nonempty_final_answer", true, nonEmpty, nonEmpty)}
	val, err := canonicaljson.ParseStrict([]byte(answer))
	parsed := err == nil
	obj, isObj := val.(map[string]any)
	formatOK := parsed && isObj
	rules = append(rules, makeRule("json_object", true, formatOK, formatOK))
	if formatOK {
		var fieldRules []map[string]any
		formatOK, fieldRules = extractionFieldRules(spec, obj, fieldOrder)
		rules = append(rules, fieldRules...)
	}
	return parsed, formatOK, rules, extractionFieldResults(spec, parsed, obj, fieldOrder)
}

func resolveFieldOrder(fields map[string]any, preferred []string) []string {
	if len(preferred) == len(fields) && len(preferred) > 0 {
		valid := true
		for _, k := range preferred {
			if _, ok := fields[k]; !ok {
				valid = false
				break
			}
		}
		if valid {
			return preferred
		}
	}
	return sortedMapKeys(fields)
}

func extractionFieldRules(spec, obj map[string]any, fieldOrder []string) (bool, []map[string]any) {
	fields := mapField(spec, "fields")
	expectedKeys := sortedMapKeys(fields)
	iterKeys := resolveFieldOrder(fields, fieldOrder)
	actualKeys := sortedMapKeys(obj)
	allPresent := true
	for _, k := range expectedKeys {
		if _, ok := obj[k]; !ok {
			allPresent = false
			break
		}
	}
	allowExtra := boolField(spec, "allow_extra_fields")
	fieldsOK := allPresent && (allowExtra || len(actualKeys) == len(expectedKeys))
	out := []map[string]any{makeRule("field_set", expectedKeys, actualKeys, fieldsOK)}
	typesOK := true
	for _, k := range iterKeys {
		f := mapField(fields, k)
		v, exists := obj[k]
		expType := stringField(f, "type")
		typeOK := exists && matchesExpectedType(v, expType)
		typesOK = typesOK && typeOK
		out = append(out, makeRule("type:"+k, expType, pythonTypeName(v), typeOK))
		out = append(out, makeRule("value:"+k, f["value"], v, typeOK && TypedEqual(v, f["value"], false)))
	}
	return fieldsOK && typesOK, out
}

func extractionFieldResults(spec map[string]any, parsed bool, obj map[string]any, fieldOrder []string) []map[string]any {
	fields := mapField(spec, "fields")
	keys := resolveFieldOrder(fields, fieldOrder)
	results := make([]map[string]any, 0, len(keys))
	for _, name := range keys {
		f := mapField(fields, name)
		v, exists := obj[name]
		ok := parsed && obj != nil && exists && matchesExpectedType(v, stringField(f, "type")) && TypedEqual(v, f["value"], false)
		escaped := "/" + strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
		results = append(results, map[string]any{"path": escaped, "passed": ok})
	}
	return results
}

func scoreQA(item map[string]any, answer string, res map[string]any) {
	rules := mapField(item, "rules")
	mode := stringField(rules, "normalization")
	normFn := func(text string) string {
		switch mode {
		case "zh_strict":
			return normalizeZhStrict(text)
		case "nfkc_strip":
			return strings.TrimSpace(norm.NFKC.String(text))
		default:
			return strings.TrimSpace(text)
		}
	}
	obs := normFn(answer)
	answers := stringSliceField(rules, "answers")
	matched := false
	for _, a := range answers {
		if obs == normFn(a) {
			matched = true
			break
		}
	}
	res["rule_results"] = []map[string]any{makeRule("exact_match", answers, obs, matched)}
}

func scoreMath(item map[string]any, answer string, res map[string]any) {
	rules := mapField(item, "rules")
	raw := strings.TrimSpace(strings.TrimRight(stripOuterMD(strings.TrimSpace(strings.TrimRight(strings.TrimSpace(norm.NFKC.String(answer)), "。"))), "。"))
	primaryUnit := norm.NFKC.String(stringField(rules, "unit"))
	if primaryUnit != "" && !strings.HasSuffix(primaryUnit, ".") && strings.HasSuffix(raw, ".") {
		raw = strings.TrimSpace(raw[:len(raw)-1])
	}
	unitSet := map[string]bool{}
	var units []string
	addUnit := func(u string) {
		nu := norm.NFKC.String(u)
		if !unitSet[nu] {
			unitSet[nu] = true
			units = append(units, nu)
		}
	}
	addUnit(stringField(rules, "unit"))
	for _, alias := range stringSliceField(rules, "unit_aliases") {
		addUnit(alias)
	}
	numStr, matched := matchNumberWithUnits(raw, units)
	passed := false
	var observed any
	if matched {
		actualDec, errA := ParseExactDecimal(strings.ReplaceAll(numStr, ",", ""))
		expDec, errE := parseAnyDecimal(rules["expected"])
		absDec, errAbs := parseAnyDecimal(rules["absolute_tolerance"])
		relDec, errRel := parseAnyDecimal(rules["relative_tolerance"])
		if errA == nil && errE == nil && errAbs == nil && errRel == nil {
			passed = WithinTolerance(actualDec.Rat, expDec.Rat, absDec.Rat, relDec.Rat)
			observed = actualDec.String()
		}
	}
	res["format_ok"] = matched
	res["rule_results"] = []map[string]any{makeRule("numeric_with_unit", rules["expected"], observed, passed)}
}

func matchNumberWithUnits(raw string, units []string) (string, bool) {
	bestNum := ""
	matched := false
	for _, u := range units {
		if !strings.HasSuffix(raw, u) {
			continue
		}
		prefix := trimRightRegexSpace(raw[:len(raw)-len(u)])
		if prefix == "" {
			continue
		}
		if matched && len(prefix) <= len(bestNum) {
			continue
		}
		if mathExactNumberRe.MatchString(prefix) {
			bestNum = prefix
			matched = true
		}
	}
	return bestNum, matched
}

func trimRightRegexSpace(s string) string {
	end := len(s)
	for end > 0 {
		switch s[end-1] {
		case ' ', '\t', '\n', '\f', '\r':
			end--
		default:
			return s[:end]
		}
	}
	return ""
}

func parseAnyDecimal(v any) (ExactDecimal, error) {
	raw, err := canonicaljson.Marshal(v, canonicaljson.Options{})
	if err != nil {
		return ExactDecimal{}, err
	}
	return ParseExactDecimal(strings.Trim(string(raw), `"`))
}

func scoreClassification(item map[string]any, answer string, res map[string]any) {
	rules := mapField(item, "rules")
	labels := stringSliceField(rules, "labels")
	expected := stringField(rules, "expected")
	pred, matched := matchClassificationLabel(answer, labels)
	res["expected_label"] = expected
	if matched {
		res["predicted_label"] = pred
	} else {
		res["predicted_label"] = nil
	}
	res["format_ok"] = matched
	res["rule_results"] = []map[string]any{makeRule("label", expected, res["predicted_label"], matched && pred == expected)}
}

func matchClassificationLabel(answer string, labels []string) (string, bool) {
	raw := strings.TrimSpace(answer)
	if slices.Contains(labels, raw) {
		return raw, true
	}
	for _, text := range []string{raw, norm.NFKC.String(raw)} {
		cand := strings.TrimSpace(strings.TrimRight(stripOuterMD(strings.TrimSpace(strings.TrimRight(text, "。"))), "。"))
		if slices.Contains(labels, cand) {
			return cand, true
		}
		for _, pair := range quotePairs {
			if strings.HasPrefix(cand, pair[0]) && strings.HasSuffix(cand, pair[1]) && len(cand) >= len(pair[0])+len(pair[1]) {
				inner := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(cand[len(pair[0]):len(cand)-len(pair[1])]), "。"))
				if slices.Contains(labels, inner) {
					return inner, true
				}
			}
		}
	}
	return "", false
}

func scoreStructured(pc preparedCase, answer string, res map[string]any) {
	rules := mapField(pc.data, "rules")
	unordered := stringField(rules, "array_matching") == "unordered"
	val, err := canonicaljson.ParseStrict([]byte(answer))
	parsed := err == nil
	schemaOK := parsed && pc.validator != nil && pc.validator.Validate(val) == nil
	res["json_parse_ok"] = parsed
	res["schema_ok"] = schemaOK
	res["format_ok"] = schemaOK
	rr := []map[string]any{
		makeRule("json_parse", true, parsed, parsed),
		makeRule("json_schema", true, schemaOK, schemaOK),
	}
	fieldResults := []map[string]any{}
	for _, path := range stringSliceField(rules, "fields") {
		var observed any
		passed := false
		expVal, _ := Pointer(rules["expected"], path)
		if parsed {
			if obs, pErr := Pointer(val, path); pErr == nil {
				observed = obs
				passed = TypedEqual(observed, expVal, unordered)
			}
		}
		fieldResults = append(fieldResults, map[string]any{"path": path, "passed": passed})
		rr = append(rr, makeRule("field:"+path, expVal, observed, passed))
	}
	res["field_results"] = fieldResults
	res["rule_results"] = rr
}

func allRulesPassed(rules []map[string]any) bool {
	for _, r := range rules {
		if ok, _ := r["passed"].(bool); !ok {
			return false
		}
	}
	return true
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func copyMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
