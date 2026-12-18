package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"inferyard/internal/community"
	"inferyard/internal/store"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func shareFixture(t *testing.T) *viewState {
	t.Helper()
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", "http://127.0.0.1:1")
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "test")
	idx, err := inferyard.ParseStudioReport(reportFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	run := &idx.Runs[0]
	run.Source = core.ReportSource{RunID: "run-01", Path: writeSealedRunDirForTest(t, true)}
	run.Model, run.Profile.Title = "SmolLM2 135M Instruct", ptr("SmolLM2 135M Instruct Q4_K_M")
	run.Facets.BundleLabel = "zh-core-v3 · 3.1.0"
	run.Profile.Machine.CPU = ptr("Apple M4")
	run.Profile.Engine.Family = ptr("llama-cpp")
	run.ContextSize = ptr(int64(8192))
	s := readyState("reports")
	s.ctx = t.Context()
	s.openedReport = &reportViewState{reference: "20261212-zh-core", index: &idx}
	return s
}

func signInSharer(t *testing.T, login string) {
	t.Helper()
	raw, err := json.Marshal(community.Credentials{
		SchemaVersion: 1, SupabaseURL: community.SupabaseURL(), UserID: "id-" + login,
		GitHubLogin: login, AccessToken: "test-" + login,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(community.AuthCredentialsPath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	invalidateCommunityAuthDiskCache()
}

func shareUpdates(s *viewState) <-chan func() {
	pending := make(chan func(), 4)
	s.updateWindow = func(fn func()) { pending <- fn }
	return pending
}

func waitShareUpdate(t *testing.T, pending <-chan func()) {
	t.Helper()
	select {
	case update := <-pending:
		update()
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for share update")
	}
}

func TestCommunityPushAnonymousRetryAndDuplicate(t *testing.T) {
	s := shareFixture(t)
	requests := make(chan community.SubmissionPayload, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body community.SubmissionPayload
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests <- body
		if len(requests) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate_limit_exceeded"}`))
			return
		}
		_, _ = w.Write([]byte(`{"outcome":"duplicate","submission_id":8,"status":"approved","visibility":"public"}`))
	}))
	defer server.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", server.URL)
	signInSharer(t, "alex-lab")
	pending := shareUpdates(s)
	tt := renderThemed(s.view, 1120, 770)
	settleFrames(tt)
	click(t, tt, l10n.TR("reports.community.visibility_anonymous"))
	click(t, tt, l10n.TR("reports.community.add_note"))
	settleFrames(tt)
	tt.Type("Metal · 8K")
	settleFrames(tt)
	requireFind(t, tt, "10 / 280")
	click(t, tt, l10n.TR("reports.community.share_button"))
	waitShareUpdate(t, pending)
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("reports.community.error_limit"), "10 / 280")
	requireNoTexts(t, tt, "rate_limit_exceeded")
	click(t, tt, l10n.TR("reports.community.retry"))
	waitShareUpdate(t, pending)
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("reports.community.status_duplicate"), l10n.TR("reports.community.approved"))
	requireNoTexts(t, tt, l10n.TR("reports.community.visibility_anonymous"))
	if len(requests) != 2 {
		t.Fatalf("expected two attempts, got %d", len(requests))
	}
	for range 2 {
		if body := <-requests; body.Visibility != "anonymous" || body.Note != "Metal · 8K" {
			t.Fatalf("lost draft on submission: %q %q", body.Visibility, body.Note)
		}
	}
}

func TestCommunityPushRunAndAccountIsolation(t *testing.T) {
	s := shareFixture(t)
	second := s.openedReport.index.Runs[0]
	second.Source.Path, second.Source.RunID = writeSealedRunDirForTest(t, false), "run-02"
	second.Facets.BundleLabel = "zh-smoke-v3 · 3.0.0"
	s.openedReport.index.Runs = append(s.openedReport.index.Runs, second)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body community.SubmissionPayload
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Suite != "zh-smoke" {
			t.Errorf("expected selected smoke run, got %q (%v)", body.Suite, err)
		}
		_, _ = w.Write([]byte(`{"outcome":"created","submission_id":9,"status":"pending","visibility":"public"}`))
	}))
	defer server.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", server.URL)
	signInSharer(t, "alex-lab")
	pending := shareUpdates(s)
	tt := renderThemed(s.view, 1180, 820)
	settleFrames(tt)
	push, done := l10n.TR("reports.community.share_button"), l10n.TR("reports.community.status_created")
	click(t, tt, l10n.TR("reports.detail.next_run"))
	settleFrames(tt)
	click(t, tt, push)
	click(t, tt, l10n.TR("reports.detail.prev_run"))
	waitShareUpdate(t, pending)
	settleFrames(tt)
	requireFind(t, tt, push)
	requireNoTexts(t, tt, done)
	click(t, tt, l10n.TR("reports.detail.next_run"))
	settleFrames(tt)
	requireFind(t, tt, done)
	signInSharer(t, "other-user")
	settleFrames(tt)
	requireTexts(t, tt, push, l10n.TRf("reports.community.public_attribution", "login", "other-user"))
	requireNoTexts(t, tt, done, l10n.TRf("reports.community.public_attribution", "login", "alex-lab"))
}

func TestCommunityPushResolvesRelativeSourcesAndChecksManifest(t *testing.T) {
	s := shareFixture(t)
	svc, dir := reportFixtureService(t)
	s.service = svc
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	run := s.openedReport.index.Runs[0]
	run.Source.Path = "run-01"
	if got := s.resolveLocalRunDirForReport(filepath.Base(dir), run); got != filepath.Join(dir, "run-01") {
		t.Fatalf("resolved a run outside the report directory: %q", got)
	}
	for _, ref := range []string{dir, filepath.Base(dir)} {
		for _, path := range []string{"../another-run", "runs/../../outside"} {
			run.Source.Path = path
			if got := s.resolveLocalRunDirForReport(ref, run); got != "" {
				t.Errorf("relative source %q escaped %q: %q", path, ref, got)
			}
		}
	}
	run.Source.Path = writeSealedRunDirForTest(t, true)
	src := shareSource{dir: run.Source.Path, reportRun: &run}
	other, err := community.ManifestSHA256(writeSealedRunDirForTest(t, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, problem := src.submit(t.Context(), shareKey{project: community.SupabaseURL(), userID: "alex", manifest: other}, "public", ""); problem != "reports.community.error_changed" {
		t.Fatalf("expected changed manifest to block submission, got %q", problem)
	}
}

func TestCommunityPushRejectsRelativeSymlinkOutsideReport(t *testing.T) {
	s := shareFixture(t)
	run := s.openedReport.index.Runs[0]
	dir := t.TempDir()
	if err := os.Symlink(run.Source.Path, filepath.Join(dir, "run-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	run.Source.Path = "run-link"
	if got := s.resolveLocalRunDirForReport(dir, run); got != "" {
		t.Fatalf("relative symlink resolved to a run outside the report: %q", got)
	}
}

func TestCommunityShareRunAndReportUseWorkspaceDBRunDigest(t *testing.T) {
	ctx := context.Background()
	svc, ws := newInitializedTestWorkspace(t)

	// Place a valid sealed run inside the initialized workspace and index it in workspace.db.
	srcDir := writeSealedRunDirForTest(t, true)
	runDir := filepath.Join(ws, "results", "indexed-run-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"inputs.json", "events.jsonl", "manifest.json"} {
		raw, err := os.ReadFile(filepath.Join(srcDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if resolved, err := filepath.EvalSymlinks(runDir); err == nil {
		runDir = filepath.Clean(resolved)
	}
	fileManifestSHA, err := community.ManifestSHA256(runDir)
	if err != nil {
		t.Fatalf("ManifestSHA256: %v", err)
	}

	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	cfgJSON := `{"model":{"display_name":"SmolLM2 135M Instruct","local_path":"/Users/alice/.inferyard/models/SmolLM2-135M-Instruct-Q4_K_M.gguf"},"engine":{"adapter":"prism_llama_server_v1","family":"llama-cpp","backend":"metal"},"conditions":{"context_size":8192},"generation":{"reasoning_mode":"on"}}`
	envJSON := `{"cpu_model":"Apple M4","memory_total_bytes":17179869184}`
	if err := wdb.BeginRun(ctx, store.RunRecord{
		RunID:              "indexed-run-1",
		RunPath:            runDir,
		BundleID:           "zh-smoke-v3",
		BundleVersion:      "3.0.0",
		ModelName:          "SmolLM2 135M Instruct",
		EngineFamily:       "llama-cpp",
		Backend:            "metal",
		ContextSize:        8192,
		ReasoningMode:      "on",
		TotalCases:         2,
		StartedAt:          "2026-04-01T12:00:00Z",
		ConfigSnapshotJSON: cfgJSON,
		EnvSnapshotJSON:    envJSON,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	decTPS, outTPS, latP50 := 88.5, 76.2, 15.0
	peakMem := int64(512 << 20)
	runDigest, err := wdb.SealRun(ctx, store.RunSealParams{
		RunID:              "indexed-run-1",
		Status:             "complete",
		Completeness:       "complete",
		StopReason:         "plan_finished",
		ScorerVersion:      "phase2.v3",
		BundleVersion:      "3.0.0",
		TelemetryIndexed:   true,
		PassedCases:        2,
		ValidCases:         2,
		TotalCases:         2,
		DecodeTPS:          &decTPS,
		OutputTPS:          &outTPS,
		LatencyP50MS:       &latP50,
		PeakMemoryBytes:    &peakMem,
		CategoryScoresJSON: `{"math":{"passed":2,"total":2,"pass_rate":1}}`,
		ConfigSnapshotJSON: cfgJSON,
		EnvSnapshotJSON:    envJSON,
	})
	if err != nil {
		t.Fatalf("SealRun: %v", err)
	}
	_ = wdb.Close()
	if runDigest == fileManifestSHA {
		t.Fatalf("expected run_digest %q to differ from manifest.json sha %q", runDigest, fileManifestSHA)
	}

	s := shareFixture(t)
	s.service = svc
	run := s.openedReport.index.Runs[0]
	run.Source = core.ReportSource{RunID: "indexed-run-1", Path: runDir}
	run.Facets.BundleLabel = "zh-smoke-v3 · 3.0.0"

	// 1. Report share digest + projection must use run_digest and match each other.
	reportDigest := s.resolveShareDigest(runDir, run.Source.RunID)
	if reportDigest != runDigest {
		t.Fatalf("report share digest = %q, want run_digest %q", reportDigest, runDigest)
	}
	reportSrc := shareSource{dir: runDir, runID: run.Source.RunID, manifest: reportDigest, reportRun: &run, service: svc}
	reportPayload, err := reportSrc.project("public", "")
	if err != nil {
		t.Fatalf("reportSrc.project: %v", err)
	}
	if reportPayload.SourceManifestSHA256 != runDigest || reportPayload.OutputTPS == nil || *reportPayload.OutputTPS != outTPS || reportPayload.PeakMemBytes == nil || *reportPayload.PeakMemBytes != peakMem {
		t.Fatalf("unexpected report share payload: %+v", reportPayload)
	}

	// 2. Run share digest + projection must also use run_digest and match report share.
	runDigestGot := s.resolveShareDigest(runDir, "indexed-run-1")
	if runDigestGot != runDigest {
		t.Fatalf("run share digest = %q, want run_digest %q", runDigestGot, runDigest)
	}
	runSrc := shareSource{dir: runDir, runID: "indexed-run-1", manifest: runDigestGot, service: svc}
	runPayload, err := runSrc.project("public", "")
	if err != nil {
		t.Fatalf("runSrc.project: %v", err)
	}
	if runPayload.SourceManifestSHA256 != runDigest || runPayload.OutputTPS == nil || *runPayload.OutputTPS != outTPS || runPayload.PeakMemBytes == nil || *runPayload.PeakMemBytes != peakMem {
		t.Fatalf("unexpected run share payload: %+v", runPayload)
	}
}
