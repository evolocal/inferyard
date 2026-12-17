package pages

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestCountCaseOutcomes(t *testing.T) {
	cases := []core.CaseProgress{
		{CaseId: "instruction-06", State: "completed", QualityState: ptr("pass")},
		{CaseId: "instruction-07", State: "completed", QualityState: ptr("passed")},
		{CaseId: "instruction-08", State: "completed", QualityState: ptr("fail")},
		{CaseId: "instruction-09", State: "completed", QualityState: ptr("failed")},
		{CaseId: "timeout-01", State: "failed"},
		{CaseId: "timeout-02", State: "failed", QualityState: ptr("fail")},
		{CaseId: "svg-pelican-01", State: "completed", QualityState: ptr("not_applicable")},
		{CaseId: "speed-64k", State: "completed", QualityState: ptr("not_scored")},
		{CaseId: "qa-unscorable", State: "completed", QualityState: ptr("unscorable")},
		{CaseId: "qa-running", State: "running"},
		{CaseId: "qa-cancelled", State: "cancelled"},
	}

	got := countCaseOutcomes(cases)
	want := caseOutcomes{pass: 2, fail: 2, execFail: 2}
	if got != want {
		t.Fatalf("countCaseOutcomes() = %+v, want %+v", got, want)
	}
}

func TestDetailOutcomeBadgesPlanA(t *testing.T) {
	total := ptr(int64(120))
	outcomes := caseOutcomes{pass: 60, fail: 10, execFail: 0}
	tt := testUI(func() {
		ui.Row().Style(style.Gap(6)).Children(func() {
			detailOutcomeBadges(outcomes, total)
		})
	}, 640, 80)
	tt.Frame()

	passLabel := l10n.TR("reports.quality.pass")
	failLabel := l10n.TR("reports.quality.fail")
	execFailLabel := l10n.TR("detail.outcome.exec_failed")

	requireFind(t, tt, fmt.Sprintf("%s 60", passLabel))
	requireFind(t, tt, fmt.Sprintf("%s 10", failLabel))
	requireNoTexts(t, tt, fmt.Sprintf("%s 0", execFailLabel))

	outcomes.execFail = 2
	bumpTestTester(tt)
	tt.Frame()
	requireFind(t, tt, fmt.Sprintf("%s 60", passLabel))
	requireFind(t, tt, fmt.Sprintf("%s 10", failLabel))
	requireFind(t, tt, fmt.Sprintf("%s 2", execFailLabel))
}

func TestDetailPagesRenderOutcomeBadges(t *testing.T) {
	s := readyState("benchmarks")
	total := ptr(int64(4))
	detail := &core.RunTaskDetail{
		Task: core.RunTask{TaskId: "task-loca4", State: "running"},
		Progress: &core.RunProgress{
			Done:  3,
			Total: total,
			Cases: []core.CaseProgress{
				{CaseId: "instruction-06", State: "completed", QualityState: ptr("pass")},
				{CaseId: "instruction-08", State: "completed", QualityState: ptr("fail")},
				{CaseId: "svg-pelican-01", State: "completed", QualityState: ptr("not_applicable")},
			},
		},
	}

	passBadge := fmt.Sprintf("%s 1", l10n.TR("reports.quality.pass"))
	failBadge := fmt.Sprintf("%s 1", l10n.TR("reports.quality.fail"))
	execFail0 := fmt.Sprintf("%s 0", l10n.TR("detail.outcome.exec_failed"))
	execFail1 := fmt.Sprintf("%s 1", l10n.TR("detail.outcome.exec_failed"))

	assertBothPages := func(want []string, unwanted []string) {
		t.Helper()
		for _, render := range []func(){
			func() { s.inlineDetailCasesCard(detail) },
			func() { s.detailProgress(detail) },
		} {
			tt := testUI(render, 960, 560)
			tt.Frame()
			for _, w := range want {
				requireFind(t, tt, w)
			}
			requireNoTexts(t, tt, unwanted...)
		}
	}

	assertBothPages([]string{passBadge, failBadge}, []string{execFail0, execFail1})

	detail.Progress.Cases = append(detail.Progress.Cases, core.CaseProgress{
		CaseId: "qa-timeout", State: "failed",
	})
	detail.Progress.Done = 4
	assertBothPages([]string{passBadge, failBadge, execFail1}, []string{execFail0})
}

func TestDetailOutcomeBadgesWidthStable(t *testing.T) {
	var total *int64
	outcomes := caseOutcomes{pass: 3, fail: 1}
	tt := testUI(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			detailOutcomeBadges(outcomes, total)
			ui.Box().Style(style.Width(20), style.Height(20)).Label("outcome-tail")
		})
	}, 640, 100)
	tt.Frame()
	x0 := requireFind(t, tt, "outcome-tail").X
	total = ptr(int64(20))
	outcomes = caseOutcomes{pass: 120, fail: 14}
	tt.Frame()
	x1 := requireFind(t, tt, "outcome-tail").X
	if dx := x1 - x0; dx < -0.5 || dx > 0.5 {
		t.Fatalf("detailOutcomeBadges shifted when counts/total grew: %.1f -> %.1f", x0, x1)
	}

	outcomes = caseOutcomes{pass: 3, fail: 1, execFail: 1}
	tt.Frame()
	x2 := requireFind(t, tt, "outcome-tail").X
	outcomes = caseOutcomes{pass: 106, fail: 14, execFail: 12}
	tt.Frame()
	x3 := requireFind(t, tt, "outcome-tail").X
	if dx := x3 - x2; dx < -0.5 || dx > 0.5 {
		t.Fatalf("detailOutcomeBadges (3 badges) shifted when counts grew: %.1f -> %.1f", x2, x3)
	}
}
