// Package logutil provides engine-agnostic log line sanitization (ANSI stripping,
// control-character removal, and credential redaction).
package logutil

import (
	"regexp"
	"strings"
)

var (
	ansiRE = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)
	logRedactions = []struct {
		re   *regexp.Regexp
		repl string
	}{
		{regexp.MustCompile(`(?i)(https?://)([^/\s@]+@)`), "${1}[REDACTED]@"},
		{regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{6,}`), "${1} [REDACTED]"},
		{regexp.MustCompile(`\b(?:hf_|gh[pousr]_|github_pat_|sk-)[A-Za-z0-9_-]{8,}`), "[REDACTED]"},
		{regexp.MustCompile(`(?i)(--api-key(?:\s+|=))([^\s"']+)`), "${1}[REDACTED]"},
		{regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|auth[_-]?token|hf[_-]?token|token)\s*[:=]\s*([^\s,;"']{6,})`), "${1}=[REDACTED]"},
	}
)

// SanitizeLine strips ANSI escape sequences, non-printable control characters,
// and common secret/credential patterns from a single log line.
func SanitizeLine(line string) string {
	cleaned := ansiRE.ReplaceAllString(line, "")
	for _, r := range logRedactions {
		cleaned = r.re.ReplaceAllString(cleaned, r.repl)
	}
	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		if r == '\t' || (r >= 32 && r != 127) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
