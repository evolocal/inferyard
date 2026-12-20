package pages

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type engineInfoRow struct {
	label, value string
	tabular      bool
}

func engineStateKind(state string) design.StateKind {
	switch state {
	case "running":
		return design.StateSuccess
	case "starting", "stopping":
		return design.StateActive
	case "failed":
		return design.StateDanger
	case "orphaned":
		return design.StateWarning
	default:
		return design.StateNeutral
	}
}

func validLoopbackURL(raw string) (string, bool) {
	if raw == "" || !isLoopbackURL(raw) {
		return "", false
	}
	return raw, true
}

func webUIInfoForURL(state core.EngineState, u string, ok bool) (url string, canOpen bool, disabledReason string) {
	if !ok {
		return "", false, ""
	}
	if state.WebUIDisabled {
		return u, false, l10n.TR("engine.webui.disabled")
	}
	if state.Family == "mlx-lm" {
		return u, false, l10n.TR("engine.webui.api_only")
	}
	if state.Family == "omlx" {
		u = strings.TrimRight(u, "/") + "/admin"
	}
	return u, state.State == "running", ""
}

func engineWebUIInfo(state core.EngineState) (string, bool, string) {
	u, ok := validLoopbackURL(state.Endpoint)
	return webUIInfoForURL(state, u, ok)
}

var engineFamilyTitles = map[string]string{
	"llama-cpp": "llama.cpp", "polystrata": "PolyStrata", "strata": "Strata",
	"mlx-lm": "mlx-lm", "omlx": "oMLX", "vllm": "vLLM", "ninfer": "NInfer",
}

func engineFamilyTitle(family, adapter string) string {
	if title, ok := engineFamilyTitles[family]; ok {
		return title
	}
	if adapter == "prism_llama_server_v1" || adapter == "llama_cpp_b11146_v1" {
		return "llama.cpp"
	}
	return adapter
}

func formatContextTokens(n int64) string {
	if n <= 0 {
		return ""
	}
	if n >= 1024 && n%1024 == 0 {
		return fmt.Sprintf("%dK", n/1024)
	}
	return groupedInt(n)
}

func (s *viewState) selectedEngineFamily() string {
	if e := s.selectedEngineAsset(); e != nil {
		return e.Family
	}
	return ""
}

func (s *viewState) engineCardSummary() []engineInfoRow {
	state := s.engineState
	family, adapter, execName := state.Family, state.Adapter, displayName(state.Executable)
	modelRaw, contextSize, candidateRaw := state.Model, state.ContextSize, state.Candidate

	if !engineLocked(state.State) && state.State != "orphaned" {
		pendingCandidate := s.managedEngineCandidate()
		candidateRaw = cmp.Or(candidateRaw, pendingCandidate)
		useStartup := s.startup.Family != "" || s.startup.Adapter != "" || s.startup.Path != "" || s.startup.ModelPath != "" || s.startup.ContextSize > 0
		if useStartup && (s.candidate == "" || pendingCandidate == "" || s.candidate == pendingCandidate) {
			family, adapter = cmp.Or(family, s.startup.Family), cmp.Or(adapter, s.startup.Adapter)
			if execName == "" && s.startup.Path != "" {
				execName = displayName(s.startup.Path)
			}
			modelRaw = cmp.Or(modelRaw, s.startup.ModelPath)
			if contextSize <= 0 {
				contextSize = s.startup.ContextSize
			}
		}
		if family == "" && s.engine != "" {
			family = s.selectedEngineFamily()
		}
		modelRaw = cmp.Or(modelRaw, s.model)
	}

	var rows []engineInfoRow
	familyTitle := engineFamilyTitle(family, adapter)
	var engineParts []string
	if familyTitle != "" {
		engineParts = append(engineParts, familyTitle)
	}
	if execName != "" && execName != familyTitle {
		engineParts = append(engineParts, execName)
	}
	if len(engineParts) == 0 && !engineLocked(state.State) && state.State != "orphaned" && s.engine != "" {
		engineParts = append(engineParts, s.engine)
	}
	if len(engineParts) > 0 {
		rows = append(rows, engineInfoRow{label: l10n.TR("common.engine"), value: strings.Join(engineParts, " · ")})
	}
	if modelName := displayName(modelRaw); modelName != "" {
		rows = append(rows, engineInfoRow{label: l10n.TR("common.model"), value: modelName})
	}
	ctxStr := formatContextTokens(contextSize)
	switch {
	case ctxStr != "" && state.Pid > 0:
		rows = append(rows, engineInfoRow{label: l10n.TR("common.params"), value: l10n.TRf("engine.info.context_pid", "context", ctxStr, "pid", fmt.Sprintf("%d", state.Pid)), tabular: true})
	case ctxStr != "":
		rows = append(rows, engineInfoRow{label: l10n.TR("common.context"), value: ctxStr, tabular: true})
	case state.Pid > 0:
		rows = append(rows, engineInfoRow{label: l10n.TR("engine.info.process"), value: fmt.Sprintf("PID %d", state.Pid), tabular: true})
	}
	if state.Origin == core.EngineOriginStandalone {
		rows = append(rows, engineInfoRow{label: l10n.TR("common.source"), value: engineOriginLabel(state.Origin)})
	} else if candidateRaw != "" {
		rows = append(rows, engineInfoRow{label: l10n.TR("engine.info.config"), value: displayName(candidateRaw)})
	}
	return rows
}

func (s *viewState) engineStatusStandaloneAction(state core.EngineState, statusText string, kind design.StateKind, close func()) (*engineHeaderActionOptions, func()) {
	isRetry := state.State == "failed"
	headerPreparing := false
	if target, ok := s.headerStandaloneModel(); ok {
		headerPreparing = s.standalone.isPreparing(target.Name)
	}
	blockReason := s.standaloneStartBlockReason()
	action := &engineHeaderActionOptions{
		statusText:  statusText,
		actionLabel: tr(pick(isRetry, "common.retry", "engine.action.start")),
		kind:        kind,
		action:      "start",
		busy:        headerPreparing,
		disabled:    blockReason != "" || s.serveProbing || s.busy || headerPreparing,
		tooltip:     cmp.Or(blockReason, tr("engine.tooltip.click_start")),
	}
	return action, func() {
		s.openStandaloneFromHeader(isRetry)
		close()
		s.notify()
	}
}

func (s *viewState) engineStatusHeaderOptions(state core.EngineState, runActive bool, close func()) engineHeaderOptions {
	label := cmp.Or(state.State, "stopped")
	kind, statusText := engineStateKind(label), stateLabel(label)
	headerOpts := engineHeaderOptions{statusText: statusText, kind: kind}
	switch state.State {
	case "starting", "running", "stopping":
		stopDisabled := !s.stopEnabled(true, runActive)
		stopTip := tr(pick(!stopDisabled, "engine.tooltip.click_stop", pick(runActive, "engine.tooltip.stop_busy_run", "engine.tooltip.stopping")))
		headerOpts.action = &engineHeaderActionOptions{
			statusText: statusText, actionLabel: tr("shell.header.stop_engine.label"), kind: kind,
			action: "stop", busy: state.State == "stopping", disabled: stopDisabled, tooltip: stopTip,
		}
		headerOpts.onClick = func() {
			s.pendingDestructive = s.destructiveRequestFor(destructiveOption{kind: destructiveStopEngine, id: "header"})
			close()
			s.notify()
		}
	case "orphaned":
	default:
		if state.Origin == core.EngineOriginStandalone {
			headerOpts.action, headerOpts.onClick = s.engineStatusStandaloneAction(state, statusText, kind, close)
			return headerOpts
		}
		startDisabled := !s.canStartManagedEngine()
		startTip := tr(pick(s.managedEngineCandidate() == "", "engine.tooltip.need_candidate", pick(startDisabled, "engine.tooltip.cannot_start", "engine.tooltip.click_start")))
		headerOpts.action = &engineHeaderActionOptions{
			statusText: statusText, actionLabel: tr("engine.action.start"), kind: kind,
			action: "start", busy: s.actionBusy("start-engine"), disabled: startDisabled, tooltip: startTip,
		}
		headerOpts.onClick = func() {
			s.startManagedEngine()
			s.notify()
		}
	}
	return headerOpts
}

func (s *viewState) engineStatusActiveSections(state core.EngineState, isActive, runActive bool) {
	t := design.TokensOf()
	collapseReveal("engine-status-endpoint", state.Endpoint != "", t.Space.Rel.Atomic, func() { s.engineEndpointBar(state) })
	collapseReveal("engine-status-progress", state.State == "starting" || state.State == "stopping", t.Space.Rel.Atomic, func() {
		progressBar(-1, tr("engine.status.transitioning"))
	})
	collapseReveal("engine-status-active-log", isActive && state.Origin == core.EngineOriginStandalone && state.LogPath != "", t.Space.Rel.Atomic, func() {
		outlineIconButton(remixicon.FileText, tr("common.action.open_log")).OnClick(func() { s.openEngineCardLog(state.LogPath) })
	})
	collapseReveal("engine-status-run-active", isActive && runActive, t.Space.Rel.Atomic, func() {
		secondaryCaption(tr("engine.notice.stop_after_run"))
	})
}

func (s *viewState) engineStatusIdleSections(state core.EngineState, isIdle bool, close func()) {
	t := design.TokensOf()
	collapseReveal("engine-status-orphaned", state.State == "orphaned", t.Space.Rel.Group, func() {
		noticeBanner(noticeBannerOptions{
			Key: "engine-status-orphan-notice", Kind: design.StateWarning, Size: bannerCompact,
			Message: tr("engine.notice.orphan_unconfirmed"), NoTransition: true,
		})
		button(tr("notif.action.resolve")).Style(style.Width(style.Fill)).OnClick(func() {
			s.navigateTo("services", "")
			close()
			s.notify()
		})
	})
	collapseReveal("engine-status-error", isIdle && state.Error != nil, t.Space.Rel.Atomic, func() { errorRecoveryBannerInReveal(state.Error, nil) })
	collapseReveal("engine-status-failed-log", isIdle && state.State == "failed" && state.LogPath != "", t.Space.Rel.Atomic, func() {
		outlineIconButton(remixicon.FileText, tr("common.action.open_log")).OnClick(func() { s.openEngineCardLog(state.LogPath) })
	})
	collapseReveal("engine-status-need-candidate", isIdle && s.managedEngineCandidate() == "" && state.Origin != core.EngineOriginStandalone, t.Space.Rel.Tight, func() {
		secondaryCaption(tr("engine.notice.need_candidate"))
		button(tr("services.empty.go_benchmarks")).Style(style.Width(style.Fill)).OnClick(func() {
			s.openBenchmarksFlow()
			close()
			s.notify()
		})
	})
}

func (s *viewState) engineStatusPanel(runActive bool, close func()) {
	t, state := design.TokensOf(), s.engineState
	rows := s.engineCardSummary()
	headerOpts := s.engineStatusHeaderOptions(state, runActive, close)
	isActive := state.State == "starting" || state.State == "running" || state.State == "stopping"
	isIdle := !isActive && state.State != "orphaned"
	ui.Column().Key("engine-status-panel").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
		engineCardHeader(headerOpts)
		collapseReveal("engine-status-kv", len(rows) > 0, t.Space.Rel.Atomic, func() {
			var kvTr style.Attr
			if design.MotionAnimated() {
				k := design.MotionAccordion
				tk := k.Tokens()
				kvTr = ui.Animate(&ui.Transition{
					Animation: ui.Animation{Duration: max(k.Dur(tk.Duration), time.Millisecond), Ease: design.MotionEaseOut},
					Height:    true,
					Position:  true,
				})
			}
			items := make([]factGridItem, 0, len(rows))
			for _, row := range rows {
				items = append(items, factGridItem{
					Label:     row.label,
					Value:     row.value,
					Monospace: row.tabular,
				})
			}
			well := cardInsetWell(ui.Column().Key("engine-status-kv-box").Style(
				style.Width(style.Fill), style.MinWidth(0),
				style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), kvTr,
			))
			innerW := max(float32(160), containerWidth(well, 0)-t.Space.Inset.Surface*2)
			well.Children(func() {
				withContainerWidthHint(innerW, func() {
					factGrid(items, factGridOptions{MaxCols: 2, MinColWidth: 132})
				})
			})
		})
		s.engineStatusActiveSections(state, isActive, runActive)
		s.engineStatusIdleSections(state, isIdle, close)
	})
}
