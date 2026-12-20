package scoring

import (
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

func displayValue(v any) string {
	s, err := canonicaljson.MarshalDisplay(v)
	if err != nil {
		return "null"
	}
	return s
}

func makeRule(name string, expected, observed any, passed bool) map[string]any {
	reason := "not_matched"
	if passed {
		reason = "matched"
	}
	return map[string]any{
		"rule":     name,
		"expected": displayValue(expected),
		"observed": displayValue(observed),
		"passed":   passed,
		"reason":   reason,
	}
}

func instructionLines(norm string, policy map[string]any) []string {
	lines := strings.Split(norm, "\n")
	if boolField(policy, "strip_line_edges") {
		for i, line := range lines {
			lines[i] = strings.TrimSpace(line)
		}
	}
	if boolField(policy, "ignore_empty_lines") {
		kept := make([]string, 0, len(lines))
		for _, line := range lines {
			if line != "" {
				kept = append(kept, line)
			}
		}
		lines = kept
	}
	return lines
}

func instructionText(answer string, policy map[string]any) string {
	norm := strings.ReplaceAll(answer, "\r\n", "\n")
	lines := instructionLines(norm, policy)
	if len(lines) > 0 {
		return strings.Join(lines, "\n")
	}
	return strings.TrimSpace(norm)
}

func lineEdgeRules(lines []string, edges []string, kind string) []map[string]any {
	out := make([]map[string]any, 0, len(edges))
	for idx, edge := range edges {
		present := idx < len(lines)
		line := ""
		if present {
			line = lines[idx]
		}
		matched := false
		if present {
			if kind == "prefix" {
				matched = strings.HasPrefix(line, edge)
			} else {
				matched = strings.HasSuffix(line, edge)
			}
		}
		out = append(out, makeRule("line_"+kind+":"+itoa(idx+1), edge, line, matched))
	}
	return out
}

func instructionLineRules(norm string, spec, policy map[string]any) []map[string]any {
	lineCount, hasLineCount := optIntField(spec, "nonempty_line_count")
	prefixes := stringSliceField(spec, "line_prefixes")
	suffixes := stringSliceField(spec, "line_suffixes")
	if !hasLineCount && len(prefixes) == 0 && len(suffixes) == 0 {
		return nil
	}
	lines := instructionLines(norm, policy)
	var out []map[string]any
	if hasLineCount {
		out = append(out, makeRule("nonempty_line_count", lineCount, len(lines), len(lines) == lineCount))
	}
	out = append(out, lineEdgeRules(lines, prefixes, "prefix")...)
	out = append(out, lineEdgeRules(lines, suffixes, "suffix")...)
	return out
}

func instructionPatternRules(norm, stripped string, spec map[string]any, compiled map[string]*CompiledRegex) ([]map[string]any, error) {
	var out []map[string]any
	runeCount := utf8.RuneCountInString(stripped)
	if minChars, ok := optIntField(spec, "min_chars"); ok {
		out = append(out, makeRule("min_chars", minChars, runeCount, runeCount >= minChars))
	}
	if maxChars, ok := optIntField(spec, "max_chars"); ok {
		out = append(out, makeRule("max_chars", maxChars, runeCount, runeCount <= maxChars))
	}
	for _, pat := range stringSliceField(spec, "regex_matches") {
		matched, err := matchCompiledOrCompile(pat, norm, compiled)
		if err != nil {
			return nil, err
		}
		out = append(out, makeRule("regex_matches", pat, matched, matched))
	}
	for _, pat := range stringSliceField(spec, "regex_forbidden") {
		matched, err := matchCompiledOrCompile(pat, norm, compiled)
		if err != nil {
			return nil, err
		}
		out = append(out, makeRule("regex_forbidden", pat, matched, !matched))
	}
	return out, nil
}

func matchCompiledOrCompile(pat, text string, compiled map[string]*CompiledRegex) (bool, error) {
	if re, ok := compiled[pat]; ok {
		return re.MatchString(text)
	}
	re, err := CompilePythonRegex(pat)
	if err != nil {
		return false, err
	}
	return re.MatchString(text)
}

func scoreInstructionRules(spec map[string]any, answer string, policy map[string]any, declaredLinePolicy bool, compiled map[string]*CompiledRegex) ([]map[string]any, error) {
	var norm, stripped string
	if declaredLinePolicy {
		norm = instructionText(answer, policy)
		stripped = norm
	} else {
		norm = strings.ReplaceAll(answer, "\r\n", "\n")
		stripped = strings.TrimSpace(norm)
	}
	nonEmpty := strings.TrimSpace(stripped) != ""
	rules := []map[string]any{makeRule("nonempty_final_answer", true, nonEmpty, nonEmpty)}
	for _, lit := range stringSliceField(spec, "literal_contains") {
		has := strings.Contains(norm, lit)
		rules = append(rules, makeRule("literal_contains", lit, has, has))
	}
	for _, lit := range stringSliceField(spec, "literal_forbidden") {
		has := strings.Contains(norm, lit)
		rules = append(rules, makeRule("literal_forbidden", lit, has, !has))
	}
	lineRules := instructionLineRules(norm, spec, policy)
	if len(lineRules) > 0 && lineRules[0]["rule"] == "nonempty_line_count" {
		rules = append(rules, lineRules[0])
		lineRules = lineRules[1:]
	}
	patRules, err := instructionPatternRules(norm, stripped, spec, compiled)
	if err != nil {
		return nil, err
	}
	rules = append(rules, patRules...)
	rules = append(rules, lineRules...)
	return rules, nil
}
