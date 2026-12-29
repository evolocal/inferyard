package jsonschema

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func parseDraftURI(uri string) (*Draft, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(uri), "#")
	switch trimmed {
	case "https://json-schema.org/draft/2020-12/schema", "http://json-schema.org/draft/2020-12/schema":
		return Draft2020, nil
	case "https://json-schema.org/draft/2019-09/schema", "http://json-schema.org/draft/2019-09/schema":
		return Draft2019, nil
	case "https://json-schema.org/draft-07/schema", "http://json-schema.org/draft-07/schema":
		return Draft7, nil
	case "https://json-schema.org/draft-06/schema", "http://json-schema.org/draft-06/schema":
		return Draft6, nil
	case "https://json-schema.org/draft-04/schema", "http://json-schema.org/draft-04/schema":
		return Draft4, nil
	default:
		return nil, fmt.Errorf("unsupported $schema %q", uri)
	}
}

func parseUniqueStringArray(raw any, field, baseURL, ptr string) ([]string, error) {
	arr, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s at %s#%s must be an array of strings", field, baseURL, ptr)
	}
	seen := make(map[string]bool, len(arr))
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s at %s#%s must contain only strings", field, baseURL, ptr)
		}
		if seen[s] {
			return nil, fmt.Errorf("%s at %s#%s contains duplicate entry %q", field, baseURL, ptr, s)
		}
		seen[s] = true
		out = append(out, s)
	}
	return out, nil
}

func resolveURI(base, ref string) (string, string, error) {
	baseDoc, _, _ := strings.Cut(base, "#")
	refDoc, frag, _ := strings.Cut(ref, "#")
	if refDoc == "" {
		return baseDoc, frag, nil
	}
	refU, err := url.Parse(refDoc)
	if err != nil {
		return "", "", err
	}
	if refU.IsAbs() {
		return refDoc, frag, nil
	}
	baseU, err := url.Parse(baseDoc)
	if err != nil {
		return "", "", err
	}
	if baseU.Opaque != "" {
		return "", "", fmt.Errorf("cannot resolve relative reference %q against opaque base %q", ref, base)
	}
	resolved := baseU.ResolveReference(refU)
	resolved.Fragment = ""
	return resolved.String(), frag, nil
}

func resolveJSONPointer(doc any, pointer string) (any, error) {
	if pointer == "" {
		return doc, nil
	}
	decoded, err := url.PathUnescape(pointer)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(decoded, "/") {
		return nil, fmt.Errorf("invalid JSON pointer %q", pointer)
	}
	cur := doc
	for _, rawSeg := range strings.Split(decoded[1:], "/") {
		seg, err := unescapePointerToken(rawSeg)
		if err != nil {
			return nil, err
		}
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[seg]
			if !ok {
				return nil, fmt.Errorf("missing key %q in pointer %q", seg, pointer)
			}
			cur = next
		case []any:
			idx, err := parsePointerIndex(seg, len(node))
			if err != nil {
				return nil, err
			}
			cur = node[idx]
		default:
			return nil, fmt.Errorf("cannot traverse %T at segment %q in pointer %q", cur, seg, pointer)
		}
	}
	return cur, nil
}

func unescapePointerToken(seg string) (string, error) {
	var b strings.Builder
	b.Grow(len(seg))
	for i := 0; i < len(seg); i++ {
		if seg[i] != '~' {
			b.WriteByte(seg[i])
			continue
		}
		if i+1 >= len(seg) {
			return "", fmt.Errorf("invalid escape sequence in JSON pointer token %q", seg)
		}
		switch seg[i+1] {
		case '0':
			b.WriteByte('~')
		case '1':
			b.WriteByte('/')
		default:
			return "", fmt.Errorf("invalid escape ~%c in JSON pointer token %q", seg[i+1], seg)
		}
		i++
	}
	return b.String(), nil
}

func parsePointerIndex(seg string, length int) (int, error) {
	if seg == "" || (len(seg) > 1 && seg[0] == '0') {
		return 0, fmt.Errorf("invalid array index %q", seg)
	}
	idx, err := strconv.Atoi(seg)
	if err != nil || idx < 0 || idx >= length {
		return 0, fmt.Errorf("array index %q out of range", seg)
	}
	return idx, nil
}

func checkDirectRefCycle(root *Schema) error {
	visited := make(map[*Schema]bool)
	var walk func(s *Schema) error
	walk = func(s *Schema) error {
		if s == nil || visited[s] {
			return nil
		}
		visited[s] = true
		seen := map[*Schema]bool{s: true}
		for cur := s.ref; cur != nil; cur = cur.ref {
			if seen[cur] {
				return fmt.Errorf("circular $ref chain at %s", cur.url)
			}
			seen[cur] = true
		}
		for _, child := range s.directChildren() {
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(root)
}

func (s *Schema) directChildren() []*Schema {
	var out []*Schema
	if s.ref != nil {
		out = append(out, s.ref)
	}
	if s.dynRefFallback != nil {
		out = append(out, s.dynRefFallback)
	}
	out = append(out, s.prefixItems...)
	if s.items != nil {
		out = append(out, s.items)
	}
	if s.contains != nil {
		out = append(out, s.contains)
	}
	for _, k := range s.propertyKeys {
		out = append(out, s.properties[k])
	}
	for _, pp := range s.patternProperties {
		out = append(out, pp.schema)
	}
	if s.additionalProperties != nil {
		out = append(out, s.additionalProperties)
	}
	if s.propertyNames != nil {
		out = append(out, s.propertyNames)
	}
	for _, ds := range s.dependentSchemas {
		out = append(out, ds.schema)
	}
	out = append(out, s.allOf...)
	out = append(out, s.anyOf...)
	out = append(out, s.oneOf...)
	for _, extra := range []*Schema{s.not, s.ifSch, s.then, s.elseS, s.unevaluatedProperties, s.unevaluatedItems} {
		if extra != nil {
			out = append(out, extra)
		}
	}
	return out
}
