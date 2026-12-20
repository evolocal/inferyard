package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestW4B_ComputeRunDigestNormalizesDefaultsAndRejectsInvalidJSON(t *testing.T) {
	base := RunRecord{
		RunID:              "r-digest",
		StartupParamsJSON:  "",
		ConfigSnapshotJSON: "",
		EnvSnapshotJSON:    "",
		L05StatsJSON:       "",
		LimitationsJSON:    "",
	}
	explicit := base
	explicit.StartupParamsJSON = " { } "
	explicit.ConfigSnapshotJSON = "{}\n"
	explicit.EnvSnapshotJSON = "{}"
	explicit.L05StatsJSON = "{}"
	explicit.LimitationsJSON = " [ ] "

	d1, err := ComputeRunDigest(base, nil)
	if err != nil {
		t.Fatalf("ComputeRunDigest(empty): %v", err)
	}
	d2, err := ComputeRunDigest(explicit, nil)
	if err != nil {
		t.Fatalf("ComputeRunDigest(explicit): %v", err)
	}
	if d1 != d2 {
		t.Fatalf("expected identical digest for empty vs default JSON, got %s vs %s", d1, d2)
	}

	bad := base
	bad.StartupParamsJSON = "{not-json"
	if _, err := ComputeRunDigest(bad, nil); err == nil {
		t.Fatal("expected error for malformed JSON in ComputeRunDigest")
	}
}

func TestW4B_UpdateRunScoresChecksRunAndCaseIDAndRollsBack(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	if err := wdb.UpdateRunScores(ctx, "missing-run", "v2", 1, 1, 1, nil, "{}", "", nil); err == nil {
		t.Fatal("expected error when run_id does not exist")
	}

	if err := wdb.BeginRun(ctx, RunRecord{
		RunID:         "r-score",
		RunPath:       filepath.Join(ws, "results", "r-score"),
		ScorerVersion: "v1",
		StartedAt:     "2026-04-01T10:00:00Z",
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	passFalse := false
	passTrue := true
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, RunCaseRecord{
		RunID:          "r-score",
		Ord:            0,
		CaseID:         "case-a",
		ExecutionState: "completed",
		QualityState:   "fail",
		Passed:         &passFalse,
	}, nil); err != nil {
		t.Fatalf("UpsertRunCaseWithTelemetry: %v", err)
	}

	// Mismatched case_id must fail and roll back the runs update.
	if err := wdb.UpdateRunScores(ctx, "r-score", "v2", 1, 1, 1, nil, "{}", "", []RunCaseScoreUpdate{
		{Ord: 0, CaseID: "wrong-case", QualityState: "pass", Passed: &passTrue},
	}); err == nil {
		t.Fatal("expected error for mismatched case_id")
	}
	gotRun, found, err := wdb.GetRun(ctx, "r-score")
	if err != nil || !found || gotRun.ScorerVersion != "v1" || gotRun.PassedCases != 0 {
		t.Fatalf("expected rollback on mismatched case_id, got found=%v run=%+v err=%v", found, gotRun, err)
	}

	if err := wdb.UpdateRunScores(ctx, "r-score", "v2", 1, 1, 1, nil, "{}", "", []RunCaseScoreUpdate{
		{Ord: 0, CaseID: "case-a", QualityState: "pass", Passed: &passTrue},
	}); err != nil {
		t.Fatalf("expected UpdateRunScores to succeed: %v", err)
	}
	gotCases, err := wdb.ListRunCases(ctx, "r-score", Budget{})
	if err != nil || len(gotCases) != 1 || gotCases[0].QualityState != "pass" || gotCases[0].Passed == nil || !*gotCases[0].Passed {
		t.Fatalf("unexpected run_cases after UpdateRunScores: %+v err=%v", gotCases, err)
	}
}

func TestW4B_UpsertBundleValidatesPayloadAndPreservesUpdatedAt(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	if _, err := wdb.UpsertBundle(ctx, BundleRecord{
		BundleID:     "empty",
		BundleSHA256: strings.Repeat("a", 64),
	}); err == nil {
		t.Fatal("expected error for empty PayloadJSON")
	}

	payload := []byte(`{"bundle_id":"b1","cases":[]}`)
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	if _, err := wdb.UpsertBundle(ctx, BundleRecord{
		BundleID:     "b1",
		BundleSHA256: strings.ToUpper(wantSHA),
		PayloadJSON:  payload,
	}); err == nil {
		t.Fatal("expected error for uppercase bundle sha256")
	}
	if _, err := wdb.UpsertBundle(ctx, BundleRecord{
		BundleID:     "b1",
		BundleSHA256: strings.Repeat("b", 64),
		PayloadJSON:  payload,
	}); err == nil {
		t.Fatal("expected error for mismatched bundle sha256")
	}

	t1 := "2026-04-01T10:00:00Z"
	t2 := "2026-04-02T10:00:00Z"
	sha, err := wdb.UpsertBundle(ctx, BundleRecord{
		BundleSHA256: wantSHA,
		BundleID:     "b1",
		Version:      "v1",
		CaseCount:    1,
		PayloadJSON:  payload,
		UpdatedAt:    t1,
	})
	if err != nil || sha != wantSHA {
		t.Fatalf("UpsertBundle initial: sha=%q err=%v", sha, err)
	}
	if _, err := wdb.UpsertBundle(ctx, BundleRecord{
		BundleSHA256: wantSHA,
		BundleID:     "b1",
		Version:      "v1",
		CaseCount:    1,
		PayloadJSON:  payload,
		UpdatedAt:    t2,
	}); err != nil {
		t.Fatalf("UpsertBundle duplicate: %v", err)
	}
	got, ok, err := wdb.GetBundle(ctx, wantSHA)
	if err != nil || !ok || got.UpdatedAt != t1 {
		t.Fatalf("expected updated_at preserved as %q, got ok=%v updated_at=%q err=%v", t1, ok, got.UpdatedAt, err)
	}
}

func TestW4B_UpsertReportValidatesRunCountAndClearsStalePayload(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	if err := wdb.UpsertReport(ctx, ReportRecord{
		ReportID: "bad-count",
		RunCount: 2,
		RunIDs:   []string{"r1"},
	}); err == nil {
		t.Fatal("expected error when RunCount != len(RunIDs)")
	}

	if err := wdb.UpsertReport(ctx, ReportRecord{
		ReportID:    "rep-clear",
		ReportPath:  "/reports/rep-clear",
		ModifiedAt:  "2026-04-01T10:00:00Z",
		RunIDs:      []string{"r1"},
		PayloadJSON: []byte(`{"v":1}`),
	}); err != nil {
		t.Fatalf("UpsertReport initial: %v", err)
	}
	if err := wdb.UpsertReport(ctx, ReportRecord{
		ReportID:    "rep-clear",
		ReportPath:  "/reports/rep-clear",
		ModifiedAt:  "2026-04-01T10:01:00Z",
		RunIDs:      []string{"r1"},
		PayloadJSON: nil,
	}); err != nil {
		t.Fatalf("UpsertReport empty replace: %v", err)
	}
	got, ok, err := wdb.GetReport(ctx, "rep-clear")
	if err != nil || !ok || len(got.PayloadJSON) != 0 || got.PayloadBytes != 0 {
		t.Fatalf("expected stale payload cleared, got ok=%v payload=%q bytes=%d err=%v", ok, string(got.PayloadJSON), got.PayloadBytes, err)
	}
	byPath, ok, err := wdb.GetReportByPath(ctx, "/reports/rep-clear")
	if err != nil || !ok || byPath.ReportID != "rep-clear" || len(byPath.RunIDs) != 1 {
		t.Fatalf("GetReportByPath: ok=%v got=%+v err=%v", ok, byPath, err)
	}
	sum, ok, err := wdb.GetReportSummary(ctx, "rep-clear")
	if err != nil || !ok || sum.PayloadBytes != 0 || len(sum.RunIDs) != 1 {
		t.Fatalf("GetReportSummary: ok=%v sum=%+v err=%v", ok, sum, err)
	}
	sums, err := wdb.ListReportSummaries(ctx, Budget{})
	if err != nil || len(sums) != 1 || sums[0].ReportID != "rep-clear" {
		t.Fatalf("ListReportSummaries: %+v err=%v", sums, err)
	}
	if err := wdb.SaveSweep(ctx, SweepRow{
		SweepID: "sw-snap", SchemaVersion: 1, NodeID: "local", State: "done", CreatedAt: "2026-04-01T10:00:00Z", HeaderJSON: `{}`,
	}, []SweepItemRow{{SweepID: "sw-snap", ItemIndex: 0, Status: "done", ItemJSON: `{}`}}); err != nil {
		t.Fatalf("SaveSweep: %v", err)
	}
	hdr, items, ok, err := wdb.GetSweep(ctx, "sw-snap")
	if err != nil || !ok || hdr.SweepID != "sw-snap" || len(items) != 1 {
		t.Fatalf("GetSweep: ok=%v hdr=%+v items=%+v err=%v", ok, hdr, items, err)
	}
	sweeps, err := wdb.ListSweeps(ctx, Budget{})
	if err != nil || len(sweeps) != 1 || len(sweeps[0].Items) != 1 {
		t.Fatalf("ListSweeps: %+v err=%v", sweeps, err)
	}
}

func TestW4B_QueryJournalModeRestoresBusyTimeout(t *testing.T) {
	ws := t.TempDir()
	dbPath := filepath.Join(ws, "test.db")
	db, err := Open(dbPath, OpenOptions{RootDir: ws, BusyTimeoutMS: 2500})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	// Pre-expired context triggers busy_timeout adjustment check? Use a short deadline to force adjustment path.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := queryJournalMode(ctx, db.Writer, "PRAGMA journal_mode = WAL;", 2500); err != nil {
		t.Fatalf("queryJournalMode: %v", err)
	}
	var gotTimeout int
	if err := db.Writer.QueryRowContext(context.Background(), "PRAGMA busy_timeout;").Scan(&gotTimeout); err != nil {
		t.Fatalf("read busy_timeout: %v", err)
	}
	if gotTimeout != 2500 {
		t.Fatalf("expected busy_timeout restored to 2500, got %d", gotTimeout)
	}
}
