package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

func renderCatalogFilterChip(key, lbl string, active, tabular bool, onClick func()) {
	t := design.TokensOf()
	chip := ui.Row().Key(key).Style(style.Align(style.Center), style.MinHeight(t.Control.XS), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact), style.Radius(t.Radius.Control)).Role(ui.RoleButton).Focusable().Label(lbl)
	chip.Checked(active)
	applySweepSelectableStyle(chip, active, t.Color.BorderStrong, t.Color.BorderDefault)
	chip.Children(func() {
		fg := pick(active, design.StateScale(design.StateActive).Fg, t.Color.FgSecondary)
		ui.Box().Style(style.MinWidth(boldStableWidth(lbl, t.Type.Caption)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			truncText(lbl, t.Type.Caption, pick(active, 600, 500), fg, tabular)
		})
	})
	chip.OnClick(onClick)
}

func (s *viewState) renderCatalogCurationPills(st *modelCatalogUIState) {
	t := design.TokensOf()
	items := []struct{ id, key string }{
		{"all", "models.catalog.curation.all"},
		{"verified", "models.catalog.curation.verified"},
		{"pending", "models.catalog.curation.pending"},
	}
	hShrink(t.Space.Rel.Atomic, func() {
		for _, it := range items {
			renderCatalogFilterChip("cat-cur-"+it.id, tr(it.key), st.curationFilter == it.id, it.id != "all", func() {
				st.curationFilter = it.id
				s.modelLibrary.catalogPage = 0
				s.notify()
			})
		}
	}).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)))
}

func (s *viewState) renderCatalogIntentChips(st *modelCatalogUIState) {
	t := design.TokensOf()
	intents := []struct{ id, key string }{
		{"all", "models.catalog.intent.all"},
		{"balanced", "models.catalog.intent.balanced"},
		{"coding", "models.catalog.intent.coding"},
		{"fast", "models.catalog.intent.fast"},
		{"quality", "models.catalog.intent.quality"},
		{"long_context", "models.catalog.intent.long_context"},
	}
	hWrapCenter(t.Space.Rel.Atomic, func() {
		for _, it := range intents {
			renderCatalogFilterChip("cat-intent-"+it.id, tr(it.key), st.intentFilter == it.id, false, func() {
				st.intentFilter = it.id
				s.modelLibrary.catalogPage = 0
				s.notify()
			})
		}
	}).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)))
}

var catalogEngineFilterOrder = []string{"mlx-lm", "omlx", "llama-cpp", "polystrata", "strata", "ninfer", "vllm"}

func catalogEngineSelectWidth() float32 {
	t := design.TokensOf()
	labels := []string{tr("models.catalog.engine.all")}
	for _, family := range catalogEngineFilterOrder {
		labels = append(labels, engineFamilyTitle(family, family))
	}
	var maxOptW float32
	for _, lbl := range labels {
		if w := cachedMeasureTextWidth(lbl, t.Type.Body, 0, false); w > maxOptW {
			maxOptW = w
		}
	}
	return min(float32(180), max(float32(132), float32(math.Ceil(float64(maxOptW)))+48+14+t.Space.Rel.Tight))
}

func (s *viewState) catalogEngineFilterFamilies(nodeKey string, snap inferyard.ModelCatalogSnapshot, active string) []string {
	out := make([]string, 0, len(catalogEngineFilterOrder))
	for _, family := range catalogEngineFilterOrder {
		if family == active || len(snap.Families) == 0 || s.cachedSupportedModelsCount(nodeKey, snap, family, "") > 0 {
			out = append(out, family)
		}
	}
	return out
}

func (s *viewState) renderCatalogEngineSelect(st *modelCatalogUIState, nodeKey string, snap inferyard.ModelCatalogSnapshot) {
	t := design.TokensOf()
	opts := []richSelectOption[string]{{Value: "all", Label: tr("models.catalog.engine.all"), Leading: func() {
		design.Icon(remixicon.Cpu).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgSecondary))
	}}}
	for _, family := range s.catalogEngineFilterFamilies(nodeKey, snap, st.engineFilter) {
		opts = append(opts, richSelectOption[string]{Value: family, Label: engineFamilyTitle(family, family), Leading: func() {
			renderBrandEngineIcon(family, 14, t.Color.FgPrimary)
		}})
	}
	ui.Box().Style(style.Width(catalogEngineSelectWidth()), style.MaxWidth(style.Percent(100)), style.NoShrink(true)).Children(func() {
		bindSignal(&st.engineFilter, true, func(string) {
			st.engineName, st.batchPlanOpen, s.modelLibrary.catalogPage = "", false, 0
		})
		renderStudioSelect(studioSelectSpec[string]{
			Key: "catalog-engine-select", Name: tr("models.catalog.engine.label"),
			Selected: &st.engineFilter, Options: opts, MinPopupW: 160, Rich: true,
		})
	})
}

func renderCatalogFamilyVariantWell(v inferyard.ModelCatalogVariant) {
	t := design.TokensOf()
	detail := currentTheme().Rem(.86)
	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				truncTextMiddleNoFocus(v.Quantization, t.Type.Caption, 600, t.Color.FgPrimary, false).Style(style.Width(style.Fill))
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
					ui.Text(starterEngineLabel(core.CatalogVariantEngineFamily(v))).Style(style.FontSize(detail), style.FontWeight(500), style.TextColor(t.Color.FgSecondary), style.NoShrink(true), style.SingleLine(true))
					mutedNum(catalogHumanSize(v.DownloadBytes)).Style(style.FontSize(detail), style.NoShrink(true), style.SingleLine(true))
					truncTextMiddleNoFocus(catalogFitReasonText(v.Fit), detail, 400, t.Color.FgTertiary, false).Style(style.Grow(1), style.MinWidth(0))
				})
			})
			ui.Column().Style(style.Align(style.End), style.NoShrink(true), style.Gap(t.Space.Rel.Atomic), style.MinHeight(captionLineHeight()*2)).Children(func() {
				if v.Evidence != nil && v.Evidence.Passed != nil && v.Evidence.Total != nil {
					truncTextNoFocus(fmt.Sprintf("%d/%d", *v.Evidence.Passed, *v.Evidence.Total), t.Type.Caption, 600, t.Color.FgPrimary, true)
					if v.Evidence.SpeedTPS != nil {
						mutedNum(compactCatalogSpeed(v)).Style(style.FontSize(detail), style.SingleLine(true))
					}
				} else {
					secondaryCaption(tr("models.catalog.unmeasured")).Style(style.SingleLine(true))
					tertiaryCaption("—").Style(style.SingleLine(true))
				}
			})
		})
	})
}

func (s *viewState) renderCatalogFamilyCard(fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	locale := design.ContextLocale()
	v := fam.BestVariant
	v.Fit = s.catalogLaunchFor(fam, v).fit
	bestEntry := core.CatalogEntryFromVariant(fam, v, locale)
	sourcePref := "huggingface"
	if opts.source != nil && strings.TrimSpace(*opts.source) != "" {
		sourcePref = *opts.source
	}
	links := modelCatalogHomepages(bestEntry, sourcePref)
	isSelected := s.modelCatalog.drawerOpen && s.modelCatalog.drawerFamilyID == fam.ID
	cardPrefix := cmp.Or(opts.keyPrefix, "cat")
	fitBadgeW := catalogFitBadgeMinWidth()
	openDrawer := func() {
		s.openModelFamilyDrawer(opts.nodeKey, fam.ID, v.ID)
		s.notify()
	}

	card := modelCardShellLabeled(cardPrefix+"-fam-"+opts.nodeKey+"-"+fam.ID, fam.Title, isSelected, func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
			modelIconBox(fam.Title, 32, t.Radius.Control)
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(t.Control.SM), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					truncTextMiddleNoFocus(fam.Title, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.Grow(1))
					if len(links) > 0 {
						ui.Box().Style(style.NoShrink(true)).OnClick(func() {}).Children(func() {
							s.modelCardHomepageButtons(modelCatalogTitle(bestEntry), links)
						})
					}
				})
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(badgeRowMinHeight()), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					renderCatalogCurationBadge(fam.CurationTier)
					inlineBadge(catalogFitLabel(v.Fit.Level), catalogFitStateKind(v.Fit.Level), badgeOptions{Size: design.SizeSM, Style: badgeSoft}).Style(style.MinWidth(fitBadgeW))
					if isHuggingFaceOnlyVariant(v) {
						renderHuggingFaceOnlyBadge()
					}
				})
				metaText := strings.Join(nonEmptyStrings(fam.Publisher, fam.Params, fam.Architecture), " / ")
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(shellLabelLineHeight()), style.Align(style.Center)).Children(func() {
					if metaText != "" {
						truncTextMiddleNoFocus(metaText, currentTheme().Rem(.86), 400, t.Color.FgSecondary, true).Style(style.Grow(1), style.MinWidth(0))
					}
				})
			})
		})

		summaryText := v.Summary.ForLocale(locale)
		if strings.TrimSpace(summaryText) == "" {
			summaryText = fam.Summary.ForLocale(locale)
		}
		secondaryCaption(summaryText).Style(style.MaxLines(2), style.MinHeight(captionLineHeight()*2))
		ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
			renderCatalogMemoryBar(v.Fit)
			renderCatalogFamilyVariantWell(v)
		})

		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			metaParts := nonEmptyStrings(
				trf("models.catalog.variants_count", "count", len(fam.Variants)),
				pick(v.DownloadBytes > 0, catalogHumanSize(v.DownloadBytes), ""),
			)
			ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				truncTextNoFocus(joinParts(metaParts), t.Type.Caption, 500, t.Color.FgSecondary, true).Style(style.MinWidth(0))
				design.Icon(remixicon.ChevronRight).Style(style.Width(13), style.Height(13), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
			})
			ui.Box().Style(style.NoShrink(true)).OnClick(func() {}).Children(func() {
				s.renderCatalogVariantCTA(fam, v, opts, true)
			})
		})
	})
	card.Role(ui.RoleGroup).Focusable().
		Label(trf("models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants))).
		Style(style.Cursor(style.CursorPointer)).
		OnClick(openDrawer)
}

func sliceContainsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func familyMatchesQuery(fam inferyard.ModelCatalogFamily, q, locale string) bool {
	if strings.Contains(strings.ToLower(fam.Title+" "+fam.Publisher+" "+fam.Architecture+" "+fam.Params+" "+fam.Summary.ForLocale(locale)), q) {
		return true
	}
	for _, v := range fam.Variants {
		engine := starterEngineLabel(core.CatalogVariantEngineFamily(v))
		if strings.Contains(strings.ToLower(v.ID+" "+v.Title.ForLocale(locale)+" "+v.Engine+" "+engine+" "+v.Quantization), q) {
			return true
		}
	}
	return false
}
