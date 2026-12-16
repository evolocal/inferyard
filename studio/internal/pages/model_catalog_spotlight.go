package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) renderOverviewModelSpotlight(c *ui.Context, isRemote bool, node core.NodeSnapshot) {
	opts := s.modelsCatalogOpts(c, isRemote, node)
	opts.showBrowseAll = true
	snap := s.launchableSpotlight(s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON))
	s.renderCatalogSpotlight(c, snap, opts)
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

func renderCatalogSpotlightSkeleton(c *ui.Context, opts unifiedCatalogOpts) {
	t := tokens(c)
	bar := func(w, h float32) {
		ui.Box(c).Width(w).Height(h).Radius(t.Radius.XS).Background(t.Color.Sunken)
	}
	if !opts.hideHeading || opts.showBrowseAll {
		ui.Row(c).FillWidth().MinWidth(0).MinHeight(t.Control.SM).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			bar(180, 18)
			if opts.showBrowseAll {
				bar(96, 20)
			}
		})
	}
	applyMaterial(c, ui.Column(c.Key("spot-skeleton-primary-"+opts.nodeKey)).FillWidth().MinWidth(0).
		MinHeight(230).Gap(t.Space.Rel.Tight).Padding(t.Card.PaddingY, t.Card.PaddingX), materialCard).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			bar(160, 14)
			bar(84, 22)
		})
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Group).Children(func() {
			ui.Box(c).Size(42, 42).Shrink(0).Radius(t.Radius.Control).Background(t.Color.Sunken)
			ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
				bar(200, 18)
				bar(140, 13)
			})
		})
		bar(240, 13)
		ui.Box(c).FillWidth().Height(54).Radius(t.Radius.Control).Background(t.Color.Sunken)
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			bar(160, 14)
			bar(128, t.Control.MD)
		})
	})
	sideRowH := max(float32(50), singleLineTextHeight(c, t.Type.Body)+captionLineHeight(c)+t.Space.Rel.Tight*2+2)
	applyMaterial(c, ui.Column(c.Key("spot-skeleton-sides-"+opts.nodeKey)).FillWidth().MinWidth(0).Gap(0), materialCard).Children(func() {
		for i := range 3 {
			if i > 0 {
				cardDivider(c)
			}
			ui.Row(c.Key(fmt.Sprintf("spot-skeleton-side-%s-%d", opts.nodeKey, i))).FillWidth().MinWidth(0).
				MinHeight(sideRowH).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, t.Card.PaddingX).Children(func() {
				ui.Box(c).Size(28, 28).Shrink(0).Radius(t.Radius.Control).Background(t.Color.Sunken)
				ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
					bar(140, 14)
					bar(180, 11)
				})
				bar(96, 13)
				bar(56, 13)
			})
		}
	})
}

func renderCatalogGridSkeleton(c *ui.Context, opts unifiedCatalogOpts) {
	t := tokens(c)
	bar := func(w, h float32) {
		ui.Box(c).Width(w).Height(h).Radius(t.Radius.XS).Background(t.Color.Sunken)
	}
	cols := modelCardGridColumns(c, 6)
	vStack(c.Key("catalog-skeleton-"+opts.nodeKey), t.Space.Rel.Tight, func() {
		ui.Row(c).FillWidth().MinWidth(0).MinHeight(t.Control.MD).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(t.Space.Rel.Tight).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				bar(150, 20)
				bar(72, 24)
				bar(72, 24)
			})
			bar(200, t.Control.MD)
		})
		ui.Row(c).FillWidth().MinWidth(0).MinHeight(t.Control.MD).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			bar(240, t.Control.MD)
			bar(140, t.Control.MD)
		})
		ui.Grid(c.Key("catalog-skeleton-grid-" + opts.nodeKey)).FillWidth().Columns(cols).Gap(t.Space.Rel.Group).Children(func() {
			for i := range cols * 2 {
				applyMaterial(c, ui.Column(c.Key(fmt.Sprintf("catalog-skeleton-card-%s-%d", opts.nodeKey, i))).
					FillWidth().MinWidth(0).MinHeight(230).Gap(t.Space.Rel.Group).Padding(t.Card.PaddingY, t.Card.PaddingX), materialCard).Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(t.Space.Rel.Tight).Children(func() {
						ui.Box(c).Size(32, 32).Shrink(0).Radius(t.Radius.Control).Background(t.Color.Sunken)
						ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
							bar(150, 16)
							bar(120, 14)
						})
					})
					bar(200, 14)
					ui.Box(c).FillWidth().Height(52).Radius(t.Radius.Control).Background(t.Color.Sunken)
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						bar(76, 24)
						bar(88, 28)
					})
				})
			}
		})
	})
}

func (s *viewState) renderCatalogSpotlightHeader(c *ui.Context, opts unifiedCatalogOpts) {
	if opts.hideHeading && !opts.showBrowseAll {
		return
	}
	t := tokens(c)
	ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(t.Space.Rel.Tight).Children(func() {
		if !opts.hideHeading {
			heading(c, trf(c, "models.catalog.spot.heading", "target", opts.targetLabel), 2).Grow(1).MinWidth(0)
		} else {
			ui.Box(c).Grow(1)
		}
		if opts.showBrowseAll && inlineButton(c, components.ButtonGhost, tr(c, "models.catalog.browse_all")+" →").Shrink(0).Clicked() {
			s.browseModels("all", "")
		}
	})
}

func (s *viewState) renderCatalogSpotlight(c *ui.Context, snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	var primaryFam inferyard.ModelCatalogFamily
	hasPrimary := false
	if snap.Spotlight.Primary != nil {
		primaryFam, hasPrimary = findCatalogFamily(snap.Families, snap.Spotlight.Primary.FamilyID)
	}
	pending := !hasPrimary && s.isCatalogSpotlightPending(opts)
	t, prefix := tokens(c), cmp.Or(opts.keyPrefix, "overview")
	collapseReveal(c, prefix+"-spotlight-"+opts.nodeKey, hasPrimary || pending, t.Space.Rel.Tight, func() {
		ui.Column(c.Key(prefix + "-spotlight-body-" + opts.nodeKey)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Tight).
			Transition(sizeHeightTransition(c)).Children(func() {
			if !hasPrimary {
				renderCatalogSpotlightSkeleton(c, opts)
				return
			}
			s.renderCatalogSpotlightHeader(c, opts)
			s.renderCatalogSpotlightPrimary(c, primaryFam, opts)
			if len(snap.Spotlight.SidePicks) > 0 {
				s.renderCatalogSpotlightSidePicks(c, snap, opts)
			}
		})
	})
}

func (s *viewState) renderCatalogSpotlightPrimaryHeader(c *ui.Context, fam inferyard.ModelCatalogFamily, plan catalogLaunch, opts unifiedCatalogOpts) {
	t := tokens(c)
	hCenter(c, t.Space.Rel.Atomic, func() {
		components.Icon(c, remixicon.Star).Size(16, 16).TextColor(stateScale(c, stateInfo).Fg)
		ui.Text(c, tr(c, pick(s.catalogEngineFilterActive(), "models.catalog.spot.engine_badge", "models.catalog.spot.primary_badge"))).FontSize(t.Type.Caption).FontWeight(600).TextColor(stateScale(c, stateInfo).Fg).MinWidth(0)
		ui.Box(c).Grow(1)
		label := trf(c, "models.catalog.variants_count", "count", len(fam.Variants))
		if sizedIconLabelButton(c, components.ButtonGhost, sizeSM, buttonIconTrailing, remixicon.ChevronRight, label).
			Label(trf(c, "models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants))).Clicked() {
			s.openModelFamilyDrawer(opts.nodeKey, fam.ID, fam.BestVariant.ID)
		}
	}).FillWidth()
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Group).Children(func() {
		modelIconBox(c, fam.Title, 42, t.Radius.Control)
		ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
			truncTextMiddle(c, fam.Title, t.Type.PageTitle, 700, t.Color.FgPrimary, false)
			hWrapCenter(c, t.Space.Rel.Tight, func() {
				secondaryCaption(c, fam.BestVariant.Quantization)
				renderBrandEngineIcon(c, plan.opt.Engine, 16, t.Color.FgSecondary)
				ui.Text(c, plan.engineLabel()).FontSize(t.Type.Caption).FontWeight(600).TextColor(t.Color.FgSecondary)
				if plan.fit.Level == "tight" || plan.fit.Level == "hybrid" || plan.fit.Level == "incompatible" {
					smBadge(c, catalogFitLabel(c, plan.fit.Level), catalogFitStateKind(plan.fit.Level), badgeSoft)
				}
			}).FillWidth()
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

func compactCatalogSpeed(c *ui.Context, v inferyard.ModelCatalogVariant) string {
	if !catalogSpeedAtContext(v) {
		return tr(c, "models.catalog.unmeasured")
	}
	if v.ReferenceOnly {
		return trf(c, "models.catalog.metric.reference_rate", "rate", fmt.Sprintf("%.1f", *v.Evidence.SpeedTPS))
	}
	return fmt.Sprintf("%.1f tok/s", *v.Evidence.SpeedTPS)
}

func catalogSpeedMetric(c *ui.Context, v inferyard.ModelCatalogVariant, local float64) (string, string) {
	if local > 0 {
		return fmt.Sprintf("%.1f tok/s", local), tr(c, "models.catalog.metric.local_speed")
	}
	if !catalogSpeedAtContext(v) {
		return tr(c, "models.catalog.unmeasured"), tr(c, "models.catalog.metric.speed")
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
	return fmt.Sprintf("%.1f tok/s", *v.Evidence.SpeedTPS), tr(c, key)
}

func renderCatalogSpotlightMetrics(c *ui.Context, v inferyard.ModelCatalogVariant, localSpeed float64) {
	t := tokens(c)
	scoreVal := tr(c, "models.catalog.unmeasured")
	suite := "zh-core"
	if v.Evidence != nil && v.Evidence.Suite != "" {
		suite = v.Evidence.Suite
	}
	if v.Evidence != nil && v.Evidence.Passed != nil && v.Evidence.Total != nil {
		scoreVal = fmt.Sprintf("%d/%d", *v.Evidence.Passed, *v.Evidence.Total)
	}
	tpsVal, tpsLabel := catalogSpeedMetric(c, v, localSpeed)
	sunkenColumn(c, t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
		row := ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Section)
		rowFallback := max(float32(180), estimatedContentWidth(c)-t.Space.Rel.Group*2-2)
		if compactForWidth(c, containerWidth(c, row, rowFallback), 420) {
			row.Gap(t.Space.Rel.Tight)
		}
		row.Children(func() {
			renderCatalogSpotMetric(c, scoreVal, trf(c, "models.catalog.metric.score", "suite", suite))
			renderCatalogSpotMetric(c, tpsVal, tpsLabel)
			renderCatalogSpotMetric(c, catalogHumanSize(v.DownloadBytes), tr(c, "models.catalog.metric.size"))
			ui.Column(c).Grow(2).MinWidth(182).MaxWidthPercent(100).Gap(t.Space.Rel.Atomic).Children(func() {
				if v.Fit.MemUsedBytes > 0 && v.Fit.MemCapBytes > 0 {
					secondaryCaption(c, tr(c, "models.catalog.spot.memory")).FontSize(t.Type.ShellLabel).MinHeight(shellLabelLineHeight(c))
				} else {
					ui.Box(c).FillWidth().MinHeight(shellLabelLineHeight(c))
				}
				renderCatalogMemoryBar(c, v.Fit)
			})
		})
	})
}

func (s *viewState) renderCatalogSpotlightPrimary(c *ui.Context, fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t := tokens(c)
	plan := s.catalogLaunchFor(fam, fam.BestVariant)
	v := plan.variant
	v.Fit = plan.fit
	modelCardShellLabeled(c, "spot-primary-card-"+opts.nodeKey, fam.Title, true, func() {
		s.renderCatalogSpotlightPrimaryHeader(c, fam, plan, opts)
		secondaryCaption(c, catalogLaunchReason(c, plan)).FontFeatures("tnum")
		renderCatalogSpotlightMetrics(c, v, plan.localSpeed)
		ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(t.Space.Rel.Tight).Children(func() {
			renderCatalogSteps(c, plan)
			s.renderCatalogNextAction(c, fam, v, opts, plan)
		})
	})
}

func (s *viewState) renderCatalogSpotlightSidePicks(c *ui.Context, snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	t := tokens(c)
	refSample := trf(c, "models.catalog.metric.reference_rate", "rate", "199.9")
	speedColW := max(
		tabularSampleWidth(c, refSample, t.Type.Caption, 400),
		max(tabularSampleWidth(c, "199.9 tok/s", t.Type.Caption, 400), tabularSampleWidth(c, tr(c, "models.catalog.unmeasured"), t.Type.Caption, 400)),
	)
	sizeColW := tabularSampleWidth(c, "102.4 GiB", t.Type.Caption, 400)
	ui.Column(c.Key("spot-sides-"+opts.nodeKey)).FillWidth().MinWidth(0).Gap(0).Radius(t.Radius.Surface).Background(t.Color.Surface).Border(1, t.Color.BorderDefault).Children(func() {
		first := true
		for _, sp := range snap.Spotlight.SidePicks {
			fam, found := findCatalogFamily(snap.Families, sp.FamilyID)
			if !found {
				continue
			}
			if !first {
				cardDivider(c)
			}
			first = false
			v := fam.BestVariant
			role := tr(c, "models.catalog.spot."+sp.Role)
			row := ui.Row(c.Key("spot-side-"+opts.nodeKey+"-"+fam.ID)).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
				Padding(t.Space.Inset.NestedY, t.Card.PaddingX).Radius(t.Radius.Inset).Role(ui.RoleButton).Focusable().Label(role + " " + fam.Title)
			if row.Hovered() {
				row.Background(t.Color.SurfaceHover)
			}
			row.Children(func() {
				modelIconBox(c, fam.Title, 28, t.Radius.Control)
				ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
					truncTextMiddleNoFocus(c, fam.Title, t.Type.Body, 600, t.Color.FgPrimary, false).FillWidth()
					variant := strings.Join(nonEmptyStrings(v.Quantization, starterEngineLabel(core.CatalogVariantEngineFamily(v))), " / ")
					hCenter(c, t.Space.Rel.Tight, func() {
						secondaryCaption(c, role).Shrink(0)
						truncTextNoFocus(c, variant, t.Type.Caption, 400, t.Color.FgTertiary, false).Grow(1)
					}).FillWidth().MinWidth(0)
				})
				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
					ui.Box(c).Width(speedColW).Shrink(0).AlignItems(ui.End).Children(func() {
						if ev := v.Evidence; ev != nil && ev.SpeedTPS != nil {
							captionNum(c, compactCatalogSpeed(c, v)).SingleLine()
						} else {
							tertiaryCaption(c, "—").SingleLine()
						}
					})
					ui.Box(c).Width(sizeColW).Shrink(0).AlignItems(ui.End).Children(func() {
						captionNum(c, catalogHumanSize(v.DownloadBytes)).SingleLine()
					})
				})
				components.Icon(c, remixicon.ChevronRight).Size(14, 14).Shrink(0).TextColor(t.Color.FgSecondary)
			})
			if row.Clicked() {
				s.openModelFamilyDrawer(opts.nodeKey, fam.ID, v.ID)
			}
		}
	})
}

func renderCatalogSpotMetric(c *ui.Context, value, label string) {
	t := tokens(c)
	ui.Column(c).AlignItems(ui.Start).Grow(1).MinWidth(92).Gap(t.Space.Rel.Atomic).Children(func() {
		ui.Text(c, value).FontSize(t.Type.CardTitle).FontWeight(600).FontFeatures("tnum").TextColor(t.Color.FgPrimary).SingleLine()
		secondaryCaption(c, label).FontSize(t.Type.ShellLabel).SingleLine()
	})
}
