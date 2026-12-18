package reporting_test

import (
	"context"
	"path/filepath"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/community"
	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
)

const pelicanFixtureSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`

func TestCLIPelicanSubmissionMatchesReportSVGsWithoutReportInEvidence(t *testing.T) {
	base := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(base, "empty-cache"))

	raw, err := bundles.BundleBytes("zh-svg-pelican")
	if err != nil {
		t.Fatal(err)
	}
	bnd, err := bundles.ValidateBundleBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	bnd["schema_version"] = evidence.SchemaVersion
	delete(bnd, "review_records")
	hash, err := bundles.ContentHash(bnd)
	if err != nil {
		t.Fatal(err)
	}
	bnd["review_records"] = []any{
		map[string]any{"reviewer": "fixture", "reviewed_at": "2026-12-11", "content_sha256": hash, "conclusion": "approved"},
	}
	bndPath := filepath.Join(base, "zh-svg-pelican.json")
	reporting.WriteCanonicalFileForTest(t, bndPath, bnd)

	caseID, _ := bnd["cases"].([]any)[0].(map[string]any)["case_id"].(string)
	answers := map[string]string{caseID: "Here you go:\n```svg\n" + pelicanFixtureSVG + "\n```"}
	run := reporting.BuildStudioV2RunForTest(t, filepath.Join(base, "runs"), "pelican-parity", true, "pelican-model", bndPath, bnd, answers)

	doc, err := reporting.BuildStudioReport([]string{run})
	if err != nil {
		t.Fatalf("BuildStudioReport: %v", err)
	}
	typed, err := reporting.StudioReportFromMap(doc)
	if err != nil {
		t.Fatalf("StudioReportFromMap: %v", err)
	}
	reportSVGs := typed.Runs[0].SVGOutputs
	if len(reportSVGs) != 1 || reportSVGs[0].Status != "ok" || reportSVGs[0].SVG == nil {
		t.Fatalf("report svg_outputs = %+v", reportSVGs)
	}

	res, err := community.SubmitRunDir(context.Background(), run, community.ProjectOptions{}, true, nil)
	if err != nil {
		t.Fatalf("SubmitRunDir: %v", err)
	}
	got := res.Submission.SVGOutputs
	if res.Submission.Suite != "zh-svg-pelican" || len(got) != 1 {
		t.Fatalf("suite=%s svg_outputs=%+v", res.Submission.Suite, got)
	}
	if got[0].CaseID != reportSVGs[0].CaseID || got[0].SVG != *reportSVGs[0].SVG || got[0].SVG != pelicanFixtureSVG {
		t.Fatalf("CLI svg %+v != report svg %+v", got[0], reportSVGs[0])
	}
}
