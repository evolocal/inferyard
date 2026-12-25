package clientconnect

import (
	"errors"
	"fmt"
	"strings"
)

func yamlBlockMarkers(providerID string) (string, string) {
	pid := strings.TrimSpace(providerID)
	if pid == "" || pid == "inferyard" {
		return "# inferyard:begin", "# inferyard:end"
	}
	return "# inferyard:" + pid + ":begin", "# inferyard:" + pid + ":end"
}

func makeYAMLManagedBlock(beginMarker, endMarker string, rawLines []string, indent int) []string {
	pad := strings.Repeat(" ", indent)
	res := make([]string, 0, len(rawLines)+2)
	res = append(res, pad+beginMarker)
	for _, ln := range rawLines {
		if strings.TrimSpace(ln) == "" {
			res = append(res, "")
		} else {
			res = append(res, pad+ln)
		}
	}
	res = append(res, pad+endMarker)
	return res
}

func findYAMLDelimitedRange(lines []string, beginMarker, endMarker string) (int, int) {
	beginIdx, endIdx := -1, -1
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if t == beginMarker && beginIdx < 0 {
			beginIdx = i
		} else if t == endMarker && beginIdx >= 0 {
			endIdx = i
			break
		}
	}
	return beginIdx, endIdx
}

func applyYAMLDelimitedBlock(existing []byte, providerID, renderedBlock string) ([]byte, error) {
	beginMarker, endMarker := yamlBlockMarkers(providerID)
	rawLines := splitNonEmptyTrimmedBlock(renderedBlock)
	if len(rawLines) == 0 {
		return nil, errors.New("clientconnect: yaml_delimited_block template rendered empty")
	}

	src := strings.ReplaceAll(string(existing), "\r\n", "\n")
	if strings.TrimSpace(src) == "" {
		out := makeYAMLManagedBlock(beginMarker, endMarker, rawLines, 0)
		return []byte(strings.Join(out, "\n") + "\n"), nil
	}

	lines := strings.Split(strings.TrimSuffix(src, "\n"), "\n")

	if beginIdx, endIdx := findYAMLDelimitedRange(lines, beginMarker, endMarker); beginIdx >= 0 && endIdx >= beginIdx {
		indent := countLeadingSpaces(lines[beginIdx])
		var out []string
		out = append(out, lines[:beginIdx]...)
		out = append(out, makeYAMLManagedBlock(beginMarker, endMarker, rawLines, indent)...)
		out = append(out, lines[endIdx+1:]...)
		return []byte(strings.Join(out, "\n") + "\n"), nil
	}

	last := lastNonBlankLine(lines)
	var out []string
	out = append(out, lines[:last+1]...)
	out = append(out, "")
	out = append(out, makeYAMLManagedBlock(beginMarker, endMarker, rawLines, 0)...)
	return []byte(strings.Join(out, "\n") + "\n"), nil
}

func applyYAMLProviderBlock(existing []byte, sectionPath []string, providerID, renderedBlock string) ([]byte, error) {
	if len(sectionPath) == 0 {
		sectionPath = []string{"llm-pi-ai", "providers"}
	}
	if len(sectionPath) != 2 {
		return nil, fmt.Errorf("clientconnect: yaml_provider_block requires 2-level section path, got %v", sectionPath)
	}
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		pid = "inferyard"
	}
	beginMarker, endMarker := yamlBlockMarkers(pid)
	rawLines := splitNonEmptyTrimmedBlock(renderedBlock)
	if len(rawLines) == 0 {
		return nil, errors.New("clientconnect: yaml_provider_block template rendered empty")
	}

	makeManaged := func(indent int) []string {
		return makeYAMLManagedBlock(beginMarker, endMarker, rawLines, indent)
	}

	src := strings.ReplaceAll(string(existing), "\r\n", "\n")
	if strings.TrimSpace(src) == "" {
		out := []string{sectionPath[0] + ":", "  " + sectionPath[1] + ":"}
		out = append(out, makeManaged(4)...)
		return []byte(strings.Join(out, "\n") + "\n"), nil
	}

	lines := strings.Split(strings.TrimSuffix(src, "\n"), "\n")

	// 1. Replace existing delimited block in place (guaranteed idempotent).
	if beginIdx, endIdx := findYAMLDelimitedRange(lines, beginMarker, endMarker); beginIdx >= 0 && endIdx >= beginIdx {
		indent := countLeadingSpaces(lines[beginIdx])
		var out []string
		out = append(out, lines[:beginIdx]...)
		out = append(out, makeManaged(indent)...)
		out = append(out, lines[endIdx+1:]...)
		return []byte(strings.Join(out, "\n") + "\n"), nil
	}

	// 2. Locate top-level parent key (e.g. llm-pi-ai:).
	p0Idx := findYAMLKeyLine(lines, 0, len(lines), 0, sectionPath[0])
	if p0Idx < 0 {
		last := lastNonBlankLine(lines)
		var out []string
		if last >= 0 {
			out = append(out, lines[:last+1]...)
			out = append(out, "")
		}
		out = append(out, sectionPath[0]+":", "  "+sectionPath[1]+":")
		out = append(out, makeManaged(4)...)
		return []byte(strings.Join(out, "\n") + "\n"), nil
	}

	if isYAMLInlineEmptyMap(lines[p0Idx], sectionPath[0]) {
		var out []string
		out = append(out, lines[:p0Idx]...)
		out = append(out, sectionPath[0]+":", "  "+sectionPath[1]+":")
		out = append(out, makeManaged(4)...)
		out = append(out, lines[p0Idx+1:]...)
		return []byte(strings.Join(out, "\n") + "\n"), nil
	}

	p0End := findYAMLBlockEnd(lines, p0Idx+1, 0)
	childIndent := detectYAMLChildIndent(lines, p0Idx+1, p0End, 2)
	p1Idx := findYAMLKeyLine(lines, p0Idx+1, p0End, childIndent, sectionPath[1])
	if p1Idx < 0 {
		insertAt := lastNonBlankInRange(lines, p0Idx, p0End) + 1
		var out []string
		out = append(out, lines[:insertAt]...)
		out = append(out, strings.Repeat(" ", childIndent)+sectionPath[1]+":")
		out = append(out, makeManaged(childIndent+2)...)
		out = append(out, lines[insertAt:]...)
		return []byte(strings.Join(out, "\n") + "\n"), nil
	}

	if isYAMLInlineEmptyMap(lines[p1Idx], sectionPath[1]) {
		var out []string
		out = append(out, lines[:p1Idx]...)
		out = append(out, strings.Repeat(" ", childIndent)+sectionPath[1]+":")
		out = append(out, makeManaged(childIndent+2)...)
		out = append(out, lines[p1Idx+1:]...)
		return []byte(strings.Join(out, "\n") + "\n"), nil
	}

	p1End := findYAMLBlockEnd(lines, p1Idx+1, childIndent)
	provIndent := detectYAMLChildIndent(lines, p1Idx+1, p1End, childIndent+2)
	existingProvIdx := findYAMLKeyLine(lines, p1Idx+1, p1End, provIndent, pid)
	if existingProvIdx >= 0 {
		provEnd := findYAMLBlockEnd(lines, existingProvIdx+1, provIndent)
		replaceEnd := lastNonBlankInRange(lines, existingProvIdx, provEnd) + 1
		var out []string
		out = append(out, lines[:existingProvIdx]...)
		out = append(out, makeManaged(provIndent)...)
		out = append(out, lines[replaceEnd:]...)
		return []byte(strings.Join(out, "\n") + "\n"), nil
	}

	insertAt := lastNonBlankInRange(lines, p1Idx, p1End) + 1
	var out []string
	out = append(out, lines[:insertAt]...)
	out = append(out, makeManaged(provIndent)...)
	out = append(out, lines[insertAt:]...)
	return []byte(strings.Join(out, "\n") + "\n"), nil
}

func countLeadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

func isYAMLBlankOrComment(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || strings.HasPrefix(t, "#")
}

func findYAMLKeyLine(lines []string, start, end, wantIndent int, key string) int {
	prefix := key + ":"
	for i := start; i < end; i++ {
		if isYAMLBlankOrComment(lines[i]) {
			continue
		}
		if countLeadingSpaces(lines[i]) != wantIndent {
			continue
		}
		rest := strings.TrimSpace(lines[i])
		if rest == prefix || strings.HasPrefix(rest, prefix+" ") || strings.HasPrefix(rest, prefix+"\t") {
			return i
		}
	}
	return -1
}

func isYAMLInlineEmptyMap(line, key string) bool {
	rest := strings.TrimSpace(line)
	after, ok := strings.CutPrefix(rest, key+":")
	if !ok {
		return false
	}
	after = strings.TrimSpace(after)
	if idx := strings.IndexByte(after, '#'); idx >= 0 {
		after = strings.TrimSpace(after[:idx])
	}
	return after == "{}"
}

func findYAMLBlockEnd(lines []string, start, parentIndent int) int {
	for i := start; i < len(lines); i++ {
		if isYAMLBlankOrComment(lines[i]) {
			continue
		}
		if countLeadingSpaces(lines[i]) <= parentIndent {
			return i
		}
	}
	return len(lines)
}

func detectYAMLChildIndent(lines []string, start, end, fallback int) int {
	for i := start; i < end; i++ {
		if isYAMLBlankOrComment(lines[i]) {
			continue
		}
		if ind := countLeadingSpaces(lines[i]); ind > 0 {
			return ind
		}
	}
	return fallback
}

func lastNonBlankLine(lines []string) int {
	return lastNonBlankInRange(lines, 0, len(lines))
}

func lastNonBlankInRange(lines []string, start, end int) int {
	for i := end - 1; i >= start; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return i
		}
	}
	return start
}
