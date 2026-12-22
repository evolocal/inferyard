package pages

import (
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func formatShellCommandMultiline(args []string, win, placeholders bool) string {
	mode := pick(win, 1, 0)
	escaped := make([]string, len(args))
	for i, a := range args {
		escaped[i] = formatCommandToken(a, mode, placeholders)
	}
	if len(escaped) <= 2 {
		return strings.Join(escaped, " ")
	}
	lines := make([]string, 0, len(escaped))
	head := escaped[0]
	i := 1
	baseBin := strings.ToLower(filepath.Base(strings.ReplaceAll(args[0], "\\", "/")))
	isPython := strings.HasPrefix(baseBin, "python")
	if isPython && i+1 < len(args) && args[i] == "-m" {
		head += " " + escaped[i] + " " + escaped[i+1]
		i += 2
	} else if i < len(args) && !strings.HasPrefix(args[i], "-") {
		head += " " + escaped[i]
		i++
	}
	lines = append(lines, head)
	for i < len(args) {
		tok := args[i]
		if strings.HasPrefix(tok, "-") && !strings.Contains(tok, "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			lines = append(lines, "  "+escaped[i]+" "+escaped[i+1])
			i += 2
			continue
		}
		lines = append(lines, "  "+escaped[i])
		i++
	}
	if len(lines) == 1 {
		return lines[0]
	}
	return strings.Join(lines, pick(win, " ^\n", " \\\n"))
}

func studioCodePalette(dark bool) [6]s.Color {
	// [0] keyword/flag, [1] string/path, [2] number/host, [3] command/type, [4] comment/muted, [5] json-key/placeholder
	if dark {
		return [6]s.Color{
			s.Hex("#c4b5fd"),
			s.Hex("#5eead4"),
			s.Hex("#fcd34d"),
			s.Hex("#93c5fd"),
			s.Hex("#6c7789"),
			s.Hex("#60a5fa"),
		}
	}
	return [6]s.Color{
		s.Hex("#4f46e5"),
		s.Hex("#0f766e"),
		s.Hex("#b45309"),
		s.Hex("#1d4ed8"),
		s.Hex("#64748b"),
		s.Hex("#2563eb"),
	}
}

func isShellCodeLang(lang string) bool {
	return slices.Contains([]string{"sh", "bash", "shell", "zsh", "cmd", "powershell", "ps1", "curl", "env", "cli"}, strings.ToLower(strings.TrimSpace(lang)))
}

func isXMLCodeLang(lang string) bool {
	return slices.Contains([]string{"xml", "svg", "html"}, strings.ToLower(strings.TrimSpace(lang)))
}

func detectCodeLanguage(code, lang string) string {
	norm := strings.ToLower(strings.TrimSpace(lang))
	if norm != "" && norm != "log" {
		return norm
	}
	trimmed := strings.TrimSpace(code)
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") && strings.Contains(trimmed, `"`)) {
		return "json"
	}
	if strings.HasPrefix(trimmed, "<svg") || strings.HasPrefix(trimmed, "<?xml") {
		return "xml"
	}
	return norm
}

func highlightStudioCode(code, lang string, dark bool, baseFg s.Color) []ui.Span {
	resolved := detectCodeLanguage(code, lang)
	switch {
	case isShellCodeLang(resolved):
		return highlightShellCode(code, dark, baseFg)
	case isXMLCodeLang(resolved):
		return highlightXMLCode(code, dark, baseFg)
	case resolved == "log":
		return highlightLogCode(code, dark, baseFg)
	default:
		return highlightGenericCode(code, resolved, dark, baseFg)
	}
}

func highlightShellCode(code string, dark bool, baseFg s.Color) []ui.Span {
	pal := studioCodePalette(dark)
	baseSt := s.TextColor(baseFg)
	var spans []ui.Span
	appendSpan := func(txt string, st s.Attr) {
		if txt != "" {
			spans = append(spans, ui.Span{Text: txt, Style: st})
		}
	}
	isNumericOrHost := func(tok string) bool {
		if tok == "" {
			return false
		}
		hasDigitChar := false
		for _, r := range tok {
			if r >= '0' && r <= '9' {
				hasDigitChar = true
			} else if r != '.' && r != ':' && r != '-' && r != '_' {
				return false
			}
		}
		return hasDigitChar
	}
	isPathToken := func(tok string) bool {
		return strings.HasPrefix(tok, "/") || strings.HasPrefix(tok, "./") || strings.HasPrefix(tok, "../") ||
			strings.HasPrefix(tok, "~/") || strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") ||
			(len(tok) > 2 && unicode.IsLetter(rune(tok[0])) && tok[1] == ':' && (tok[2] == '\\' || tok[2] == '/'))
	}
	emitExecutable := func(tok string) {
		sepIdx := max(strings.LastIndexByte(tok, '/'), strings.LastIndexByte(tok, '\\'))
		if sepIdx >= 0 && sepIdx+1 < len(tok) {
			appendSpan(tok[:sepIdx+1], s.TextColor(pal[4]))
			appendSpan(tok[sepIdx+1:], s.Of(s.TextColor(pal[3]), s.FontWeight(600)))
			return
		}
		appendSpan(tok, s.Of(s.TextColor(pal[3]), s.FontWeight(600)))
	}

	lines := strings.Split(code, "\n")
	continued, inSingleQuote := false, false
	for li, line := range lines {
		if li > 0 {
			appendSpan("\n", baseSt)
		}
		if inSingleQuote {
			if end := strings.IndexByte(line, '\''); end >= 0 {
				if end > 0 {
					spans = append(spans, highlightGenericCode(line[:end], "json", dark, baseFg)...)
				}
				appendSpan("'", s.TextColor(pal[1]))
				inSingleQuote = false
				if end+1 < len(line) {
					appendSpan(line[end+1:], baseSt)
				}
			} else {
				spans = append(spans, highlightGenericCode(line, "json", dark, baseFg)...)
			}
			continued = false
			continue
		}
		i, firstTokOnCmd, nextContinued := 0, !continued, false
		for i < len(line) {
			if line[i] == ' ' || line[i] == '\t' {
				j := i + 1
				for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
					j++
				}
				appendSpan(line[i:j], baseSt)
				i = j
				continue
			}
			if line[i] == '#' {
				appendSpan(line[i:], s.Of(s.TextColor(pal[4]), s.Italic(true)))
				break
			}
			if line[i] == '"' || line[i] == '\'' {
				q, j, closed := line[i], i+1, false
				for j < len(line) {
					if line[j] == '\\' && q == '"' && j+1 < len(line) {
						j += 2
						continue
					}
					if line[j] == q {
						j++
						closed = true
						break
					}
					j++
				}
				if !closed && q == '\'' {
					appendSpan("'", s.TextColor(pal[1]))
					if i+1 < len(line) {
						spans = append(spans, highlightGenericCode(line[i+1:], "json", dark, baseFg)...)
					}
					inSingleQuote, firstTokOnCmd = true, false
					break
				}
				appendSpan(line[i:j], s.TextColor(pal[1]))
				firstTokOnCmd = false
				i = j
				continue
			}
			j := i
			for j < len(line) && line[j] != ' ' && line[j] != '\t' {
				if line[j] == '"' || line[j] == '\'' {
					break
				}
				j++
			}
			if j == i {
				appendSpan(line[i:i+1], baseSt)
				i++
				continue
			}
			tok, restTrim := line[i:j], strings.TrimSpace(line[j:])
			switch {
			case (tok == `\` || tok == "^") && restTrim == "":
				appendSpan(tok, s.TextColor(pal[4]))
				nextContinued = true
			case tok == "|" || tok == "&&" || tok == "||" || tok == ";":
				appendSpan(tok, s.TextColor(pal[4]))
				firstTokOnCmd = true
			case firstTokOnCmd && (tok == "export" || tok == "set" || tok == "sudo"):
				appendSpan(tok, s.Of(s.TextColor(pal[0]), s.FontWeight(500)))
				firstTokOnCmd = false
			case firstTokOnCmd:
				if eq := strings.IndexByte(tok, '='); eq > 0 && !strings.HasPrefix(tok, "-") && !isPathToken(tok) {
					appendSpan(tok[:eq], s.Of(s.TextColor(pal[3]), s.FontWeight(500)))
					appendSpan("=", s.TextColor(pal[4]))
					appendSpan(tok[eq+1:], s.TextColor(pal[1]))
				} else {
					emitExecutable(tok)
				}
				firstTokOnCmd = false
			case strings.HasPrefix(tok, "<") && strings.HasSuffix(tok, ">") && len(tok) > 2:
				appendSpan(tok, s.Of(s.TextColor(pal[5]), s.Italic(true)))
			case strings.HasPrefix(tok, "-") && len(tok) > 1:
				if eq := strings.IndexByte(tok, '='); eq > 1 {
					appendSpan(tok[:eq], s.Of(s.TextColor(pal[0]), s.FontWeight(500)))
					appendSpan("=", s.TextColor(pal[4]))
					val := tok[eq+1:]
					appendSpan(val, s.TextColor(pick(isNumericOrHost(val), pal[2], pick(isPathToken(val), pal[1], baseFg))))
				} else {
					appendSpan(tok, s.Of(s.TextColor(pal[0]), s.FontWeight(500)))
				}
			case strings.Contains(tok, "=") && !isPathToken(tok) && !strings.HasPrefix(tok, "="):
				eq := strings.IndexByte(tok, '=')
				appendSpan(tok[:eq], s.Of(s.TextColor(pal[3]), s.FontWeight(500)))
				appendSpan("=", s.TextColor(pal[4]))
				appendSpan(tok[eq+1:], s.TextColor(pal[1]))
			case isNumericOrHost(tok):
				appendSpan(tok, s.TextColor(pal[2]))
			case isPathToken(tok):
				appendSpan(tok, s.TextColor(pal[1]))
			default:
				appendSpan(tok, baseSt)
			}
			i = j
		}
		continued = nextContinued
	}
	if len(spans) == 0 {
		return []ui.Span{{Text: code, Style: baseSt}}
	}
	return spans
}

func highlightXMLCode(code string, dark bool, baseFg s.Color) []ui.Span {
	pal := studioCodePalette(dark)
	baseSt, spans, i := s.TextColor(baseFg), []ui.Span(nil), 0
	appendSpan := func(txt string, st s.Attr) {
		if txt != "" {
			spans = append(spans, ui.Span{Text: txt, Style: st})
		}
	}
	isNameByte := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == ':'
	}
	for i < len(code) {
		lt := strings.IndexByte(code[i:], '<')
		if lt < 0 {
			appendSpan(code[i:], baseSt)
			break
		}
		if lt > 0 {
			appendSpan(code[i:i+lt], baseSt)
			i += lt
		}
		if strings.HasPrefix(code[i:], "<!--") {
			end := strings.Index(code[i+4:], "-->")
			stop := pick(end < 0, len(code), i+4+end+3)
			appendSpan(code[i:stop], s.Of(s.TextColor(pal[4]), s.Italic(true)))
			i = stop
			continue
		}
		// Opening '<' or '</' or '<?'
		pEnd := i + 1
		if pEnd < len(code) && (code[pEnd] == '/' || code[pEnd] == '?' || code[pEnd] == '!') {
			pEnd++
		}
		appendSpan(code[i:pEnd], s.TextColor(pal[4]))
		i = pEnd
		// Tag name
		nEnd := i
		for nEnd < len(code) && isNameByte(code[nEnd]) {
			nEnd++
		}
		appendSpan(code[i:nEnd], s.Of(s.TextColor(pal[3]), s.FontWeight(500)))
		i = nEnd
		// Inside tag attributes until '>'
		for i < len(code) {
			if code[i] == '>' {
				appendSpan(">", s.TextColor(pal[4]))
				i++
				break
			}
			if (code[i] == '/' || code[i] == '?') && i+1 < len(code) && code[i+1] == '>' {
				appendSpan(code[i:i+2], s.TextColor(pal[4]))
				i += 2
				break
			}
			if code[i] == '"' || code[i] == '\'' {
				q, j := code[i], i+1
				for j < len(code) && code[j] != q {
					j++
				}
				if j < len(code) {
					j++
				}
				appendSpan(code[i:j], s.TextColor(pal[1]))
				i = j
				continue
			}
			if code[i] == '=' {
				appendSpan("=", s.TextColor(pal[4]))
				i++
				continue
			}
			if isNameByte(code[i]) {
				j := i + 1
				for j < len(code) && isNameByte(code[j]) {
					j++
				}
				appendSpan(code[i:j], s.TextColor(pal[0]))
				i = j
				continue
			}
			j := i + 1
			for j < len(code) && code[j] != '>' && code[j] != '/' && code[j] != '?' && code[j] != '=' && code[j] != '"' && code[j] != '\'' && !isNameByte(code[j]) {
				j++
			}
			appendSpan(code[i:j], baseSt)
			i = j
		}
	}
	return pick(len(spans) > 0, spans, []ui.Span{{Text: code, Style: baseSt}})
}

func highlightLogCode(code string, dark bool, baseFg s.Color) []ui.Span {
	pal := studioCodePalette(dark)
	errCol := pick(dark, s.Hex("#f87171"), s.Hex("#b91c1c"))
	warnCol := pick(dark, s.Hex("#fbbf24"), s.Hex("#b45309"))
	okCol := pick(dark, s.Hex("#4ade80"), s.Hex("#15803d"))
	baseSt := s.TextColor(baseFg)
	var spans []ui.Span
	appendSpan := func(txt string, st s.Attr) {
		if txt != "" {
			spans = append(spans, ui.Span{Text: txt, Style: st})
		}
	}
	lines := strings.Split(code, "\n")
	isTimeLike := func(tok string) bool {
		return len(tok) >= 8 && tok[0] >= '0' && tok[0] <= '9' && (strings.Contains(tok, ":") || strings.Contains(tok, "-"))
	}
	for li, line := range lines {
		if li > 0 {
			appendSpan("\n", baseSt)
		}
		i, tokIdx, prevWasTS := 0, 0, false
		for i < len(line) {
			if line[i] == ' ' || line[i] == '\t' {
				j := i + 1
				for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
					j++
				}
				appendSpan(line[i:j], baseSt)
				i = j
				continue
			}
			j := i + 1
			for j < len(line) && line[j] != ' ' && line[j] != '\t' {
				j++
			}
			tok := line[i:j]
			rawTrim := strings.Trim(tok, "[]:(),")
			isUpperLevel := rawTrim != "" && rawTrim == strings.ToUpper(rawTrim)
			switch {
			case isUpperLevel && (rawTrim == "ERROR" || rawTrim == "ERR" || rawTrim == "FATAL" || rawTrim == "PANIC"):
				appendSpan(tok, s.Of(s.TextColor(errCol), s.FontWeight(600)))
				prevWasTS = false
			case isUpperLevel && (rawTrim == "WARN" || rawTrim == "WARNING"):
				appendSpan(tok, s.Of(s.TextColor(warnCol), s.FontWeight(600)))
				prevWasTS = false
			case isUpperLevel && (rawTrim == "INFO" || rawTrim == "DEBUG" || rawTrim == "READY"):
				appendSpan(tok, s.Of(s.TextColor(okCol), s.FontWeight(500)))
				prevWasTS = false
			case (tokIdx == 0 || prevWasTS) && isTimeLike(tok):
				appendSpan(tok, s.TextColor(pal[4]))
				prevWasTS = true
			case strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") || strings.HasPrefix(tok, "/"):
				appendSpan(tok, s.TextColor(pal[1]))
				prevWasTS = false
			default:
				appendSpan(tok, baseSt)
				prevWasTS = false
			}
			tokIdx++
			i = j
		}
	}
	return pick(len(spans) > 0, spans, []ui.Span{{Text: code, Style: baseSt}})
}

func highlightGenericCode(code, lang string, dark bool, baseFg s.Color) []ui.Span {
	pal := studioCodePalette(dark)
	l, spans, i, baseSt := strings.ToLower(strings.TrimSpace(lang)), []ui.Span(nil), 0, s.TextColor(baseFg)
	isJSON, isHash := l == "json", slices.Contains([]string{"python", "py", "yaml", "yml", "toml"}, l)
	isSt := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' }
	isId := func(b byte) bool { return isSt(b) || (b >= '0' && b <= '9') }
	var plain strings.Builder
	doFl := func() { spans = append(spans, ui.Span{Text: plain.String(), Style: baseSt}); plain.Reset() }
	flush := func() { emitIf(plain.Len() > 0, doFl) }
	emit := func(st s.Attr, j int) { flush(); spans, i = append(spans, ui.Span{Text: code[i:j], Style: st}), j }
	for i < len(code) {
		b, j := code[i], i+1
		switch {
		case (!isJSON && j < len(code) && b == '/' && code[j] == '/') || (isHash && b == '#'):
			end := strings.IndexByte(code[i:], '\n')
			emit(s.Of(s.TextColor(pal[4]), s.Italic(true)), i+pick(end < 0, len(code)-i, end))
		case b == '"' || b == '\'' || b == '`':
			for j < len(code) && (code[j] != '\n' || b == '`') {
				if code[j] == '\\' && b != '`' && j+1 < len(code) {
					j += 2
				} else if j++; code[j-1] == b {
					break
				}
			}
			emit(s.TextColor(pick(isJSON && b == '"' && strings.HasPrefix(strings.TrimLeft(code[j:], " \t"), ":"), pal[5], pal[1])), j)
		case b >= '0' && b <= '9' && (i == 0 || !isId(code[i-1])):
			for ; j < len(code) && ((code[j] >= '0' && code[j] <= '9') || code[j] == '.' || code[j] == '_'); j++ {
			}
			emit(s.TextColor(pal[2]), j)
		case isSt(b):
			for ; j < len(code) && isId(code[j]); j++ {
			}
			w := code[i:j]
			kw, ty := strings.Contains(chatKWSet, " "+w+" "), strings.Contains(chatTypeSet, " "+w+" ") || (len(w) > 1 && unicode.IsUpper(rune(w[0])) && !isJSON)
			st := pick(kw, s.Of(s.TextColor(pal[0]), s.FontWeight(500)), s.TextColor(pal[3]))
			swpElse(kw || ty, func() { emit(st, j) }, func() { plain.WriteString(w); i = j })
		default:
			_, i = plain.WriteByte(b), i+1
		}
	}
	flush()
	return pick(len(spans) > 0, spans, []ui.Span{{Text: code, Style: baseSt}})
}
