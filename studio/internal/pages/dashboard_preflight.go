package pages

import (
	"slices"
	"strings"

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
}

func benchmarkBundleMeta(bundle string) (questions, minMin, maxMin int, known bool) {
	switch inferyard.CanonicalBundleName(strings.TrimSpace(bundle)) {
	case inferyard.DefaultBundleCore:
		return 120, 6, 12, true
	case inferyard.DefaultBundlePelican:
		return 1, 1, 2, true
	case inferyard.DefaultBundleOSOps:
		return 30, 5, 10, true
	default:
		return 0, 0, 0, false
	}
}

func benchmarkBundleMetaText(bundle string) string {
	q, minM, maxM, known := benchmarkBundleMeta(bundle)
	if !known {
		return tr("dashboard.bundle.meta_external")
	}
	key := pick(q == 1, "dashboard.bundle.meta_single_eta", "dashboard.bundle.meta_count_eta")
	return trf(key, "questions", q, "min", minM, "max", maxM)
}

func benchmarkSelectionCostSummary(bundles []string) string {
	if len(bundles) == 0 {
		return tr("dashboard.cost.none_selected")
	}
	totalQ, totalMin, totalMax, knownCount, unknownCount := 0, 0, 0, 0, 0
	for _, b := range bundles {
		q, minM, maxM, known := benchmarkBundleMeta(b)
		if known {
			knownCount++
			totalQ += q
			totalMin += minM
			totalMax += maxM
		} else {
			unknownCount++
		}
	}
	if knownCount == 0 {
		return trf("dashboard.cost.selected_summary_external", "suites", len(bundles))
	}
	if unknownCount > 0 {
		return trf("dashboard.cost.selected_summary_mixed", "suites", len(bundles), "questions", totalQ, "min", totalMin)
	}
	if len(bundles) == 1 {
		return trf("dashboard.cost.selected_summary_one", "questions", totalQ, "min", totalMin, "max", totalMax)
	}
	return trf("dashboard.cost.selected_summary", "suites", len(bundles), "questions", totalQ, "min", totalMin, "max", totalMax)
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
	costText := benchmarkSelectionCostSummary(checked)
	var assess core.DualLayerMemoryAssessment
	if m := w.selectedModel(); m != nil && w.engine != "" {
		assess = w.assessBenchmarkModelMemory(*m)
	}
	design.ApplyMaterial(ui.Column().Key("dashboard-cost-summary-bar").Style(
		fillMin0, style.Gap(t.Space.Rel.Tight),
		style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface),
		styleIf(len(checked) > 0, border1(t.Color.Accent.Alpha(0.32))),
	), design.MaterialCard).Children(func() {
		hWrapCenter(t.Space.Rel.Group, func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				hCenter(t.Space.Rel.Tight, func() {
					svgGlyph(remixicon.Clock, 14, pick(len(checked) > 0, t.Color.AccentFg, t.Color.FgTertiary))
					bodyTxt(costText, pick(len(checked) > 0, t.Color.FgPrimary, t.Color.FgSecondary), style.FontWeight(600), style.FontFeatures("tnum"), style.Pretty(true), style.MinWidth(0))
				}).Style(fillMin0)
				emitIf(assess.Live.Known || assess.Hardware.Known, func() {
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
						ui.Spacer()
						metaText := benchmarkBundleMetaText(name)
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
