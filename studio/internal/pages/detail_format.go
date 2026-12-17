package pages

import (
	"fmt"
	"inferyard/studio/internal/design"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	"inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

var runTaskIcons = map[stateKind]func() *ui.SVG{
	stateActive:  kubai.Activity,
	stateSuccess: kubai.CircleCheck,
	stateDanger:  kubai.CircleAlert,
	stateWarning: kubai.TriangleAlert,
}

func runTaskIcon(kind stateKind) func() *ui.SVG {
	if ic, ok := runTaskIcons[kind]; ok {
		return ic
	}
	return kubai.FileText
}

func detailRunPathRow(key, runPathRaw string) {
	tok := tokens()
	collapseReveal(key, runPathRaw != "", 0, func() {
		applyMaterial(ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(tok.Space.Rel.Tight), s.Padding(tok.Space.Inset.NestedY, tok.Space.Inset.NestedX)), materialSunken).Children(func() {
			design.Icon(kubai.Folder).Style(s.Width(14), s.Height(14), s.TextColor(tok.Color.FgSecondary), s.NoShrink(true))
			disp := trf("detail.run_dir", "path", runPathRaw)
			pathEl := ui.Text(disp).Style(s.FontSize(tok.Type.Caption), s.TextColor(tok.Color.FgSecondary), s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle().Selectable()
			studioTooltipIfTruncated(pathEl, disp, runPathRaw, tok.Type.Caption, false)
		})
	})
}

func detailWaitingProgressRow(key string, isRunning bool) {
	tok := tokens()
	ui.Row().Key(key).Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(tok.Space.Rel.Tight)).Children(func() {
		ui.Box().Style(s.Width(14), s.Height(14), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			if isRunning {
				dotLoader(dots.PatternPulse, 14, tok.Color.Active.Solid, "")
			} else {
				staticStatusDot(tok.Color.Active.Solid)
			}
		})
		prettyText(tr("detail.waiting_progress")).Style(s.FontSize(tok.Type.Caption), s.TextColor(tok.Color.FgSecondary))
	})
}

type caseOutcomes struct {
	pass     int
	fail     int
	execFail int
}

func detailOutcomeBadges(outcomes caseOutcomes, total *int64) {
	t := tokens()
	badgeFont := currentTheme().Rem(.86)
	sampleMax := 999
	if total != nil && int(*total) > sampleMax {
		sampleMax = int(*total)
	}
	passKey, failKey := "pass", "fail"
	passPrefix, failPrefix := reportQualityFor(&passKey), reportQualityFor(&failKey)
	padX := t.Space.Inset.NestedY*2 + 2
	passMinW := tabularSampleWidth(fmt.Sprintf("%s %d", passPrefix, sampleMax), badgeFont, 400) + padX
	failMinW := tabularSampleWidth(fmt.Sprintf("%s %d", failPrefix, sampleMax), badgeFont, 400) + padX
	smBadge(fmt.Sprintf("%s %d", passPrefix, outcomes.pass), pick(outcomes.pass > 0, stateSuccess, stateNeutral), badgeSoft).Style(s.MinWidth(passMinW))
	smBadge(fmt.Sprintf("%s %d", failPrefix, outcomes.fail), pick(outcomes.fail > 0, stateDanger, stateNeutral), badgeSoft).Style(s.MinWidth(failMinW))
	if outcomes.execFail > 0 {
		execFailPrefix := tr("detail.outcome.exec_failed")
		execFailMinW := tabularSampleWidth(fmt.Sprintf("%s %d", execFailPrefix, sampleMax), badgeFont, 400) + padX
		smBadge(fmt.Sprintf("%s %d", execFailPrefix, outcomes.execFail), stateDanger, badgeSoft).Style(s.MinWidth(execFailMinW))
	}
}

func caseStateKind(state string) stateKind {
	switch state {
	case "done", "complete", "completed":
		return stateSuccess
	case "running", "starting":
		return stateActive
	case "failed":
		return stateDanger
	case "cancelled":
		return stateWarning
	default:
		return stateNeutral
	}
}

func countCaseOutcomes(cases []core.CaseProgress) caseOutcomes {
	var out caseOutcomes
	for _, item := range cases {
		if item.State == "failed" {
			out.execFail++
			continue
		}
		switch emptyText(item.QualityState) {
		case "pass", "passed":
			out.pass++
		case "fail", "failed":
			out.fail++
		}
	}
	return out
}

func progressHeadline(p *core.RunProgress) string {
	label := l10n.TRf("dashboard.run.cases_progress", "done", p.Done, "total", progressTotal(p.Total))
	if phase := emptyText(p.Phase); phase != "" {
		return stateLabel(phase) + " · " + label
	}
	return label
}

func caseQuality(item core.CaseProgress) string {
	return caseQualityFor(item)
}

func caseQualityFor(item core.CaseProgress) string {
	if item.QualityState == nil || *item.QualityState == "" {
		return "—"
	}
	return reportQualityFor(item.QualityState)
}

func caseErrorCategoryFor(item core.CaseProgress) string {
	return optionalTextFor(item.ErrorCategory)
}

func optionalText(value *string) string {
	return optionalTextFor(value)
}

func optionalTextFor(value *string) string {
	if value == nil || *value == "" {
		return "—"
	}
	return *value
}
