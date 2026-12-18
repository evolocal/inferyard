package pages

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestReportsRowAccessibilityLabel(t *testing.T) {
	batchIdx := buildSevenRunBatchIndex(t)
	svc, root := newTestService(t, core.UserSettings{})
	writeReportIndexFixture(t, root, "ax-report-1", batchIdx)
	_, reports, apiErr := svc.Reports()
	if apiErr != nil || len(reports) != 1 {
		t.Fatalf("expected 1 seeded report, got len=%d err=%v", len(reports), apiErr)
	}

	s := readyState("reports")
	s.ctx, s.service, s.reports = t.Context(), svc, reports
	tt := renderThemed(s.view, 1200, 1000)

	wantOpen := l10n.TRf("reports.list.open_aria", "id", "ax-report-1")
	if _, ok := tt.AccessByRole(ui.RoleButton, wantOpen); !ok {
		t.Fatalf("expected AX RoleButton %q in reports table, got AX nodes=%v", wantOpen, axSummary(tt))
	}
	click(t, tt, wantOpen)
	tt.Frame()
	if s.openedReport == nil || s.openedReport.reference != "ax-report-1" {
		t.Fatalf("clicking %q did not open report, got %+v", wantOpen, s.openedReport)
	}
}

func TestCatalogEngineRowAccessibilityTree(t *testing.T) {
	svc, _, _, _ := newLibraryDownloadService(t)
	s := readyState("engines")
	s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"

	tt := renderThemed(s.view, 1280, 2200)

	if _, ok := tt.AccessByRole(ui.RoleText, "oMLX"); !ok {
		t.Fatalf("expected AX RoleText \"oMLX\" in downloadable engines list, got AX nodes=%v", axSummary(tt))
	}
	wantOpen := l10n.TRf("downloads.engines.versions_urls_label", "id", "omlx")
	rowInfo, ok := tt.AccessByRole(ui.RoleGroup, wantOpen)
	if !ok {
		t.Fatalf("expected AX RoleGroup %q for engine row, got AX nodes=%v", wantOpen, axSummary(tt))
	}
	wantInstall := l10n.TRf("downloads.engines.install_label", "id", "omlx")
	if _, ok := tt.AccessByRole(ui.RoleButton, wantInstall); !ok {
		t.Fatalf("expected AX RoleButton %q to remain exposed outside RoleButton container, got AX nodes=%v", wantInstall, axSummary(tt))
	}
	// Clicking near the trailing chevron on the right edge of the row must still open the engine drawer.
	chevronPt := ui.Point{X: rowInfo.Bounds.X + rowInfo.Bounds.W - 14, Y: rowInfo.Bounds.Y + rowInfo.Bounds.H/2}
	tt.ClickAt(chevronPt)
	tt.Frame()
	if !s.ensureDownloadsUI().engineDrawerOpen || s.ensureDownloadsUI().engineDrawerFamilyID != "omlx" {
		t.Fatalf("clicking trailing chevron at %+v (row bounds=%+v) did not open omlx engine drawer", chevronPt, rowInfo.Bounds)
	}
}

func TestModelCatalogCardAccessibilityTree(t *testing.T) {
	svc, _, _, _ := newLibraryDownloadService(t)
	s := readyState("models")
	s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	s.modelsTab = modelsTabDownloadable
	s.modelLibrary.catalogQuery = "Qwen3-0.6B"

	tt := renderThemed(s.view, 1280, 1600)

	if _, ok := tt.AccessByRole(ui.RoleText, "Qwen3-0.6B"); !ok {
		t.Fatalf("expected AX RoleText \"Qwen3-0.6B\" inside model catalog card, got AX nodes=%v", axSummary(tt))
	}
	wantCard := l10n.TRf("models.catalog.variants_aria", "model", "Qwen3-0.6B", "count", 2)
	if _, ok := tt.AccessByRole(ui.RoleGroup, wantCard); !ok {
		t.Fatalf("expected AX RoleGroup %q for model catalog card, got AX nodes=%v", wantCard, axSummary(tt))
	}
	hasDownloadCTA := false
	for _, node := range tt.AccessAll() {
		if node.Role == ui.RoleButton && strings.Contains(node.Name, "model-qwen3-0.6b") {
			hasDownloadCTA = true
			break
		}
	}
	if !hasDownloadCTA {
		t.Fatalf("expected nested download CTA RoleButton for Qwen3-0.6B in AX tree, got AX nodes=%v", axSummary(tt))
	}
	click(t, tt, wantCard)
	tt.Frame()
	if !s.modelCatalog.drawerOpen {
		t.Fatalf("clicking %q did not open model family drawer", wantCard)
	}
}

func axSummary(tt *ui.Tester) []string {
	nodes := tt.AccessAll()
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if n.Name != "" {
			out = append(out, fmt.Sprintf("%d:%s", n.Role, n.Name))
		}
	}
	return out
}
