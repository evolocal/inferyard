package logging

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"unicode"

	"inferyard/internal/redaction"
)

const maskedSecretValue = "***"

var (
	secretExactOrCompound = []string{
		"secret",
		"password",
		"passwd",
		"authorization",
		"api_key",
		"apikey",
		"credential",
		"bearer",
	}

	// Non-secret LLM metric qualifiers paired with "token" (singular).
	nonSecretTokenQualifiers = map[string]bool{
		"count":      true,
		"per":        true,
		"rate":       true,
		"limit":      true,
		"budget":     true,
		"window":     true,
		"floor":      true,
		"max":        true,
		"min":        true,
		"target":     true,
		"peak":       true,
		"sample":     true,
		"prompt":     true,
		"completion": true,
		"output":     true,
		"input":      true,
		"cached":     true,
		"seed":       true,
		"decode":     true,
		"prefill":    true,
		"bytes":      true,
	}
)

type redactingHandler struct {
	next          slog.Handler
	inSecretGroup bool
	groupDepth    int
	component     string
}

func newRedactingHandler(next slog.Handler) slog.Handler {
	if next == nil {
		return slog.DiscardHandler
	}
	return &redactingHandler{next: next}
}

func (h *redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *redactingHandler) Handle(ctx context.Context, r slog.Record) error {
	cloned := slog.NewRecord(r.Time, r.Level, redaction.RedactSensitiveText(r.Message), r.PC)
	hasRecordComponent := false
	if h.groupDepth == 0 && h.component != "" {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "component" {
				hasRecordComponent = true
				return false
			}
			return true
		})
		if !hasRecordComponent {
			cloned.AddAttrs(slog.String("component", h.component))
		}
	}
	r.Attrs(func(a slog.Attr) bool {
		cloned.AddAttrs(sanitizeAttr(a, h.inSecretGroup))
		return true
	})
	return h.next.Handle(ctx, cloned)
}

func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	component := h.component
	sanitized := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		sa := sanitizeAttr(a, h.inSecretGroup)
		if h.groupDepth == 0 && sa.Key == "component" && sa.Value.Kind() == slog.KindString {
			if v := strings.TrimSpace(sa.Value.String()); v != "" {
				component = v
				continue
			}
		}
		sanitized = append(sanitized, sa)
	}
	next := h.next
	if len(sanitized) > 0 {
		next = next.WithAttrs(sanitized)
	}
	return &redactingHandler{
		next:          next,
		inSecretGroup: h.inSecretGroup,
		groupDepth:    h.groupDepth,
		component:     component,
	}
}

func (h *redactingHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := h.next
	component := h.component
	if h.groupDepth == 0 && component != "" {
		next = next.WithAttrs([]slog.Attr{slog.String("component", component)})
		component = ""
	}
	return &redactingHandler{
		next:          next.WithGroup(name),
		inSecretGroup: h.inSecretGroup || isSecretKey(name),
		groupDepth:    h.groupDepth + 1,
		component:     component,
	}
}

func sanitizeAttr(a slog.Attr, forceMask bool) slog.Attr {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return a
	}
	secret := forceMask || isSecretKey(a.Key)
	if a.Value.Kind() == slog.KindGroup {
		attrs := a.Value.Group()
		out := make([]slog.Attr, len(attrs))
		for i, child := range attrs {
			out[i] = sanitizeAttr(child, secret)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	}
	if secret {
		return slog.String(a.Key, maskedSecretValue)
	}
	switch a.Value.Kind() {
	case slog.KindString:
		return slog.String(a.Key, redaction.RedactSensitiveText(a.Value.String()))
	case slog.KindAny:
		switch v := a.Value.Any().(type) {
		case nil:
			return a
		case error:
			return slog.String(a.Key, redaction.RedactSensitiveText(v.Error()))
		case string:
			return slog.String(a.Key, redaction.RedactSensitiveText(v))
		case []string:
			cp := make([]string, len(v))
			for i, item := range v {
				cp[i] = redaction.RedactSensitiveText(item)
			}
			return slog.Any(a.Key, cp)
		case fmt.Stringer:
			return slog.String(a.Key, redaction.RedactSensitiveText(v.String()))
		default:
			return a
		}
	default:
		return a
	}
}

// isSecretKey reports whether a structured log attribute key names a secret
// while avoiding false positives on LLM token count/rate metrics.
func isSecretKey(key string) bool {
	if key == "" {
		return false
	}
	words := splitKeyWords(key)
	if len(words) == 0 {
		return false
	}
	joined := strings.Join(words, "_")
	for _, needle := range secretExactOrCompound {
		if strings.Contains(joined, needle) {
			return true
		}
	}
	hasTokenWord := false
	hasMetricQualifier := false
	for _, w := range words {
		if w == "token" {
			hasTokenWord = true
		} else if nonSecretTokenQualifiers[w] {
			hasMetricQualifier = true
		}
	}
	return hasTokenWord && !hasMetricQualifier
}

func splitKeyWords(key string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(key)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 && unicode.IsUpper(r) {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}
