package pages

import (
	"cmp"
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type richModelOption struct {
	Value       string
	DisplayName string
	Family      string
	Quant       string
	SizeBytes   int64
	Engine      string
	Assessment  core.DualLayerMemoryAssessment
	Runnable    bool
	Running     bool
	Tag         string
	Detail      string
}

type richModelPickerStateKey struct {
	key string
	ptr *string
}

func formatMemoryGiB(gb float64) string {
	gb = max(0.0, gb)
	return pick(gb >= 100, fmt.Sprintf("%.0f", gb), fmt.Sprintf("%.1f", gb))
}

func memoryPoolLabel(pool string) string {
	switch strings.ToLower(strings.TrimSpace(pool)) {
	case "unified":
		return tr("common.memory_status.pool_unified")
	case "vram":
		return tr("common.memory_status.pool_vram")
	case "host_ram":
		return tr("common.memory_status.pool_host_ram")
	default:
		return tr("common.memory")
	}
}

func hardwareFitLabel(status core.HardwareFitStatus) string {
	switch status {
	case core.HardwareFitOptimal:
		return tr("common.memory_status.hw_optimal")
	case core.HardwareFitFits:
		return tr("common.memory_status.hw_fits")
	case core.HardwareFitTight:
		return tr("common.memory_status.hw_tight")
	case core.HardwareFitExceeds:
		return tr("common.memory_status.hw_exceeds")
	default:
		return tr("common.memory_status.unknown")
	}
}

func liveLaunchStatusBadgeSpec(status core.LiveLaunchabilityStatus) (string, design.StateKind) {
	switch status {
	case core.LiveLaunchRunnableNow:
		return tr("common.memory_status.runnable_now"), design.StateSuccess
	case core.LiveLaunchRunnableAfterStop:
		return tr("common.memory_status.runnable_after_stop"), design.StateWarning
	case core.LiveLaunchExceedsLiveFree:
		return tr("common.memory_status.exceeds_live_free"), design.StateWarning
	case core.LiveLaunchExceedsHardwareBudget:
		return tr("common.memory_status.exceeds_hardware_budget"), design.StateDanger
	default:
		return tr("common.memory_status.unknown"), design.StateNeutral
	}
}

func liveLaunchDetailText(assess core.DualLayerMemoryAssessment) string {
	if !assess.Live.Known {
		return ""
	}
	free := formatMemoryGiB(assess.Live.LiveFreeGB)
	switch assess.Live.Status {
	case core.LiveLaunchRunnableNow:
		return trf("common.memory_status.live_free_detail", "free", free, "est", formatMemoryGiB(assess.Live.EstimatedGB))
	case core.LiveLaunchRunnableAfterStop:
		return trf("common.memory_status.live_reclaim_detail", "free", free, "reclaim", formatMemoryGiB(assess.Live.ReclaimableGB))
	case core.LiveLaunchExceedsLiveFree:
		return trf("common.memory_status.live_shortfall_detail", "free", free, "shortfall", formatMemoryGiB(assess.Live.ShortfallNowGB))
	case core.LiveLaunchExceedsHardwareBudget:
		return trf("common.memory_status.live_exceeds_hw_detail", "est", formatMemoryGiB(assess.Live.EstimatedGB), "cap", formatMemoryGiB(assess.Hardware.CapGB))
	default:
		return ""
	}
}

func richModelOptionRunnableNow(opt richModelOption) bool {
	if opt.Assessment.Live.Known {
		return opt.Assessment.Live.Status == core.LiveLaunchRunnableNow
	}
	return opt.Runnable
}

func richModelOptionStatusBadge(opt richModelOption) (string, design.StateKind) {
	if opt.Assessment.Live.Known || (opt.Assessment.Live.Status != "" && opt.Assessment.Live.Status != core.LiveLaunchUnknown) {
		return liveLaunchStatusBadgeSpec(opt.Assessment.Live.Status)
	}
	if opt.Runnable {
		return liveLaunchStatusBadgeSpec(core.LiveLaunchRunnableNow)
	}
	return liveLaunchStatusBadgeSpec(core.LiveLaunchUnknown)
}

func richModelOptionSubtitle(opt richModelOption) string {
	var parts []string
	if opt.SizeBytes > 0 {
		sz := opt.SizeBytes
		parts = append(parts, formatBytes(&sz))
	}
	if estGB := pick(opt.Assessment.Live.EstimatedGB > 0, opt.Assessment.Live.EstimatedGB, opt.Assessment.Hardware.EstimatedGB); estGB > 0 {
		parts = append(parts, trf("common.model_picker.est_memory", "gb", formatMemoryGiB(estGB)))
	}
	if opt.Quant != "" && !strings.Contains(strings.ToUpper(opt.DisplayName), strings.ToUpper(opt.Quant)) {
		parts = append(parts, opt.Quant)
	}
	parts = appendNonEmpty(parts, opt.Engine, opt.Detail)
	return joinNonEmptyParts(parts...)
}

func richModelOptionLiveHint(opt richModelOption) string {
	if opt.Assessment.Live.Status == core.LiveLaunchRunnableNow {
		return ""
	}
	return liveLaunchDetailText(opt.Assessment)
}

func modelIconHintFor(org, name string) string {
	return cmp.Or(resolveRichModelBrandIconHint(org, name), org)
}

func resolveModelBrandSVG(hint string) (*ui.SVG, bool, bool) {
	if svg, mono, ok := resolveBrandOrgIcon(normalizeOrgHint(hint)); ok {
		return svg, mono, true
	}
	return resolveBaseModelIcon(modelBaseOrigin{ModelName: hint})
}

func resolveRichModelBrandIconHint(candidates ...string) string {
	for _, raw := range candidates {
		clean := normalizeOrgHint(raw)
		if clean == "" {
			continue
		}
		if _, _, ok := resolveBrandOrgIcon(clean); ok {
			return clean
		}
		if _, ok := resolveBrandOrgAvatar(clean); ok {
			return clean
		}
	}
	for _, raw := range candidates {
		if _, _, ok := resolveBaseModelIcon(modelBaseOrigin{ModelName: raw}); ok {
			return strings.TrimSpace(raw)
		}
	}
	return ""
}

func buildRichModelOption(m core.ModelAsset, engineName string, assess core.DualLayerMemoryAssessment, running bool) richModelOption {
	name := cmp.Or(strings.TrimSpace(m.Name), modelLabel(m))
	var sz int64
	emitIf(m.SizeBytes != nil && *m.SizeBytes > 0, func() { sz = *m.SizeBytes })
	brand := resolveRichModelBrandIconHint(resolveModelIdentityByText(name, m.SourceURL).Org, formatModelBrandArch(m.Architecture), name)
	return richModelOption{
		Value: m.Name, DisplayName: name, Family: brand,
		Quant: inferModelQuantBadge(name), SizeBytes: sz, Engine: strings.TrimSpace(engineName),
		Assessment: assess, Runnable: assess.Live.RunnableNow || !assess.Live.Known, Running: running,
	}
}

func renderDualLayerMemoryBadges(assess core.DualLayerMemoryAssessment, installed ...bool) {
	t := design.TokensOf()
	liveLabel, liveKind := catalogLiveLaunchStatusBadgeSpec(assess.Live.Status, len(installed) == 0 || installed[0])
	detail := liveLaunchDetailText(assess)
	ui.Column().Style(fillMin0, s.Gap(t.Space.Rel.Atomic)).Children(func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			inlineBadge(liveLabel, liveKind, badgeOptions{Size: design.SizeSM, Style: badgeDot})
			if assess.Hardware.Known {
				hwFit := hardwareFitLabel(assess.Hardware.Status)
				var hwText string
				if assess.Hardware.TotalGB > 0 && assess.Hardware.CapGB > 0 && assess.Hardware.TotalGB > assess.Hardware.CapGB+0.5 {
					hwText = trf("common.memory_status.hw_spec_budget_badge", "total", formatMemoryGiB(assess.Hardware.TotalGB), "pool", memoryPoolLabel(assess.Hardware.Pool), "cap", formatMemoryGiB(assess.Hardware.CapGB), "fit", hwFit)
				} else if assess.Hardware.TotalGB > 0 {
					hwText = trf("common.memory_status.hw_spec_badge", "total", formatMemoryGiB(assess.Hardware.TotalGB), "pool", memoryPoolLabel(assess.Hardware.Pool), "fit", hwFit)
				} else if assess.Hardware.CapGB > 0 {
					hwText = trf("common.memory_status.hw_budget_badge", "est", formatMemoryGiB(assess.Hardware.EstimatedGB), "cap", formatMemoryGiB(assess.Hardware.CapGB), "fit", hwFit)
				}
				emitIf(hwText != "", func() {
					hwEl := capTxt(hwText, t.Color.FgSecondary, s.FontFeatures("tnum"), s.MinWidth(0))
					if note := catalogBudgetExplanation(assess); note != "" {
						design.Tooltip(hwEl, note)
					}
				})
			}
		}).Style(fillMin0)
		emitIf(detail != "", func() {
			fg := pick(assess.Live.Status == core.LiveLaunchExceedsHardwareBudget, t.Color.Danger.Fg, pick(assess.Live.Status == core.LiveLaunchRunnableNow, t.Color.FgSecondary, t.Color.Warning.Fg))
			capTxt(detail, fg, s.FontFeatures("tnum"), s.Pretty(true))
		})
	})
}

func liveMemoryBarSegments(assess core.DualLayerMemoryAssessment) (totalGB, osOtherGB, managedGB, liveFreeGB float64, ok bool) {
	totalGB = pick(assess.Hardware.TotalGB > 0, assess.Hardware.TotalGB, assess.Budget.TotalGB)
	managedGB, liveFreeGB = max(0.0, assess.Live.ManagedUsedGB), max(0.0, assess.Live.LiveFreeGB)
	if totalGB <= 0 {
		totalGB = max(assess.Hardware.CapGB, managedGB+liveFreeGB)
	}
	if totalGB <= 0 {
		return 0, 0, 0, 0, false
	}
	if managedGB+liveFreeGB > totalGB {
		scale := totalGB / (managedGB + liveFreeGB)
		managedGB, liveFreeGB = managedGB*scale, liveFreeGB*scale
	}
	return totalGB, max(0.0, totalGB-managedGB-liveFreeGB), managedGB, liveFreeGB, true
}

func renderLiveMemoryBar(assess core.DualLayerMemoryAssessment) {
	t := design.TokensOf()
	totalGB, osOtherGB, managedGB, liveFreeGB, ok := liveMemoryBarSegments(assess)
	if !ok {
		capTxt(tr("common.memory_status.unknown"), t.Color.FgTertiary)
		return
	}
	constrained := assess.Live.Known && !assess.Live.RunnableNow
	osCol, svcCol := t.Color.BorderStrong, t.Color.Accent
	freeCol := pick(constrained, t.Color.Warning.Solid, t.Color.Success.Solid)
	freeFg := pick(constrained, t.Color.Warning.Fg, t.Color.Success.Fg)
	totTxt, freeTxt := formatMemoryGiB(totalGB), formatMemoryGiB(liveFreeGB)

	vStack(t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Tight, func() {
			capTxt(trf("common.memory_status.bar_header", "total", totTxt, "pool", memoryPoolLabel(assess.Hardware.Pool)), t.Color.FgPrimary, s.FontWeight(600), tnumSingle, s.MinWidth(0))
			ui.Spacer()
			capTxt(trf("common.memory_status.bar_live_free_summary", "free", freeTxt), freeFg, s.FontWeight(600), tnumSingle, noShrink)
		})
		ui.Box().Style(wFill, s.Height(8), noShrink).Role(ui.RoleStatus).
			Label(trf("common.memory_status.bar_aria", "total", totTxt, "free", freeTxt)).
			Draw(func(p *ui.Painter, r ui.Rect) {
				if r.W <= 0 || r.H <= 0 {
					return
				}
				rad := min(float32(2), r.H/2)
				p.Fill(r, t.Color.Sunken, rad)
				p.Clip(r, rad, func() {
					osW, svcW, x := r.W*float32(osOtherGB/totalGB), r.W*float32(managedGB/totalGB), r.X
					if osW > 0.5 {
						p.Fill(ui.Rect{X: x, Y: r.Y, W: osW, H: r.H}, osCol, 0)
						x += osW
					}
					if svcW > 0.5 {
						p.Fill(ui.Rect{X: x, Y: r.Y, W: svcW, H: r.H}, svcCol, 0)
						x += svcW
					}
					if remW := r.X + r.W - x; remW > 0.5 && liveFreeGB > 0 {
						p.Fill(ui.Rect{X: x, Y: r.Y, W: remW, H: r.H}, freeCol, 0)
					}
				})
			})
		hWrapCenter(t.Space.Rel.Group, func() {
			legend := func(dotCol s.Color, text string) {
				hCenter(t.Space.Rel.Atomic, func() { colorDot(6, dotCol); txtOf(text, t.Type.ShellDetail, t.Color.FgSecondary, tnumSingle) })
			}
			legend(osCol, trf("common.memory_status.bar_os_other", "gb", formatMemoryGiB(osOtherGB)))
			legend(svcCol, trf("common.memory_status.bar_managed_services", "gb", formatMemoryGiB(managedGB)))
			legend(freeCol, trf("common.memory_status.bar_live_free", "gb", freeTxt))
		}).Style(fillMin0)
	})
}

func renderRichModelSummaryLines(parent ui.Element, opt richModelOption, iconSz float32, active, showTag, showCheck bool) {
	t := design.TokensOf()
	title := cmp.Or(opt.DisplayName, opt.Value)
	sub := richModelOptionSubtitle(opt)
	liveHint := pick(showCheck, richModelOptionLiveHint(opt), "")
	statusLbl, statusKind := richModelOptionStatusBadge(opt)
	brandHint := resolveRichModelBrandIconHint(opt.Family, resolveModelIdentityByText(title, "").Org, title)
	var titleEl ui.Element
	fillRow(t.Space.Rel.Tight, func() {
		centeredSlot(iconSz+2, iconSz+2, func() { renderBrandModelIcon(brandHint, iconSz) })
		ui.Column().Style(growMin0, s.Gap(t.Space.Rel.Atomic)).Children(func() {
			fillRow(t.Space.Rel.Tight, func() {
				titleEl = bodyTxt(title, t.Color.FgPrimary, styleIf(active, s.FontWeight(600)), growMin0, s.SingleLine(true)).TruncateMiddle()
				emitIf(showTag && opt.Tag != "", func() { capTxt("· "+opt.Tag, t.Color.FgTertiary, noShrink, s.SingleLine(true)) })
				emitIf(opt.Running, func() { inlineBadge(tr("common.model_picker.running_tag"), design.StateActive, badgeOptions{Size: design.SizeSM, Style: badgeDot}) })
				inlineBadge(statusLbl, statusKind, badgeOptions{Size: design.SizeSM, Style: badgeDot})
			})
			emitIf(sub != "", func() { capTxt(sub, t.Color.FgSecondary, tnumSingle, s.MinWidth(0)).TruncateMiddle() })
			emitIf(liveHint != "", func() {
				hintFg := pick(opt.Assessment.Live.Status == core.LiveLaunchExceedsHardwareBudget, t.Color.Danger.Fg, t.Color.Warning.Fg)
				capTxt(liveHint, hintFg, s.FontFeatures("tnum"), s.MinWidth(0))
			})
		})
		emitIf(showCheck, func() {
			centeredSlot(14, 14, func() { emitIf(active, func() { svgGlyph(remixicon.Check, 14, t.Color.AccentFg) }) })
		})
	})
	tooltipOnParentIfTruncated(parent, titleEl, title, t.Type.Body, pick(active, 600, 400))
}

func richModelPickerTriggerHeight(t design.Tokens) float32 {
	return max(float32(52), singleLineTextHeight(t.Type.Body)+singleLineTextHeight(t.Type.Caption)+t.Space.Inset.NestedY*2+t.Space.Rel.Atomic+4)
}

func renderRichModelPicker(key string, selected *string, opts []richModelOption, placeholder string, onSelect func(string)) {
	t := design.TokensOf()
	ph := cmp.Or(strings.TrimSpace(placeholder), tr("common.model_picker.placeholder"))
	selSig := bindSignal(selected, true, onSelect)
	open, query, reopen := activeWindowHub().bindSelectState(safeCurrentContext(), richModelPickerStateKey{key, selected})
	resolveOpt := func(v string) *richModelOption {
		for i := range opts {
			if opts[i].Value == v {
				return &opts[i]
			}
		}
		return nil
	}

	minTrigH := richModelPickerTriggerHeight(t)
	trigger := ui.ButtonBase().Role(ui.RolePopUpButton).Style(fillMin0, s.Align(s.Center), s.Justify(s.Start)).
		Disabled(len(opts) == 0).Label(ph).Expanded(open.Get).
		Value(func() string {
			if cur := resolveOpt(selSig.Get()); cur != nil {
				return cmp.Or(cur.DisplayName, cur.Value)
			}
			return ph
		})
	emitIf(key != "", func() { trigger.Key(key) })
	guardElementPress(trigger)
	styleSelectTriggerButton(trigger, open, minTrigH)
	trigger.OnClick(func() { open.Set(!open.Peek()) }).OnKey(func(k ui.KeyEvent) bool {
		if k.Mods == 0 && (k.Key == ui.KeyDown || k.Key == ui.KeyUp) && !open.Peek() {
			open.Set(true)
			return true
		}
		return false
	})
	trigger.Children(func() {
		ui.Dynamic(func() {
			cur := resolveOpt(selSig.Get())
			if cur == nil {
				txtOf(ph, t.Type.Body, t.Color.FgSecondary, growMin0, s.SingleLine(true))
				return
			}
			renderRichModelSummaryLines(trigger, *cur, 16, true, false, false)
		})
	})

	listKey := "rich-model-list-" + cmp.Or(key, ph)
	dismissGetterOnParentScroll(open.Get, func() { open.Set(false) })
	ui.Watch(open.Get, func(isOpen, _ bool) {
		resetMenuVerticalFadeScroll(listKey)
		if !isOpen {
			reopen = false
			emitIf(query.Peek() != "", func() { query.Set("") })
		}
	})
	ui.Watch(query.Get, func(_, _ string) { resetMenuVerticalFadeScroll(listKey) })

	var activePanel ui.Element
	ui.PopoverBase(trigger, open, func(panel ui.Element) {
		dark, hc := ui.Current().Theme().Dark, currentPreferences().HighContrast
		panel.Lang(uiLang()).Role(ui.RoleListBox).Label(ph).Style(
			s.Direction(s.Vertical), s.Padding(t.Space.Inset.ControlY), s.Background(t.Color.Elevated), s.Radius(t.Radius.Surface),
			border1(pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)), design.FloatingMenuShadow(dark, hc),
			s.TextColor(t.Color.FgPrimary), selectPopupWidthAttrs(trigger, 260, 420),
		)
		bindPopupPanelLifecycle(panel, &activePanel, reopen, 260, func() {
			var visEls []ui.Element
			var visVals []string
			var searchIn ui.Element
			closeToTrigger := func() { open.Set(false); trigger.Focus() }
			selectVal := func(v string) {
				changed := selSig.Peek() != v
				emitIf(changed, func() { selSig.Set(v) })
				emitIf(onSelect != nil && (selected == nil || !changed), func() { onSelect(v) })
				closeToTrigger()
			}
			focusAt := func(idx int) {
				emitIf(idx >= 0 && idx < len(visEls) && visEls[idx].Valid(), func() { visEls[idx].Focus() })
			}
			searchPH := tr("common.model_picker.search_placeholder")
			searchIn = popoverSearchInput("rich-model-search-"+cmp.Or(key, ph), query, searchPH, ph+" · "+searchPH,
				func() { focusAt(0) }, func() { focusAt(len(visEls) - 1) },
				func() { emitIf(len(visVals) > 0, func() { selectVal(visVals[0]) }) }, closeToTrigger)
			boxOf(func() { cardDivider() }, wFill, s.Padding(0, 0, t.Space.Inset.ControlY, 0))
			emitIf(reopen, func() { searchIn.Focus() })

			itemRad := design.ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
			menuVerticalFadeScroll(listKey, 320, ph, func() {
				ui.Dynamic(func() {
					q, curSel := query.Get(), selSig.Get()
					visEls, visVals = visEls[:0], visVals[:0]
					var runnable, constrained []richModelOption
					for _, opt := range opts {
						title := cmp.Or(opt.DisplayName, opt.Value)
						if !selectQueryMatches(q, title, opt.Value, opt.Family, opt.Quant, opt.Engine, opt.Tag, opt.Detail) {
							continue
						}
						if richModelOptionRunnableNow(opt) {
							runnable = append(runnable, opt)
						} else {
							constrained = append(constrained, opt)
						}
					}
					if len(runnable)+len(constrained) == 0 {
						studioSelectNoMatch(q, len(opts))
						return
					}
					renderGroup := func(headerKey string, group []richModelOption) {
						if len(group) == 0 {
							return
						}
						boxOf(func() {
							txtOf(trf(headerKey, "count", len(group)), t.Type.ShellLabel, t.Color.FgTertiary, s.FontWeight(600), tnumSingle)
						}, wFill, noShrink, s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY))
						for _, opt := range group {
							o, active, optIdx := opt, opt.Value == curSel, len(visEls)
							title := cmp.Or(o.DisplayName, o.Value)
							item := ui.ButtonBase().Role(ui.RoleOption).Label(title).Checked(active).Style(
								fillMin0, noShrink, s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), s.Radius(itemRad),
								s.Align(s.Center), s.Justify(s.Start), s.TextColor(t.Color.FgPrimary),
								s.Background(pick(active, t.Color.AccentSelection, s.Transparent)),
								s.Hover(s.Background(pick(active, t.Color.AccentSelection, t.Color.SurfaceHover))),
								s.Focused(s.Background(pick(active, t.Color.AccentSelection, t.Color.SurfaceHover))),
								s.Pressed(s.Background(t.Color.SurfacePressed)),
							)
							guardElementPress(item)
							item.OnClick(func() { selectVal(o.Value) }).OnKey(func(k ui.KeyEvent) bool {
								if k.Mods != 0 {
									return false
								}
								switch k.Key {
								case ui.KeyDown:
									focusAt(min(len(visEls)-1, optIdx+1))
									return true
								case ui.KeyUp:
									if optIdx == 0 && searchIn.Valid() {
										searchIn.Focus()
									} else {
										focusAt(optIdx - 1)
									}
									return true
								case ui.KeyEscape:
									closeToTrigger()
									return true
								case ui.KeyTab:
									open.Set(false)
								}
								return false
							})
							item.Children(func() { renderRichModelSummaryLines(item, o, 15, active, true, true) })
							visEls, visVals = append(visEls, item), append(visVals, o.Value)
						}
					}
					renderGroup("common.model_picker.group_runnable", runnable)
					emitIf(len(runnable) > 0 && len(constrained) > 0, func() {
						boxOf(func() { cardDivider() }, wFill, s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY))
					})
					renderGroup("common.model_picker.group_constrained", constrained)
				})
			})
		})
	}, ui.Placement{Offset: t.Space.Rel.Atomic, EdgeMargin: t.Space.Rel.Group, SwallowOutside: true})

	ui.OnCleanup(func() { emitIf(open.Peek() && activePanel.Valid(), func() { activePanel.Style(ui.Animate(nil)) }) })
}
