// Package redaction implements secret redaction for persisted evidence,
// streamed response chunks, and diagnostic text.
package redaction

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	defaultSanitizeLimit = 512
	defaultErrorMaxLines = 5
	defaultErrorMaxChars = 512
	extractSanitizeLimit = 8192
	redactedPlaceholder  = "[REDACTED]"

	reWordChar          = `\p{L}\p{Nd}\p{Pc}\p{Mn}\x{200C}\x{200D}`
	reNotWord           = `[^` + reWordChar + `]`
	reNotWordOrHyphen   = `[^` + reWordChar + `-]`
	reSpace             = `[\s\v\p{Z}\x{0085}]`
	reNotSpaceClass     = `\s\v\p{Z}\x{0085}`
	reJSONEscapedQuoted = `\\"(?:[^"\\\r\n]|\\[^"\r\n])*\\"`
	reHeaderSecretVal   = `(?:"[^"\r\n]*"|'[^'\r\n]*'|` + reJSONEscapedQuoted + `|[^` + reNotSpaceClass + `,'";]+)`
	reTokenSuffix8Plus  = `(?:[0-9A-Z][A-Za-z0-9_]{7,}|[a-z_][0-9A-Z][A-Za-z0-9_]{6,}|[a-z_]{2}[0-9A-Z][A-Za-z0-9_]{5,}|[a-z_]{3}[0-9A-Z][A-Za-z0-9_]{4,}|[a-z_]{4}[0-9A-Z][A-Za-z0-9_]{3,}|[a-z_]{5}[0-9A-Z][A-Za-z0-9_]{2,}|[a-z_]{6}[0-9A-Z][A-Za-z0-9_]+|[a-z_]{7,}[0-9A-Z][A-Za-z0-9_]*)`
)

type boundaryRule struct {
	reStart    *regexp.Regexp
	reDelim    *regexp.Regexp
	forbidPrev func(rune) bool
	replace    func(seg string, loc []int, out *strings.Builder)
}

func compileBoundaryRule(flags, delimClass, body string, forbidPrev func(rune) bool, replace func(seg string, loc []int, out *strings.Builder)) boundaryRule {
	return boundaryRule{
		reStart:    regexp.MustCompile(flags + `(?:^|(` + delimClass + `))` + body),
		reDelim:    regexp.MustCompile(flags + `(` + delimClass + `)` + body),
		forbidPrev: forbidPrev,
		replace:    replace,
	}
}

func isUnicodeWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Pc, r) || unicode.Is(unicode.Mn, r) || r == '\u200C' || r == '\u200D'
}

func isUnicodeWordOrHyphen(r rune) bool {
	return r == '-' || isUnicodeWord(r)
}

func isASCIIAlnum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func keepGroup23Stars(seg string, loc []int, out *strings.Builder) {
	out.WriteString(seg[loc[4]:loc[5]])
	out.WriteString(seg[loc[6]:loc[7]])
	out.WriteString("***")
}

func keepGroup2Stars(seg string, loc []int, out *strings.Builder) {
	out.WriteString(seg[loc[4]:loc[5]])
	out.WriteString("***")
}

func onlyStars(_ string, _ []int, out *strings.Builder) {
	out.WriteString("***")
}

var (
	ansiEscapeRe = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

	uvChatterPrefixes = []string{
		"resolving", "resolved ", "using cpython ", "using python ",
		"creating virtual environment", "prepared ", "downloaded ", "installed ", "audited ",
	}
	errorAnchors       = []string{"error:", "× ", "x ", "traceback (most recent call last):"}
	authSchemePrefixes = []string{
		"bearer", "basic", "token", "apikey", "negotiate", "digest", "aws4-hmac-sha256",
	}

	ruleSecretFlag = compileBoundaryRule(
		`(?i)`, reNotWordOrHyphen,
		`(--[A-Za-z0-9_-]*(?:token|key|secret|password|passwd|auth|credential)[A-Za-z0-9_-]*|-hft|-k)(=|`+reSpace+`+)(?:"[^"\n]*"|'[^'\n]*'|`+reJSONEscapedQuoted+`|[^`+reNotSpaceClass+`'"]+)`,
		isUnicodeWordOrHyphen,
		keepGroup23Stars,
	)
	ruleURLCredsRe         = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)([^/` + reNotSpaceClass + `?#'"]+@)`)
	ruleJSONSecretHeaderRe = regexp.MustCompile(
		`(?i)` +
			`("(?:(?:Proxy-)?Authorization|X-API-Key|apikey)"[ \t]*:[ \t]*")(?:[^"\\\r\n]|\\.)+(")` +
			`|('(?:(?:Proxy-)?Authorization|X-API-Key|apikey)'[ \t]*:[ \t]*')(?:[^'\\\r\n]|\\.)+(')` +
			`|(\\"(?:(?:Proxy-)?Authorization|X-API-Key|apikey)\\"[ \t]*:[ \t]*\\")(?:[^"\\\r\n]|\\[^"\r\n])+(\\")`,
	)
	ruleAuthDigest = compileBoundaryRule(
		`(?i)`, reNotWord,
		`((?:Proxy-)?Authorization[ \t]*:[ \t]*(?:Digest|AWS4-HMAC-SHA256)[ \t]+)([^\r\n;]+)`,
		isUnicodeWord,
		keepGroup2Stars,
	)
	ruleAuthScheme = compileBoundaryRule(
		`(?i)`, reNotWord,
		`((?:Proxy-)?Authorization[ \t]*:[ \t]*(?:Bearer|Basic|Token|ApiKey|Negotiate|Digest|AWS4-HMAC-SHA256)[ \t]+)`+reHeaderSecretVal,
		isUnicodeWord,
		keepGroup2Stars,
	)
	ruleAuthHeaderStartRe = regexp.MustCompile(`(?i)(?:^|(` + reNotWord + `))((?:Proxy-)?Authorization[ \t]*:[ \t]*)`)
	ruleAuthHeaderDelimRe = regexp.MustCompile(`(?i)(` + reNotWord + `)((?:Proxy-)?Authorization[ \t]*:[ \t]*)`)
	ruleAPIKeyHeader      = compileBoundaryRule(
		`(?i)`, reNotWordOrHyphen,
		`(X-API-Key|apikey)([ \t]*:[ \t]*)`+reHeaderSecretVal,
		isUnicodeWordOrHyphen,
		keepGroup23Stars,
	)
	ruleQuerySecretRe = regexp.MustCompile(`(?i)([?&](?:access_token|api_key|token)=)([^&#` + reNotSpaceClass + `'",;)]+)`)
	ruleBearerBasic   = compileBoundaryRule(
		`(?i)`, reNotWord,
		`(Bearer|Basic)(`+reSpace+`+)`+reHeaderSecretVal,
		isUnicodeWord,
		keepGroup23Stars,
	)
	ruleKnownToken = compileBoundaryRule(
		``, `[^A-Za-z0-9]`,
		`(?:sk-[A-Za-z0-9_-]{8,}|(?:hf_|gh[pousr]_|github_pat_)`+reTokenSuffix8Plus+`)`,
		isASCIIAlnum,
		onlyStars,
	)

	secretFlagNameRe = regexp.MustCompile(
		`(?i)^(?:--[A-Za-z0-9_-]*(?:token|key|secret|password|passwd|auth|credential)[A-Za-z0-9_-]*|-hft|-k)$`,
	)
)

// RedactSensitiveText masks secret CLI flags, URL credentials, Authorization headers,
// Bearer/Basic tokens, and well-known API key prefixes in text.
func RedactSensitiveText(text string) string {
	if text == "" {
		return ""
	}
	text = applyBoundaryRule(text, ruleSecretFlag)
	text = ruleURLCredsRe.ReplaceAllString(text, "${1}***@")
	text = ruleJSONSecretHeaderRe.ReplaceAllString(text, "${1}${3}${5}***${2}${4}${6}")
	text = applyBoundaryRule(text, ruleAuthDigest)
	text = applyBoundaryRule(text, ruleAuthScheme)
	text = applyAuthHeaderFallback(text)
	text = applyBoundaryRule(text, ruleAPIKeyHeader)
	text = ruleQuerySecretRe.ReplaceAllString(text, "${1}***")
	text = applyBoundaryRule(text, ruleBearerBasic)
	text = applyBoundaryRule(text, ruleKnownToken)
	return text
}

func applyBoundaryRule(text string, r boundaryRule) string {
	var out strings.Builder
	pos := 0
	for pos < len(text) {
		re := r.reStart
		if pos > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:pos])
			if r.forbidPrev(prev) {
				re = r.reDelim
			}
		}
		loc := re.FindStringSubmatchIndex(text[pos:])
		if loc == nil {
			if pos == 0 {
				return text
			}
			out.WriteString(text[pos:])
			return out.String()
		}
		if pos == 0 {
			out.Grow(len(text))
		}
		seg := text[pos:]
		out.WriteString(seg[:loc[0]])
		if loc[2] >= 0 {
			out.WriteString(seg[loc[2]:loc[3]])
		}
		r.replace(seg, loc, &out)
		pos += loc[1]
	}
	if pos == 0 {
		return text
	}
	return out.String()
}

func applyAuthHeaderFallback(text string) string {
	var out strings.Builder
	pos := 0
	changed := false
	for pos < len(text) {
		re := ruleAuthHeaderStartRe
		if pos > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:pos])
			if isUnicodeWord(prev) {
				re = ruleAuthHeaderDelimRe
			}
		}
		loc := re.FindStringSubmatchIndex(text[pos:])
		if loc == nil {
			if !changed {
				return text
			}
			out.WriteString(text[pos:])
			return out.String()
		}
		hdrEnd := pos + loc[1]
		rest := text[hdrEnd:]
		if hasKnownAuthSchemePrefix(rest) {
			if changed {
				out.WriteString(text[pos:hdrEnd])
			}
			pos = hdrEnd
			continue
		}
		valLen := scanAuthFallbackValue(rest)
		if valLen == 0 {
			if changed {
				out.WriteString(text[pos:hdrEnd])
			}
			pos = hdrEnd
			continue
		}
		if !changed {
			changed = true
			out.Grow(len(text))
			out.WriteString(text[:hdrEnd])
		} else {
			out.WriteString(text[pos:hdrEnd])
		}
		out.WriteString("***")
		pos = hdrEnd + valLen
	}
	if !changed {
		return text
	}
	return out.String()
}

func hasKnownAuthSchemePrefix(s string) bool {
	for _, p := range authSchemePrefixes {
		if len(s) > len(p) && (s[len(p)] == ' ' || s[len(p)] == '\t') && strings.EqualFold(s[:len(p)], p) {
			return true
		}
	}
	return false
}

func scanAuthFallbackValue(s string) int {
	if s == "" {
		return 0
	}
	if s[0] == '"' || s[0] == '\'' {
		quote := s[0]
		for i := 1; i < len(s); i++ {
			if s[i] == '\r' || s[i] == '\n' {
				return 0
			}
			if s[i] == quote {
				return i + 1
			}
		}
		return 0
	}
	if len(s) >= 2 && s[0] == '\\' && s[1] == '"' {
		for i := 2; i < len(s); i++ {
			if s[i] == '\r' || s[i] == '\n' {
				return 0
			}
			if s[i] == '\\' && i+1 < len(s) {
				if s[i+1] == '"' {
					return i + 2
				}
				i++
				continue
			}
			if s[i] == '"' {
				return 0
			}
		}
		return 0
	}
	r, size := utf8.DecodeRuneInString(s)
	if r == ',' || r == ';' || r == '\'' || r == '"' || unicode.IsSpace(r) {
		return 0
	}
	i := size
	for i < len(s) {
		ch := s[i]
		if ch == '\r' || ch == '\n' || ch == ',' || ch == ';' || ch == '\'' || ch == '"' {
			break
		}
		i++
	}
	return i
}

// SanitizeText normalizes line endings, strips ANSI/control runes, redacts sensitive
// patterns, and truncates to limit runes (defaulting to 512 when limit <= 0).
func SanitizeText(raw string, limit int, singleLine bool) string {
	if limit <= 0 {
		limit = defaultSanitizeLimit
	}
	return sanitizeWith(raw, limit, singleLine, RedactSensitiveText)
}

func sanitizeWith(raw string, limit int, singleLine bool, redact func(string) string) string {
	text := ansiEscapeRe.ReplaceAllString(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), "")
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r == '\n' || r == '\t' || !unicode.Is(unicode.Cc, r) {
			b.WriteRune(r)
		}
	}
	cleaned := redact(b.String())
	if singleLine {
		cleaned = strings.Join(strings.Fields(cleaned), " ")
		if limit > 0 {
			if runes := []rune(cleaned); len(runes) > limit {
				return string(runes[:limit])
			}
		}
		return cleaned
	}
	cleaned = strings.TrimSpace(cleaned)
	if limit > 0 {
		if runes := []rune(cleaned); len(runes) > limit {
			return string(runes[len(runes)-limit:])
		}
	}
	return cleaned
}

// SanitizeBytes decodes raw bytes with Unicode maximal-subpart replacement semantics
// (matching Python's bytes.decode("utf-8", errors="replace")) and sanitizes the result.
func SanitizeBytes(raw []byte, limit int, singleLine bool) string {
	if len(raw) == 0 {
		return ""
	}
	return SanitizeText(decodeUTF8Replace(raw), limit, singleLine)
}

// ExtractSubprocessError sanitizes stderr, skips indented help blocks, prioritizes
// error anchors, filters uv chatter, and bounds lines and runes (defaulting to 5 and 512).
func ExtractSubprocessError(stderr string, returncode int, maxLines, maxChars int) string {
	if maxLines <= 0 {
		maxLines = defaultErrorMaxLines
	}
	if maxChars <= 0 {
		maxChars = defaultErrorMaxChars
	}
	cleaned := SanitizeText(stderr, extractSanitizeLimit, false)
	var rawLines []string
	for _, line := range splitLines(cleaned) {
		if strings.TrimSpace(line) != "" {
			rawLines = append(rawLines, strings.TrimRightFunc(line, unicode.IsSpace))
		}
	}
	if len(rawLines) == 0 {
		return fmt.Sprintf("exit %d", returncode)
	}

	var kept []string
	inHelp := false
	for _, line := range rawLines {
		stripped := strings.TrimLeftFunc(line, unicode.IsSpace)
		lower := strings.ToLower(stripped)
		if strings.HasPrefix(lower, "help:") {
			inHelp = true
			continue
		}
		if inHelp {
			if utf8.RuneCountInString(line)-utf8.RuneCountInString(stripped) >= 4 && !hasAnyPrefix(lower, errorAnchors) {
				continue
			}
			inHelp = false
		}
		kept = append(kept, stripped)
	}
	candidates := kept
	if len(candidates) == 0 {
		for _, line := range rawLines {
			candidates = append(candidates, strings.TrimLeftFunc(line, unicode.IsSpace))
		}
	}

	anchorIdx := -1
	for idx, line := range candidates {
		if hasAnyPrefix(strings.ToLower(line), errorAnchors) {
			anchorIdx = idx
		}
	}
	var selected []string
	if anchorIdx >= 0 {
		selected = candidates[anchorIdx:min(anchorIdx+maxLines, len(candidates))]
	} else {
		var pool []string
		for _, line := range candidates {
			if !hasAnyPrefix(strings.ToLower(line), uvChatterPrefixes) {
				pool = append(pool, line)
			}
		}
		if len(pool) == 0 {
			pool = candidates
		}
		selected = pool[max(len(pool)-maxLines, 0):]
	}
	summary := strings.TrimSpace(strings.Join(selected, "\n"))
	if summary == "" {
		return fmt.Sprintf("exit %d", returncode)
	}
	if runes := []rune(summary); len(runes) > maxChars {
		return string(runes[:maxChars])
	}
	return summary
}

// RedactArgvSecrets redacts secret values observed in argv and applies RedactSensitiveText.
func RedactArgvSecrets(text string, argv []string) string {
	if text == "" {
		return ""
	}
	secretSet := map[string]struct{}{}
	attached := map[string]string{}
	var attachedOrder []string
	for idx, tok := range argv {
		lower := strings.ToLower(tok)
		switch {
		case strings.HasPrefix(lower, "-hft") && len(tok) > 4 && tok[4] != '=':
			if _, ok := attached[tok]; !ok {
				attachedOrder = append(attachedOrder, tok)
			}
			attached[tok] = tok[:4] + "***"
			secretSet[tok[4:]] = struct{}{}
		case strings.HasPrefix(lower, "-k") && !strings.HasPrefix(lower, "--") && len(tok) > 2 && tok[2] != '=':
			if _, ok := attached[tok]; !ok {
				attachedOrder = append(attachedOrder, tok)
			}
			attached[tok] = tok[:2] + "***"
			secretSet[tok[2:]] = struct{}{}
		case strings.Contains(tok, "="):
			if flag, val, _ := strings.Cut(tok, "="); val != "" && isSecretFlagName(flag) {
				secretSet[val] = struct{}{}
			}
		case isSecretFlagName(tok) && idx+1 < len(argv) && argv[idx+1] != "":
			secretSet[argv[idx+1]] = struct{}{}
		}
	}
	sort.SliceStable(attachedOrder, func(i, j int) bool {
		return utf8.RuneCountInString(attachedOrder[i]) > utf8.RuneCountInString(attachedOrder[j])
	})
	for _, rawTok := range attachedOrder {
		text = strings.ReplaceAll(text, rawTok, attached[rawTok])
	}
	secrets := make([]string, 0, len(secretSet))
	for s := range secretSet {
		secrets = append(secrets, s)
	}
	sortSecretsLongestFirst(secrets)
	for _, secret := range secrets {
		text = strings.ReplaceAll(text, secret, "***")
	}
	return RedactSensitiveText(text)
}

func isSecretFlagName(flag string) bool {
	return secretFlagNameRe.MatchString(flag)
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func sortSecretsLongestFirst(secrets []string) {
	slices.SortFunc(secrets, func(a, b string) int {
		if c := cmp.Compare(utf8.RuneCountInString(b), utf8.RuneCountInString(a)); c != 0 {
			return c
		}
		if c := cmp.Compare(len(b), len(a)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
}

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i, r := range s {
		if r == '\n' || r == '\u2028' || r == '\u2029' {
			lines = append(lines, s[start:i])
			start = i + utf8.RuneLen(r)
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func decodeUTF8Replace(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		if raw[i] < utf8.RuneSelf {
			b.WriteByte(raw[i])
			i++
			continue
		}
		r, size := utf8.DecodeRune(raw[i:])
		if r != utf8.RuneError || size != 1 {
			b.WriteRune(r)
			i += size
			continue
		}
		b.WriteRune(utf8.RuneError)
		i += maximalUTF8Subpart(raw[i:])
	}
	return b.String()
}

func maximalUTF8Subpart(b []byte) int {
	if len(b) < 2 {
		return 1
	}
	b0, b1, isTrail := b[0], b[1], b[1] >= 0x80 && b[1] <= 0xBF
	switch {
	case b0 == 0xE0 && b1 >= 0xA0 && b1 <= 0xBF,
		((b0 >= 0xE1 && b0 <= 0xEC) || (b0 >= 0xEE && b0 <= 0xEF)) && isTrail,
		b0 == 0xED && b1 >= 0x80 && b1 <= 0x9F:
		return 2
	case (b0 == 0xF0 && b1 >= 0x90 && b1 <= 0xBF) || (b0 >= 0xF1 && b0 <= 0xF3 && isTrail) || (b0 == 0xF4 && b1 >= 0x80 && b1 <= 0x8F):
		if len(b) >= 3 && b[2] >= 0x80 && b[2] <= 0xBF {
			return 3
		}
		return 2
	}
	return 1
}
