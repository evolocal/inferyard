package clientconnect

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	if sec == "" {
		return nil, errors.New("clientconnect: toml_section requires non-empty toml_section")
	}
	header := "[" + sec + "]"
	bodyLines := splitNonEmptyTrimmedBlock(renderedBody)
	if len(bodyLines) == 0 || !isTOMLSectionHeader(bodyLines[0], header) {
		bodyLines = append([]string{header}, bodyLines...)
	}

	src := strings.ReplaceAll(string(existing), "\r\n", "\n")
	if strings.TrimSpace(src) == "" {
		return []byte(strings.Join(bodyLines, "\n") + "\n"), nil
	}

	lines := strings.Split(strings.TrimSuffix(src, "\n"), "\n")
	start := -1
	for i, line := range lines {
		if isTOMLSectionHeader(line, header) {
			start = i
			break
		}
	}

	var out []string
	if start >= 0 {
		end := len(lines)
		for i := start + 1; i < len(lines); i++ {
			if strings.HasPrefix(strings.TrimSpace(lines[i]), "[") {
				end = i
				break
			}
		}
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
	return []byte(strings.Join(out, "\n") + "\n"), nil
}

func isTOMLSectionHeader(line, wantHeader string) bool {
	trimmed := strings.TrimSpace(line)
	if idx := strings.IndexByte(trimmed, '#'); idx >= 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	return trimmed == wantHeader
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
