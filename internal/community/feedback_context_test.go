package community

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestBuildFeedbackDiagnosticsSanitizesContextAndRecentEvents(t *testing.T) {
	events := make([]string, 0, 45)
	for i := range 45 {
		events = append(events, fmt.Sprintf("12:00:%02dZ nav: /Users/alice/page-%02d Bearer sk-secret12345", i, i))
	}
	diag := BuildFeedbackDiagnostics(FeedbackDiagnosticsInput{
		Client: FeedbackSourceStudio,
		Context: map[string]any{
			"page":  "benchmarks",
			"note":  "opened /Users/alice/models/qwen.gguf with sk-secret12345",
			"items": []string{"ok", "/Users/alice/tmp"},
		},
		RecentEvents: events,
	})
	if diag == nil || len(diag.Context) == 0 {
		t.Fatalf("expected sanitized context, got %+v", diag)
	}
	note, _ := diag.Context["note"].(string)
	if strings.Contains(note, "alice") || strings.Contains(note, "sk-secret12345") || !strings.Contains(note, "~/") {
		t.Fatalf("context note not redacted: %q", note)
	}
	if len(diag.RecentEvents) != 40 {
		t.Fatalf("expected latest 40 recent events, got %d", len(diag.RecentEvents))
	}
	if !strings.Contains(diag.RecentEvents[0], "page-05") || !strings.Contains(diag.RecentEvents[39], "page-44") {
		t.Fatalf("expected chronological latest window [page-05..page-44], got first=%q last=%q", diag.RecentEvents[0], diag.RecentEvents[39])
	}
	for _, ev := range diag.RecentEvents {
		if strings.Contains(ev, "alice") || strings.Contains(ev, "sk-secret12345") {
			t.Fatalf("recent event leaked secret/user: %q", ev)
		}
	}
}

func TestFitFeedbackPayloadTrimsRecentEventsAndContextWhenOversized(t *testing.T) {
	events := make([]string, 0, 40)
	for i := range 40 {
		events = append(events, fmt.Sprintf("ev-%02d %s", i, strings.Repeat("x", 180)))
	}
	bigCtx := map[string]any{}
	for i := range 50 {
		bigCtx[fmt.Sprintf("k%02d", i)] = strings.Repeat("y", 1000)
	}
	p := FeedbackPayload{
		SchemaVersion: FeedbackSchemaVersion,
		Source:        FeedbackSourceStudio,
		Category:      FeedbackCategoryBug,
		Title:         "Large payload",
		Description:   strings.Repeat("d", 3900),
		Diagnostics: BuildFeedbackDiagnostics(FeedbackDiagnosticsInput{
			Client:       FeedbackSourceStudio,
			LogTail:      strings.Repeat("L", 11000),
			Context:      bigCtx,
			RecentEvents: events,
		}),
	}
	FitFeedbackPayload(&p)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal fitted payload: %v", err)
	}
	if len(raw) > MaxFeedbackBodyBytes {
		t.Fatalf("fitted payload exceeded cap: %d > %d", len(raw), MaxFeedbackBodyBytes)
	}
}
