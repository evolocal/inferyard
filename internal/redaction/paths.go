package redaction

import (
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	unixHomePathRe         = regexp.MustCompile(`(^|[^A-Za-z0-9._-])/(?:Users|home)/[^/\s"'` + "`" + `<>:;,\)\]\}\\]+`)
	winEscapedHomePathRe   = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9._-])[A-Za-z]:\\\\Users\\\\(?:[^\\\s"'` + "`" + `<>:;,\)\]\}/=]+(?:(?:[ ]+|')[^\\\s"'` + "`" + `<>:;,\)\]\}/=]+)+(\\\\)|[^\\\s"'` + "`" + `<>:;,\)\]\}/]+)`)
	winBackslashHomePathRe = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9._-])[A-Za-z]:\\Users\\(?:[^\\\s"'` + "`" + `<>:;,\)\]\}/=]+(?:(?:[ ]+|')[^\\\s"'` + "`" + `<>:;,\)\]\}/=]+)+(\\)|[^\\\s"'` + "`" + `<>:;,\)\]\}/]+)`)
	winSlashHomePathRe     = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9._-])[A-Za-z]:/Users/(?:[^/\s"'` + "`" + `<>:;,\)\]\}\\=]+(?:(?:[ ]+|')[^/\s"'` + "`" + `<>:;,\)\]\}\\=]+)+(/)|[^/\s"'` + "`" + `<>:;,\)\]\}\\]+)`)
)

// RedactLocalPaths masks the current OS user's home directory and generic
// macOS/Linux/Windows user home directories so local usernames are not leaked
// in exported diagnostics or feedback payloads.
func RedactLocalPaths(text string) string {
	if text == "" {
		return ""
	}
	home, _ := os.UserHomeDir()
	return redactLocalPathsWithHome(text, home)
}

// RedactForFeedback applies both secret redaction and local path redaction.
func RedactForFeedback(text string) string {
	if text == "" {
		return ""
	}
	return RedactLocalPaths(RedactSensitiveText(text))
}

// SanitizeFeedbackText normalizes line endings, strips ANSI escapes and C0/C1
// control runes (preserving \n and \t), redacts secrets and local home paths,
// and bounds the result to maxRunes (head for singleLine, tail for multiline).
func SanitizeFeedbackText(raw string, maxRunes int, singleLine bool) string {
	if raw == "" {
		return ""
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
	cleaned := RedactForFeedback(b.String())
	if singleLine {
		cleaned = strings.Join(strings.Fields(cleaned), " ")
		if maxRunes > 0 {
			if runes := []rune(cleaned); len(runes) > maxRunes {
				return string(runes[:maxRunes])
			}
		}
		return cleaned
	}
	cleaned = strings.TrimSpace(cleaned)
	if maxRunes > 0 {
		if runes := []rune(cleaned); len(runes) > maxRunes {
			return string(runes[len(runes)-maxRunes:])
		}
	}
	return cleaned
}

func redactLocalPathsWithHome(text, home string) string {
	if text == "" {
		return ""
	}
	out := replaceHomeDirectory(text, home)
	out = winEscapedHomePathRe.ReplaceAllString(out, "${1}~${2}")
	out = winBackslashHomePathRe.ReplaceAllString(out, "${1}~${2}")
	out = winSlashHomePathRe.ReplaceAllString(out, "${1}~${2}")
	out = unixHomePathRe.ReplaceAllString(out, "${1}~")
	out = replacePathToken(out, "/root", false)
	return out
}

func replaceHomeDirectory(text, home string) string {
	clean := strings.TrimRight(strings.TrimSpace(home), "/\\")
	if clean == "" || clean == "/" || (len(clean) == 2 && clean[1] == ':') {
		return text
	}
	variants := homeVariants(clean)
	out := text
	for _, v := range variants {
		out = replacePathToken(out, v.prefix, v.foldCase)
	}
	return out
}

type homeVariant struct {
	prefix   string
	foldCase bool
}

func homeVariants(clean string) []homeVariant {
	isWinDrive := len(clean) >= 3 && isASCIIAlpha(clean[0]) && clean[1] == ':' && (clean[2] == '\\' || clean[2] == '/')
	seen := map[string]struct{}{}
	var out []homeVariant
	add := func(p string, fold bool) {
		if p == "" {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		out = append(out, homeVariant{prefix: p, foldCase: fold})
	}
	if strings.Contains(clean, `\`) {
		add(strings.ReplaceAll(clean, `\`, `\\`), isWinDrive)
		add(clean, isWinDrive)
		add(strings.ReplaceAll(clean, `\`, "/"), isWinDrive)
	} else {
		add(clean, isWinDrive)
		if isWinDrive {
			add(strings.ReplaceAll(clean, "/", `\\`), true)
			add(strings.ReplaceAll(clean, "/", `\`), true)
		}
	}
	return out
}

func replacePathToken(text, target string, foldCase bool) string {
	if target == "" {
		return text
	}
	if foldCase {
		return replacePathTokenFold(text, target)
	}
	if len(text) < len(target) || !strings.Contains(text, target) {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	i := 0
	for i < len(text) {
		idx := strings.Index(text[i:], target)
		if idx < 0 {
			b.WriteString(text[i:])
			break
		}
		pos := i + idx
		end := pos + len(target)
		prevOK := pos == 0 || !isPathNameChar(text[pos-1])
		nextOK := end == len(text) || !isPathNameChar(text[end])
		if prevOK && nextOK {
			b.WriteString(text[i:pos])
			b.WriteByte('~')
			i = end
			continue
		}
		_, sz := utf8.DecodeRuneInString(text[pos:])
		b.WriteString(text[i : pos+sz])
		i = pos + sz
	}
	return b.String()
}

func replacePathTokenFold(text, target string) string {
	targetRunes := []rune(target)
	if len(targetRunes) == 0 {
		return text
	}
	var b strings.Builder
	matched := false
	emitFrom := 0
	for i := 0; i < len(text); {
		sr, sz := utf8.DecodeRuneInString(text[i:])
		prevOK := i == 0 || !isPathNameChar(text[i-1])
		if prevOK && equalFoldRune(sr, targetRunes[0]) {
			if matchLen, ok := matchFoldPrefix(text[i:], targetRunes); ok {
				end := i + matchLen
				nextOK := end == len(text) || !isPathNameChar(text[end])
				if nextOK {
					if !matched {
						b.Grow(len(text))
						matched = true
					}
					b.WriteString(text[emitFrom:i])
					b.WriteByte('~')
					i = end
					emitFrom = end
					continue
				}
			}
		}
		i += sz
	}
	if !matched {
		return text
	}
	b.WriteString(text[emitFrom:])
	return b.String()
}

func matchFoldPrefix(s string, targetRunes []rune) (int, bool) {
	off := 0
	for _, tr := range targetRunes {
		if off >= len(s) {
			return 0, false
		}
		sr, sz := utf8.DecodeRuneInString(s[off:])
		if !equalFoldRune(sr, tr) {
			return 0, false
		}
		off += sz
	}
	return off, true
}

func equalFoldRune(a, b rune) bool {
	if a == b {
		return true
	}
	if a > b {
		a, b = b, a
	}
	if b < utf8.RuneSelf {
		return 'A' <= a && a <= 'Z' && b == a+'a'-'A'
	}
	for r := unicode.SimpleFold(a); r != a; r = unicode.SimpleFold(r) {
		if r == b {
			return true
		}
	}
	return false
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isPathNameChar(b byte) bool {
	return isASCIIAlpha(b) || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-' || b == '~'
}
