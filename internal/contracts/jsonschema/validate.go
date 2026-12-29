package jsonschema

import (
	"math/big"
	"slices"
	"strconv"
	"unicode/utf8"
)

const maxValidateDepth = 256

type evalAnnotation struct {
	props    map[string]bool
	items    map[int]bool
	allItems bool
}

func (a *evalAnnotation) markProp(k string) {
	if a.props == nil {
		a.props = make(map[string]bool)
	}
	a.props[k] = true
}

func (a *evalAnnotation) markItem(i int) {
	if a.items == nil {
		a.items = make(map[int]bool)
	}
	a.items[i] = true
}

func (a *evalAnnotation) merge(other evalAnnotation) {
	if other.allItems {
		a.allItems = true
	}
	for k := range other.props {
		a.markProp(k)
	}
	for idx := range other.items {
		a.markItem(idx)
	}
}

func (s *Schema) validate(v any, loc []string, kwPath string, active []*Schema, dynScopes []map[string]*Schema) (*ValidationError, evalAnnotation) {
	var ann evalAnnotation
	if len(loc) > maxValidateDepth {
		return leafErr(s.url, loc, kwPath, "", &RefCycleKind{Ref: s.url}), ann
	}
	if s.boolSchema != nil {
		if *s.boolSchema {
			return nil, ann
		}
		return &ValidationError{
			SchemaURL:        s.url,
			InstanceLocation: slices.Clone(loc),
			KeywordLocation:  kwPath,
			ErrorKind:        &FalseSchemaKind{},
		}, ann
	}
	for _, seen := range active {
		if seen == s {
			return leafErr(s.url, loc, kwPath, "/$ref", &RefCycleKind{Ref: s.url}), ann
		}
	}
	nextActive := append(active[:len(active):len(active)], s)
	nextScopes := dynScopes
	if len(s.resDynAnchors) > 0 {
		n := len(dynScopes)
		nextScopes = append(dynScopes[:n:n], s.resDynAnchors)
	}
	var causes []*ValidationError

	if s.ref != nil {
		refErr, refAnn := s.ref.validate(v, loc, kwPath+"/$ref", nextActive, nextScopes)
		if refErr != nil {
			causes = append(causes, refErr)
		} else {
			ann.merge(refAnn)
		}
	}
	if s.dynRefFallback != nil {
		target := s.dynRefFallback
		if s.dynRefAnchor != "" {
			for _, scope := range nextScopes {
				if resolved, ok := scope[s.dynRefAnchor]; ok {
					target = resolved
					break
				}
			}
		}
		dynKW := s.dynRefKeyword
		if dynKW == "" {
			dynKW = "/$dynamicRef"
		}
		dynErr, dynAnn := target.validate(v, loc, kwPath+dynKW, nextActive, nextScopes)
		if dynErr != nil {
			causes = append(causes, dynErr)
		} else {
			ann.merge(dynAnn)
		}
	}

	if len(s.types) > 0 {
		got := jsonTypeOf(v)
		if !matchesAnyType(got, s.types) {
			if got == "" {
				got = "invalid"
			}
			causes = append(causes, leafErr(s.url, loc, kwPath, "/type", &TypeKind{Got: got, Want: slices.Clone(s.types)}))
		}
	}
	if s.hasConst && !jsonEqual(v, s.constVal) {
		causes = append(causes, leafErr(s.url, loc, kwPath, "/const", &ConstKind{Want: s.constVal}))
	}
	if s.hasEnum {
		matched := false
		for _, candidate := range s.enumVals {
			if jsonEqual(v, candidate) {
				matched = true
				break
			}
		}
		if !matched {
			causes = append(causes, leafErr(s.url, loc, kwPath, "/enum", &EnumKind{Want: s.enumVals}))
		}
	}

	if num, ok := toBigRat(v); ok {
		causes = append(causes, s.validateNumber(num, loc, kwPath)...)
	}
	if str, ok := v.(string); ok {
		causes = append(causes, s.validateString(str, loc, kwPath)...)
	}
	if arr, ok := v.([]any); ok {
		arrCauses, arrAnn := s.validateArray(arr, loc, kwPath, nextScopes)
		causes = append(causes, arrCauses...)
		ann.merge(arrAnn)
	}
	if obj, ok := v.(map[string]any); ok {
		objCauses, objAnn := s.validateObject(obj, loc, kwPath, nextActive, nextScopes)
		causes = append(causes, objCauses...)
		ann.merge(objAnn)
	}

	combCauses, combAnn := s.validateCombinators(v, loc, kwPath, nextActive, nextScopes)
	causes = append(causes, combCauses...)
	ann.merge(combAnn)

	if obj, ok := v.(map[string]any); ok && s.unevaluatedProperties != nil {
		uCauses, uAnn := s.validateUnevaluatedProperties(obj, loc, kwPath, ann, nextScopes)
		causes = append(causes, uCauses...)
		ann.merge(uAnn)
	}
	if arr, ok := v.([]any); ok && s.unevaluatedItems != nil {
		uCauses, uAnn := s.validateUnevaluatedItems(arr, loc, kwPath, ann, nextScopes)
		causes = append(causes, uCauses...)
		ann.merge(uAnn)
	}

	if len(causes) == 0 {
		return nil, ann
	}
	return &ValidationError{
		SchemaURL:        s.url,
		InstanceLocation: slices.Clone(loc),
		KeywordLocation:  kwPath,
		ErrorKind:        &SchemaKind{URL: s.url},
		Causes:           causes,
	}, evalAnnotation{}
}

func matchesAnyType(got string, want []string) bool {
	if got == "" {
		return false
	}
	for _, w := range want {
		if w == got || (w == "number" && got == "integer") {
			return true
		}
	}
	return false
}

func leafErr(schemaURL string, loc []string, kwPath, suffix string, kind ErrorKind) *ValidationError {
	return &ValidationError{
		SchemaURL:        schemaURL,
		InstanceLocation: slices.Clone(loc),
		KeywordLocation:  kwPath + suffix,
		SchemaKeyword:    suffix,
		ErrorKind:        kind,
	}
}

func (s *Schema) validateNumber(num *big.Rat, loc []string, kwPath string) []*ValidationError {
	var causes []*ValidationError
	if s.minimum != nil && num.Cmp(s.minimum) < 0 {
		causes = append(causes, leafErr(s.url, loc, kwPath, "/minimum", &MinimumKind{Got: num, Want: s.minimum}))
	}
	if s.maximum != nil && num.Cmp(s.maximum) > 0 {
		causes = append(causes, leafErr(s.url, loc, kwPath, "/maximum", &MaximumKind{Got: num, Want: s.maximum}))
	}
	if s.exclusiveMinimum != nil && num.Cmp(s.exclusiveMinimum) <= 0 {
		causes = append(causes, leafErr(s.url, loc, kwPath, "/exclusiveMinimum", &ExclusiveMinimumKind{Got: num, Want: s.exclusiveMinimum}))
	}
	if s.exclusiveMaximum != nil && num.Cmp(s.exclusiveMaximum) >= 0 {
		causes = append(causes, leafErr(s.url, loc, kwPath, "/exclusiveMaximum", &ExclusiveMaximumKind{Got: num, Want: s.exclusiveMaximum}))
	}
	if s.multipleOf != nil {
		q := new(big.Rat).Quo(num, s.multipleOf)
		if !q.IsInt() {
			causes = append(causes, leafErr(s.url, loc, kwPath, "/multipleOf", &MultipleOfKind{Got: num, Want: s.multipleOf}))
		}
	}
	return causes
}

func (s *Schema) validateString(str string, loc []string, kwPath string) []*ValidationError {
	var causes []*ValidationError
	if s.minLength != nil || s.maxLength != nil {
		n := utf8.RuneCountInString(str)
		if s.minLength != nil && n < *s.minLength {
			causes = append(causes, leafErr(s.url, loc, kwPath, "/minLength", &MinLengthKind{Got: n, Want: *s.minLength}))
		}
		if s.maxLength != nil && n > *s.maxLength {
			causes = append(causes, leafErr(s.url, loc, kwPath, "/maxLength", &MaxLengthKind{Got: n, Want: *s.maxLength}))
		}
	}
	if s.patternRe != nil && !s.patternRe.MatchString(str) {
		causes = append(causes, leafErr(s.url, loc, kwPath, "/pattern", &PatternKind{Want: s.patternRaw}))
	}
	return causes
}

func (s *Schema) validateArray(arr []any, loc []string, kwPath string, dynScopes []map[string]*Schema) ([]*ValidationError, evalAnnotation) {
	var causes []*ValidationError
	var ann evalAnnotation
	if s.minItems != nil && len(arr) < *s.minItems {
		causes = append(causes, leafErr(s.url, loc, kwPath, "/minItems", &MinItemsKind{Got: len(arr), Want: *s.minItems}))
	}
	if s.maxItems != nil && len(arr) > *s.maxItems {
		causes = append(causes, leafErr(s.url, loc, kwPath, "/maxItems", &MaxItemsKind{Got: len(arr), Want: *s.maxItems}))
	}
	if s.uniqueItems {
		if i, j, dup := findDuplicateItem(arr); dup {
			causes = append(causes, leafErr(s.url, loc, kwPath, "/uniqueItems", &UniqueItemsKind{Duplicates: [2]int{i, j}}))
		}
	}
	prefixLen := len(s.prefixItems)
	for i := 0; i < prefixLen && i < len(arr); i++ {
		ann.markItem(i)
		childLoc := append(slices.Clone(loc), strconv.Itoa(i))
		if err, _ := s.prefixItems[i].validate(arr[i], childLoc, kwPath+"/prefixItems/"+strconv.Itoa(i), nil, dynScopes); err != nil {
			causes = append(causes, err)
		}
	}
	if s.items != nil {
		ann.allItems = true
		for i := prefixLen; i < len(arr); i++ {
			childLoc := append(slices.Clone(loc), strconv.Itoa(i))
			if err, _ := s.items.validate(arr[i], childLoc, kwPath+"/items", nil, dynScopes); err != nil {
				causes = append(causes, err)
			}
		}
	}
	if s.contains != nil {
		matched := 0
		for i, item := range arr {
			childLoc := append(slices.Clone(loc), strconv.Itoa(i))
			if err, _ := s.contains.validate(item, childLoc, kwPath+"/contains", nil, dynScopes); err == nil {
				matched++
				ann.markItem(i)
			}
		}
		minNeed := 1
		if s.minContains != nil {
			minNeed = *s.minContains
		}
		if matched < minNeed || (s.maxContains != nil && matched > *s.maxContains) {
			causes = append(causes, leafErr(s.url, loc, kwPath, "/contains", &ContainsKind{Got: matched, Min: minNeed, Max: s.maxContains}))
		}
	}
	return causes, ann
}

func findDuplicateItem(arr []any) (int, int, bool) {
	for i := 0; i < len(arr); i++ {
		for j := i + 1; j < len(arr); j++ {
			if jsonEqual(arr[i], arr[j]) {
				return i, j, true
			}
		}
	}
	return 0, 0, false
}
