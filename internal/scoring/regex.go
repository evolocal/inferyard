package scoring

import (
	"fmt"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
)

const regexMatchTimeout = 2 * time.Second

// CompiledRegex wraps a pure-Go regexp2 engine with multiline Unicode semantics and a ReDoS timeout.
type CompiledRegex struct {
	raw string
	re  *regexp2.Regexp
}

// CompilePythonRegex compiles a bundle regex pattern with multiline Unicode semantics and 2s MatchTimeout.
func CompilePythonRegex(pattern string) (*CompiledRegex, error) {
	re, err := regexp2.Compile(normalizeRegexPattern(pattern), regexp2.Multiline|regexp2.Unicode)
	if err != nil {
		return nil, fmt.Errorf("compile regex %q: %w", pattern, err)
	}
	re.MatchTimeout = regexMatchTimeout
	return &CompiledRegex{raw: pattern, re: re}, nil
}

// MatchString reports whether the regex matches anywhere in text.
func (c *CompiledRegex) MatchString(text string) (bool, error) {
	return c.re.MatchString(text)
}

func normalizeRegexPattern(pat string) string {
	var b strings.Builder
	b.Grow(len(pat))
	inClass := false
	for i := 0; i < len(pat); {
		if pat[i] == '\\' && i+1 < len(pat) {
			if !inClass && pat[i+1] == 'Z' {
				b.WriteString(`\z`)
			} else {
				b.WriteString(pat[i : i+2])
			}
			i += 2
			continue
		}
		if pat[i] == '[' && !inClass {
			inClass = true
		} else if pat[i] == ']' && inClass {
			inClass = false
		} else if !inClass && strings.HasPrefix(pat[i:], "(?P<") {
			b.WriteString("(?<")
			i += 4
			continue
		} else if !inClass && strings.HasPrefix(pat[i:], "(?P=") {
			if rp := strings.IndexByte(pat[i+4:], ')'); rp >= 0 {
				b.WriteString(`\k<` + pat[i+4:i+4+rp] + `>`)
				i += 4 + rp + 1
				continue
			}
		}
		b.WriteByte(pat[i])
		i++
	}
	return b.String()
}
