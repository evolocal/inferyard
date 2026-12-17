package pages

import (
	"strings"
	"unicode"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type syntaxPalette struct {
	keyword, str, number, typ, comment, key s.Color
}

func codeSyntaxPalette(dark bool) syntaxPalette {
	if dark {
		return syntaxPalette{
			keyword: s.Hex("#c4b5fd"), str: s.Hex("#6ee7b7"), number: s.Hex("#fcd34d"),
			typ: s.Hex("#93c5fd"), comment: s.Hex("#6c7789"), key: s.Hex("#93c5fd"),
		}
	}
	return syntaxPalette{
		keyword: s.Hex("#6d28d9"), str: s.Hex("#0f766e"), number: s.Hex("#b45309"),
		typ: s.Hex("#1d4ed8"), comment: s.Hex("#64748b"), key: s.Hex("#1d4ed8"),
	}
}

var syntaxKeywords = map[string]bool{
	"func": true, "type": true, "struct": true, "interface": true, "return": true, "if": true, "else": true,
	"for": true, "range": true, "defer": true, "go": true, "select": true, "case": true, "switch": true,
	"package": true, "import": true, "var": true, "const": true, "map": true, "chan": true, "default": true,
	"def": true, "class": true, "async": true, "await": true, "from": true, "as": true, "with": true,
	"let": true, "export": true, "function": true, "fn": true, "pub": true, "impl": true, "match": true,
	"true": true, "false": true, "nil": true, "null": true, "None": true, "True": true, "False": true,
}

var syntaxTypes = map[string]bool{
	"string": true, "int": true, "int64": true, "int32": true, "uint64": true, "float64": true, "float32": true,
	"bool": true, "byte": true, "rune": true, "error": true, "any": true, "context": true, "Context": true,
	"number": true, "boolean": true, "void": true, "Promise": true, "String": true,
}

type syntaxMode struct {
	pal           syntaxPalette
	isJSON        bool
	isHashComment bool
}

func newSyntaxMode(lang string, dark bool) syntaxMode {
	l := strings.ToLower(strings.TrimSpace(lang))
	return syntaxMode{
		pal:           codeSyntaxPalette(dark),
		isJSON:        l == "json",
		isHashComment: l == "python" || l == "py" || l == "bash" || l == "sh" || l == "yaml",
	}
}

func highlightCodeSpans(code, lang string, dark bool, baseFg s.Color) []ui.Span {
	mode := newSyntaxMode(lang, dark)
	var spans []ui.Span
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			spans = append(spans, ui.Span{Text: plain.String(), Style: s.TextColor(baseFg)})
			plain.Reset()
		}
	}
	for i := 0; i < len(code); {
		if sp, next, ok := mode.scanToken(code, i); ok {
			flush()
			spans = append(spans, sp)
			i = next
			continue
		}
		plain.WriteByte(code[i])
		i++
	}
	flush()
	if len(spans) == 0 {
		return []ui.Span{{Text: code, Style: s.TextColor(baseFg)}}
	}
	return spans
}

func (m syntaxMode) scanToken(code string, i int) (ui.Span, int, bool) {
	if sp, next, ok := m.scanComment(code, i); ok {
		return sp, next, true
	}
	if code[i] == '"' || code[i] == '\'' || code[i] == '`' {
		return m.scanQuoted(code, i)
	}
	if code[i] >= '0' && code[i] <= '9' && (i == 0 || !isIdentByte(code[i-1])) {
		return m.scanNumber(code, i)
	}
	if isIdentStart(code[i]) {
		return m.scanIdent(code, i)
	}
	return ui.Span{}, i, false
}

func (m syntaxMode) scanComment(code string, i int) (ui.Span, int, bool) {
	isSlash := !m.isJSON && i+1 < len(code) && code[i] == '/' && code[i+1] == '/'
	if !isSlash && !(m.isHashComment && code[i] == '#') {
		return ui.Span{}, i, false
	}
	end := strings.IndexByte(code[i:], '\n')
	if end < 0 {
		end = len(code) - i
	}
	return ui.Span{Text: code[i : i+end], Style: s.Of(s.TextColor(m.pal.comment), s.Italic(true))}, i + end, true
}

func (m syntaxMode) scanQuoted(code string, i int) (ui.Span, int, bool) {
	quote := code[i]
	j := i + 1
	for j < len(code) {
		if code[j] == '\\' && quote != '`' && j+1 < len(code) {
			j += 2
			continue
		}
		if code[j] == quote {
			j++
			break
		}
		if code[j] == '\n' && quote != '`' {
			break
		}
		j++
	}
	col := m.pal.str
	if m.isJSON && quote == '"' && strings.HasPrefix(strings.TrimLeft(code[j:], " \t"), ":") {
		col = m.pal.key
	}
	return ui.Span{Text: code[i:j], Style: s.TextColor(col)}, j, true
}

func (m syntaxMode) scanNumber(code string, i int) (ui.Span, int, bool) {
	j := i + 1
	for j < len(code) && ((code[j] >= '0' && code[j] <= '9') || code[j] == '.' || code[j] == '_') {
		j++
	}
	return ui.Span{Text: code[i:j], Style: s.TextColor(m.pal.number)}, j, true
}

func (m syntaxMode) scanIdent(code string, i int) (ui.Span, int, bool) {
	j := i + 1
	for j < len(code) && isIdentByte(code[j]) {
		j++
	}
	word := code[i:j]
	if syntaxKeywords[word] {
		return ui.Span{Text: word, Style: s.Of(s.TextColor(m.pal.keyword), s.FontWeight(500))}, j, true
	}
	if syntaxTypes[word] || (len(word) > 1 && unicode.IsUpper(rune(word[0])) && !m.isJSON) {
		return ui.Span{Text: word, Style: s.TextColor(m.pal.typ)}, j, true
	}
	return ui.Span{}, i, false
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentByte(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}
