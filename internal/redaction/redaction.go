// Package redaction implements secret redaction for persisted evidence,
// streamed response chunks, and diagnostic text.
package redaction

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

const (
	defaultSanitizeLimit = 512
	defaultErrorMaxLines = 5
	defaultErrorMaxChars = 512
	extractSanitizeLimit = 8192
	redactedPlaceholder  = "[REDACTED]"
)

type redactRule struct {
	re   *regexp2.Regexp
	repl string
}

var (
	ansiEscapeRe = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

	uvChatterPrefixes = []string{
		"resolving",
		"resolved ",
		"using cpython ",
		"using python ",
		"creating virtual environment",
		"prepared ",
		"downloaded ",
		"installed ",
		"audited ",
	}

	errorAnchors = []string{
		"error:",
		"× ",
		"x ",
		"traceback (most recent call last):",
	}

	redactRules = []redactRule{
		{
			re: regexp2.MustCompile(
				`(?i)(?<![\w-])(--[A-Za-z0-9_-]*(?:token|key|secret|password|passwd|auth|credential)`+
					`[A-Za-z0-9_-]*|-hft|-k)(=|\s+)(?:"[^"\n]*"|'[^'\n]*'|[^\s'"]+)`,
				regexp2.Unicode,
			),
			repl: "${1}${2}***",
		},
		{
			re:   regexp2.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)([^/\s?#'"]+@)`, regexp2.Unicode),
			repl: "${1}***@",
		},
		{
			re:   regexp2.MustCompile(`(?i)\b((?:Proxy-)?Authorization[ \t]*:[ \t]*(?:Digest|AWS4-HMAC-SHA256)[ \t]+)([^\r\n;]+)`, regexp2.Unicode),
			repl: "${1}***",
		},
		{
			re:   regexp2.MustCompile(`(?i)\b((?:Proxy-)?Authorization[ \t]*:[ \t]*(?:Bearer|Basic|Token|ApiKey|Negotiate|Digest|AWS4-HMAC-SHA256)[ \t]+)([^\s,'";]+)`, regexp2.Unicode),
			repl: "${1}***",
		},
		{
			re:   regexp2.MustCompile(`(?i)\b((?:Proxy-)?Authorization[ \t]*:[ \t]*)(?!(?:Bearer|Basic|Token|ApiKey|Negotiate|Digest|AWS4-HMAC-SHA256)[ \t])(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;'"]+[^\r\n,;'"]*)`, regexp2.Unicode),
			repl: "${1}***",
		},
		{
			re:   regexp2.MustCompile(`(?i)(?<![\w-])(X-API-Key|apikey)([ \t]*:[ \t]*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,'";]+)`, regexp2.Unicode),
			repl: "${1}${2}***",
		},
		{
			re:   regexp2.MustCompile(`(?i)([?&](?:access_token|api_key|token)=)([^&#\s'",;)]+)`, regexp2.Unicode),
			repl: "${1}***",
		},
		{
			re:   regexp2.MustCompile(`(?i)\b(Bearer|Basic)(\s+)([^\s,'";]+)`, regexp2.Unicode),
			repl: "${1}${2}***",
		},
		{
			re:   regexp2.MustCompile(`(?<![A-Za-z0-9])(?:sk-[A-Za-z0-9_-]{8,}|(?:hf_|gh[pousr]_|github_pat_)(?=[A-Za-z0-9_]*[0-9A-Z])[A-Za-z0-9_]{8,})(?![A-Za-z0-9])`, regexp2.Unicode),
			repl: "***",
		},
	}

	secretFlagNameRe = regexp2.MustCompile(
		`(?i)^(?:--[A-Za-z0-9_-]*(?:token|key|secret|password|passwd|auth|credential)[A-Za-z0-9_-]*|-hft|-k)$`,
		regexp2.Unicode,
	)
)

// RedactSensitiveText masks secret CLI flags, URL credentials, Authorization headers,
// Bearer/Basic tokens, and well-known API key prefixes in text.
func RedactSensitiveText(text string) string {
	if text == "" {
		return ""
	}
	out := text
	for _, rule := range redactRules {
		if replaced, err := rule.re.Replace(out, rule.repl, -1, -1); err == nil {
			out = replaced
		}
	}
	return out
}

// SanitizeText normalizes line endings, strips ANSI escapes and Unicode Cc control
// runes (except \n and \t), redacts sensitive patterns, and truncates to limit runes
// (defaulting to 512 when limit <= 0).
func SanitizeText(raw string, limit int, singleLine bool) string {
	if limit <= 0 {
		limit = defaultSanitizeLimit
	}
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = ansiEscapeRe.ReplaceAllString(text, "")

	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r == '\n' || r == '\t' || !unicode.Is(unicode.Cc, r) {
			b.WriteRune(r)
		}
	}
	cleaned := RedactSensitiveText(b.String())
	if singleLine {
		cleaned = strings.Join(strings.Fields(cleaned), " ")
		if runes := []rune(cleaned); len(runes) > limit {
			return string(runes[:limit])
		}
		return cleaned
	}
	cleaned = strings.TrimSpace(cleaned)
	if runes := []rune(cleaned); len(runes) > limit {
		return string(runes[len(runes)-limit:])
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
	if cleaned == "" {
		return fmt.Sprintf("exit %d", returncode)
	}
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
		indented := utf8.RuneCountInString(line)-utf8.RuneCountInString(stripped) >= 4
		if strings.HasPrefix(lower, "help:") {
			inHelp = true
			continue
		}
		if inHelp {
			if indented && !hasAnyPrefix(lower, errorAnchors) {
				continue
			}
			inHelp = false
		}
		kept = append(kept, stripped)
	}

	candidates := kept
	if len(candidates) == 0 {
		candidates = make([]string, len(rawLines))
		for i, line := range rawLines {
			candidates[i] = strings.TrimLeftFunc(line, unicode.IsSpace)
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
		var nonChatter []string
		for _, line := range candidates {
			if !hasAnyPrefix(strings.ToLower(line), uvChatterPrefixes) {
				nonChatter = append(nonChatter, line)
			}
		}
		pool := nonChatter
		if len(pool) == 0 {
			pool = candidates
		}
		if len(pool) > maxLines {
			selected = pool[len(pool)-maxLines:]
		} else {
			selected = pool
		}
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

// RedactArgvSecrets redacts secret values observed in argv (including attached -hft/-k
// forms, --flag=value, and --flag value pairs) and applies RedactSensitiveText.
func RedactArgvSecrets(text string, argv []string) string {
	if text == "" {
		return ""
	}
	secretSet := make(map[string]struct{})
	attached := make(map[string]string)
	var attachedOrder []string

	for idx, tok := range argv {
		lowerTok := strings.ToLower(tok)
		switch {
		case strings.HasPrefix(lowerTok, "-hft") && len(tok) > 4 && tok[4] != '=':
			if _, seen := attached[tok]; !seen {
				attachedOrder = append(attachedOrder, tok)
			}
			attached[tok] = tok[:4] + "***"
			secretSet[tok[4:]] = struct{}{}
		case strings.HasPrefix(lowerTok, "-k") && !strings.HasPrefix(lowerTok, "--") && len(tok) > 2 && tok[2] != '=':
			if _, seen := attached[tok]; !seen {
				attachedOrder = append(attachedOrder, tok)
			}
			attached[tok] = tok[:2] + "***"
			secretSet[tok[2:]] = struct{}{}
		case strings.Contains(tok, "="):
			flag, val, _ := strings.Cut(tok, "=")
			if isSecretFlagName(flag) && val != "" {
				secretSet[val] = struct{}{}
			}
		case isSecretFlagName(tok) && idx+1 < len(argv):
			val := argv[idx+1]
			if val != "" {
				secretSet[val] = struct{}{}
			}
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
	matched, err := secretFlagNameRe.MatchString(flag)
	return err == nil && matched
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
		la, lb := utf8.RuneCountInString(a), utf8.RuneCountInString(b)
		if la != lb {
			if la > lb {
				return -1
			}
			return 1
		}
		if len(a) != len(b) {
			if len(a) > len(b) {
				return -1
			}
			return 1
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
	b0, b1 := b[0], b[1]
	isTrail := b1 >= 0x80 && b1 <= 0xBF
	switch {
	case b0 == 0xE0 && b1 >= 0xA0 && b1 <= 0xBF,
		((b0 >= 0xE1 && b0 <= 0xEC) || (b0 >= 0xEE && b0 <= 0xEF)) && isTrail,
		b0 == 0xED && b1 >= 0x80 && b1 <= 0x9F:
		return 2
	case (b0 == 0xF0 && b1 >= 0x90 && b1 <= 0xBF) ||
		(b0 >= 0xF1 && b0 <= 0xF3 && isTrail) ||
		(b0 == 0xF4 && b1 >= 0x80 && b1 <= 0x8F):
		if len(b) >= 3 && b[2] >= 0x80 && b[2] <= 0xBF {
			return 3
		}
		return 2
	}
	return 1
}
