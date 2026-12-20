package canonicaljson

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

type structFieldSpec struct {
	name      string
	index     []int
	tag       bool
	omitEmpty bool
	omitZero  bool
	quoted    bool
}

type structFieldsResult struct {
	fields []structFieldSpec
	err    error
}

var structFieldsCache sync.Map // reflect.Type -> structFieldsResult

func cachedStructFields(t reflect.Type) structFieldsResult {
	if cached, ok := structFieldsCache.Load(t); ok {
		return cached.(structFieldsResult)
	}
	res := computeStructFields(t)
	structFieldsCache.Store(t, res)
	return res
}

func computeStructFields(root reflect.Type) structFieldsResult {
	type queueItem struct {
		typ   reflect.Type
		index []int
	}
	var candidates []structFieldSpec
	visited := map[reflect.Type]bool{root: true}
	current := []queueItem{{typ: root}}

	for len(current) > 0 {
		var next []queueItem
		for _, item := range current {
			for i := 0; i < item.typ.NumField(); i++ {
				sf := item.typ.Field(i)
				if sf.PkgPath != "" {
					if !sf.Anonymous {
						continue
					}
					ft := sf.Type
					if ft.Kind() == reflect.Ptr {
						ft = ft.Elem()
					}
					if ft.Kind() != reflect.Struct {
						continue
					}
				}
				tag := sf.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, hasName, omitEmpty, omitZero, quoted := parseJSONTag(tag)
				if hasName && !utf8.ValidString(name) {
					return structFieldsResult{err: fmt.Errorf("invalid UTF-8 in JSON struct tag %q", name)}
				}
				index := make([]int, len(item.index)+1)
				copy(index, item.index)
				index[len(item.index)] = i

				ft := sf.Type
				if ft.Kind() == reflect.Ptr {
					ft = ft.Elem()
				}
				if !hasName && sf.Anonymous && ft.Kind() == reflect.Struct {
					if !visited[ft] {
						visited[ft] = true
						next = append(next, queueItem{typ: ft, index: index})
					}
					continue
				}
				if !hasName {
					name = sf.Name
				}
				if !utf8.ValidString(name) {
					return structFieldsResult{err: fmt.Errorf("invalid UTF-8 in JSON object key %q", name)}
				}
				candidates = append(candidates, structFieldSpec{
					name:      name,
					index:     index,
					tag:       hasName,
					omitEmpty: omitEmpty,
					omitZero:  omitZero,
					quoted:    quoted,
				})
			}
		}
		current = next
	}

	resolved := resolveDominantFields(candidates)
	slices.SortFunc(resolved, func(a, b structFieldSpec) int {
		return cmp.Compare(a.name, b.name)
	})
	return structFieldsResult{fields: resolved}
}

func parseJSONTag(tag string) (name string, hasName bool, omitEmpty, omitZero, quoted bool) {
	if tag == "" {
		return "", false, false, false, false
	}
	name, opts, _ := strings.Cut(tag, ",")
	hasName = name != ""
	for opts != "" {
		var opt string
		opt, opts, _ = strings.Cut(opts, ",")
		switch opt {
		case "omitempty":
			omitEmpty = true
		case "omitzero":
			omitZero = true
		case "string":
			quoted = true
		}
	}
	return name, hasName, omitEmpty, omitZero, quoted
}

func resolveDominantFields(candidates []structFieldSpec) []structFieldSpec {
	slices.SortFunc(candidates, func(a, b structFieldSpec) int {
		if c := cmp.Compare(a.name, b.name); c != 0 {
			return c
		}
		if c := cmp.Compare(len(a.index), len(b.index)); c != 0 {
			return c
		}
		if a.tag != b.tag {
			if a.tag {
				return -1
			}
			return 1
		}
		return slices.Compare(a.index, b.index)
	})
	out := make([]structFieldSpec, 0, len(candidates))
	for i := 0; i < len(candidates); {
		j := i + 1
		for j < len(candidates) && candidates[j].name == candidates[i].name {
			j++
		}
		group := candidates[i:j]
		if len(group) == 1 ||
			len(group[0].index) < len(group[1].index) ||
			(group[0].tag && !group[1].tag) {
			out = append(out, group[0])
		}
		i = j
	}
	return out
}
