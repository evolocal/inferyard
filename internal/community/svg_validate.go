package community

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	svgXMLDeclRe             = regexp.MustCompile(`^<\?xml\s+version\s*=\s*(?:"1\.[01]"|'1\.[01]')(?:\s+encoding\s*=\s*(?:"[A-Za-z][A-Za-z0-9._-]*"|'[A-Za-z][A-Za-z0-9._-]*'))?(?:\s+standalone\s*=\s*(?:"(?:yes|no)"|'(?:yes|no)'))?\s*\?>$`)
	svgEventAttrRe           = regexp.MustCompile(`(?i)^on[a-z]+$`)
	svgDangerousSchemeRe     = regexp.MustCompile(`(?i)(?:javascript|vbscript):`)
	svgDangerousURLSchemeRe  = regexp.MustCompile(`(?i)(?:javascript|vbscript|data):`)
	svgCSSDangerousURLRe     = regexp.MustCompile(`(?i)(?:url|image-set|src)\(['"]?(?:javascript|vbscript|data):`)
	svgCSSImportRe           = regexp.MustCompile(`(?i)@import(?:$|[^a-z0-9_-])`)
	svgCSSExpressionRe       = regexp.MustCompile(`(?i)expression\(`)
	svgXHTMLNSRe             = regexp.MustCompile(`(?i)/1999/xhtml\b`)
	svgNumericEntityRe       = regexp.MustCompile(`(?i)&#(?:x([0-9a-f]+)|(\d+));?`)
	svgCSSEscapeHexRe        = regexp.MustCompile(`(?i)\\([0-9a-f]{1,6})[\t\n\f\r ]?`)
	svgCSSLineContRe         = regexp.MustCompile(`\\(?:\r\n|[\n\r\f])`)
	svgCSSBackslashRe        = regexp.MustCompile(`\\([^\n\r\f])`)
	svgNamedEntityRe         = regexp.MustCompile(`(?i)&(colon|lpar|rpar|quot|apos|tab|newline);`)
	svgForbiddenTags         = map[string]bool{"script": true, "foreignobject": true, "iframe": true, "object": true, "embed": true, "applet": true, "base": true, "meta": true, "link": true, "set": true, "handler": true, "listener": true, "frame": true, "frameset": true, "portal": true}
	svgURLBearingAttrs       = map[string]bool{"href": true, "src": true, "action": true, "formaction": true, "from": true, "to": true, "by": true, "values": true, "data": true, "poster": true, "background": true, "codebase": true, "cite": true, "ping": true}
	svgForbiddenAnimateAttrs = map[string]bool{"href": true, "src": true, "srcdoc": true, "action": true, "formaction": true, "style": true, "data": true, "codebase": true, "background": true, "poster": true, "cite": true, "ping": true, "usemap": true, "longdesc": true, "attributename": true, "begin": true, "end": true, "from": true, "to": true, "by": true, "values": true}
)

func decodeBasicSVGEntities(input string) string {
	out := svgNumericEntityRe.ReplaceAllStringFunc(input, func(match string) string {
		sub := svgNumericEntityRe.FindStringSubmatch(match)
		var (
			code int64
			err  error
		)
		if sub[1] != "" {
			code, err = strconv.ParseInt(sub[1], 16, 32)
		} else {
			code, err = strconv.ParseInt(sub[2], 10, 32)
		}
		if err != nil || code < 0 || code > 0x10ffff {
			return match
		}
		return string(rune(code))
	})
	return svgNamedEntityRe.ReplaceAllStringFunc(out, func(match string) string {
		switch strings.ToLower(match) {
		case "&colon;":
			return ":"
		case "&lpar;":
			return "("
		case "&rpar;":
			return ")"
		case "&quot;":
			return `"`
		case "&apos;":
			return "'"
		default:
			return ""
		}
	})
}

func stripSVGCSSComments(input string) string {
	var out strings.Builder
	for i := 0; i < len(input); {
		start := strings.Index(input[i:], "/*")
		if start < 0 {
			out.WriteString(input[i:])
			break
		}
		start += i
		end := strings.Index(input[start+2:], "*/")
		if end < 0 {
			out.WriteString(input[i:])
			break
		}
		out.WriteString(input[i:start])
		i = start + 2 + end + 2
	}
	return out.String()
}

func decodeSVGCSSEscapes(input string) string {
	out := svgCSSEscapeHexRe.ReplaceAllStringFunc(input, func(match string) string {
		sub := svgCSSEscapeHexRe.FindStringSubmatch(match)
		code, err := strconv.ParseInt(sub[1], 16, 32)
		if err != nil || code <= 0 || code > 0x10ffff {
			return match
		}
		return string(rune(code))
	})
	out = svgCSSLineContRe.ReplaceAllString(out, "")
	return svgCSSBackslashRe.ReplaceAllString(out, "$1")
}

func compactSVGText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func normalizeSVGCSS(rawCSS string) (string, string) {
	decoded := decodeSVGCSSEscapes(stripSVGCSSComments(decodeBasicSVGEntities(rawCSS)))
	return decoded, compactSVGText(decoded)
}

func hasUnsafeSVGCSS(rawCSS string) bool {
	decoded, compact := normalizeSVGCSS(rawCSS)
	return svgDangerousSchemeRe.MatchString(compact) ||
		svgCSSDangerousURLRe.MatchString(compact) ||
		svgCSSImportRe.MatchString(decoded) ||
		svgCSSExpressionRe.MatchString(compact)
}

func hasUnsafeSVGCSSURL(rawVal string) bool {
	if !strings.ContainsAny(rawVal, `(\&`) {
		return false
	}
	_, compact := normalizeSVGCSS(rawVal)
	return svgCSSDangerousURLRe.MatchString(compact)
}

func svgLocalXMLName(name string) string {
	if idx := strings.LastIndexByte(name, ':'); idx >= 0 {
		return strings.ToLower(name[idx+1:])
	}
	return strings.ToLower(name)
}

func isSVGTagNameByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '-' || b == '.' || b == ':' || b == '_'
}

func isSVGTagStartByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func isSVGAsciiSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\f' || b == '\r'
}

func svgHasNonSpace(s string, start, end int) bool {
	k := start
	if k == 0 && strings.HasPrefix(s, "\ufeff") {
		k = len("\ufeff")
	}
	for ; k < end; k++ {
		if !isSVGAsciiSpace(s[k]) {
			return true
		}
	}
	return false
}

func parseCleanSVGCloseTag(svg string, lt int, expectedRawName string) (int, string, bool) {
	n := len(svg)
	if lt+2 >= n || svg[lt] != '<' || svg[lt+1] != '/' {
		return 0, "", false
	}
	pos := lt + 2
	if !isSVGTagStartByte(svg[pos]) {
		return 0, "", false
	}
	nameStart := pos
	pos++
	for pos < n && isSVGTagNameByte(svg[pos]) {
		pos++
	}
	rawName := svg[nameStart:pos]
	if expectedRawName != "" && !strings.EqualFold(rawName, expectedRawName) {
		return 0, "", false
	}
	for pos < n && isSVGAsciiSpace(svg[pos]) {
		pos++
	}
	if pos >= n || svg[pos] != '>' {
		return 0, "", false
	}
	return pos + 1, rawName, true
}

func hasUnsafeSVGAttrValue(attrLower, attrLocal, rawVal string) bool {
	compact := compactSVGText(decodeBasicSVGEntities(rawVal))
	if svgDangerousSchemeRe.MatchString(compact) {
		return true
	}
	if svgURLBearingAttrs[attrLocal] && svgDangerousURLSchemeRe.MatchString(compact) {
		return true
	}
	if (attrLower == "xmlns" || strings.HasPrefix(attrLower, "xmlns:")) && svgXHTMLNSRe.MatchString(compact) {
		return true
	}
	if attrLocal == "attributename" {
		target := svgLocalXMLName(compact)
		if strings.HasPrefix(target, "on") || svgForbiddenAnimateAttrs[target] {
			return true
		}
	}
	if attrLocal == "style" {
		return hasUnsafeSVGCSS(rawVal)
	}
	return hasUnsafeSVGCSSURL(rawVal)
}

func parseSVGStyleElementEnd(svg string, start int, rawTagName string) (int, bool) {
	pos := start
	var css strings.Builder
	for pos < len(svg) {
		relLT := strings.IndexByte(svg[pos:], '<')
		if relLT < 0 {
			return 0, false
		}
		lt := pos + relLT
		css.WriteString(svg[pos:lt])
		if strings.HasPrefix(svg[lt:], "<![CDATA[") {
			cdataStart := lt + 9
			relEnd := strings.Index(svg[cdataStart:], "]]>")
			if relEnd < 0 {
				return 0, false
			}
			cdataEnd := cdataStart + relEnd
			cdataBody := svg[cdataStart:cdataEnd]
			if strings.ContainsRune(cdataBody, '<') {
				return 0, false
			}
			css.WriteString(cdataBody)
			pos = cdataEnd + 3
			continue
		}
		end, _, ok := parseCleanSVGCloseTag(svg, lt, rawTagName)
		if !ok || hasUnsafeSVGCSS(css.String()) {
			return 0, false
		}
		return end, true
	}
	return 0, false
}

func isValidSubmissionSVGDocument(svg string) bool {
	n := len(svg)
	i := 0
	seenXMLDecl, seenRoot, rootClosed := false, false, false
	var svgStack []string

	for i < n {
		relLT := strings.IndexByte(svg[i:], '<')
		if relLT < 0 {
			if (!seenRoot || rootClosed) && svgHasNonSpace(svg, i, n) {
				return false
			}
			break
		}
		lt := i + relLT
		if (!seenRoot || rootClosed) && svgHasNonSpace(svg, i, lt) {
			return false
		}
		if lt+1 >= n {
			return false
		}

		if strings.HasPrefix(svg[lt:], "<!--") {
			if strings.HasPrefix(svg[lt:], "<!-->") || strings.HasPrefix(svg[lt:], "<!--->") {
				return false
			}
			relEnd := strings.Index(svg[lt+4:], "-->")
			if relEnd < 0 {
				return false
			}
			end := lt + 4 + relEnd
			if strings.Contains(svg[lt+4:end], "--!>") {
				return false
			}
			i = end + 3
			continue
		}

		if strings.HasPrefix(svg[lt:], "<![CDATA[") {
			if !seenRoot || rootClosed {
				return false
			}
			relEnd := strings.Index(svg[lt+9:], "]]>")
			if relEnd < 0 {
				return false
			}
			i = lt + 9 + relEnd + 3
			continue
		}

		next := svg[lt+1]
		if next == '!' {
			return false
		}

		if next == '?' {
			relEnd := strings.Index(svg[lt+2:], "?>")
			if relEnd < 0 || seenRoot || seenXMLDecl || svgHasNonSpace(svg, 0, lt) {
				return false
			}
			end := lt + 2 + relEnd
			if !svgXMLDeclRe.MatchString(svg[lt : end+2]) {
				return false
			}
			seenXMLDecl = true
			i = end + 2
			continue
		}

		if next == '/' {
			if !seenRoot || rootClosed {
				return false
			}
			end, rawName, ok := parseCleanSVGCloseTag(svg, lt, "")
			if !ok {
				return false
			}
			closeLocal := svgLocalXMLName(rawName)
			if svgForbiddenTags[closeLocal] {
				return false
			}
			if closeLocal == "svg" {
				if len(svgStack) == 0 || !strings.EqualFold(svgStack[len(svgStack)-1], rawName) {
					return false
				}
				svgStack = svgStack[:len(svgStack)-1]
				if len(svgStack) == 0 {
					rootClosed = true
				}
			}
			i = end
			continue
		}

		if !isSVGTagStartByte(next) {
			if !seenRoot || rootClosed {
				return false
			}
			i = lt + 1
			continue
		}

		if rootClosed {
			return false
		}

		pos := lt + 1
		for pos < n && isSVGTagNameByte(svg[pos]) {
			pos++
		}
		rawTagName := svg[lt+1 : pos]
		tagLocal := svgLocalXMLName(rawTagName)
		if !seenRoot {
			if tagLocal != "svg" {
				return false
			}
			seenRoot = true
		}
		if svgForbiddenTags[tagLocal] {
			return false
		}

		selfClosing, closedTag := false, false
		for pos < n {
			for pos < n && isSVGAsciiSpace(svg[pos]) {
				pos++
			}
			if pos >= n {
				break
			}
			ch := svg[pos]
			if ch == '>' {
				pos++
				closedTag = true
				break
			}
			if ch == '/' {
				if pos+1 < n && svg[pos+1] == '>' {
					selfClosing = true
					pos += 2
					closedTag = true
					break
				}
				return false
			}
			if !isSVGTagStartByte(ch) {
				return false
			}

			attrStart := pos
			pos++
			for pos < n && isSVGTagNameByte(svg[pos]) {
				pos++
			}
			attrName := svg[attrStart:pos]
			attrLower := strings.ToLower(attrName)
			attrLocal := svgLocalXMLName(attrName)
			if svgEventAttrRe.MatchString(attrName) || svgEventAttrRe.MatchString(attrLocal) || attrLocal == "srcdoc" {
				return false
			}

			for pos < n && isSVGAsciiSpace(svg[pos]) {
				pos++
			}
			if pos >= n {
				return false
			}
			if svg[pos] == '=' {
				pos++
				for pos < n && isSVGAsciiSpace(svg[pos]) {
					pos++
				}
				if pos >= n {
					return false
				}
				q := svg[pos]
				var valStart, valEnd int
				if q == '"' || q == '\'' {
					pos++
					valStart = pos
					relClose := strings.IndexByte(svg[pos:], q)
					if relClose < 0 {
						return false
					}
					valEnd = pos + relClose
					pos = valEnd + 1
				} else {
					valStart = pos
					for pos < n {
						c := svg[pos]
						if isSVGAsciiSpace(c) || c == '>' || c == '/' {
							break
						}
						if c == '<' || c == '"' || c == '\'' || c == '`' {
							return false
						}
						pos++
					}
					valEnd = pos
					if valEnd == valStart {
						return false
					}
				}
				rawVal := svg[valStart:valEnd]
				if strings.ContainsRune(rawVal, '<') || hasUnsafeSVGAttrValue(attrLower, attrLocal, rawVal) {
					return false
				}
			}
		}

		if !closedTag {
			return false
		}
		if tagLocal == "svg" {
			if selfClosing {
				if len(svgStack) == 0 {
					rootClosed = true
				}
			} else {
				svgStack = append(svgStack, rawTagName)
			}
		}
		if tagLocal == "style" && !selfClosing {
			end, ok := parseSVGStyleElementEnd(svg, pos, rawTagName)
			if !ok {
				return false
			}
			pos = end
		}
		i = pos
	}

	return seenRoot && rootClosed && len(svgStack) == 0
}

func isAcceptableSubmissionSVG(svg string) bool {
	return strings.TrimSpace(svg) != "" &&
		!strings.ContainsRune(svg, '\x00') &&
		len(svg) <= maxSubmissionSVGBytes &&
		isValidSubmissionSVGDocument(svg)
}
