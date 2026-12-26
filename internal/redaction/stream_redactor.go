package redaction

import (
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
)

// Redactor replaces known literal secrets with [REDACTED] and tracks whether any
// replacement occurred. It is safe for concurrent use across goroutines.
type Redactor struct {
	secrets []string
	changed atomic.Bool
}

// NewRedactor constructs a Redactor with deduplicated non-empty secrets sorted
// longest-first by Unicode rune count.
func NewRedactor(secrets ...string) *Redactor {
	seen := make(map[string]struct{}, len(secrets))
	unique := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			unique = append(unique, s)
		}
	}
	sortSecretsLongestFirst(unique)
	return &Redactor{secrets: unique}
}

// Text replaces every configured secret in value with [REDACTED].
func (r *Redactor) Text(value string) string {
	if r == nil || len(r.secrets) == 0 || value == "" {
		return value
	}
	for _, secret := range r.secrets {
		if strings.Contains(value, secret) {
			r.changed.Store(true)
			value = strings.ReplaceAll(value, secret, redactedPlaceholder)
		}
	}
	return value
}

// HasSecrets reports whether this Redactor has any configured secrets.
func (r *Redactor) HasSecrets() bool { return r != nil && len(r.secrets) > 0 }

// Clean deep-walks strings, slices, and maps (including map keys), returning a copy
// with configured secrets replaced by [REDACTED].
func (r *Redactor) Clean(value any) any {
	if !r.HasSecrets() {
		return value
	}
	return walkClean(value, r.Text)
}

// ContainsSecret reports whether cleaning value would modify any string or map key.
func (r *Redactor) ContainsSecret(value any) bool {
	if !r.HasSecrets() {
		return false
	}
	var found bool
	walkClean(value, func(s string) string {
		if out := r.Text(s); out != s {
			found = true
			return out
		}
		return s
	})
	return found
}

// Changed reports whether any redaction has occurred through this Redactor or its streams.
func (r *Redactor) Changed() bool { return r != nil && r.changed.Load() }

// Secrets returns a copy of the deduplicated secrets sorted longest-first.
func (r *Redactor) Secrets() []string {
	if r == nil {
		return nil
	}
	return slices.Clone(r.secrets)
}

// Stream creates a stateful StreamRedactor sharing this Redactor's secrets and Changed flag.
func (r *Redactor) Stream() *StreamRedactor {
	s := &StreamRedactor{redactor: r}
	if r != nil {
		for _, sec := range r.secrets {
			if len(sec) > 0 {
				s.maxByteLen = max(s.maxByteLen, len(sec))
				s.startBytes[sec[0]] = true
			}
		}
	}
	return s
}

// StreamRedactor holds any trailing suffix that is a proper prefix of a configured
// secret until a later chunk disambiguates it or final=true flushes the buffer.
type StreamRedactor struct {
	redactor   *Redactor
	pending    string
	changed    atomic.Bool
	maxByteLen int
	startBytes [256]bool
}

// Feed processes the next streamed chunk, buffering partial secret prefixes unless final.
func (s *StreamRedactor) Feed(chunk string, final bool) string {
	if s == nil || !s.redactor.HasSecrets() {
		return chunk
	}
	text := s.pending + chunk
	s.pending = ""
	if text == "" {
		return ""
	}
	var out strings.Builder
	emitFrom := 0
	for pos := 0; pos < len(text); {
		if !s.startBytes[text[pos]] {
			pos++
			continue
		}
		if !final && len(text)-pos < s.maxByteLen && s.isSecretPrefix(text[pos:]) {
			s.pending = text[pos:]
			if emitFrom == 0 {
				return text[:pos]
			}
			out.WriteString(text[emitFrom:pos])
			return out.String()
		}
		matched := 0
		for _, sec := range s.redactor.secrets {
			if len(sec) > matched && strings.HasPrefix(text[pos:], sec) {
				matched = len(sec)
			}
		}
		if matched > 0 {
			out.WriteString(text[emitFrom:pos])
			out.WriteString(redactedPlaceholder)
			s.changed.Store(true)
			s.redactor.changed.Store(true)
			pos += matched
			emitFrom = pos
			continue
		}
		pos++
	}
	if emitFrom == 0 {
		return text
	}
	out.WriteString(text[emitFrom:])
	return out.String()
}

// Changed reports whether this StreamRedactor has replaced any secret.
func (s *StreamRedactor) Changed() bool { return s != nil && s.changed.Load() }

func (s *StreamRedactor) isSecretPrefix(suffix string) bool {
	for _, sec := range s.redactor.secrets {
		if len(sec) > len(suffix) && strings.HasPrefix(sec, suffix) {
			return true
		}
	}
	return false
}

func walkClean(value any, transform func(string) string) any {
	switch v := value.(type) {
	case string:
		return transform(v)
	case []any:
		if v == nil {
			return ([]any)(nil)
		}
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = walkClean(item, transform)
		}
		return out
	case []string:
		if v == nil {
			return ([]string)(nil)
		}
		out := make([]string, len(v))
		for i, item := range v {
			out[i] = transform(item)
		}
		return out
	case map[string]any:
		if v == nil {
			return (map[string]any)(nil)
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		out := make(map[string]any, len(v))
		for _, k := range keys {
			out[transform(k)] = walkClean(v[k], transform)
		}
		return out
	case nil, bool, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, uintptr,
		float32, float64, complex64, complex128, []byte:
		return value
	default:
		return walkCleanReflect(value, transform)
	}
}

func walkCleanReflect(value any, transform func(string) string) any {
	rv := reflect.ValueOf(value)
	rt := rv.Type()
	isScalar := func(k reflect.Kind) bool { return k >= reflect.Bool && k <= reflect.Complex128 }
	assign := func(dst, src reflect.Value) {
		if !src.CanInterface() {
			dst.Set(src)
			return
		}
		if cleaned := walkClean(src.Interface(), transform); cleaned == nil {
			dst.Set(reflect.Zero(dst.Type()))
		} else if cv := reflect.ValueOf(cleaned); cv.Type().AssignableTo(dst.Type()) {
			dst.Set(cv)
		} else {
			dst.Set(src)
		}
	}
	switch rv.Kind() {
	case reflect.String:
		return reflect.ValueOf(transform(rv.String())).Convert(rt).Interface()
	case reflect.Slice:
		if rv.IsNil() || rt.Elem().Kind() == reflect.Uint8 || isScalar(rt.Elem().Kind()) {
			return value
		}
		out := reflect.MakeSlice(rt, rv.Len(), rv.Len())
		for i := range rv.Len() {
			assign(out.Index(i), rv.Index(i))
		}
		return out.Interface()
	case reflect.Array:
		if rt.Elem().Kind() == reflect.Uint8 || isScalar(rt.Elem().Kind()) {
			return value
		}
		out := reflect.New(rt).Elem()
		for i := range rv.Len() {
			assign(out.Index(i), rv.Index(i))
		}
		return out.Interface()
	case reflect.Map:
		if rv.IsNil() {
			return value
		}
		keyType := rt.Key()
		keys := rv.MapKeys()
		if keyType.Kind() == reflect.String {
			slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		}
		out := reflect.MakeMapWithSize(rt, len(keys))
		for _, k := range keys {
			nk := k
			if keyType.Kind() == reflect.String {
				nk = reflect.ValueOf(transform(k.String())).Convert(keyType)
			} else if keyType.Kind() == reflect.Interface && k.CanInterface() {
				if cleaned := walkClean(k.Interface(), transform); cleaned != nil {
					if cv := reflect.ValueOf(cleaned); cv.Type().AssignableTo(keyType) && cv.Type().Comparable() {
						nk = cv
					}
				}
			}
			nv := reflect.New(rt.Elem()).Elem()
			assign(nv, rv.MapIndex(k))
			out.SetMapIndex(nk, nv)
		}
		return out.Interface()
	case reflect.Pointer:
		if !rv.IsNil() {
			if k := rv.Elem().Kind(); k == reflect.String || k == reflect.Slice || k == reflect.Array || k == reflect.Map {
				out := reflect.New(rt.Elem())
				assign(out.Elem(), rv.Elem())
				return out.Interface()
			}
		}
	}
	return value
}
