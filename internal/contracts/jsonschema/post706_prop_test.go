package jsonschema

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func compilePropSchema(t *rapid.T, url string, doc map[string]any) *Schema {
	c := NewCompiler()
	if err := c.AddResource(url, doc); err != nil {
		t.Fatalf("AddResource(%s): %v", url, err)
	}
	sch, err := c.Compile(url)
	if err != nil {
		t.Fatalf("Compile(%s): %v", url, err)
	}
	return sch
}

func TestPropG31Draft04AndModernNumericBounds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		bound := rapid.IntRange(-500, 500).Draw(t, "bound")
		delta := rapid.SampledFrom([]float64{-10, -1, -0.5, -0.001, 0, 0.001, 0.5, 1, 10}).Draw(t, "delta")
		val := float64(bound) + delta
		exMinBool := rapid.Bool().Draw(t, "ex_min_bool")
		exMaxBool := rapid.Bool().Draw(t, "ex_max_bool")

		d4MinDoc := map[string]any{
			"$schema":          "http://json-schema.org/draft-04/schema#",
			"type":             "number",
			"minimum":          json.Number(strconv.Itoa(bound)),
			"exclusiveMinimum": exMinBool,
		}
		d4Min := compilePropSchema(t, "urn:prop:d4min", d4MinDoc)
		errMin := d4Min.Validate(val)
		wantMinOK := (exMinBool && val > float64(bound)) || (!exMinBool && val >= float64(bound))
		if wantMinOK && errMin != nil {
			t.Fatalf("Draft-04 min=%d ex=%v rejected %v: %v", bound, exMinBool, val, errMin)
		}
		if !wantMinOK && errMin == nil {
			t.Fatalf("Draft-04 min=%d ex=%v accepted %v", bound, exMinBool, val)
		}

		d4MaxDoc := map[string]any{
			"$schema":          "http://json-schema.org/draft-04/schema#",
			"type":             "number",
			"maximum":          json.Number(strconv.Itoa(bound)),
			"exclusiveMaximum": exMaxBool,
		}
		d4Max := compilePropSchema(t, "urn:prop:d4max", d4MaxDoc)
		errMax := d4Max.Validate(val)
		wantMaxOK := (exMaxBool && val < float64(bound)) || (!exMaxBool && val <= float64(bound))
		if wantMaxOK && errMax != nil {
			t.Fatalf("Draft-04 max=%d ex=%v rejected %v: %v", bound, exMaxBool, val, errMax)
		}
		if !wantMaxOK && errMax == nil {
			t.Fatalf("Draft-04 max=%d ex=%v accepted %v", bound, exMaxBool, val)
		}

		for _, badDoc := range []map[string]any{
			{"$schema": "http://json-schema.org/draft-04/schema#", "exclusiveMinimum": exMinBool},
			{"$schema": "http://json-schema.org/draft-04/schema#", "exclusiveMaximum": exMaxBool},
			{"$schema": "http://json-schema.org/draft-04/schema#", "minimum": bound, "exclusiveMinimum": bound},
			{"$schema": "http://json-schema.org/draft-07/schema#", "minimum": bound, "exclusiveMinimum": true},
			{"$schema": "https://json-schema.org/draft/2020-12/schema", "maximum": bound, "exclusiveMaximum": true},
		} {
			c := NewCompiler()
			if err := c.AddResource("urn:prop:bad", badDoc); err == nil {
				if _, cErr := c.Compile("urn:prop:bad"); cErr == nil {
					t.Fatalf("invalid exclusive bound schema unexpectedly compiled: %#v", badDoc)
				}
			}
		}

		modernURI := rapid.SampledFrom([]string{
			"http://json-schema.org/draft-07/schema#",
			"https://json-schema.org/draft/2020-12/schema",
		}).Draw(t, "modern_uri")
		modernSch := compilePropSchema(t, "urn:prop:modern", map[string]any{
			"$schema":          modernURI,
			"type":             "number",
			"exclusiveMinimum": json.Number(strconv.Itoa(bound)),
		})
		mErr := modernSch.Validate(val)
		if (val > float64(bound)) != (mErr == nil) {
			t.Fatalf("%s exclusiveMinimum=%d val=%v err=%v", modernURI, bound, val, mErr)
		}
	})
}

func TestPropG31ExactIntegerAndNonFiniteRejection(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		schemaURI := rapid.SampledFrom([]string{
			"http://json-schema.org/draft-04/schema#",
			"http://json-schema.org/draft-07/schema#",
			"https://json-schema.org/draft/2020-12/schema",
		}).Draw(t, "draft_uri")
		intSch := compilePropSchema(t, "urn:prop:int", map[string]any{
			"$schema": schemaURI,
			"type":    "integer",
		})
		numSch := compilePropSchema(t, "urn:prop:num", map[string]any{
			"$schema": schemaURI,
			"type":    "number",
		})

		iv := rapid.Int64Range(-1000000, 1000000).Draw(t, "iv")
		validInts := []any{
			iv,
			int(iv),
			float64(iv),
			json.Number(strconv.FormatInt(iv, 10)),
			json.Number(strconv.FormatInt(iv, 10) + ".0"),
			json.Number(strconv.FormatInt(iv, 10) + "e2"),
		}
		for _, v := range validInts {
			if err := intSch.Validate(v); err != nil {
				t.Fatalf("integer schema (%s) rejected exact integer %T(%v): %v", schemaURI, v, v, err)
			}
			if err := numSch.Validate(v); err != nil {
				t.Fatalf("number schema (%s) rejected exact integer %T(%v): %v", schemaURI, v, v, err)
			}
		}

		fracPart := rapid.IntRange(1, 999).Draw(t, "frac")
		fracNum := json.Number(fmt.Sprintf("%d.%03d", iv, fracPart))
		fracFloat := float64(iv) + float64(fracPart)/1000.0
		for _, fv := range []any{fracNum, fracFloat} {
			if err := intSch.Validate(fv); err == nil {
				t.Fatalf("integer schema (%s) accepted fractional value %T(%v)", schemaURI, fv, fv)
			}
			if err := numSch.Validate(fv); err != nil {
				t.Fatalf("number schema (%s) rejected finite fractional %T(%v): %v", schemaURI, fv, fv, err)
			}
		}

		nonFinite := rapid.SampledFrom([]any{
			math.NaN(),
			math.Inf(1),
			math.Inf(-1),
			float32(math.NaN()),
			float32(math.Inf(1)),
			json.Number("NaN"),
			json.Number("Infinity"),
			json.Number("01"),
			json.Number("1e999999"),
			json.Number(""),
		}).Draw(t, "nonfinite")
		if err := intSch.Validate(nonFinite); err == nil {
			t.Fatalf("integer schema (%s) accepted non-finite/invalid value %#v", schemaURI, nonFinite)
		}
		if err := numSch.Validate(nonFinite); err == nil {
			t.Fatalf("number schema (%s) accepted non-finite/invalid value %#v", schemaURI, nonFinite)
		}
	})
}

func TestPropG31DynamicRefLegacyDraftAndBasicOutput(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		anchor := rapid.StringMatching(`[a-z][a-z0-9_]{1,8}`).Draw(t, "anchor")
		minTagLen := rapid.IntRange(1, 5).Draw(t, "min_tag_len")
		c := NewCompiler()
		baseDoc := map[string]any{
			"$schema":        "https://json-schema.org/draft/2020-12/schema",
			"$id":            "urn:prop:dyn:base",
			"$dynamicAnchor": anchor,
			"type":           "object",
			"properties": map[string]any{
				"child": map[string]any{"$dynamicRef": "#" + anchor},
			},
		}
		extDoc := map[string]any{
			"$schema":        "https://json-schema.org/draft/2020-12/schema",
			"$id":            "urn:prop:dyn:ext",
			"$dynamicAnchor": anchor,
			"$ref":           "urn:prop:dyn:base",
			"properties": map[string]any{
				"tag": map[string]any{"type": "string", "minLength": minTagLen},
			},
			"required": []any{"tag"},
		}
		if err := c.AddResource("urn:prop:dyn:base", baseDoc); err != nil {
			t.Fatalf("AddResource base: %v", err)
		}
		if err := c.AddResource("urn:prop:dyn:ext", extDoc); err != nil {
			t.Fatalf("AddResource ext: %v", err)
		}
		extSch, err := c.Compile("urn:prop:dyn:ext")
		if err != nil {
			t.Fatalf("Compile ext: %v", err)
		}

		depth := rapid.IntRange(1, 4).Draw(t, "depth")
		corruptAt := rapid.IntRange(-1, depth).Draw(t, "corrupt_at")
		validTag := strings.Repeat("a", minTagLen)
		var buildNode func(d int) map[string]any
		buildNode = func(d int) map[string]any {
			node := map[string]any{}
			if d != corruptAt {
				node["tag"] = validTag
			}
			if d < depth {
				node["child"] = buildNode(d + 1)
			}
			return node
		}
		tree := buildNode(0)
		vErr := extSch.Validate(tree)
		if corruptAt < 0 {
			if vErr != nil {
				t.Fatalf("valid dynamic-ref tree depth=%d rejected: %v", depth, vErr)
			}
		} else {
			if vErr == nil {
				t.Fatalf("corrupted dynamic-ref tree depth=%d corruptAt=%d accepted", depth, corruptAt)
			}
			var ve *ValidationError
			if !errors.As(vErr, &ve) {
				t.Fatalf("expected *ValidationError, got %T", vErr)
			}
			basic := ve.BasicOutput()
			if basic.Valid || len(basic.Errors) == 0 {
				t.Fatalf("unexpected BasicOutput: %+v", basic)
			}
			wantInstLoc := strings.Repeat("/child", corruptAt)
			foundExpected := false
			for _, u := range basic.Errors {
				if u.Valid {
					t.Fatalf("BasicOutput error unit marked valid: %+v", u)
				}
				if u.Error == nil || strings.Contains(u.Error.Message, "doesn't validate with") {
					t.Fatalf("BasicOutput leaked schema wrapper unit: %+v", u)
				}
				if u.InstanceLocation == wantInstLoc {
					foundExpected = true
					if corruptAt > 0 && !strings.HasPrefix(u.AbsoluteKeywordLocation, "urn:prop:dyn:ext#") {
						t.Fatalf("expected AbsoluteKeywordLocation under urn:prop:dyn:ext#, got %q", u.AbsoluteKeywordLocation)
					}
				}
			}
			if !foundExpected {
				t.Fatalf("BasicOutput missing failure at %q: %+v", wantInstLoc, basic.Errors)
			}
			rawJSON, err := json.Marshal(basic)
			if err != nil {
				t.Fatalf("json.Marshal(BasicOutput): %v", err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(rawJSON, &decoded); err != nil {
				t.Fatalf("json.Unmarshal(BasicOutput): %v", err)
			}
			units, _ := decoded["errors"].([]any)
			for _, item := range units {
				m, _ := item.(map[string]any)
				if _, isStr := m["error"].(string); !isStr {
					t.Fatalf("BasicOutput unit error must serialize as string, got %T (%s)", m["error"], string(rawJSON))
				}
				if _, hasLower := m["absoluteKeywordLocation"]; hasLower {
					t.Fatalf("BasicOutput used lowercase absoluteKeywordLocation: %s", string(rawJSON))
				}
			}
		}

		n := rapid.IntRange(-20, 20).Draw(t, "d7_n")
		d7Doc := map[string]any{
			"$schema": "http://json-schema.org/draft-07/schema#",
			"definitions": map[string]any{
				"num": map[string]any{"type": "integer"},
			},
			"$ref":    "#/definitions/num",
			"minimum": 1000,
		}
		d7Sch := compilePropSchema(t, "urn:prop:d7ref", d7Doc)
		if err := d7Sch.Validate(n); err != nil {
			t.Fatalf("Draft-07 $ref should ignore sibling minimum, got %v for %d", err, n)
		}

		d20Doc := map[string]any{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"$defs": map[string]any{
				"num": map[string]any{"type": "integer"},
			},
			"$ref":    "#/$defs/num",
			"minimum": 1000,
		}
		d20Sch := compilePropSchema(t, "urn:prop:d20ref", d20Doc)
		if err := d20Sch.Validate(n); err == nil {
			t.Fatalf("Draft 2020-12 $ref must enforce sibling minimum=1000 for %d", n)
		}
	})
}
