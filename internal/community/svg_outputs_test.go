package community

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/analysis"
)

func TestPelicanSubmissionFailsWhenEvidenceCannotYieldSVGs(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))
	run := filepath.Join(tmp, "run-pelican")
	writeTestSealedRun(t, run, testSealedRunOpts{bundleLabel: "zh-svg-pelican · 1.0.0", complete: true})
	_, err := SubmitRunDir(context.Background(), run, ProjectOptions{}, true, nil)
	if err == nil || !strings.Contains(err.Error(), "svg_outputs_unavailable") {
		t.Fatalf("err = %v, want svg_outputs_unavailable", err)
	}
}

func TestSelectSubmissionSVGsFiltersAndCaps(t *testing.T) {
	svg := `<svg xmlns="http://www.w3.org/2000/svg"/>`
	oversized := "<svg>" + strings.Repeat("x", maxSubmissionSVGBytes) + "</svg>"
	in := []analysis.SVGRequestOutput{
		{CaseID: "../escape", Status: "ok", SVG: &svg},
		{CaseID: "missing", Status: "not_found"},
		{CaseID: "big", Status: "ok", SVG: &oversized},
	}
	for i := range maxSubmissionSVGs + 2 {
		in = append(in, analysis.SVGRequestOutput{CaseID: fmt.Sprintf("case-%d", i%(maxSubmissionSVGs+1)), Status: "ok", SVG: &svg})
	}
	got := selectSubmissionSVGs(in)
	if len(got) != maxSubmissionSVGs || got[0].CaseID != "case-0" || got[maxSubmissionSVGs-1].CaseID != fmt.Sprintf("case-%d", maxSubmissionSVGs-1) {
		t.Fatalf("selected = %+v", got)
	}
}
