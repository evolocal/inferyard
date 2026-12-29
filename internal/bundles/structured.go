package bundles

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"sync"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/jsonschema"
)

var (
	structuredCacheMu sync.RWMutex
	structuredCache   = map[string]struct{}{}
)

type denyExternalLoader struct{}

func (denyExternalLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("external schema reference %q is not allowed", url)
}

func validateStructuredCase(rules map[string]any) error {
	rawSchema, ok := rules["json_schema"]
	if !ok {
		return &ContractError{Field: "case.rules.json_schema", Reason: "required field missing"}
	}
	if _, isMap := rawSchema.(map[string]any); !isMap {
		return &ContractError{Field: "case.rules.json_schema", Reason: "invalid type or non-finite number"}
	}
	expected, hasExpected := rules["expected"]
	if !hasExpected {
		return &ContractError{Field: "case.rules.expected", Reason: "required field missing"}
	}
	if err := checkJSONTree(rawSchema, true, 0); err != nil {
		return err
	}
	if err := checkJSONTree(expected, false, 0); err != nil {
		return err
	}
	if err := validateStructuredSchemaAndExpected(rawSchema, expected); err != nil {
		return err
	}
	fields, err := optionalStringSlice(rules, "fields", "case.rules.fields")
	if err != nil || len(fields) == 0 {
		return &ContractError{Field: "case.rules.fields", Reason: "too few items"}
	}
	seen := make(map[string]struct{}, len(fields))
	for _, p := range fields {
		if _, dup := seen[p]; dup {
			return &ContractError{Field: "case.rules.fields", Reason: "duplicate scored path"}
		}
		seen[p] = struct{}{}
	}
	for _, p := range fields {
		if err := resolvePointerCheck(expected, p); err != nil {
			return err
		}
		prefix := p + "/"
		for _, other := range fields {
			if other != p && strings.HasPrefix(other, prefix) {
				return &ContractError{Field: "case.rules.fields", Reason: "overlapping scored paths"}
			}
		}
	}
	return nil
}

func validateStructuredSchemaAndExpected(rawSchema, expected any) error {
	schemaBytes, err := canonicaljson.MarshalCompact(rawSchema)
	if err != nil {
		return &ContractError{Field: "case.rules.json_schema", Reason: "invalid JSON Schema"}
	}
	expectedBytes, err := canonicaljson.MarshalCompact(expected)
	if err != nil {
		return &ContractError{Field: "case.rules.expected", Reason: "reference violates schema"}
	}
	cacheKey := string(schemaBytes) + "\x00" + string(expectedBytes)
	structuredCacheMu.RLock()
	_, cached := structuredCache[cacheKey]
	structuredCacheMu.RUnlock()
	if cached {
		return nil
	}

	schDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaBytes))
	if err != nil {
		return &ContractError{Field: "case.rules.json_schema", Reason: "invalid JSON Schema"}
	}
	comp := jsonschema.NewCompiler()
	comp.DefaultDraft(jsonschema.Draft2020)
	comp.UseLoader(denyExternalLoader{})
	const subURL = "urn:inferyard:structured:subschema"
	if err := comp.AddResource(subURL, schDoc); err != nil {
		return &ContractError{Field: "case.rules.json_schema", Reason: "invalid JSON Schema"}
	}
	sch, err := comp.Compile(subURL)
	if err != nil {
		return &ContractError{Field: "case.rules.json_schema", Reason: "invalid JSON Schema"}
	}
	expDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(expectedBytes))
	if err != nil {
		return &ContractError{Field: "case.rules.expected", Reason: "reference violates schema"}
	}
	if err := sch.Validate(expDoc); err != nil {
		return &ContractError{Field: "case.rules.expected", Reason: "reference violates schema"}
	}

	structuredCacheMu.Lock()
	if len(structuredCache) >= 256 {
		structuredCache = map[string]struct{}{}
	}
	structuredCache[cacheKey] = struct{}{}
	structuredCacheMu.Unlock()
	return nil
}

func checkJSONTree(value any, schema bool, depth int) error {
	if depth > 64 {
		return &ContractError{Field: "case.rules", Reason: "nesting limit exceeded"}
	}
	switch v := value.(type) {
	case nil, string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return nil
	case *big.Int:
		return nil
	case json.Number:
		if strings.ContainsAny(string(v), ".eE") {
			f, err := strconv.ParseFloat(string(v), 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return &ContractError{Field: "case.rules", Reason: "non-finite JSON value"}
			}
			return nil
		}
		if _, ok := new(big.Int).SetString(string(v), 10); !ok {
			return &ContractError{Field: "case.rules", Reason: "non-JSON value"}
		}
		return nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return &ContractError{Field: "case.rules", Reason: "non-finite JSON value"}
		}
		return nil
	case float32:
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return &ContractError{Field: "case.rules", Reason: "non-finite JSON value"}
		}
		return nil
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if schema && (k == "$ref" || k == "$dynamicRef" || k == "$recursiveRef") {
				return &ContractError{Field: "case.rules.json_schema", Reason: "references are not supported"}
			}
			if err := checkJSONTree(v[k], schema, depth+1); err != nil {
				return err
			}
		}
		return nil
	case []any:
		for _, child := range v {
			if err := checkJSONTree(child, schema, depth+1); err != nil {
				return err
			}
		}
		return nil
	case []string:
		if len(v) > 0 && depth+1 > 64 {
			return &ContractError{Field: "case.rules", Reason: "nesting limit exceeded"}
		}
		return nil
	case []map[string]any:
		for _, child := range v {
			if err := checkJSONTree(child, schema, depth+1); err != nil {
				return err
			}
		}
		return nil
	default:
		return &ContractError{Field: "case.rules", Reason: "non-JSON value"}
	}
}

func resolvePointerCheck(value any, path string) error {
	if !jsonPointerRe.MatchString(path) {
		return &ContractError{Field: "case.rules.fields", Reason: "invalid JSON pointer"}
	}
	if path == "" {
		return nil
	}
	current := value
	for _, part := range strings.Split(path, "/")[1:] {
		key := strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch cur := current.(type) {
		case map[string]any:
			next, ok := cur[key]
			if !ok {
				return &ContractError{Field: "case.rules.fields", Reason: "reference path absent"}
			}
			current = next
		case []any:
			idx, ok := parseArrayIndex(key, len(cur))
			if !ok {
				return &ContractError{Field: "case.rules.fields", Reason: "reference path absent"}
			}
			current = cur[idx]
		case []string:
			idx, ok := parseArrayIndex(key, len(cur))
			if !ok {
				return &ContractError{Field: "case.rules.fields", Reason: "reference path absent"}
			}
			current = cur[idx]
		case []map[string]any:
			idx, ok := parseArrayIndex(key, len(cur))
			if !ok {
				return &ContractError{Field: "case.rules.fields", Reason: "reference path absent"}
			}
			current = cur[idx]
		default:
			return &ContractError{Field: "case.rules.fields", Reason: "reference path absent"}
		}
	}
	return nil
}

func parseArrayIndex(key string, length int) (int, bool) {
	if !arrayIndexRe.MatchString(key) {
		return 0, false
	}
	idx, err := strconv.Atoi(key)
	if err != nil || idx < 0 || idx >= length {
		return 0, false
	}
	return idx, true
}
