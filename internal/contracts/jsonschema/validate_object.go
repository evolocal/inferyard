package jsonschema

import (
	"slices"
	"strconv"
)

func (s *Schema) validateObject(obj map[string]any, loc []string, kwPath string, active []*Schema, dynScopes []map[string]*Schema) ([]*ValidationError, evalAnnotation) {
	var causes []*ValidationError
	var ann evalAnnotation
	if s.minProperties != nil && len(obj) < *s.minProperties {
		causes = append(causes, leafErr(s.url, loc, kwPath, "/minProperties", &MinPropertiesKind{Got: len(obj), Want: *s.minProperties}))
	}
	if s.maxProperties != nil && len(obj) > *s.maxProperties {
		causes = append(causes, leafErr(s.url, loc, kwPath, "/maxProperties", &MaxPropertiesKind{Got: len(obj), Want: *s.maxProperties}))
	}
	if len(s.required) > 0 {
		var missing []string
		for _, k := range s.required {
			if _, ok := obj[k]; !ok {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			causes = append(causes, leafErr(s.url, loc, kwPath, "/required", &RequiredKind{Missing: missing}))
		}
	}
	for _, dr := range s.dependentRequired {
		if _, exists := obj[dr.property]; !exists {
			continue
		}
		var missing []string
		for _, reqKey := range dr.required {
			if _, ok := obj[reqKey]; !ok {
				missing = append(missing, reqKey)
			}
		}
		if len(missing) > 0 {
			causes = append(causes, leafErr(s.url, loc, kwPath, "/dependentRequired/"+escapePointerToken(dr.property), &DependentRequiredKind{Property: dr.property, Missing: missing}))
		}
	}
	for _, ds := range s.dependentSchemas {
		if _, exists := obj[ds.property]; !exists {
			continue
		}
		if err, subAnn := ds.schema.validate(obj, loc, kwPath+"/dependentSchemas/"+escapePointerToken(ds.property), active, dynScopes); err != nil {
			causes = append(causes, err)
		} else {
			ann.merge(subAnn)
		}
	}
	objKeys := sortedMapKeys(obj)
	if s.propertyNames != nil {
		for _, k := range objKeys {
			if err, _ := s.propertyNames.validate(k, loc, kwPath+"/propertyNames", nil, dynScopes); err != nil {
				causes = append(causes, &ValidationError{
					SchemaURL:        s.url,
					InstanceLocation: slices.Clone(loc),
					KeywordLocation:  kwPath + "/propertyNames",
					SchemaKeyword:    "/propertyNames",
					ErrorKind:        &PropertyNamesKind{Property: k},
					Causes:           []*ValidationError{err},
				})
			}
		}
	}
	matchedProps := make(map[string]bool, len(obj))
	for _, k := range s.propertyKeys {
		val, exists := obj[k]
		if !exists {
			continue
		}
		matchedProps[k] = true
		ann.markProp(k)
		childLoc := append(slices.Clone(loc), k)
		if err, _ := s.properties[k].validate(val, childLoc, kwPath+"/properties/"+escapePointerToken(k), nil, dynScopes); err != nil {
			causes = append(causes, err)
		}
	}
	for _, pp := range s.patternProperties {
		for _, k := range objKeys {
			if !pp.re.MatchString(k) {
				continue
			}
			matchedProps[k] = true
			ann.markProp(k)
			childLoc := append(slices.Clone(loc), k)
			if err, _ := pp.schema.validate(obj[k], childLoc, kwPath+"/patternProperties/"+escapePointerToken(pp.pattern), nil, dynScopes); err != nil {
				causes = append(causes, err)
			}
		}
	}
	if s.additionalProperties != nil {
		var extraKeys []string
		for _, k := range objKeys {
			if !matchedProps[k] {
				extraKeys = append(extraKeys, k)
			}
		}
		if len(extraKeys) > 0 {
			if s.additionalProperties.boolSchema != nil && !*s.additionalProperties.boolSchema {
				causes = append(causes, leafErr(s.url, loc, kwPath, "/additionalProperties", &AdditionalPropertiesKind{Properties: extraKeys}))
			} else {
				for _, k := range extraKeys {
					ann.markProp(k)
					childLoc := append(slices.Clone(loc), k)
					if err, _ := s.additionalProperties.validate(obj[k], childLoc, kwPath+"/additionalProperties", nil, dynScopes); err != nil {
						causes = append(causes, err)
					}
				}
			}
		}
	}
	return causes, ann
}

func (s *Schema) validateCombinators(v any, loc []string, kwPath string, active []*Schema, dynScopes []map[string]*Schema) ([]*ValidationError, evalAnnotation) {
	var causes []*ValidationError
	var ann evalAnnotation
	if len(s.allOf) > 0 {
		var subErrs []*ValidationError
		for i, sub := range s.allOf {
			err, subAnn := sub.validate(v, loc, kwPath+"/allOf/"+strconv.Itoa(i), active, dynScopes)
			if err != nil {
				subErrs = append(subErrs, err)
			} else {
				ann.merge(subAnn)
			}
		}
		if len(subErrs) > 0 {
			causes = append(causes, &ValidationError{
				SchemaURL:        s.url,
				InstanceLocation: slices.Clone(loc),
				KeywordLocation:  kwPath + "/allOf",
				SchemaKeyword:    "/allOf",
				ErrorKind:        &AllOfKind{},
				Causes:           subErrs,
			})
		}
	}
	if len(s.anyOf) > 0 {
		var subErrs []*ValidationError
		matched := false
		for i, sub := range s.anyOf {
			err, subAnn := sub.validate(v, loc, kwPath+"/anyOf/"+strconv.Itoa(i), active, dynScopes)
			if err == nil {
				matched = true
				ann.merge(subAnn)
			} else {
				subErrs = append(subErrs, err)
			}
		}
		if !matched {
			causes = append(causes, &ValidationError{
				SchemaURL:        s.url,
				InstanceLocation: slices.Clone(loc),
				KeywordLocation:  kwPath + "/anyOf",
				SchemaKeyword:    "/anyOf",
				ErrorKind:        &AnyOfKind{},
				Causes:           subErrs,
			})
		}
	}
	if len(s.oneOf) > 0 {
		var subErrs []*ValidationError
		var matchedIdx []int
		var matchedAnn evalAnnotation
		for i, sub := range s.oneOf {
			err, subAnn := sub.validate(v, loc, kwPath+"/oneOf/"+strconv.Itoa(i), active, dynScopes)
			if err == nil {
				matchedIdx = append(matchedIdx, i)
				matchedAnn.merge(subAnn)
			} else {
				subErrs = append(subErrs, err)
			}
		}
		if len(matchedIdx) == 1 {
			ann.merge(matchedAnn)
		} else if len(matchedIdx) > 1 {
			causes = append(causes, leafErr(s.url, loc, kwPath, "/oneOf", &OneOfKind{Subschemas: matchedIdx}))
		} else {
			causes = append(causes, &ValidationError{
				SchemaURL:        s.url,
				InstanceLocation: slices.Clone(loc),
				KeywordLocation:  kwPath + "/oneOf",
				SchemaKeyword:    "/oneOf",
				ErrorKind:        &OneOfKind{},
				Causes:           subErrs,
			})
		}
	}
	if s.not != nil {
		if err, _ := s.not.validate(v, loc, kwPath+"/not", active, dynScopes); err == nil {
			causes = append(causes, leafErr(s.url, loc, kwPath, "/not", &NotKind{}))
		}
	}
	if s.ifSch != nil {
		ifErr, ifAnn := s.ifSch.validate(v, loc, kwPath+"/if", active, dynScopes)
		if ifErr == nil {
			ann.merge(ifAnn)
			if s.then != nil {
				if err, thenAnn := s.then.validate(v, loc, kwPath+"/then", active, dynScopes); err != nil {
					causes = append(causes, err)
				} else {
					ann.merge(thenAnn)
				}
			}
		} else if s.elseS != nil {
			if err, elseAnn := s.elseS.validate(v, loc, kwPath+"/else", active, dynScopes); err != nil {
				causes = append(causes, err)
			} else {
				ann.merge(elseAnn)
			}
		}
	}
	return causes, ann
}

func (s *Schema) validateUnevaluatedProperties(obj map[string]any, loc []string, kwPath string, ann evalAnnotation, dynScopes []map[string]*Schema) ([]*ValidationError, evalAnnotation) {
	var causes []*ValidationError
	var out evalAnnotation
	var uneval []string
	for _, k := range sortedMapKeys(obj) {
		if !ann.props[k] {
			uneval = append(uneval, k)
		}
	}
	if len(uneval) == 0 {
		return nil, out
	}
	if s.unevaluatedProperties.boolSchema != nil && !*s.unevaluatedProperties.boolSchema {
		return []*ValidationError{leafErr(s.url, loc, kwPath, "/unevaluatedProperties", &UnevaluatedPropertiesKind{Properties: uneval})}, out
	}
	for _, k := range uneval {
		out.markProp(k)
		childLoc := append(slices.Clone(loc), k)
		if err, _ := s.unevaluatedProperties.validate(obj[k], childLoc, kwPath+"/unevaluatedProperties", nil, dynScopes); err != nil {
			causes = append(causes, err)
		}
	}
	return causes, out
}

func (s *Schema) validateUnevaluatedItems(arr []any, loc []string, kwPath string, ann evalAnnotation, dynScopes []map[string]*Schema) ([]*ValidationError, evalAnnotation) {
	var causes []*ValidationError
	var out evalAnnotation
	if ann.allItems {
		return nil, out
	}
	for i := range arr {
		if ann.items[i] {
			continue
		}
		if s.unevaluatedItems.boolSchema != nil && !*s.unevaluatedItems.boolSchema {
			causes = append(causes, leafErr(s.url, append(slices.Clone(loc), strconv.Itoa(i)), kwPath, "/unevaluatedItems", &UnevaluatedItemsKind{}))
			continue
		}
		out.markItem(i)
		childLoc := append(slices.Clone(loc), strconv.Itoa(i))
		if err, _ := s.unevaluatedItems.validate(arr[i], childLoc, kwPath+"/unevaluatedItems", nil, dynScopes); err != nil {
			causes = append(causes, err)
		}
	}
	return causes, out
}
