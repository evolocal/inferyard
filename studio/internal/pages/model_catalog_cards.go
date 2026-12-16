package pages

import (
	"cmp"
	"fmt"
	"math"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

func renderCatalogFilterChip(c *ui.Context, key, lbl string, active, tabular bool) bool {
	t := tokens(c)
	chip := ui.Row(c.Key(key)).AlignItems(ui.Center).MinHeight(t.Control.XS).
		Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact).Radius(t.Radius.Control).Role(ui.RoleButton).Focusable().Label(lbl)
	chip.Checked(active)
	applySweepSelectableStyle(c, chip, active, t.Color.BorderStrong, t.Color.BorderDefault)
	chip.Children(func() {
		fg := pick(active, stateScale(c, stateActive).Fg, t.Color.FgSecondary)
		ui.Box(c).MinWidth(boldStableWidth(c, lbl, t.Type.Caption)).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			truncText(c, lbl, t.Type.Caption, pick(active, 600, 500), fg, tabular)
		})
	})
	return chip.Clicked()
}

func (s *viewState) renderCatalogCurationPills(c *ui.Context, st *modelCatalogUIState) {
	t := tokens(c)
	items := []struct{ id, key string }{
		{"all", "models.catalog.curation.all"},
		{"verified", "models.catalog.curation.verified"},
		{"pending", "models.catalog.curation.pending"},
	}
	hShrink(c, t.Space.Rel.Atomic, func() {
		for _, it := range items {
			if renderCatalogFilterChip(c, "cat-cur-"+it.id, tr(c, it.key), st.curationFilter == it.id, it.id != "all") {
				st.curationFilter = it.id
				s.modelLibrary.catalogPage = 0
			}
		}
	}).MinWidth(0).MaxWidthPercent(100)
}

func (s *viewState) renderCatalogIntentChips(c *ui.Context, st *modelCatalogUIState) {
	t := tokens(c)
	intents := []struct{ id, key string }{
		{"all", "models.catalog.intent.all"},
		{"balanced", "models.catalog.intent.balanced"},
		{"coding", "models.catalog.intent.coding"},
		{"fast", "models.catalog.intent.fast"},
		{"quality", "models.catalog.intent.quality"},
		{"long_context", "models.catalog.intent.long_context"},
	}
	hWrapCenter(c, t.Space.Rel.Atomic, func() {
		for _, it := range intents {
			if renderCatalogFilterChip(c, "cat-intent-"+it.id, tr(c, it.key), st.intentFilter == it.id, false) {
				st.intentFilter = it.id
				s.modelLibrary.catalogPage = 0
			}
		}
	}).MinWidth(0).MaxWidthPercent(100)
}

func catalogEngineSelectWidth(c *ui.Context) float32 {
	t := tokens(c)
	labels := []string{tr(c, "models.catalog.engine.all")}
	for _, family := range []string{"mlx-lm", "omlx", "llama-cpp", "polystrata", "strata", "ninfer", "vllm"} {
		labels = append(labels, engineFamilyTitle(family, family))
	}
	var maxOptW float32
	for _, lbl := range labels {
		if w, _ := c.MeasureText(0, ui.Span{Text: lbl, Size: t.Type.Body}); w > maxOptW {
			maxOptW = w
		}
	}
	return min(float32(180), max(float32(132), float32(math.Ceil(float64(maxOptW)))+48+14+t.Space.Rel.Tight))
}

func (s *viewState) renderCatalogEngineSelect(c *ui.Context, st *modelCatalogUIState) {
	t := tokens(c)
	opts := []richSelectOption[string]{{Value: "all", Label: tr(c, "models.catalog.engine.all"), Leading: func() {
		components.Icon(c, remixicon.Cpu).Size(14, 14).Shrink(0).TextColor(t.Color.FgSecondary)
	}}}
	for _, family := range []string{"mlx-lm", "omlx", "llama-cpp", "polystrata", "strata", "ninfer", "vllm"} {
		opts = append(opts, richSelectOption[string]{Value: family, Label: engineFamilyTitle(family, family), Leading: func() {
			renderBrandEngineIcon(c, family, 14, t.Color.FgPrimary)
		}})
	}
	ui.Box(c).Width(catalogEngineSelectWidth(c)).MaxWidthPercent(100).Shrink(0).Children(func() {
		before := st.engineFilter
		renderStudioSelect(c, studioSelectSpec[string]{
			Key: "catalog-engine-select", Name: tr(c, "models.catalog.engine.label"),
			Selected: &st.engineFilter, Options: opts, MinPopupW: 160, Rich: true,
		})
		if before != st.engineFilter {
			st.engineName, st.batchPlanOpen, s.modelLibrary.catalogPage = "", false, 0
		}
	})
}

func renderCatalogFamilyVariantWell(c *ui.Context, v inferyard.ModelCatalogVariant) {
	t := tokens(c)
	detail := c.Theme().Rem(.86)
	sunkenColumn(c, t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
				truncTextMiddle(c, v.Quantization, t.Type.Caption, 600, t.Color.FgPrimary, false).FillWidth()
				ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
					ui.Text(c, starterEngineLabel(core.CatalogVariantEngineFamily(v))).FontSize(detail).FontWeight(500).TextColor(t.Color.FgSecondary).Shrink(0).SingleLine()
					mutedNum(c, catalogHumanSize(v.DownloadBytes)).FontSize(detail).Shrink(0).SingleLine()
					truncTextMiddle(c, catalogFitReasonText(c, v.Fit), detail, 400, t.Color.FgTertiary, false).Grow(1).MinWidth(0)
				})
			})
			ui.Column(c).AlignItems(ui.End).Shrink(0).Gap(t.Space.Rel.Atomic).MinHeight(captionLineHeight(c) * 2).Children(func() {
				if v.Evidence != nil && v.Evidence.Passed != nil && v.Evidence.Total != nil {
					truncText(c, fmt.Sprintf("%d/%d", *v.Evidence.Passed, *v.Evidence.Total), t.Type.Caption, 600, t.Color.FgPrimary, true)
					if v.Evidence.SpeedTPS != nil {
						mutedNum(c, compactCatalogSpeed(c, v)).FontSize(detail).SingleLine()
					}
				} else {
					secondaryCaption(c, tr(c, "models.catalog.unmeasured")).SingleLine()
					tertiaryCaption(c, "—").SingleLine()
				}
			})
		})
	})
}

func (s *viewState) renderCatalogFamilyCard(c *ui.Context, fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := tokens(c)
	locale := contextLocale(c)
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
	fitBadgeW := catalogFitBadgeMinWidth(c)

	modelCardShellLabeled(c, cardPrefix+"-fam-"+opts.nodeKey+"-"+fam.ID, fam.Title, isSelected, func() {
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Gap(t.Space.Rel.Tight).Children(func() {
			modelIconBox(c, fam.Title, 32, t.Radius.Control)
			ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
				ui.Row(c).FillWidth().MinWidth(0).MinHeight(t.Control.SM).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
					truncTextMiddle(c, fam.Title, t.Type.Body, 600, t.Color.FgPrimary, false).Grow(1)
					s.modelCardHomepageButtons(c, modelCatalogTitle(bestEntry), links)
				})
				ui.Row(c).FillWidth().MinWidth(0).MinHeight(badgeRowMinHeight(c)).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
					renderCatalogCurationBadge(c, fam.CurationTier)
					inlineBadge(c, catalogFitLabel(c, v.Fit.Level), catalogFitStateKind(v.Fit.Level), badgeOptions{Size: sizeSM, Style: badgeSoft}).MinWidth(fitBadgeW)
					if isHuggingFaceOnlyVariant(v) {
						renderHuggingFaceOnlyBadge(c)
					}
				})
				metaText := strings.Join(nonEmptyStrings(fam.Publisher, fam.Params, fam.Architecture), " / ")
				ui.Row(c).FillWidth().MinWidth(0).MinHeight(shellLabelLineHeight(c)).AlignItems(ui.Center).Children(func() {
					if metaText != "" {
						truncTextMiddle(c, metaText, c.Theme().Rem(.86), 400, t.Color.FgSecondary, true).Grow(1).MinWidth(0)
					}
				})
			})
		})

		summaryText := v.Summary.ForLocale(locale)
		if strings.TrimSpace(summaryText) == "" {
			summaryText = fam.Summary.ForLocale(locale)
		}
		sumEl := secondaryCaption(c, summaryText).MaxLines(2).MinHeight(captionLineHeight(c) * 2)
		if summaryText != "" {
			studioTooltipIfTruncated(c, sumEl, summaryText, summaryText, t.Type.Caption, false)
		}
		ui.Column(c).FillWidth().Grow(1).Justify(ui.End).Gap(t.Space.Rel.Tight).Children(func() {
			renderCatalogMemoryBar(c, v.Fit)
			renderCatalogFamilyVariantWell(c, v)
		})

		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			label := trf(c, "models.catalog.variants_count", "count", len(fam.Variants))
			varBtn := sizedIconLabelButton(c, components.ButtonGhost, sizeSM, buttonIconTrailing, remixicon.ChevronRight, label)
			varBtn.AlignSelf(ui.Center).Label(trf(c, "models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants)))
			if varBtn.Clicked() {
				s.openModelFamilyDrawer(opts.nodeKey, fam.ID, v.ID)
			}
			ui.Box(c).Grow(1)
			s.renderCatalogVariantCTA(c, fam, v, opts, true)
		})
	})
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
