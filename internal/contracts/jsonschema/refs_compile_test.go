package jsonschema

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type mapLoader map[string]any

func (m mapLoader) Load(u string) (any, error) {
	if doc, ok := m[u]; ok {
		return doc, nil
	}
	return nil, fmt.Errorf("blocked external resource %s", u)
}

func TestRefsDefsAnchorsPointerEscapingAndSiblings(t *testing.T) {
	sch := mustCompile(t, `{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id": "urn:test:refs",
		"type": "object",
		"properties": {
			"slash": {"$ref": "#/$defs/a~1b"},
			"tilde": {"$ref": "#/$defs/c~0d"},
			"tildeOne": {"$ref": "#/$defs/e~01f"},
			"space": {"$ref": "#/$defs/with%20space"},
			"anchored": {"$ref": "#posInt"},
			"bounded": {"$ref": "#posInt", "maximum": 10}
		},
		"$defs": {
			"a/b": {"type": "string"},
			"c~d": {"type": "boolean"},
			"e~1f": {"type": "null"},
			"with space": {"type": "integer"},
			"num": {"$anchor": "posInt", "type": "integer", "minimum": 1}
		}
	}`)
	valid := mustUnmarshal(t, `{"slash":"x","tilde":true,"tildeOne":null,"space":7,"anchored":99,"bounded":10}`)
	if err := sch.Validate(valid); err != nil {
		t.Fatalf("valid refs doc rejected: %v", err)
	}
	if err := sch.Validate(mustUnmarshal(t, `{"bounded":11}`)); err == nil {
		t.Fatal("Draft 2020-12 sibling maximum alongside $ref should reject 11")
	}
	if err := sch.Validate(mustUnmarshal(t, `{"anchored":0}`)); err == nil {
		t.Fatal("$anchor minimum should reject 0")
	}
}

func TestCrossDocumentRefsEmbeddedIDAndLoader(t *testing.T) {
	commonDoc := mustUnmarshal(t, `{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id": "https://example.com/schemas/common.json",
		"$defs": {
			"nonEmpty": {"type": "string", "minLength": 1}
		}
	}`)
	mainDoc := mustUnmarshal(t, `{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id": "https://example.com/schemas/main.json",
		"type": "object",
		"properties": {
			"name": {"$ref": "common.json#/$defs/nonEmpty"},
			"sub": {
				"$id": "https://example.com/schemas/sub.json",
				"$defs": {"code": {"type": "integer", "minimum": 100}},
				"properties": {"code": {"$ref": "#/$defs/code"}},
				"required": ["code"]
			}
		},
		"required": ["name", "sub"]
	}`)
	c := NewCompiler()
	if err := c.AddResource("https://example.com/schemas/common.json", commonDoc); err != nil {
		t.Fatal(err)
	}
	if err := c.AddResource("https://example.com/schemas/main.json", mainDoc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile("https://example.com/schemas/main.json")
	if err != nil {
		t.Fatalf("cross-doc compile failed: %v", err)
	}
	if err := sch.Validate(mustUnmarshal(t, `{"name":"ok","sub":{"code":200}}`)); err != nil {
		t.Fatalf("valid cross-doc instance rejected: %v", err)
	}
	if err := sch.Validate(mustUnmarshal(t, `{"name":"","sub":{"code":200}}`)); err == nil {
		t.Fatal("empty name should fail cross-doc ref")
	}
	if err := sch.Validate(mustUnmarshal(t, `{"name":"ok","sub":{"code":50}}`)); err == nil {
		t.Fatal("sub.code=50 should fail embedded $id local ref")
	}

	c2 := NewCompiler()
	c2.UseLoader(mapLoader{"https://example.com/schemas/common.json": commonDoc})
	if err := c2.AddResource("https://example.com/schemas/main.json", mainDoc); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Compile("https://example.com/schemas/main.json"); err != nil {
		t.Fatalf("loader-backed compile failed: %v", err)
	}

	c3 := NewCompiler()
	if err := c3.AddResource("https://example.com/schemas/main.json", mainDoc); err != nil {
		t.Fatal(err)
	}
	if _, err := c3.Compile("https://example.com/schemas/main.json"); err == nil {
		t.Fatal("expected missing external resource to fail without loader")
	}
}

func TestRecursiveAndCyclicRefs(t *testing.T) {
	treeSch := mustCompile(t, `{
		"$id": "urn:test:tree",
		"type": "object",
		"required": ["val"],
		"properties": {
			"val": {"type": "integer"},
			"next": {"$ref": "#"}
		},
		"additionalProperties": false
	}`)
	if err := treeSch.Validate(mustUnmarshal(t, `{"val":1,"next":{"val":2,"next":{"val":3}}}`)); err != nil {
		t.Fatalf("valid recursive tree rejected: %v", err)
	}
	if err := treeSch.Validate(mustUnmarshal(t, `{"val":1,"next":{"val":"bad"}}`)); err == nil {
		t.Fatal("invalid nested recursive node should fail")
	}

	for name, badCycle := range map[string]string{
		"direct_self": `{"$ref":"#"}`,
		"mutual":      `{"$ref":"#/$defs/a","$defs":{"a":{"$ref":"#/$defs/b"},"b":{"$ref":"#/$defs/a"}}}`,
	} {
		doc := mustUnmarshal(t, badCycle)
		c := NewCompiler()
		_ = c.AddResource("urn:test:"+name, doc)
		if _, err := c.Compile("urn:test:" + name); err == nil {
			t.Fatalf("%s: expected direct ref cycle to fail compile", name)
		}
	}

	indirectCycle := mustCompile(t, `{"anyOf":[{"$ref":"#"}]}`)
	err := indirectCycle.Validate(mustUnmarshal(t, `123`))
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("indirect cycle should fail cleanly without stack overflow, got %v", err)
	}
	foundCycle := false
	for _, leaf := range verr.leafErrors() {
		if _, ok := leaf.ErrorKind.(*RefCycleKind); ok {
			foundCycle = true
		}
	}
	if !foundCycle {
		t.Fatalf("expected RefCycleKind in leaf errors, got %v", err)
	}
}

func TestDraft07CompatibilityAndInvalidSchemasRejectedAtCompile(t *testing.T) {
	draft07 := mustCompile(t, `{
		"$schema": "http://json-schema.org/draft-07/schema#",
		"type": "object",
		"properties": {
			"tuple": {"type": "array", "items": [{"type": "string"}], "additionalItems": {"type": "integer"}}
		},
		"dependencies": {
			"a": ["b"],
			"c": {"required": ["d"]}
		}
	}`)
	if err := draft07.Validate(mustUnmarshal(t, `{"tuple":["hi", 1, 2],"a":1,"b":2,"c":3,"d":4}`)); err != nil {
		t.Fatalf("valid draft-07 doc rejected: %v", err)
	}
	if err := draft07.Validate(mustUnmarshal(t, `{"tuple":["hi", "bad"]}`)); err == nil {
		t.Fatal("draft-07 additionalItems should reject string")
	}
	if err := draft07.Validate(mustUnmarshal(t, `{"a":1}`)); err == nil {
		t.Fatal("draft-07 dependencies should require b")
	}

	invalidSchemas := map[string]string{
		"bad_schema_uri":      `{"$schema":"https://example.com/unknown-draft"}`,
		"bad_type":            `{"type":"bogus"}`,
		"empty_type_array":    `{"type":[]}`,
		"dup_type_array":      `{"type":["string","string"]}`,
		"bad_minimum":         `{"minimum":"nope"}`,
		"zero_multipleOf":     `{"multipleOf":0}`,
		"neg_multipleOf":      `{"multipleOf":-2}`,
		"neg_minLength":       `{"minLength":-1}`,
		"frac_minItems":       `{"minItems":1.5}`,
		"neg_minProperties":   `{"minProperties":-3}`,
		"bad_pattern":         `{"pattern":"[unclosed"}`,
		"bad_patternProps":    `{"patternProperties":{"(bad":{"type":"string"}}}`,
		"non_obj_properties":  `{"properties":["a"]}`,
		"non_array_enum":      `{"enum":"a"}`,
		"empty_allOf":         `{"allOf":[]}`,
		"empty_oneOf":         `{"oneOf":[]}`,
		"empty_prefixItems":   `{"prefixItems":[]}`,
		"draft2020_arr_items": `{"$schema":"https://json-schema.org/draft/2020-12/schema","items":[{"type":"string"}]}`,
		"unresolved_ref":      `{"$ref":"#/$defs/missing"}`,
		"bad_pointer_escape":  `{"$ref":"#/$defs/a~2b"}`,
		"non_bool_unique":     `{"uniqueItems":"yes"}`,
		"bad_dependentReq":    `{"dependentRequired":{"a":"b"}}`,
		"dup_required":        `{"required":["a","a"]}`,
		"bad_def_subschema":  `{"$defs":{"broken":{"type":"not-a-type"}}}`,
		"non_string_title":   `{"title":123}`,
		"bad_content_media":  `{"contentMediaType":3}`,
		"bad_content_enc":    `{"contentEncoding":true}`,
		"bad_content_schema": `{"contentSchema":42}`,
		"bad_vocabulary":     `{"$vocabulary":{"https://example.com/v":"yes"}}`,
		"bad_dynamic_anchor": `{"$dynamicAnchor":"9bad"}`,
		"draft4_exmin_alone": `{"$schema":"http://json-schema.org/draft-04/schema#","exclusiveMinimum":true}`,
		"draft4_exmax_alone": `{"$schema":"http://json-schema.org/draft-04/schema#","exclusiveMaximum":false}`,
	}
	for name, raw := range invalidSchemas {
		doc := mustUnmarshal(t, raw)
		c := NewCompiler()
		c.DefaultDraft(Draft2020)
		addErr := c.AddResource("urn:bad:"+name, doc)
		if addErr != nil {
			continue
		}
		if _, err := c.Compile("urn:bad:" + name); err == nil {
			t.Fatalf("invalid schema %s (%s) unexpectedly compiled", name, raw)
		}
	}

	if err := NewCompiler().AddResource("urn:bad:num", 123); err == nil || !strings.Contains(err.Error(), "object or boolean") {
		t.Fatalf("expected non-object resource rejection, got %v", err)
	}
}

func TestDynamicRefLegacyDraftsAndBasicOutputContract(t *testing.T) {
	dynSelf := mustCompile(t, `{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id": "urn:dyn:tree",
		"$dynamicAnchor": "node",
		"type": "object",
		"properties": {
			"child": {"$dynamicRef": "#node"}
		}
	}`)
	if err := dynSelf.Validate(mustUnmarshal(t, `{"child":{"child":{}}}`)); err != nil {
		t.Fatalf("valid recursive $dynamicRef rejected: %v", err)
	}
	if err := dynSelf.Validate(mustUnmarshal(t, `{"child":3}`)); err == nil {
		t.Fatal("invalid recursive $dynamicRef document accepted")
	} else {
		var dynVE *ValidationError
		if !errors.As(err, &dynVE) {
			t.Fatalf("expected ValidationError, got %v", err)
		}
		dynBasic := dynVE.BasicOutput()
		if len(dynBasic.Errors) == 0 || dynBasic.Errors[0].AbsoluteKeywordLocation != "urn:dyn:tree#/type" {
			t.Fatalf("expected canonical AbsoluteKeywordLocation urn:dyn:tree#/type, got %+v", dynBasic.Errors)
		}
	}

	recSch := mustCompile(t, `{
		"$schema": "https://json-schema.org/draft/2019-09/schema",
		"$id": "urn:rec:tree",
		"$recursiveAnchor": true,
		"type": "object",
		"properties": {"child": {"$recursiveRef": "#"}}
	}`)
	if err := recSch.Validate(mustUnmarshal(t, `{"child": 3}`)); err == nil {
		t.Fatal("invalid $recursiveRef document accepted")
	} else {
		var recVE *ValidationError
		if !errors.As(err, &recVE) {
			t.Fatalf("expected ValidationError, got %v", err)
		}
		recBasic := recVE.BasicOutput()
		if len(recBasic.Errors) == 0 || !strings.Contains(recBasic.Errors[0].KeywordLocation, "/$recursiveRef/") {
			t.Fatalf("expected /$recursiveRef/ in KeywordLocation, got %+v", recBasic.Errors)
		}
	}

	c := NewCompiler()
	if err := c.AddResource("urn:dyn:base", mustUnmarshal(t, `{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id": "urn:dyn:base",
		"$dynamicAnchor": "node",
		"type": "object",
		"properties": {"child": {"$dynamicRef": "#node"}}
	}`)); err != nil {
		t.Fatal(err)
	}
	if err := c.AddResource("urn:dyn:ext", mustUnmarshal(t, `{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id": "urn:dyn:ext",
		"$dynamicAnchor": "node",
		"$ref": "urn:dyn:base",
		"properties": {"tag": {"type": "string"}},
		"required": ["tag"]
	}`)); err != nil {
		t.Fatal(err)
	}
	extSch, err := c.Compile("urn:dyn:ext")
	if err != nil {
		t.Fatal(err)
	}
	if err := extSch.Validate(mustUnmarshal(t, `{"tag":"root","child":{"tag":"leaf"}}`)); err != nil {
		t.Fatalf("valid extended $dynamicRef rejected: %v", err)
	}
	if err := extSch.Validate(mustUnmarshal(t, `{"tag":"root","child":{}}`)); err == nil {
		t.Fatal("extended $dynamicRef failed to enforce overridden dynamic anchor")
	}

	draft2019 := mustCompile(t, `{
		"$schema": "https://json-schema.org/draft/2019-09/schema",
		"type": "object",
		"contentMediaType": "application/json",
		"x-custom-ext": 123,
		"properties": {"n": {"type": "integer", "minimum": 1}}
	}`)
	if err := draft2019.Validate(mustUnmarshal(t, `{"n":2}`)); err != nil {
		t.Fatalf("valid Draft 2019-09 doc rejected: %v", err)
	}

	draft04 := mustCompile(t, `{
		"$schema": "http://json-schema.org/draft-04/schema#",
		"type": "number",
		"minimum": 1,
		"exclusiveMinimum": true
	}`)
	if err := draft04.Validate(mustUnmarshal(t, `1`)); err == nil {
		t.Fatal("Draft-04 boolean exclusiveMinimum should reject boundary 1")
	}
	if err := draft04.Validate(mustUnmarshal(t, `2`)); err != nil {
		t.Fatalf("Draft-04 valid value rejected: %v", err)
	}

	anyOfRef := mustCompile(t, `{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id": "urn:basic:test",
		"$defs": {
			"rate": {
				"anyOf": [
					{"type": "null"},
					{"type": "number", "maximum": 1}
				]
			}
		},
		"type": "object",
		"properties": {
			"pass_rate": {"$ref": "#/$defs/rate"}
		}
	}`)
	err = anyOfRef.Validate(mustUnmarshal(t, `{"pass_rate": 2}`))
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("expected ValidationError, got %v", err)
	}
	basic := ve.BasicOutput()
	if len(basic.Errors) != 3 {
		t.Fatalf("expected 3 BasicOutput error units (anyOf + 2 branches), got %d: %+v", len(basic.Errors), basic.Errors)
	}
	foundAbs := false
	for _, u := range basic.Errors {
		if strings.Contains(u.AbsoluteKeywordLocation, "urn:basic:test#/$defs/rate") {
			foundAbs = true
		}
	}
	if !foundAbs {
		t.Fatalf("expected AbsoluteKeywordLocation pointing to #/$defs/rate, got %+v", basic.Errors)
	}
	rawBasic, err := json.Marshal(basic)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawBasic, &parsed); err != nil {
		t.Fatal(err)
	}
	errsList, _ := parsed["errors"].([]any)
	firstUnit, _ := errsList[0].(map[string]any)
	if _, isStr := firstUnit["error"].(string); !isStr {
		t.Fatalf("expected BasicOutput unit error to serialize as string, got %T (%s)", firstUnit["error"], rawBasic)
	}
	if _, hasUpperAbs := firstUnit["AbsoluteKeywordLocation"].(string); !hasUpperAbs {
		t.Fatalf("expected JSON key AbsoluteKeywordLocation, got %s", rawBasic)
	}
}
