package core

import (
	"path/filepath"
	"testing"
	"time"
)

func TestOSOpsCategoriesPreservedInReportsListAndCompare(t *testing.T) {
	svc, workspace := newNodeTestService(t, newMockRemoteHub())

	makeOSOpsRun := func(runID string, win, lin, mac int64) map[string]any {
		run := makeReportRunFixture(runID, "Qwen4-Fable5.gguf", "/opt/llama-server", "llama.cpp", ptr(66.98))
		run["facets"] = map[string]any{"bundle_label": "zh-os-ops · 1.0.0"}
		dash := run["dashboard"].(map[string]any)
		dash["quality"] = map[string]any{
			"numerator": win + lin + mac, "denominator": int64(30), "excluded": int64(0), "complete": true, "reason": nil,
		}
		dash["categories"] = []map[string]any{
			{"id": "os_windows", "label": "Windows 操作", "rate": map[string]any{"numerator": win, "denominator": int64(10), "excluded": int64(0)}},
			{"id": "os_linux", "label": "Linux 操作", "rate": map[string]any{"numerator": lin, "denominator": int64(10), "excluded": int64(0)}},
			{"id": "os_macos", "label": "macOS 操作", "rate": map[string]any{"numerator": mac, "denominator": int64(10), "excluded": int64(0)}},
		}
		return run
	}

	reportsDir := filepath.Join(workspace, "reports")
	writeStudioReportFixture(t, reportsDir, "os-ops-left", time.Now().Add(-time.Minute), []map[string]any{
		makeOSOpsRun("run-left", 6, 8, 9),
	})
	writeStudioReportFixture(t, reportsDir, "os-ops-right", time.Now(), []map[string]any{
		makeOSOpsRun("run-right", 8, 8, 7),
	})

	_, summaries, apiErr := svc.Reports()
	if apiErr != nil || len(summaries) != 2 {
		t.Fatalf("Reports() failed: len=%d err=%v", len(summaries), apiErr)
	}
	if len(summaries[0].RunSummaries) != 1 || len(summaries[0].RunSummaries[0].Categories) != 3 {
		t.Fatalf("expected 3 categories on ReportListRun, got %+v", summaries[0].RunSummaries)
	}
	// Verify deep cloning: mutating returned category must not mutate cached copy.
	*summaries[0].RunSummaries[0].Categories[0].Rate.Numerator = 999
	_, summariesAgain, apiErr := svc.Reports()
	if apiErr != nil || *summariesAgain[0].RunSummaries[0].Categories[0].Rate.Numerator == 999 {
		t.Fatalf("cached ReportListRun categories were mutated across calls")
	}

	cmp, apiErr := svc.CompareReports("os-ops-left", "os-ops-right")
	if apiErr != nil || len(cmp.Runs) != 1 {
		t.Fatalf("CompareReports failed: cmp=%+v err=%v", cmp, apiErr)
	}
	pair := cmp.Runs[0]
	if pair.Left == nil || pair.Right == nil || len(pair.Left.Categories) != 3 || len(pair.Right.Categories) != 3 {
		t.Fatalf("expected 3 categories on both compare sides, got left=%+v right=%+v", pair.Left, pair.Right)
	}
	if *pair.Left.Categories[0].Rate.Numerator != 6 || *pair.Right.Categories[0].Rate.Numerator != 8 {
		t.Fatalf("unexpected compare OS counts: left=%d right=%d", *pair.Left.Categories[0].Rate.Numerator, *pair.Right.Categories[0].Rate.Numerator)
	}
}
