package jsonschema

import (
	"math/big"
	"regexp"
)

type Draft struct {
	version int
	uri     string
}

var (
	Draft2020 = &Draft{version: 2020, uri: "https://json-schema.org/draft/2020-12/schema"}
	Draft2019 = &Draft{version: 2019, uri: "https://json-schema.org/draft/2019-09/schema"}
	Draft7    = &Draft{version: 7, uri: "http://json-schema.org/draft-07/schema#"}
	Draft6    = &Draft{version: 6, uri: "http://json-schema.org/draft-06/schema#"}
	Draft4    = &Draft{version: 4, uri: "http://json-schema.org/draft-04/schema#"}
)

type URLLoader interface {
	Load(url string) (any, error)
}

type patternProp struct {
	pattern string
	re      *regexp.Regexp
	schema  *Schema
}

type depRequired struct {
	property string
	required []string
}

type depSchema struct {
	property string
	schema   *Schema
}

type Schema struct {
	url   string
	draft *Draft

	boolSchema *bool

	ref            *Schema
	refRaw         string
	dynRefAnchor   string
	dynRefKeyword  string
	dynRefFallback *Schema
	resDynAnchors  map[string]*Schema

	types []string

	hasConst bool
	constVal any

	hasEnum  bool
	enumVals []any

	minimum          *big.Rat
	maximum          *big.Rat
	exclusiveMinimum *big.Rat
	exclusiveMaximum *big.Rat
	multipleOf       *big.Rat

	minLength  *int
	maxLength  *int
	patternRaw string
	patternRe  *regexp.Regexp

	minItems    *int
	maxItems    *int
	uniqueItems bool
	prefixItems []*Schema
	items       *Schema
	contains    *Schema
	minContains *int
	maxContains *int

	minProperties        *int
	maxProperties        *int
	required             []string
	propertyKeys         []string
	properties           map[string]*Schema
	patternProperties    []patternProp
	additionalProperties *Schema
	propertyNames        *Schema
	dependentRequired    []depRequired
	dependentSchemas     []depSchema

	allOf []*Schema
	anyOf []*Schema
	oneOf []*Schema
	not   *Schema
	ifSch *Schema
	then  *Schema
	elseS *Schema

	unevaluatedProperties *Schema
	unevaluatedItems      *Schema
}

func (s *Schema) Validate(v any) error {
	if s == nil {
		return nil
	}
	err, _ := s.validate(v, nil, "", nil, nil)
	if err == nil {
		return nil
	}
	return err
}
