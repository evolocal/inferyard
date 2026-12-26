package toml

import (
	"encoding"
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"
)

var (
	timeType            = reflect.TypeFor[time.Time]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

func buildMetaData(root *astTable) MetaData {
	md := MetaData{
		defined: make(map[string]struct{}),
		decoded: make(map[string]struct{}),
	}
	var walk func(t *astTable, prefix []string)
	var walkValue func(v astValue, path []string)
	walkValue = func(v astValue, path []string) {
		switch x := v.(type) {
		case *astTable:
			walk(x, path)
		case *astArray:
			for _, item := range x.items {
				walkValue(item, path)
			}
		}
	}
	walk = func(t *astTable, prefix []string) {
		for _, k := range t.order {
			path := append(append([]string(nil), prefix...), k)
			id := keyID(path)
			if _, exists := md.defined[id]; !exists {
				md.defined[id] = struct{}{}
				md.keys = append(md.keys, path)
			}
			walkValue(t.entries[k], path)
		}
	}
	walk(root, nil)
	return md
}

func (md *MetaData) markDecoded(path []string) {
	if len(path) > 0 {
		md.decoded[keyID(path)] = struct{}{}
	}
}

func (md *MetaData) markSubtreeDecoded(v astValue, path []string) {
	md.markDecoded(path)
	switch x := v.(type) {
	case *astTable:
		for _, k := range x.order {
			childPath := append(append([]string(nil), path...), k)
			md.markSubtreeDecoded(x.entries[k], childPath)
		}
	case *astArray:
		for _, item := range x.items {
			md.markSubtreeDecoded(item, path)
		}
	}
}

func decodeDocument(root *astTable, v any, md *MetaData) error {
	if v == nil {
		return fmt.Errorf("toml: cannot decode into nil")
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("toml: decode target must be a non-nil pointer, got %T", v)
	}
	return decodeValue(root, rv.Elem(), nil, md)
}

func astToAny(val astValue) any {
	switch x := val.(type) {
	case *astTable:
		out := make(map[string]any, len(x.entries))
		for k, v := range x.entries {
			out[k] = astToAny(v)
		}
		return out
	case *astArray:
		if x.isArrayOfTables {
			out := make([]map[string]any, len(x.items))
			for i, item := range x.items {
				out[i] = astToAny(item).(map[string]any)
			}
			return out
		}
		out := make([]any, len(x.items))
		for i, item := range x.items {
			out[i] = astToAny(item)
		}
		return out
	default:
		return x
	}
}

func decodeValue(val astValue, dst reflect.Value, path []string, md *MetaData) error {
	for dst.Kind() == reflect.Pointer {
		if dst.IsNil() {
			dst.Set(reflect.New(dst.Type().Elem()))
		}
		dst = dst.Elem()
	}

	if dst.Kind() == reflect.Interface {
		if dst.NumMethod() != 0 {
			return fmt.Errorf("toml: cannot decode %q into non-empty interface %s", Key(path), dst.Type())
		}
		md.markSubtreeDecoded(val, path)
		dst.Set(reflect.ValueOf(astToAny(val)))
		return nil
	}

	if dst.Type() == timeType {
		if t, ok := val.(time.Time); ok {
			md.markDecoded(path)
			dst.Set(reflect.ValueOf(t))
			return nil
		}
		if s, ok := val.(string); ok {
			var t time.Time
			if err := t.UnmarshalText([]byte(s)); err != nil {
				return fmt.Errorf("toml: decode %q into time.Time: %w", Key(path), err)
			}
			md.markDecoded(path)
			dst.Set(reflect.ValueOf(t))
			return nil
		}
		return fmt.Errorf("toml: cannot decode %T into time.Time at %q", val, Key(path))
	}

	if dst.CanAddr() && dst.Addr().Type().Implements(textUnmarshalerType) {
		if s, ok := val.(string); ok {
			if err := dst.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s)); err != nil {
				return fmt.Errorf("toml: unmarshal text for %q: %w", Key(path), err)
			}
			md.markDecoded(path)
			return nil
		}
	}

	switch dst.Kind() {
	case reflect.Struct:
		tbl, ok := val.(*astTable)
		if !ok {
			return fmt.Errorf("toml: cannot decode %T into struct %s at %q", val, dst.Type(), Key(path))
		}
		md.markDecoded(path)
		return decodeStruct(tbl, dst, path, md)

	case reflect.Map:
		tbl, ok := val.(*astTable)
		if !ok {
			return fmt.Errorf("toml: cannot decode %T into map %s at %q", val, dst.Type(), Key(path))
		}
		md.markDecoded(path)
		return decodeMap(tbl, dst, path, md)

	case reflect.Slice:
		arr, ok := val.(*astArray)
		if !ok {
			return fmt.Errorf("toml: cannot decode %T into slice %s at %q", val, dst.Type(), Key(path))
		}
		md.markDecoded(path)
		slice := reflect.MakeSlice(dst.Type(), len(arr.items), len(arr.items))
		for i, item := range arr.items {
			if err := decodeValue(item, slice.Index(i), path, md); err != nil {
				return err
			}
		}
		dst.Set(slice)
		return nil

	case reflect.Array:
		arr, ok := val.(*astArray)
		if !ok {
			return fmt.Errorf("toml: cannot decode %T into array %s at %q", val, dst.Type(), Key(path))
		}
		if len(arr.items) > dst.Len() {
			return fmt.Errorf("toml: array length %d exceeds target %s at %q", len(arr.items), dst.Type(), Key(path))
		}
		md.markDecoded(path)
		dst.Set(reflect.Zero(dst.Type()))
		for i, item := range arr.items {
			if err := decodeValue(item, dst.Index(i), path, md); err != nil {
				return err
			}
		}
		return nil

	case reflect.String:
		s, ok := val.(string)
		if !ok {
			return fmt.Errorf("toml: cannot decode %T into string at %q", val, Key(path))
		}
		md.markDecoded(path)
		dst.SetString(s)
		return nil

	case reflect.Bool:
		b, ok := val.(bool)
		if !ok {
			return fmt.Errorf("toml: cannot decode %T into bool at %q", val, Key(path))
		}
		md.markDecoded(path)
		dst.SetBool(b)
		return nil

	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, ok := val.(int64)
		if !ok {
			return fmt.Errorf("toml: cannot decode %T into %s at %q", val, dst.Type(), Key(path))
		}
		if dst.OverflowInt(n) {
			return fmt.Errorf("toml: integer %d overflows %s at %q", n, dst.Type(), Key(path))
		}
		md.markDecoded(path)
		dst.SetInt(n)
		return nil

	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		n, ok := val.(int64)
		if !ok {
			return fmt.Errorf("toml: cannot decode %T into %s at %q", val, dst.Type(), Key(path))
		}
		if n < 0 || dst.OverflowUint(uint64(n)) {
			return fmt.Errorf("toml: integer %d overflows %s at %q", n, dst.Type(), Key(path))
		}
		md.markDecoded(path)
		dst.SetUint(uint64(n))
		return nil

	case reflect.Float32, reflect.Float64:
		var f float64
		switch x := val.(type) {
		case float64:
			f = x
		case int64:
			f = float64(x)
		default:
			return fmt.Errorf("toml: cannot decode %T into %s at %q", val, dst.Type(), Key(path))
		}
		if !math.IsInf(f, 0) && !math.IsNaN(f) && dst.OverflowFloat(f) {
			return fmt.Errorf("toml: float %g overflows %s at %q", f, dst.Type(), Key(path))
		}
		md.markDecoded(path)
		dst.SetFloat(f)
		return nil

	default:
		return fmt.Errorf("toml: unsupported decode target type %s at %q", dst.Type(), Key(path))
	}
}

func decodeMap(tbl *astTable, dst reflect.Value, path []string, md *MetaData) error {
	kt := dst.Type().Key()
	isStrKey := kt.Kind() == reflect.String
	isTextKey := !isStrKey && reflect.PointerTo(kt).Implements(textUnmarshalerType)
	if !isStrKey && !isTextKey {
		return fmt.Errorf("toml: map key type %s must be string or encoding.TextUnmarshaler", kt)
	}
	if dst.IsNil() {
		dst.Set(reflect.MakeMapWithSize(dst.Type(), len(tbl.entries)))
	}
	elemType := dst.Type().Elem()
	for _, k := range tbl.order {
		childPath := append(append([]string(nil), path...), k)
		elem := reflect.New(elemType).Elem()
		if err := decodeValue(tbl.entries[k], elem, childPath, md); err != nil {
			return err
		}
		var kv reflect.Value
		if isStrKey {
			kv = reflect.ValueOf(k).Convert(kt)
		} else {
			kp := reflect.New(kt)
			if err := kp.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(k)); err != nil {
				return fmt.Errorf("toml: unmarshal map key %q: %w", k, err)
			}
			kv = kp.Elem()
		}
		dst.SetMapIndex(kv, elem)
	}
	return nil
}

type structFieldSpec struct {
	name      string
	tagged    bool
	omitempty bool
	index     []int
}

func parseTOMLTag(tag string) (name string, skip bool, omitempty bool, hasName bool) {
	if tag == "-" {
		return "", true, false, false
	}
	if tag == "" {
		return "", false, false, false
	}
	parts := strings.Split(tag, ",")
	name = parts[0]
	hasName = name != ""
	for _, opt := range parts[1:] {
		if opt == "omitempty" {
			omitempty = true
		}
	}
	return name, false, omitempty, hasName
}

func collectStructFields(t reflect.Type) []structFieldSpec {
	type queueItem struct {
		typ   reflect.Type
		index []int
	}
	var result []structFieldSpec
	visited := map[reflect.Type]bool{}
	seen := map[string]struct {
		pos   int
		depth int
	}{}
	queue := []queueItem{{typ: t}}

	for depth := 0; len(queue) > 0; depth++ {
		level := queue
		queue = nil
		var nextLevel []queueItem

		for _, cur := range level {
			if visited[cur.typ] {
				continue
			}
			visited[cur.typ] = true

			for i := 0; i < cur.typ.NumField(); i++ {
				sf := cur.typ.Field(i)
				idx := make([]int, len(cur.index)+1)
				copy(idx, cur.index)
				idx[len(cur.index)] = i

				tagName, skip, omitempty, hasName := parseTOMLTag(sf.Tag.Get("toml"))
				if skip {
					continue
				}

				ft := sf.Type
				if sf.Anonymous && !hasName {
					if ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}
					if ft.Kind() == reflect.Struct && ft != timeType {
						nextLevel = append(nextLevel, queueItem{typ: ft, index: idx})
						continue
					}
				}
				if !sf.IsExported() {
					continue
				}
				name := sf.Name
				if hasName {
					name = tagName
				}
				spec := structFieldSpec{name: name, tagged: hasName, omitempty: omitempty, index: idx}
				if prev, exists := seen[name]; exists {
					// Outer depth shadows deeper embedded fields; at same depth, tagged wins.
					if prev.depth == depth && spec.tagged && !result[prev.pos].tagged {
						result[prev.pos] = spec
					}
					continue
				}
				seen[name] = struct {
					pos   int
					depth int
				}{pos: len(result), depth: depth}
				result = append(result, spec)
			}
		}
		queue = nextLevel
	}
	return result
}

// matchStructFields binds each struct field at most once, preferring exact
// case-sensitive key matches over case-folded matches so colliding keys never
// silently overwrite and remain reported in MetaData.Undecoded.
func matchStructFields(fields []structFieldSpec, keys []string) map[string]*structFieldSpec {
	matched := make(map[string]*structFieldSpec, len(keys))
	claimed := make([]bool, len(fields))
	for _, k := range keys {
		for i := range fields {
			if !claimed[i] && fields[i].name == k {
				claimed[i] = true
				matched[k] = &fields[i]
				break
			}
		}
	}
	for _, k := range keys {
		if _, already := matched[k]; already {
			continue
		}
		for i := range fields {
			if !claimed[i] && strings.EqualFold(fields[i].name, k) {
				claimed[i] = true
				matched[k] = &fields[i]
				break
			}
		}
	}
	return matched
}

func fieldByIndexAlloc(v reflect.Value, index []int) reflect.Value {
	for _, i := range index {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v
}

func decodeStruct(tbl *astTable, dst reflect.Value, path []string, md *MetaData) error {
	fields := collectStructFields(dst.Type())
	matched := matchStructFields(fields, tbl.order)
	for _, k := range tbl.order {
		spec := matched[k]
		if spec == nil {
			continue
		}
		childPath := append(append([]string(nil), path...), k)
		fv := fieldByIndexAlloc(dst, spec.index)
		if err := decodeValue(tbl.entries[k], fv, childPath, md); err != nil {
			return err
		}
	}
	return nil
}
