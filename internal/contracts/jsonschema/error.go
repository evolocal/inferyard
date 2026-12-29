package jsonschema

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

type ErrorKind interface {
	KeywordPath() []string
	LocalizedString() string
}

type ValidationError struct {
	SchemaURL        string
	InstanceLocation []string
	KeywordLocation  string
	SchemaKeyword    string
	ErrorKind        ErrorKind
	Causes           []*ValidationError
}

type OutputUnit struct {
	Valid                   bool         `json:"valid"`
	KeywordLocation         string       `json:"keywordLocation"`
	AbsoluteKeywordLocation string       `json:"absoluteKeywordLocation,omitempty"`
	InstanceLocation        string       `json:"instanceLocation"`
	Error                   *OutputError `json:"error,omitempty"`
	Errors                  []OutputUnit `json:"errors,omitempty"`
}

type OutputError struct {
	Message string
}

func (o *OutputError) String() string {
	if o == nil {
		return ""
	}
	return o.Message
}

func (o *OutputError) MarshalJSON() ([]byte, error) {
	if o == nil {
		return []byte("null"), nil
	}
	return json.Marshal(o.Message)
}

func (e *ValidationError) Error() string {
	if e == nil {
		return ""
	}
	leaves := e.leafErrors()
	if len(leaves) == 0 {
		msg := "schema validation failed"
		if e.ErrorKind != nil {
			msg = e.ErrorKind.LocalizedString()
		}
		return fmt.Sprintf("jsonschema validation failed at %s: %s", formatPointerOrRoot(e.InstanceLocation), msg)
	}
	parts := make([]string, 0, len(leaves))
	for _, leaf := range leaves {
		msg := "validation failed"
		if leaf.ErrorKind != nil {
			msg = leaf.ErrorKind.LocalizedString()
		}
		parts = append(parts, fmt.Sprintf("at %s: %s", formatPointerOrRoot(leaf.InstanceLocation), msg))
	}
	return "jsonschema validation failed: " + strings.Join(parts, "; ")
}

func (e *ValidationError) BasicOutput() *OutputUnit {
	root := &OutputUnit{
		Valid:            false,
		KeywordLocation:  "",
		InstanceLocation: formatJSONPointer(e.InstanceLocation),
	}
	rootBase, _, _ := strings.Cut(e.SchemaURL, "#")
	var units []OutputUnit
	collectBasicUnits(e, rootBase, &units)
	root.Errors = units
	return root
}

func collectBasicUnits(e *ValidationError, rootBase string, out *[]OutputUnit) {
	if e == nil {
		return
	}
	if e.ErrorKind != nil {
		if _, isSchemaWrap := e.ErrorKind.(*SchemaKind); !isSchemaWrap {
			*out = append(*out, OutputUnit{
				Valid:                   false,
				KeywordLocation:         e.KeywordLocation,
				AbsoluteKeywordLocation: e.absKeywordLocation(rootBase),
				InstanceLocation:        formatJSONPointer(e.InstanceLocation),
				Error:                   &OutputError{Message: e.ErrorKind.LocalizedString()},
			})
		}
	}
	for _, c := range e.Causes {
		collectBasicUnits(c, rootBase, out)
	}
}

func (e *ValidationError) absKeywordLocation(rootBase string) string {
	if e.SchemaURL == "" {
		return ""
	}
	docBase, _, _ := strings.Cut(e.SchemaURL, "#")
	crossed := docBase != rootBase ||
		strings.Contains(e.KeywordLocation, "/$ref") ||
		strings.Contains(e.KeywordLocation, "/$dynamicRef") ||
		strings.Contains(e.KeywordLocation, "/$recursiveRef")
	if !crossed {
		return ""
	}
	return e.SchemaURL + e.SchemaKeyword
}

func (e *ValidationError) leafErrors() []*ValidationError {
	if e == nil {
		return nil
	}
	if len(e.Causes) == 0 {
		return []*ValidationError{e}
	}
	var out []*ValidationError
	for _, c := range e.Causes {
		out = append(out, c.leafErrors()...)
	}
	return out
}

func escapePointerToken(tok string) string {
	tok = strings.ReplaceAll(tok, "~", "~0")
	tok = strings.ReplaceAll(tok, "/", "~1")
	return tok
}

func formatJSONPointer(segs []string) string {
	if len(segs) == 0 {
		return ""
	}
	var b strings.Builder
	for _, seg := range segs {
		b.WriteByte('/')
		b.WriteString(escapePointerToken(seg))
	}
	return b.String()
}

func formatPointerOrRoot(segs []string) string {
	if len(segs) == 0 {
		return "'/'"
	}
	return "'" + formatJSONPointer(segs) + "'"
}

func formatRat(r *big.Rat) string {
	if r == nil {
		return "0"
	}
	if r.IsInt() {
		return r.Num().String()
	}
	f, _ := r.Float64()
	return strconv.FormatFloat(f, 'g', -1, 64)
}

func quoteList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = strconv.Quote(s)
	}
	return strings.Join(quoted, ", ")
}

type SchemaKind struct{ URL string }

func (k *SchemaKind) KeywordPath() []string { return nil }
func (k *SchemaKind) LocalizedString() string {
	return fmt.Sprintf("doesn't validate with %q", k.URL)
}

type FalseSchemaKind struct{}

func (k *FalseSchemaKind) KeywordPath() []string   { return nil }
func (k *FalseSchemaKind) LocalizedString() string { return "false schema" }

type TypeKind struct {
	Got  string
	Want []string
}

func (k *TypeKind) KeywordPath() []string { return []string{"type"} }
func (k *TypeKind) LocalizedString() string {
	return fmt.Sprintf("got %s, want %s", k.Got, strings.Join(k.Want, " or "))
}

type ConstKind struct{ Want any }

func (k *ConstKind) KeywordPath() []string   { return []string{"const"} }
func (k *ConstKind) LocalizedString() string { return "value does not match const" }

type EnumKind struct{ Want []any }

func (k *EnumKind) KeywordPath() []string   { return []string{"enum"} }
func (k *EnumKind) LocalizedString() string { return "value must be one of the allowed enum values" }

type MinimumKind struct{ Got, Want *big.Rat }

func (k *MinimumKind) KeywordPath() []string { return []string{"minimum"} }
func (k *MinimumKind) LocalizedString() string {
	return fmt.Sprintf("got %s, want >= %s", formatRat(k.Got), formatRat(k.Want))
}

type MaximumKind struct{ Got, Want *big.Rat }

func (k *MaximumKind) KeywordPath() []string { return []string{"maximum"} }
func (k *MaximumKind) LocalizedString() string {
	return fmt.Sprintf("got %s, want <= %s", formatRat(k.Got), formatRat(k.Want))
}

type ExclusiveMinimumKind struct{ Got, Want *big.Rat }

func (k *ExclusiveMinimumKind) KeywordPath() []string { return []string{"exclusiveMinimum"} }
func (k *ExclusiveMinimumKind) LocalizedString() string {
	return fmt.Sprintf("got %s, want > %s", formatRat(k.Got), formatRat(k.Want))
}

type ExclusiveMaximumKind struct{ Got, Want *big.Rat }

func (k *ExclusiveMaximumKind) KeywordPath() []string { return []string{"exclusiveMaximum"} }
func (k *ExclusiveMaximumKind) LocalizedString() string {
	return fmt.Sprintf("got %s, want < %s", formatRat(k.Got), formatRat(k.Want))
}

type MultipleOfKind struct{ Got, Want *big.Rat }

func (k *MultipleOfKind) KeywordPath() []string { return []string{"multipleOf"} }
func (k *MultipleOfKind) LocalizedString() string {
	return fmt.Sprintf("%s is not a multiple of %s", formatRat(k.Got), formatRat(k.Want))
}

type MinLengthKind struct{ Got, Want int }

func (k *MinLengthKind) KeywordPath() []string { return []string{"minLength"} }
func (k *MinLengthKind) LocalizedString() string {
	return fmt.Sprintf("length must be >= %d, but got %d", k.Want, k.Got)
}

type MaxLengthKind struct{ Got, Want int }

func (k *MaxLengthKind) KeywordPath() []string { return []string{"maxLength"} }
func (k *MaxLengthKind) LocalizedString() string {
	return fmt.Sprintf("length must be <= %d, but got %d", k.Want, k.Got)
}

type PatternKind struct{ Want string }

func (k *PatternKind) KeywordPath() []string { return []string{"pattern"} }
func (k *PatternKind) LocalizedString() string {
	return fmt.Sprintf("does not match pattern %q", k.Want)
}

type MinItemsKind struct{ Got, Want int }

func (k *MinItemsKind) KeywordPath() []string { return []string{"minItems"} }
func (k *MinItemsKind) LocalizedString() string {
	return fmt.Sprintf("minItems: got %d, want %d", k.Got, k.Want)
}

type MaxItemsKind struct{ Got, Want int }

func (k *MaxItemsKind) KeywordPath() []string { return []string{"maxItems"} }
func (k *MaxItemsKind) LocalizedString() string {
	return fmt.Sprintf("maxItems: got %d, want %d", k.Got, k.Want)
}

type UniqueItemsKind struct{ Duplicates [2]int }

func (k *UniqueItemsKind) KeywordPath() []string { return []string{"uniqueItems"} }
func (k *UniqueItemsKind) LocalizedString() string {
	return fmt.Sprintf("items at %d and %d are equal", k.Duplicates[0], k.Duplicates[1])
}

type ContainsKind struct {
	Got int
	Min int
	Max *int
}

func (k *ContainsKind) KeywordPath() []string { return []string{"contains"} }
func (k *ContainsKind) LocalizedString() string {
	if k.Max != nil && k.Got > *k.Max {
		return fmt.Sprintf("contains: got %d matching items, want <= %d", k.Got, *k.Max)
	}
	return fmt.Sprintf("contains: got %d matching items, want >= %d", k.Got, k.Min)
}

type MinPropertiesKind struct{ Got, Want int }

func (k *MinPropertiesKind) KeywordPath() []string { return []string{"minProperties"} }
func (k *MinPropertiesKind) LocalizedString() string {
	return fmt.Sprintf("minProperties: got %d, want %d", k.Got, k.Want)
}

type MaxPropertiesKind struct{ Got, Want int }

func (k *MaxPropertiesKind) KeywordPath() []string { return []string{"maxProperties"} }
func (k *MaxPropertiesKind) LocalizedString() string {
	return fmt.Sprintf("maxProperties: got %d, want %d", k.Got, k.Want)
}

type RequiredKind struct{ Missing []string }

func (k *RequiredKind) KeywordPath() []string { return []string{"required"} }
func (k *RequiredKind) LocalizedString() string {
	return fmt.Sprintf("missing properties: %s", quoteList(k.Missing))
}

type AdditionalPropertiesKind struct{ Properties []string }

func (k *AdditionalPropertiesKind) KeywordPath() []string { return []string{"additionalProperties"} }
func (k *AdditionalPropertiesKind) LocalizedString() string {
	return fmt.Sprintf("additional properties %s not allowed", quoteList(k.Properties))
}

type PropertyNamesKind struct{ Property string }

func (k *PropertyNamesKind) KeywordPath() []string { return []string{"propertyNames"} }
func (k *PropertyNamesKind) LocalizedString() string {
	return fmt.Sprintf("invalid property name %q", k.Property)
}

type DependentRequiredKind struct {
	Property string
	Missing  []string
}

func (k *DependentRequiredKind) KeywordPath() []string { return []string{"dependentRequired"} }
func (k *DependentRequiredKind) LocalizedString() string {
	return fmt.Sprintf("property %q requires missing properties: %s", k.Property, quoteList(k.Missing))
}

type AllOfKind struct{}

func (k *AllOfKind) KeywordPath() []string   { return []string{"allOf"} }
func (k *AllOfKind) LocalizedString() string { return "allOf failed" }

type AnyOfKind struct{}

func (k *AnyOfKind) KeywordPath() []string   { return []string{"anyOf"} }
func (k *AnyOfKind) LocalizedString() string { return "anyOf failed" }

type OneOfKind struct{ Subschemas []int }

func (k *OneOfKind) KeywordPath() []string { return []string{"oneOf"} }
func (k *OneOfKind) LocalizedString() string {
	if len(k.Subschemas) > 1 {
		nums := make([]string, len(k.Subschemas))
		for i, n := range k.Subschemas {
			nums[i] = strconv.Itoa(n)
		}
		return fmt.Sprintf("valid against more than one oneOf subschema (%s)", strings.Join(nums, ", "))
	}
	return "oneOf failed"
}

type NotKind struct{}

func (k *NotKind) KeywordPath() []string   { return []string{"not"} }
func (k *NotKind) LocalizedString() string { return "not failed" }

type RefCycleKind struct{ Ref string }

func (k *RefCycleKind) KeywordPath() []string { return []string{"$ref"} }
func (k *RefCycleKind) LocalizedString() string {
	return fmt.Sprintf("circular $ref detected at %q", k.Ref)
}

type UnevaluatedPropertiesKind struct{ Properties []string }

func (k *UnevaluatedPropertiesKind) KeywordPath() []string {
	return []string{"unevaluatedProperties"}
}
func (k *UnevaluatedPropertiesKind) LocalizedString() string {
	return fmt.Sprintf("unevaluated properties %s not allowed", quoteList(k.Properties))
}

type UnevaluatedItemsKind struct{}

func (k *UnevaluatedItemsKind) KeywordPath() []string { return []string{"unevaluatedItems"} }
func (k *UnevaluatedItemsKind) LocalizedString() string {
	return "unevaluated items not allowed"
}
