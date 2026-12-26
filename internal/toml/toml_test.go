package toml

import (
	"bytes"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDecodeBasicTypesAndStrings(t *testing.T) {
	input := `
# Top-level comment
bare_key = "hello"
bare-key-2 = 'literal \n "no escape"'
1234 = true
"quoted.key" = false
'literal.key' = "escaped: \b\t\n\f\r\"\\ \u00E9 \U0001F600"
"" = "empty key"
'' = "error if dup"
`
	// Duplicate empty key "" vs '' must fail!
	var bad map[string]any
	if _, err := Decode(input, &bad); err == nil {
		t.Fatal("expected duplicate empty key error")
	}

	valid := strings.Replace(input, `'' = "error if dup"`, `'empty_lit' = ''`, 1)
	var doc map[string]any
	md, err := Decode(valid, &doc)
	if err != nil {
		t.Fatalf("Decode valid: %v", err)
	}
	if doc["bare_key"] != "hello" ||
		doc["bare-key-2"] != `literal \n "no escape"` ||
		doc["1234"] != true ||
		doc["quoted.key"] != false ||
		doc["literal.key"] != "escaped: \b\t\n\f\r\"\\ é 😀" ||
		doc[""] != "empty key" ||
		doc["empty_lit"] != "" {
		t.Fatalf("unexpected decoded map: %#v", doc)
	}
	if !md.IsDefined("quoted.key") || !md.IsDefined("") || md.IsDefined("missing") {
		t.Fatalf("MetaData.IsDefined mismatch")
	}
	if len(md.Undecoded()) != 0 {
		t.Fatalf("expected 0 undecoded keys for map[string]any, got %v", md.Undecoded())
	}
}

func TestDecodeMultilineStrings(t *testing.T) {
	input := `
mlb1 = """
Roses are red
Violets are blue"""

mlb2 = """
The quick brown \


  fox jumps over \
    the lazy dog."""

mlb3 = """Here are two quotation marks: "". Simple enough."""
mlb4 = """Here are three quotation marks: ""\"."""
mlb5 = """"This," she said, "is just a pointless statement.""""
mlb6 = """"""""
mlb_empty = """"""

mll1 = '''
first newline trimmed
raw \n \t stays literal'''
mll2 = ''''one' and ''two'' and trailing'''''
mll_empty = ''''''
`
	var doc map[string]any
	if _, err := Decode(input, &doc); err != nil {
		t.Fatalf("Decode multiline strings: %v", err)
	}
	want := map[string]string{
		"mlb1":      "Roses are red\nViolets are blue",
		"mlb2":      "The quick brown fox jumps over the lazy dog.",
		"mlb3":      `Here are two quotation marks: "". Simple enough.`,
		"mlb4":      `Here are three quotation marks: """.`,
		"mlb5":      `"This," she said, "is just a pointless statement."`,
		"mlb6":      `""`,
		"mlb_empty": "",
		"mll1":      "first newline trimmed\nraw \\n \\t stays literal",
		"mll2":      "'one' and ''two'' and trailing''",
		"mll_empty": "",
	}
	for k, w := range want {
		if doc[k] != w {
			t.Errorf("%s = %q, want %q", k, doc[k], w)
		}
	}
}

func TestDecodeNumbersAndDates(t *testing.T) {
	input := `
int_pos = +99
int_neg = -42
int_zero = -0
int_under = 1_000_000
int_min = -9223372036854775808
int_max = 9223372036854775807
hex1 = 0xDEADBEEF
hex2 = 0x00_ff
oct1 = 0o755
bin1 = 0b1101_0110

flt1 = +1.0
flt2 = 3.1415
flt3 = -0.01
flt4 = 5e+22
flt5 = 1e06
flt6 = -2E-2
flt7 = 6.626e-34
flt8 = 224_617.445_991_228
flt_neg_zero = -0.0
inf_pos = inf
inf_plus = +inf
inf_neg = -inf
nan1 = nan
nan2 = +nan
nan3 = -nan

odt1 = 1979-05-27T07:32:00Z
odt2 = 1979-05-27T00:32:00-07:00
odt3 = 1979-05-27T00:32:00.999999+05:30
odt4 = 1979-05-27 07:32:00z
ldt1 = 1979-05-27T07:32:00
ldt2 = 1979-05-27 00:32:00.999999
ld1 = 1979-05-27 # local date with trailing comment
lt1 = 07:32:00
lt2 = 00:32:00.999999
`
	var doc map[string]any
	if _, err := Decode(input, &doc); err != nil {
		t.Fatalf("Decode numbers & dates: %v", err)
	}
	checkInt := func(k string, want int64) {
		t.Helper()
		if got, ok := doc[k].(int64); !ok || got != want {
			t.Errorf("%s = %#v, want int64(%d)", k, doc[k], want)
		}
	}
	checkInt("int_pos", 99)
	checkInt("int_neg", -42)
	checkInt("int_zero", 0)
	checkInt("int_under", 1000000)
	checkInt("int_min", math.MinInt64)
	checkInt("int_max", math.MaxInt64)
	checkInt("hex1", 0xDEADBEEF)
	checkInt("hex2", 0xFF)
	checkInt("oct1", 0o755)
	checkInt("bin1", 0b11010110)

	if f, ok := doc["flt1"].(float64); !ok || f != 1.0 {
		t.Errorf("flt1 = %#v", doc["flt1"])
	}
	if f, ok := doc["flt8"].(float64); !ok || f != 224617.445991228 {
		t.Errorf("flt8 = %#v", doc["flt8"])
	}
	if f, ok := doc["flt_neg_zero"].(float64); !ok || f != 0 || !math.Signbit(f) {
		t.Errorf("flt_neg_zero = %#v", doc["flt_neg_zero"])
	}
	if !math.IsInf(doc["inf_pos"].(float64), 1) || !math.IsInf(doc["inf_plus"].(float64), 1) || !math.IsInf(doc["inf_neg"].(float64), -1) {
		t.Errorf("inf values wrong: %v %v %v", doc["inf_pos"], doc["inf_plus"], doc["inf_neg"])
	}
	if !math.IsNaN(doc["nan1"].(float64)) || !math.IsNaN(doc["nan2"].(float64)) || !math.IsNaN(doc["nan3"].(float64)) {
		t.Errorf("nan values wrong")
	}

	odt1 := doc["odt1"].(time.Time)
	if !odt1.Equal(time.Date(1979, 5, 27, 7, 32, 0, 0, time.UTC)) {
		t.Errorf("odt1 = %v", odt1)
	}
	odt2 := doc["odt2"].(time.Time)
	if !odt2.Equal(time.Date(1979, 5, 27, 7, 32, 0, 0, time.UTC)) {
		t.Errorf("odt2 = %v", odt2)
	}
	odt4 := doc["odt4"].(time.Time)
	if !odt4.Equal(odt1) {
		t.Errorf("odt4 = %v, want %v", odt4, odt1)
	}
	ld1 := doc["ld1"].(time.Time)
	if ld1.Year() != 1979 || ld1.Month() != 5 || ld1.Day() != 27 || ld1.Hour() != 0 {
		t.Errorf("ld1 = %v", ld1)
	}
	lt2 := doc["lt2"].(time.Time)
	if lt2.Hour() != 0 || lt2.Minute() != 32 || lt2.Nanosecond() != 999999000 {
		t.Errorf("lt2 = %v", lt2)
	}
}

func TestDecodeTablesArraysAndInlineTables(t *testing.T) {
	input := `
a.b.c = 1
a.b.d = 2

[a.b.sub]
ok = true

[x.y]
v = "xy"

[x]
root = "x"

arr = [
  1,
  "two", # comment inside array
  { k = "v", nested.p = 3 },
  [true, false,],
]

[[products]]
name = "Hammer"
sku = 738594937

[[products]]  # empty table within array

[[products]]
name = "Nail"
sku = 284758393

[products.physical]
color = "gray"
shape = "round"

[[products.varieties]]
name = "red"

[[products.varieties]]
name = "blue"
`
	var doc map[string]any
	if _, err := Decode(input, &doc); err != nil {
		t.Fatalf("Decode tables/arrays: %v", err)
	}
	products, ok := doc["products"].([]map[string]any)
	if !ok || len(products) != 3 {
		t.Fatalf("products = %#v", doc["products"])
	}
	if products[0]["name"] != "Hammer" || len(products[1]) != 0 || products[2]["name"] != "Nail" {
		t.Fatalf("unexpected products: %#v", products)
	}
	phys := products[2]["physical"].(map[string]any)
	if phys["color"] != "gray" || phys["shape"] != "round" {
		t.Fatalf("unexpected physical: %#v", phys)
	}
	varieties := products[2]["varieties"].([]map[string]any)
	if len(varieties) != 2 || varieties[0]["name"] != "red" || varieties[1]["name"] != "blue" {
		t.Fatalf("unexpected varieties: %#v", varieties)
	}
	xTbl := doc["x"].(map[string]any)
	if xTbl["root"] != "x" || xTbl["y"].(map[string]any)["v"] != "xy" {
		t.Fatalf("unexpected x table: %#v", xTbl)
	}
	arr := xTbl["arr"].([]any)
	if len(arr) != 4 || arr[0] != int64(1) || arr[1] != "two" {
		t.Fatalf("unexpected arr: %#v", arr)
	}
	inl := arr[2].(map[string]any)
	if inl["k"] != "v" || inl["nested"].(map[string]any)["p"] != int64(3) {
		t.Fatalf("unexpected inline table: %#v", inl)
	}
	aSub := doc["a"].(map[string]any)["b"].(map[string]any)
	if aSub["c"] != int64(1) || aSub["d"] != int64(2) || aSub["sub"].(map[string]any)["ok"] != true {
		t.Fatalf("unexpected a.b table: %#v", aSub)
	}
}

func TestDecodeStructTagsCaseInsensitiveEmbeddedAndTextUnmarshaler(t *testing.T) {
	type Embedded struct {
		Host string `toml:"host"`
		Port uint16 `toml:"port"`
	}
	type PtrEmbedded struct {
		Enabled bool
	}
	type Item struct {
		Name string `toml:"name"`
	}
	type Config struct {
		Embedded
		*PtrEmbedded
		Engine struct {
			Backend string
		}
		Addr      netip.Addr        `toml:"addr"`
		Ratio     float64           `toml:"ratio"`
		Ignored   string            `toml:"-"`
		Renamed   string            `toml:"custom_name,omitempty"`
		Labels    map[string]string `toml:"labels"`
		Items     []Item            `toml:"items"`
		Fixed     [2]int            `toml:"fixed"`
		Timestamp time.Time         `toml:"timestamp"`
		Opt       *int              `toml:"opt"`
	}

	input := `
host = "127.0.0.1"
port = 8080
enabled = true
addr = "127.0.0.1"
ratio = 3
ignored = "should not populate"
custom_name = "ok"
fixed = [10, 20]
timestamp = 2026-04-01T12:30:00Z
opt = 7
unknown_extra = "ignored"

[engine]
backend = "metal"

[labels]
env = "prod"

[[items]]
name = "one"

[[items]]
name = "two"
`
	var cfg Config
	md, err := Decode(input, &cfg)
	if err != nil {
		t.Fatalf("Decode struct: %v", err)
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != 8080 || cfg.PtrEmbedded == nil || !cfg.Enabled ||
		cfg.Engine.Backend != "metal" || cfg.Addr != netip.MustParseAddr("127.0.0.1") ||
		cfg.Ratio != 3.0 || cfg.Ignored != "" || cfg.Renamed != "ok" ||
		cfg.Labels["env"] != "prod" || len(cfg.Items) != 2 || cfg.Items[1].Name != "two" ||
		cfg.Fixed != [2]int{10, 20} || cfg.Opt == nil || *cfg.Opt != 7 ||
		!cfg.Timestamp.Equal(time.Date(2026, 4, 1, 12, 30, 0, 0, time.UTC)) {
		t.Fatalf("unexpected decoded struct: %+v", cfg)
	}
	undec := md.Undecoded()
	var undecNames []string
	for _, k := range undec {
		undecNames = append(undecNames, k.String())
	}
	if !reflect.DeepEqual(undecNames, []string{"ignored", "unknown_extra"}) {
		t.Fatalf("Undecoded = %v, want [ignored unknown_extra]", undecNames)
	}
}

func TestDecodeFilePreservesNotExist(t *testing.T) {
	var m map[string]any
	_, err := DecodeFile(filepath.Join(t.TempDir(), "does-not-exist.toml"), &m)
	if !os.IsNotExist(err) {
		t.Fatalf("expected os.IsNotExist error, got %v", err)
	}

	p := filepath.Join(t.TempDir(), "ok.toml")
	if err := os.WriteFile(p, []byte("a = 1\r\n[b]\r\nc = 'hi'\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeFile(p, &m); err != nil {
		t.Fatalf("DecodeFile: %v", err)
	}
	if m["a"] != int64(1) || m["b"].(map[string]any)["c"] != "hi" {
		t.Fatalf("unexpected DecodeFile result: %#v", m)
	}
}

func TestEncodeAndRoundTrip(t *testing.T) {
	doc := map[string]any{
		"title":        "TOML 测试",
		"escaped":      "line1\nline2\t\"quoted\"\\slash\x00\x07\x1f\x7f",
		"int_val":      int64(42),
		"float_whole":  float64(1),
		"float_zero":   float64(0),
		"float_frac":   float64(3.25),
		"bool_val":     true,
		"empty_list":   []any{},
		"mixed_list":   []any{int64(1), "two", map[string]any{"k": "v", "a.b": int64(3)}},
		"nested_lists": []any{[]any{int64(1), int64(2)}, []any{"a"}},
		"empty_table":  map[string]any{},
		"special.key":  map[string]any{"": "empty subkey", "a b": int64(9)},
		"items": []any{
			map[string]any{"name": "first", "meta": map[string]any{"rank": int64(1)}},
			map[string]any{"name": "second", "empty": map[string]any{}},
		},
		"timestamp": time.Date(2026, 4, 15, 10, 20, 30, 123000000, time.UTC),
	}

	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(doc); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	rendered := buf.String()

	var decoded map[string]any
	if _, err := Decode(rendered, &decoded); err != nil {
		t.Fatalf("Decode rendered TOML failed: %v\n---\n%s", err, rendered)
	}
	// Flatten []map[string]any to []any for exact DeepEqual comparison against input doc.
	items := decoded["items"].([]map[string]any)
	flatItems := make([]any, len(items))
	for i, it := range items {
		flatItems[i] = it
	}
	decoded["items"] = flatItems

	if !reflect.DeepEqual(decoded, doc) {
		t.Fatalf("round-trip mismatch:\ngot:  %#v\nwant: %#v\nrendered:\n%s", decoded, doc, rendered)
	}

	// Struct encoding with omitempty, tags, and custom indent.
	type sub struct {
		Flag bool `toml:"flag"`
	}
	type cfg struct {
		Keep   string  `toml:"keep"`
		Omit   string  `toml:"omit,omitempty"`
		Skip   string  `toml:"-"`
		NilPtr *string `toml:"nil_ptr"`
		Sub    sub     `toml:"sub"`
		NoTag  int
	}
	var sbuf bytes.Buffer
	if err := NewEncoder(&sbuf).Encode(cfg{Keep: "yes", Skip: "secret", Sub: sub{Flag: true}, NoTag: 5}); err != nil {
		t.Fatalf("Encode struct: %v", err)
	}
	sRendered := sbuf.String()
	if strings.Contains(sRendered, "omit") || strings.Contains(sRendered, "secret") || strings.Contains(sRendered, "nil_ptr") {
		t.Fatalf("unexpected skipped/omitempty field in encoded struct:\n%s", sRendered)
	}
	var gotCfg cfg
	if _, err := Decode(sRendered, &gotCfg); err != nil {
		t.Fatalf("Decode encoded struct: %v\n%s", err, sRendered)
	}
	if gotCfg.Keep != "yes" || gotCfg.NoTag != 5 || !gotCfg.Sub.Flag || gotCfg.Skip != "" {
		t.Fatalf("struct round-trip mismatch: %+v", gotCfg)
	}
}

func TestDecodeRejectsMalformedTOML(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{"invalid_utf8", "a = \"\xff\""},
		{"bare_cr", "a = 1\rb = 2"},
		{"bare_cr_in_comment", "# hi\r\n# bad\rnext\n"},
		{"control_char_in_comment", "# bad \x07 comment\n"},
		{"control_char_in_basic_string", "a = \"bad\x01\""},
		{"control_char_in_literal_string", "a = 'bad\x01'"},
		{"newline_in_basic_string", "a = \"line1\nline2\""},
		{"invalid_escape", `a = "\q"`},
		{"surrogate_escape", `a = "\uD800"`},
		{"out_of_range_unicode", `a = "\U00110000"`},
		{"six_quotes_mlb", `a = """""""""`},
		{"six_quotes_mll", `a = '''''''''`},
		{"multiline_key", `"""a""" = 1`},
		{"multiline_literal_key", `'''a''' = 1`},
		{"leading_zero_int", "a = 01"},
		{"leading_zero_neg_int", "a = -01"},
		{"double_underscore_int", "a = 1__2"},
		{"leading_underscore_int", "a = _1"},
		{"trailing_underscore_int", "a = 1_"},
		{"signed_hex", "a = +0x1"},
		{"uppercase_hex_prefix", "a = 0X1"},
		{"underscore_after_prefix", "a = 0x_1"},
		{"int_overflow", "a = 9223372036854775808"},
		{"leading_dot_float", "a = .5"},
		{"trailing_dot_float", "a = 5."},
		{"dot_before_exp", "a = 5.e1"},
		{"underscore_before_dot", "a = 1_.5"},
		{"underscore_after_dot", "a = 1._5"},
		{"capital_inf", "a = Inf"},
		{"capital_nan", "a = NaN"},
		{"capital_bool", "a = True"},
		{"bad_date_month", "a = 2020-13-01"},
		{"bad_date_leap", "a = 2021-02-29"},
		{"bad_time_hour", "a = 24:00:00"},
		{"bad_time_no_seconds", "a = 12:30"},
		{"bad_tz_offset", "a = 2020-01-01T00:00:00+25:00"},
		{"two_spaces_datetime", "a = 2020-01-01  12:00:00"},
		{"inline_table_newline", "a = {\nb = 1}"},
		{"inline_table_trailing_comma", "a = {b = 1,}"},
		{"inline_table_dup_key", "a = {b = 1, b = 2}"},
		{"array_leading_comma", "a = [, 1]"},
		{"two_statements_same_line", "a = 1 b = 2"},
		{"duplicate_key", "a = 1\na = 2"},
		{"duplicate_table", "[a]\nx = 1\n[a]\ny = 2"},
		{"redefine_dotted_as_table", "a.b = 1\n[a]\nc = 2"},
		{"extend_explicit_table_via_dotted", "[a.b]\nx = 1\n[a]\nb.y = 2"},
		{"extend_inline_table_via_dotted", "a = {b = 1}\na.c = 2"},
		{"extend_inline_table_via_header", "a = {b = 1}\n[a.c]\nd = 2"},
		{"extend_inline_table_nested_dotted", "a = {b.c = 1}\n[a.b.d]\ne = 2"},
		{"redefine_static_array_as_aot", "a = []\n[[a]]\nb = 1"},
		{"redefine_aot_as_table", "[[a]]\nb = 1\n[a]\nc = 2"},
		{"redefine_scalar_as_table", "a = 1\n[a]\nb = 2"},
		{"unterminated_header", "[a\nb = 1"},
		{"unterminated_array", "a = [1, 2"},
		{"deep_nesting", "a = " + strings.Repeat("[", 1005) + strings.Repeat("]", 1005)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var m map[string]any
			if _, err := Decode(tc.input, &m); err == nil {
				t.Fatalf("expected error for %s (%q), got %#v", tc.name, tc.input, m)
			}
		})
	}
}

func TestDecodeAndEncodeTargetValidation(t *testing.T) {
	if _, err := Decode("a = 1", nil); err == nil {
		t.Fatal("expected error for nil target")
	}
	var m map[string]any
	if _, err := Decode("a = 1", m); err == nil {
		t.Fatal("expected error for non-pointer target")
	}
	var nilPtr *map[string]any
	if _, err := Decode("a = 1", nilPtr); err == nil {
		t.Fatal("expected error for nil pointer target")
	}
	var s struct{ N int }
	if _, err := Decode("n = 1.5", &s); err == nil {
		t.Fatal("expected error decoding float into int")
	}
	var u struct{ N uint8 }
	if _, err := Decode("n = -1", &u); err == nil {
		t.Fatal("expected error decoding negative int into uint8")
	}
	if _, err := Decode("n = 256", &u); err == nil {
		t.Fatal("expected error decoding 256 into uint8")
	}

	var buf bytes.Buffer
	if err := NewEncoder(&buf).Encode("not a table"); err == nil {
		t.Fatal("expected error encoding top-level scalar")
	}
	if err := NewEncoder(&buf).Encode(map[string]any{"x": "\xff"}); err == nil {
		t.Fatal("expected error encoding invalid UTF-8 string")
	}
	if err := NewEncoder(&buf).Encode(map[string]any{"u": uint64(math.MaxUint64)}); err == nil {
		t.Fatal("expected error encoding uint64 overflow")
	}
}

func TestUTF8BOMAndNonLeakingScalarErrors(t *testing.T) {
	var doc map[string]any
	if _, err := Decode("\uFEFF[section]\nkey = \"val\uFEFFue\"\n", &doc); err != nil {
		t.Fatalf("Decode with leading UTF-8 BOM failed: %v", err)
	}
	sec, ok := doc["section"].(map[string]any)
	if !ok || sec["key"] != "val\uFEFFue" {
		t.Fatalf("unexpected BOM decode result: %#v", doc)
	}
	if _, err := Decode("\uFEFF\uFEFFa = 1\n", &doc); err == nil {
		t.Fatal("expected error for double leading BOM")
	}

	secretCases := []struct {
		name  string
		input string
		leak  string
	}{
		{"float_like_secret", "api_key = sk-super-secret-value-12345\n", "sk-super-secret-value-12345"},
		{"int_like_secret", "api_key = tok-999999-xyz\n", "tok-999999-xyz"},
		{"hex_like_secret", "api_key = 0xdead-secret-token\n", "secret-token"},
		{"datetime_like_secret", "api_key = 2026-01-01Xsecret99\n", "secret99"},
		{"time_like_secret", "api_key = 12:34:56secret99\n", "secret99"},
	}
	for _, tc := range secretCases {
		t.Run(tc.name, func(t *testing.T) {
			var out map[string]any
			_, err := Decode(tc.input, &out)
			if err == nil {
				t.Fatalf("expected parse error for %q", tc.name)
			}
			if strings.Contains(err.Error(), tc.leak) {
				t.Fatalf("parse error leaked raw scalar value: %v", err)
			}
		})
	}
}

func TestDecodeStructCaseFoldNoSilentOverwrite(t *testing.T) {
	type cfg struct {
		Timeout int `toml:"timeout"`
	}
	for _, tc := range []struct {
		name          string
		doc           string
		wantTimeout   int
		wantUndecoded []string
	}{
		{"exact_then_folded", "timeout = 30\nTIMEOUT = 9999\n", 30, []string{"TIMEOUT"}},
		{"folded_then_exact", "TIMEOUT = 9999\ntimeout = 30\n", 30, []string{"TIMEOUT"}},
		{"two_folded_no_exact", "TIMEOUT = 30\nTimeout = 9999\n", 30, []string{"Timeout"}},
		{"single_folded_allowed", "TIMEOUT = 42\n", 42, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out cfg
			md, err := Decode(tc.doc, &out)
			if err != nil {
				t.Fatalf("Decode(%s): %v", tc.name, err)
			}
			if out.Timeout != tc.wantTimeout {
				t.Fatalf("Timeout = %d, want %d", out.Timeout, tc.wantTimeout)
			}
			var gotUndec []string
			for _, k := range md.Undecoded() {
				gotUndec = append(gotUndec, k.String())
			}
			if !reflect.DeepEqual(gotUndec, tc.wantUndecoded) {
				t.Fatalf("Undecoded = %v, want %v", gotUndec, tc.wantUndecoded)
			}
		})
	}
}

func TestDecodeInlineArrayOfInlineTablesReportsUndecoded(t *testing.T) {
	type item struct {
		Name string `toml:"name"`
	}
	type doc struct {
		Items []item   `toml:"items"`
		Grid  [][]item `toml:"grid"`
	}

	var out doc
	md, err := Decode("items = [{ name = \"ok\", bogus_typo = 123 }]\ngrid = [[{ name = \"a\", nested_typo = true }]]\n", &out)
	if err != nil {
		t.Fatalf("Decode inline table array: %v", err)
	}
	if len(out.Items) != 1 || out.Items[0].Name != "ok" || len(out.Grid) != 1 || len(out.Grid[0]) != 1 || out.Grid[0][0].Name != "a" {
		t.Fatalf("unexpected decoded struct: %+v", out)
	}
	var gotUndec []string
	for _, k := range md.Undecoded() {
		gotUndec = append(gotUndec, k.String())
	}
	if !reflect.DeepEqual(gotUndec, []string{"items.bogus_typo", "grid.nested_typo"}) {
		t.Fatalf("Undecoded = %v, want [items.bogus_typo grid.nested_typo]", gotUndec)
	}

	// Decoding inline table arrays into map[string]any must still mark all keys decoded.
	var generic map[string]any
	mdMap, err := Decode("items = [{ name = \"ok\", bogus_typo = 123 }]\ngrid = [[{ name = \"a\", nested_typo = true }]]\n", &generic)
	if err != nil {
		t.Fatalf("Decode into map: %v", err)
	}
	if len(mdMap.Undecoded()) != 0 {
		t.Fatalf("expected 0 undecoded keys for map[string]any, got %v", mdMap.Undecoded())
	}
}
