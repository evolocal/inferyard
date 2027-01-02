package pages

import (
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

var dashBundleDescKeys = map[string]string{
	inferyard.DefaultBundleCore:    "dashboard.bundle.desc_core",
	inferyard.DefaultBundlePelican: "dashboard.bundle.desc_pelican",
	inferyard.DefaultBundleOSOps:   "dashboard.bundle.desc_os_ops",
	inferyard.DefaultBundleVision:  "dashboard.bundle.desc_vision",
}

var dashBundleWorkloadKeys = map[string]string{
	inferyard.DefaultBundleCore:    "dashboard.bundle.workload_core",
	inferyard.DefaultBundlePelican: "dashboard.bundle.workload_pelican",
	inferyard.DefaultBundleOSOps:   "dashboard.bundle.workload_os_ops",
	inferyard.DefaultBundleVision:  "dashboard.bundle.workload_vision",
	"zh-smoke":                     "dashboard.bundle.workload_smoke",
}

func benchmarkBundleMeta(bundle string) (questions, minMin, maxMin int, known bool) {
	return benchmarkBundleMetaFor(bundle, benchmarkETAProfile{})
}

func (s *viewState) benchmarkHardwareLine() string {
	snap, err := parseDeviceSnapshot(s.device.Snapshot)
	if err != nil || snap == nil {
		return ""
	}
	hw, missing := snap.object("hardware"), tr("common.unknown")
	cpu, mem := deviceMeasurementFor(hw, "cpu_model", false), deviceBytesFor(hw["memory_total_bytes"])
	return joinNonEmptyParts(pick(cpu != missing, cpu, ""), pick(mem != missing, mem, ""))
}

func (w *viewState) assessBenchmarkModelMemory(m core.ModelAsset) core.DualLayerMemoryAssessment {
	fam := w.serviceParamsEngineFamily(w.engine)
	ctxSz := w.benchmarkDefaultContext(m, true, defaultBenchmarkContextSize)
	return core.AssessDualLayerMemory(w.device.Snapshot, w.device.CapturedAt, w.activeStandaloneServices(), m, fam, ctxSz, nil, nil, "")
}

func (w *viewState) buildCandidateRichModelOptions(models []core.ModelAsset) []richModelOption {
	active := w.activeStandaloneServices()
	opts := make([]richModelOption, 0, len(models))
	for _, m := range models {
		assess := w.assessBenchmarkModelMemory(m)
		running := slices.ContainsFunc(active, func(svc core.EngineState) bool {
			return svc.State == "running" && (svc.ModelName == m.Name || standaloneServiceMatchesModel(svc, m))
		})
		opts = append(opts, buildRichModelOption(m, w.engine, assess, running))
	}
	return opts
}

func (s *viewState) renderBenchmarkPreflightStrip() {
	type preflightExpandKey struct{}
	t := design.TokensOf()
	expanded := pageStateOr(preflightExpandKey{}, func() bool { return false })
	ready := !s.environmentMissing() && s.preflightReady() && !s.stepFailed()
	hwLine := s.benchmarkHardwareLine()
	scale := design.StateScale(pick(ready, design.StateSuccess, design.StateWarning))
	hc := currentPreferences().HighContrast

	var summary string
	if ready {
		if hwLine != "" {
			summary = trf("dashboard.preflight.ready_summary_hw", "hardware", hwLine)
		} else {
			summary = tr("dashboard.preflight.ready_summary")
		}
	} else {
		summary = tr("dashboard.preflight.needs_attention")
	}

	keyCol("dashboard-preflight-strip", t.Space.Rel.Atomic, func() {
		toggleLabel := tr(pick(*expanded, "dashboard.preflight.collapse", "dashboard.preflight.expand"))
		strip := ui.ButtonBase().Key("dashboard-preflight-summary").Role(ui.RoleButton).Expanded(*expanded).Label(summary).Style(
			fillMin0, style.Align(style.Center), style.Gap(t.Space.Rel.Tight),
			style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
			style.Radius(t.Radius.Control),
			style.Background(pick(hc, t.Color.Surface, scale.SubtleBg)),
			border1(scale.Border),
			style.Hover(style.Background(pick(hc, t.Color.SurfaceHover, scale.SubtleBg.Mix(t.Color.SurfaceHover, .25)))),
			style.Cursor(style.CursorPointer),
		).OnClick(s.withNotify(func() { *expanded = !*expanded }))
		strip.Children(func() {
			svgGlyph(pick(ready, remixicon.CircleCheck, remixicon.TriangleAlert), 14, scale.Fg)
			capTxt(summary, scale.Fg, style.FontWeight(600), growMin0, style.SingleLine(true)).TruncateMiddle()
			hShrink(t.Space.Rel.Atomic, func() {
				capTxt(toggleLabel, scale.Fg, style.SingleLine(true))
				svgGlyph(pick(*expanded, remixicon.ChevronUp, remixicon.ChevronDown), 13, scale.Fg)
			})
		})

		collapseReveal("dashboard-preflight-details", *expanded || !ready, t.Space.Rel.Atomic, func() {
			eligEngines := 0
			for _, e := range s.registry.Engines {
				if el := s.eligibility(e.Name); el.State == core.EngineCheckEligible || (!s.checks.Supported && el.State != core.EngineCheckIneligible) {
					eligEngines++
				}
			}
			availModels := 0
			for _, m := range s.registry.Models {
				if m.Available {
					availModels++
				}
			}
			envOK, hwOK := !s.environmentMissing(), s.preflightReady()
			checkItem := func(ok bool, text string) {
				itemScale := design.StateScale(pick(ok, design.StateSuccess, design.StateWarning))
				hCenter(t.Space.Rel.Tight, func() {
					svgGlyph(pick(ok, remixicon.CircleCheck, remixicon.TriangleAlert), 13, itemScale.Fg)
					capTxt(text, pick(ok, t.Color.FgPrimary, itemScale.Fg), style.Pretty(true), style.MinWidth(0))
				}).Style(fillMin0)
			}
			sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
				checkItem(envOK, tr(pick(envOK, "dashboard.preflight.item.env_ok", "dashboard.preflight.item.env_pending")))
				hwText := tr("dashboard.preflight.item.hw_pending")
				if hwOK {
					hwText = pick(hwLine != "", trf("dashboard.preflight.item.hw_ok", "hardware", hwLine), tr("dashboard.preflight.item.hw_ok_simple"))
				}
				checkItem(hwOK, hwText)
				checkItem(eligEngines > 0 && availModels > 0, trf("dashboard.preflight.item.assets_ok", "engines", eligEngines, "models", availModels))
				hRow(t.Space.Rel.Tight, func() {
					ui.Spacer()
					outlineIconButton(remixicon.Cpu, tr("dashboard.device_check.open_device")).OnClick(s.withNotify(func() {
						s.openOverviewHardwareDetails()
						s.navigateTo("overview", "")
					}))
				})
			})
		})
	})
}

func (w *viewState) renderBenchmarkCostSummaryBar(checked []string, createDisabled bool) {
	t := design.TokensOf()
	costText := benchmarkSelectionCostSummaryFor(checked, w.benchmarkETAProfile())
	assess, ctxSz, _ := w.assessBenchmarkCandidateMemory(checked)
	showRescue := !w.benchmarkReusesRunningService(checked) && benchmarkMemoryExceedsBudget(assess)
	design.ApplyMaterial(ui.Column().Key("dashboard-cost-summary-bar").Style(
		fillMin0, style.Gap(t.Space.Rel.Tight),
		style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface),
		styleIf(len(checked) > 0, border1(t.Color.Accent.Alpha(0.32))),
	), design.MaterialCard).Children(func() {
		w.renderBenchmarkMemoryRescueBar(checked, assess, ctxSz)
		w.renderBenchmarkVisionPreflightBar(checked)
		hWrapCenter(t.Space.Rel.Group, func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				hCenter(t.Space.Rel.Tight, func() {
					svgGlyph(remixicon.Clock, 14, pick(len(checked) > 0, t.Color.AccentFg, t.Color.FgTertiary))
					bodyTxt(costText, pick(len(checked) > 0, t.Color.FgPrimary, t.Color.FgSecondary), style.FontWeight(600), style.FontFeatures("tnum"), style.Pretty(true), style.MinWidth(0))
				}).Style(fillMin0)
				emitIf(len(checked) > 0, func() {
					capTxt(tr("dashboard.cost.eta_hint"), t.Color.FgTertiary, style.MinWidth(0), style.Pretty(true))
				})
				emitIf(!showRescue && (assess.Live.Known || assess.Hardware.Known), func() {
					renderDualLayerMemoryBadges(assess)
				})
			})
			primaryButton(tr("dashboard.candidate.start")).Style(style.AlignSelf(style.Center)).Disabled(createDisabled).OnClick(w.withNotify(w.startBenchmark))
		}).Style(fillMin0)
	})
}

func (s *viewState) renderBundlePicker(keyPrefix, requiredSlotKey string, bundles []inferyard.BundleProgress, showPhase bool, selectedCount int) {
	t := design.TokensOf()
	ui.Field(tr("common.task_set"), func() {
		gridHost := ui.Box().Style(fillMin0)
		cols := gridColumnsForWidth(containerWidth(gridHost, 0), 260, t.Space.Rel.Tight, min(3, max(1, len(bundles))))
		gridHost.Children(func() {
			gridCols(cols, t.Space.Rel.Tight).Children(func() {
				for _, bundle := range bundles {
					bundle, name := bundle, bundle.Bundle
					checked, cbSig := s.selectedBundles[name], ui.NewSignal(s.selectedBundles[name])
					ui.Watch(cbSig.Get, func(v, _ bool) {
						emitIf(s.selectedBundles[name] != v, func() { s.selectedBundles[name] = v; s.notify() })
					})
					tile := ui.Column().Key(keyPrefix+name).Style(fillMin0, style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX), style.Radius(t.Radius.Control),
						style.Background(pick(checked, t.Color.AccentSubtleBg, t.Color.Surface)),
						border1(pick(checked, t.Color.Accent, t.Color.BorderSubtle)),
						styleIf(!checked, style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderDefault))),
						design.ButtonTransition(false))
					tile.OnClick(s.withNotify(func() { next := !s.selectedBundles[name]; s.selectedBundles[name] = next; cbSig.Set(next) })).Children(func() {
						hWrap(t.Space.Rel.Tight, func() {
							design.Checkbox(cbSig, name)
							emitIf(name == inferyard.DefaultBundlePelican, func() {
								smBadge(tr("dashboard.bundle.badge_unscored"), design.StateNeutral, badgeSoft)
							})
							emitIf(showPhase && !(bundle.Phase == "preflight_missing" && s.preflightReady()), func() {
								ui.Box().Style(style.Grow(1))
								smBadge(stateLabel(bundle.Phase), bundlePhaseKind(bundle.Phase), badgeSoft)
							})
						})
						desc := inferyard.ResolveLocalizedText(bundle.Description, l10n.CurrentLocale())
						emitIf(desc == "" && dashBundleDescKeys[bundle.Bundle] != "", func() { desc = l10n.TR(dashBundleDescKeys[bundle.Bundle]) })
						emitIf(desc != "", func() {
							tipTrunc(capTxt(desc, t.Color.FgSecondary, style.Pretty(true), style.MinWidth(0), style.MaxLines(2)), desc, t.Type.Caption, false)
						})
						if wkKey := dashBundleWorkloadKeys[name]; wkKey != "" {
							wkLine := trf("dashboard.bundle.predicts_workload", "workload", tr(wkKey))
							tipTrunc(txtOf(wkLine, t.Type.ShellLabel, t.Color.FgTertiary, style.Pretty(true), style.MinWidth(0), style.MaxLines(2)), wkLine, t.Type.ShellLabel, false)
						}
						ui.Spacer()
						metaText := benchmarkBundleMetaTextFor(name, s.benchmarkETAProfile())
						hCenter(t.Space.Rel.Atomic, func() {
							svgGlyph(remixicon.Clock, 11, pick(checked, t.Color.AccentFg, t.Color.FgTertiary))
							txtOf(metaText, t.Type.ShellLabel, pick(checked, t.Color.AccentFg, t.Color.FgSecondary), styleIf(checked, style.FontWeight(600)), tnumSingle, style.MinWidth(0))
						}).Style(fillMin0)
					})
				}
			})
		})
	})
	boxOf(func() {
		emitIf(selectedCount == 0, func() { capTxt(tr("dashboard.candidate.select_bundle_required"), t.State.ForKind(design.StateWarning)) })
	}, wFill, style.MinHeight(captionLineHeight())).Key(requiredSlotKey)
}
