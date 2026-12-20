package pages

import (
	"fmt"
	"sort"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) deviceSnapshotMemoryStrings() (avail, total string, ok bool) {
	snapshot, err := parseDeviceSnapshot(s.activeDevice().Snapshot)
	if snapshot == nil || err != nil {
		return "", "", false
	}
	hw := snapshot.object("hardware")
	missing := tr("common.unknown")
	avail, total = deviceBytesFor(hw["memory_available_bytes"]), deviceBytesFor(hw["memory_total_bytes"])
	if avail == missing {
		avail = ""
	}
	if total == missing {
		total = ""
	}
	return avail, total, avail != "" || total != ""
}

func (s *viewState) renderServicesKPIStrip() {
	usedItem, availItem := s.memoryServicesKPIItems()
	kpiStrip([]kpiStripItem{
		s.activeServicesKPIItem(),
		usedItem,
		availItem,
	})
}

func (s *viewState) activeServicesKPIItem() kpiStripItem {
	active, preparing, isRemote := s.activeManagedServices(), s.pendingStandalonePreparations(), s.remoteView()
	activeDot, activeSub := design.StateNeutral, tr("services.kpi.idle_sub")
	switch {
	case len(active) > 0:
		activeDot, activeSub = design.StateSuccess, trf("services.kpi.instances_count", "count", len(active))
	case len(preparing) > 0:
		activeDot, activeSub = design.StateActive, tr("sidebar.status.service_starting")
	case !isRemote && (s.hasOrphanService("") || s.engineState.State == "orphaned"):
		activeDot, activeSub = design.StateWarning, tr("services.page.summary_orphaned")
	case !isRemote && s.engineState.State == "failed":
		activeDot, activeSub = design.StateDanger, tr("services.page.summary_failed")
	}
	return kpiStripItem{
		Icon: remixicon.Server, Label: tr("services.kpi.active"),
		Value: fmt.Sprintf("%d", len(active)), Sub: activeSub, DotKind: activeDot, ShowDot: true,
	}
}

func (s *viewState) memoryServicesKPIItems() (kpiStripItem, kpiStripItem) {
	if mem := s.currentMemorySummary(); mem.Known {
		return knownMemoryKPIItems(mem)
	}
	return s.snapshotMemoryKPIItems()
}

func knownMemoryKPIItems(mem core.ServiceMemoryBudget) (kpiStripItem, kpiStripItem) {
	usedSub, availSub := "", ""
	var barRatio float64
	showBar, barKind := false, design.StateSuccess
	if mem.AvailableGB > 0 {
		usedSub = trf("services.kpi.memory_budget_sub", "available", fmt.Sprintf("%.1f", mem.AvailableGB))
		barRatio, showBar = mem.UsedGB/mem.AvailableGB, true
		barKind = pick(barRatio >= 0.98, design.StateDanger, pick(barRatio >= 0.85, design.StateWarning, design.StateSuccess))
	}
	if mem.TotalGB > 0 {
		availSub = trf("services.kpi.memory_total_sub", "total", fmt.Sprintf("%.0f", mem.TotalGB))
	}
	usedItem := kpiStripItem{
		Icon: remixicon.Activity, Label: tr("services.kpi.memory_used"),
		Value: fmt.Sprintf("%.1f", mem.UsedGB), Unit: "GiB", Sub: usedSub,
	}
	availItem := kpiStripItem{
		Icon: remixicon.Cpu, Label: tr("services.kpi.memory_available"),
		Value: fmt.Sprintf("%.1f", mem.RemainingGB), Unit: "GiB", Sub: availSub,
		ShowBar: showBar && availSub == "", BarRatio: barRatio, BarKind: barKind,
	}
	return usedItem, availItem
}

func (s *viewState) snapshotMemoryKPIItems() (kpiStripItem, kpiStripItem) {
	availVal, availSub := "—", ""
	if avail, total, ok := s.deviceSnapshotMemoryStrings(); ok {
		if avail != "" {
			availVal = avail
		}
		if total != "" {
			availSub = trf("services.page.summary_memory", "available", pick(avail != "", avail, tr("common.unknown")), "total", total)
		}
	}
	usedItem := kpiStripItem{Icon: remixicon.Activity, Label: tr("services.kpi.memory_used"), Value: "—"}
	availItem := kpiStripItem{Icon: remixicon.Cpu, Label: tr("services.kpi.memory_available"), Value: availVal, Sub: availSub}
	return usedItem, availItem
}

type pendingServicePrep struct {
	model       string
	engine      string
	contextSize int64
}

func (s *viewState) pendingStandalonePreparations() []pendingServicePrep {
	if len(s.standalone.preparing) == 0 {
		return nil
	}
	services := s.effectiveManagedServices()
	var out []pendingServicePrep
	for model, active := range s.standalone.preparing {
		if !active || strings.TrimSpace(model) == "" {
			continue
		}
		modelAsset, hasModel := s.findModelAsset(model)
		attempt := s.standalone.lastParams[model]
		wantID := pick(attempt.engine != "", core.ServiceIDFor(model, attempt.engine), "")
		shown := false
		for _, st := range services {
			if wantID != "" && st.ServiceID != "" {
				if st.ServiceID == wantID {
					shown = true
					break
				}
				continue
			}
			modelMatch := (st.ModelName != "" && st.ModelName == model) || displayName(st.Model) == model ||
				(hasModel && standaloneServiceMatchesModel(st, modelAsset))
			if modelMatch && (attempt.engine == "" || st.EngineName == "" || st.EngineName == attempt.engine) {
				shown = true
				break
			}
		}
		if !shown {
			out = append(out, pendingServicePrep{model: model, engine: attempt.engine, contextSize: attempt.context})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].model < out[j].model })
	return out
}

func (s *viewState) renderPreparingServiceCard(prep pendingServicePrep) {
	t := design.TokensOf()
	outerR, pad := t.Radius.Surface, t.Card.Padding
	innerR := design.ConcentricRadius(outerR, pad)
	ctxStr := formatContextTokens(prep.contextSize)
	design.ApplyMaterial(ui.Column().Key("preparing-service-card-"+core.ServiceIDFor(prep.model, prep.engine)).Style(style.Width(style.Fill), style.MinHeight(140), style.Padding(pad), style.Gap(t.Space.Rel.Tight)), design.MaterialCard).Style(style.Radius(outerR)).Children(func() {
		hWrap(t.Space.Rel.Tight, func() {
			modelIconBox(s.modelIconHint(prep.model), 28, innerR)
			truncTextMiddle(prep.model, t.Type.CardTitle, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			if prep.engine != "" {
				s.enginePill(prep.engine)
			}
			if ctxStr != "" {
				smBadge(ctxStr, design.StateNeutral, badgeOutline)
			}
			hCenter(t.Space.Rel.Atomic, func() {
				design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				smBadge(tr("models.serve.badge.preparing"), design.StateActive, badgeSoft)
			})
		})
		progressBar(-1, tr("sidebar.status.service_starting"))
	})
}

func applyAccentBorderOverlay(el ui.Element, accent style.Color, radius float32) {
	design.ApplyBorderOverlay(el, 1.5, accent, radius)
}

func serviceStateBadgeMinWidth() float32 {
	loc := design.ContextLocale()
	return dotBadgeMinWidth(currentTheme().Rem(.86), 12+design.TokensOf().Space.Rel.Atomic,
		stateLabelFor(loc, "running"), stateLabelFor(loc, "starting"), stateLabelFor(loc, "stopping"),
		stateLabelFor(loc, "stopped"), stateLabelFor(loc, "failed"))
}

type quitServiceDialogState struct {
	open        bool
	quitApp     bool
	appQuitting bool
	bypassClose bool
	closeWindow func()
	quitAppFn   func()
}

func (s *viewState) localStandaloneServices() []core.EngineState {
	return filterStandaloneServices(s.localManagedServices())
}

func (s *viewState) standaloneServiceRunning() bool { return len(s.localStandaloneServices()) > 0 }

func (s *viewState) shouldShowQuitServiceDialog() bool {
	if s.quitDialog.bypassClose || (s.ctx != nil && s.ctx.Err() != nil) || (s.service != nil && s.service.Closing()) {
		return false
	}
	if s.minimizeToTray && !s.trayUnavailable && !s.quitDialog.appQuitting {
		return false
	}
	return s.standaloneServiceRunning()
}

func (s *viewState) handleWindowClose(e *mygo.CloseEvent) {
	if !s.shouldShowQuitServiceDialog() {
		return
	}
	if e != nil {
		e.PreventDefault()
	}
	s.quitDialog.open, s.quitDialog.quitApp = true, s.quitDialog.appQuitting
	s.notify()
	s.restoreAndFocusWindow()
}

func (s *viewState) requestTrayQuit() {
	s.runOnUI(func() {
		if s.service != nil {
			s.managedServices, s.engineState = s.service.ManagedServices(), s.service.Engine()
		}
		if !s.standaloneServiceRunning() {
			s.quitApplication()
			return
		}
		s.quitDialog.open, s.quitDialog.quitApp = true, true
		s.restoreAndFocusWindow()
	})
}

func (s *viewState) quitApplication() {
	if s.quitDialog.quitAppFn != nil {
		s.quitDialog.quitAppFn()
		return
	}
	mygo.App.Quit()
}

func (s *viewState) confirmQuitWithServicePolicy(keepRunning bool) {
	if s.service != nil {
		s.service.SetKeepServicesOnShutdown(keepRunning)
	}
	quitApp := s.quitDialog.quitApp
	s.quitDialog.open, s.quitDialog.quitApp, s.quitDialog.bypassClose = false, false, true
	if quitApp {
		s.quitApplication()
	} else if s.quitDialog.closeWindow != nil {
		s.quitDialog.closeWindow()
	} else if s.win != nil {
		s.win.Close()
	}
}

func (s *viewState) quitServiceDialog() {
	if !s.quitDialog.open {
		s.quitDialog.quitApp = false
	}
	title := tr("services.quit_dialog.title")
	alertDialogScaffold(&s.quitDialog.open, alertDialogSpec{
		Key:         "quit-service-confirm-dialog",
		Title:       title,
		WidthSpaces: 135,
		Body: func() {
			active := s.localStandaloneServices()
			count := max(1, len(active))
			msg := trf("services.quit_dialog.message_multi", "count", count)
			if len(active) == 1 {
				msg = trf("services.quit_dialog.message", "model", s.serviceModelTitle(active[0]))
			}
			prettyText(msg).Style(style.TextColor(design.TokensOf().Color.FgSecondary))
		},
		Actions: func() {
			button(tr("common.cancel")).OnClick(func() {
				s.quitDialog.open, s.quitDialog.quitApp, s.quitDialog.appQuitting = false, false, false
				s.notify()
			})
			dangerButton(tr("services.quit_dialog.stop_all_and_quit")).OnClick(func() {
				s.confirmQuitWithServicePolicy(false)
				s.notify()
			})
			primaryButton(tr("services.quit_dialog.keep_and_quit")).OnClick(func() {
				s.confirmQuitWithServicePolicy(true)
				s.notify()
			})
		},
	})
}

func (s *viewState) serviceDrawersAndDialogs() {
	s.serviceUsageDrawer()
	s.serviceParamsDrawer()
	s.deletePresetDialog()
	s.quitServiceDialog()
	s.extConnCheckDialog()
	s.processCloseDialog()
	s.magpieConnectDialog()
}
