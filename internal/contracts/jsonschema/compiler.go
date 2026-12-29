package jsonschema

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const recursiveAnchorKey = "\x00recursive"

type Compiler struct {
	defaultDraft       *Draft
	loader             URLLoader
	resources          map[string]any
	anchors            map[string]map[string]any
	dynamicAnchors     map[string]map[string]any
	anchorPtrs         map[string]map[string]string
	compiledDynAnchors map[string]map[string]*Schema
	compiled           map[string]*Schema
}

func NewCompiler() *Compiler {
	return &Compiler{
		defaultDraft:       Draft2020,
		resources:          make(map[string]any),
		anchors:            make(map[string]map[string]any),
		dynamicAnchors:     make(map[string]map[string]any),
		anchorPtrs:         make(map[string]map[string]string),
		compiledDynAnchors: make(map[string]map[string]*Schema),
		compiled:           make(map[string]*Schema),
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
	return c.indexResource(docURL, "", doc, c.defaultDraft)
}

func (c *Compiler) recordAnchorPtr(baseURL, name, ptr string) {
	if c.anchorPtrs[baseURL] == nil {
		c.anchorPtrs[baseURL] = make(map[string]string)
	}
	c.anchorPtrs[baseURL][name] = ptr
}

func (c *Compiler) indexResource(baseURL, ptr string, node any, draft *Draft) error {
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
	curPtr := ptr
	idKey := "$id"
	if draft.version == 4 {
		if _, hasDollarID := obj["$id"]; !hasDollarID {
			idKey = "id"
		}
	}
	if rawID, exists := obj[idKey]; exists {
		idStr, ok := rawID.(string)
		if !ok || strings.TrimSpace(idStr) == "" {
			return fmt.Errorf("%s at %s must be a non-empty string", idKey, baseURL)
		}
		resolved, frag, err := resolveURI(curBase, idStr)
		if err != nil {
			return fmt.Errorf("invalid %s %q at %s: %w", idKey, idStr, baseURL, err)
		}
		if frag != "" {
			if draft.version <= 7 && anchorRe.MatchString(frag) {
				if c.anchors[resolved] == nil {
					c.anchors[resolved] = make(map[string]any)
				}
				c.anchors[resolved][frag] = obj
				c.recordAnchorPtr(resolved, frag, curPtr)
			} else {
				return fmt.Errorf("%s %q at %s must not contain a non-empty fragment", idKey, idStr, baseURL)
			}
		} else {
			curBase = resolved
			curPtr = ""
			c.resources[curBase] = obj
		}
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
		c.recordAnchorPtr(curBase, aStr, curPtr)
	}
	if rawDynAnchor, exists := obj["$dynamicAnchor"]; exists {
		aStr, ok := rawDynAnchor.(string)
		if !ok || !anchorRe.MatchString(aStr) {
			return fmt.Errorf("invalid $dynamicAnchor %v at %s", rawDynAnchor, curBase)
		}
		if c.dynamicAnchors[curBase] == nil {
			c.dynamicAnchors[curBase] = make(map[string]any)
		}
		c.dynamicAnchors[curBase][aStr] = obj
		c.recordAnchorPtr(curBase, aStr, curPtr)
	}
	if rawRecAnchor, exists := obj["$recursiveAnchor"]; exists {
		b, ok := rawRecAnchor.(bool)
		if !ok {
			return fmt.Errorf("$recursiveAnchor at %s must be a boolean", curBase)
		}
		if b {
			if c.dynamicAnchors[curBase] == nil {
				c.dynamicAnchors[curBase] = make(map[string]any)
			}
			c.dynamicAnchors[curBase][recursiveAnchorKey] = obj
			c.recordAnchorPtr(curBase, recursiveAnchorKey, curPtr)
		}
	}
	for _, mapKey := range []string{"$defs", "definitions", "properties", "patternProperties", "dependentSchemas"} {
		if sub, ok := obj[mapKey].(map[string]any); ok {
			for _, k := range sortedMapKeys(sub) {
				childPtr := curPtr + "/" + escapePointerToken(mapKey) + "/" + escapePointerToken(k)
				if err := c.indexResource(curBase, childPtr, sub[k], draft); err != nil {
					return err
				}
			}
		}
	}
	if deps, ok := obj["dependencies"].(map[string]any); ok {
		for _, k := range sortedMapKeys(deps) {
			childPtr := curPtr + "/dependencies/" + escapePointerToken(k)
			if err := c.indexResource(curBase, childPtr, deps[k], draft); err != nil {
				return err
			}
		}
	}
	for _, arrKey := range []string{"allOf", "anyOf", "oneOf", "prefixItems"} {
		if arr, ok := obj[arrKey].([]any); ok {
			for idx, item := range arr {
				childPtr := curPtr + "/" + arrKey + "/" + strconv.Itoa(idx)
				if err := c.indexResource(curBase, childPtr, item, draft); err != nil {
					return err
				}
			}
		}
	}
	for _, singleKey := range []string{
		"items", "additionalItems", "additionalProperties", "propertyNames",
		"contains", "not", "if", "then", "else", "unevaluatedProperties", "unevaluatedItems", "contentSchema",
	} {
		child, exists := obj[singleKey]
		if !exists {
			continue
		}
		if singleKey == "items" {
			if arr, isArr := child.([]any); isArr {
				for idx, item := range arr {
					childPtr := curPtr + "/items/" + strconv.Itoa(idx)
					if err := c.indexResource(curBase, childPtr, item, draft); err != nil {
						return err
					}
				}
				continue
			}
		}
		if err := c.indexResource(curBase, curPtr+"/"+singleKey, child, draft); err != nil {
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
	actualPtr := frag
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
			anchorNode, ok = c.dynamicAnchors[docURL][frag]
		}
		if !ok {
			return nil, fmt.Errorf("unresolved anchor #%s in %s", frag, docURL)
		}
		target = anchorNode
		actualPtr = c.anchorPtrs[docURL][frag]
	}
	canonKey := docURL + "#" + actualPtr
	if existing, ok := c.compiled[canonKey]; ok {
		c.compiled[cacheKey] = existing
		return existing, nil
	}
	sch := &Schema{url: canonKey, draft: draft}
	c.compiled[canonKey] = sch
	c.compiled[cacheKey] = sch
	if err := c.populateSchema(sch, target, docURL, actualPtr, draft); err != nil {
		delete(c.compiled, canonKey)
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
	idKey := "$id"
	if draft.version == 4 {
		if _, hasDollarID := obj["$id"]; !hasDollarID {
			idKey = "id"
		}
	}
	if rawID, exists := obj[idKey]; exists {
		idStr, ok := rawID.(string)
		if !ok || strings.TrimSpace(idStr) == "" {
			return fmt.Errorf("%s at %s#%s must be a non-empty string", idKey, baseURL, ptr)
		}
		resolved, frag, err := resolveURI(baseURL, idStr)
		if err != nil {
			return fmt.Errorf("invalid %s %q at %s#%s", idKey, idStr, baseURL, ptr)
		}
		if frag == "" {
			baseURL = resolved
			ptr = ""
			sch.url = baseURL + "#"
			if _, exists := c.compiled[baseURL+"#"]; !exists {
				c.compiled[baseURL+"#"] = sch
			}
		} else if draft.version > 7 || !anchorRe.MatchString(frag) {
			return fmt.Errorf("invalid %s %q at %s#%s", idKey, idStr, baseURL, ptr)
		}
	}
	if err := c.ensureResourceDynAnchors(sch, baseURL, draft); err != nil {
		return err
	}
	if err := validateAnnotationTypes(obj, baseURL, ptr); err != nil {
		return err
	}
	if rawCS, exists := obj["contentSchema"]; exists {
		if _, err := c.compileSubschema(rawCS, baseURL, ptr+"/contentSchema", draft); err != nil {
			return err
		}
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
		if draft.version <= 7 {
			return nil
		}
	}
	if err := c.compileDynamicRef(sch, obj, baseURL, ptr, draft); err != nil {
		return err
	}
	if err := c.compileTypeAndValue(sch, obj, baseURL, ptr); err != nil {
		return err
	}
	if err := c.compileNumericAndString(sch, obj, baseURL, ptr, draft); err != nil {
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

func (c *Compiler) ensureResourceDynAnchors(sch *Schema, baseURL string, draft *Draft) error {
	dynNodes := c.dynamicAnchors[baseURL]
	if len(dynNodes) == 0 {
		return nil
	}
	if existing, ok := c.compiledDynAnchors[baseURL]; ok {
		sch.resDynAnchors = existing
		return nil
	}
	compiledMap := make(map[string]*Schema, len(dynNodes))
	c.compiledDynAnchors[baseURL] = compiledMap
	sch.resDynAnchors = compiledMap
	for _, name := range sortedMapKeys(dynNodes) {
		var target *Schema
		var err error
		if name == recursiveAnchorKey {
			target, err = c.compileTarget(baseURL, "", draft)
		} else {
			target, err = c.compileTarget(baseURL, name, draft)
		}
		if err != nil {
			return err
		}
		compiledMap[name] = target
	}
	return nil
}

func (c *Compiler) compileDynamicRef(sch *Schema, obj map[string]any, baseURL, ptr string, draft *Draft) error {
	if rawDynRef, exists := obj["$dynamicRef"]; exists {
		refStr, ok := rawDynRef.(string)
		if !ok {
			return fmt.Errorf("$dynamicRef at %s#%s must be a string", baseURL, ptr)
		}
		targetDoc, targetFrag, err := resolveURI(baseURL, refStr)
		if err != nil {
			return fmt.Errorf("invalid $dynamicRef %q at %s#%s: %w", refStr, baseURL, ptr, err)
		}
		fallback, err := c.compileTarget(targetDoc, targetFrag, draft)
		if err != nil {
			return err
		}
		sch.dynRefFallback = fallback
		sch.dynRefKeyword = "/$dynamicRef"
		if targetFrag != "" && !strings.HasPrefix(targetFrag, "/") {
			if _, isDyn := c.dynamicAnchors[targetDoc][targetFrag]; isDyn {
				sch.dynRefAnchor = targetFrag
			}
		}
	}
	if rawRecRef, exists := obj["$recursiveRef"]; exists {
		refStr, ok := rawRecRef.(string)
		if !ok || refStr != "#" {
			return fmt.Errorf("$recursiveRef at %s#%s must be \"#\"", baseURL, ptr)
		}
		fallback, err := c.compileTarget(baseURL, "", draft)
		if err != nil {
			return err
		}
		sch.dynRefFallback = fallback
		sch.dynRefKeyword = "/$recursiveRef"
		if _, isRec := c.dynamicAnchors[baseURL][recursiveAnchorKey]; isRec {
			sch.dynRefAnchor = recursiveAnchorKey
		}
	}
	return nil
}
