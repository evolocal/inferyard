package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/jsonschema"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/evidence"
)

type compiledBranch struct {
	schema     *jsonschema.Schema
	root, defs map[string]any
}

var (
	configSchemasOnce sync.Once
	configBranches    [2][3]compiledBranch
	configSchemasErr  error
	schemaKindReasons = map[reflect.Type]string{
		reflect.TypeFor[*jsonschema.TypeKind](): "invalid type or non-finite number", reflect.TypeFor[*jsonschema.ConstKind](): "must equal the fixed contract value",
		reflect.TypeFor[*jsonschema.EnumKind](): "unsupported enum value", reflect.TypeFor[*jsonschema.MinimumKind](): "violates minimum",
		reflect.TypeFor[*jsonschema.MaximumKind](): "violates maximum", reflect.TypeFor[*jsonschema.ExclusiveMinimumKind](): "violates exclusiveMinimum",
		reflect.TypeFor[*jsonschema.ExclusiveMaximumKind](): "violates exclusiveMaximum", reflect.TypeFor[*jsonschema.MinLengthKind](): "must not be empty",
		reflect.TypeFor[*jsonschema.MaxLengthKind](): "string exceeds maximum length", reflect.TypeFor[*jsonschema.PatternKind](): "invalid format",
		reflect.TypeFor[*jsonschema.MinItemsKind](): "too few items", reflect.TypeFor[*jsonschema.MaxItemsKind](): "too many items",
		reflect.TypeFor[*jsonschema.MinPropertiesKind](): "too few fields", reflect.TypeFor[*jsonschema.OneOfKind](): "does not match the allowed types or variants",
		reflect.TypeFor[*jsonschema.AnyOfKind](): "does not match the allowed types or variants",
	}
)

func loadConfigSchemas() error {
	configSchemasOnce.Do(func() { configSchemasErr = compileConfigSchemas() })
	return configSchemasErr
}

func compileConfigSchemas() error {
	raw, err := schemas.RawBytes("config_input")
	var doc map[string]any
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse config_input schema: %w", err)
	}
	oneOf, ok := doc["oneOf"].([]any)
	if !ok || len(oneOf) != 3 {
		return errors.New("config_input schema expected 3 oneOf branches")
	}
	defs, meta := mapAt(doc, "$defs"), strAt(doc, "$schema")
	addUnique := func(dst []string, items ...string) []string {
		for _, s := range items {
			if !slices.Contains(dst, s) {
				dst = append(dst, s)
			}
		}
		return dst
	}
	for i := range 3 {
		bMap, ok := oneOf[i].(map[string]any)
		if !ok {
			return fmt.Errorf("config_input oneOf[%d] is not an object", i)
		}
		for full, name := range []string{"config_input", "config"} {
			cb, cd, urn := deepCopyMap(bMap), deepCopyMap(defs), fmt.Sprintf("urn:inferyard:schema:%s:%d", name, i)
			if full == 1 {
				props, req := mapAt(cb, "properties"), toStringSlice(cb["required"])
				for section, defaults := range ConfigDefaults() {
					req = addUnique(req, section)
					if secNode, _ := props[section].(map[string]any); secNode != nil {
						t := resolveSchemaRef(secNode, cd)
						t["required"] = stringSliceToAny(addUnique(toStringSlice(t["required"]), sortedKeys(defaults)...))
					}
				}
				cb["required"] = stringSliceToAny(req)
			}
			if meta != "" {
				cb["$schema"] = meta
			}
			cb["$id"], cb["$defs"] = urn, cd
			encoded, err := json.Marshal(cb)
			if err != nil {
				return err
			}
			sch, err := schemas.CompileBytes(urn, encoded)
			if err != nil {
				return err
			}
			configBranches[full][i] = compiledBranch{sch, cb, cd}
		}
	}
	return nil
}

func toStringSlice(v any) []string {
	sl, _ := asSlice(v)
	var out []string
	for _, item := range sl {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func validateConfigSchema(kindName string, cfg map[string]any) error {
	if err := firstErr(checkSchemaVer(cfg, kindName), loadConfigSchemas()); err != nil {
		return err
	}
	idx, full := 0, 1
	if IsLocalConfig(cfg) {
		idx = 2
	} else if isLabAdapter(strAt(mapAt(cfg, "engine"), "adapter")) {
		idx = 1
	}
	if kindName == "config_input" {
		full = 0
	}
	branch := configBranches[full][idx]
	if err := checkStrictTypes(cfg, branch.root, branch.defs, kindName); err != nil {
		return err
	}
	raw, err := canonicaljson.Marshal(cfg, canonicaljson.Options{})
	if err != nil {
		return planContractErr(kindName, "invalid type or non-finite number")
	}
	normDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return planContractErr(kindName, "invalid type or non-finite number")
	}
	if err := branch.schema.Validate(normDoc); err != nil {
		return schemaErrorToContract(err, kindName)
	}
	return nil
}

func resolveSchemaRef(node, defs map[string]any) map[string]any {
	for range 16 {
		if ref, ok := strings.CutPrefix(strAt(node, "$ref"), "#/$defs/"); node == nil || !ok {
			return node
		} else {
			node, _ = defs[ref].(map[string]any)
		}
	}
	return node
}

func isFloatForIntSchema(val any, node map[string]any) bool {
	switch val.(type) {
	case float64, float32:
	default:
		return false
	}
	if s, ok := node["type"].(string); ok {
		return s == "integer"
	}
	ts := toStringSlice(node["type"])
	return slices.Contains(ts, "integer") && !slices.Contains(ts, "number")
}

func checkStrictTypes(val any, node, defs map[string]any, loc string) error {
	if err := rejectNonJSONValue(val, loc); err != nil {
		return err
	}
	if node = resolveSchemaRef(node, defs); node == nil {
		return nil
	}
	if isFloatForIntSchema(val, node) {
		return planContractErr(loc, "invalid type or non-finite number")
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		alts, ok := node[key].([]any)
		if !ok || len(alts) == 0 {
			continue
		}
		if val == nil {
			return nil
		}
		if kVal, hasKind := asMapOrEmpty(val)["kind"].(string); hasKind {
			for _, rawAlt := range alts {
				alt := resolveSchemaRef(asMapOrEmpty(rawAlt), defs)
				if kp := resolveSchemaRef(mapAt(mapAt(alt, "properties"), "kind"), defs); kp != nil {
					if enumVals, ok := kp["enum"].([]any); ok && slices.Contains(enumVals, any(kVal)) {
						return checkStrictTypes(val, alt, defs, loc)
					}
				}
			}
		}
		nonNull, intOnly, singleAlt := 0, 0, map[string]any(nil)
		for _, rawAlt := range alts {
			if alt := resolveSchemaRef(asMapOrEmpty(rawAlt), defs); alt != nil && alt["type"] != "null" {
				nonNull, singleAlt = nonNull+1, alt
				if isFloatForIntSchema(val, alt) {
					intOnly++
				}
			}
		}
		if nonNull > 0 && intOnly == nonNull {
			return planContractErr(loc, "invalid type or non-finite number")
		}
		if nonNull == 1 {
			return checkStrictTypes(val, singleAlt, defs, loc)
		}
		return nil
	}
	switch v := val.(type) {
	case map[string]any:
		props, addProps, hasAdd := mapAt(node, "properties"), mapAt(node, "additionalProperties"), node["additionalProperties"] != nil
		for _, k := range sortedKeys(v) {
			childLoc := fieldPath(loc, k)
			childNode, ok := props[k].(map[string]any)
			if !ok && hasAdd {
				childNode, ok = addProps, true
			}
			if ok {
				if err := checkStrictTypes(v[k], childNode, defs, childLoc); err != nil {
					return err
				}
			} else if err := rejectNonJSONValue(v[k], childLoc); err != nil {
				return err
			}
		}
	case []any:
		itemNode, _ := node["items"].(map[string]any)
		for i, item := range v {
			if err := checkStrictTypes(item, itemNode, defs, fmt.Sprintf("%s[%d]", loc, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func rejectNonJSONValue(val any, loc string) error {
	switch v := val.(type) {
	case nil, bool, string, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, json.Number, []string:
		return nil
	case float64, float32:
		if _, ok := asFloat64(v); !ok {
			return planContractErr(loc, "invalid type or non-finite number")
		}
	case []any, []map[string]any:
		sl, _ := asSlice(v)
		for i, item := range sl {
			if err := rejectNonJSONValue(item, fmt.Sprintf("%s[%d]", loc, i)); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, item := range v {
			if err := rejectNonJSONValue(item, fieldPath(loc, k)); err != nil {
				return err
			}
		}
	default:
		return planContractErr(loc, "invalid type or non-finite number")
	}
	return nil
}

func schemaErrorToContract(err error, root string) *evidence.ContractError {
	cur, ok := errors.AsType[*jsonschema.ValidationError](err)
	if !ok {
		return &evidence.ContractError{Field: root, Reason: "schema validation failed"}
	}
	for len(cur.Causes) > 0 {
		cur = slices.MaxFunc(cur.Causes, func(a, b *jsonschema.ValidationError) int {
			return cmp.Compare(len(a.InstanceLocation), len(b.InstanceLocation))
		})
	}
	field := root
	for _, seg := range cur.InstanceLocation {
		if arrayIndexRe.MatchString(seg) {
			field += "[" + seg + "]"
		} else {
			field = fieldPath(field, seg)
		}
	}
	switch k := cur.ErrorKind.(type) {
	case *jsonschema.RequiredKind:
		if len(k.Missing) > 0 {
			field = fieldPath(field, slices.Min(k.Missing))
		}
		return &evidence.ContractError{Field: field, Reason: "required field missing"}
	case *jsonschema.AdditionalPropertiesKind:
		if len(k.Properties) > 0 {
			field = fieldPath(field, slices.Min(k.Properties))
		}
		return &evidence.ContractError{Field: field, Reason: "unknown field"}
	}
	return &evidence.ContractError{Field: field, Reason: cmp.Or(schemaKindReasons[reflect.TypeOf(cur.ErrorKind)], "schema validation failed")}
}

func fieldPath(prefix, key string) string {
	if fieldNameRe.MatchString(key) {
		return prefix + "." + key
	}
	return prefix + ".<unknown-field>"
}
