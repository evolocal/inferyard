package osenv

import (
	"fmt"
	"strings"
)

func evalYAMLConfigCheck(filePath, txt, dotKey, expected string) (bool, string) {
	vals, err := ParseSimpleYAMLMap(txt)
	if err != nil {
		return false, fmt.Sprintf("%s invalid YAML: %v", filePath, err)
	}
	got, ok := vals[dotKey]
	if !ok {
		return false, fmt.Sprintf("%s missing YAML key %q", filePath, dotKey)
	}
	if got == expected {
		return true, fmt.Sprintf("%s %s=%q", filePath, dotKey, got)
	}
	return false, fmt.Sprintf("%s %s=%q, want %q", filePath, dotKey, got, expected)
}

// ParseSimpleYAMLMap parses block mappings, inline flow mappings ({k: v}), and ignores content inside block scalars (|/>).
func ParseSimpleYAMLMap(txt string) (map[string]string, error) {
	if flowBody, isFlow := extractYAMLFlowDoc(txt); isFlow {
		return parseYAMLFlowMapping("", flowBody)
	}
	type frame struct {
		indent int
		key    string
	}
	out := map[string]string{}
	var stack []frame
	inBlockScalar := false
	blockParentIndent := -1
	blockKey := ""
	var blockLines []string

	flushBlock := func() {
		if inBlockScalar {
			out[blockKey] = strings.Join(blockLines, "\n")
			inBlockScalar = false
			blockParentIndent = -1
			blockKey = ""
			blockLines = nil
		}
	}

	for _, rawLine := range strings.Split(txt, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if inBlockScalar {
			if trimmed == "" || indent > blockParentIndent {
				blockLines = append(blockLines, strings.TrimSpace(line))
				continue
			}
			flushBlock()
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || trimmed == "---" || trimmed == "..." {
			continue
		}
		wsLen := len(line) - len(strings.TrimLeft(line, " \t"))
		if strings.ContainsRune(line[:wsLen], '\t') {
			return nil, fmt.Errorf("tab indentation is not allowed in YAML: %q", trimmed)
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			return nil, fmt.Errorf("invalid YAML mapping line %q", trimmed)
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
		if isYAMLBlockScalarHeader(rest) {
			inBlockScalar = true
			blockParentIndent = indent
			blockKey = fullKey
			blockLines = nil
			continue
		}
		if strings.HasPrefix(rest, "{") && strings.HasSuffix(rest, "}") {
			sub, err := parseYAMLFlowMapping(fullKey, rest)
			if err != nil {
				return nil, err
			}
			for sk, sv := range sub {
				out[sk] = sv
			}
			continue
		}
		val, ok := parseScalarConfigValue(rest, false)
		if !ok {
			return nil, fmt.Errorf("invalid YAML scalar for key %q", fullKey)
		}
		out[fullKey] = val
		if len(stack) == 0 {
			out[k] = val
		}
	}
	flushBlock()
	return out, nil
}

func extractYAMLFlowDoc(txt string) (string, bool) {
	var body []string
	for _, rawLine := range strings.Split(txt, "\n") {
		t := strings.TrimSpace(rawLine)
		if t == "" || strings.HasPrefix(t, "#") || t == "---" || t == "..." {
			continue
		}
		body = append(body, strings.TrimSpace(stripHashComment(t)))
	}
	joined := strings.TrimSpace(strings.Join(body, " "))
	if strings.HasPrefix(joined, "{") && strings.HasSuffix(joined, "}") {
		return joined, true
	}
	return "", false
}

func isYAMLBlockScalarHeader(rest string) bool {
	head := strings.TrimSpace(stripHashComment(rest))
	return head == "|" || head == "|-" || head == "|+" || head == ">" || head == ">-" || head == ">+"
}

func parseYAMLFlowMapping(prefix, raw string) (map[string]string, error) {
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	out := map[string]string{}
	if inner == "" {
		return out, nil
	}
	items := splitTopLevelComma(inner)
	for _, item := range items {
		part := strings.TrimSpace(item)
		if part == "" {
			continue
		}
		colon := strings.IndexByte(part, ':')
		if colon <= 0 {
			return nil, fmt.Errorf("invalid flow mapping entry %q", part)
		}
		k := strings.Trim(strings.TrimSpace(part[:colon]), `"'`)
		vRaw := strings.TrimSpace(part[colon+1:])
		fullK := k
		if prefix != "" {
			fullK = prefix + "." + k
		}
		if strings.HasPrefix(vRaw, "{") && strings.HasSuffix(vRaw, "}") {
			sub, err := parseYAMLFlowMapping(fullK, vRaw)
			if err != nil {
				return nil, err
			}
			for sk, sv := range sub {
				out[sk] = sv
			}
			continue
		}
		v, ok := parseScalarConfigValue(vRaw, false)
		if !ok {
			return nil, fmt.Errorf("invalid flow value %q", vRaw)
		}
		out[fullK] = v
	}
	return out, nil
}

func splitTopLevelComma(s string) []string {
	var out []string
	var cur strings.Builder
	depth, inSingle, inDouble := 0, false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == '\'' && !inDouble:
			inSingle = !inSingle
		case ch == '"' && !inSingle:
			inDouble = !inDouble
		case !inSingle && !inDouble && (ch == '{' || ch == '['):
			depth++
		case !inSingle && !inDouble && (ch == '}' || ch == ']'):
			depth--
		case !inSingle && !inDouble && depth == 0 && ch == ',':
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func evalNginxDirectiveCheck(filePath, txt, scopedKey, expected string) (bool, string) {
	vals, err := ParseNginxDirectives(txt)
	if err != nil {
		return false, fmt.Sprintf("%s invalid nginx config: %v", filePath, err)
	}
	entries := vals[scopedKey]
	if len(entries) == 0 {
		return false, fmt.Sprintf("%s missing active directive %q", filePath, scopedKey)
	}
	for _, got := range entries {
		if got != expected {
			return false, fmt.Sprintf("%s %s has unexpected active entry %q, want %q", filePath, scopedKey, got, expected)
		}
	}
	return true, fmt.Sprintf("%s %s=%q", filePath, scopedKey, expected)
}

// ParseNginxDirectives parses nginx blocks and semicolon-terminated directives with block scoping.
// Example: `upstream backend { server 127.0.0.1:7001; }` records key `upstream.backend.server` = `"127.0.0.1:7001"`.
func ParseNginxDirectives(txt string) (map[string][]string, error) {
	out := map[string][]string{}
	var scopes []string
	var cur strings.Builder
	inSingle, inDouble := false, false

	for i := 0; i < len(txt); i++ {
		ch := txt[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(ch)
			continue
		}
		if !inSingle && !inDouble {
			if ch == '#' {
				for i < len(txt) && txt[i] != '\n' {
					i++
				}
				if i < len(txt) {
					cur.WriteByte('\n')
				}
				continue
			}
			switch ch {
			case '{':
				hdr := strings.Fields(strings.TrimSpace(cur.String()))
				cur.Reset()
				if len(hdr) == 0 {
					return nil, fmt.Errorf("unexpected '{' without block header")
				}
				scopes = append(scopes, strings.Join(hdr, "."))
				continue
			case '}':
				if rem := strings.TrimSpace(cur.String()); rem != "" {
					return nil, fmt.Errorf("directive %q missing terminating ';'", rem)
				}
				if len(scopes) == 0 {
					return nil, fmt.Errorf("unexpected closing '}'")
				}
				scopes = scopes[:len(scopes)-1]
				continue
			case ';':
				stmt := strings.TrimSpace(cur.String())
				cur.Reset()
				if stmt == "" {
					continue
				}
				fields := strings.Fields(stmt)
				if len(fields) < 2 {
					return nil, fmt.Errorf("incomplete directive %q", stmt)
				}
				dir := fields[0]
				val := strings.Join(fields[1:], " ")
				if len(scopes) > 0 {
					scopedKey := strings.Join(scopes, ".") + "." + dir
					out[scopedKey] = append(out[scopedKey], val)
				} else {
					out[dir] = append(out[dir], val)
				}
				continue
			}
		}
		cur.WriteByte(ch)
	}
	if inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote in nginx config")
	}
	if len(scopes) > 0 {
		return nil, fmt.Errorf("unclosed block %q", scopes[len(scopes)-1])
	}
	if rem := strings.TrimSpace(cur.String()); rem != "" {
		return nil, fmt.Errorf("directive %q missing terminating ';'", rem)
	}
	return out, nil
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
