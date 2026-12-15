package osenv

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// ConfigCheck declares a structured key/path check over one or more config files.
type ConfigCheck struct {
	Path     string   `json:"path,omitempty"`
	Paths    []string `json:"paths,omitempty"`
	Format   string   `json:"format"` // json, env, ini, toml, yaml, nginx_directive
	Key      string   `json:"key"`
	Expected string   `json:"expected"`
	Type     string   `json:"type,omitempty"` // optional for json: string, number, bool
}

// EvalConfigCheck parses target file(s) using structured format semantics and verifies Key == Expected.
func (s *State) EvalConfigCheck(defaultPath string, chk ConfigCheck) (bool, string) {
	paths := chk.Paths
	if len(paths) == 0 {
		p := chk.Path
		if p == "" {
			p = defaultPath
		}
		if p != "" {
			paths = []string{p}
		}
	}
	if len(paths) == 0 {
		return false, "config check missing target path"
	}

	switch strings.ToLower(strings.TrimSpace(chk.Format)) {
	case "json":
		txt, err := s.ReadFile(paths[len(paths)-1])
		if err != nil {
			return false, err.Error()
		}
		return evalJSONConfigCheck(paths[len(paths)-1], txt, chk.Key, chk.Expected, chk.Type)
	case "env", "ini":
		return s.evalEnvLikeConfigCheck(paths, chk.Key, chk.Expected, false)
	case "toml":
		return s.evalEnvLikeConfigCheck(paths, chk.Key, chk.Expected, true)
	case "yaml", "yml":
		txt, err := s.ReadFile(paths[len(paths)-1])
		if err != nil {
			return false, err.Error()
		}
		return evalYAMLConfigCheck(paths[len(paths)-1], txt, chk.Key, chk.Expected)
	case "nginx", "nginx_directive", "nginx_upstream":
		txt, err := s.ReadFile(paths[len(paths)-1])
		if err != nil {
			return false, err.Error()
		}
		return evalNginxDirectiveCheck(paths[len(paths)-1], txt, chk.Key, chk.Expected)
	default:
		return false, fmt.Sprintf("unsupported config format %q", chk.Format)
	}
}

func evalJSONConfigCheck(filePath, txt, dotKey, expected, wantType string) (bool, string) {
	dec := json.NewDecoder(strings.NewReader(txt))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return false, fmt.Sprintf("%s invalid JSON: %v", filePath, err)
	}
	cur := root
	parts := strings.Split(dotKey, ".")
	for _, part := range parts {
		obj, ok := cur.(map[string]any)
		if !ok {
			return false, fmt.Sprintf("%s missing object along path %q", filePath, dotKey)
		}
		next, exists := obj[part]
		if !exists {
			return false, fmt.Sprintf("%s missing JSON key %q", filePath, dotKey)
		}
		cur = next
	}
	gotType, gotStr, ok := formatJSONScalar(cur)
	if !ok {
		return false, fmt.Sprintf("%s key %q is not a scalar JSON value", filePath, dotKey)
	}
	if wantType != "" && !strings.EqualFold(gotType, wantType) {
		return false, fmt.Sprintf("%s key %q has type %s, want %s", filePath, dotKey, gotType, wantType)
	}
	if gotStr == expected {
		return true, fmt.Sprintf("%s %s=%s (%s)", filePath, dotKey, gotStr, gotType)
	}
	return false, fmt.Sprintf("%s %s=%q, want %q", filePath, dotKey, gotStr, expected)
}

func formatJSONScalar(v any) (string, string, bool) {
	switch tv := v.(type) {
	case string:
		return "string", tv, true
	case bool:
		return "bool", strconv.FormatBool(tv), true
	case json.Number:
		raw := strings.TrimSpace(tv.String())
		if iv, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return "number", strconv.FormatInt(iv, 10), true
		}
		if fv, err := strconv.ParseFloat(raw, 64); err == nil {
			return "number", strconv.FormatFloat(fv, 'f', -1, 64), true
		}
		return "number", raw, true
	default:
		return "", "", false
	}
}

func (s *State) evalEnvLikeConfigCheck(paths []string, key, expected string, isTOML bool) (bool, string) {
	merged := map[string]string{}
	for _, rawP := range paths {
		optional := strings.HasPrefix(rawP, "-")
		cleanP := strings.TrimPrefix(rawP, "-")
		txt, err := s.ReadFile(cleanP)
		if err != nil {
			if optional {
				continue
			}
			return false, fmt.Sprintf("failed to read %s: %v", cleanP, err)
		}
		parsed := ParseKeyValueMap(txt, isTOML)
		for k, v := range parsed {
			merged[k] = v
		}
	}
	got, ok := merged[key]
	if !ok {
		return false, fmt.Sprintf("key %q not set in %s", key, strings.Join(paths, ", "))
	}
	if got == expected {
		return true, fmt.Sprintf("%s=%q", key, got)
	}
	return false, fmt.Sprintf("%s=%q, want %q", key, got, expected)
}

// ParseKeyValueMap parses ENV, INI, shell assignment, or flat/sectioned TOML files.
// Comments (# or ; outside quotes) are ignored; quoted values are unquoted; later keys override earlier ones.
func ParseKeyValueMap(txt string, isTOML bool) map[string]string {
	out := map[string]string{}
	section := ""
	for _, rawLine := range strings.Split(txt, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || (!isTOML && strings.HasPrefix(line, ";")) {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.Contains(line, "]") {
			end := strings.IndexByte(line, ']')
			section = strings.TrimSpace(line[1:end])
			continue
		}
		if !isTOML {
			line = strings.TrimPrefix(line, "export ")
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:eq])
		if k == "" {
			continue
		}
		val, ok := parseScalarConfigValue(line[eq+1:], !isTOML)
		if !ok {
			continue
		}
		out[k] = val
		if section != "" {
			out[section+"."+k] = val
		}
	}
	return out
}

func parseScalarConfigValue(raw string, allowSemicolonComment bool) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", true
	}
	if v[0] == '"' || v[0] == '\'' {
		quote := v[0]
		var b strings.Builder
		escaped := false
		closed := false
		for i := 1; i < len(v); i++ {
			ch := v[i]
			if escaped {
				b.WriteByte(ch)
				escaped = false
				continue
			}
			if quote == '"' && ch == '\\' {
				escaped = true
				continue
			}
			if ch == quote {
				closed = true
				rest := strings.TrimSpace(v[i+1:])
				if rest != "" && !strings.HasPrefix(rest, "#") && !(allowSemicolonComment && strings.HasPrefix(rest, ";")) {
					return "", false
				}
				break
			}
			b.WriteByte(ch)
		}
		if !closed {
			return "", false
		}
		return b.String(), true
	}
	// Strip unquoted inline comment preceded by whitespace.
	for i := 0; i < len(v); i++ {
		if (v[i] == '#' || (allowSemicolonComment && v[i] == ';')) && (i == 0 || v[i-1] == ' ' || v[i-1] == '\t') {
			v = strings.TrimSpace(v[:i])
			break
		}
	}
	return strings.TrimSpace(v), true
}

func evalYAMLConfigCheck(filePath, txt, dotKey, expected string) (bool, string) {
	vals := ParseSimpleYAMLMap(txt)
	got, ok := vals[dotKey]
	if !ok {
		return false, fmt.Sprintf("%s missing YAML key %q", filePath, dotKey)
	}
	if got == expected {
		return true, fmt.Sprintf("%s %s=%q", filePath, dotKey, got)
	}
	return false, fmt.Sprintf("%s %s=%q, want %q", filePath, dotKey, got, expected)
}

// ParseSimpleYAMLMap parses indentation-based key: value YAML documents ignoring comments and handling quotes.
func ParseSimpleYAMLMap(txt string) map[string]string {
	type frame struct {
		indent int
		key    string
	}
	out := map[string]string{}
	var stack []frame
	for _, rawLine := range strings.Split(txt, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || trimmed == "---" {
			continue
		}
		indent := len(rawLine) - len(strings.TrimLeft(rawLine, " "))
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			continue
		}
		k := strings.TrimSpace(trimmed[:colon])
		rest := strings.TrimSpace(trimmed[colon+1:])
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		fullKey := k
		if len(stack) > 0 {
			parts := make([]string, 0, len(stack)+1)
			for _, f := range stack {
				parts = append(parts, f.key)
			}
			parts = append(parts, k)
			fullKey = strings.Join(parts, ".")
		}
		if rest == "" || strings.HasPrefix(rest, "#") {
			stack = append(stack, frame{indent: indent, key: k})
			continue
		}
		if val, ok := parseScalarConfigValue(rest, false); ok {
			out[fullKey] = val
			if len(stack) == 0 {
				out[k] = val
			}
		}
	}
	return out
}

func evalNginxDirectiveCheck(filePath, txt, directive, expected string) (bool, string) {
	vals := ParseNginxDirectives(txt)
	entries := vals[directive]
	if len(entries) == 0 {
		return false, fmt.Sprintf("%s missing active directive %q", filePath, directive)
	}
	got := entries[len(entries)-1]
	if got == expected {
		return true, fmt.Sprintf("%s %s=%q", filePath, directive, got)
	}
	return false, fmt.Sprintf("%s %s=%q, want %q", filePath, directive, got, expected)
}

// ParseNginxDirectives extracts active (non-comment) nginx directives keyed by directive name.
func ParseNginxDirectives(txt string) map[string][]string {
	out := map[string][]string{}
	for _, rawLine := range strings.Split(txt, "\n") {
		line := stripHashComment(rawLine)
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		for _, stmt := range strings.Split(line, ";") {
			s := strings.TrimSpace(stmt)
			s = strings.TrimLeft(s, "{}")
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			fields := strings.Fields(s)
			if len(fields) < 2 {
				continue
			}
			dir := fields[0]
			val := strings.Join(fields[1:], " ")
			out[dir] = append(out[dir], val)
		}
	}
	return out
}

func stripHashComment(line string) string {
	inSingle := false
	inDouble := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble {
				return line[:i]
			}
		}
	}
	return line
}
