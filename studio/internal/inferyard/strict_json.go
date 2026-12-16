package inferyard

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

var (
	rawMessageType   = reflect.TypeOf(json.RawMessage{})
	envelopeKeys     = []string{"command", "status", "completeness", "run_id", "evidence_dir", "limitations", "details"}
	errInvalidJSON   = errors.New("invalid JSON payload")
	errInvalidShape  = errors.New("invalid JSON shape")
)

func validateUniqueJSONObject(raw []byte) ([]byte, error) {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || data[0] != '{' {
		return nil, errors.New("stdout must be one JSON object")
	}
	if !utf8.Valid(data) {
		return nil, errors.New("invalid UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if err := uniqueJSON(d); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("trailing JSON")
	}
	return data, nil
}

func uniqueJSON(d *json.Decoder) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			k, e := d.Token()
			if e != nil {
				return e
			}
			name, ok := k.(string)
			if !ok || seen[name] {
				return errors.New("duplicate JSON key")
			}
			seen[name] = true
			if e = uniqueJSON(d); e != nil {
				return e
			}
		}
	case '[':
		for d.More() {
			if e := uniqueJSON(d); e != nil {
				return e
			}
		}
	default:
		return errors.New("invalid JSON")
	}
	_, err = d.Token()
	return err
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func isStrictBoolJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return bytes.Equal(trimmed, []byte("true")) || bytes.Equal(trimmed, []byte("false"))
}

func strictObject(raw []byte, required, optional []string, rejectNull bool) (map[string]json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, false
	}
	for _, key := range required {
		if _, ok := fields[key]; !ok {
			return nil, false
		}
	}
	for key, val := range fields {
		if !slices.Contains(required, key) && !slices.Contains(optional, key) {
			return nil, false
		}
		if rejectNull && isJSONNull(val) {
			return nil, false
		}
	}
	return fields, true
}

func exactKeys(raw []byte, names ...string) bool {
	_, ok := strictObject(raw, names, nil, false)
	return ok
}

func parseStrictEnvelope(raw []byte, command string) (CommandResult, error) {
	data, err := validateUniqueJSONObject(raw)
	if err != nil || !exactKeys(data, envelopeKeys...) {
		return CommandResult{}, errInvalidJSON
	}
	r, err := Parse(data)
	if err != nil || r.Command != command || r.RunID != nil || r.Limitations == nil {
		return CommandResult{}, errInvalidJSON
	}
	return r, nil
}

func unwrapStrictCommandDetails(raw []byte, command, status string, strictEnvelope bool) ([]byte, error) {
	data, err := validateUniqueJSONObject(raw)
	if err != nil {
		return nil, errInvalidJSON
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(data, &top) != nil {
		return nil, errInvalidJSON
	}
	if _, hasDef := top["definition"]; hasDef {
		return data, nil
	}
	if _, hasCmd := top["command"]; !hasCmd {
		return nil, errInvalidJSON
	}
	var r CommandResult
	if strictEnvelope {
		r, err = parseStrictEnvelope(data, command)
		if err != nil || r.Status != status || r.Completeness != "complete" || r.EvidenceDir != nil || len(r.Limitations) != 0 {
			return nil, errInvalidJSON
		}
	} else {
		r, err = Parse(data)
		if err != nil || r.Command != command || r.Status != status || r.Completeness != "complete" {
			return nil, errInvalidJSON
		}
	}
	details := bytes.TrimSpace(r.Details)
	if len(details) == 0 || details[0] != '{' {
		return nil, errInvalidJSON
	}
	return details, nil
}

type strictFlags struct {
	opt      bool
	nonnull  bool
	empty    bool
	trim     bool
	pos      bool
	nonempty bool
	nullable bool
}

func parseStrictFlags(tag string) strictFlags {
	var f strictFlags
	for part := range strings.SplitSeq(tag, ",") {
		switch strings.TrimSpace(part) {
		case "opt":
			f.opt = true
		case "nonnull":
			f.nonnull = true
		case "empty":
			f.empty = true
		case "trim":
			f.trim = true
		case "pos":
			f.pos = true
		case "nonempty":
			f.nonempty = true
		case "nullable":
			f.nullable = true
		}
	}
	return f
}

func elemStrictFlags(f strictFlags) strictFlags {
	return strictFlags{empty: f.empty, trim: f.trim, pos: f.pos}
}

type strictStructField struct {
	name      string
	optional  bool
	flags     strictFlags
	fieldType reflect.Type
}

var strictStructFieldsCache sync.Map

func cachedStructFields(typ reflect.Type) []strictStructField {
	if cached, ok := strictStructFieldsCache.Load(typ); ok {
		return cached.([]strictStructField)
	}
	rawFields := collectStructFields(typ)
	fields := make([]strictStructField, 0, len(rawFields))
	for _, f := range rawFields {
		name, opt, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" || name == "" {
			continue
		}
		ff := parseStrictFlags(f.Tag.Get("strict"))
		fields = append(fields, strictStructField{
			name:      name,
			optional:  opt == "omitempty" || ff.opt,
			flags:     ff,
			fieldType: f.Type,
		})
	}
	actual, _ := strictStructFieldsCache.LoadOrStore(typ, fields)
	return actual.([]strictStructField)
}

func collectStructFields(typ reflect.Type) []reflect.StructField {
	var out []reflect.StructField
	for i := range typ.NumField() {
		f := typ.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("json") == "" {
			out = append(out, collectStructFields(f.Type)...)
			continue
		}
		out = append(out, f)
	}
	return out
}

func strictShape(raw json.RawMessage, typ reflect.Type, flags strictFlags) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	if typ == rawMessageType {
		return !flags.nonnull || !isJSONNull(trimmed)
	}
	if typ.Kind() == reflect.Pointer {
		if isJSONNull(trimmed) {
			return !flags.nonnull
		}
		return strictShape(trimmed, typ.Elem(), flags)
	}
	if isJSONNull(trimmed) {
		return (typ.Kind() == reflect.Slice || typ.Kind() == reflect.Map) && flags.nullable
	}
	switch typ.Kind() {
	case reflect.Struct:
		var obj map[string]json.RawMessage
		if json.Unmarshal(trimmed, &obj) != nil || obj == nil {
			return false
		}
		for _, f := range cachedStructFields(typ) {
			v, ok := obj[f.name]
			if !ok {
				if f.optional {
					continue
				}
				return false
			}
			if !strictShape(v, f.fieldType, f.flags) {
				return false
			}
			delete(obj, f.name)
		}
		return len(obj) == 0
	case reflect.Slice:
		var rows []json.RawMessage
		if json.Unmarshal(trimmed, &rows) != nil || rows == nil {
			return false
		}
		if flags.nonempty && len(rows) == 0 {
			return false
		}
		ef := elemStrictFlags(flags)
		for _, row := range rows {
			if !strictShape(row, typ.Elem(), ef) {
				return false
			}
		}
		return true
	case reflect.Map:
		var m map[string]json.RawMessage
		if json.Unmarshal(trimmed, &m) != nil || m == nil {
			return false
		}
		ef := elemStrictFlags(flags)
		for _, val := range m {
			if !strictShape(val, typ.Elem(), ef) {
				return false
			}
		}
		return true
	case reflect.String:
		var v string
		if json.Unmarshal(trimmed, &v) != nil {
			return false
		}
		if flags.trim {
			return strings.TrimSpace(v) != ""
		}
		return flags.empty || v != ""
	case reflect.Bool:
		return isStrictBoolJSON(trimmed)
	case reflect.Int, reflect.Int64:
		var v int64
		if json.Unmarshal(trimmed, &v) != nil {
			return false
		}
		if flags.pos {
			return v >= 1
		}
		return v >= 0
	case reflect.Float64:
		var v float64
		if json.Unmarshal(trimmed, &v) != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
		return v >= 0
	default:
		return false
	}
}

func decodeStrictShape(raw []byte, dst any) error {
	typ := reflect.TypeOf(dst)
	if typ == nil || typ.Kind() != reflect.Pointer {
		return errInvalidShape
	}
	if !strictShape(raw, typ.Elem(), strictFlags{}) {
		return errInvalidShape
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return errInvalidShape
	}
	return nil
}
