package scoring

import (
	"regexp"
	"strings"
)

const MaxSVGBytes = 512 * 1024

var (
	svgThinkTokenRe    = regexp.MustCompile(`(?i)<!--|<think(?:\s[^>]*)?>|</think\s*>`)
	svgFenceRe         = regexp.MustCompile("(?ims)^[ \\t]*```svg[ \\t]*\\r?\\n(.*?)^[ \\t]*```[ \\t]*\\r?$")
	svgCommentDashRe   = regexp.MustCompile(`-{2,}`)
	svgDocStartRe      = regexp.MustCompile(`(?m)^[ \t]*<[?!A-Za-z]`)
	svgOpenRe          = regexp.MustCompile(`<svg[\s>/]`)
	svgCloseRe         = regexp.MustCompile(`</svg\s*>`)
	svgForbiddenDeclRe = regexp.MustCompile(`(?i)<!\s*(?:DOCTYPE|ENTITY)\b`)
	svgLeadingPrologRe = regexp.MustCompile(`(?s)^(?:\s+|<\?.*?\?>|<!--.*?-->)+`)
	svgXMLDeclRe       = regexp.MustCompile(`(?s)<\?xml\b.*?\?>`)
	svgPrefixDeclRe    = regexp.MustCompile(`(?i)^(?:<\?xml\b|<!\s*(?:DOCTYPE|ENTITY)\b)`)
	svgOpenTagRe       = regexp.MustCompile(`^<([A-Za-z][A-Za-z0-9:_-]*)[\s>/]`)
	svgCloseTagRe      = regexp.MustCompile(`^</([A-Za-z][A-Za-z0-9:_-]*)\s*>`)
)

// SVGInspection mirrors inferyard.reporting.svg_extract.inspect_svg_content.
type SVGInspection struct {
	Status string
	SVG    *string
	Bytes  int
}

func matchDelimited(text string, pos int) (string, int, bool) {
	if strings.HasPrefix(text[pos:], "<!--") {
		if idx := strings.Index(text[pos+4:], "-->"); idx >= 0 {
			return "<!--", pos + 4 + idx + 3, true
		}
		return "<!--", -1, true
	}
	if strings.HasPrefix(text[pos:], "<![CDATA[") {
		if idx := strings.Index(text[pos+9:], "]]>"); idx >= 0 {
			return "<![CDATA[", pos + 9 + idx + 3, true
		}
		return "<![CDATA[", -1, true
	}
	return "", 0, false
}

func findNextThinkOrCDATA(content string, pos int) (int, int, string, bool) {
	rest := content[pos:]
	loc := svgThinkTokenRe.FindStringIndex(rest)
	cdata := strings.Index(rest, "<![CDATA[")
	if cdata >= 0 && (loc == nil || cdata < loc[0]) {
		return pos + cdata, pos + cdata + 9, "<![CDATA[", true
	}
	if loc == nil {
		return 0, 0, "", false
	}
	return pos + loc[0], pos + loc[1], rest[loc[0]:loc[1]], true
}

func stripReasoning(content string) string {
	var out strings.Builder
	pos, depth, length := 0, 0, len(content)
	for pos < length {
		start, end, tok, ok := findNextThinkOrCDATA(content, pos)
		if !ok {
			if depth == 0 {
				out.WriteString(content[pos:])
			}
			break
		}
		if depth == 0 && start > pos {
			out.WriteString(content[pos:start])
		}
		if tok == "<!--" || tok == "<![CDATA[" {
			closer := "-->"
			if tok == "<![CDATA[" {
				closer = "]]>"
			}
			tail := length
			if idx := strings.Index(content[end:], closer); idx >= 0 {
				tail = end + idx + 3
			}
			if depth == 0 {
				out.WriteString(content[start:tail])
			}
			pos = tail
		} else if len(tok) >= 2 && strings.ToLower(tok[:2]) == "</" {
			if depth > 0 {
				depth--
			} else {
				out.WriteString(tok)
			}
			pos = end
		} else {
			if !strings.HasSuffix(strings.TrimRight(tok, " \t\r\n"), "/>") {
				depth++
			}
			pos = end
		}
	}
	return out.String()
}

func findTagEnd(text string, pos int) int {
	var quote byte
	for i := pos; i < len(text); i++ {
		ch := text[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
		} else if ch == '\'' || ch == '"' {
			quote = ch
		} else if ch == '>' {
			return i
		}
	}
	return -1
}

func extractBalancedSVG(text string, start int) (string, bool) {
	pos, depth, length := start, 0, len(text)
	for pos < length {
		if _, nextPos, ok := matchDelimited(text, pos); ok {
			if nextPos < 0 {
				return "", false
			}
			pos = nextPos
			continue
		}
		if strings.HasPrefix(text[pos:], "<?") {
			idx := strings.Index(text[pos+2:], "?>")
			if idx < 0 {
				return "", false
			}
			pos += 2 + idx + 2
			continue
		}
		if loc := svgOpenRe.FindStringIndex(text[pos:]); loc != nil && loc[0] == 0 {
			end := findTagEnd(text, pos+4)
			if end < 0 {
				return "", false
			}
			if strings.HasSuffix(strings.TrimRight(text[pos:end], " \t\r\n"), "/") {
				if depth == 0 {
					return text[start : end+1], true
				}
			} else {
				depth++
			}
			pos = end + 1
			continue
		}
		if loc := svgCloseRe.FindStringIndex(text[pos:]); loc != nil && loc[0] == 0 {
			depth--
			pos += loc[1]
			if depth == 0 {
				return text[start:pos], true
			}
			continue
		}
		if text[pos] == '<' && pos+1 < length &&
			text[pos+1] != '!' && text[pos+1] != '?' &&
			text[pos+1] != ' ' && text[pos+1] != '\t' && text[pos+1] != '\n' && text[pos+1] != '\r' {
			end := findTagEnd(text, pos+1)
			if end < 0 {
				return "", false
			}
			pos = end + 1
			continue
		}
		if nextLT := strings.IndexByte(text[pos+1:], '<'); nextLT >= 0 {
			pos += 1 + nextLT
		} else {
			return "", false
		}
	}
	return "", false
}

func rewindDocStart(cleaned string, start int) int {
	prefix, tail := cleaned[:start], cleaned[start:]
	earliest := start
	chainStart := -1
	type openEntry struct {
		name string
		pos  int
	}
	var stack []openEntry
	for pos := 0; pos < len(prefix); {
		ch := prefix[pos]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '\f' || ch == '\v' {
			pos++
			continue
		}
		if strings.HasPrefix(prefix[pos:], "<!--") {
			if chainStart < 0 {
				chainStart = pos
			}
			idx := strings.Index(prefix[pos+4:], "-->")
			if idx < 0 {
				if pos < earliest {
					earliest = pos
				}
				break
			}
			pos += 4 + idx + 3
			continue
		}
		if strings.HasPrefix(prefix[pos:], "<?") {
			if idx := strings.Index(prefix[pos+2:], "?>"); idx >= 0 {
				if chainStart < 0 {
					chainStart = pos
				}
				if svgPrefixDeclRe.MatchString(prefix[pos:]) && pos < earliest {
					earliest = pos
				}
				pos += 2 + idx + 2
				continue
			}
		}
		if svgPrefixDeclRe.MatchString(prefix[pos:]) {
			if end := findTagEnd(prefix, pos+2); end >= 0 {
				if chainStart < 0 {
					chainStart = pos
				}
				if pos < earliest {
					earliest = pos
				}
				pos = end + 1
				continue
			}
		}
		if m := svgCloseTagRe.FindStringSubmatchIndex(prefix[pos:]); m != nil {
			if chainStart < 0 {
				chainStart = pos
			}
			name := prefix[pos+m[2] : pos+m[3]]
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].name == name {
					stack = stack[:i]
					break
				}
			}
			pos += m[1]
			continue
		}
		if m := svgOpenTagRe.FindStringSubmatchIndex(prefix[pos:]); m != nil {
			end := findTagEnd(prefix, pos+m[1]-1)
			if end >= 0 {
				if chainStart < 0 {
					chainStart = pos
				}
				if !strings.HasSuffix(strings.TrimRight(prefix[pos:end], " \t\r\n"), "/") {
					stack = append(stack, openEntry{name: prefix[pos+m[2] : pos+m[3]], pos: pos})
				}
				pos = end + 1
				continue
			}
		}
		chainStart = -1
		if nextLT := strings.IndexByte(prefix[pos+1:], '<'); nextLT >= 0 {
			pos += 1 + nextLT
		} else {
			break
		}
	}
	for _, entry := range stack {
		if (chainStart >= 0 && entry.pos >= chainStart) || (entry.name != "svg" && hasClosingTag(tail, entry.name)) {
			if entry.pos < earliest {
				earliest = entry.pos
			}
		}
	}
	return earliest
}

func hasClosingTag(text, name string) bool {
	if name == "" {
		return false
	}
	searchFrom := 0
	for searchFrom < len(text) {
		idx := strings.Index(text[searchFrom:], "</")
		if idx < 0 {
			return false
		}
		pos := searchFrom + idx + 2
		if strings.HasPrefix(text[pos:], name) {
			j := pos + len(name)
			for j < len(text) {
				switch text[j] {
				case ' ', '\t', '\n', '\f', '\r':
					j++
					continue
				}
				break
			}
			if j < len(text) && text[j] == '>' {
				return true
			}
		}
		searchFrom = pos
	}
	return false
}

// ExtractSVG deterministically extracts candidate SVG content matching svg_extract.extract_svg.
func ExtractSVG(content string) (string, bool) {
	if content == "" {
		return "", false
	}
	cleaned := stripReasoning(content)
	if m := svgFenceRe.FindStringSubmatch(cleaned); m != nil {
		trimmed := strings.TrimSpace(m[1])
		if trimmed == "" {
			return "", false
		}
		return trimmed, true
	}
	docLoc := svgDocStartRe.FindStringIndex(cleaned)
	if docLoc == nil {
		return "", false
	}
	doc := strings.TrimSpace(cleaned[rewindDocStart(cleaned, docLoc[0]):])
	if !svgOpenRe.MatchString(doc) {
		return "", false
	}
	firstTag := 0
	if loc := svgLeadingPrologRe.FindStringIndex(doc); loc != nil {
		firstTag = loc[1]
	}
	if svgForbiddenDeclRe.MatchString(doc[:firstTag]) || !svgOpenRe.MatchString(doc[firstTag:]) || svgOpenRe.FindStringIndex(doc[firstTag:])[0] != 0 {
		return doc, true
	}
	balanced, ok := extractBalancedSVG(doc, firstTag)
	if !ok {
		return doc, true
	}
	if svgXMLDeclRe.MatchString(doc[:firstTag]) {
		return doc[:firstTag] + balanced, true
	}
	return balanced, true
}

func sanitizeXMLComments(svg string) string {
	if !strings.Contains(svg, "<!--") {
		return svg
	}
	var out strings.Builder
	changed := false
	for pos := 0; pos < len(svg); {
		if strings.HasPrefix(svg[pos:], "<![CDATA[") || strings.HasPrefix(svg[pos:], "<?") {
			closer, offset := "?>", 2
			if strings.HasPrefix(svg[pos:], "<![CDATA[") {
				closer, offset = "]]>", 9
			}
			idx := strings.Index(svg[pos+offset:], closer)
			if idx < 0 {
				out.WriteString(svg[pos:])
				break
			}
			end := pos + offset + idx + len(closer)
			out.WriteString(svg[pos:end])
			pos = end
		} else if strings.HasPrefix(svg[pos:], "<!--") {
			idx := strings.Index(svg[pos+4:], "-->")
			if idx < 0 {
				out.WriteString(svg[pos:])
				break
			}
			body := svg[pos+4 : pos+4+idx]
			san := svgCommentDashRe.ReplaceAllString(body, "-")
			if strings.HasSuffix(san, "-") {
				san += " "
			}
			if san != body {
				changed = true
			}
			out.WriteString("<!--")
			out.WriteString(san)
			out.WriteString("-->")
			pos += 4 + idx + 3
		} else if svg[pos] == '<' && pos+1 < len(svg) && svg[pos+1] != '!' && svg[pos+1] != '?' {
			end := findTagEnd(svg, pos+1)
			if end < 0 {
				out.WriteString(svg[pos:])
				break
			}
			out.WriteString(svg[pos : end+1])
			pos = end + 1
		} else if nextLT := strings.IndexByte(svg[pos+1:], '<'); nextLT >= 0 {
			out.WriteString(svg[pos : pos+1+nextLT])
			pos += 1 + nextLT
		} else {
			out.WriteString(svg[pos:])
			break
		}
	}
	if !changed {
		return svg
	}
	return out.String()
}

// InspectSVGContent validates extracted SVG without DTD/ENTITY support.
func InspectSVGContent(content string) SVGInspection {
	cand, ok := ExtractSVG(content)
	if !ok {
		return SVGInspection{Status: "not_found"}
	}
	if len(cand) > MaxSVGBytes {
		return SVGInspection{Status: "too_large", Bytes: len(cand)}
	}
	if svgForbiddenDeclRe.MatchString(cand) {
		return SVGInspection{Status: "malformed", Bytes: len(cand)}
	}
	norm := sanitizeXMLComments(cand)
	if len(norm) > MaxSVGBytes {
		return SVGInspection{Status: "too_large", Bytes: len(norm)}
	}
	if svgForbiddenDeclRe.MatchString(norm) || !validSVGXML(norm) {
		return SVGInspection{Status: "malformed", Bytes: len(norm)}
	}
	return SVGInspection{Status: "ok", SVG: &norm, Bytes: len(norm)}
}
