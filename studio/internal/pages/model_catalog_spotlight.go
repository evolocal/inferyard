package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

func findCatalogFamily(families []inferyard.ModelCatalogFamily, id string) (inferyard.ModelCatalogFamily, bool) {
	for _, f := range families {
		if f.ID == id {
			return f, true
		}
	}
	return inferyard.ModelCatalogFamily{}, false
}

func (s *viewState) renderOverviewModelSpotlight(isRemote bool, node core.NodeSnapshot) {
	opts := s.modelsCatalogOpts(isRemote, node)
	opts.showBrowseAll = true
	snap := s.launchableSpotlight(s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON))
	s.renderCatalogSpotlight(snap, opts)
}

func (s *viewState) isCatalogSpotlightPending(opts unifiedCatalogOpts) bool {
	st := s.ensureModelCatalogUI()
	if st.loadingHashes[opts.nodeKey] != "" {
		return true
	}
	if opts.isRemote {
		return opts.remoteNode.Online && s.nodeChecking(opts.nodeKey)
	}
	return s.device.Refreshing
}

func renderCatalogSpotlightSkeleton(opts unifiedCatalogOpts) {
	t := design.TokensOf()
	bar := func(w, h float32) {
		ui.Box().Style(style.Width(w), style.Height(h), style.Radius(t.Radius.XS), style.Background(t.Color.Sunken))
	}
	if !opts.hideHeading || opts.showBrowseAll {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(t.Control.SM), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
			bar(180, 18)
			if opts.showBrowseAll {
				bar(96, 20)
			}
		})
	}
	design.ApplyMaterial(ui.Column().Key("spot-skeleton-primary-"+opts.nodeKey).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(230), style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
			bar(160, 14)
			bar(84, 22)
		})
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Children(func() {
			ui.Box().Style(style.Width(42), style.Height(42), style.NoShrink(true), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken))
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				bar(200, 18)
				bar(140, 13)
			})
		})
		bar(240, 13)
		ui.Box().Style(style.Width(style.Fill), style.Height(54), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken))
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
			bar(160, 14)
			bar(128, t.Control.MD)
		})
	})
	sideRowH := max(float32(50), singleLineTextHeight(t.Type.Body)+captionLineHeight()+t.Space.Rel.Tight*2+2)
	design.ApplyMaterial(ui.Column().Key("spot-skeleton-sides-"+opts.nodeKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)), design.MaterialCard).Children(func() {
		for i := range 3 {
			if i > 0 {
				cardDivider()
			}
			ui.Row().Key(fmt.Sprintf("spot-skeleton-side-%s-%d", opts.nodeKey, i)).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(sideRowH), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Card.PaddingX)).Children(func() {
				ui.Box().Style(style.Width(28), style.Height(28), style.NoShrink(true), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken))
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					bar(140, 14)
					bar(180, 11)
				})
				bar(96, 13)
				bar(56, 13)
			})
		}
	})
}

func renderCatalogGridSkeleton(opts unifiedCatalogOpts) {
	t := design.TokensOf()
	bar := func(w, h float32) {
		ui.Box().Style(style.Width(w), style.Height(h), style.Radius(t.Radius.XS), style.Background(t.Color.Sunken))
	}
	cols := modelCardGridColumns(6)
	vStack(t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(t.Control.MD), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				bar(150, 20)
				bar(72, 24)
				bar(72, 24)
			})
			bar(200, t.Control.MD)
		})
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(t.Control.MD), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			bar(240, t.Control.MD)
			bar(140, t.Control.MD)
		})
		ui.Box().Key("catalog-skeleton-grid-"+opts.nodeKey).Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
			for i := range cols * 2 {
				design.ApplyMaterial(ui.Column().Key(fmt.Sprintf("catalog-skeleton-card-%s-%d", opts.nodeKey, i)).
					Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(230), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
						ui.Box().Style(style.Width(32), style.Height(32), style.NoShrink(true), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken))
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
							bar(150, 16)
							bar(120, 14)
						})
					})
					bar(200, 14)
					ui.Box().Style(style.Width(style.Fill), style.Height(52), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken))
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
						bar(76, 24)
						bar(88, 28)
					})
				})
			}
		})
	}).Key("catalog-grid-skeleton-" + opts.nodeKey)
}

func (s *viewState) renderCatalogSpotlightHeader(opts unifiedCatalogOpts) {
	if opts.hideHeading && !opts.showBrowseAll {
		return
	}
	t := design.TokensOf()
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(t.Space.Rel.Tight)).Children(func() {
		if !opts.hideHeading {
			heading(trf("models.catalog.spot.heading", "target", opts.targetLabel), 2).Style(style.Grow(1), style.MinWidth(0))
		} else {
			ui.Box().Style(style.Grow(1))
		}
		if opts.showBrowseAll {
			inlineButton(design.ButtonGhost, tr("models.catalog.browse_all")+" →").Style(style.NoShrink(true)).OnClick(func() {
				s.browseModels("all", "")
				s.notify()
			})
		}
	})
}

func (s *viewState) renderCatalogSpotlight(snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	var primaryFam inferyard.ModelCatalogFamily
	hasPrimary := false
	if snap.Spotlight.Primary != nil {
		primaryFam, hasPrimary = findCatalogFamily(snap.Families, snap.Spotlight.Primary.FamilyID)
	}
	pending := !hasPrimary && s.isCatalogSpotlightPending(opts)
	t, prefix := design.TokensOf(), cmp.Or(opts.keyPrefix, "overview")
	collapseReveal(prefix+"-spotlight-"+opts.nodeKey, hasPrimary || pending, t.Space.Rel.Tight, func() {
		ui.Column().Key(prefix+"-spotlight-body-"+opts.nodeKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), sizeHeightTransition()).Children(func() {
			if !hasPrimary {
				renderCatalogSpotlightSkeleton(opts)
				return
			}
			s.renderCatalogSpotlightHeader(opts)
			s.renderCatalogSpotlightPrimary(primaryFam, opts)
			if len(snap.Spotlight.SidePicks) > 0 {
				s.renderCatalogSpotlightSidePicks(snap, opts)
			}
		})
	})
}

func (s *viewState) renderCatalogSpotlightPrimaryHeader(fam inferyard.ModelCatalogFamily, plan catalogLaunch, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	hCenter(t.Space.Rel.Atomic, func() {
		design.Icon(remixicon.Star).Style(style.Width(16), style.Height(16), style.TextColor(design.StateScale(design.StateInfo).Fg))
		ui.Text(tr(pick(s.catalogEngineFilterActive(), "models.catalog.spot.engine_badge", "models.catalog.spot.primary_badge"))).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(design.StateScale(design.StateInfo).Fg), style.MinWidth(0))
		ui.Box().Style(style.Grow(1))
		label := trf("models.catalog.variants_count", "count", len(fam.Variants))
		sizedIconLabelButton(design.ButtonGhost, design.SizeSM, buttonIconTrailing, remixicon.ChevronRight, label).
			Label(trf("models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants))).OnClick(func() {
			s.openModelFamilyDrawer(opts.nodeKey, fam.ID, fam.BestVariant.ID)
			s.notify()
		})
	}).Style(style.Width(style.Fill))
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Children(func() {
		modelIconBox(fam.Title, 42, t.Radius.Control)
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			truncTextMiddle(fam.Title, t.Type.PageTitle, 700, t.Color.FgPrimary, false)
			hWrapCenter(t.Space.Rel.Tight, func() {
				secondaryCaption(fam.BestVariant.Quantization)
				renderBrandEngineIcon(plan.opt.Engine, 16, t.Color.FgSecondary)
				ui.Text(plan.engineLabel()).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgSecondary))
				if plan.fit.Level == "tight" || plan.fit.Level == "hybrid" || plan.fit.Level == "incompatible" {
					smBadge(catalogFitLabel(plan.fit.Level), catalogFitStateKind(plan.fit.Level), badgeSoft)
				}
			}).Style(style.Width(style.Fill))
		})
	})
}

func catalogSpeedAtContext(v inferyard.ModelCatalogVariant) bool {
	ev := v.Evidence
	if ev == nil || ev.SpeedTPS == nil {
		return false
	}
	if ev.ContextSize == nil {
		return v.RecommendedContext < catalog.LongContext
	}
	return v.RecommendedContext <= 0 || *ev.ContextSize == v.RecommendedContext
}

func compactCatalogSpeed(v inferyard.ModelCatalogVariant) string {
	if !catalogSpeedAtContext(v) {
		return tr("models.catalog.unmeasured")
	}
	if v.ReferenceOnly {
		return trf("models.catalog.metric.reference_rate", "rate", fmt.Sprintf("%.1f", *v.Evidence.SpeedTPS))
	}
	return fmt.Sprintf("%.1f tok/s", *v.Evidence.SpeedTPS)
}

func catalogSpeedMetric(v inferyard.ModelCatalogVariant, local float64) (string, string) {
	if local > 0 {
		return fmt.Sprintf("%.1f tok/s", local), tr("models.catalog.metric.local_speed")
	}
	if !catalogSpeedAtContext(v) {
		return tr("models.catalog.unmeasured"), tr("models.catalog.metric.speed")
	}
	key := "models.catalog.metric.speed"
	if v.ReferenceOnly {
		key = "models.catalog.metric.reference_speed"
	} else if metric := v.Evidence.SpeedMetric; metric != nil {
		switch *metric {
		case "decode_tps":
			key = "models.catalog.metric.decode"
		case "output_tps":
			key = "models.catalog.metric.output"
		}
	}
	return fmt.Sprintf("%.1f tok/s", *v.Evidence.SpeedTPS), tr(key)
}

func renderCatalogSpotlightMetrics(v inferyard.ModelCatalogVariant, localSpeed float64) {
	t := design.TokensOf()
	scoreVal := tr("models.catalog.unmeasured")
	suite := "zh-core"
	if v.Evidence != nil && v.Evidence.Suite != "" {
		suite = v.Evidence.Suite
	}
	if v.Evidence != nil && v.Evidence.Passed != nil && v.Evidence.Total != nil {
		scoreVal = fmt.Sprintf("%d/%d", *v.Evidence.Passed, *v.Evidence.Total)
	}
	tpsVal, tpsLabel := catalogSpeedMetric(v, localSpeed)
	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
		row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Start), style.Gap(t.Space.Rel.Section))
		rowFallback := max(float32(180), estimatedContentWidth()-t.Space.Rel.Group*2-2)
		if compactForWidth(containerWidth(row, rowFallback), 420) {
			row.Style(style.Gap(t.Space.Rel.Tight))
		}
		row.Children(func() {
			renderCatalogSpotMetric(scoreVal, trf("models.catalog.metric.score", "suite", suite))
			renderCatalogSpotMetric(tpsVal, tpsLabel)
			renderCatalogSpotMetric(catalogHumanSize(v.DownloadBytes), tr("models.catalog.metric.size"))
			ui.Column().Style(style.Grow(2), style.MinWidth(182), style.MaxWidth(style.Percent(100)), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				if v.Fit.MemUsedBytes > 0 && v.Fit.MemCapBytes > 0 {
					secondaryCaption(tr("models.catalog.spot.memory")).Style(style.FontSize(t.Type.ShellLabel), style.MinHeight(shellLabelLineHeight()))
				} else {
					ui.Box().Style(style.Width(style.Fill), style.MinHeight(shellLabelLineHeight()))
				}
				renderCatalogMemoryBar(v.Fit)
			})
		})
	})
}

func (s *viewState) renderCatalogSpotlightPrimary(fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	plan := s.catalogLaunchFor(fam, fam.BestVariant)
	v := plan.variant
	v.Fit = plan.fit
	modelCardShellLabeled("spot-primary-card-"+opts.nodeKey, fam.Title, true, func() {
		s.renderCatalogSpotlightPrimaryHeader(fam, plan, opts)
		secondaryCaption(catalogLaunchReason(plan)).Style(style.FontFeatures("tnum"))
		renderCatalogSpotlightMetrics(v, plan.localSpeed)
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(t.Space.Rel.Tight)).Children(func() {
			renderCatalogSteps(plan)
			s.renderCatalogNextAction(fam, v, opts, plan)
		})
	})
}

func spotlightCompactSizeColWidth(t design.Tokens) float32 {
	return tabularSampleWidth("999.99 MiB", t.Type.Caption, 400)
}

func (s *viewState) renderCatalogSpotlightSidePicks(snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	refSample := trf("models.catalog.metric.reference_rate", "rate", "199.9")
	speedColW := max(
		tabularSampleWidth(refSample, t.Type.Caption, 400),
		max(tabularSampleWidth("199.9 tok/s", t.Type.Caption, 400), tabularSampleWidth(tr("models.catalog.unmeasured"), t.Type.Caption, 400)),
	)
	sizeColW := spotlightCompactSizeColWidth(t)
	ui.Column().Key("spot-sides-"+opts.nodeKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Radius(t.Radius.Surface), style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault)).Children(func() {
		first := true
		for _, sp := range snap.Spotlight.SidePicks {
			fam, found := findCatalogFamily(snap.Families, sp.FamilyID)
			if !found {
				continue
			}
			if !first {
				cardDivider()
			}
			first = false
			v := fam.BestVariant
			role := tr("models.catalog.spot." + sp.Role)
			row := ui.Row().Key("spot-side-"+opts.nodeKey+"-"+fam.ID).Style(
				style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight),
				style.Padding(t.Space.Inset.NestedY, t.Card.PaddingX), style.Radius(t.Radius.Inset),
				style.Hover(style.Background(t.Color.SurfaceHover)),
			).Role(ui.RoleButton).Focusable().Label(role + " " + fam.Title)
			row.Children(func() {
				modelIconBox(fam.Title, 28, t.Radius.Control)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					truncTextMiddleNoFocus(fam.Title, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.Width(style.Fill))
					variant := strings.Join(nonEmptyStrings(v.Quantization, starterEngineLabel(core.CatalogVariantEngineFamily(v))), " / ")
					hCenter(t.Space.Rel.Tight, func() {
						secondaryCaption(role).Style(style.NoShrink(true))
						truncTextNoFocus(variant, t.Type.Caption, 400, t.Color.FgTertiary, false).Style(style.Grow(1))
					}).Style(style.Width(style.Fill), style.MinWidth(0))
				})
				ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
					ui.Box().Style(style.Width(speedColW), style.NoShrink(true), style.Align(style.End)).Children(func() {
						if ev := v.Evidence; ev != nil && ev.SpeedTPS != nil {
							captionNum(compactCatalogSpeed(v)).Style(style.SingleLine(true))
						} else {
							tertiaryCaption("—").Style(style.SingleLine(true))
						}
					})
					ui.Box().Style(style.Width(sizeColW), style.NoShrink(true), style.Align(style.End)).Children(func() {
						captionNum(catalogHumanSize(v.DownloadBytes)).Style(style.SingleLine(true))
					})
				})
				design.Icon(remixicon.ChevronRight).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgSecondary))
			})
			row.OnClick(func() {
				s.openModelFamilyDrawer(opts.nodeKey, fam.ID, v.ID)
				s.notify()
			})
		}
	})
}

func splitSpotMetricValueUnit(raw string) (val, unit string) {
	trimmed := strings.TrimSpace(raw)
	for _, suffix := range []string{" tok/s", " GiB", " MiB", " KiB", " TiB", " TB", " GB", " MB", " KB"} {
		if strings.HasSuffix(trimmed, suffix) {
			if head := strings.TrimSpace(strings.TrimSuffix(trimmed, suffix)); head != "" {
				return head, strings.TrimSpace(suffix)
			}
		}
	}
	return trimmed, ""
}

func renderCatalogSpotMetric(value, label string) {
	t := design.TokensOf()
	val, unit := splitSpotMetricValueUnit(value)
	ui.Column().Style(style.Align(style.Start), style.Grow(1), style.MinWidth(92), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		secondaryCaption(label).Style(style.FontSize(t.Type.ShellLabel), style.MinHeight(shellLabelLineHeight()), style.SingleLine(true))
		ui.Row().Style(style.MinWidth(0), style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Label(value).Children(func() {
			ui.Text(val).Style(style.FontSize(t.Type.CardTitle), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
			if unit != "" {
				ui.Text(unit).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.NoShrink(true), style.SingleLine(true))
			}
		})
	})
}
