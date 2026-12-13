package community

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

func TestFitAndValidateFeedbackPayloadEnforcesLimits(t *testing.T) {
	// Huge ErrorDetails + LogTail should be bounded cleanly under 64 KiB.
	bigDetails := map[string]any{}
	for i := range 50 {
		bigDetails[strings.Repeat("k", 20)+string(rune('a'+(i%26)))+string(rune('0'+(i/26)))] = strings.Repeat("v", 1800)
	}
	diag := BuildFeedbackDiagnostics(FeedbackDiagnosticsInput{
		Client:       FeedbackSourceCLI,
		ErrorDetails: bigDetails,
		LogTail:      strings.Repeat("log line\n", 4000),
	})
	if diag.OS != "" || diag.Arch != "" {
		t.Fatalf("expected omitted OS/Arch to stay empty instead of falling back to host runtime, got %q/%q", diag.OS, diag.Arch)
	}
	payload := FeedbackPayload{
		SchemaVersion: FeedbackSchemaVersion,
		Source:        FeedbackSourceCLI,
		Category:      FeedbackCategoryBug,
		Title:         "  Startup crash on Metal  ",
		Description:   strings.Repeat("测", MaxFeedbackDescriptionRunes),
		Diagnostics:   diag,
	}
	FitFeedbackPayload(&payload)
	if err := ValidateFeedbackPayload(&payload); err != nil {
		t.Fatalf("expected fitted payload to validate, got %v", err)
	}
	if payload.Title != "Startup crash on Metal" {
		t.Fatalf("expected trimmed title, got %q", payload.Title)
	}
	raw, _ := json.Marshal(payload)
	if len(raw) > MaxFeedbackBodyBytes {
		t.Fatalf("fitted payload %d bytes exceeds %d", len(raw), MaxFeedbackBodyBytes)
	}

	// Raw un-fitted > 64 KiB payload must fail validation with ErrPayloadTooLarge.
	oversized := FeedbackPayload{
		SchemaVersion: FeedbackSchemaVersion,
		Source:        FeedbackSourceStudio,
		Category:      FeedbackCategoryBug,
		Title:         "Too large",
		Diagnostics: &FeedbackDiagnostics{
			SchemaVersion: FeedbackDiagnosticsSchemaVersion,
			Client:        FeedbackSourceStudio,
			LogTail:       strings.Repeat("x", MaxFeedbackBodyBytes+1024),
		},
	}
	if err := ValidateFeedbackPayload(&oversized); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge, got %v", err)
	}

	// Invalid title/category/source checks.
	badCases := []FeedbackPayload{
		{Source: "web", Category: FeedbackCategoryBug, Title: "ok"},
		{Source: FeedbackSourceCLI, Category: "invalid", Title: "ok"},
		{Source: FeedbackSourceCLI, Category: FeedbackCategoryBug, Title: "   "},
		{Source: FeedbackSourceCLI, Category: FeedbackCategoryBug, Title: strings.Repeat("a", MaxFeedbackTitleRunes+1)},
		{Source: FeedbackSourceCLI, Category: FeedbackCategoryBug, Title: "ok", Description: strings.Repeat("b", MaxFeedbackDescriptionRunes+1)},
	}
	for i, tc := range badCases {
		if err := ValidateFeedbackPayload(&tc); !errors.Is(err, ErrInvalidFeedbackPayload) {
			t.Fatalf("case %d: expected ErrInvalidFeedbackPayload, got %v", i, err)
		}
	}
}

func TestExtractFeedbackHardware(t *testing.T) {
	// JSON-unmarshaled form ([]any devices) under nested "hardware".
	snap := map[string]any{
		"hardware": map[string]any{
			"os_version":         "15.4",
			"cpu_model":          "Apple M4 Max",
			"memory_total_bytes": json.Number("68719476736"),
			"gpu": map[string]any{
				"devices": []any{
					map[string]any{"name": "Apple M4 Max"},
				},
			},
		},
	}
	hw := ExtractFeedbackHardware(snap)
	if hw.OSVersion != "15.4" || hw.CPU != "Apple M4 Max" || hw.MemoryGB != 64 || len(hw.GPUs) != 1 || hw.GPUs[0] != "Apple M4 Max" {
		t.Fatalf("unexpected JSON-decoded hardware summary: %+v", hw)
	}
	if hw.HardwareLabel != "Apple M4 Max · 64GB" || hw.HardwareClass != "apple-m4-max-64gb" {
		t.Fatalf("unexpected JSON-decoded label/class: %+v", hw)
	}

	// Native platforms.HardwareSnapshot() form ([]map[string]any devices).
	native := map[string]any{
		"os_version":         "24.04",
		"cpu_model":          "AMD Ryzen 9 7950X",
		"memory_total_bytes": int64(64) << 30,
		"gpu": map[string]any{
			"devices": []map[string]any{
				{"name": "NVIDIA RTX 4090"},
				{"name": "NVIDIA RTX 4090"},
			},
		},
	}
	nativeHW := ExtractFeedbackHardware(native)
	if nativeHW.OSVersion != "24.04" || nativeHW.CPU != "AMD Ryzen 9 7950X" || nativeHW.MemoryGB != 64 ||
		len(nativeHW.GPUs) != 1 || nativeHW.GPUs[0] != "NVIDIA RTX 4090" {
		t.Fatalf("unexpected native hardware summary: %+v", nativeHW)
	}
	if nativeHW.HardwareLabel != "NVIDIA RTX 4090 · AMD Ryzen 9 7950X · 64GB" || nativeHW.HardwareClass == "" {
		t.Fatalf("unexpected native label/class: %+v", nativeHW)
	}
}

func TestSubmitFeedbackFlowAndErrorMapping(t *testing.T) {
	tmp := t.TempDir()
	credsPath := filepath.Join(tmp, "auth.json")
	t.Setenv("INFERYARD_AUTH_PATH", credsPath)
	t.Setenv("INFERYARD_COMMUNITY_WEBSITE_URL", "https://local-ai.example.test")

	var mode string
	var seenAuth, seenUA []string
	var receivedBody FeedbackPayload

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/v1/token":
			_, _ = w.Write([]byte(`{"access_token":"fresh-tok","refresh_token":"ref-2"}`))
		case "/auth/v1/user":
			_, _ = w.Write([]byte(`{"id":"user-1","identities":[{"provider":"github","identity_data":{"user_name":"alice"}}]}`))
		case "/functions/v1/inferyard-feedback":
			seenAuth = append(seenAuth, r.Header.Get("Authorization"))
			seenUA = append(seenUA, r.Header.Get("User-Agent"))
			if err := json.NewDecoder(r.Body).Decode(&receivedBody); err != nil {
				t.Errorf("decode feedback body: %v", err)
			}
			switch mode {
			case "created_with_url":
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":42,"status":"open","workspace_url":"https://local-ai.example.test/me#feedback-42"}`))
			case "refresh_then_created_no_url":
				if r.Header.Get("Authorization") == "Bearer expired-tok" {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":"invalid_or_expired_token"}`))
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":99,"status":"open"}`))
			case "rate_limited":
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"rate_limit_exceeded"}`))
			case "blocked":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"account_blocked"}`))
			case "bad_json":
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"outcome":"created"`))
			default:
				w.WriteHeader(http.StatusInternalServerError)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")

	basePayload := FeedbackPayload{
		SchemaVersion: FeedbackSchemaVersion,
		Source:        FeedbackSourceStudio,
		Category:      FeedbackCategoryBug,
		Title:         "Engine fails on 64K context",
		Description:   "Reproduced on Metal",
	}

	// Unauthenticated before auth.json exists.
	if _, err := SubmitFeedback(context.Background(), basePayload, SubmitFeedbackOptions{Client: srv.Client()}); !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("expected ErrNotAuthenticated, got %v", err)
	}

	writeCreds := func(tok string) {
		t.Helper()
		err := writeCredsAtomic(credsPath, Credentials{
			SchemaVersion: 1,
			SupabaseURL:   srv.URL,
			AccessToken:   tok,
			RefreshToken:  "ref-1",
			UserID:        "user-1",
			GitHubLogin:   "alice",
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Happy path 201 Created.
	writeCreds("valid-tok")
	mode = "created_with_url"
	res, err := SubmitFeedback(context.Background(), basePayload, SubmitFeedbackOptions{ExpectedUserID: "user-1", Client: srv.Client()})
	if err != nil {
		t.Fatalf("happy path failed: %v", err)
	}
	if res.TicketID != 42 || res.Status != "open" || res.WorkspaceURL != "https://local-ai.example.test/me#feedback-42" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if receivedBody.SchemaVersion != FeedbackSchemaVersion || receivedBody.Title != basePayload.Title {
		t.Fatalf("unexpected received body: %+v", receivedBody)
	}
	if len(seenUA) != 1 || seenUA[0] != "InferYard-Studio/1" {
		t.Fatalf("unexpected User-Agent: %v", seenUA)
	}

	// 401 -> token refresh -> retry 201 (and fallback workspace_url when omitted by server).
	seenAuth, seenUA = nil, nil
	writeCreds("expired-tok")
	mode = "refresh_then_created_no_url"
	cliPayload := basePayload
	cliPayload.Source = FeedbackSourceCLI
	res, err = SubmitFeedback(context.Background(), cliPayload, SubmitFeedbackOptions{ExpectedUserID: "user-1", Client: srv.Client()})
	if err != nil {
		t.Fatalf("refresh retry failed: %v", err)
	}
	if res.TicketID != 99 || res.WorkspaceURL != "https://local-ai.example.test/me#feedback-99" {
		t.Fatalf("unexpected fallback result: %+v", res)
	}
	if len(seenAuth) != 2 || seenAuth[0] != "Bearer expired-tok" || seenAuth[1] != "Bearer fresh-tok" {
		t.Fatalf("expected 401 refresh retry, got %v", seenAuth)
	}
	if seenUA[0] != "InferYard-CLI/1" || seenUA[1] != "InferYard-CLI/1" {
		t.Fatalf("expected CLI User-Agent, got %v", seenUA)
	}

	// 429 rate limited.
	mode = "rate_limited"
	if _, err := SubmitFeedback(context.Background(), basePayload, SubmitFeedbackOptions{Client: srv.Client()}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited, got %v", err)
	}

	// 403 account blocked.
	mode = "blocked"
	if _, err := SubmitFeedback(context.Background(), basePayload, SubmitFeedbackOptions{Client: srv.Client()}); !errors.Is(err, ErrAccountBlocked) {
		t.Fatalf("expected ErrAccountBlocked, got %v", err)
	}

	// Broken JSON 201 -> ErrInvalidFeedbackResponse.
	mode = "bad_json"
	if _, err := SubmitFeedback(context.Background(), basePayload, SubmitFeedbackOptions{Client: srv.Client()}); !errors.Is(err, ErrInvalidFeedbackResponse) {
		t.Fatalf("expected ErrInvalidFeedbackResponse, got %v", err)
	}
}
