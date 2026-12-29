package jsonschema

import (
	"errors"
	"fmt"
	"strings"
)

type Compiler struct {
	defaultDraft *Draft
	loader       URLLoader
	resources    map[string]any
	anchors      map[string]map[string]any
	compiled     map[string]*Schema
}

func NewCompiler() *Compiler {
	return &Compiler{
		defaultDraft: Draft2020,
		resources:    make(map[string]any),
		anchors:      make(map[string]map[string]any),
		compiled:     make(map[string]*Schema),
	}
}

func (c *Compiler) DefaultDraft(d *Draft) {
	if d != nil {
		c.defaultDraft = d
	}
}

func (c *Compiler) UseLoader(loader URLLoader) {
	c.loader = loader
}

func (c *Compiler) AddResource(rawURL string, doc any) error {
	docURL, frag, _ := strings.Cut(rawURL, "#")
	if docURL == "" {
		return errors.New("schema resource URL must not be empty")
	}
	if frag != "" {
		return fmt.Errorf("schema resource URL %q must not contain a fragment", rawURL)
	}
	switch doc.(type) {
	case bool, map[string]any:
	default:
		return fmt.Errorf("schema resource %q must be a JSON object or boolean", rawURL)
	}
	c.resources[docURL] = doc
	return c.indexResource(docURL, doc, c.defaultDraft)
}

func (c *Compiler) indexResource(baseURL string, node any, draft *Draft) error {
	obj, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	if rawSchema, exists := obj["$schema"]; exists {
		s, ok := rawSchema.(string)
		if !ok {
			return fmt.Errorf("$schema at %s must be a string", baseURL)
		}
		d, err := parseDraftURI(s)
		if err != nil {
			return err
		}
		draft = d
	}
	curBase := baseURL
	if rawID, exists := obj["$id"]; exists {
		idStr, ok := rawID.(string)
		if !ok || strings.TrimSpace(idStr) == "" {
			return fmt.Errorf("$id at %s must be a non-empty string", baseURL)
		}
		resolved, frag, err := resolveURI(curBase, idStr)
		if err != nil {
			return fmt.Errorf("invalid $id %q at %s: %w", idStr, baseURL, err)
		}
		if frag != "" {
			return fmt.Errorf("$id %q at %s must not contain a non-empty fragment", idStr, baseURL)
		}
		curBase = resolved
		c.resources[curBase] = obj
	}
	if rawAnchor, exists := obj["$anchor"]; exists {
		aStr, ok := rawAnchor.(string)
		if !ok || !anchorRe.MatchString(aStr) {
			return fmt.Errorf("invalid $anchor %v at %s", rawAnchor, curBase)
		}
		if c.anchors[curBase] == nil {
			c.anchors[curBase] = make(map[string]any)
		}
		c.anchors[curBase][aStr] = obj
	}
	for _, mapKey := range []string{"$defs", "definitions", "properties", "patternProperties", "dependentSchemas"} {
		if sub, ok := obj[mapKey].(map[string]any); ok {
			for _, k := range sortedMapKeys(sub) {
				if err := c.indexResource(curBase, sub[k], draft); err != nil {
					return err
				}
			}
		}
	}
	if deps, ok := obj["dependencies"].(map[string]any); ok {
		for _, k := range sortedMapKeys(deps) {
			if err := c.indexResource(curBase, deps[k], draft); err != nil {
				return err
			}
		}
	}
	for _, arrKey := range []string{"allOf", "anyOf", "oneOf", "prefixItems"} {
		if arr, ok := obj[arrKey].([]any); ok {
			for _, item := range arr {
				if err := c.indexResource(curBase, item, draft); err != nil {
					return err
				}
			}
		}
	}
	for _, singleKey := range []string{
		"items", "additionalItems", "additionalProperties", "propertyNames",
		"contains", "not", "if", "then", "else", "unevaluatedProperties", "unevaluatedItems",
	} {
		child, exists := obj[singleKey]
		if !exists {
			continue
		}
		if singleKey == "items" {
			if arr, isArr := child.([]any); isArr {
				for _, item := range arr {
					if err := c.indexResource(curBase, item, draft); err != nil {
						return err
					}
				}
				continue
			}
		}
		if err := c.indexResource(curBase, child, draft); err != nil {
			return err
		}
	}
	return nil
}

func (c *Compiler) Compile(rawURL string) (*Schema, error) {
	docURL, frag, _ := strings.Cut(rawURL, "#")
	if docURL == "" {
		return nil, errors.New("compile URL must not be empty")
	}
	sch, err := c.compileTarget(docURL, frag, c.defaultDraft)
	if err != nil {
		return nil, err
	}
	if err := checkDirectRefCycle(sch); err != nil {
		return nil, err
	}
	return sch, nil
}

func (c *Compiler) loadResource(docURL string) (any, error) {
	if doc, ok := c.resources[docURL]; ok {
		return doc, nil
	}
	if c.loader == nil {
		return nil, fmt.Errorf("schema resource %q not found", docURL)
	}
	doc, err := c.loader.Load(docURL)
	if err != nil {
		return nil, err
	}
	if err := c.AddResource(docURL, doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func (c *Compiler) compileTarget(docURL, frag string, draft *Draft) (*Schema, error) {
	cacheKey := docURL + "#" + frag
	if existing, ok := c.compiled[cacheKey]; ok {
		return existing, nil
	}
	doc, err := c.loadResource(docURL)
	if err != nil {
		return nil, err
	}
	if rootObj, ok := doc.(map[string]any); ok {
		if rawSchema, exists := rootObj["$schema"]; exists {
			s, ok := rawSchema.(string)
			if !ok {
				return nil, fmt.Errorf("$schema at %s must be a string", docURL)
			}
			d, err := parseDraftURI(s)
			if err != nil {
				return nil, err
			}
			draft = d
		}
	}
	var target any
	if frag == "" {
		target = doc
	} else if strings.HasPrefix(frag, "/") {
		target, err = resolveJSONPointer(doc, frag)
		if err != nil {
			return nil, fmt.Errorf("resolve pointer %q in %s: %w", frag, docURL, err)
		}
	} else {
		anchorNode, ok := c.anchors[docURL][frag]
		if !ok {
			return nil, fmt.Errorf("unresolved anchor #%s in %s", frag, docURL)
		}
		target = anchorNode
	}
	sch := &Schema{url: cacheKey, draft: draft}
	c.compiled[cacheKey] = sch
	if err := c.populateSchema(sch, target, docURL, frag, draft); err != nil {
		delete(c.compiled, cacheKey)
		return nil, err
	}
	return sch, nil
}

func (c *Compiler) compileSubschema(node any, baseURL, ptr string, draft *Draft) (*Schema, error) {
	cacheKey := baseURL + "#" + ptr
	if existing, ok := c.compiled[cacheKey]; ok {
		return existing, nil
	}
	sch := &Schema{url: cacheKey, draft: draft}
	c.compiled[cacheKey] = sch
	if err := c.populateSchema(sch, node, baseURL, ptr, draft); err != nil {
		delete(c.compiled, cacheKey)
		return nil, err
	}
	return sch, nil
}

func (c *Compiler) populateSchema(sch *Schema, node any, baseURL, ptr string, draft *Draft) error {
	if b, ok := node.(bool); ok {
		v := b
		sch.boolSchema = &v
		return nil
	}
	obj, ok := node.(map[string]any)
	if !ok {
		return fmt.Errorf("schema at %s#%s must be a boolean or object, got %T", baseURL, ptr, node)
	}
	if rawSchema, exists := obj["$schema"]; exists {
		s, ok := rawSchema.(string)
		if !ok {
			return fmt.Errorf("$schema at %s#%s must be a string", baseURL, ptr)
		}
		d, err := parseDraftURI(s)
		if err != nil {
			return err
		}
		draft = d
		sch.draft = d
	}
	if rawID, exists := obj["$id"]; exists {
		idStr, ok := rawID.(string)
		if !ok || strings.TrimSpace(idStr) == "" {
			return fmt.Errorf("$id at %s#%s must be a non-empty string", baseURL, ptr)
		}
		resolved, frag, err := resolveURI(baseURL, idStr)
		if err != nil || frag != "" {
			return fmt.Errorf("invalid $id %q at %s#%s", idStr, baseURL, ptr)
		}
		baseURL = resolved
		ptr = ""
		if _, exists := c.compiled[baseURL+"#"]; !exists {
			c.compiled[baseURL+"#"] = sch
		}
	}
	if err := validateAnnotationTypes(obj, baseURL, ptr); err != nil {
		return err
	}
	if err := c.compileDefs(obj, baseURL, ptr, draft); err != nil {
		return err
	}
	if rawRef, exists := obj["$ref"]; exists {
		refStr, ok := rawRef.(string)
		if !ok {
			return fmt.Errorf("$ref at %s#%s must be a string", baseURL, ptr)
		}
		targetDoc, targetFrag, err := resolveURI(baseURL, refStr)
		if err != nil {
			return fmt.Errorf("invalid $ref %q at %s#%s: %w", refStr, baseURL, ptr, err)
		}
		targetSch, err := c.compileTarget(targetDoc, targetFrag, draft)
		if err != nil {
			return err
		}
		sch.ref = targetSch
		sch.refRaw = refStr
		if draft.version == 7 {
			return nil
		}
	}
	if err := c.compileTypeAndValue(sch, obj, baseURL, ptr); err != nil {
		return err
	}
	if err := c.compileNumericAndString(sch, obj, baseURL, ptr); err != nil {
		return err
	}
	if err := c.compileArrayKeywords(sch, obj, baseURL, ptr, draft); err != nil {
		return err
	}
	if err := c.compileObjectKeywords(sch, obj, baseURL, ptr, draft); err != nil {
		return err
	}
	return c.compileCombinators(sch, obj, baseURL, ptr, draft)
}
