package community

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestBuildFeedbackDiagnosticsRedactsAndBounds(t *testing.T) {
	hugeLog := strings.Repeat("line /Users/alice/models/secret.gguf --api-key=topsecret999\n", 1000) +
		"FINAL_SENTINEL /home/bob/work/run.log C:\\Users\\carol\\cache\\x Bearer sk-abcdefgh1234"
	diag := BuildFeedbackDiagnostics(FeedbackDiagnosticsInput{
		Client:        FeedbackSourceStudio,
		StudioVersion: "0.9.0",
		CLIVersion:    "0.9.0",
		GitCommit:     "abcdef1234",
		OS:            "darwin",
		Arch:          "arm64",
		OSVersion:     "15.3.1",
		HardwareLabel: "Apple M4 Max · 64GB",
		CPU:           "Apple M4 Max",
		MemoryGB:      64,
		GPUs:          []string{"Apple M4 Max", "Apple M4 Max"},
		ErrorCode:     "engine_start_failed",
		ErrorHeadline: "Failed to open /Users/alice/models/qwen.gguf with https://u:pw@host:8080",
		Limitations:   []string{"context_budget_exceeded", "context_budget_exceeded"},
		ErrorDetails: map[string]any{
			"ui_error_scope": "internal_ignored",
			"detail":         "stderr from C:\\Users\\dave\\engine.exe --token=mysecret123",
			"nested": map[string]any{
				"path": "/home/eve/.config/inferyard/config.toml",
			},
			"items": []string{"/Users/frank/a.gguf", "hf_abcdef123456"},
		},
		LogTail: hugeLog,
	})

	if diag.SchemaVersion != FeedbackDiagnosticsSchemaVersion || diag.Client != FeedbackSourceStudio {
		t.Fatalf("unexpected header: %+v", diag)
	}
	if diag.HardwareClass != "apple-m4-max-64gb" {
		t.Fatalf("HardwareClass = %q, want apple-m4-max-64gb", diag.HardwareClass)
	}
	if len(diag.GPUs) != 1 || len(diag.Limitations) != 1 {
		t.Fatalf("expected deduplicated lists: gpus=%v limitations=%v", diag.GPUs, diag.Limitations)
	}
	if _, leaked := diag.ErrorDetails["ui_error_scope"]; leaked {
		t.Fatal("ui_error_scope must be excluded from feedback diagnostics")
	}

	raw, err := json.Marshal(diag)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxFeedbackDiagnosticsBytes {
		t.Fatalf("diagnostics size %d exceeds cap %d", len(raw), maxFeedbackDiagnosticsBytes)
	}
	text := string(raw)
	for _, secret := range []string{"alice", "bob", "carol", "dave", "eve", "frank", "topsecret999", "mysecret123", "sk-abcdefgh1234", "hf_abcdef123456", "u:pw"} {
		if strings.Contains(text, secret) {
			t.Fatalf("diagnostics leaked %q in %s", secret, text)
		}
	}
	if !strings.Contains(diag.LogTail, "FINAL_SENTINEL") {
		t.Fatalf("expected LogTail to preserve tail sentinel, got len=%d", len(diag.LogTail))
	}
	if !strings.Contains(diag.ErrorHeadline, "~/models/qwen.gguf") || !strings.Contains(diag.ErrorHeadline, "https://***@host:8080") {
		t.Fatalf("unexpected redacted headline: %q", diag.ErrorHeadline)
	}
}

func TestBuildFeedbackDiagnosticsSanitizesNonFiniteFloatsAndHTMLEscapedOverflow(t *testing.T) {
	diag := BuildFeedbackDiagnostics(FeedbackDiagnosticsInput{
		Client: FeedbackSourceCLI,
		ErrorDetails: map[string]any{
			"finite":  1.5,
			"nan64":   math.NaN(),
			"inf64":   math.Inf(1),
			"nan32":   float32(math.NaN()),
			"neginf":  float32(math.Inf(-1)),
			"nested":  []any{math.NaN(), 2.5},
		},
		Limitations:   []string{strings.Repeat("<", 100)},
		GPUs:          []string{strings.Repeat(">", 100)},
		ErrorHeadline: strings.Repeat("&", 250),
	})
	raw, err := json.Marshal(diag)
	if err != nil {
		t.Fatalf("json.Marshal failed on sanitized non-finite floats: %v", err)
	}
	if _, ok := diag.ErrorDetails["nan64"]; ok {
		t.Fatalf("nan64 leaked into ErrorDetails: %+v", diag.ErrorDetails)
	}
	if _, ok := diag.ErrorDetails["finite"]; !ok {
		t.Fatalf("finite value dropped unexpectedly: %+v", diag.ErrorDetails)
	}
	if len(raw) == 0 {
		t.Fatal("expected non-empty JSON")
	}

	// Force HTML-escaping expansion (< -> \u003c, & -> \u0026) over a tight budget.
	boundDiagnosticsBytes(diag, 200)
	trimmed, err := json.Marshal(diag)
	if err != nil {
		t.Fatalf("json.Marshal after bounding: %v", err)
	}
	if len(trimmed) > 200 {
		t.Fatalf("boundDiagnosticsBytes exceeded 200 bytes after HTML escaping: %d (%s)", len(trimmed), trimmed)
	}
}
