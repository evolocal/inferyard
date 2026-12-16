package pages

import (
	"fmt"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func detailRunPathRow(c *ui.Context, key, runPathRaw string) {
	tok := tokens(c)
	collapseReveal(c, key, runPathRaw != "", 0, func() {
		applyMaterial(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(tok.Space.Rel.Tight).
			Padding(tok.Space.Inset.NestedY, tok.Space.Inset.NestedX), materialSunken).Children(func() {
			components.Icon(c, kubai.Folder).Size(14, 14).TextColor(tok.Color.FgSecondary).Shrink(0)
			disp := trf(c, "detail.run_dir", "path", runPathRaw)
			pathEl := ui.Text(c, disp).FontSize(tok.Type.Caption).TextColor(tok.Color.FgSecondary).Grow(1).MinWidth(0).SingleLine().TruncateMiddle().Selectable()
			studioTooltipIfTruncated(c, pathEl, disp, runPathRaw, tok.Type.Caption, false)
		})
	})
}

func detailWaitingProgressRow(c *ui.Context, key string, isRunning bool) {
	tok := tokens(c)
	ui.Row(c.Key(key)).FillWidth().Wrap().AlignItems(ui.Center).Gap(tok.Space.Rel.Tight).Children(func() {
		ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if isRunning {
				dotLoader(c, dots.PatternPulse, 14, tok.Color.Active.Solid, "")
			} else {
				staticStatusDot(c, tok.Color.Active.Solid)
			}
		})
		prettyText(c, tr(c, "detail.waiting_progress")).FontSize(tok.Type.Caption).TextColor(tok.Color.FgSecondary)
	})
}

type caseOutcomes struct {
	pass     int
	fail     int
	execFail int
}

func detailOutcomeBadges(c *ui.Context, outcomes caseOutcomes, total *int64) {
	t := tokens(c)
	badgeFont := c.Theme().Rem(.86)
	sampleMax := 999
	if total != nil && int(*total) > sampleMax {
		sampleMax = int(*total)
	}
	passKey, failKey := "pass", "fail"
	passPrefix, failPrefix := reportQualityFor(c, &passKey), reportQualityFor(c, &failKey)
	padX := t.Space.Inset.NestedY*2 + 2
	passMinW := tabularSampleWidth(c, fmt.Sprintf("%s %d", passPrefix, sampleMax), badgeFont, 400) + padX
	failMinW := tabularSampleWidth(c, fmt.Sprintf("%s %d", failPrefix, sampleMax), badgeFont, 400) + padX
	smBadge(c, fmt.Sprintf("%s %d", passPrefix, outcomes.pass), pick(outcomes.pass > 0, stateSuccess, stateNeutral), badgeSoft).MinWidth(passMinW)
	smBadge(c, fmt.Sprintf("%s %d", failPrefix, outcomes.fail), pick(outcomes.fail > 0, stateDanger, stateNeutral), badgeSoft).MinWidth(failMinW)
	if outcomes.execFail > 0 {
		execFailPrefix := tr(c, "detail.outcome.exec_failed")
		execFailMinW := tabularSampleWidth(c, fmt.Sprintf("%s %d", execFailPrefix, sampleMax), badgeFont, 400) + padX
		smBadge(c, fmt.Sprintf("%s %d", execFailPrefix, outcomes.execFail), stateDanger, badgeSoft).MinWidth(execFailMinW)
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

func caseQuality(item core.CaseProgress) string { return caseQualityFor(nil, item) }

func caseQualityFor(c *ui.Context, item core.CaseProgress) string {
	if item.QualityState == nil || *item.QualityState == "" {
		return "—"
	}
	return reportQualityFor(c, item.QualityState)
}

func caseErrorCategoryFor(_ *ui.Context, item core.CaseProgress) string {
	return optionalTextFor(nil, item.ErrorCategory)
}

func optionalText(value *string) string { return optionalTextFor(nil, value) }

func optionalTextFor(_ *ui.Context, value *string) string {
	if value == nil || *value == "" {
		return "—"
	}
	return *value
}
