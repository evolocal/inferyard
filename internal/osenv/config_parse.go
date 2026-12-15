package osenv

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// ConfigCheck declares a structured key/path check over one or more config files.
type ConfigCheck struct {
	Path     string   `json:"path,omitempty"`
	Paths    []string `json:"paths,omitempty"`
	Format   string   `json:"format"` // json, env, ini, toml, yaml, nginx_directive
	Key      string   `json:"key"`
	Expected string   `json:"expected"`
	Type     string   `json:"type,omitempty"` // optional scalar type: string, number, bool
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
	case "toml":
		txt, err := s.ReadFile(paths[len(paths)-1])
		if err != nil {
			return false, err.Error()
		}
		return evalTOMLConfigCheck(paths[len(paths)-1], txt, chk.Key, chk.Expected, chk.Type)
	case "env":
		return s.evalEnvLikeConfigCheck(paths, chk.Key, chk.Expected, true)
	case "ini":
		return s.evalEnvLikeConfigCheck(paths, chk.Key, chk.Expected, false)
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
	// Reject any trailing tokens or concatenated JSON documents.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return false, fmt.Sprintf("%s invalid JSON: unexpected trailing content", filePath)
	}
	return evalObjectPathScalar(filePath, "JSON", root, dotKey, expected, wantType)
}

func evalTOMLConfigCheck(filePath, txt, dotKey, expected, wantType string) (bool, string) {
	var root map[string]any
	if _, err := toml.Decode(txt, &root); err != nil {
		return false, fmt.Sprintf("%s invalid TOML: %v", filePath, err)
	}
	return evalObjectPathScalar(filePath, "TOML", root, dotKey, expected, wantType)
}

func evalObjectPathScalar(filePath, kindLabel string, root any, dotKey, expected, wantType string) (bool, string) {
	cur := root
	for _, part := range strings.Split(dotKey, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return false, fmt.Sprintf("%s missing object along %s path %q", filePath, kindLabel, dotKey)
		}
		next, exists := obj[part]
		if !exists {
			return false, fmt.Sprintf("%s missing %s key %q", filePath, kindLabel, dotKey)
		}
		cur = next
	}
	gotType, gotStr, ok := formatTypedScalar(cur)
	if !ok {
		return false, fmt.Sprintf("%s key %q is not a scalar %s value", filePath, dotKey, kindLabel)
	}
	if wantType != "" && !strings.EqualFold(gotType, wantType) {
		return false, fmt.Sprintf("%s key %q has type %s, want %s", filePath, dotKey, gotType, wantType)
	}
	if gotStr == expected {
		return true, fmt.Sprintf("%s %s=%s (%s)", filePath, dotKey, gotStr, gotType)
	}
	return false, fmt.Sprintf("%s %s=%q, want %q", filePath, dotKey, gotStr, expected)
}

func formatTypedScalar(v any) (string, string, bool) {
	switch tv := v.(type) {
	case string:
		return "string", tv, true
	case bool:
		return "bool", strconv.FormatBool(tv), true
	case int64:
		return "number", strconv.FormatInt(tv, 10), true
	case int:
		return "number", strconv.Itoa(tv), true
	case float64:
		return "number", strconv.FormatFloat(tv, 'f', -1, 64), true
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

func (s *State) evalEnvLikeConfigCheck(paths []string, key, expected string, strictShell bool) (bool, string) {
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
		parsed, pErr := parseKeyValueStrict(txt, strictShell)
		if pErr != nil {
			return false, fmt.Sprintf("%s syntax error: %v", cleanP, pErr)
		}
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

// ParseKeyValueMap parses ENV/INI files leniently for internal fallback paths.
func ParseKeyValueMap(txt string, _ bool) map[string]string {
	m, err := parseKeyValueStrict(txt, false)
	if err != nil {
		return map[string]string{}
	}
	return m
}

// parseKeyValueStrict parses POSIX shell ENV (strictShell=true) or INI (strictShell=false) files.
func parseKeyValueStrict(txt string, strictShell bool) (map[string]string, error) {
	out := map[string]string{}
	section := ""
	for lineNo, rawLine := range strings.Split(txt, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || (!strictShell && strings.HasPrefix(trimmed, ";")) {
			continue
		}
		if !strictShell && strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			continue
		}
		work := trimmed
		if strictShell && strings.HasPrefix(work, "export") && len(work) > 6 && (work[6] == ' ' || work[6] == '\t') {
			work = strings.TrimSpace(work[6:])
		}
		eq := strings.IndexByte(work, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE assignment", lineNo+1)
		}
		rawKey := work[:eq]
		rawVal := work[eq+1:]
		if strictShell {
			if !isValidShellIdent(rawKey) {
				return nil, fmt.Errorf("line %d: invalid shell identifier %q (no spaces allowed around '=')", lineNo+1, rawKey)
			}
			val, err := parseShellAssignedValue(rawVal)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNo+1, err)
			}
			out[rawKey] = val
			continue
		}
		k := strings.TrimSpace(rawKey)
		if k == "" {
			return nil, fmt.Errorf("line %d: empty key", lineNo+1)
		}
		val, ok := parseScalarConfigValue(rawVal, true)
		if !ok {
			return nil, fmt.Errorf("line %d: invalid value for %q", lineNo+1, k)
		}
		out[k] = val
		if section != "" {
			out[section+"."+k] = val
		}
	}
	return out, nil
}

func isValidShellIdent(k string) bool {
	if len(k) == 0 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

func parseShellAssignedValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	// Leading space after '=' is only valid if empty assignment followed by spaces/comment (e.g. KEY= # empty).
	if raw[0] == ' ' || raw[0] == '\t' {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			return "", nil
		}
		return "", fmt.Errorf("unexpected whitespace after '=' in shell assignment")
	}
	if raw[0] == '"' || raw[0] == '\'' {
		v, ok := parseQuotedShellOrINI(raw, false)
		if !ok {
			return "", fmt.Errorf("malformed quoted shell value")
		}
		return v, nil
	}
	// Unquoted shell value: stops before whitespace + '#' comment; rejects bare internal spaces.
	val := raw
	for i := 0; i < len(val); i++ {
		if val[i] == '#' && i > 0 && (val[i-1] == ' ' || val[i-1] == '\t') {
			val = strings.TrimRight(val[:i], " \t")
			break
		}
	}
	val = strings.TrimRight(val, " \t")
	if strings.ContainsAny(val, " \t") {
		return "", fmt.Errorf("unquoted whitespace in shell value %q", val)
	}
	return val, nil
}

func parseQuotedShellOrINI(v string, allowSemicolonComment bool) (string, bool) {
	quote := v[0]
	var b strings.Builder
	closed := false
	for i := 1; i < len(v); i++ {
		ch := v[i]
		// POSIX double-quote rules: only escape \, ", $, ` so Windows paths like "C:\ProgramData\..." keep backslashes!
		if quote == '"' && ch == '\\' && i+1 < len(v) {
			nxt := v[i+1]
			if nxt == '"' || nxt == '\\' || nxt == '$' || nxt == '`' {
				b.WriteByte(nxt)
				i++
				continue
			}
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

func parseScalarConfigValue(raw string, allowSemicolonComment bool) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", true
	}
	if v[0] == '"' || v[0] == '\'' {
		return parseQuotedShellOrINI(v, allowSemicolonComment)
	}
	for i := 0; i < len(v); i++ {
		if (v[i] == '#' || (allowSemicolonComment && v[i] == ';')) && (i == 0 || v[i-1] == ' ' || v[i-1] == '\t') {
			v = strings.TrimSpace(v[:i])
			break
		}
	}
	return strings.TrimSpace(v), true
}
