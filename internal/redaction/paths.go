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

// RedactLocalPaths masks the current OS user's home directory and generic OS home paths.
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

// SanitizeFeedbackText normalizes line endings, strips ANSI/control runes, redacts
// secrets and local home paths, and bounds the result to maxRunes.
func SanitizeFeedbackText(raw string, maxRunes int, singleLine bool) string {
	if raw == "" {
		return ""
	}
	return sanitizeWith(raw, maxRunes, singleLine, RedactForFeedback)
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
	return replacePathToken(out, "/root", false)
}

func replaceHomeDirectory(text, home string) string {
	clean := strings.TrimRight(strings.TrimSpace(home), "/\\")
	if clean == "" || clean == "/" || (len(clean) == 2 && clean[1] == ':') {
		return text
	}
	isWinDrive := len(clean) >= 3 && isASCIIAlpha(clean[0]) && clean[1] == ':' && (clean[2] == '\\' || clean[2] == '/')
	var variants []string
	if strings.Contains(clean, `\`) {
		variants = []string{strings.ReplaceAll(clean, `\`, `\\`), clean, strings.ReplaceAll(clean, `\`, "/")}
	} else if isWinDrive {
		variants = []string{clean, strings.ReplaceAll(clean, "/", `\\`), strings.ReplaceAll(clean, "/", `\`)}
	} else {
		variants = []string{clean}
	}
	out := text
	for _, p := range variants {
		out = replacePathToken(out, p, isWinDrive)
	}
	return out
}

func replacePathToken(text, target string, foldCase bool) string {
	if target == "" {
		return text
	}
	if !foldCase && (len(text) < len(target) || !strings.Contains(text, target)) {
		return text
	}
	targetRunes := []rune(target)
	var b strings.Builder
	matched := false
	emitFrom := 0
	for i := 0; i < len(text); {
		if !foldCase {
			idx := strings.Index(text[i:], target)
			if idx < 0 {
				break
			}
			pos := i + idx
			end := pos + len(target)
			if (pos == 0 || !isPathNameChar(text[pos-1])) && (end == len(text) || !isPathNameChar(text[end])) {
				if !matched {
					b.Grow(len(text))
					matched = true
				}
				b.WriteString(text[emitFrom:pos])
				b.WriteByte('~')
				i, emitFrom = end, end
				continue
			}
			_, sz := utf8.DecodeRuneInString(text[pos:])
			i = pos + sz
			continue
		}
		sr, sz := utf8.DecodeRuneInString(text[i:])
		if (i == 0 || !isPathNameChar(text[i-1])) && equalFoldRune(sr, targetRunes[0]) {
			if matchLen, ok := matchFoldPrefix(text[i:], targetRunes); ok {
				end := i + matchLen
				if end == len(text) || !isPathNameChar(text[end]) {
					if !matched {
						b.Grow(len(text))
						matched = true
					}
					b.WriteString(text[emitFrom:i])
					b.WriteByte('~')
					i, emitFrom = end, end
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
