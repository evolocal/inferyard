package l10n

import (
	"fmt"
	"strconv"
	"strings"
)

func normalizeTag(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if i := strings.IndexAny(s, ".@"); i >= 0 {
		s = s[:i]
	}
	s = strings.ReplaceAll(s, "_", "-")
	parts := strings.Split(s, "-")
	out := make([]string, 0, len(parts))
	for idx, p := range parts {
		if p == "" {
			continue
		}
		out = append(out, canonicalSubtag(idx, p))
	}
	return strings.Join(out, "-")
}

func canonicalSubtag(idx int, p string) string {
	switch {
	case idx == 0:
		return strings.ToLower(p)
	case len(p) == 4:
		return strings.ToUpper(p[:1]) + strings.ToLower(p[1:])
	case len(p) == 2:
		return strings.ToUpper(p)
	default:
		return strings.ToLower(p)
	}
}

func isPseudoLocale(norm string) bool {
	lower := strings.ToLower(norm)
	return lower == "pseudo" || strings.HasPrefix(lower, "qps-") || strings.HasPrefix(lower, "en-xa") || strings.HasPrefix(lower, "ar-xb")
}

func matchSupportedLocale(norm string) string {
	switch {
	case norm == LanguageEn || strings.HasPrefix(norm, "en-"):
		return LanguageEn
	case norm == LanguageZhHans || norm == "zh" || norm == "zh-CN" || norm == "zh-SG" || strings.HasPrefix(norm, "zh-Hans-"):
		return LanguageZhHans
	default:
		return ""
	}
}

func ValidateMessage(pattern string) error {
	_, err := renderMessage(pattern, LanguageEn, nil, "", true)
	return err
}

func formatMessage(pattern, locale string, args map[string]any) string {
	rendered, err := renderMessage(pattern, locale, args, "", false)
	if err != nil {
		return pattern
	}
	return rendered
}

func renderMessage(pattern, locale string, args map[string]any, pound string, validateOnly bool) (string, error) {
	var b strings.Builder
	for i := 0; i < len(pattern); {
		ch := pattern[i]
		if ch == '}' {
			return "", fmt.Errorf("unexpected closing brace at %d", i)
		}
		if ch == '#' && pound != "" {
			b.WriteString(pound)
			i++
			continue
		}
		if ch != '{' {
			b.WriteByte(ch)
			i++
			continue
		}
		end, err := findMatchingBrace(pattern, i)
		if err != nil {
			return "", err
		}
		seg, err := renderExpr(pattern[i+1:end], locale, args, validateOnly)
		if err != nil {
			return "", err
		}
		b.WriteString(seg)
		i = end + 1
	}
	return b.String(), nil
}

func findMatchingBrace(s string, start int) (int, error) {
	depth := 0
	for i := start; i < len(s); i++ {
		if s[i] == '{' {
			depth++
		} else if s[i] == '}' {
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return -1, fmt.Errorf("unclosed brace at %d", start)
}

func renderExpr(expr, locale string, args map[string]any, validateOnly bool) (string, error) {
	name, rest, hasComma := strings.Cut(expr, ",")
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("empty placeholder name")
	}
	if !hasComma {
		if validateOnly {
			return "", nil
		}
		if v, ok := args[name]; ok {
			return formatArgValue(v), nil
		}
		return "{" + name + "}", nil
	}
	kind, body, ok := strings.Cut(rest, ",")
	if !ok || strings.TrimSpace(kind) != "plural" {
		return "", fmt.Errorf("unsupported ICU expression %q", expr)
	}
	branches, err := parsePluralBranches(body)
	if err != nil {
		return "", err
	}
	if validateOnly {
		return validatePluralBranches(branches)
	}
	return evalPluralBranch(name, branches, locale, args)
}

func parsePluralBranches(body string) (map[string]string, error) {
	branches := map[string]string{}
	for i := 0; i < len(body); {
		i = skipSpaces(body, i)
		if i >= len(body) {
			break
		}
		brace := strings.IndexByte(body[i:], '{')
		if brace <= 0 {
			return nil, fmt.Errorf("malformed plural branch near %q", body[i:])
		}
		key := strings.TrimSpace(body[i : i+brace])
		open := i + brace
		end, err := findMatchingBrace(body, open)
		if err != nil {
			return nil, err
		}
		branches[key] = body[open+1 : end]
		i = end + 1
	}
	if _, ok := branches["other"]; !ok {
		return nil, fmt.Errorf("plural expression missing 'other' branch")
	}
	return branches, nil
}

func skipSpaces(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

func validatePluralBranches(branches map[string]string) (string, error) {
	for _, tmpl := range branches {
		if _, err := renderMessage(tmpl, LanguageEn, nil, "1", true); err != nil {
			return "", err
		}
	}
	return "", nil
}

func evalPluralBranch(name string, branches map[string]string, locale string, args map[string]any) (string, error) {
	val, hasVal := args[name]
	num, hasNum := toFloat64(val)
	pound := ""
	if hasVal {
		pound = formatArgValue(val)
	}
	chosen := selectPluralTemplate(branches, locale, num, hasNum)
	return renderMessage(chosen, locale, args, pound, false)
}

func formatArgValue(val any) string {
	switch val.(type) {
	case int, int64, int32, uint, uint64, uint32, float64, float32:
		return addThousandsCommas(fmt.Sprint(val))
	default:
		return fmt.Sprint(val)
	}
}

func addThousandsCommas(s string) string {
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign = "-"
		s = s[1:]
	}
	intPart, fracPart, hasDot := strings.Cut(s, ".")
	if len(intPart) <= 3 || !allDigits(intPart) {
		return sign + s
	}
	var b strings.Builder
	b.WriteString(sign)
	rem := len(intPart) % 3
	if rem == 0 {
		rem = 3
	}
	b.WriteString(intPart[:rem])
	for i := rem; i < len(intPart); i += 3 {
		b.WriteByte(',')
		b.WriteString(intPart[i : i+3])
	}
	if hasDot {
		b.WriteByte('.')
		b.WriteString(fracPart)
	}
	return b.String()
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func selectPluralTemplate(branches map[string]string, locale string, num float64, hasNum bool) string {
	if hasNum {
		exact := "=" + strconv.FormatFloat(num, 'f', -1, 64)
		if tmpl, ok := branches[exact]; ok {
			return tmpl
		}
		if locale == LanguageEn && num == 1 {
			if tmpl, ok := branches["one"]; ok {
				return tmpl
			}
		}
	}
	return branches["other"]
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	default:
		return 0, false
	}
}
