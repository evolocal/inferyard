package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/evidence"
)

type compiledBranch struct {
	schema     *jsonschema.Schema
	root, defs map[string]any
}

var (
	configSchemasOnce   sync.Once
	configInputBranches [3]compiledBranch
	configFullBranches  [3]compiledBranch
	configSchemasErr    error
)

func loadConfigSchemas() error {
	configSchemasOnce.Do(func() {
		raw, err := schemas.RawBytes("config_input")
		if err != nil {
			configSchemasErr = err
			return
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			configSchemasErr = fmt.Errorf("parse config_input schema: %w", err)
			return
		}
		oneOf, ok := doc["oneOf"].([]any)
		if !ok || len(oneOf) != 3 {
			configSchemasErr = errors.New("config_input schema expected 3 oneOf branches")
			return
		}
		defs, schemaMeta := asMapOrEmpty(doc["$defs"]), stringVal(doc["$schema"])
		for i := range 3 {
			bMap, ok := oneOf[i].(map[string]any)
			if !ok {
				configSchemasErr = fmt.Errorf("config_input oneOf[%d] is not an object", i)
				return
			}
			if configInputBranches[i], configSchemasErr = compileSingleBranch(schemaMeta, fmt.Sprintf("urn:inferyard:schema:config_input:%d", i), bMap, defs, false); configSchemasErr != nil {
				return
			}
			if configFullBranches[i], configSchemasErr = compileSingleBranch(schemaMeta, fmt.Sprintf("urn:inferyard:schema:config:%d", i), bMap, defs, true); configSchemasErr != nil {
				return
			}
		}
	})
	return configSchemasErr
}

func compileSingleBranch(schemaMeta, urn string, branch, defs map[string]any, requireDefaults bool) (compiledBranch, error) {
	cb, cd := deepCopyMap(branch), deepCopyMap(defs)
	if requireDefaults {
		props, req := asMapOrEmpty(cb["properties"]), toStringSlice(cb["required"])
		for section, defaults := range ConfigDefaults() {
			if !slices.Contains(req, section) {
				req = append(req, section)
			}
			if secNode, _ := props[section].(map[string]any); secNode != nil {
				target := resolveSchemaRef(secNode, cd)
				secReq := toStringSlice(target["required"])
				keys := make([]string, 0, len(defaults))
				for k := range defaults {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					if !slices.Contains(secReq, k) {
						secReq = append(secReq, k)
					}
				}
				target["required"] = stringSliceToAny(secReq)
			}
		}
		cb["required"] = stringSliceToAny(req)
	}
	if schemaMeta != "" {
		cb["$schema"] = schemaMeta
	}
	cb["$id"], cb["$defs"] = urn, cd
	encoded, err := json.Marshal(cb)
	if err != nil {
		return compiledBranch{}, err
	}
	sch, err := schemas.CompileBytes(urn, encoded)
	if err != nil {
		return compiledBranch{}, err
	}
	return compiledBranch{sch, cb, cd}, nil
}

func toStringSlice(v any) []string {
	sl, _ := asSlice(v)
	out := make([]string, 0, len(sl))
	for _, item := range sl {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func stringSliceToAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

func validateConfigSchema(kindName string, cfg map[string]any) error {
	if err := checkSchemaVer(cfg, kindName); err != nil {
		return err
	}
	if err := loadConfigSchemas(); err != nil {
		return err
	}
	idx := 0
	if IsLocalConfig(cfg) {
		idx = 2
	} else if isLabAdapter(stringVal(asMapOrEmpty(cfg["engine"])["adapter"])) {
		idx = 1
	}
	branch := configFullBranches[idx]
	if kindName == "config_input" {
		branch = configInputBranches[idx]
	}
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
	const prefix = "#/$defs/"
	for depth := 0; depth < 16 && node != nil; depth++ {
		ref, ok := node["$ref"].(string)
		if !ok || !strings.HasPrefix(ref, prefix) {
			return node
		}
		node, _ = defs[ref[len(prefix):]].(map[string]any)
	}
	return node
}

func checkStrictTypes(val any, node, defs map[string]any, loc string) error {
	if err := rejectNonJSONValue(val, loc); err != nil {
		return err
	}
	if node = resolveSchemaRef(node, defs); node == nil {
		return nil
	}
	if err := checkNodeStrictType(val, node, loc); err != nil {
		return err
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if alts, ok := node[key].([]any); ok && len(alts) > 0 {
			return checkUnionStrictTypes(val, alts, defs, loc)
		}
	}
	switch v := val.(type) {
	case map[string]any:
		props, addProps := asMapOrEmpty(node["properties"]), asMapOrEmpty(node["additionalProperties"])
		hasAdd := node["additionalProperties"] != nil
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			childLoc := fieldPath(loc, k)
			if childNode, ok := props[k].(map[string]any); ok {
				if err := checkStrictTypes(v[k], childNode, defs, childLoc); err != nil {
					return err
				}
			} else if hasAdd {
				if err := checkStrictTypes(v[k], addProps, defs, childLoc); err != nil {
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

func checkUnionStrictTypes(val any, alts []any, defs map[string]any, loc string) error {
	if val == nil {
		return nil
	}
	if m, ok := val.(map[string]any); ok {
		if kVal, hasKind := m["kind"].(string); hasKind {
			for _, rawAlt := range alts {
				alt := resolveSchemaRef(asMapOrEmpty(rawAlt), defs)
				if kp := resolveSchemaRef(asMapOrEmpty(asMapOrEmpty(alt["properties"])["kind"]), defs); kp != nil {
					if enumVals, ok := kp["enum"].([]any); ok && slices.Contains(enumVals, any(kVal)) {
						return checkStrictTypes(val, alt, defs, loc)
					}
				}
			}
		}
	}
	nonNull, intOnly := 0, 0
	var singleAlt map[string]any
	for _, rawAlt := range alts {
		if alt := resolveSchemaRef(asMapOrEmpty(rawAlt), defs); alt != nil && alt["type"] != "null" {
			nonNull, singleAlt = nonNull+1, alt
			if checkNodeStrictType(val, alt, loc) != nil {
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

func checkNodeStrictType(val any, node map[string]any, loc string) error {
	var allowed []string
	switch t := node["type"].(type) {
	case string:
		allowed = []string{t}
	case []any:
		allowed = toStringSlice(t)
	}
	if slices.Contains(allowed, "integer") && !slices.Contains(allowed, "number") {
		if _, isF := val.(float64); isF {
			return planContractErr(loc, "invalid type or non-finite number")
		}
		if _, isF32 := val.(float32); isF32 {
			return planContractErr(loc, "invalid type or non-finite number")
		}
	}
	return nil
}

func rejectNonJSONValue(val any, loc string) error {
	switch v := val.(type) {
	case nil, bool, string, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, json.Number, []string:
		return nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return planContractErr(loc, "invalid type or non-finite number")
		}
	case float32:
		if f := float64(v); math.IsNaN(f) || math.IsInf(f, 0) {
			return planContractErr(loc, "invalid type or non-finite number")
		}
	case []any:
		for i, item := range v {
			if err := rejectNonJSONValue(item, fmt.Sprintf("%s[%d]", loc, i)); err != nil {
				return err
			}
		}
	case []map[string]any:
		for i, item := range v {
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
	var verr *jsonschema.ValidationError
	if !errors.As(err, &verr) {
		return &evidence.ContractError{Field: root, Reason: "schema validation failed"}
	}
	cur := verr
	for len(cur.Causes) > 0 {
		next := cur.Causes[0]
		for _, c := range cur.Causes {
			if len(c.InstanceLocation) > len(next.InstanceLocation) {
				next = c
			}
		}
		cur = next
	}
	field := root
	for _, seg := range cur.InstanceLocation {
		if arrayIndexRe.MatchString(seg) {
			field += "[" + seg + "]"
		} else {
			field = fieldPath(field, seg)
		}
	}
	reason := "schema validation failed"
	switch k := cur.ErrorKind.(type) {
	case *kind.Required:
		if len(k.Missing) > 0 {
			m := slices.Clone(k.Missing)
			sort.Strings(m)
			field = fieldPath(field, m[0])
		}
		reason = "required field missing"
	case *kind.AdditionalProperties:
		if len(k.Properties) > 0 {
			p := slices.Clone(k.Properties)
			sort.Strings(p)
			field = fieldPath(field, p[0])
		}
		reason = "unknown field"
	case *kind.Type:
		reason = "invalid type or non-finite number"
	case *kind.Const:
		reason = "must equal the fixed contract value"
	case *kind.Enum:
		reason = "unsupported enum value"
	case *kind.Minimum:
		reason = "violates minimum"
	case *kind.Maximum:
		reason = "violates maximum"
	case *kind.ExclusiveMinimum:
		reason = "violates exclusiveMinimum"
	case *kind.ExclusiveMaximum:
		reason = "violates exclusiveMaximum"
	case *kind.MinLength:
		reason = "must not be empty"
	case *kind.MaxLength:
		reason = "string exceeds maximum length"
	case *kind.Pattern:
		reason = "invalid format"
	case *kind.MinItems:
		reason = "too few items"
	case *kind.MaxItems:
		reason = "too many items"
	case *kind.MinProperties:
		reason = "too few fields"
	case *kind.OneOf, *kind.AnyOf:
		reason = "does not match the allowed types or variants"
	}
	return &evidence.ContractError{Field: field, Reason: reason}
}

func fieldPath(prefix, key string) string {
	if fieldNameRe.MatchString(key) {
		return prefix + "." + key
	}
	return prefix + ".<unknown-field>"
}
