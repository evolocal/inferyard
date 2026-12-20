package matrix

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/store"
	"inferyard/internal/tuning"
)

func TestW4B_MergeCaseQualitiesFromReportMatchesByIdentity(t *testing.T) {
	tmp := t.TempDir()
	pathA := filepath.Join(tmp, "runs", "trial-a")
	pathB := filepath.Join(tmp, "runs", "trial-b")
	pathExtra := filepath.Join(tmp, "runs", "trial-extra")
	reportPath := filepath.Join(tmp, "studio.json")

	// Intentionally put trial-b first, an extra run in the middle, and trial-a last.
	doc := map[string]any{
		"runs": []any{
			map[string]any{
				"source":   map[string]any{"run_id": "run-b", "path": pathB},
				"requests": []any{map[string]any{"case_id": "c1", "quality": "fail"}},
			},
			map[string]any{
				"source":   map[string]any{"run_id": "run-extra", "path": pathExtra},
				"requests": []any{map[string]any{"case_id": "c1", "quality": "unscorable"}},
			},
			map[string]any{
				"source":   map[string]any{"run_id": "run-a", "path": pathA},
				"requests": []any{map[string]any{"case_id": "c1", "quality": "pass"}},
			},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	records := []map[string]any{
		{"trial_id": "t-a", "status": "done", "run_path": pathA},
		{"trial_id": "t-b", "status": "done", "run_id": "run-b", "run_path": filepath.Join(tmp, "other")},
	}
	got := mergeCaseQualitiesFromReport(records, nil, reportPath)
	if got["t-a"]["c1"] != "pass" || got["t-b"]["c1"] != "fail" {
		t.Fatalf("unexpected identity-matched qualities: %+v", got)
	}
}

func TestW4B_MatrixStateDBPlanSHACheckAndRunID(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	wdb, err := store.OpenWorkspaceDBAt(filepath.Join(tmp, "matrix.db"), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDBAt: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	if err := wdb.UpsertMatrixRun(ctx, store.MatrixRunRow{
		MatrixID:    "mx-1",
		OutputDir:   tmp,
		Status:      "running",
		PlanSHA256:  "",
		PayloadJSON: `{}`,
	}); err != nil {
		t.Fatalf("UpsertMatrixRun: %v", err)
	}
	ms := &matrixStateStore{
		db:       wdb,
		matrixID: "mx-1",
		outDir:   filepath.Clean(tmp),
		planSHA:  strings.Repeat("a", 64),
	}
	if _, _, err := ms.loadState(ctx); err == nil {
		t.Fatal("expected matrix_plan_mismatch when stored plan_sha256 is empty and current is non-empty")
	} else if reason, ok := IsBlocked(err); !ok || reason != "matrix_plan_mismatch" {
		t.Fatalf("expected matrix_plan_mismatch, got %v", err)
	}

	row, err := ms.encodeTrialRow("t1", map[string]any{
		"status":   "done",
		"run_path": "/some/fs/path",
	}, nil)
	if err != nil {
		t.Fatalf("encodeTrialRow: %v", err)
	}
	if row.RunID != "" {
		t.Fatalf("expected RunID empty when rec has no run_id (must not store run_path), got %q", row.RunID)
	}
}

func TestW4B_TuningLedgerMigrationFailsClosedOnClosedDB(t *testing.T) {
	tmp := t.TempDir()
	ledgerPath := filepath.Join(tmp, tuningLedgerFilename)
	if err := tuning.AppendLedger(ledgerPath, []tuning.LedgerEntry{{
		Definition: tuning.LedgerDefinition, Source: "matrix", RunID: "r1",
		Engine: "llama", Model: "m", Variant: "baseline",
	}}); err != nil {
		t.Fatalf("AppendLedger: %v", err)
	}
	wdb, err := store.OpenWorkspaceDBAt(filepath.Join(tmp, "matrix.db"), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDBAt: %v", err)
	}
	_ = wdb.Close()
	ms := &matrixStateStore{db: wdb, matrixID: "r1", outDir: tmp}
	if _, _, ok := loadExistingMatrixLedgerCounts(context.Background(), ledgerPath, ms, MatrixDeps{}); ok {
		t.Fatal("expected loadExistingMatrixLedgerCounts to fail when AppendTuningLedgerRows fails during migration")
	}
}
