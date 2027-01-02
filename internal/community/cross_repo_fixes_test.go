package community

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestHardwareSpecAppleTitleCaseAndTBBounds(t *testing.T) {
	for _, tc := range []struct {
		label string
		want  string
	}{
		{"Apple M4 Max 64GB", "Apple M4 Max"},
		{"Apple M5 Pro 64GB", "Apple M5 Pro"},
		{"Apple M3-Ultra 192GB", "Apple M3 Ultra"},
		{"Apple M4 24GB", "Apple M4"},
	} {
		spec := DeriveHardwareSpec(tc.label, "")
		if spec == nil || spec.ChipFamily != tc.want {
			t.Fatalf("DeriveHardwareSpec(%q) = %+v, want chip_family=%q", tc.label, spec, tc.want)
		}
	}

	if got := parseMemGB("65", "TB"); got != nil {
		t.Fatalf("parseMemGB(65TB) = %v, want nil", *got)
	}
	if got := parseMemGB("64", "TB"); got == nil || *got != 65536 {
		t.Fatalf("parseMemGB(64TB) = %v, want 65536", got)
	}
	if got := parseMemGB("1.11", "TB"); got == nil || *got != 1136.6 {
		t.Fatalf("parseMemGB(1.11TB) = %v, want 1136.6", got)
	}
	if spec := DeriveHardwareSpec("Server 65TB RAM", "server-65tb-ram"); spec == nil || spec.RAMGB != nil {
		t.Fatalf("expected 65TB RAM rejected to nil, got %+v", spec)
	}
}

func TestResolveCatalogBindingPolystrataAndModelFileExts(t *testing.T) {
	dir := t.TempDir()
	doc := `{
		"definition": "model-catalog.v1",
		"models": [{
			"id": "poly-fam",
			"title": "Poly Model",
			"artifacts": [
				{
					"id": "poly-unique",
					"sources": {
						"polystrata": {
							"family": "gemma4",
							"size": "26b",
							"gguf_sources": {
								"huggingface_repo": "unsloth/gemma-4-26B-A4B-it-GGUF",
								"modelscope_repo": "msorg/gemma-4-ms-GGUF",
								"filename": "gemma-4-26B-UD-Q3_K_M.gguf"
							}
						}
					}
				},
				{
					"id": "poly-shared-a",
					"sources": {
						"polystrata": {
							"family": "qwen36",
							"size": "35b",
							"gguf_sources": {
								"huggingface_repo": "unsloth/Qwen3.6-Shared-GGUF",
								"filename": "Qwen3.6-Q4.gguf"
							}
						}
					}
				},
				{
					"id": "poly-shared-b",
					"sources": {
						"polystrata": {
							"family": "qwen36",
							"size": "35b",
							"gguf_sources": {
								"huggingface_repo": "unsloth/Qwen3.6-Shared-GGUF",
								"filename": "Qwen3.6-Q3.gguf"
							}
						}
					}
				}
			]
		}]
	}`
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, cand := range []string{"unsloth/gemma-4-26B-A4B-it-GGUF", "msorg/gemma-4-ms-GGUF", "/models/gemma-4-26B-UD-Q3_K_M.gguf"} {
		id, conf, err := ResolveCatalogBinding([]string{cand}, "", dir)
		if err != nil || id != "poly-unique" || conf != "catalog_matched" {
			t.Fatalf("ResolveCatalogBinding(%q) = (%q, %q, %v), want poly-unique/catalog_matched", cand, id, conf, err)
		}
	}
	if _, conf, err := ResolveCatalogBinding([]string{"unsloth/Qwen3.6-Shared-GGUF"}, "", dir); err != nil || conf != "unmatched_local" {
		t.Fatalf("shared ambiguous polystrata repo should stay unmatched_local, got conf=%q err=%v", conf, err)
	}

	for _, file := range []string{"chat.jinja", "chat.jinja2", "tmpl.j2", "qwen.ninfer"} {
		if !looksLikeLocalPath(file) {
			t.Errorf("looksLikeLocalPath(%q) = false, want true", file)
		}
	}
}

func TestSubmissionLatencyClampAndPreUploadBoundsValidation(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "run-bounds")
	writeTestSealedRun(t, runDir, testSealedRunOpts{complete: true})

	p50, p95 := 120.5, 95.0
	clamped, err := ProjectStudioRun(runDir, StudioRunInput{
		Model: "qwen3-8b", BundleLabel: "zh-core · 3.1.0",
		EngineFamily: "llama-cpp", EngineBackend: "metal",
		LatencyP50Ms: &p50, LatencyP95Ms: &p95,
	}, ProjectOptions{})
	if err != nil || clamped.LatencyP50Ms == nil || clamped.LatencyP95Ms == nil || *clamped.LatencyP95Ms != 120.5 {
		t.Fatalf("expected latency_p95_ms clamped to 120.5, got p50=%v p95=%v err=%v", clamped.LatencyP50Ms, clamped.LatencyP95Ms, err)
	}

	tooFast, tooSlow := 100001.0, 0.00001
	tooBigMem := float64(submissionMaxSafeInt) + 1024
	for name, in := range map[string]StudioRunInput{
		"speed_over_max": {Model: "m", BundleLabel: "zh-core · 3.1.0", EngineFamily: "llama-cpp", EngineBackend: "metal", DecodeTokensPerSecond: &tooFast},
		"speed_under":    {Model: "m", BundleLabel: "zh-core · 3.1.0", EngineFamily: "llama-cpp", EngineBackend: "metal", DecodeTokensPerSecond: &tooSlow},
		"peak_mem_over":  {Model: "m", BundleLabel: "zh-core · 3.1.0", EngineFamily: "llama-cpp", EngineBackend: "metal", SampledPeakRSSBytes: &tooBigMem},
		"bad_engine":     {Model: "m", BundleLabel: "zh-core · 3.1.0", EngineFamily: "bad engine!", EngineBackend: "metal"},
		"bad_backend":    {Model: "m", BundleLabel: "zh-core · 3.1.0", EngineFamily: "llama-cpp", EngineBackend: "a/b/c/d/e/f/g"},
		"bad_scorer":     {Model: "m", BundleLabel: "zh-core · 3.1.0", EngineFamily: "llama-cpp", EngineBackend: "metal", ScorerVersion: "phase9.v9"},
	} {
		if _, err := ProjectStudioRun(runDir, in, ProjectOptions{}); err == nil {
			t.Errorf("ProjectStudioRun(%s) succeeded, want validation error", name)
		}
	}

	overSafeInt := submissionMaxSafeInt + 1
	badSub := SubmissionPayload{
		SchemaVersion: SubmissionSchemaVersion, ArtifactID: "m", Engine: "llama-cpp", Backend: "metal",
		ScorerVersion: "phase2.v3", PeakMemBytes: &overSafeInt,
	}
	if err := validateSubmissionPayload(badSub); err == nil {
		t.Fatal("validateSubmissionPayload should reject peak_mem_bytes > MAX_SAFE_INTEGER")
	}
}

func TestLaunchConfigCredentialTokenFlagsDeepLinkMemoryOverrideAndScalarSafety(t *testing.T) {
	if cmd := SanitizeLaunchCommand([]string{"llama-server", "--custom-secret", "abc"}); cmd != nil {
		t.Fatalf("SanitizeLaunchCommand leaked --custom-secret: %v", cmd)
	}
	if cmd := SanitizeLaunchCommand([]string{"llama-server", "--num-speculative-tokens", "4", "--max-tokens-per-request", "2048"}); cmd == nil {
		t.Fatal("SanitizeLaunchCommand rejected safe token count flags")
	}
	san := SanitizeLaunchConfig(&LaunchConfig{
		StartupArgs: []string{
			"--max-context", "8192",
			"--max-ctx=8192",
			"--secret", "topsecret",
			"--access-token=tok",
			"--num-speculative-tokens", "4",
			"--max-tokens-per-request", "2048",
		},
	})
	wantArgs := []string{"--num-speculative-tokens", "4", "--max-tokens-per-request", "2048"}
	if san == nil || !slices.Equal(san.StartupArgs, wantArgs) {
		t.Fatalf("SanitizeLaunchConfig() = %+v, want %v", san, wantArgs)
	}

	target := DeepLinkLaunchTarget{
		ArtifactID:     "qwen3-8b",
		Engine:         "llama-cpp",
		ContextSize:    16384,
		MemoryOverride: true,
		RequestParams: map[string]any{
			"code":   "007",
			"flag":   "true",
			"numstr": "42",
			"lit":    "str:hello",
			"temp":   0.25,
			"top_k":  int64(40),
			"fast":   true,
		},
	}
	raw := buildLaunchDeepLink(target)
	if !strings.Contains(raw, "memory_override=1") {
		t.Fatalf("buildLaunchDeepLink missing memory_override=1: %q", raw)
	}
	parsed, err := ParseLaunchDeepLink(raw)
	if err != nil {
		t.Fatalf("ParseLaunchDeepLink(%q): %v", raw, err)
	}
	if !parsed.MemoryOverride {
		t.Fatal("expected parsed.MemoryOverride=true")
	}
	if cfg := SanitizeLaunchConfig(&LaunchConfig{
		ContextSize:    &parsed.ContextSize,
		MemoryOverride: parsed.MemoryOverride,
		RequestParams:  parsed.RequestParams,
	}); cfg == nil || !cfg.MemoryOverride || cfg.ContextSize == nil || *cfg.ContextSize != 16384 {
		t.Fatalf("expected sanitized LaunchConfig.MemoryOverride=true and ContextSize=16384, got %+v", cfg)
	}
	if parsed.RequestParams["code"] != "007" || parsed.RequestParams["flag"] != "true" || parsed.RequestParams["numstr"] != "42" || parsed.RequestParams["lit"] != "str:hello" {
		t.Fatalf("destructive coercion occurred in RequestParams: %#v", parsed.RequestParams)
	}
	if parsed.RequestParams["temp"] != 0.25 || parsed.RequestParams["top_k"] != int64(40) || parsed.RequestParams["fast"] != true {
		t.Fatalf("numeric/bool RequestParams altered: %#v", parsed.RequestParams)
	}
	parsedTrue, err := ParseLaunchDeepLink("inferyard://launch?artifact_id=a&memory_override=true&req_param=hex=0x1p2&req_param=sep=1_000&req_param=plus=%2B1")
	if err != nil || !parsedTrue.MemoryOverride || parsedTrue.RequestParams["hex"] != "0x1p2" || parsedTrue.RequestParams["sep"] != "1_000" || parsedTrue.RequestParams["plus"] != "+1" {
		t.Fatalf("unexpected parse for memory_override=true and non-canonical strings: %+v err=%v", parsedTrue, err)
	}
}

func TestSecurityOverrideRecursiveDepthHardwareClassFeedbackControlAndSVGEntities(t *testing.T) {
	for name, raw := range map[string]string{
		"security_override_nested": `{"a":{"b":{"security":{"override":true}}}}`,
		"security_sec_override":    `{"items":[{"security":{"security_override":true}}]}`,
		"depth_5_true":             `{"d1":{"d2":{"d3":{"d4":{"d5":{"security_override":true}}}}}}`,
	} {
		if !detectSecurityOverrideFromJSON([]byte(raw)) {
			t.Errorf("detectSecurityOverrideFromJSON(%s) = false, want true", name)
		}
	}
	if detectSecurityOverrideFromJSON([]byte(`{"d1":{"d2":{"d3":{"d4":{"d5":{"d6":{"security_override":true}}}}}}}`)) {
		t.Fatal("depth 6 security_override must not trigger past depth 5")
	}

	hwInput := strings.Repeat("a", 119) + " " + strings.Repeat("b", 10)
	gotHW := NormalizeHardwareClass(hwInput)
	if len(gotHW) > 120 || strings.HasSuffix(gotHW, "-") || gotHW != strings.Repeat("a", 119) {
		t.Fatalf("NormalizeHardwareClass trailing dash bug: got %q (len=%d)", gotHW, len(gotHW))
	}

	ctrlOnly := FeedbackPayload{Source: FeedbackSourceStudio, Category: FeedbackCategoryBug, Title: "\x00\x01\t\n"}
	if err := ValidateFeedbackPayload(&ctrlOnly); err == nil {
		t.Fatal("ValidateFeedbackPayload must reject control-only title")
	}
	ctrlCleaned := FeedbackPayload{Source: FeedbackSourceStudio, Category: FeedbackCategoryBug, Title: "Crash\x00\ton\nlaunch", Description: "line1\r\n\x07line2"}
	if err := ValidateFeedbackPayload(&ctrlCleaned); err != nil || ctrlCleaned.Title != "Crash on launch" || ctrlCleaned.Description != "line1\nline2" {
		t.Fatalf("ValidateFeedbackPayload control cleanup mismatch: title=%q desc=%q err=%v", ctrlCleaned.Title, ctrlCleaned.Description, err)
	}

	for name, svg := range map[string]string{
		"mixed_case_colon":     `<svg><a href="javascript&Colon;alert(1)"><rect width="1" height="1"/></a></svg>`,
		"mixed_case_css_lpar":  `<svg><style>a{background:url&Lpar;javascript&CoLoN;alert(1)&Rpar;}</style></svg>`,
		"mixed_case_tab_space": `<svg><a href="java&Tab;script&NewLine;&Colon;alert(1)"><rect width="1" height="1"/></a></svg>`,
	} {
		if isAcceptableSubmissionSVG(svg) {
			t.Errorf("isAcceptableSubmissionSVG(%s) = true, want false", name)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/v1/public_benchmark_submissions" && strings.Contains(r.URL.Query().Get("select"), "hardware_spec") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 1, "artifact_id": "m", "hardware_label": "Apple M4 Max 64GB", "hardware_class": "apple-m4-max-64gb",
				"hardware_spec": map[string]any{"vendor": "apple", "accelerator": "unified", "chip_family": "Apple M4 Max", "ram_gb": 64},
			}})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "sb_publishable_test1234")
	subs, err := FetchPublicUserSubmissions(context.Background(), "alice", srv.Client())
	if err != nil || len(subs) != 1 || subs[0].HardwareSpec == nil || subs[0].HardwareSpec.ChipFamily != "Apple M4 Max" {
		t.Fatalf("FetchPublicUserSubmissions hardware_spec failed: subs=%+v err=%v", subs, err)
	}
}
