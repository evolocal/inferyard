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
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		unique = append(unique, s)
	}
	sortSecretsLongestFirst(unique)
	return &Redactor{secrets: unique}
}

// Text replaces every configured secret in value with [REDACTED].
func (r *Redactor) Text(value string) string {
	if r == nil || len(r.secrets) == 0 || value == "" {
		return value
	}
	out := value
	for _, secret := range r.secrets {
		if strings.Contains(out, secret) {
			r.changed.Store(true)
			out = strings.ReplaceAll(out, secret, redactedPlaceholder)
		}
	}
	return out
}

// HasSecrets reports whether this Redactor has any configured secrets.
func (r *Redactor) HasSecrets() bool {
	return r != nil && len(r.secrets) > 0
}

// Clean deep-walks strings, slices, and maps (including map keys), returning a copy
// with configured secrets replaced by [REDACTED]. When no secrets are configured,
// it returns value directly without allocating.
func (r *Redactor) Clean(value any) any {
	if r == nil || len(r.secrets) == 0 {
		return value
	}
	return walkClean(value, r.Text)
}

// ContainsSecret reports whether cleaning value would modify any string or map key.
// Matching Python Redactor.contains_secret, any detected replacement marks Changed.
func (r *Redactor) ContainsSecret(value any) bool {
	if r == nil || len(r.secrets) == 0 {
		return false
	}
	cleaned := walkClean(value, r.Text)
	return !reflect.DeepEqual(cleaned, value)
}

// Changed reports whether any redaction has occurred through this Redactor or its streams.
func (r *Redactor) Changed() bool {
	if r == nil {
		return false
	}
	return r.changed.Load()
}

// Secrets returns a copy of the deduplicated secrets sorted longest-first.
func (r *Redactor) Secrets() []string {
	if r == nil {
		return nil
	}
	out := make([]string, len(r.secrets))
	copy(out, r.secrets)
	return out
}

// Stream creates a stateful StreamRedactor sharing this Redactor's secrets and Changed flag.
func (r *Redactor) Stream() *StreamRedactor {
	return newStreamRedactor(r)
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

func newStreamRedactor(redactor *Redactor) *StreamRedactor {
	s := &StreamRedactor{redactor: redactor}
	if redactor == nil {
		return s
	}
	for _, secret := range redactor.secrets {
		if len(secret) == 0 {
			continue
		}
		if len(secret) > s.maxByteLen {
			s.maxByteLen = len(secret)
		}
		s.startBytes[secret[0]] = true
	}
	return s
}

// Feed processes the next streamed chunk. Complete secret occurrences are replaced
// with [REDACTED], setting both this StreamRedactor's and its parent Redactor's
// Changed flags. When final is false, a trailing suffix that is a proper prefix of
// any secret is buffered for the next Feed call; when final is true, all buffered
// content is flushed.
func (s *StreamRedactor) Feed(chunk string, final bool) string {
	if s == nil || s.redactor == nil || len(s.redactor.secrets) == 0 {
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
		if matched := s.matchComplete(text[pos:]); matched > 0 {
			out.WriteString(text[emitFrom:pos])
			out.WriteString(redactedPlaceholder)
			s.changed.Store(true)
			s.redactor.changed.Store(true)
			pos += matched
			emitFrom = pos
			continue
		}
		if !final && len(text)-pos < s.maxByteLen && s.isSecretPrefix(text[pos:]) {
			if emitFrom == 0 {
				s.pending = text[pos:]
				return text[:pos]
			}
			out.WriteString(text[emitFrom:pos])
			s.pending = text[pos:]
			return out.String()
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
func (s *StreamRedactor) Changed() bool {
	if s == nil {
		return false
	}
	return s.changed.Load()
}

func (s *StreamRedactor) matchComplete(tail string) int {
	for _, secret := range s.redactor.secrets {
		if strings.HasPrefix(tail, secret) {
			return len(secret)
		}
	}
	return 0
}

func (s *StreamRedactor) isSecretPrefix(suffix string) bool {
	for _, secret := range s.redactor.secrets {
		if len(secret) > len(suffix) && strings.HasPrefix(secret, suffix) {
			return true
		}
	}
	return false
}

func walkClean(value any, transform func(string) string) any {
	switch v := value.(type) {
	case string:
		if transform != nil {
			return transform(v)
		}
		return v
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
			if transform != nil {
				out[i] = transform(item)
			} else {
				out[i] = item
			}
		}
		return out
	case []map[string]any:
		if v == nil {
			return ([]map[string]any)(nil)
		}
		out := make([]map[string]any, len(v))
		for i, item := range v {
			if item != nil {
				out[i] = walkCleanMap(item, transform)
			}
		}
		return out
	case map[string]any:
		if v == nil {
			return (map[string]any)(nil)
		}
		return walkCleanMap(v, transform)
	case map[string]string:
		if v == nil {
			return (map[string]string)(nil)
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		out := make(map[string]string, len(v))
		for _, k := range keys {
			nk, nv := k, v[k]
			if transform != nil {
				nk = transform(k)
				nv = transform(nv)
			}
			out[nk] = nv
		}
		return out
	default:
		return value
	}
}

func walkCleanMap(m map[string]any, transform func(string) string) map[string]any {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make(map[string]any, len(m))
	for _, k := range keys {
		nk := k
		if transform != nil {
			nk = transform(k)
		}
		out[nk] = walkClean(m[k], transform)
	}
	return out
}
