package pages

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func writeSealedRunDirForTest(t *testing.T, withDefVersion bool) string {
	t.Helper()
	runDir := t.TempDir()
	defBlock := ""
	if withDefVersion {
		defBlock = `"run":{"payload":{"definition_versions":{"scoring":"phase2.v2"}}},`
	}
	inputsRaw := []byte(`{"documents":{` + defBlock + `"config":{"payload":{"generation":{"reasoning_mode":"on"},"model":{"display_name":"SmolLM2 135M Instruct","local_path":"/Users/alice/.inferyard/models/SmolLM2-135M-Instruct-Q4_K_M.gguf","repo":"local"}}}}}`)
	eventsRaw := []byte(`{"event_type":"score","data":{"scorer_version":"phase2.v1"}}` + "\n")
	if err := os.WriteFile(filepath.Join(runDir, "inputs.json"), inputsRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), eventsRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	hashHex := func(b []byte) string {
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	}
	manifest := map[string]any{
		"sealed": true,
		"files": map[string]any{
			"inputs.json":  map[string]any{"sha256": hashHex(inputsRaw), "bytes": len(inputsRaw), "derived": false},
			"events.jsonl": map[string]any{"sha256": hashHex(eventsRaw), "bytes": len(eventsRaw), "derived": false},
		},
	}
	mRaw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), mRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	return runDir
}

func TestReportCommunityShareGatingAndPayloadProjection(t *testing.T) {
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	signInSharer(t, "alex")
	runDir := writeSealedRunDirForTest(t, true)
	tps := 78.4
	num, den := int64(9), int64(10)
	cpu := "Apple M4 Max"
	mem := int64(64) << 30
	fam := "llama-cpp"
	run := core.ReportRun{
		Source: inferyard.StudioSource{RunID: "run-1", Path: runDir},
		Model:  "SmolLM2 135M Instruct",
		Facets: inferyard.StudioFacets{BundleLabel: "zh-core-v3 · 3.1.0"},
		Profile: inferyard.StudioProfile{
			Engine:  inferyard.StudioEngine{Adapter: "llama_cpp", Backend: "metal", Family: &fam},
			Machine: inferyard.StudioMachine{CPU: &cpu, MemoryTotalBytes: &mem},
		},
		Dashboard: inferyard.StudioDashboard{
			Quality:    inferyard.StudioQuality{StudioCounts: inferyard.StudioCounts{Numerator: &num, Denominator: &den}, Complete: true},
			Throughput: &inferyard.StudioThroughput{DecodeTokensPerSecond: &tps},
		},
	}

	s := readyState("reports")
	tt := testUI(func(c *ui.Context) { s.renderReportCommunityShare(c, ui.Column(c), runDir, &run) }, 700, 300)
	tt.Frame()
	requireFind(t, tt, l10n.TR("reports.community.share_button"))

	emojiNote := strings.Repeat("😀", 145)
	payload, err := buildSubmissionFromReportRun(runDir, run, "anonymous", emojiNote)
	if err != nil {
		t.Fatalf("buildSubmissionFromReportRun: %v", err)
	}
	if payload.Suite != "zh-core" || payload.BundleVersion != "3.1.0" {
		t.Fatalf("unexpected suite: %s@%s", payload.Suite, payload.BundleVersion)
	}
	if payload.ArtifactID != "model-smollm2-135m" || payload.BindingConfidence != "catalog_matched" {
		t.Fatalf("unexpected model binding: id=%q conf=%q", payload.ArtifactID, payload.BindingConfidence)
	}
	if strings.Contains(payload.ModelSourceRef, "/Users/") || payload.ModelSourceRef != "SmolLM2-135M-Instruct-Q4_K_M.gguf" {
		t.Fatalf("unsafe or unexpected model_source_ref: %q", payload.ModelSourceRef)
	}
	if payload.ReasoningMode != "on" || payload.ScorerVersion != "phase2.v2" {
		t.Fatalf("unexpected workload metadata: mode=%q scorer=%q", payload.ReasoningMode, payload.ScorerVersion)
	}
	if payload.Visibility != "anonymous" || !utf8.ValidString(payload.Note) || len(utf16.Encode([]rune(payload.Note))) > 280 {
		t.Fatalf("unexpected visibility/note: vis=%q utf16=%d valid=%v", payload.Visibility, len(utf16.Encode([]rune(payload.Note))), utf8.ValidString(payload.Note))
	}

	// Incomplete quality must project null pass_rate, and score event fallback must extract phase2.v1.
	incDir := writeSealedRunDirForTest(t, false)
	incRun := run
	incRun.Source.Path = incDir
	incRun.Facets.BundleLabel = "zh-smoke-v3 · 3.0.0"
	incRun.Dashboard.Quality.Complete = false
	incPayload, err := buildSubmissionFromReportRun(incDir, incRun, "public", "")
	if err != nil {
		t.Fatalf("incomplete buildSubmissionFromReportRun: %v", err)
	}
	if incPayload.Suite != "zh-smoke" || incPayload.ScorerVersion != "phase2.v1" || incPayload.PassRate != nil || incPayload.Passed != nil || incPayload.Total != nil {
		t.Fatalf("unexpected incomplete projection: %+v", incPayload)
	}

	// Remote report hides Share button.
	sRem := readyState("reports")
	ttRem := testUI(func(c *ui.Context) { sRem.renderReportCommunityShare(c, ui.Column(c), "remote://node-1/rep-1", &run) }, 700, 300)
	ttRem.Frame()
	if _, ok := ttRem.Find(l10n.TR("reports.community.share_button")); ok {
		t.Fatalf("remote report should not show Share to Community button")
	}

	// Diagnostic run hides Share button.
	diagRun := run
	diagRun.Diagnostic = true
	sDiag := readyState("reports")
	ttDiag := testUI(func(c *ui.Context) { sDiag.renderReportCommunityShare(c, ui.Column(c), runDir, &diagRun) }, 700, 300)
	ttDiag.Frame()
	if _, ok := ttDiag.Find(l10n.TR("reports.community.share_button")); ok {
		t.Fatalf("diagnostic run should not show Share to Community button")
	}

	// Windows local_path copied onto macOS/Linux must strip C:\... and still match catalog ID.
	winDir := t.TempDir()
	winInputs := []byte(`{"documents":{"config":{"payload":{"model":{"display_name":"SmolLM2 135M Instruct","local_path":"C:\\Users\\alice\\Models\\SmolLM2-135M-Instruct-Q4_K_M.gguf","repo":"local"}}}}}`)
	if err := os.WriteFile(filepath.Join(winDir, "inputs.json"), winInputs, 0o644); err != nil {
		t.Fatal(err)
	}
	winSum := sha256.Sum256(winInputs)
	winMan, _ := json.Marshal(map[string]any{
		"sealed": true,
		"files":  map[string]any{"inputs.json": map[string]any{"sha256": hex.EncodeToString(winSum[:]), "bytes": len(winInputs), "derived": false}},
	})
	if err := os.WriteFile(filepath.Join(winDir, "manifest.json"), winMan, 0o644); err != nil {
		t.Fatal(err)
	}
	winRun := run
	winRun.Source.Path = winDir
	winPayload, err := buildSubmissionFromReportRun(winDir, winRun, "public", "")
	if err != nil {
		t.Fatalf("windows archive buildSubmissionFromReportRun: %v", err)
	}
	if winPayload.ArtifactID != "model-smollm2-135m" || winPayload.BindingConfidence != "catalog_matched" || winPayload.ModelSourceRef != "SmolLM2-135M-Instruct-Q4_K_M.gguf" || strings.Contains(winPayload.ModelSourceRef, `\`) {
		t.Fatalf("unexpected windows archive binding: %+v", winPayload)
	}
	unmatchedID, unmatchedConf := resolveCatalogBindingForRun([]string{`C:\Users\alice\Models\custom-local.gguf`})
	if unmatchedID != "custom-local" || unmatchedConf != "unmatched_local" || strings.Contains(unmatchedID, `\`) {
		t.Fatalf("unexpected windows unmatched fallback: id=%q conf=%q", unmatchedID, unmatchedConf)
	}

	// Tampering original evidence causes VerifyManifestAndHash rejection.
	if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), []byte("tampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := buildSubmissionFromReportRun(runDir, run, "public", ""); err == nil {
		t.Fatalf("expected tampered evidence file to be rejected")
	}
}
