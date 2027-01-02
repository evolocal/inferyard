package pages

import (
	"cmp"
	"math"

	sy "github.com/egoist/mygo/style"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

type resolvedFrontierItem struct {
	point   mdlCatPoint
	family  mdlCatFam
	variant mdlCatVar
}

func resolveCatalogFrontierItems(snap mdlCatSnap) []resolvedFrontierItem {
	items := make([]resolvedFrontierItem, 0, len(snap.Frontier.Points))
	for _, pt := range snap.Frontier.Points {
		fam, v, ok := catalog.FindVariant(snap.Families, pt.FamilyID, pt.ArtifactID, pt.Engine)
		if !ok {
			continue
		}
		items = append(items, resolvedFrontierItem{point: pt, family: fam, variant: v})
	}
	return items
}

func frontierRoleLabel(role string) string {
	switch role {
	case catalog.FrontierRoleBestQuality:
		return tr("models.catalog.spot.role.best_quality")
	case catalog.FrontierRoleFastest:
		return tr("models.catalog.spot.role.fastest")
	case catalog.FrontierRoleLowestMemory:
		return tr("models.catalog.spot.role.lowest_memory")
	case catalog.FrontierRoleBalanced:
		return tr("models.catalog.spot.role.balanced")
	default:
		return role
	}
}

func frontierRoleStateKind(role string) design.StateKind {
	switch role {
	case catalog.FrontierRoleBestQuality:
		return mdlSA
	case catalog.FrontierRoleFastest:
		return mdlSS
	case catalog.FrontierRoleLowestMemory:
		return mdlSI
	default:
		return mdlSN
	}
}

func frontierFloorPercent(floor float64) int {
	if floor <= 0 {
		floor = catalog.DefaultQualityFloor
	}
	return int(math.Round(floor * 100))
}

func (s *viewState) renderCatalogFrontier(snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	items := resolveCatalogFrontierItems(snap)
	hasFrontier := len(items) > 0
	prefix, tg := cmp.Or(opts.keyPrefix, "overview"), design.TokensOf().Space.Rel.Tight
	collapseReveal(prefix+"-spotlight-"+opts.nodeKey, hasFrontier || s.isCatalogSpotlightPending(opts), tg, func() {
		mdlFillCol(tg, func() {
			mdlIf(!hasFrontier, func() { renderCatalogSpotlightSkeleton(opts) }, func() {
				floorPct := frontierFloorPercent(snap.Frontier.QualityFloor)
				floorBadge := trf("models.catalog.spot.frontier_badge", "floor", floorPct)
				metaText := trf("models.catalog.spot.frontier_meta", "count", len(items))
				bLbl, bAll := tr("models.catalog.browse_all")+" →", s.withNotify(func() { s.browseModels("all", "") })
				headerLeft := func() {
					hWrapCenter(tg, func() {
						mdlWhen(!opts.hideHeading, func() {
							heading(trf("models.catalog.spot.heading", "target", opts.targetLabel), 3).Style(mdlGrow0)
						})
						design.Tooltip(smBadge(floorBadge, mdlSA, badgeSoft), tr("models.catalog.spot.frontier_tip"))
						secondaryCaption(metaText)
					}).Style(mdlGrow1, mdlMin0)
				}
				bEl := mdlFn(opts.showBrowseAll, func() { inlineButton(design.ButtonGhost, bLbl).Style(mdlNoShr).OnClick(bAll) })
				toolbarRow(mdlDo(headerLeft, bEl)).Style(mdlMin0, mdlSpBet, sy.MinHeight(workbenchSectionHeaderMinHeight()))
				cols := min(2, len(items))
				renderModelCardGrid(prefix+"-frontier-grid-"+opts.nodeKey, cols, func() {
					for _, item := range items {
						s.renderCatalogFrontierCard(item.family, item.variant, item.point, opts, &snap)
					}
				})
			})
		}).Key(prefix + "-spotlight-body-" + opts.nodeKey).Style(sizeHeightTransition())
	})
}

func (s *viewState) renderCatalogFrontierCard(fam mdlCatFam, targetVar mdlCatVar, pt mdlCatPoint, opts unifiedCatalogOpts, snapPtr ...*mdlCatSnap) {
	t, plan, famInst := design.TokensOf(), s.catalogLaunchFor(fam, targetVar), s.catalogFamilyInstalled(fam)
	g, c, ty, v, reason := t.Space.Rel, t.Color, t.Type, plan.variant, tr("services.params.memory.over_budget")
	v.Fit = plan.fit
	var cmpDelta *catalogVariantDelta
	if !plan.installed && famInst.best != nil {
		d := computeCatalogVariantDelta(*famInst.best, fam, v, plan)
		cmpDelta = &d
	} else if !plan.installed && len(snapPtr) > 0 && snapPtr[0] != nil && s.selected == "models" && s.modelsTab == modelsTabRecommended {
		if base, ok := s.selectedCatalogBaseline(*snapPtr[0]); ok && base.family.ID != fam.ID {
			d := computeCatalogVariantDelta(base, fam, v, plan)
			cmpDelta = &d
		}
	}
	mdlWhen(plan.fit.ReasonCode != "launch_memory", func() {
		parts := []string{pick(plan.ready, tr("models.catalog.spot.engine_ready"), "")}
		mdlAddIf(&parts, v.Evidence != nil && v.Evidence.HardwareLabel != "" && plan.localSpeed == 0, mdlCond(v.Evidence != nil && v.Evidence.HardwareLabel != "", func() string { return trf("models.catalog.spot.test_device", "hardware", v.Evidence.HardwareLabel) }))
		if plan.assess.Live.Known {
			if plan.assess.Live.RunnableNow && plan.fit.Level != "hybrid" {
				liveHeadroom := max(0.0, plan.assess.Live.LiveFreeGB-plan.assess.Live.EstimatedGB)
				parts = append(parts, trf("models.catalog.spot.headroom", "context", starterContextShort(plan.opt.RecommendedContext), "free", mdlFmt("%.1f", liveHeadroom)))
			}
		} else {
			hr := plan.fit.MemCapBytes >= plan.fit.MemUsedBytes && plan.fit.MemUsedBytes > 0 && plan.fit.Level != "hybrid"
			mdlIf(hr, func() {
				parts = append(parts, trf("models.catalog.spot.headroom", "context", starterContextShort(plan.opt.RecommendedContext), "free", mdlFmt("%.1f", float64(plan.fit.MemCapBytes-plan.fit.MemUsedBytes)/uiBytesPerGiB)))
			}, func() { mdlAddIf(&parts, plan.fit.ReasonCode != "", catalogFitReasonText(plan.fit)) })
		}
		reason = cmp.Or(mdlJoin(" ", parts...), tr("models.catalog.spot.primary_why"))
	})
	infoFg, engLbl := mdlStateFg(mdlSI), pick(plan.engine.Name == "", starterEngineLabel(plan.opt.Engine), mdlJoin(" ", modelEngineLabel(plan.engine), core.EngineDisplayVersion(plan.engine)))
	siblingBadgeKey := ""
	if cmpDelta != nil && cmpDelta.sameFamily {
		siblingBadgeKey = pick(cmpDelta.hasQualityDelta && cmpDelta.passedDelta > 0, "models.catalog.spot.sibling_upgrade_badge", "models.catalog.spot.sibling_alt_badge")
	}
	vCnt, vAria := trf("models.catalog.variants_count", "count", len(fam.Variants)), trf("models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants))
	openD, showFit := func() { s.mdlOpenDrawer(opts.nodeKey, fam.ID, v.ID) }, (!plan.assess.Live.Known && (plan.fit.Level == "tight" || plan.fit.Level == "incompatible")) || plan.fit.Level == "hybrid"
	spotIdent := resolveCatalogVariantIdentity(fam, v)
	subMeta := mdlDo(
		mdlFn(spotIdent.Org != "", func() { mdlTxt(spotIdent.Org, ty.Caption, 500, c.FgSecondary, mdlNoShr, mdlOneLn) }),
		mdlFn(spotIdent.Org != "" && spotIdent.Derived != nil, func() { tertiaryCaption("·") }),
		mdlFn(spotIdent.Derived != nil, func() { renderDerivedFromInline(spotIdent.Derived, c.FgSecondary) }),
		mdlFn(spotIdent.Org != "" || spotIdent.Derived != nil, func() { tertiaryCaption("·") }),
		mdlFn(v.Quantization != "", func() { secondaryCaption(v.Quantization); tertiaryCaption("·") }),
		func() {
			hCenter(g.Atomic, mdlDo(func() { renderBrandEngineIcon(plan.opt.Engine, 16, c.FgSecondary) }, func() { mdlTxt(engLbl, ty.Caption, 600, c.FgSecondary, mdlTnum) }))
		},
		func() {
			for _, role := range pt.Roles {
				smBadge(frontierRoleLabel(role), frontierRoleStateKind(role), badgeSoft)
			}
		},
		mdlFn(siblingBadgeKey != "", func() { smBadge(tr(siblingBadgeKey), mdlSI, badgeOutline) }),
		mdlFn(plan.installed, func() { inlineBadge(tr("downloads.badge.installed"), mdlSS, badgeOptions{Size: design.SizeSM, Style: badgeDot}) }),
		mdlFn(showFit, func() { inlineBadge(mdlFitLbl(plan.fit.Level), mdlFitKind[plan.fit.Level], badgeOptions{Size: design.SizeSM, Style: badgeDot}) }),
	)
	chv, chk, gb, sm, trl := remixicon.ChevronRight, func() { mdlIcon(remixicon.Check, 13, c.Success.Solid) }, design.ButtonGhost, design.SizeSM, buttonIconTrailing
	vBtn := func() {
		sizedIconLabelButton(gb, sm, trl, chv, vCnt).Style(sy.Margin(0, -design.TactileButtonMetricsFor(design.SizeSM).IconPaddingX, 0, 0)).Label(vAria).OnClick(openD)
	}
	titB := mdlDo(func() {
		hRow(g.Tight, mdlDo(func() { truncTextMiddle(fam.Title, ty.CardTitle, 700, c.FgPrimary, false).Style(mdlGrow1) }, vBtn))
	}, func() { hWrapCenter(g.Atomic, subMeta).Style(mdlFill) })
	drawStep := func(sep, done, act bool, txt string) {
		mdlDo(mdlFn(sep, func() { mdlChev(13, c.FgTertiary) }), mdlFn(done, func() { centeredSlot(13, 13, chk).Key("spot-step-done-" + txt).Style(collapseTransition()) }))()
		fg, w, mw := pick(act, infoFg, c.FgSecondary), pick(act, 600, 400), float32(math.Ceil(float64(cachedMeasureTextWidth(txt, ty.Caption, 600, false))))
		boxOf(func() { mdlT(txt, ty.Caption, w, fg, false, false) }, sy.MinWidth(mw), mdlNoShr, sy.Align(sy.Start))
	}
	engSt := pick(plan.checking, tr("engine.badge.checking"), trf("models.card.install_engine", "engine", starterEngineLabel(plan.opt.Engine)))
	stepsFn := mdlDo(func() { drawStep(false, plan.installed, !plan.installed, tr("models.catalog.spot.download")) }, mdlFn(!plan.ready, func() { drawStep(true, false, plan.installed, engSt) }), func() { drawStep(true, false, plan.installed && plan.ready, tr("models.catalog.spot.confirm")) })
	cardKey := "frontier-card-" + opts.nodeKey + "-" + fam.ID + "-" + v.ID + "-" + v.Engine
	modelCardShellLabeled(cardKey, fam.Title, false, func() {
		mdlIconGrow(g.Group, sy.Center, func() { modelIconBox(spotIdent.Org, 38, t.Radius.Control) }, titB)
		mdlDo(
			func() { captionNum(reason) },
			mdlFn(plan.assess.Live.Known || plan.assess.Hardware.Known, func() { renderDualLayerMemoryBadges(plan.assess, plan.installed) }),
			mdlFn(cmpDelta != nil, func() { renderCatalogComparisonStrip(*cmpDelta, !cmpDelta.sameFamily) }),
			func() { renderLiveMemoryBudgetHint(plan) },
			func() { renderCatalogSpotlightMetrics(v, pt, plan.localSpeed, plan.assess) },
		)()
		toolbarRow(mdlDo(func() { hCenter(g.Atomic, stepsFn).Style(mdlNoShr, mdlFullW) }, func() { s.renderCatalogNextAction(fam, v, opts, plan) })).Style(mdlMin0, mdlSpBet)
	})
}
