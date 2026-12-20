package reporting

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/evidence"
)

func TestComparisonReportContracts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	fx := buildCompareReportsFixtures(t)
	ctx := context.Background()

	t.Run("write_and_verify", func(t *testing.T) {
		tmp := t.TempDir()
		goOut := filepath.Join(tmp, "go-cmp")
		goDetails, err := WriteComparison(ctx, fx.LeftRun, fx.RightRun, goOut, BuildComparisonOptions{Mode: "model"})
		if err != nil {
			t.Fatalf("WriteComparison: %v", err)
		}
		assertCanonicalValid(t, "WriteComparison details", goDetails)
		if asString(goDetails["requested_mode"]) != "model" {
			t.Fatalf("requested_mode=%v, want model", goDetails["requested_mode"])
		}
		if asString(goDetails["difference_direction"]) != "right_minus_left" {
			t.Fatalf("difference_direction=%v, want right_minus_left", goDetails["difference_direction"])
		}
		if fv, _ := strictInt(goDetails["format_version"]); fv != ComparisonFormatVersion {
			t.Fatalf("format_version=%v, want %d", goDetails["format_version"], ComparisonFormatVersion)
		}
		diskDoc, err := evidence.ReadJSONObject(filepath.Join(goOut, "comparison.json"))
		if err != nil {
			t.Fatalf("read comparison.json: %v", err)
		}
		if len(asMapSlice(diskDoc["source_runs"])) != 2 {
			t.Fatalf("expected 2 source_runs in comparison.json, got %v", diskDoc["source_runs"])
		}

		goVer, err := VerifyComparison(ctx, goOut, nil)
		if err != nil {
			t.Fatalf("VerifyComparison(goOut): %v", err)
		}
		assertCanonicalValid(t, "VerifyComparison result", goVer)
		verified, err := ReadVerifiedComparison(ctx, goOut, nil)
		if err != nil {
			t.Fatalf("ReadVerifiedComparison(goOut): %v", err)
		}
		assertCanonicalValid(t, "ReadVerifiedComparison", verified)
	})

	t.Run("source_root_remap_and_unsealed_mode_auto", func(t *testing.T) {
		tmp := t.TempDir()
		goOut := filepath.Join(tmp, "go-unsealed")
		goDetails, err := WriteComparison(ctx, fx.LeftRun, fx.UnsealedRight, goOut, BuildComparisonOptions{})
		if err != nil {
			t.Fatalf("WriteComparison(unsealed): %v", err)
		}
		assertCanonicalValid(t, "WriteComparison unsealed details", goDetails)
		if goDetails["requested_mode"] != nil {
			t.Fatalf("expected requested_mode=nil, got %#v", goDetails["requested_mode"])
		}

		// Relocate copied runs and verify with --source-root.
		movedRuns := filepath.Join(tmp, "moved-runs")
		if err := os.MkdirAll(movedRuns, 0o755); err != nil {
			t.Fatal(err)
		}
		movedLeft := copyDirForMutation(t, fx.LeftRun)
		movedRight := copyDirForMutation(t, fx.UnsealedRight)
		if err := os.Rename(movedLeft, filepath.Join(movedRuns, filepath.Base(fx.LeftRun))); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(movedRight, filepath.Join(movedRuns, filepath.Base(fx.UnsealedRight))); err != nil {
			t.Fatal(err)
		}
		remaps := [][2]string{{filepath.Dir(fx.LeftRun), movedRuns}}
		goVer, err := VerifyComparison(ctx, goOut, remaps)
		if err != nil {
			t.Fatalf("VerifyComparison(source_roots): %v", err)
		}
		assertCanonicalValid(t, "VerifyComparison source_roots", goVer)
	})

	t.Run("negative_checks_and_tamper_rejection", func(t *testing.T) {
		tmp := t.TempDir()
		validOut := filepath.Join(tmp, "valid")
		if _, err := WriteComparison(ctx, fx.LeftRun, fx.RightRun, validOut, BuildComparisonOptions{Mode: "model"}); err != nil {
			t.Fatalf("WriteComparison: %v", err)
		}

		// Tamper field -> comparison_recomputation_mismatch.
		tampered := copyDirForMutation(t, validOut)
		raw, err := evidence.ReadJSONObject(filepath.Join(tampered, "comparison.json"))
		if err != nil {
			t.Fatal(err)
		}
		raw["difference_direction"] = "left_minus_right"
		writeCanonicalFile(t, filepath.Join(tampered, "comparison.json"), raw)
		if _, err := VerifyComparison(ctx, tampered, nil); !evidence.IsEvidenceCode(err, "comparison_recomputation_mismatch") {
			t.Fatalf("expected comparison_recomputation_mismatch, got %v", err)
		}

		// Extra file -> comparison_format_invalid.
		extraDir := copyDirForMutation(t, validOut)
		if err := os.WriteFile(filepath.Join(extraDir, "extra.txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyComparison(ctx, extraDir, nil); !evidence.IsEvidenceCode(err, "comparison_format_invalid") {
			t.Fatalf("expected comparison_format_invalid, got %v", err)
		}

		// Legacy format version (v5) -> UnsupportedFormatError.
		badFmtDir := copyDirForMutation(t, validOut)
		raw2, _ := evidence.ReadJSONObject(filepath.Join(badFmtDir, "comparison.json"))
		raw2["format_version"] = int64(5)
		writeCanonicalFile(t, filepath.Join(badFmtDir, "comparison.json"), raw2)
		var ufe *evidence.UnsupportedFormatError
		if _, err := VerifyComparison(ctx, badFmtDir, nil); !errors.As(err, &ufe) || ufe.Artifact != "comparison" {
			t.Fatalf("expected UnsupportedFormatError(comparison) for legacy v5, got %v", err)
		}
	})
}
