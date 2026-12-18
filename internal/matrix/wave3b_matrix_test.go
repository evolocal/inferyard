package matrix

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func TestBuildVerifiedReportMatchesExportWithoutDiskRoundTrip(t *testing.T) {
	sealedRun := filepath.Join("..", "reporting", "testdata", "sealed_run")
	if _, err := os.Stat(sealedRun); err != nil {
		t.Skipf("sealed_run fixture missing: %v", err)
	}

	inMemDoc, err := BuildVerifiedReport(context.Background(), []string{sealedRun})
	if err != nil {
		t.Fatalf("BuildVerifiedReport: %v", err)
	}

	outDir := filepath.Join(t.TempDir(), "exported")
	reportPath, err := ExportVerifiedReport(context.Background(), []string{sealedRun}, outDir)
	if err != nil {
		t.Fatalf("ExportVerifiedReport: %v", err)
	}
	diskDoc, err := evidence.ReadJSONObject(reportPath)
	if err != nil {
		t.Fatalf("ReadJSONObject: %v", err)
	}

	gotBytes, err := canonicaljson.MarshalCompact(MetricsFromReport(inMemDoc))
	if err != nil {
		t.Fatalf("marshal in-memory metrics: %v", err)
	}
	wantBytes, err := canonicaljson.MarshalCompact(MetricsFromReport(diskDoc))
	if err != nil {
		t.Fatalf("marshal disk metrics: %v", err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("MetricsFromReport mismatch:\n got=%s\nwant=%s", gotBytes, wantBytes)
	}
}
