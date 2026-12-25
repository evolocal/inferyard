package toml

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxNestingDepth = 1000

type tableKind uint8

const (
	tableRoot tableKind = iota
	tableExplicit
	tableImplicit
	tableDotted
	tableInline
)

type astTable struct {
	kind      tableKind
	definedIn *astTable // owning table context when kind == tableDotted
	entries   map[string]astValue
	order     []string
}

type astArray struct {
	isArrayOfTables bool
	items           []astValue
}

// astValue holds one of: string, int64, float64, bool, time.Time, *astTable, *astArray.
type astValue any

func newTable(kind tableKind, definedIn *astTable) *astTable {
	return &astTable{
		kind:      kind,
		definedIn: definedIn,
		entries:   make(map[string]astValue),
	}
}

func (t *astTable) set(k string, v astValue) {
	if _, exists := t.entries[k]; !exists {
		t.order = append(t.order, k)
	}
	t.entries[k] = v
}

var localTZ = time.FixedZone("", 0)

type parser struct {
	src   string
	pos   int
	line  int
	depth int
}

func parseTOML(src string) (*astTable, error) {
	if !utf8.ValidString(src) {
		return nil, fmt.Errorf("toml: invalid UTF-8 input")
	}
	p := &parser{src: src, line: 1}
	root := newTable(tableRoot, nil)
	cur := root

	for {
		p.skipWS()
		if p.eof() {
			break
		}
		ch := p.src[p.pos]
		if ch == '#' {
			if err := p.skipComment(); err != nil {
				return nil, err
			}
			continue
		}
		if ch == '\n' || ch == '\r' {
			if err := p.consumeNewline(); err != nil {
				return nil, err
			}
			continue
		}
		if ch == '[' {
			next, err := p.parseTableHeader(root)
			if err != nil {
				return nil, err
			}
			cur = next
			if err := p.expectStatementEnd(); err != nil {
				return nil, err
			}
			continue
		}
		if err := p.parseKeyValue(cur); err != nil {
			return nil, err
		}
		if err := p.expectStatementEnd(); err != nil {
			return nil, err
		}
	}
	return root, nil
}

func (p *parser) eof() bool { return p.pos >= len(p.src) }

func (p *parser) errf(format string, args ...any) error {
	return fmt.Errorf("toml: line %d: %s", p.line, fmt.Sprintf(format, args...))
}

func (p *parser) skipWS() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
}

func (p *parser) consumeNewline() error {
	if p.eof() {
		return nil
	}
	switch p.src[p.pos] {
	case '\n':
		p.pos++
		p.line++
		return nil
	case '\r':
		if p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
			p.pos += 2
			p.line++
			return nil
		}
		return p.errf("bare carriage return is not allowed")
	default:
		return p.errf("expected newline")
	}
}

func (p *parser) skipComment() error {
	p.pos++ // skip '#'
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == '\n' {
			p.pos++
			p.line++
			return nil
		}
		if ch == '\r' {
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
				p.pos += 2
				p.line++
				return nil
			}
			return p.errf("bare carriage return in comment")
		}
		if isDisallowedControl(ch) {
			return p.errf("control character 0x%02x not allowed in comment", ch)
		}
		p.pos++
	}
	return nil
}

func (p *parser) skipWSNewlinesComments() error {
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == ' ' || ch == '\t' {
			p.pos++
		} else if ch == '\n' || ch == '\r' {
			if err := p.consumeNewline(); err != nil {
				return err
			}
		} else if ch == '#' {
			if err := p.skipComment(); err != nil {
				return err
			}
		} else {
			break
		}
	}
	return nil
}

func (p *parser) expectStatementEnd() error {
	p.skipWS()
	if p.eof() {
		return nil
	}
	switch p.src[p.pos] {
	case '#':
		return p.skipComment()
	case '\n', '\r':
		return p.consumeNewline()
	default:
		return p.errf("unexpected trailing token %q", p.src[p.pos])
	}
}

func isDisallowedControl(b byte) bool {
	return (b <= 0x08) || (b >= 0x0A && b <= 0x1F) || b == 0x7F
}

func isBareKeyByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func (p *parser) parseTableHeader(root *astTable) (*astTable, error) {
	isArray := false
	p.pos++ // skip '['
	if !p.eof() && p.src[p.pos] == '[' {
		isArray = true
		p.pos++
	}
	p.skipWS()
	path, err := p.parseDottedKey()
	if err != nil {
		return nil, err
	}
	p.skipWS()
	if isArray {
		if p.pos+1 >= len(p.src) || p.src[p.pos] != ']' || p.src[p.pos+1] != ']' {
			return nil, p.errf("expected ']]' to close array of tables header")
		}
		p.pos += 2
		return openArrayTable(root, path, p.line)
	}
	if p.eof() || p.src[p.pos] != ']' {
		return nil, p.errf("expected ']' to close table header")
	}
	p.pos++
	return openStandardTable(root, path, p.line)
}

func openStandardTable(root *astTable, path []string, line int) (*astTable, error) {
	cur := root
	for i := 0; i < len(path)-1; i++ {
		seg := path[i]
		existing, ok := cur.entries[seg]
		if !ok {
			next := newTable(tableImplicit, nil)
			cur.set(seg, next)
			cur = next
			continue
		}
		switch v := existing.(type) {
		case *astTable:
			if v.kind == tableInline {
				return nil, fmt.Errorf("toml: line %d: cannot extend inline table %q", line, seg)
			}
			cur = v
		case *astArray:
			if !v.isArrayOfTables || len(v.items) == 0 {
				return nil, fmt.Errorf("toml: line %d: key %q is not a table", line, seg)
			}
			cur = v.items[len(v.items)-1].(*astTable)
		default:
			return nil, fmt.Errorf("toml: line %d: key %q is already defined as a non-table value", line, seg)
		}
	}

	last := path[len(path)-1]
	existing, ok := cur.entries[last]
	if !ok {
		tbl := newTable(tableExplicit, nil)
		cur.set(last, tbl)
		return tbl, nil
	}
	tbl, isTbl := existing.(*astTable)
	if !isTbl {
		return nil, fmt.Errorf("toml: line %d: cannot redefine key %q as table", line, last)
	}
	if tbl.kind != tableImplicit {
		return nil, fmt.Errorf("toml: line %d: duplicate or closed table %q", line, strings.Join(path, "."))
	}
	tbl.kind = tableExplicit
	return tbl, nil
}

func openArrayTable(root *astTable, path []string, line int) (*astTable, error) {
	cur := root
	for i := 0; i < len(path)-1; i++ {
		seg := path[i]
		existing, ok := cur.entries[seg]
		if !ok {
			next := newTable(tableImplicit, nil)
			cur.set(seg, next)
			cur = next
			continue
		}
		switch v := existing.(type) {
		case *astTable:
			if v.kind == tableInline {
				return nil, fmt.Errorf("toml: line %d: cannot extend inline table %q", line, seg)
			}
			cur = v
		case *astArray:
			if !v.isArrayOfTables || len(v.items) == 0 {
				return nil, fmt.Errorf("toml: line %d: key %q is not a table", line, seg)
			}
			cur = v.items[len(v.items)-1].(*astTable)
		default:
			return nil, fmt.Errorf("toml: line %d: key %q is already defined as a non-table value", line, seg)
		}
	}

	last := path[len(path)-1]
	existing, ok := cur.entries[last]
	if !ok {
		elem := newTable(tableExplicit, nil)
		arr := &astArray{isArrayOfTables: true, items: []astValue{elem}}
		cur.set(last, arr)
		return elem, nil
	}
	arr, isArr := existing.(*astArray)
	if !isArr || !arr.isArrayOfTables {
		return nil, fmt.Errorf("toml: line %d: cannot redefine %q as array of tables", line, strings.Join(path, "."))
	}
	elem := newTable(tableExplicit, nil)
	arr.items = append(arr.items, elem)
	return elem, nil
}

func (p *parser) parseKeyValue(owner *astTable) error {
	path, err := p.parseDottedKey()
	if err != nil {
		return err
	}
	p.skipWS()
	if p.eof() || p.src[p.pos] != '=' {
		return p.errf("expected '=' after key %q", strings.Join(path, "."))
	}
	p.pos++
	p.skipWS()
	val, err := p.parseValue()
	if err != nil {
		return err
	}
	return assignDottedKey(owner, path, val, p.line)
}

func assignDottedKey(owner *astTable, path []string, val astValue, line int) error {
	cur := owner
	for i := 0; i < len(path)-1; i++ {
		seg := path[i]
		existing, ok := cur.entries[seg]
		if !ok {
			next := newTable(tableDotted, owner)
			cur.set(seg, next)
			cur = next
			continue
		}
		tbl, isTbl := existing.(*astTable)
		if !isTbl {
			return fmt.Errorf("toml: line %d: key %q is already defined as a non-table", line, seg)
		}
		switch tbl.kind {
		case tableImplicit:
			tbl.kind = tableDotted
			tbl.definedIn = owner
			cur = tbl
		case tableDotted:
			if tbl.definedIn != owner {
				return fmt.Errorf("toml: line %d: cannot extend dotted table %q outside its defining table", line, seg)
			}
			cur = tbl
		default:
			return fmt.Errorf("toml: line %d: cannot extend closed or explicit table %q via dotted key", line, seg)
		}
	}

	last := path[len(path)-1]
	if _, exists := cur.entries[last]; exists {
		return fmt.Errorf("toml: line %d: duplicate key %q", line, strings.Join(path, "."))
	}
	cur.set(last, val)
	return nil
}

func (p *parser) parseDottedKey() ([]string, error) {
	var parts []string
	for {
		seg, err := p.parseKeySegment()
		if err != nil {
			return nil, err
		}
		parts = append(parts, seg)
		p.skipWS()
		if !p.eof() && p.src[p.pos] == '.' {
			p.pos++
			p.skipWS()
			continue
		}
		break
	}
	return parts, nil
}

func (p *parser) parseKeySegment() (string, error) {
	if p.eof() {
		return "", p.errf("unexpected EOF expecting key")
	}
	switch p.src[p.pos] {
	case '"':
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			return "", p.errf("multiline basic string cannot be used as a key")
		}
		return p.parseBasicString()
	case '\'':
		if strings.HasPrefix(p.src[p.pos:], `'''`) {
			return "", p.errf("multiline literal string cannot be used as a key")
		}
		return p.parseLiteralString()
	default:
		start := p.pos
		for p.pos < len(p.src) && isBareKeyByte(p.src[p.pos]) {
			p.pos++
		}
		if p.pos == start {
			return "", p.errf("invalid key starting with %q", p.src[p.pos])
		}
		return p.src[start:p.pos], nil
	}
}

func (p *parser) parseValue() (astValue, error) {
	if p.eof() {
		return nil, p.errf("unexpected EOF expecting value")
	}
	switch p.src[p.pos] {
	case '"':
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			return p.parseMultilineBasicString()
		}
		return p.parseBasicString()
	case '\'':
		if strings.HasPrefix(p.src[p.pos:], `'''`) {
			return p.parseMultilineLiteralString()
		}
		return p.parseLiteralString()
	case '[':
		return p.parseArray()
	case '{':
		return p.parseInlineTable()
	default:
		return p.parseScalar()
	}
}

func (p *parser) parseBasicString() (string, error) {
	p.pos++ // skip opening '"'
	var b strings.Builder
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == '"' {
			p.pos++
			return b.String(), nil
		}
		if ch == '\\' {
			r, err := p.parseEscape()
			if err != nil {
				return "", err
			}
			b.WriteRune(r)
			continue
		}
		if isDisallowedControl(ch) {
			return "", p.errf("unescaped control character 0x%02x in basic string", ch)
		}
		b.WriteByte(ch)
		p.pos++
	}
	return "", p.errf("unterminated basic string")
}

func (p *parser) parseEscape() (rune, error) {
	p.pos++ // skip '\'
	if p.eof() {
		return 0, p.errf("unterminated escape sequence")
	}
	ch := p.src[p.pos]
	p.pos++
	switch ch {
	case 'b':
		return '\b', nil
	case 't':
		return '\t', nil
	case 'n':
		return '\n', nil
	case 'f':
		return '\f', nil
	case 'r':
		return '\r', nil
	case '"':
		return '"', nil
	case '\\':
		return '\\', nil
	case 'u':
		return p.parseUnicodeEscape(4)
	case 'U':
		return p.parseUnicodeEscape(8)
	default:
		return 0, p.errf("invalid escape sequence '\\%c'", ch)
	}
}

func (p *parser) parseUnicodeEscape(digits int) (rune, error) {
	if p.pos+digits > len(p.src) {
		return 0, p.errf("incomplete unicode escape")
	}
	hexStr := p.src[p.pos : p.pos+digits]
	for i := 0; i < digits; i++ {
		if !isHexDigit(hexStr[i]) {
			return 0, p.errf("invalid hex digit %q in unicode escape", hexStr[i])
		}
	}
	p.pos += digits
	v, err := strconv.ParseUint(hexStr, 16, 32)
	if err != nil || v > utf8.MaxRune || (v >= 0xD800 && v <= 0xDFFF) {
		return 0, p.errf("invalid unicode scalar value U+%s", hexStr)
	}
	return rune(v), nil
}

func (p *parser) parseMultilineBasicString() (string, error) {
	p.pos += 3 // skip opening '"""'
	if !p.eof() && (p.src[p.pos] == '\n' || (p.src[p.pos] == '\r' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n')) {
		_ = p.consumeNewline()
	}
	var b strings.Builder
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == '"' {
			count := 0
			for p.pos+count < len(p.src) && p.src[p.pos+count] == '"' {
				count++
			}
			if count >= 3 {
				if count > 5 {
					return "", p.errf("too many consecutive quotes in multiline basic string")
				}
				for i := 0; i < count-3; i++ {
					b.WriteByte('"')
				}
				p.pos += count
				return b.String(), nil
			}
			for i := 0; i < count; i++ {
				b.WriteByte('"')
			}
			p.pos += count
			continue
		}
		if ch == '\\' {
			if p.isLineEndingBackslash() {
				if err := p.skipLineEndingBackslash(); err != nil {
					return "", err
				}
				continue
			}
			r, err := p.parseEscape()
			if err != nil {
				return "", err
			}
			b.WriteRune(r)
			continue
		}
		if ch == '\n' {
			b.WriteByte('\n')
			p.pos++
			p.line++
			continue
		}
		if ch == '\r' {
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
				b.WriteString("\r\n")
				p.pos += 2
				p.line++
				continue
			}
			return "", p.errf("bare carriage return in multiline basic string")
		}
		if isDisallowedControl(ch) {
			return "", p.errf("unescaped control character 0x%02x in multiline basic string", ch)
		}
		b.WriteByte(ch)
		p.pos++
	}
	return "", p.errf("unterminated multiline basic string")
}

func (p *parser) isLineEndingBackslash() bool {
	i := p.pos + 1
	for i < len(p.src) && (p.src[i] == ' ' || p.src[i] == '\t') {
		i++
	}
	if i >= len(p.src) {
		return false
	}
	return p.src[i] == '\n' || (p.src[i] == '\r' && i+1 < len(p.src) && p.src[i+1] == '\n')
}

func (p *parser) skipLineEndingBackslash() error {
	p.pos++ // skip '\'
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == ' ' || ch == '\t' {
			p.pos++
		} else if ch == '\n' || ch == '\r' {
			if err := p.consumeNewline(); err != nil {
				return err
			}
		} else {
			break
		}
	}
	return nil
}

func (p *parser) parseLiteralString() (string, error) {
	p.pos++ // skip opening '\''
	start := p.pos
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == '\'' {
			s := p.src[start:p.pos]
			p.pos++
			return s, nil
		}
		if isDisallowedControl(ch) {
			return "", p.errf("control character 0x%02x not allowed in literal string", ch)
		}
		p.pos++
	}
	return "", p.errf("unterminated literal string")
}

func (p *parser) parseMultilineLiteralString() (string, error) {
	p.pos += 3 // skip opening "'''"
	if !p.eof() && (p.src[p.pos] == '\n' || (p.src[p.pos] == '\r' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n')) {
		_ = p.consumeNewline()
	}
	var b strings.Builder
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == '\'' {
			count := 0
			for p.pos+count < len(p.src) && p.src[p.pos+count] == '\'' {
				count++
			}
			if count >= 3 {
				if count > 5 {
					return "", p.errf("too many consecutive single quotes in multiline literal string")
				}
				for i := 0; i < count-3; i++ {
					b.WriteByte('\'')
				}
				p.pos += count
				return b.String(), nil
			}
			for i := 0; i < count; i++ {
				b.WriteByte('\'')
			}
			p.pos += count
			continue
		}
		if ch == '\n' {
			b.WriteByte('\n')
			p.pos++
			p.line++
			continue
		}
		if ch == '\r' {
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
				b.WriteString("\r\n")
				p.pos += 2
				p.line++
				continue
			}
			return "", p.errf("bare carriage return in multiline literal string")
		}
		if isDisallowedControl(ch) {
			return "", p.errf("control character 0x%02x not allowed in multiline literal string", ch)
		}
		b.WriteByte(ch)
		p.pos++
	}
	return "", p.errf("unterminated multiline literal string")
}

func (p *parser) parseArray() (*astArray, error) {
	p.depth++
	if p.depth > maxNestingDepth {
		return nil, p.errf("maximum nesting depth exceeded")
	}
	defer func() { p.depth-- }()

	p.pos++ // skip '['
	arr := &astArray{}
	for {
		if err := p.skipWSNewlinesComments(); err != nil {
			return nil, err
		}
		if p.eof() {
			return nil, p.errf("unterminated array")
		}
		if p.src[p.pos] == ']' {
			p.pos++
			return arr, nil
		}
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		arr.items = append(arr.items, val)
		if err := p.skipWSNewlinesComments(); err != nil {
			return nil, err
		}
		if p.eof() {
			return nil, p.errf("unterminated array")
		}
		switch p.src[p.pos] {
		case ',':
			p.pos++
		case ']':
			p.pos++
			return arr, nil
		default:
			return nil, p.errf("expected ',' or ']' in array, got %q", p.src[p.pos])
		}
	}
}

func (p *parser) parseInlineTable() (*astTable, error) {
	p.depth++
	if p.depth > maxNestingDepth {
		return nil, p.errf("maximum nesting depth exceeded")
	}
	defer func() { p.depth-- }()

	p.pos++ // skip '{'
	tbl := newTable(tableInline, nil)
	p.skipWS()
	if !p.eof() && p.src[p.pos] == '}' {
		p.pos++
		return tbl, nil
	}
	for {
		p.skipWS()
		if p.eof() {
			return nil, p.errf("unterminated inline table")
		}
		if p.src[p.pos] == '\n' || p.src[p.pos] == '\r' {
			return nil, p.errf("newlines are not allowed in inline tables")
		}
		if err := p.parseKeyValue(tbl); err != nil {
			return nil, err
		}
		p.skipWS()
		if p.eof() {
			return nil, p.errf("unterminated inline table")
		}
		switch p.src[p.pos] {
		case ',':
			p.pos++
			p.skipWS()
			if !p.eof() && p.src[p.pos] == '}' {
				return nil, p.errf("trailing comma is not allowed in inline tables")
			}
		case '}':
			p.pos++
			freezeInlineTable(tbl)
			return tbl, nil
		default:
			return nil, p.errf("expected ',' or '}' in inline table, got %q", p.src[p.pos])
		}
	}
}

func freezeInlineTable(t *astTable) {
	t.kind = tableInline
	t.definedIn = nil
	for _, v := range t.entries {
		if sub, ok := v.(*astTable); ok {
			freezeInlineTable(sub)
		}
	}
}

func isScalarDelim(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '#' || b == ',' || b == ']' || b == '}'
}

func (p *parser) parseScalar() (astValue, error) {
	start := p.pos
	for p.pos < len(p.src) && !isScalarDelim(p.src[p.pos]) {
		p.pos++
	}
	if p.pos == start {
		return nil, p.errf("expected value, got %q", p.src[p.pos])
	}
	tok := p.src[start:p.pos]

	// Handle TOML space-separated date-time (e.g. 2020-01-01 12:34:56Z).
	if len(tok) == 10 && looksLikeDate(tok) && p.pos+4 < len(p.src) && p.src[p.pos] == ' ' &&
		isDigit(p.src[p.pos+1]) && isDigit(p.src[p.pos+2]) && p.src[p.pos+3] == ':' {
		p.pos++ // include single space
		for p.pos < len(p.src) && !isScalarDelim(p.src[p.pos]) {
			p.pos++
		}
		tok = p.src[start:p.pos]
	}

	switch tok {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "inf", "+inf":
		return math.Inf(1), nil
	case "-inf":
		return math.Inf(-1), nil
	case "nan", "+nan", "-nan":
		return math.NaN(), nil
	}

	if looksLikeDate(tok) {
		return p.parseDateOrDateTime(tok)
	}
	if looksLikeTime(tok) {
		return p.parseLocalTime(tok)
	}
	if len(tok) >= 2 && tok[0] == '0' && (tok[1] == 'x' || tok[1] == 'o' || tok[1] == 'b') {
		return p.parseBaseInt(tok)
	}
	if strings.ContainsAny(tok, ".eE") {
		return p.parseFloat(tok)
	}
	return p.parseDecInt(tok)
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isOctDigit(b byte) bool { return b >= '0' && b <= '7' }
func isBinDigit(b byte) bool { return b == '0' || b == '1' }

func looksLikeDate(s string) bool {
	return len(s) >= 10 &&
		isDigit(s[0]) && isDigit(s[1]) && isDigit(s[2]) && isDigit(s[3]) &&
		s[4] == '-' && isDigit(s[5]) && isDigit(s[6]) &&
		s[7] == '-' && isDigit(s[8]) && isDigit(s[9])
}

func looksLikeTime(s string) bool {
	return len(s) >= 8 &&
		isDigit(s[0]) && isDigit(s[1]) && s[2] == ':' &&
		isDigit(s[3]) && isDigit(s[4]) && s[5] == ':' &&
		isDigit(s[6]) && isDigit(s[7])
}

func (p *parser) parseDateOrDateTime(tok string) (time.Time, error) {
	year, month, day, err := parseYMD(tok[:10])
	if err != nil {
		return time.Time{}, p.errf("%v", err)
	}
	if len(tok) == 10 {
		return time.Date(year, time.Month(month), day, 0, 0, 0, 0, localTZ), nil
	}
	sep := tok[10]
	if sep != 'T' && sep != 't' && sep != ' ' {
		return time.Time{}, p.errf("invalid date-time %q", tok)
	}
	rest := tok[11:]
	h, m, s, ns, afterTime, err := parseTimePart(rest)
	if err != nil {
		return time.Time{}, p.errf("invalid date-time %q: %v", tok, err)
	}
	if afterTime == "" {
		return time.Date(year, time.Month(month), day, h, m, s, ns, localTZ), nil
	}
	loc, err := parseTZOffset(afterTime)
	if err != nil {
		return time.Time{}, p.errf("invalid date-time %q: %v", tok, err)
	}
	return time.Date(year, time.Month(month), day, h, m, s, ns, loc), nil
}

func (p *parser) parseLocalTime(tok string) (time.Time, error) {
	h, m, s, ns, rest, err := parseTimePart(tok)
	if err != nil || rest != "" {
		return time.Time{}, p.errf("invalid local time %q", tok)
	}
	return time.Date(0, 1, 1, h, m, s, ns, localTZ), nil
}

func parseYMD(s string) (int, int, int, error) {
	y, _ := strconv.Atoi(s[0:4])
	m, _ := strconv.Atoi(s[5:7])
	d, _ := strconv.Atoi(s[8:10])
	if m < 1 || m > 12 {
		return 0, 0, 0, fmt.Errorf("month out of range in %q", s)
	}
	maxDay := daysInMonth(y, m)
	if d < 1 || d > maxDay {
		return 0, 0, 0, fmt.Errorf("day out of range in %q", s)
	}
	return y, m, d, nil
}

func daysInMonth(year, month int) int {
	switch month {
	case 4, 6, 9, 11:
		return 30
	case 2:
		if (year%4 == 0 && year%100 != 0) || year%400 == 0 {
			return 29
		}
		return 28
	default:
		return 31
	}
}

func parseTimePart(s string) (h, m, sec, ns int, rest string, err error) {
	if !looksLikeTime(s) {
		return 0, 0, 0, 0, "", fmt.Errorf("malformed time")
	}
	h, _ = strconv.Atoi(s[0:2])
	m, _ = strconv.Atoi(s[3:5])
	sec, _ = strconv.Atoi(s[6:8])
	if h > 23 || m > 59 || sec > 59 {
		return 0, 0, 0, 0, "", fmt.Errorf("time component out of range")
	}
	i := 8
	if i < len(s) && s[i] == '.' {
		i++
		fracStart := i
		for i < len(s) && isDigit(s[i]) {
			i++
		}
		if i == fracStart {
			return 0, 0, 0, 0, "", fmt.Errorf("empty fractional seconds")
		}
		frac := s[fracStart:i]
		if len(frac) > 9 {
			frac = frac[:9]
		}
		for len(frac) < 9 {
			frac += "0"
		}
		ns, _ = strconv.Atoi(frac)
	}
	return h, m, sec, ns, s[i:], nil
}

func parseTZOffset(s string) (*time.Location, error) {
	if s == "Z" || s == "z" {
		return time.UTC, nil
	}
	if len(s) != 6 || (s[0] != '+' && s[0] != '-') || !isDigit(s[1]) || !isDigit(s[2]) || s[3] != ':' || !isDigit(s[4]) || !isDigit(s[5]) {
		return nil, fmt.Errorf("malformed timezone offset %q", s)
	}
	oh, _ := strconv.Atoi(s[1:3])
	om, _ := strconv.Atoi(s[4:6])
	if oh > 23 || om > 59 {
		return nil, fmt.Errorf("timezone offset out of range %q", s)
	}
	secs := (oh*60 + om) * 60
	if s[0] == '-' {
		secs = -secs
	}
	return time.FixedZone("", secs), nil
}

func stripValidatedUnderscores(s string, validDigit func(byte) bool) (string, bool) {
	if len(s) == 0 || s[0] == '_' || s[len(s)-1] == '_' {
		return "", false
	}
	var b strings.Builder
	b.Grow(len(s))
	prevUnderscore := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '_' {
			if prevUnderscore {
				return "", false
			}
			prevUnderscore = true
			continue
		}
		if !validDigit(ch) {
			return "", false
		}
		prevUnderscore = false
		b.WriteByte(ch)
	}
	return b.String(), b.Len() > 0
}

func (p *parser) parseBaseInt(tok string) (int64, error) {
	var base int
	var check func(byte) bool
	switch tok[1] {
	case 'x':
		base, check = 16, isHexDigit
	case 'o':
		base, check = 8, isOctDigit
	case 'b':
		base, check = 2, isBinDigit
	default:
		return 0, p.errf("invalid integer %q", tok)
	}
	clean, ok := stripValidatedUnderscores(tok[2:], check)
	if !ok {
		return 0, p.errf("invalid integer %q", tok)
	}
	v, err := strconv.ParseInt(clean, base, 64)
	if err != nil {
		return 0, p.errf("integer out of range %q", tok)
	}
	return v, nil
}

func (p *parser) parseDecInt(tok string) (int64, error) {
	sign := ""
	body := tok
	if body[0] == '+' || body[0] == '-' {
		sign = body[:1]
		body = body[1:]
	}
	clean, ok := stripValidatedUnderscores(body, isDigit)
	if !ok {
		return 0, p.errf("invalid integer %q", tok)
	}
	if len(clean) > 1 && clean[0] == '0' {
		return 0, p.errf("leading zero not allowed in integer %q", tok)
	}
	v, err := strconv.ParseInt(sign+clean, 10, 64)
	if err != nil {
		return 0, p.errf("integer out of range %q", tok)
	}
	return v, nil
}

func (p *parser) parseFloat(tok string) (float64, error) {
	sign := ""
	rest := tok
	if rest[0] == '+' || rest[0] == '-' {
		sign = rest[:1]
		rest = rest[1:]
	}
	if rest == "" {
		return 0, p.errf("invalid float %q", tok)
	}

	// Split exponent part if present.
	expIdx := strings.IndexAny(rest, "eE")
	mantissa := rest
	expPart := ""
	if expIdx >= 0 {
		mantissa = rest[:expIdx]
		expPart = rest[expIdx+1:]
	}

	var b strings.Builder
	b.WriteString(sign)

	dotIdx := strings.IndexByte(mantissa, '.')
	if dotIdx >= 0 {
		intStr := mantissa[:dotIdx]
		fracStr := mantissa[dotIdx+1:]
		if strings.ContainsRune(fracStr, '.') {
			return 0, p.errf("invalid float %q", tok)
		}
		intClean, ok := stripValidatedUnderscores(intStr, isDigit)
		if !ok || (len(intClean) > 1 && intClean[0] == '0') {
			return 0, p.errf("invalid float %q", tok)
		}
		fracClean, ok := stripValidatedUnderscores(fracStr, isDigit)
		if !ok {
			return 0, p.errf("invalid float %q", tok)
		}
		b.WriteString(intClean)
		b.WriteByte('.')
		b.WriteString(fracClean)
	} else {
		if expIdx < 0 {
			return 0, p.errf("invalid float %q", tok)
		}
		intClean, ok := stripValidatedUnderscores(mantissa, isDigit)
		if !ok || (len(intClean) > 1 && intClean[0] == '0') {
			return 0, p.errf("invalid float %q", tok)
		}
		b.WriteString(intClean)
	}

	if expIdx >= 0 {
		if expPart == "" {
			return 0, p.errf("invalid float %q", tok)
		}
		expSign := ""
		if expPart[0] == '+' || expPart[0] == '-' {
			expSign = expPart[:1]
			expPart = expPart[1:]
		}
		expClean, ok := stripValidatedUnderscores(expPart, isDigit)
		if !ok {
			return 0, p.errf("invalid float %q", tok)
		}
		b.WriteByte('e')
		b.WriteString(expSign)
		b.WriteString(expClean)
	}

	v, err := strconv.ParseFloat(b.String(), 64)
	if err != nil {
		return 0, p.errf("float out of range %q", tok)
	}
	return v, nil
}
