package pages

import (
	"slices"
	"strings"
	"unicode"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	studioCodeKWSet = " func type struct interface return if else elif for while range defer go select case switch package import var const map chan default break continue fallthrough def class async await from as with try except finally raise yield lambda pass in not and or is del assert global nonlocal let export function new this super extends implements throw catch typeof keyof readonly enum namespace static public private protected abstract declare module require fn pub impl match mut ref use mod trait where crate self Self loop unsafe extern true false nil null None True False undefined SELECT FROM WHERE JOIN LEFT RIGHT INNER OUTER ON GROUP ORDER BY INSERT INTO VALUES UPDATE SET DELETE CREATE TABLE LIMIT AS AND OR NOT "
	studioCodeTySet = " string int int64 int32 int16 int8 uint uint64 uint32 float64 float32 bool byte rune error any context Context number boolean void Promise String Array Object Map Set Result Option Vec dict list set tuple str float print len append make copy close delete panic recover "
)

func appendCodeSpan(spans *[]ui.Span, txt string, st s.Attr) {
	if txt != "" {
		*spans = append(*spans, ui.Span{Text: txt, Style: st})
	}
}

func scanCodeSpaces(line string, i int) int {
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i
}

func studioCodePalette(dark bool) [6]s.Color {
	// WCAG AA (>= 4.5:1 across all 5 Studio palettes in both light & dark modes):
	// [0] keyword/flag/attr, [1] string/path, [2] number/host, [3] command/call/type, [4] comment/muted, [5] param/json-key/var
	if dark {
		return [6]s.Color{
			s.Hex("#c4b5fd"),
			s.Hex("#5eead4"),
			s.Hex("#fcd34d"),
			s.Hex("#93c5fd"),
			s.Hex("#8592a6"),
			s.Hex("#7dd3fc"),
		}
	}
	return [6]s.Color{
		s.Hex("#5b21b6"),
		s.Hex("#0f766e"),
		s.Hex("#a14a08"),
		s.Hex("#1d4ed8"),
		s.Hex("#526072"),
		s.Hex("#1e56c5"),
	}
}

func studioLogSeverityColors(dark bool) (errCol, warnCol, infoCol s.Color) {
	if dark {
		return s.Hex("#f87171"), s.Hex("#fbbf24"), s.Hex("#4ade80")
	}
	return s.Hex("#b91c1c"), s.Hex("#a14a08"), s.Hex("#15803d")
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

func isNumericOrHostToken(tok string) bool {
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

func isPathOrURLToken(tok string) bool {
	return strings.HasPrefix(tok, "/") || strings.HasPrefix(tok, "./") || strings.HasPrefix(tok, "../") ||
		strings.HasPrefix(tok, "~/") || strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") ||
		(len(tok) > 2 && unicode.IsLetter(rune(tok[0])) && tok[1] == ':' && (tok[2] == '\\' || tok[2] == '/'))
}

func highlightShellCode(code string, dark bool, baseFg s.Color) []ui.Span {
	pal, baseSt := studioCodePalette(dark), s.TextColor(baseFg)
	var spans []ui.Span
	add := func(txt string, st s.Attr) { appendCodeSpan(&spans, txt, st) }
	emitExecutable := func(tok string) {
		sepIdx := max(strings.LastIndexByte(tok, '/'), strings.LastIndexByte(tok, '\\'))
		if sepIdx >= 0 && sepIdx+1 < len(tok) {
			add(tok[:sepIdx+1], s.TextColor(pal[4]))
			add(tok[sepIdx+1:], s.Of(s.TextColor(pal[3]), s.FontWeight(600)))
			return
		}
		add(tok, s.Of(s.TextColor(pal[3]), s.FontWeight(600)))
	}

	lines := strings.Split(code, "\n")
	continued, inSingleQuote := false, false
	for li, line := range lines {
		if li > 0 {
			add("\n", baseSt)
		}
		if inSingleQuote {
			if end := strings.IndexByte(line, '\''); end >= 0 {
				if end > 0 {
					spans = append(spans, highlightGenericCode(line[:end], "json", dark, baseFg)...)
				}
				add("'", s.TextColor(pal[1]))
				inSingleQuote = false
				if end+1 < len(line) {
					add(line[end+1:], baseSt)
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
				j := scanCodeSpaces(line, i+1)
				add(line[i:j], baseSt)
				i = j
				continue
			}
			if line[i] == '#' {
				add(line[i:], s.Of(s.TextColor(pal[4]), s.Italic(true)))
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
					add("'", s.TextColor(pal[1]))
					if i+1 < len(line) {
						spans = append(spans, highlightGenericCode(line[i+1:], "json", dark, baseFg)...)
					}
					inSingleQuote, firstTokOnCmd = true, false
					break
				}
				add(line[i:j], s.TextColor(pal[1]))
				firstTokOnCmd = false
				i = j
				continue
			}
			j := i
			for j < len(line) && line[j] != ' ' && line[j] != '\t' && line[j] != '"' && line[j] != '\'' {
				j++
			}
			if j == i {
				add(line[i:i+1], baseSt)
				i++
				continue
			}
			tok, restTrim := line[i:j], strings.TrimSpace(line[j:])
			switch {
			case (tok == `\` || tok == "^") && restTrim == "":
				add(tok, s.TextColor(pal[4]))
				nextContinued = true
			case tok == "|" || tok == "&&" || tok == "||" || tok == ";":
				add(tok, s.TextColor(pal[4]))
				firstTokOnCmd = true
			case strings.HasPrefix(tok, "$") && len(tok) > 1:
				add(tok, s.Of(s.TextColor(pal[5]), s.FontWeight(500)))
				firstTokOnCmd = false
			case firstTokOnCmd && (tok == "export" || tok == "set" || tok == "sudo"):
				add(tok, s.Of(s.TextColor(pal[0]), s.FontWeight(500)))
				firstTokOnCmd = false
			case firstTokOnCmd:
				if eq := strings.IndexByte(tok, '='); eq > 0 && !strings.HasPrefix(tok, "-") && !isPathOrURLToken(tok) {
					add(tok[:eq], s.Of(s.TextColor(pal[3]), s.FontWeight(500)))
					add("=", s.TextColor(pal[4]))
					add(tok[eq+1:], s.TextColor(pal[1]))
				} else {
					emitExecutable(tok)
				}
				firstTokOnCmd = false
			case strings.HasPrefix(tok, "<") && strings.HasSuffix(tok, ">") && len(tok) > 2:
				add(tok, s.Of(s.TextColor(pal[5]), s.Italic(true)))
			case strings.HasPrefix(tok, "-") && len(tok) > 1:
				if eq := strings.IndexByte(tok, '='); eq > 1 {
					add(tok[:eq], s.Of(s.TextColor(pal[0]), s.FontWeight(500)))
					add("=", s.TextColor(pal[4]))
					val := tok[eq+1:]
					add(val, s.TextColor(pick(isNumericOrHostToken(val), pal[2], pick(isPathOrURLToken(val), pal[1], baseFg))))
				} else {
					add(tok, s.Of(s.TextColor(pal[0]), s.FontWeight(500)))
				}
			case strings.Contains(tok, "=") && !isPathOrURLToken(tok) && !strings.HasPrefix(tok, "="):
				eq := strings.IndexByte(tok, '=')
				add(tok[:eq], s.Of(s.TextColor(pal[3]), s.FontWeight(500)))
				add("=", s.TextColor(pal[4]))
				add(tok[eq+1:], s.TextColor(pal[1]))
			case isNumericOrHostToken(tok):
				add(tok, s.TextColor(pal[2]))
			case isPathOrURLToken(tok):
				add(tok, s.TextColor(pal[1]))
			default:
				add(tok, baseSt)
			}
			i = j
		}
		continued = nextContinued
	}
	return pick(len(spans) > 0, spans, []ui.Span{{Text: code, Style: baseSt}})
}

func highlightXMLCode(code string, dark bool, baseFg s.Color) []ui.Span {
	pal, baseSt, spans, i := studioCodePalette(dark), s.TextColor(baseFg), []ui.Span(nil), 0
	add := func(txt string, st s.Attr) { appendCodeSpan(&spans, txt, st) }
	isNameByte := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == ':'
	}
	for i < len(code) {
		lt := strings.IndexByte(code[i:], '<')
		if lt < 0 {
			add(code[i:], baseSt)
			break
		}
		if lt > 0 {
			add(code[i:i+lt], baseSt)
			i += lt
		}
		if strings.HasPrefix(code[i:], "<!--") {
			end := strings.Index(code[i+4:], "-->")
			stop := pick(end < 0, len(code), i+4+end+3)
			add(code[i:stop], s.Of(s.TextColor(pal[4]), s.Italic(true)))
			i = stop
			continue
		}
		pEnd := i + 1
		if pEnd < len(code) && (code[pEnd] == '/' || code[pEnd] == '?' || code[pEnd] == '!') {
			pEnd++
		}
		add(code[i:pEnd], s.TextColor(pal[4]))
		i = pEnd
		nEnd := i
		for nEnd < len(code) && isNameByte(code[nEnd]) {
			nEnd++
		}
		add(code[i:nEnd], s.Of(s.TextColor(pal[3]), s.FontWeight(500)))
		i = nEnd
		for i < len(code) {
			if code[i] == '>' {
				add(">", s.TextColor(pal[4]))
				i++
				break
			}
			if (code[i] == '/' || code[i] == '?') && i+1 < len(code) && code[i+1] == '>' {
				add(code[i:i+2], s.TextColor(pal[4]))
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
				add(code[i:j], s.TextColor(pal[1]))
				i = j
				continue
			}
			if code[i] == '=' {
				add("=", s.TextColor(pal[4]))
				i++
				continue
			}
			if isNameByte(code[i]) {
				j := i + 1
				for j < len(code) && isNameByte(code[j]) {
					j++
				}
				add(code[i:j], s.TextColor(pal[0]))
				i = j
				continue
			}
			j := i + 1
			for j < len(code) && code[j] != '>' && code[j] != '/' && code[j] != '?' && code[j] != '=' && code[j] != '"' && code[j] != '\'' && !isNameByte(code[j]) {
				j++
			}
			add(code[i:j], baseSt)
			i = j
		}
	}
	return pick(len(spans) > 0, spans, []ui.Span{{Text: code, Style: baseSt}})
}

func highlightLogCode(code string, dark bool, baseFg s.Color) []ui.Span {
	pal, baseSt := studioCodePalette(dark), s.TextColor(baseFg)
	errCol, warnCol, infoCol := studioLogSeverityColors(dark)
	var spans []ui.Span
	add := func(txt string, st s.Attr) { appendCodeSpan(&spans, txt, st) }
	isTimeLike := func(tok string) bool {
		return len(tok) >= 8 && tok[0] >= '0' && tok[0] <= '9' && (strings.Contains(tok, ":") || strings.Contains(tok, "-"))
	}
	for li, line := range strings.Split(code, "\n") {
		if li > 0 {
			add("\n", baseSt)
		}
		i, tokIdx, firstTS := 0, 0, false
		for i < len(line) {
			if line[i] == ' ' || line[i] == '\t' {
				j := scanCodeSpaces(line, i+1)
				add(line[i:j], baseSt)
				i = j
				continue
			}
			j := i + 1
			for j < len(line) && line[j] != ' ' && line[j] != '\t' {
				j++
			}
			tok, rawTrim := line[i:j], strings.Trim(line[i:j], "[]:(),")
			isUpperLevel := rawTrim != "" && rawTrim == strings.ToUpper(rawTrim)
			switch {
			case isUpperLevel && (rawTrim == "ERROR" || rawTrim == "ERR" || rawTrim == "FATAL" || rawTrim == "PANIC"):
				add(tok, s.Of(s.TextColor(errCol), s.FontWeight(600)))
			case isUpperLevel && (rawTrim == "WARN" || rawTrim == "WARNING"):
				add(tok, s.Of(s.TextColor(warnCol), s.FontWeight(600)))
			case isUpperLevel && (rawTrim == "INFO" || rawTrim == "DEBUG" || rawTrim == "READY"):
				add(tok, s.Of(s.TextColor(infoCol), s.FontWeight(500)))
			case (tokIdx == 0 || (tokIdx == 1 && firstTS)) && isTimeLike(tok):
				add(tok, s.TextColor(pal[4]))
				firstTS = tokIdx == 0
			case strings.HasPrefix(tok, "[") && strings.HasSuffix(tok, "]") && len(tok) > 2:
				add(tok, s.Of(s.TextColor(pal[0]), s.FontWeight(500)))
			case strings.Contains(tok, "=") && !isPathOrURLToken(tok) && !strings.HasPrefix(tok, "="):
				eq := strings.IndexByte(tok, '=')
				add(tok[:eq], s.TextColor(pal[5]))
				add("=", s.TextColor(pal[4]))
				val := tok[eq+1:]
				add(val, s.TextColor(pick(isNumericOrHostToken(strings.TrimRight(val, "ms%s,")), pal[2], pick(isPathOrURLToken(val), pal[1], baseFg))))
			case isPathOrURLToken(tok):
				add(tok, s.TextColor(pal[1]))
			default:
				add(tok, baseSt)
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
	isJSON := l == "json"
	isHash := slices.Contains([]string{"python", "py", "yaml", "yml", "toml", "ruby", "rb", "r"}, l)
	isYAML := l == "yaml" || l == "yml"
	isTOML := l == "toml"
	isSt := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' }
	isId := func(b byte) bool { return isSt(b) || (b >= '0' && b <= '9') }
	var plain strings.Builder
	doFl := func() { spans = append(spans, ui.Span{Text: plain.String(), Style: baseSt}); plain.Reset() }
	flush := func() { emitIf(plain.Len() > 0, doFl) }
	emit := func(st s.Attr, j int) { flush(); spans, i = append(spans, ui.Span{Text: code[i:j], Style: st}), j }

	for i < len(code) {
		b, j := code[i], i+1
		switch {
		case !isJSON && j < len(code) && b == '/' && code[j] == '*':
			end := strings.Index(code[i+2:], "*/")
			stop := pick(end < 0, len(code), i+2+end+2)
			emit(s.Of(s.TextColor(pal[4]), s.Italic(true)), stop)
		case (!isJSON && j < len(code) && b == '/' && code[j] == '/') || (isHash && b == '#'):
			end := strings.IndexByte(code[i:], '\n')
			emit(s.Of(s.TextColor(pal[4]), s.Italic(true)), i+pick(end < 0, len(code)-i, end))
		case isTOML && b == '[' && (i == 0 || code[i-1] == '\n'):
			end := strings.IndexByte(code[i:], ']')
			if end > 1 {
				emit(s.Of(s.TextColor(pal[0]), s.FontWeight(600)), i+end+1)
				continue
			}
			plain.WriteByte(b)
			i++
		case !isJSON && b == '@' && j < len(code) && isSt(code[j]):
			for ; j < len(code) && (isId(code[j]) || code[j] == '.'); j++ {
			}
			emit(s.Of(s.TextColor(pal[0]), s.FontWeight(500)), j)
		case (b == '"' || b == '\'') && i+2 < len(code) && code[i+1] == b && code[i+2] == b:
			delim := code[i : i+3]
			end := strings.Index(code[i+3:], delim)
			stop := pick(end < 0, len(code), i+3+end+3)
			emit(s.TextColor(pal[1]), stop)
		case !isJSON && (b == 'f' || b == 'r' || b == 'b' || b == 'u') && j < len(code) && (code[j] == '"' || code[j] == '\''):
			q, k := code[j], j+1
			for k < len(code) && code[k] != '\n' {
				if code[k] == '\\' && k+1 < len(code) {
					k += 2
				} else if k++; code[k-1] == q {
					break
				}
			}
			emit(s.TextColor(pal[1]), k)
		case b == '"' || b == '\'' || b == '`':
			for j < len(code) && (code[j] != '\n' || b == '`') {
				if code[j] == '\\' && b != '`' && j+1 < len(code) {
					j += 2
				} else if j++; code[j-1] == b {
					break
				}
			}
			isJSONKey := isJSON && b == '"' && strings.HasPrefix(strings.TrimLeft(code[j:], " \t"), ":")
			emit(s.TextColor(pick(isJSONKey, pal[5], pal[1])), j)
		case b >= '0' && b <= '9' && (i == 0 || !isId(code[i-1])):
			for ; j < len(code) && ((code[j] >= '0' && code[j] <= '9') || code[j] == '.' || code[j] == '_' || code[j] == 'x' || code[j] == 'X' || (code[j] >= 'a' && code[j] <= 'f') || (code[j] >= 'A' && code[j] <= 'F')); j++ {
			}
			emit(s.TextColor(pal[2]), j)
		case isSt(b):
			for ; j < len(code) && isId(code[j]); j++ {
			}
			w := code[i:j]
			after := code[j:]
			isYAMLKey := isYAML && strings.HasPrefix(after, ":") && (len(after) == 1 || after[1] == ' ' || after[1] == '\n')
			isKwArg := !isJSON && len(after) > 0 && after[0] == '=' && (len(after) == 1 || after[1] != '=') && (i == 0 || code[i-1] != '.')
			isCall := !isJSON && len(after) > 0 && after[0] == '('
			kw := strings.Contains(studioCodeKWSet, " "+w+" ")
			ty := strings.Contains(studioCodeTySet, " "+w+" ") || (len(w) > 1 && unicode.IsUpper(rune(w[0])) && !isJSON)
			switch {
			case kw:
				emit(s.Of(s.TextColor(pal[0]), s.FontWeight(500)), j)
			case isYAMLKey || isKwArg:
				emit(s.TextColor(pal[5]), j)
			case isCall || ty:
				emit(s.Of(s.TextColor(pal[3]), styleIf(isCall, s.FontWeight(500))), j)
			default:
				plain.WriteString(w)
				i = j
			}
		default:
			plain.WriteByte(b)
			i++
		}
	}
	flush()
	return pick(len(spans) > 0, spans, []ui.Span{{Text: code, Style: baseSt}})
}
