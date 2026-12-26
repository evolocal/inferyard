package clientconnect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"inferyard/internal/toml"
)

var _ Restorer = (*DeclarativeConnector)(nil)

// Restore cleanly removes InferYard's configuration for this declarative connector
// without disturbing unrelated user settings. It is safe and idempotent.
func (c *DeclarativeConnector) Restore(_ context.Context, _ GatewayInfo) (RestoreResult, error) {
	if c == nil {
		return RestoreResult{}, errors.New("clientconnect: nil declarative connector")
	}
	mode := c.spec.ConfigWrite.Mode
	if mode == "" {
		return RestoreResult{}, fmt.Errorf("clientconnect: %s does not support config restore", c.spec.ID)
	}
	cfgPath := c.resolvedConfigPath()
	if cfgPath == "" {
		return RestoreResult{}, fmt.Errorf("clientconnect: %s resolved empty config path", c.spec.ID)
	}

	readFn := c.deps.readFile
	if readFn == nil {
		readFn = os.ReadFile
	}
	writeFn := c.deps.writeFile
	if writeFn == nil {
		writeFn = atomicWriteFile
	}
	removeFn := c.deps.removeFile
	if removeFn == nil {
		removeFn = os.Remove
	}

	if mode == "file_template" {
		existing, err := readFn(cfgPath)
		if err != nil {
			if os.IsNotExist(err) {
				return RestoreResult{
					ConfigPath: cfgPath,
					Removed:    false,
					Message:    fmt.Sprintf("%s configuration is already absent at %s", c.spec.DisplayName, cfgPath),
				}, nil
			}
			return RestoreResult{}, fmt.Errorf("clientconnect: read %s config %q: %w", c.spec.ID, cfgPath, err)
		}
		if !c.matchesFileTemplateOwnership(string(existing), cfgPath) {
			return RestoreResult{
				ConfigPath: cfgPath,
				Removed:    false,
				Message:    fmt.Sprintf("%s file at %s is not managed by InferYard; left untouched", c.spec.DisplayName, cfgPath),
			}, nil
		}
		if err := removeFn(cfgPath); err != nil {
			if os.IsNotExist(err) {
				return RestoreResult{
					ConfigPath: cfgPath,
					Removed:    false,
					Message:    fmt.Sprintf("%s configuration is already absent at %s", c.spec.DisplayName, cfgPath),
				}, nil
			}
			return RestoreResult{}, fmt.Errorf("clientconnect: remove %s config %q: %w", c.spec.ID, cfgPath, err)
		}
		return RestoreResult{
			ConfigPath: cfgPath,
			Removed:    true,
			Message:    fmt.Sprintf("Removed %s configuration at %s", c.spec.DisplayName, cfgPath),
		}, nil
	}

	existing, err := readFn(cfgPath)
	if err != nil {
		if os.IsNotExist(err) {
			return RestoreResult{
				ConfigPath: cfgPath,
				Removed:    false,
				Message:    fmt.Sprintf("%s configuration is already absent at %s", c.spec.DisplayName, cfgPath),
			}, nil
		}
		return RestoreResult{}, fmt.Errorf("clientconnect: read %s config %q: %w", c.spec.ID, cfgPath, err)
	}

	var out []byte
	var removed, deleteFile bool
	switch mode {
	case "json_merge":
		out, removed, deleteFile, err = restoreJSONMerge(existing, c.spec.ConfigWrite.JSONPath)
	case "toml_section":
		out, removed, deleteFile, err = restoreTOMLSection(existing, c.spec.ConfigWrite.TOMLSection)
	case "yaml_delimited_block":
		out, removed, deleteFile, err = restoreYAMLDelimitedBlock(existing, c.spec.ConfigWrite.ProviderID)
	case "yaml_provider_block":
		out, removed, deleteFile, err = restoreYAMLProviderBlock(existing, c.spec.ConfigWrite.YAMLSectionPath, c.spec.ConfigWrite.ProviderID)
	default:
		return RestoreResult{}, fmt.Errorf("clientconnect: unsupported config_write mode %q", mode)
	}
	if err != nil {
		return RestoreResult{}, err
	}
	if !removed {
		return RestoreResult{
			ConfigPath: cfgPath,
			Removed:    false,
			Message:    fmt.Sprintf("No InferYard entry found in %s configuration at %s", c.spec.DisplayName, cfgPath),
		}, nil
	}
	if deleteFile {
		if err := removeFn(cfgPath); err != nil && !os.IsNotExist(err) {
			return RestoreResult{}, fmt.Errorf("clientconnect: remove empty %s config %q: %w", c.spec.ID, cfgPath, err)
		}
		return RestoreResult{
			ConfigPath: cfgPath,
			Removed:    true,
			Message:    fmt.Sprintf("Removed %s configuration at %s", c.spec.DisplayName, cfgPath),
		}, nil
	}
	if err := writeFn(cfgPath, out, 0o600); err != nil {
		return RestoreResult{}, fmt.Errorf("clientconnect: write restored %s config %q: %w", c.spec.ID, cfgPath, err)
	}
	return RestoreResult{
		ConfigPath: cfgPath,
		Removed:    true,
		Message:    fmt.Sprintf("Removed InferYard entry from %s configuration at %s", c.spec.DisplayName, cfgPath),
	}, nil
}

func (c *DeclarativeConnector) matchesFileTemplateOwnership(text, cfgPath string) bool {
	tmpl := strings.TrimSpace(strings.ReplaceAll(c.spec.ConfigWrite.Template, "\r\n", "\n"))
	if tmpl == "" {
		return false
	}
	normText := strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if normText == "" {
		return false
	}
	// Match exact template structure with placeholder wildcards so any file containing
	// extra user-authored keys/settings (e.g. "theme":"dark") is never deleted.
	quoted := regexp.QuoteMeta(tmpl)
	repl := strings.NewReplacer(
		regexp.QuoteMeta("{{gateway_base_url}}"), `[^\r\n"]+`,
		regexp.QuoteMeta("{{current_model}}"), `[^\r\n"]+`,
		regexp.QuoteMeta("{{api_key}}"), `[^\r\n"]+`,
		regexp.QuoteMeta("{{config_path}}"), `[^\r\n"]+`,
	)
	pattern := `^` + repl.Replace(quoted) + `$`
	re, err := regexp.Compile(pattern)
	if err != nil {
		return false
	}
	return re.MatchString(normText)
}

func restoreJSONMerge(existing []byte, jsonPath []string) ([]byte, bool, bool, error) {
	if len(jsonPath) == 0 {
		return nil, false, false, errors.New("clientconnect: json_merge restore requires non-empty json_path")
	}
	if len(bytes.TrimSpace(existing)) == 0 {
		return nil, false, false, nil
	}
	var root map[string]any
	if err := json.Unmarshal(existing, &root); err != nil || root == nil {
		return nil, false, false, fmt.Errorf("clientconnect: existing JSON config is invalid or not a JSON object: %w", err)
	}

	parents := make([]map[string]any, len(jsonPath))
	parents[0] = root
	cur := root
	for i := 0; i < len(jsonPath)-1; i++ {
		next, ok := cur[jsonPath[i]].(map[string]any)
		if !ok || next == nil {
			return nil, false, false, nil
		}
		parents[i+1] = next
		cur = next
	}

	leaf := jsonPath[len(jsonPath)-1]
	if _, exists := cur[leaf]; !exists {
		return nil, false, false, nil
	}
	delete(cur, leaf)

	// Prune empty ancestor objects created along jsonPath.
	for i := len(jsonPath) - 1; i > 0; i-- {
		if len(parents[i]) == 0 {
			delete(parents[i-1], jsonPath[i-1])
		} else {
			break
		}
	}

	if len(root) == 0 {
		return nil, true, true, nil
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, false, false, fmt.Errorf("clientconnect: marshal restored JSON: %w", err)
	}
	return append(out, '\n'), true, false, nil
}

func restoreTOMLSection(existing []byte, section string) ([]byte, bool, bool, error) {
	wantPath, ok := parseTOMLTablePath(section)
	if !ok {
		return nil, false, false, errors.New("clientconnect: toml_section restore requires valid non-empty toml_section")
	}
	src := strings.ReplaceAll(string(existing), "\r\n", "\n")
	if strings.TrimSpace(src) == "" {
		return nil, false, false, nil
	}
	var existingDoc map[string]any
	if _, err := toml.Decode(src, &existingDoc); err != nil {
		return nil, false, false, fmt.Errorf("clientconnect: existing TOML config is invalid: %w", err)
	}

	lines := strings.Split(strings.TrimSuffix(src, "\n"), "\n")
	spans := splitTOMLSections(lines)
	var groups [][]string
	var cur []string
	removed := false
	for _, sp := range spans {
		if sp.isHdr && isTOMLOwnedSectionPath(sp.path, wantPath) {
			removed = true
			if len(cur) > 0 {
				groups = append(groups, cur)
				cur = nil
			}
			continue
		}
		cur = append(cur, lines[sp.start:sp.end]...)
	}
	if len(cur) > 0 {
		groups = append(groups, cur)
	}
	if !removed {
		return nil, false, false, nil
	}

	joined := joinRemovedBlockGroups(groups)
	if joined == "" {
		return nil, true, true, nil
	}
	var parsed map[string]any
	if _, err := toml.Decode(joined, &parsed); err != nil {
		return nil, false, false, fmt.Errorf("clientconnect: restored TOML config is invalid: %w", err)
	}
	return []byte(joined), true, false, nil
}

func joinRemovedBlockGroups(groups [][]string) string {
	var out []string
	for _, grp := range groups {
		trimmed := trimOuterBlankLines(append([]string(nil), grp...))
		if len(trimmed) == 0 {
			continue
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, trimmed...)
	}
	if len(out) == 0 {
		return ""
	}
	text := strings.Join(out, "\n")
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text + "\n"
}

func restoreYAMLDelimitedBlock(existing []byte, providerID string) ([]byte, bool, bool, error) {
	src := strings.ReplaceAll(string(existing), "\r\n", "\n")
	if strings.TrimSpace(src) == "" {
		return nil, false, false, nil
	}
	lines := strings.Split(strings.TrimSuffix(src, "\n"), "\n")
	beginMarker, endMarker := yamlBlockMarkers(providerID)
	beginIdx, endIdx := findYAMLDelimitedRange(lines, beginMarker, endMarker)
	if beginIdx < 0 || endIdx < beginIdx {
		return nil, false, false, nil
	}
	joined := joinRemovedBlockLines(lines[:beginIdx], lines[endIdx+1:])
	if joined == "" {
		return nil, true, true, nil
	}
	return []byte(joined), true, false, nil
}

func restoreYAMLProviderBlock(existing []byte, sectionPath []string, providerID string) ([]byte, bool, bool, error) {
	if len(sectionPath) == 0 {
		sectionPath = []string{"llm-pi-ai", "providers"}
	}
	if len(sectionPath) != 2 {
		return nil, false, false, fmt.Errorf("clientconnect: yaml_provider_block restore requires 2-level section path, got %v", sectionPath)
	}
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		pid = "inferyard"
	}
	src := strings.ReplaceAll(string(existing), "\r\n", "\n")
	if strings.TrimSpace(src) == "" {
		return nil, false, false, nil
	}
	lines := strings.Split(strings.TrimSuffix(src, "\n"), "\n")

	beginMarker, endMarker := yamlBlockMarkers(pid)
	if beginIdx, endIdx := findYAMLDelimitedRange(lines, beginMarker, endMarker); beginIdx >= 0 && endIdx >= beginIdx {
		lines = spliceCompactLines(lines, beginIdx, endIdx+1)
	} else {
		p0Idx := findYAMLKeyLine(lines, 0, len(lines), 0, sectionPath[0])
		if p0Idx < 0 {
			return nil, false, false, nil
		}
		p0End := findYAMLBlockEnd(lines, p0Idx+1, 0)
		childIndent := detectYAMLChildIndent(lines, p0Idx+1, p0End, 2)
		p1Idx := findYAMLKeyLine(lines, p0Idx+1, p0End, childIndent, sectionPath[1])
		if p1Idx < 0 {
			return nil, false, false, nil
		}
		p1End := findYAMLBlockEnd(lines, p1Idx+1, childIndent)
		provIndent := detectYAMLChildIndent(lines, p1Idx+1, p1End, childIndent+2)
		provIdx := findYAMLKeyLine(lines, p1Idx+1, p1End, provIndent, pid)
		if provIdx < 0 {
			return nil, false, false, nil
		}
		provEnd := findYAMLBlockEnd(lines, provIdx+1, provIndent)
		removeEnd := lastNonBlankInRange(lines, provIdx, provEnd) + 1
		lines = spliceCompactLines(lines, provIdx, removeEnd)
	}

	// Prune empty sectionPath[1] and sectionPath[0] headers left behind after removal.
	if p0Idx := findYAMLKeyLine(lines, 0, len(lines), 0, sectionPath[0]); p0Idx >= 0 {
		p0End := findYAMLBlockEnd(lines, p0Idx+1, 0)
		childIndent := detectYAMLChildIndent(lines, p0Idx+1, p0End, 2)
		if p1Idx := findYAMLKeyLine(lines, p0Idx+1, p0End, childIndent, sectionPath[1]); p1Idx >= 0 {
			p1End := findYAMLBlockEnd(lines, p1Idx+1, childIndent)
			if isYAMLBlockHeaderOnly(lines[p1Idx], sectionPath[1]) && !hasYAMLChildLines(lines, p1Idx+1, p1End, childIndent) {
				lines = spliceCompactLines(lines, p1Idx, p1Idx+1)
			}
		}
		if p0Idx = findYAMLKeyLine(lines, 0, len(lines), 0, sectionPath[0]); p0Idx >= 0 {
			p0End = findYAMLBlockEnd(lines, p0Idx+1, 0)
			if isYAMLBlockHeaderOnly(lines[p0Idx], sectionPath[0]) && !hasYAMLChildLines(lines, p0Idx+1, p0End, 0) {
				lines = spliceCompactLines(lines, p0Idx, p0Idx+1)
			}
		}
	}

	lines = trimOuterBlankLines(lines)
	if len(lines) == 0 || strings.TrimSpace(strings.Join(lines, "\n")) == "" {
		return nil, true, true, nil
	}
	return []byte(strings.Join(lines, "\n") + "\n"), true, false, nil
}

func joinRemovedBlockLines(before, after []string) string {
	b := append([]string(nil), before...)
	a := append([]string(nil), after...)
	for len(b) > 0 && strings.TrimSpace(b[len(b)-1]) == "" {
		b = b[:len(b)-1]
	}
	for len(b) > 0 && strings.TrimSpace(b[0]) == "" {
		b = b[1:]
	}
	for len(a) > 0 && strings.TrimSpace(a[0]) == "" {
		a = a[1:]
	}
	for len(a) > 0 && strings.TrimSpace(a[len(a)-1]) == "" {
		a = a[:len(a)-1]
	}
	if len(b) == 0 && len(a) == 0 {
		return ""
	}
	var out []string
	switch {
	case len(b) > 0 && len(a) > 0:
		out = append(out, b...)
		out = append(out, "")
		out = append(out, a...)
	case len(b) > 0:
		out = b
	default:
		out = a
	}
	text := strings.Join(out, "\n")
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text + "\n"
}

func spliceCompactLines(lines []string, start, end int) []string {
	out := make([]string, 0, len(lines)-(end-start))
	out = append(out, lines[:start]...)
	after := lines[end:]
	// Avoid introducing consecutive blank lines across the splice boundary.
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" && len(after) > 0 && strings.TrimSpace(after[0]) == "" {
		after = after[1:]
	}
	out = append(out, after...)
	return out
}

func trimOuterBlankLines(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func isYAMLBlockHeaderOnly(line, key string) bool {
	rest := strings.TrimSpace(line)
	after, ok := strings.CutPrefix(rest, key+":")
	if !ok {
		return false
	}
	if idx := strings.IndexByte(after, '#'); idx >= 0 {
		after = after[:idx]
	}
	return strings.TrimSpace(after) == ""
}

func hasYAMLChildLines(lines []string, start, end, parentIndent int) bool {
	for i := start; i < end; i++ {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if countLeadingSpaces(lines[i]) > parentIndent {
			return true
		}
	}
	return false
}
