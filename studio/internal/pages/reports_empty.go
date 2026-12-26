package pages

import (
	"cmp"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (v *viewState) reportsListTabView() {
	if v.reportsError == nil && v.loaded && !v.hydrating && len(v.reportSummaries()) == 0 {
		if snap, ok := v.globalActiveTaskSnapshot(false); ok {
			v.renderReportsLiveEmptyState(snap)
			return
		}
	}
	v.reportsTableView()
}

func (v *viewState) renderReportsLiveEmptyState(snap activeTaskSnapshot) {
	t := design.TokensOf()
	g, c := t.Space.Rel, t.Color
	_, _, dotPattern := globalTaskKindMeta(snap.kind)
	badgeTitle := tr(pick(snap.kind == "sweep", "reports.empty.running_sweep_title", "reports.empty.running_benchmark_title"))
	centeredCanvas(layoutMaxFocusedDualEmpty, func() {
		card := design.ApplyMaterial(rptCol("reports-live-empty-state", s.Gap(g.Group), s.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
		card.Children(func() {
			hWrapCenter(g.Tight, func() {
				centeredSlot(16, 16, func() { design.DotLoader(dotPattern, 14, c.AccentFg, "") })
				inlineBadge(badgeTitle, design.StateActive, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true})
				ui.Spacer()
				rptWhen(snap.etaLeft != "", func() { capTxt(snap.etaLeft, c.AccentFg, s.FontWeight(600), s.FontFeatures("tnum")) })
			}).Style(rptFill)
			heading(snap.title, 2).Style(rptM0)
			secondaryCaption(tr("reports.empty.running_desc")).Style(s.Pretty(true))
			cardInsetWell(ui.Column().Style(rptFill, s.Gap(g.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
				hWrapCenter(g.Tight, func() {
					bodyTxt(cmp.Or(snap.richProgress, snap.pillDetail), c.FgPrimary, s.FontWeight(600), s.FontFeatures("tnum"))
					ui.Spacer()
					rptWhen(snap.etaLeft != "", func() { secondaryCaption(snap.etaLeft).Style(s.FontFeatures("tnum")) })
				}).Style(rptFill)
				progressBar(float64(snap.fraction), snap.title).Style(s.Height(6))
			})
			hWrapCenter(g.Tight, func() {
				trailingIconButton(design.ButtonPrimary, tr("reports.empty.view_live_progress"), remixicon.ArrowRight).Key("reports-empty-view-progress").OnClick(v.withNotify(snap.onClick))
				rptWhen(len(v.sweeps) > 0, func() {
					outlineButton(tr("reports.action.view_batches")).OnClick(v.withNotify(func() { v.reportsTab = reportsTabSweeps }))
				})
			})
		})
	})
}

func (v *viewState) openNewSweepBenchmark() {
	if v.remoteView() && (!v.activeNode().Online || v.busy) {
		return
	}
	v.closeOpenedReport()
	v.openOptimizePage("", "", false)
}

func (v *viewState) sweepsReportsTabView() {
	t, loadTxt := design.TokensOf(), tr("reports.list.loading")
	g, retryLbl := t.Space.Rel, tr("reports.list.retry_load")
	if v.sweepsError != nil {
		errorRecoveryBanner(v.sweepsError, func() { rptClick(refreshIconButton(retryLbl, false), v.refreshAction) })
		if len(v.sweeps) == 0 {
			return
		}
	}
	lCard := func() {
		el := ui.Row().Key("reports-sweeps-loading").Style(rptWFill, s.MinHeight(220), rptCenter, s.Gap(g.Tight), s.Padding(t.Card.Padding))
		design.ApplyMaterial(el, design.MaterialCard).Children(func() { activitySpinner(loadTxt); secondaryCaption(loadTxt) })
	}
	rptLoadHost("reports-sweeps-host", "reports-sweeps-load", 220, g.Group, !v.loaded || v.hydrating, lCard, func() {
		if len(v.sweeps) == 0 {
			tip, onClick := v.benchmarkCreateAction(design.ContextLocale(), v.openNewSweepBenchmark, v.openNewSweepBenchmark)
			emptyGuideCard(emptyGuideOptions{
				Icon:        remixicon.SlidersHorizontal,
				Title:       tr("reports.sweeps.empty_title"),
				Description: tr("reports.sweeps.empty_description"),
				Surface:     emptyCard,
				Action: func() {
					btn := design.WithDisabledTooltip(tip, func() ui.Element { return primaryButton(tr("sweep.action.start")).Disabled(tip != "") })
					rptWhen(tip == "" && onClick != nil, func() { rptClick(btn, onClick) })
				},
			})
			return
		}
		multi := len(v.nodes.snapshots) > 1 || slices.ContainsFunc(v.sweeps, func(r core.SweepRecord) bool { return cmp.Or(rptTrim(r.NodeID), core.LocalNodeID) != core.LocalNodeID })
		staggerColumn("reports-sweeps-list", g.Group, func(it *design.StaggerList) {
			for _, r := range v.sweeps {
				it.Item("report-sweep-"+r.ID, func() { v.renderReportSweepCard(r, multi) })
			}
		})
	})
}
