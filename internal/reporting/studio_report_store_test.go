package reporting

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/store"
)

func dashboardFieldMap(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	runs := parsed["runs"].([]any)
	return runs[0].(map[string]any)["dashboard"].(map[string]any)
}

func TestBackfillTrialToStorePreservesTelemetryAndMatchesDiskDashboard(t *testing.T) {
	ctx := context.Background()
	fixtureDir := filepath.Join("testdata", "sealed_run")
	td, err := analysis.ReadTrial(fixtureDir, analysis.ReadTrialOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("ReadTrial: %v", err)
	}
	if len(td.Samples) == 0 {
		t.Fatalf("expected fixture %s to contain telemetry samples", fixtureDir)
	}

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	rec, err := analysis.BackfillTrialToStore(ctx, wdb, td, fixtureDir, "")
	if err != nil {
		t.Fatalf("BackfillTrialToStore: %v", err)
	}
	if !rec.TelemetryIndexed {
		t.Fatalf("expected BackfillTrialToStore to mark TelemetryIndexed=true")
	}
	tel, err := wdb.ListRunTelemetry(ctx, rec.RunID, store.Budget{})
	if err != nil {
		t.Fatalf("ListRunTelemetry: %v", err)
	}
	if len(tel) != len(td.Samples) {
		t.Fatalf("telemetry count = %d, want %d", len(tel), len(td.Samples))
	}

	diskDoc, err := BuildStudioReport([]string{fixtureDir})
	if err != nil {
		t.Fatalf("BuildStudioReport: %v", err)
	}
	storeDoc, _, err := BuildStudioReportFromStore(ctx, wdb, []string{rec.RunID})
	if err != nil {
		t.Fatalf("BuildStudioReportFromStore: %v", err)
	}

	diskDash := dashboardFieldMap(t, diskDoc)
	storeDash := dashboardFieldMap(t, storeDoc)
	for _, key := range []string{
		"sampled_peak_rss_bytes",
		"sampled_peak_rss_reason",
		"sampled_minimum_available_bytes",
		"minimum_available_reason",
		"sampled_peak_gpu_memory_bytes",
		"sampled_peak_gpu_memory_reason",
	} {
		if storeDash[key] != diskDash[key] {
			t.Fatalf("dashboard[%q] mismatch: store=%#v disk=%#v", key, storeDash[key], diskDash[key])
		}
	}
	if storeDash["sampled_peak_rss_bytes"] == nil {
		t.Fatalf("expected non-nil sampled_peak_rss_bytes, got nil (reason=%v)", storeDash["sampled_peak_rss_reason"])
	}
}

func TestStoreReportGenuineZeroSampleRunRetainsMissingReason(t *testing.T) {
	ctx := context.Background()
	fixtureDir := filepath.Join("testdata", "sealed_run")
	td, err := analysis.ReadTrial(fixtureDir, analysis.ReadTrialOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("ReadTrial: %v", err)
	}
	// Strip samples to simulate a genuine zero-sample trial indexed via BackfillTrialToStore.
	td.Samples = nil

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	rec, err := analysis.BackfillTrialToStore(ctx, wdb, td, fixtureDir, "")
	if err != nil {
		t.Fatalf("BackfillTrialToStore: %v", err)
	}
	if !rec.TelemetryIndexed {
		t.Fatalf("expected zero-sample indexed run to have TelemetryIndexed=true")
	}

	storeDoc, _, err := BuildStudioReportFromStore(ctx, wdb, []string{rec.RunID})
	if err != nil {
		t.Fatalf("BuildStudioReportFromStore should succeed for genuine zero-sample run, got: %v", err)
	}
	dash := dashboardFieldMap(t, storeDoc)
	if dash["sampled_peak_rss_bytes"] != nil {
		t.Fatalf("expected nil sampled_peak_rss_bytes, got %v", dash["sampled_peak_rss_bytes"])
	}
	if dash["sampled_peak_rss_reason"] != "resource_samples_missing" {
		t.Fatalf("sampled_peak_rss_reason = %v, want resource_samples_missing", dash["sampled_peak_rss_reason"])
	}
}

func TestStoreReportLegacyIncompleteRowFallsBackToDisk(t *testing.T) {
	ctx := context.Background()
	fixtureDir := filepath.Join("testdata", "sealed_run")
	absFixture, err := filepath.Abs(fixtureDir)
	if err != nil {
		t.Fatal(err)
	}
	td, err := analysis.ReadTrial(absFixture, analysis.ReadTrialOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("ReadTrial: %v", err)
	}

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	rec, err := analysis.BackfillTrialToStore(ctx, wdb, td, absFixture, "")
	if err != nil {
		t.Fatalf("BackfillTrialToStore: %v", err)
	}
	// Simulate a legacy v3 backfilled row: telemetry_indexed=0 and 0 rows in run_telemetry.
	if _, err := wdb.DB().Writer.ExecContext(ctx, `DELETE FROM run_telemetry WHERE run_id = ?;`, rec.RunID); err != nil {
		t.Fatalf("delete run_telemetry: %v", err)
	}
	if _, err := wdb.DB().Writer.ExecContext(ctx, `UPDATE runs SET telemetry_indexed = 0 WHERE run_id = ?;`, rec.RunID); err != nil {
		t.Fatalf("reset telemetry_indexed: %v", err)
	}

	if _, _, err := BuildStudioReportFromStore(ctx, wdb, []string{rec.RunID}); !errors.Is(err, ErrStoreRunIncomplete) {
		t.Fatalf("expected ErrStoreRunIncomplete for legacy incomplete row, got %v", err)
	}

	// WriteStudioReportWithStoreContext must seamlessly fall back to disk and preserve valid RSS!
	res, _, err := WriteStudioReportWithStoreContext(ctx, wdb, []string{absFixture}, "")
	if err != nil {
		t.Fatalf("WriteStudioReportWithStoreContext fallback failed: %v", err)
	}
	dash := dashboardFieldMap(t, res.Document)
	if dash["sampled_peak_rss_bytes"] == nil {
		t.Fatalf("expected disk fallback to preserve sampled_peak_rss_bytes, got nil (reason=%v)", dash["sampled_peak_rss_reason"])
	}
}

func TestStoreReportBackfillReplacesLegacyClocklessTelemetryAndFallsBackBeforeRebuild(t *testing.T) {
	ctx := context.Background()
	fixtureDir := filepath.Join("testdata", "sealed_run")
	absFixture, err := filepath.Abs(fixtureDir)
	if err != nil {
		t.Fatal(err)
	}
	diskDoc, err := BuildStudioReport([]string{absFixture})
	if err != nil {
		t.Fatalf("BuildStudioReport: %v", err)
	}
	diskDash := dashboardFieldMap(t, diskDoc)

	td, err := analysis.ReadTrial(absFixture, analysis.ReadTrialOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("ReadTrial: %v", err)
	}
	if len(td.Samples) == 0 {
		t.Fatalf("expected sealed_run fixture to contain telemetry samples")
	}

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	rec, err := analysis.BackfillTrialToStore(ctx, wdb, td, absFixture, "")
	if err != nil {
		t.Fatalf("initial BackfillTrialToStore: %v", err)
	}

	// Simulate a legacy pre-v4 workspace.db row: telemetry_indexed=0 with 1-based clockless
	// rows (seq=1..N, clock_id='') so a stale tail row at seq=N would survive a plain UPSERT.
	if _, err := wdb.DB().Writer.ExecContext(ctx, `DELETE FROM run_telemetry WHERE run_id = ?;`, rec.RunID); err != nil {
		t.Fatalf("clear run_telemetry: %v", err)
	}
	legacyRows := analysis.BuildRunTelemetryRecords(rec.RunID, td.Samples)
	for i := range legacyRows {
		legacyRows[i].Seq = int64(i + 1)
		legacyRows[i].ClockID = ""
	}
	if err := wdb.AppendRunTelemetry(ctx, rec.RunID, legacyRows); err != nil {
		t.Fatalf("seed legacy 1-based telemetry: %v", err)
	}
	if _, err := wdb.DB().Writer.ExecContext(ctx, `UPDATE runs SET telemetry_indexed = 0 WHERE run_id = ?;`, rec.RunID); err != nil {
		t.Fatalf("reset telemetry_indexed: %v", err)
	}

	// Before backfill, even non-empty legacy rows MUST trigger ErrStoreRunIncomplete and disk fallback.
	if _, _, err := BuildStudioReportFromStore(ctx, wdb, []string{rec.RunID}); !errors.Is(err, ErrStoreRunIncomplete) {
		t.Fatalf("expected ErrStoreRunIncomplete for unindexed row with legacy samples, got %v", err)
	}
	fbRes, _, err := WriteStudioReportWithStoreContext(ctx, wdb, []string{absFixture}, "")
	if err != nil {
		t.Fatalf("WriteStudioReportWithStoreContext fallback: %v", err)
	}
	fbDash := dashboardFieldMap(t, fbRes.Document)
	if fbDash["sampled_peak_rss_bytes"] == nil {
		t.Fatalf("expected disk fallback to preserve sampled_peak_rss_bytes, got nil (reason=%v)", fbDash["sampled_peak_rss_reason"])
	}

	// Full backfill (and repeated backfill) must atomically replace all rows, leaving no stale tail row.
	for attempt := 1; attempt <= 2; attempt++ {
		if _, err := analysis.BackfillTrialToStore(ctx, wdb, td, absFixture, ""); err != nil {
			t.Fatalf("BackfillTrialToStore attempt %d: %v", attempt, err)
		}
		gotTel, err := wdb.ListRunTelemetry(ctx, rec.RunID, store.Budget{})
		if err != nil {
			t.Fatalf("ListRunTelemetry attempt %d: %v", attempt, err)
		}
		if len(gotTel) != len(td.Samples) {
			t.Fatalf("attempt %d telemetry count = %d, want %d (stale tail row leaked)", attempt, len(gotTel), len(td.Samples))
		}
		for i, row := range gotTel {
			if row.Seq != int64(i) {
				t.Fatalf("attempt %d row[%d].Seq = %d, want %d", attempt, i, row.Seq, i)
			}
			if row.ClockID == "" {
				t.Fatalf("attempt %d row[%d] has empty ClockID after replacement backfill", attempt, i)
			}
		}
	}

	storeDoc, _, err := BuildStudioReportFromStore(ctx, wdb, []string{rec.RunID})
	if err != nil {
		t.Fatalf("BuildStudioReportFromStore after replacement backfill: %v", err)
	}
	storeDash := dashboardFieldMap(t, storeDoc)
	for _, key := range []string{
		"sampled_peak_rss_bytes",
		"sampled_peak_rss_reason",
		"sampled_minimum_available_bytes",
		"sampled_minimum_available_reason",
	} {
		if storeDash[key] != diskDash[key] {
			t.Fatalf("dashboard[%q] mismatch after replacement backfill: store=%v disk=%v", key, storeDash[key], diskDash[key])
		}
	}
}
