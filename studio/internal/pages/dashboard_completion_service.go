package pages

import (
	"cmp"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func completionServicePrimary(active []core.EngineState, runs []core.RunSummary) (core.EngineState, int) {
	if len(active) == 0 {
		return core.EngineState{}, 0
	}
	models := make([]string, 0, len(runs))
	for _, r := range runs {
		if m := strings.TrimSpace(emptyText(r.ModelName)); m != "" {
			models = append(models, m)
		}
	}
	idx := slices.IndexFunc(active, func(st core.EngineState) bool {
		name := cmp.Or(strings.TrimSpace(st.ModelName), displayName(st.Model))
		return slices.Contains(models, name)
	})
	if idx < 0 {
		idx = slices.IndexFunc(active, func(st core.EngineState) bool { return st.Origin == core.EngineOriginBenchmark })
	}
	if idx < 0 {
		idx = 0
	}
	return active[idx], len(active) - 1
}

func gapDescription(score core.RunScore) string {
	return pick(score.Unscorable > 0, l10n.TRf("dashboard.score.gap_unscorable", "count", score.Unscorable), pick(score.Missing > 0, l10n.TRf("dashboard.score.gap_missing", "count", score.Missing), l10n.TR("dashboard.score.gap_incomplete")))
}

func (s *viewState) completionServiceBar(runs []core.RunSummary) {
	active := s.activeManagedServices()
	if len(active) == 0 {
		return
	}
	svc, extra := completionServicePrimary(active, runs)
	t, c, rt := design.TokensOf(), design.TokensOf().Color, s.activeRuntimeSlice()
	modelName := s.serviceModelTitle(svc)
	mem := serviceMemoryDisplay(svc)
	canChat := !rt.IsRemote && rt.Online && svc.State == "running" && !s.busy && !s.chatTargetSwitchBlocked(s.chatServiceTargetID(svc))
	q := s.activeQueueActivity()
	stopOpt := destructiveOption{kind: pick(svc.ServiceID != "", destructiveStopService, destructiveStopEngine), id: cmp.Or(svc.ServiceID, "header")}
	stopDisabled := !s.serviceStopEnabled(svc, q.active())
	bar := design.ApplyMaterial(ui.Column().Key("completion-service-bar").Style(fillMin0, style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), design.MaterialSunken)
	bar.Style(style.Radius(t.Radius.Control), border1(c.BorderSubtle)).Children(func() {
		hWrap(t.Space.Rel.Tight, func() {
			design.Icon(remixicon.Server).Style(style.Width(15), style.Height(15), noShrink, style.TextColor(c.FgSecondary)).Role(ui.RoleNone)
			colorDot(6, c.Success.Solid)
			truncTextMiddle(modelName, t.Type.Body, 600, c.FgPrimary, false).Style(style.Grow(1), style.MinWidth(120))
			captionNum(mem)
			rptWhen(extra > 0, func() { captionNum(trf("dashboard.completion.service.extra", "count", extra)) })
		})
		hWrap(t.Space.Rel.Tight, func() {
			secondaryCaption(tr("dashboard.completion.service.keep_running"))
			ui.Spacer()
			inlineButton(design.ButtonSecondary, tr("dashboard.completion.service.chat")).Disabled(!canChat).OnClick(s.withNotify(func() { callIf(canChat, func() { s.openChatForService(svc) }) }))
			inlineButton(design.ButtonSecondary, tr("dashboard.completion.service.view_services")).OnClick(s.withNotify(func() { s.navigateTo("services", "") }))
			dangerButtonSized(design.SizeSM, tr("dashboard.completion.service.stop")).Disabled(stopDisabled).OnClick(s.withNotify(func() { s.pendingDestructive = s.destructiveRequestFor(stopOpt) }))
		})
	})
}
