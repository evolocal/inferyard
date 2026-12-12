package pages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestSettingsCommunitySignInHasNoRace(t *testing.T) {
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := readyState("settings")
	s.ctx = ctx
	tt := testUI(func(c *ui.Context) { s.settingsCommunitySection(c) }, 900, 400)
	tt.Frame()
	click(t, tt, l10n.TR("settings.community.sign_in"))
	tt.Frame()
	cancel()
}

func TestSettingsCommunityAuthCardSyncsExternalLoginAndLogout(t *testing.T) {
	authPath := filepath.Join(t.TempDir(), "auth.json")
	t.Setenv("INFERYARD_AUTH_PATH", authPath)

	s := readyState("settings")
	tt := testUI(func(c *ui.Context) { s.settingsCommunitySection(c) }, 900, 400)
	tt.Frame()
	requireFind(t, tt, l10n.TR("settings.community.sign_in"))

	// Write credentials externally (simulating CLI login) — same viewState detects change on next frame.
	creds := map[string]any{
		"schema_version": 1,
		"supabase_url":   community.SupabaseURL(),
		"access_token":   "tok",
		"refresh_token":  "ref",
		"user_id":        "11111111-1111-1111-1111-111111111111",
		"github_login":   "alice_bench",
	}
	raw, _ := json.Marshal(creds)
	if err := os.WriteFile(authPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	requireFind(t, tt, l10n.TRf("settings.community.signed_in_desc", "login", "alice_bench"))
	requireFind(t, tt, l10n.TR("settings.community.sign_out"))

	// External CLI logout is reflected immediately on the same viewState.
	if err := community.Logout(); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	requireFind(t, tt, l10n.TR("settings.community.sign_in"))
}

func TestSidebarAccountBarAndLeaderboardEntry(t *testing.T) {
	authPath := filepath.Join(t.TempDir(), "auth.json")
	t.Setenv("INFERYARD_AUTH_PATH", authPath)

	s := readyState("benchmarks")
	tt := testUI(func(c *ui.Context) { s.renderLeftNav(c, true) }, 260, 760)
	tt.Frame()
	requireFind(t, tt, l10n.TR("shell.account.sign_in"))
	requireFind(t, tt, l10n.TR("shell.nav.leaderboard"))

	creds := map[string]any{
		"schema_version": 1,
		"supabase_url":   community.SupabaseURL(),
		"access_token":   "tok",
		"refresh_token":  "ref",
		"user_id":        "11111111-1111-1111-1111-111111111111",
		"github_login":   "alice_bench",
	}
	raw, _ := json.Marshal(creds)
	if err := os.WriteFile(authPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	requireFind(t, tt, "@alice_bench")
	click(t, tt, l10n.TR("shell.account.sign_out"))
	tt.Frame()
	requireFind(t, tt, l10n.TR("shell.account.sign_in"))
}

func TestAvatarFailureDoesNotRetryEveryFrameAndRetriesAfterRelogin(t *testing.T) {
	var hits atomic.Int32
	var serveOK atomic.Bool
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 20, G: 120, B: 220, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		if !serveOK.Load() {
			http.NotFound(w, nil)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBuf.Bytes())
	}))
	defer srv.Close()

	authPath := filepath.Join(t.TempDir(), "auth.json")
	t.Setenv("INFERYARD_AUTH_PATH", authPath)
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	creds := map[string]any{
		"schema_version": 1,
		"supabase_url":   community.SupabaseURL(),
		"access_token":   "tok",
		"refresh_token":  "ref",
		"user_id":        "11111111-1111-1111-1111-111111111111",
		"github_login":   "alice_bench",
		"avatar_url":     srv.URL + "/avatar.png",
	}
	raw, _ := json.Marshal(creds)
	if err := os.WriteFile(authPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	pending := make(chan func(), 8)
	s := readyState("overview")
	s.updateWindow = func(fn func()) { pending <- fn }
	tt := testUI(func(c *ui.Context) { s.sidebarAccountBar(c) }, 260, 120)
	tt.Frame()
	select {
	case fn := <-pending:
		fn()
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial avatar 404 callback")
	}
	for range 5 {
		tt.Frame()
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 avatar fetch attempt on 404, got %d", got)
	}

	// Logout clears avatar failure state; re-login with the same URL fetches the recovered PNG.
	click(t, tt, l10n.TR("shell.account.sign_out"))
	tt.Frame()
	serveOK.Store(true)
	if err := os.WriteFile(authPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	select {
	case fn := <-pending:
		fn()
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for relogin avatar callback")
	}
	tt.Frame()
	if got := hits.Load(); got != 2 || s.community.avatarBitmap == nil {
		t.Fatalf("expected relogin to retry and load avatar bitmap: hits=%d bitmap=%v", got, s.community.avatarBitmap != nil)
	}
}

func TestModelCatalogDrawerShowsCachedCommunityBenchmarks(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", cacheDir)

	// Empty state still shows Community Benchmarks section and empty hint.
	sEmpty := readyState("models")
	ttEmpty := testUI(func(c *ui.Context) { sEmpty.renderDrawerCommunityBenchmarks(c, "model-qwen3-0.6b-q8", "local") }, 600, 500)
	ttEmpty.Frame()
	requireFind(t, ttEmpty, l10n.TR("models.catalog.community.heading"))
	requireFind(t, ttEmpty, l10n.TR("models.catalog.community.empty"))
	requireFind(t, ttEmpty, l10n.TR("models.catalog.community.open_board"))
	aggRaw := `[{
		"artifact_id": "model-qwen3-0.6b-q8",
		"hardware_class": "apple-m4-max-64gb",
		"engine": "llama-cpp",
		"backend": "metal",
		"suite": "zh-core",
		"bundle_version": "3.1.0",
		"scorer_version": "phase2.v3",
		"reasoning_mode": "off",
		"speed_metric": "decode_tps",
		"median_tps": 91.5,
		"median_pass_rate": 0.9,
		"sample_count": 4,
		"contributor_count": 3
	},{
		"artifact_id": "model-qwen3-0.6b-q8", "engine": "omlx", "backend": "metal",
		"median_tps": 80.0, "median_pass_rate": 0.82, "sample_count": 6
	},{
		"artifact_id": "model-qwen3-0.6b-q8", "engine": "mlx-lm", "backend": "metal",
		"reasoning_mode": "on", "median_tps": 24.5, "median_pass_rate": 0.72, "sample_count": 2
	}]`
	if err := os.WriteFile(filepath.Join(cacheDir, "community-aggregates.json"), []byte(aggRaw), 0o644); err != nil {
		t.Fatal(err)
	}

	s := readyState("models")
	tt := testUI(func(c *ui.Context) { s.renderDrawerCommunityBenchmarks(c, "model-qwen3-0.6b-q8", "local") }, 600, 500)
	tt.Frame()
	requireFind(t, tt, l10n.TR("models.catalog.community.heading"))
	requireFind(t, tt, "24.5 tok/s · 72.0%")
	requireNoTexts(t, tt, "91.5 tok/s · 90.0%", "80.0 tok/s · 82.0%")
}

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
