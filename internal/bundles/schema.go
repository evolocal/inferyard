package bundles

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/jsonschema"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/scoring"
)

var (
	bundleSchemaOnce sync.Once
	bundleSchema     *jsonschema.Schema
	bundleSchemaErr  error
)

func compiledBundleSchema() (*jsonschema.Schema, error) {
	bundleSchemaOnce.Do(func() {
		bundleSchema, bundleSchemaErr = schemas.Compile("bundle")
	})
	return bundleSchema, bundleSchemaErr
}

func bundleJSONField(name string) string {
	if name == "" {
		return "document"
	}
	return "bundle." + name
}

func parseStrictObject(raw []byte, errField string) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, &ContractError{Field: errField, Reason: "invalid JSON: invalid UTF-8 encoding"}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &ContractError{Field: errField, Reason: "invalid JSON: " + sanitizeParseReason(err)}
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		return nil, &ContractError{Field: "bundle", Reason: "invalid type or non-finite number"}
	}
	return doc, nil
}

func sanitizeParseReason(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "duplicate JSON object key"):
		return "duplicate JSON key"
	case strings.Contains(msg, "non-finite JSON"):
		return "non-finite JSON number"
	case strings.Contains(msg, "trailing data"):
		return "unexpected trailing data in JSON"
	default:
		return "invalid JSON syntax or nesting"
	}
}

func validateBundleSchema(doc map[string]any) error {
	sch, err := compiledBundleSchema()
	if err != nil {
		return err
	}
	if err := validateStrictIntegerFields(doc); err != nil {
		return err
	}
	normDoc, err := normalizeForJSONSchema(doc)
	if err != nil {
		return &ContractError{Field: "bundle", Reason: "invalid type or non-finite number"}
	}
	if err := sch.Validate(normDoc); err != nil {
		return schemaErrorToContract(err)
	}
	return nil
}

func normalizeForJSONSchema(v any) (any, error) {
	raw, err := canonicaljson.Marshal(v, canonicaljson.Options{})
	if err != nil {
		return nil, err
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(raw))
}

func schemaErrorToContract(err error) *ContractError {
	var verr *jsonschema.ValidationError
	if !errors.As(err, &verr) {
		return &ContractError{Field: "bundle", Reason: "schema validation failed"}
	}
	leaf := deepestValidationError(verr)
	field := formatInstanceLocation("bundle", leaf.InstanceLocation)
	switch k := leaf.ErrorKind.(type) {
	case *jsonschema.RequiredKind:
		if len(k.Missing) > 0 {
			missing := append([]string(nil), k.Missing...)
			sort.Strings(missing)
			field = fieldPath(field, missing[0])
		}
		return &ContractError{Field: field, Reason: "required field missing"}
	case *jsonschema.AdditionalPropertiesKind:
		if len(k.Properties) > 0 {
			props := append([]string(nil), k.Properties...)
			sort.Strings(props)
			field = fieldPath(field, props[0])
		}
		return &ContractError{Field: field, Reason: "unknown field"}
	case *jsonschema.TypeKind:
		return &ContractError{Field: field, Reason: "invalid type or non-finite number"}
	case *jsonschema.ConstKind:
		return &ContractError{Field: field, Reason: "must equal the fixed contract value"}
	case *jsonschema.EnumKind:
		return &ContractError{Field: field, Reason: "unsupported enum value"}
	case *jsonschema.MinimumKind:
		return &ContractError{Field: field, Reason: "violates minimum"}
	case *jsonschema.MaximumKind:
		return &ContractError{Field: field, Reason: "violates maximum"}
	case *jsonschema.ExclusiveMinimumKind:
		return &ContractError{Field: field, Reason: "violates exclusiveMinimum"}
	case *jsonschema.ExclusiveMaximumKind:
		return &ContractError{Field: field, Reason: "violates exclusiveMaximum"}
	case *jsonschema.MinLengthKind:
		return &ContractError{Field: field, Reason: "must not be empty"}
	case *jsonschema.MaxLengthKind:
		return &ContractError{Field: field, Reason: "string exceeds maximum length"}
	case *jsonschema.PatternKind:
		return &ContractError{Field: field, Reason: "invalid format"}
	case *jsonschema.MinItemsKind:
		return &ContractError{Field: field, Reason: "too few items"}
	case *jsonschema.MaxItemsKind:
		return &ContractError{Field: field, Reason: "too many items"}
	case *jsonschema.MinPropertiesKind:
		return &ContractError{Field: field, Reason: "too few fields"}
	case *jsonschema.OneOfKind, *jsonschema.AnyOfKind:
		return &ContractError{Field: field, Reason: "does not match the allowed types or variants"}
	default:
		return &ContractError{Field: field, Reason: "schema validation failed"}
	}
}

func deepestValidationError(v *jsonschema.ValidationError) *jsonschema.ValidationError {
	cur := v
	for len(cur.Causes) > 0 {
		next := cur.Causes[0]
		for _, c := range cur.Causes {
			if len(c.InstanceLocation) > len(next.InstanceLocation) {
				next = c
			}
		}
		cur = next
	}
	return cur
}

func formatInstanceLocation(root string, loc []string) string {
	out := root
	for _, seg := range loc {
		if arrayIndexRe.MatchString(seg) {
			out += "[" + seg + "]"
		} else {
			out = fieldPath(out, seg)
		}
	}
	return out
}

func fieldPath(prefix, key string) string {
	if fieldNameRe.MatchString(key) {
		return prefix + "." + key
	}
	return prefix + ".<unknown-field>"
}

func validateStrictIntegerFields(doc map[string]any) error {
	if sv, ok := doc["schema_version"]; ok {
		if !isStrictInt(sv) {
			return &ContractError{Field: "bundle.schema_version", Reason: "invalid type or non-finite number"}
		}
		if iv, ok := asInt64(sv); !ok || iv != 3 {
			return &ContractError{Field: "bundle.schema_version", Reason: "must equal the fixed contract value"}
		}
	}
	if hints, ok := doc["execution_hints"]; ok {
		if err := validateExecutionHints(hints, "bundle.execution_hints"); err != nil {
			return err
		}
	}
	if rawAssets, ok := asSlice(doc["assets"]); ok {
		for i, rawAsset := range rawAssets {
			am, ok := rawAsset.(map[string]any)
			if !ok {
				continue
			}
			prefix := fmt.Sprintf("bundle.assets[%d]", i)
			for _, key := range []string{"bytes", "width", "height"} {
				if val, exists := am[key]; exists && !isStrictInt(val) {
					return &ContractError{Field: prefix + "." + key, Reason: "invalid type or non-finite number"}
				}
			}
		}
	}
	cases, ok := asSlice(doc["cases"])
	if !ok {
		return nil
	}
	for i, rawCase := range cases {
		cm, ok := rawCase.(map[string]any)
		if !ok {
			continue
		}
		rules, ok := cm["rules"].(map[string]any)
		if !ok {
			continue
		}
		cat := scoring.EffectiveScoringCategory(cm)
		prefix := fmt.Sprintf("bundle.cases[%d].rules", i)
		switch cat {
		case "instruction":
			for _, key := range []string{"nonempty_line_count", "min_chars", "max_chars"} {
				if val, exists := rules[key]; exists && val != nil && !isStrictInt(val) {
					return &ContractError{Field: prefix + "." + key, Reason: "invalid type or non-finite number"}
				}
			}
		case "performance":
			if val, exists := rules["output_target_tokens"]; exists && val != nil && !isStrictInt(val) {
				return &ContractError{Field: prefix + ".output_target_tokens", Reason: "invalid type or non-finite number"}
			}
		}
	}
	return nil
}

func validateExecutionHints(v any, prefix string) error {
	m, ok := v.(map[string]any)
	if !ok {
		return &ContractError{Field: prefix, Reason: "invalid type or non-finite number"}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		val := m[k]
		switch k {
		case "profile":
			s, ok := val.(string)
			if !ok {
				return &ContractError{Field: prefix + ".profile", Reason: "invalid type or non-finite number"}
			}
			if len(s) == 0 {
				return &ContractError{Field: prefix + ".profile", Reason: "must not be empty"}
			}
		case "default_max_tokens", "reasoning_max_tokens":
			if !isStrictInt(val) {
				return &ContractError{Field: prefix + "." + k, Reason: "invalid type or non-finite number"}
			}
			n, ok := asInt64(val)
			if !ok || n < 1 {
				return &ContractError{Field: prefix + "." + k, Reason: "violates minimum"}
			}
		default:
			return &ContractError{Field: fieldPath(prefix, k), Reason: "unknown field"}
		}
	}
	return nil
}
