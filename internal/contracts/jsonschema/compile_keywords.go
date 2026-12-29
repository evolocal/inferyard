package jsonschema

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

var (
	validTypes = map[string]bool{
		"null": true, "boolean": true, "object": true, "array": true,
		"number": true, "integer": true, "string": true,
	}
	anchorRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]*$`)
)

func validateAnnotationTypes(obj map[string]any, baseURL, ptr string) error {
	for _, key := range []string{"title", "description", "$comment", "format", "contentEncoding", "contentMediaType"} {
		if v, exists := obj[key]; exists {
			if _, ok := v.(string); !ok {
				return fmt.Errorf("%s at %s#%s must be a string", key, baseURL, ptr)
			}
		}
	}
	if v, exists := obj["examples"]; exists {
		if _, ok := v.([]any); !ok {
			return fmt.Errorf("examples at %s#%s must be an array", baseURL, ptr)
		}
	}
	for _, key := range []string{"readOnly", "writeOnly", "deprecated", "$recursiveAnchor"} {
		if v, exists := obj[key]; exists {
			if _, ok := v.(bool); !ok {
				return fmt.Errorf("%s at %s#%s must be a boolean", key, baseURL, ptr)
			}
		}
	}
	for _, key := range []string{"$anchor", "$dynamicAnchor"} {
		if v, exists := obj[key]; exists {
			s, ok := v.(string)
			if !ok || !anchorRe.MatchString(s) {
				return fmt.Errorf("invalid %s at %s#%s", key, baseURL, ptr)
			}
		}
	}
	if v, exists := obj["$vocabulary"]; exists {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("$vocabulary at %s#%s must be an object", baseURL, ptr)
		}
		for _, k := range sortedMapKeys(m) {
			if _, ok := m[k].(bool); !ok {
				return fmt.Errorf("$vocabulary.%s at %s#%s must be a boolean", k, baseURL, ptr)
			}
		}
	}
	return nil
}

func (c *Compiler) compileDefs(obj map[string]any, baseURL, ptr string, draft *Draft) error {
	for _, defKey := range []string{"$defs", "definitions"} {
		rawDefs, exists := obj[defKey]
		if !exists {
			continue
		}
		defsMap, ok := rawDefs.(map[string]any)
		if !ok {
			return fmt.Errorf("%s at %s#%s must be an object", defKey, baseURL, ptr)
		}
		for _, k := range sortedMapKeys(defsMap) {
			childPtr := ptr + "/" + escapePointerToken(defKey) + "/" + escapePointerToken(k)
			if _, err := c.compileSubschema(defsMap[k], baseURL, childPtr, draft); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Compiler) compileTypeAndValue(sch *Schema, obj map[string]any, baseURL, ptr string) error {
	if rawType, exists := obj["type"]; exists {
		switch tv := rawType.(type) {
		case string:
			if !validTypes[tv] {
				return fmt.Errorf("invalid type %q at %s#%s", tv, baseURL, ptr)
			}
			sch.types = []string{tv}
		case []any:
			if len(tv) == 0 {
				return fmt.Errorf("type array at %s#%s must not be empty", baseURL, ptr)
			}
			seen := make(map[string]bool, len(tv))
			types := make([]string, 0, len(tv))
			for _, item := range tv {
				s, ok := item.(string)
				if !ok || !validTypes[s] || seen[s] {
					return fmt.Errorf("invalid type entry %v at %s#%s", item, baseURL, ptr)
				}
				seen[s] = true
				types = append(types, s)
			}
			sch.types = types
		default:
			return fmt.Errorf("type at %s#%s must be string or array of strings", baseURL, ptr)
		}
	}
	if val, exists := obj["const"]; exists {
		sch.hasConst = true
		sch.constVal = val
	}
	if rawEnum, exists := obj["enum"]; exists {
		arr, ok := rawEnum.([]any)
		if !ok {
			return fmt.Errorf("enum at %s#%s must be an array", baseURL, ptr)
		}
		sch.hasEnum = true
		sch.enumVals = arr
	}
	return nil
}

func (c *Compiler) compileNumericAndString(sch *Schema, obj map[string]any, baseURL, ptr string, draft *Draft) error {
	if v, exists := obj["minimum"]; exists {
		r, ok := toBigRat(v)
		if !ok {
			return fmt.Errorf("minimum at %s#%s must be a number", baseURL, ptr)
		}
		sch.minimum = r
	}
	if v, exists := obj["maximum"]; exists {
		r, ok := toBigRat(v)
		if !ok {
			return fmt.Errorf("maximum at %s#%s must be a number", baseURL, ptr)
		}
		sch.maximum = r
	}
	if v, exists := obj["exclusiveMinimum"]; exists {
		if draft.version == 4 {
			b, ok := v.(bool)
			if !ok {
				return fmt.Errorf("exclusiveMinimum at %s#%s must be a boolean in Draft-04", baseURL, ptr)
			}
			if sch.minimum == nil {
				return fmt.Errorf("exclusiveMinimum at %s#%s requires minimum in Draft-04", baseURL, ptr)
			}
			if b {
				sch.exclusiveMinimum = sch.minimum
				sch.minimum = nil
			}
		} else {
			r, ok := toBigRat(v)
			if !ok {
				return fmt.Errorf("exclusiveMinimum at %s#%s must be a number", baseURL, ptr)
			}
			sch.exclusiveMinimum = r
		}
	}
	if v, exists := obj["exclusiveMaximum"]; exists {
		if draft.version == 4 {
			b, ok := v.(bool)
			if !ok {
				return fmt.Errorf("exclusiveMaximum at %s#%s must be a boolean in Draft-04", baseURL, ptr)
			}
			if sch.maximum == nil {
				return fmt.Errorf("exclusiveMaximum at %s#%s requires maximum in Draft-04", baseURL, ptr)
			}
			if b {
				sch.exclusiveMaximum = sch.maximum
				sch.maximum = nil
			}
		} else {
			r, ok := toBigRat(v)
			if !ok {
				return fmt.Errorf("exclusiveMaximum at %s#%s must be a number", baseURL, ptr)
			}
			sch.exclusiveMaximum = r
		}
	}
	if v, exists := obj["multipleOf"]; exists {
		r, ok := toBigRat(v)
		if !ok || r.Sign() <= 0 {
			return fmt.Errorf("multipleOf at %s#%s must be a positive number", baseURL, ptr)
		}
		sch.multipleOf = r
	}
	if v, exists := obj["minLength"]; exists {
		n, ok := toNonNegInt(v)
		if !ok {
			return fmt.Errorf("minLength at %s#%s must be a non-negative integer", baseURL, ptr)
		}
		sch.minLength = &n
	}
	if v, exists := obj["maxLength"]; exists {
		n, ok := toNonNegInt(v)
		if !ok {
			return fmt.Errorf("maxLength at %s#%s must be a non-negative integer", baseURL, ptr)
		}
		sch.maxLength = &n
	}
	if v, exists := obj["pattern"]; exists {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("pattern at %s#%s must be a string", baseURL, ptr)
		}
		re, err := regexp.Compile(s)
		if err != nil {
			return fmt.Errorf("invalid pattern %q at %s#%s: %w", s, baseURL, ptr, err)
		}
		sch.patternRaw = s
		sch.patternRe = re
	}
	return nil
}

func (c *Compiler) compileArrayKeywords(sch *Schema, obj map[string]any, baseURL, ptr string, draft *Draft) error {
	if v, exists := obj["minItems"]; exists {
		n, ok := toNonNegInt(v)
		if !ok {
			return fmt.Errorf("minItems at %s#%s must be a non-negative integer", baseURL, ptr)
		}
		sch.minItems = &n
	}
	if v, exists := obj["maxItems"]; exists {
		n, ok := toNonNegInt(v)
		if !ok {
			return fmt.Errorf("maxItems at %s#%s must be a non-negative integer", baseURL, ptr)
		}
		sch.maxItems = &n
	}
	if v, exists := obj["uniqueItems"]; exists {
		b, ok := v.(bool)
		if !ok {
			return fmt.Errorf("uniqueItems at %s#%s must be a boolean", baseURL, ptr)
		}
		sch.uniqueItems = b
	}
	if v, exists := obj["prefixItems"]; exists {
		arr, ok := v.([]any)
		if !ok || len(arr) == 0 {
			return fmt.Errorf("prefixItems at %s#%s must be a non-empty array", baseURL, ptr)
		}
		sch.prefixItems = make([]*Schema, len(arr))
		for i, item := range arr {
			sub, err := c.compileSubschema(item, baseURL, ptr+"/prefixItems/"+strconv.Itoa(i), draft)
			if err != nil {
				return err
			}
			sch.prefixItems[i] = sub
		}
	}
	if v, exists := obj["items"]; exists {
		if arr, isArr := v.([]any); isArr {
			if draft.version >= 2020 {
				return fmt.Errorf("items at %s#%s must be a schema in Draft 2020-12, not an array", baseURL, ptr)
			}
			sch.prefixItems = make([]*Schema, len(arr))
			for i, item := range arr {
				sub, err := c.compileSubschema(item, baseURL, ptr+"/items/"+strconv.Itoa(i), draft)
				if err != nil {
					return err
				}
				sch.prefixItems[i] = sub
			}
			if addItems, hasAdd := obj["additionalItems"]; hasAdd {
				sub, err := c.compileSubschema(addItems, baseURL, ptr+"/additionalItems", draft)
				if err != nil {
					return err
				}
				sch.items = sub
			}
		} else {
			sub, err := c.compileSubschema(v, baseURL, ptr+"/items", draft)
			if err != nil {
				return err
			}
			sch.items = sub
		}
	}
	if v, exists := obj["contains"]; exists {
		sub, err := c.compileSubschema(v, baseURL, ptr+"/contains", draft)
		if err != nil {
			return err
		}
		sch.contains = sub
	}
	if v, exists := obj["minContains"]; exists {
		n, ok := toNonNegInt(v)
		if !ok {
			return fmt.Errorf("minContains at %s#%s must be a non-negative integer", baseURL, ptr)
		}
		sch.minContains = &n
	}
	if v, exists := obj["maxContains"]; exists {
		n, ok := toNonNegInt(v)
		if !ok {
			return fmt.Errorf("maxContains at %s#%s must be a non-negative integer", baseURL, ptr)
		}
		sch.maxContains = &n
	}
	if v, exists := obj["unevaluatedItems"]; exists {
		sub, err := c.compileSubschema(v, baseURL, ptr+"/unevaluatedItems", draft)
		if err != nil {
			return err
		}
		sch.unevaluatedItems = sub
	}
	return nil
}

func (c *Compiler) compileObjectKeywords(sch *Schema, obj map[string]any, baseURL, ptr string, draft *Draft) error {
	if v, exists := obj["minProperties"]; exists {
		n, ok := toNonNegInt(v)
		if !ok {
			return fmt.Errorf("minProperties at %s#%s must be a non-negative integer", baseURL, ptr)
		}
		sch.minProperties = &n
	}
	if v, exists := obj["maxProperties"]; exists {
		n, ok := toNonNegInt(v)
		if !ok {
			return fmt.Errorf("maxProperties at %s#%s must be a non-negative integer", baseURL, ptr)
		}
		sch.maxProperties = &n
	}
	if v, exists := obj["required"]; exists {
		req, err := parseUniqueStringArray(v, "required", baseURL, ptr)
		if err != nil {
			return err
		}
		slices.Sort(req)
		sch.required = req
	}
	if v, exists := obj["properties"]; exists {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("properties at %s#%s must be an object", baseURL, ptr)
		}
		keys := sortedMapKeys(m)
		sch.propertyKeys = keys
		sch.properties = make(map[string]*Schema, len(keys))
		for _, k := range keys {
			sub, err := c.compileSubschema(m[k], baseURL, ptr+"/properties/"+escapePointerToken(k), draft)
			if err != nil {
				return err
			}
			sch.properties[k] = sub
		}
	}
	if v, exists := obj["patternProperties"]; exists {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("patternProperties at %s#%s must be an object", baseURL, ptr)
		}
		keys := sortedMapKeys(m)
		sch.patternProperties = make([]patternProp, 0, len(keys))
		for _, pat := range keys {
			re, err := regexp.Compile(pat)
			if err != nil {
				return fmt.Errorf("invalid patternProperties regex %q at %s#%s: %w", pat, baseURL, ptr, err)
			}
			sub, err := c.compileSubschema(m[pat], baseURL, ptr+"/patternProperties/"+escapePointerToken(pat), draft)
			if err != nil {
				return err
			}
			sch.patternProperties = append(sch.patternProperties, patternProp{pattern: pat, re: re, schema: sub})
		}
	}
	if v, exists := obj["additionalProperties"]; exists {
		sub, err := c.compileSubschema(v, baseURL, ptr+"/additionalProperties", draft)
		if err != nil {
			return err
		}
		sch.additionalProperties = sub
	}
	if v, exists := obj["propertyNames"]; exists {
		sub, err := c.compileSubschema(v, baseURL, ptr+"/propertyNames", draft)
		if err != nil {
			return err
		}
		sch.propertyNames = sub
	}
	if v, exists := obj["dependentRequired"]; exists {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("dependentRequired at %s#%s must be an object", baseURL, ptr)
		}
		for _, k := range sortedMapKeys(m) {
			req, err := parseUniqueStringArray(m[k], "dependentRequired."+k, baseURL, ptr)
			if err != nil {
				return err
			}
			slices.Sort(req)
			sch.dependentRequired = append(sch.dependentRequired, depRequired{property: k, required: req})
		}
	}
	if v, exists := obj["dependentSchemas"]; exists {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("dependentSchemas at %s#%s must be an object", baseURL, ptr)
		}
		for _, k := range sortedMapKeys(m) {
			sub, err := c.compileSubschema(m[k], baseURL, ptr+"/dependentSchemas/"+escapePointerToken(k), draft)
			if err != nil {
				return err
			}
			sch.dependentSchemas = append(sch.dependentSchemas, depSchema{property: k, schema: sub})
		}
	}
	if v, exists := obj["dependencies"]; exists {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("dependencies at %s#%s must be an object", baseURL, ptr)
		}
		for _, k := range sortedMapKeys(m) {
			if _, isArr := m[k].([]any); isArr {
				req, err := parseUniqueStringArray(m[k], "dependencies."+k, baseURL, ptr)
				if err != nil {
					return err
				}
				slices.Sort(req)
				sch.dependentRequired = append(sch.dependentRequired, depRequired{property: k, required: req})
			} else {
				sub, err := c.compileSubschema(m[k], baseURL, ptr+"/dependencies/"+escapePointerToken(k), draft)
				if err != nil {
					return err
				}
				sch.dependentSchemas = append(sch.dependentSchemas, depSchema{property: k, schema: sub})
			}
		}
	}
	if v, exists := obj["unevaluatedProperties"]; exists {
		sub, err := c.compileSubschema(v, baseURL, ptr+"/unevaluatedProperties", draft)
		if err != nil {
			return err
		}
		sch.unevaluatedProperties = sub
	}
	return nil
}

func (c *Compiler) compileCombinators(sch *Schema, obj map[string]any, baseURL, ptr string, draft *Draft) error {
	compileList := func(key string) ([]*Schema, error) {
		raw, exists := obj[key]
		if !exists {
			return nil, nil
		}
		arr, ok := raw.([]any)
		if !ok || len(arr) == 0 {
			return nil, fmt.Errorf("%s at %s#%s must be a non-empty array", key, baseURL, ptr)
		}
		out := make([]*Schema, len(arr))
		for i, item := range arr {
			sub, err := c.compileSubschema(item, baseURL, ptr+"/"+key+"/"+strconv.Itoa(i), draft)
			if err != nil {
				return nil, err
			}
			out[i] = sub
		}
		return out, nil
	}
	var err error
	if sch.allOf, err = compileList("allOf"); err != nil {
		return err
	}
	if sch.anyOf, err = compileList("anyOf"); err != nil {
		return err
	}
	if sch.oneOf, err = compileList("oneOf"); err != nil {
		return err
	}
	if v, exists := obj["not"]; exists {
		if sch.not, err = c.compileSubschema(v, baseURL, ptr+"/not", draft); err != nil {
			return err
		}
	}
	if v, exists := obj["if"]; exists {
		if sch.ifSch, err = c.compileSubschema(v, baseURL, ptr+"/if", draft); err != nil {
			return err
		}
	}
	if v, exists := obj["then"]; exists {
		if sch.then, err = c.compileSubschema(v, baseURL, ptr+"/then", draft); err != nil {
			return err
		}
	}
	if v, exists := obj["else"]; exists {
		if sch.elseS, err = c.compileSubschema(v, baseURL, ptr+"/else", draft); err != nil {
			return err
		}
	}
	return nil
}
