package clientconnect

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/toml"
)

const (
	defaultGatewayBaseURL = "http://127.0.0.1:11435/v1"
	defaultCurrentModel   = "current"
	defaultPlaceholderKey = "not-needed"
)

type templateVars struct {
	GatewayBaseURL string
	CurrentModel   string
	APIKey         string
	ConfigPath     string
}

func buildTemplateVars(gw GatewayInfo, cfgPath string) templateVars {
	baseURL := strings.TrimRight(strings.TrimSpace(gw.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultGatewayBaseURL
	}
	model := strings.TrimSpace(gw.CurrentModel)
	if model == "" {
		model = defaultCurrentModel
	}
	return templateVars{
		GatewayBaseURL: baseURL,
		CurrentModel:   model,
		APIKey:         defaultPlaceholderKey,
		ConfigPath:     cfgPath,
	}
}

func jsonEscapeInner(s string) string {
	b, err := json.Marshal(s)
	if err != nil || len(b) < 2 {
		return s
	}
	return string(b[1 : len(b)-1])
}

func renderTemplate(tmpl string, vars templateVars, escapeForString bool) string {
	gURL, model, key, cfgPath := vars.GatewayBaseURL, vars.CurrentModel, vars.APIKey, vars.ConfigPath
	if escapeForString {
		gURL = jsonEscapeInner(gURL)
		model = jsonEscapeInner(model)
		key = jsonEscapeInner(key)
		cfgPath = jsonEscapeInner(cfgPath)
	}
	repl := strings.NewReplacer(
		"{{gateway_base_url}}", gURL,
		"{{current_model}}", model,
		"{{api_key}}", key,
		"{{config_path}}", cfgPath,
	)
	return repl.Replace(tmpl)
}

func expandConfigPath(raw string, homeDirFn func() (string, error), getenvFn func(string) string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if getenvFn != nil {
		trimmed = os.Expand(trimmed, getenvFn)
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
		if homeDirFn != nil {
			if home, err := homeDirFn(); err == nil && strings.TrimSpace(home) != "" {
				if trimmed == "~" {
					trimmed = home
				} else {
					trimmed = filepath.Join(home, trimmed[2:])
				}
			}
		}
	}
	return filepath.Clean(trimmed)
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("clientconnect: target config path is empty")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config directory %q: %w", dir, err)
	}
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".inferyard-cfg-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace config file %q: %w", path, err)
	}
	cleanup = false
	return nil
}

func applyJSONMerge(existing []byte, jsonPath []string, renderedFragment string) ([]byte, error) {
	if len(jsonPath) == 0 {
		return nil, errors.New("clientconnect: json_merge requires non-empty json_path")
	}
	var fragment any
	if err := json.Unmarshal([]byte(renderedFragment), &fragment); err != nil {
		return nil, fmt.Errorf("clientconnect: invalid JSON fragment template: %w", err)
	}

	root := map[string]any{}
	if len(bytes.TrimSpace(existing)) > 0 {
		if err := json.Unmarshal(existing, &root); err != nil || root == nil {
			return nil, fmt.Errorf("clientconnect: existing JSON config is invalid or not a JSON object: %w", err)
		}
	}

	cur := root
	for i := 0; i < len(jsonPath)-1; i++ {
		seg := jsonPath[i]
		rawNext, exists := cur[seg]
		if !exists || rawNext == nil {
			next := map[string]any{}
			cur[seg] = next
			cur = next
			continue
		}
		next, ok := rawNext.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("clientconnect: existing JSON path segment %q is not an object", seg)
		}
		cur = next
	}
	cur[jsonPath[len(jsonPath)-1]] = fragment

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("clientconnect: marshal merged JSON: %w", err)
	}
	return append(out, '\n'), nil
}

func applyTOMLSection(existing []byte, section, renderedBody string) ([]byte, error) {
	sec := strings.TrimSpace(section)
	wantPath, ok := parseTOMLTablePath(sec)
	if !ok {
		return nil, errors.New("clientconnect: toml_section requires valid non-empty toml_section")
	}
	header := "[" + sec + "]"
	bodyLines := splitNonEmptyTrimmedBlock(renderedBody)
	if len(bodyLines) == 0 || !isTOMLSectionHeader(bodyLines[0], wantPath) {
		bodyLines = append([]string{header}, bodyLines...)
	}

	src := strings.ReplaceAll(string(existing), "\r\n", "\n")
	var out []string
	if strings.TrimSpace(src) == "" {
		out = bodyLines
	} else {
		var existingDoc map[string]any
		if _, err := toml.Decode(src, &existingDoc); err != nil {
			return nil, fmt.Errorf("clientconnect: existing TOML config is invalid: %w", err)
		}
		lines := strings.Split(strings.TrimSuffix(src, "\n"), "\n")
		spans := splitTOMLSections(lines)
		start, end := -1, -1
		for _, sp := range spans {
			if sp.isHdr && !sp.isArray && slices.Equal(sp.path, wantPath) {
				start, end = sp.start, sp.end
				break
			}
		}
		if start >= 0 {
			// Preserve trailing blank separator before the following section.
			trailingBlank := end < len(lines)
			out = append(out, lines[:start]...)
			out = append(out, bodyLines...)
			if trailingBlank {
				out = append(out, "")
			}
			out = append(out, lines[end:]...)
		} else {
			// Trim trailing blank lines and append cleanly with one blank separator.
			lastNonBlank := len(lines) - 1
			for lastNonBlank >= 0 && strings.TrimSpace(lines[lastNonBlank]) == "" {
				lastNonBlank--
			}
			out = append(out, lines[:lastNonBlank+1]...)
			out = append(out, "")
			out = append(out, bodyLines...)
		}
	}

	result := []byte(strings.Join(out, "\n") + "\n")
	var parsed map[string]any
	if _, err := toml.Decode(string(result), &parsed); err != nil {
		return nil, fmt.Errorf("clientconnect: resulting TOML config is invalid: %w", err)
	}
	return result, nil
}

func stripTOMLComment(line string) string {
	var quote byte
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if quote != 0 {
			if quote == '"' && ch == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == '#' {
			return strings.TrimSpace(line[:i])
		}
	}
	return strings.TrimSpace(line)
}

func parseTOMLTablePath(raw string) ([]string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}
	var parts []string
	i := 0
	for {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			return nil, false
		}
		switch s[i] {
		case '"':
			end := i + 1
			for end < len(s) {
				if s[end] == '\\' && end+1 < len(s) {
					end += 2
					continue
				}
				if s[end] == '"' {
					break
				}
				end++
			}
			if end >= len(s) || s[end] != '"' {
				return nil, false
			}
			unquoted, err := strconv.Unquote(s[i : end+1])
			if err != nil {
				return nil, false
			}
			parts = append(parts, unquoted)
			i = end + 1
		case '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, false
			}
			parts = append(parts, s[i+1:i+1+end])
			i += end + 2
		default:
			start := i
			for i < len(s) && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= '0' && s[i] <= '9') || s[i] == '_' || s[i] == '-') {
				i++
			}
			if i == start {
				return nil, false
			}
			parts = append(parts, s[start:i])
		}
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i == len(s) {
			return parts, len(parts) > 0
		}
		if s[i] != '.' {
			return nil, false
		}
		i++
	}
}

func parseTOMLAnyHeader(line string) ([]string, bool, bool) {
	trimmed := stripTOMLComment(line)
	if strings.HasPrefix(trimmed, "[[") && strings.HasSuffix(trimmed, "]]") {
		p, ok := parseTOMLTablePath(trimmed[2 : len(trimmed)-2])
		return p, true, ok
	}
	if strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "[[") && strings.HasSuffix(trimmed, "]") {
		p, ok := parseTOMLTablePath(trimmed[1 : len(trimmed)-1])
		return p, false, ok
	}
	return nil, false, false
}

func isTOMLOwnedSectionPath(path, wantPath []string) bool {
	return len(path) >= len(wantPath) && slices.Equal(path[:len(wantPath)], wantPath)
}

type tomlSectionSpan struct {
	start   int
	end     int
	path    []string
	isHdr   bool
	isArray bool
}

// advanceTOMLMultilineState tracks TOML multiline string delimiters (""" and ''')
// across lines so header-like text inside string literals is never parsed as a table.
func advanceTOMLMultilineState(line string, mlQuote byte) byte {
	for i := 0; i < len(line); {
		if mlQuote != 0 {
			if mlQuote == '"' && line[i] == '\\' {
				i += 2
				continue
			}
			if line[i] == mlQuote && i+2 < len(line) && line[i+1] == mlQuote && line[i+2] == mlQuote {
				run := 3
				for run < 5 && i+run < len(line) && line[i+run] == mlQuote {
					run++
				}
				i += run
				mlQuote = 0
				continue
			}
			i++
			continue
		}
		switch line[i] {
		case '#':
			return 0
		case '"':
			if i+2 < len(line) && line[i+1] == '"' && line[i+2] == '"' {
				mlQuote = '"'
				i += 3
				continue
			}
			i++
			for i < len(line) {
				if line[i] == '\\' {
					i += 2
					continue
				}
				if line[i] == '"' {
					i++
					break
				}
				i++
			}
		case '\'':
			if i+2 < len(line) && line[i+1] == '\'' && line[i+2] == '\'' {
				mlQuote = '\''
				i += 3
				continue
			}
			i++
			for i < len(line) {
				if line[i] == '\'' {
					i++
					break
				}
				i++
			}
		default:
			i++
		}
	}
	return mlQuote
}

func splitTOMLSections(lines []string) []tomlSectionSpan {
	spans := []tomlSectionSpan{{start: 0}}
	var mlQuote byte
	for i, line := range lines {
		if mlQuote == 0 {
			if path, isArr, ok := parseTOMLAnyHeader(line); ok {
				spans[len(spans)-1].end = i
				spans = append(spans, tomlSectionSpan{start: i, path: path, isHdr: true, isArray: isArr})
			}
		}
		mlQuote = advanceTOMLMultilineState(line, mlQuote)
	}
	spans[len(spans)-1].end = len(lines)
	return spans
}

func parseTOMLTableHeader(line string) ([]string, bool) {
	path, isArr, ok := parseTOMLAnyHeader(line)
	return path, ok && !isArr
}

func isTOMLSectionHeader(line string, wantPath []string) bool {
	got, ok := parseTOMLTableHeader(line)
	return ok && slices.Equal(got, wantPath)
}

func lookupTOMLTable(doc map[string]any, path []string) (map[string]any, bool) {
	cur := doc
	for _, seg := range path {
		next, ok := cur[seg].(map[string]any)
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func mapContainsString(v any, needle string) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(x, needle)
	case map[string]any:
		for _, child := range x {
			if mapContainsString(child, needle) {
				return true
			}
		}
	case []any:
		for _, child := range x {
			if mapContainsString(child, needle) {
				return true
			}
		}
	}
	return false
}

func splitNonEmptyTrimmedBlock(raw string) []string {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func buildConfigSnippet(spec *ClientSpec, vars templateVars) string {
	cw := spec.ConfigWrite
	if strings.TrimSpace(cw.ConfigSnippetTemplate) != "" {
		return strings.TrimSpace(renderTemplate(cw.ConfigSnippetTemplate, vars, false))
	}
	if strings.TrimSpace(cw.Template) == "" {
		return ""
	}
	switch cw.Mode {
	case "json_merge":
		rendered := renderTemplate(cw.Template, vars, true)
		if merged, err := applyJSONMerge(nil, cw.JSONPath, rendered); err == nil {
			return strings.TrimSpace(string(merged))
		}
		return strings.TrimSpace(rendered)
	case "toml_section":
		rendered := renderTemplate(cw.Template, vars, true)
		if merged, err := applyTOMLSection(nil, cw.TOMLSection, rendered); err == nil {
			return strings.TrimSpace(string(merged))
		}
		return strings.TrimSpace(rendered)
	case "yaml_provider_block":
		rendered := renderTemplate(cw.Template, vars, true)
		if merged, err := applyYAMLProviderBlock(nil, cw.YAMLSectionPath, cw.ProviderID, rendered); err == nil {
			return strings.TrimSpace(string(merged))
		}
		return strings.TrimSpace(rendered)
	case "yaml_delimited_block":
		rendered := renderTemplate(cw.Template, vars, true)
		if merged, err := applyYAMLDelimitedBlock(nil, cw.ProviderID, rendered); err == nil {
			return strings.TrimSpace(string(merged))
		}
		return strings.TrimSpace(rendered)
	default:
		return strings.TrimSpace(renderTemplate(cw.Template, vars, false))
	}
}
