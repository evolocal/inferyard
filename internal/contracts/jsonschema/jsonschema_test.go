package jsonschema

import (
	"errors"
	"math"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"
)

func mustCompile(t *testing.T, raw string) *Schema {
	t.Helper()
	doc, err := UnmarshalJSON(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("UnmarshalJSON schema failed: %v", err)
	}
	c := NewCompiler()
	c.DefaultDraft(Draft2020)
	if err := c.AddResource("urn:test:schema", doc); err != nil {
		t.Fatalf("AddResource failed: %v", err)
	}
	sch, err := c.Compile("urn:test:schema")
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	return sch
}

func mustUnmarshal(t *testing.T, raw string) any {
	t.Helper()
	doc, err := UnmarshalJSON(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("UnmarshalJSON(%s) failed: %v", raw, err)
	}
	return doc
}

func TestUnmarshalJSONStrictnessAndNumbers(t *testing.T) {
	v, err := UnmarshalJSON(strings.NewReader(`  {"n": 9007199254740993, "f": 1.0}  `))
	if err != nil {
		t.Fatalf("valid JSON rejected: %v", err)
	}
	m := v.(map[string]any)
	if num, ok := m["n"].(interface{ String() string }); !ok || num.String() != "9007199254740993" {
		t.Fatalf("expected exact json.Number, got %T (%v)", m["n"], m["n"])
	}
	if vNull, err := UnmarshalJSON(strings.NewReader("null")); err != nil || vNull != nil {
		t.Fatalf("null decode = (%v, %v), want (nil, nil)", vNull, err)
	}
	for _, bad := range []string{"", "   ", `{"a":1} 2`, `{"a":1} trailing`, `1 2`, `{`} {
		if _, err := UnmarshalJSON(strings.NewReader(bad)); err == nil {
			t.Fatalf("expected UnmarshalJSON(%q) to fail", bad)
		}
	}
}

func TestBooleanSchemas(t *testing.T) {
	trueSch := mustCompile(t, `true`)
	for _, sample := range []string{`null`, `false`, `0`, `"hi"`, `[]`, `{}`} {
		if err := trueSch.Validate(mustUnmarshal(t, sample)); err != nil {
			t.Fatalf("true schema rejected %s: %v", sample, err)
		}
	}
	falseSch := mustCompile(t, `false`)
	err := falseSch.Validate(mustUnmarshal(t, `{}`))
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("false schema err = %v, want *ValidationError", err)
	}
	if _, ok := verr.ErrorKind.(*FalseSchemaKind); !ok {
		t.Fatalf("false schema kind = %T, want *FalseSchemaKind", verr.ErrorKind)
	}
}

func TestTypesExactIntegerAndGoNumericValues(t *testing.T) {
	intSch := mustCompile(t, `{"type":"integer"}`)
	for _, valid := range []any{
		mustUnmarshal(t, `0`),
		mustUnmarshal(t, `1.0`),
		mustUnmarshal(t, `1e2`),
		mustUnmarshal(t, `999999999999999999999999999999999`),
		int(42), int64(-7), uint64(99), float64(5.0), float32(3.0),
		new(big.Int).Exp(big.NewInt(10), big.NewInt(40), nil),
		big.NewRat(6, 2),
		big.NewFloat(8),
	} {
		if err := intSch.Validate(valid); err != nil {
			t.Fatalf("integer schema rejected %T(%v): %v", valid, valid, err)
		}
	}
	for _, invalid := range []any{
		mustUnmarshal(t, `1.5`),
		mustUnmarshal(t, `"1"`),
		mustUnmarshal(t, `true`),
		mustUnmarshal(t, `null`),
		float64(1.25),
		math.NaN(),
		math.Inf(1),
		math.Inf(-1),
	} {
		if err := intSch.Validate(invalid); err == nil {
			t.Fatalf("integer schema accepted %T(%v)", invalid, invalid)
		}
	}

	multiSch := mustCompile(t, `{"type":["string","null"]}`)
	if err := multiSch.Validate("ok"); err != nil {
		t.Fatalf("string failed union type: %v", err)
	}
	if err := multiSch.Validate(nil); err != nil {
		t.Fatalf("null failed union type: %v", err)
	}
	if err := multiSch.Validate(123); err == nil {
		t.Fatal("integer accepted by [string,null]")
	}
}

func TestConstEnumAndNumericConstraints(t *testing.T) {
	constSch := mustCompile(t, `{"const":{"a":1.0,"b":[0.1,true]}}`)
	if err := constSch.Validate(map[string]any{"a": 1, "b": []any{float64(0.1), true}}); err != nil {
		t.Fatalf("const mathematical equality failed: %v", err)
	}
	if err := constSch.Validate(map[string]any{"a": true, "b": []any{0.1, true}}); err == nil {
		t.Fatal("const must not equate true with 1")
	}

	enumSch := mustCompile(t, `{"enum":[0,"ok",{"x":1}]}`)
	if err := enumSch.Validate(mustUnmarshal(t, `-0.0`)); err != nil {
		t.Fatalf("-0.0 should match enum 0: %v", err)
	}
	if err := enumSch.Validate(false); err == nil {
		t.Fatal("false should not match enum 0")
	}

	numSch := mustCompile(t, `{"type":"number","minimum":0,"maximum":10,"exclusiveMinimum":0,"exclusiveMaximum":10,"multipleOf":0.1}`)
	for _, okVal := range []any{mustUnmarshal(t, `0.3`), float64(0.3), mustUnmarshal(t, `9.9`)} {
		if err := numSch.Validate(okVal); err != nil {
			t.Fatalf("valid multipleOf %T(%v) rejected: %v", okVal, okVal, err)
		}
	}
	for _, badVal := range []any{mustUnmarshal(t, `0`), mustUnmarshal(t, `10`), mustUnmarshal(t, `0.35`), mustUnmarshal(t, `-0.1`)} {
		if err := numSch.Validate(badVal); err == nil {
			t.Fatalf("out-of-bounds/non-multiple %v accepted", badVal)
		}
	}
}

func TestStringUnicodeRunesAndPattern(t *testing.T) {
	sch := mustCompile(t, `{"type":"string","minLength":2,"maxLength":3,"pattern":"^[\\p{Han}a-z🚀]+$"}`)
	for _, valid := range []string{"中文", "中文a", "🚀a"} {
		if err := sch.Validate(valid); err != nil {
			t.Fatalf("valid Unicode string %q rejected: %v", valid, err)
		}
	}
	for _, invalid := range []string{"中", "中文ab", "12"} {
		if err := sch.Validate(invalid); err == nil {
			t.Fatalf("invalid Unicode string %q accepted", invalid)
		}
	}
}

func TestArrayKeywordsAndContains(t *testing.T) {
	tupleSch := mustCompile(t, `{
		"type": "array",
		"minItems": 2,
		"maxItems": 4,
		"uniqueItems": true,
		"prefixItems": [{"type":"string"}, {"type":"integer"}],
		"items": {"type":"boolean"}
	}`)
	if err := tupleSch.Validate(mustUnmarshal(t, `["a", 1, true]`)); err != nil {
		t.Fatalf("valid tuple array rejected: %v", err)
	}
	if err := tupleSch.Validate(mustUnmarshal(t, `["a", 1, true, true]`)); err == nil {
		t.Fatal("duplicate items should fail uniqueItems")
	}
	if err := tupleSch.Validate(mustUnmarshal(t, `["a", 1, "bad"]`)); err == nil {
		t.Fatal("items after prefixItems should reject string")
	}

	uniqSch := mustCompile(t, `{"type":"array","uniqueItems":true}`)
	if err := uniqSch.Validate(mustUnmarshal(t, `[1, 1.0]`)); err == nil {
		t.Fatal("1 and 1.0 must be considered duplicates")
	}
	if err := uniqSch.Validate(mustUnmarshal(t, `[{"a":1,"b":2}, {"b":2,"a":1}]`)); err == nil {
		t.Fatal("deeply equal objects must be considered duplicates")
	}
	if err := uniqSch.Validate(mustUnmarshal(t, `[true, 1, "1"]`)); err != nil {
		t.Fatalf("distinct JSON types should be unique: %v", err)
	}

	containsSch := mustCompile(t, `{"type":"array","contains":{"type":"integer","minimum":10},"minContains":2,"maxContains":3}`)
	if err := containsSch.Validate(mustUnmarshal(t, `[1, 10, 20, "x"]`)); err != nil {
		t.Fatalf("valid contains rejected: %v", err)
	}
	if err := containsSch.Validate(mustUnmarshal(t, `[10]`)); err == nil {
		t.Fatal("fewer than minContains should fail")
	}
	if err := containsSch.Validate(mustUnmarshal(t, `[10, 11, 12, 13]`)); err == nil {
		t.Fatal("more than maxContains should fail")
	}

	zeroContains := mustCompile(t, `{"type":"array","contains":{"type":"integer"},"minContains":0,"maxContains":1}`)
	if err := zeroContains.Validate(mustUnmarshal(t, `["a","b"]`)); err != nil {
		t.Fatalf("minContains=0 should allow zero matches: %v", err)
	}
}

func TestObjectKeywordsCombinatorsAndUnevaluated(t *testing.T) {
	sch := mustCompile(t, `{
		"type": "object",
		"minProperties": 1,
		"maxProperties": 5,
		"required": ["id"],
		"properties": {"id": {"type": "string"}},
		"patternProperties": {"^x_": {"type": "integer"}},
		"additionalProperties": false,
		"propertyNames": {"pattern": "^[a-z_]+$"},
		"dependentRequired": {"x_a": ["x_b"]},
		"dependentSchemas": {"x_b": {"required": ["x_a"]}}
	}`)
	if err := sch.Validate(mustUnmarshal(t, `{"id":"ok","x_a":1,"x_b":2}`)); err != nil {
		t.Fatalf("valid object rejected: %v", err)
	}
	if err := sch.Validate(mustUnmarshal(t, `{"id":"ok","x_a":1}`)); err == nil {
		t.Fatal("missing dependentRequired x_b should fail")
	}
	if err := sch.Validate(mustUnmarshal(t, `{"id":"ok","x_b":2}`)); err == nil {
		t.Fatal("missing dependentSchemas required x_a should fail")
	}
	if err := sch.Validate(mustUnmarshal(t, `{"id":"ok","BAD":1}`)); err == nil {
		t.Fatal("bad propertyNames and additionalProperties should fail")
	}

	condSch := mustCompile(t, `{
		"allOf": [
			{"if": {"properties": {"mode": {"const": "a"}}, "required": ["mode"]}, "then": {"required": ["x"]}, "else": {"required": ["y"]}}
		],
		"anyOf": [{"required": ["x"]}, {"required": ["y"]}],
		"oneOf": [
			{"properties": {"kind": {"const": 1}}, "required": ["kind"]},
			{"properties": {"kind": {"const": 2}}, "required": ["kind"]}
		],
		"not": {"properties": {"forbidden": {"const": true}}, "required": ["forbidden"]}
	}`)
	if err := condSch.Validate(mustUnmarshal(t, `{"mode":"a","x":1,"kind":1}`)); err != nil {
		t.Fatalf("valid conditional doc rejected: %v", err)
	}
	if err := condSch.Validate(mustUnmarshal(t, `{"mode":"b","y":1,"kind":2}`)); err != nil {
		t.Fatalf("valid else doc rejected: %v", err)
	}
	if err := condSch.Validate(mustUnmarshal(t, `{"mode":"a","y":1,"kind":1}`)); err == nil {
		t.Fatal("missing then-required x should fail")
	}
	if err := condSch.Validate(mustUnmarshal(t, `{"mode":"a","x":1,"kind":1,"forbidden":true}`)); err == nil {
		t.Fatal("not keyword should reject forbidden=true")
	}

	oneOfMulti := mustCompile(t, `{"oneOf":[{"type":"integer"},{"minimum":0}]}`)
	err := oneOfMulti.Validate(mustUnmarshal(t, `5`))
	var verr *ValidationError
	if !errors.As(err, &verr) || len(verr.Causes) != 1 {
		t.Fatalf("expected oneOf multiple match error, got %v", err)
	}
	if okKind, ok := verr.Causes[0].ErrorKind.(*OneOfKind); !ok || !slices.Equal(okKind.Subschemas, []int{0, 1}) {
		t.Fatalf("expected OneOfKind{Subschemas:[0,1]}, got %#v", verr.Causes[0].ErrorKind)
	}

	unevalSch := mustCompile(t, `{
		"allOf": [{"properties": {"a": {"type": "string"}}}],
		"unevaluatedProperties": false
	}`)
	if err := unevalSch.Validate(mustUnmarshal(t, `{"a":"ok"}`)); err != nil {
		t.Fatalf("evaluated property a rejected: %v", err)
	}
	if err := unevalSch.Validate(mustUnmarshal(t, `{"a":"ok","extra":1}`)); err == nil {
		t.Fatal("unevaluated property extra should fail")
	}
}

func TestDeterministicErrorsBasicOutputAndConcurrency(t *testing.T) {
	sch := mustCompile(t, `{
		"type": "object",
		"required": ["zeta", "alpha"],
		"properties": {
			"cpu/load": {"type": "number"},
			"mem~peak": {"type": "integer"}
		},
		"additionalProperties": false
	}`)
	doc := mustUnmarshal(t, `{"cpu/load":"bad","mem~peak":1.5,"z_extra":1,"a_extra":2}`)

	firstErr := sch.Validate(doc)
	if firstErr == nil {
		t.Fatal("expected validation failure")
	}
	ve := firstErr.(*ValidationError)
	basic := ve.BasicOutput()
	if basic.Valid || len(basic.Errors) < 4 {
		t.Fatalf("unexpected BasicOutput: %+v", basic)
	}
	locs := make([]string, 0, len(basic.Errors))
	for _, u := range basic.Errors {
		if u.KeywordLocation == "" || u.Error == nil || u.Error.String() == "" {
			t.Fatalf("invalid BasicOutput unit: %+v", u)
		}
		locs = append(locs, u.InstanceLocation)
	}
	if !slices.Contains(locs, "/cpu~1load") || !slices.Contains(locs, "/mem~0peak") {
		t.Fatalf("expected escaped JSON pointer instance locations, got %v", locs)
	}

	wantMsg := firstErr.Error()
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				got := sch.Validate(doc)
				if got == nil || got.Error() != wantMsg {
					t.Errorf("non-deterministic error:\ngot:  %v\nwant: %s", got, wantMsg)
				}
			}
		}()
	}
	wg.Wait()
}
