package pages

import (
	"cmp"
	"fmt"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	recommendedCategoryAll       = "all"
	recommendedCategoryAgent     = "agent"
	recommendedCategoryCommunity = "community_tuned"
)

func (s *viewState) variantFitsAgentHardware(fam mdlCatFam, v mdlCatVar) bool {
	probe := v
	if ctx := max(v.RecommendedContext, catalog.DefaultStandaloneContext); v.RecommendedContext != ctx {
		probe = v.ForRun(v.Engine, v.Fit.Backend, ctx)
	}
	probePlan := s.catalogLaunchFor(fam, probe)
	return !probePlan.missingSource && probePlan.fit.Level != catalog.FitIncompatible && catalog.VariantSupportsAgent(probePlan.variant)
}

func (s *viewState) recommendedAgentFamilies(baseSnap mdlCatSnap) ([]mdlCatFam, mdlCatSnap) {
	var agentFamilies []mdlCatFam
	for _, fam := range baseSnap.Families {
		if !catalog.IsAgentCapableFamily(fam) {
			continue
		}
		proj := fam
		proj.Variants = nil
		for _, v := range pick(len(fam.Variants) == 0 && fam.BestVariant.ID != "", []mdlCatVar{fam.BestVariant}, fam.Variants) {
			if !s.variantFitsAgentHardware(fam, v) {
				continue
			}
			plan := s.catalogLaunchFor(fam, v)
			if plan.missingSource || plan.fit.Level == catalog.FitIncompatible || !catalog.VariantSupportsAgent(plan.variant) {
				continue
			}
			out := plan.variant
			out.Fit, out.Ready = plan.fit, plan.canLaunch()
			proj.Variants = append(proj.Variants, out)
		}
		if len(proj.Variants) == 0 {
			continue
		}
		proj.BestVariant = proj.Variants[0]
		agentFamilies = append(agentFamilies, proj)
	}
	agentFamilies = catalog.RankModels(agentFamilies, "all")
	agentSnap := baseSnap
	agentSnap.Families = agentFamilies
	agentSnap.Spotlight = catalog.BuildSpotlight(agentFamilies)
	return agentFamilies, agentSnap
}

func (s *viewState) recommendedCommunityFamilies(baseSnap mdlCatSnap) (compatible, excluded []mdlCatFam) {
	st := &modelCatalogUIState{engineFilter: "all", intentFilter: catalog.IntentCommunityTuned, curationFilter: "all"}
	compat, excl := s.filterCatalogFamilies(baseSnap.Families, st, "", "")
	return catalog.CommunityTunedFamilies(compat), excl
}

func (s *viewState) recommendedSectionHeader(key string, icon func() *ui.SVG, title, badgeText string, count int, caption, actionLabel string, onClick func()) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Atomic, func() {
		rowOf(t.Space.Rel.Tight, func() {
			hCenter(t.Space.Rel.Tight, func() {
				mdlWhen(icon != nil, func() { mdlIcon(icon, 16, t.Color.FgSecondary) })
				heading(title, 2)
				mdlWhen(badgeText != "", func() { smBadge(badgeText, mdlSA, badgeSoft) })
				mutedNum(fmt.Sprintf("%d", count))
			}).Style(style.MinWidth(0))
			trailingIconButton(design.ButtonGhost, actionLabel, remixicon.ArrowRight).Style(noShrink, style.Margin(0, -design.TactileButtonMetricsFor(design.SizeMD).IconPaddingX, 0, 0)).OnClick(s.withNotify(onClick))
		}, fillMin0, style.Wrap(true), style.Justify(style.SpaceBetween))
		mdlWhen(caption != "", func() { secondaryCaption(caption) })
	}).Key(key)
}

func renderCommunityColumnBand(key string, body func()) {
	t := design.TokensOf()
	c, in := t.Color, t.Space.Inset
	ui.Column().Key(key).Style(
		fillMin0,
		style.Gap(t.Space.Rel.Group),
		style.Padding(in.Surface),
		style.Radius(t.Radius.Surface),
		style.Background(c.Sunken),
		border1(pick(currentPreferences().HighContrast, c.BorderDefault, c.BorderSubtle)),
	).Children(body)
}

func (s *viewState) renderModelsRecommendedTab(isRemote bool, node core.NodeSnapshot) {
	t, opts := design.TokensOf(), s.modelsCatalogOpts(isRemote, node)
	opts.keyPrefix, opts.hideHeading = "models-rec", true
	baseSnap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
	snap := s.launchableSpotlight(baseSnap)
	agentFamilies, agentSnap := s.recommendedAgentFamilies(baseSnap)
	communityFamilies, communityIncompat := s.recommendedCommunityFamilies(baseSnap)
	st := s.ensureModelCatalogUI()
	category := cmp.Or(st.recommendedCategory, recommendedCategoryAll)
	st.recommendedCategory = category
	hasPrimary := snap.Spotlight.Primary != nil
	if hasPrimary {
		_, hasPrimary = findCatalogFamily(snap.Families, snap.Spotlight.Primary.FamilyID)
	}
	if !hasPrimary && len(snap.Families) == 0 && len(agentFamilies) == 0 && len(communityFamilies) == 0 {
		if s.isCatalogSpotlightPending(opts) {
			renderCatalogSpotlightSkeleton(opts)
			return
		}
		offline := isRemote && !node.Online
		emptyGuideCard(emptyGuideOptions{
			Icon: remixicon.Star, Title: tr(pick(offline, "nodes.lib.rec_unavailable", "models.recommended.empty_title")), Description: pick(offline, "", tr("models.recommended.empty_desc")), Surface: emptySunken,
			Action: func() {
				hWrapCenter(t.Space.Rel.Tight, func() {
					button(tr("models.catalog.browse_all")).OnClick(s.withNotify(func() { s.browseModels("all", "") }))
					emitIf(!isRemote && !s.deviceCollectionBlocked(), func() { outlineButton(tr("downloads.starter.redetect")).OnClick(s.withNotify(s.refreshDevice)) })
				})
			},
		})
		return
	}
	chips := []categoryChipSpec{
		{id: recommendedCategoryAll, label: tr("models.recommended.category.all")},
		{id: recommendedCategoryAgent, label: trf("models.recommended.category.agent", "count", len(agentFamilies)), tabular: true},
		{id: recommendedCategoryCommunity, label: trf("models.recommended.category.community_tuned", "count", len(communityFamilies)), tabular: true},
	}
	keyRow("models-rec-category-bar-"+opts.nodeKey, t.Space.Rel.Tight, func() {
		s.renderCategoryChipBar("rec-cat-", chips, &st.recommendedCategory, true)
		mdlWhen(len(s.catalogInstalledBaselineCandidates(snap)) > 0, func() { s.renderRecommendedBaselineBar(snap, opts) })
	}, fillMin0, style.Wrap(true), style.Align(style.Center), style.Justify(style.SpaceBetween))
	switch category {
	case recommendedCategoryAgent:
		s.renderRecommendedAgentCategory(opts, agentFamilies, agentSnap)
	case recommendedCategoryCommunity:
		s.renderRecommendedCommunityCategory(opts, communityFamilies, communityIncompat)
	default:
		s.renderRecommendedOverview(opts, snap, hasPrimary, agentFamilies, communityFamilies)
	}
}

func (s *viewState) renderRecommendedOverview(opts unifiedCatalogOpts, snap mdlCatSnap, hasPrimary bool, agentFamilies, communityFamilies []mdlCatFam) {
	t := design.TokensOf()
	used := map[string]bool{}
	if hasPrimary {
		used[snap.Spotlight.Primary.FamilyID] = true
	}
	for _, sp := range snap.Spotlight.SidePicks {
		used[sp.FamilyID] = true
	}
	communityShown := map[string]bool{}
	for _, fam := range communityFamilies {
		communityShown[fam.ID] = true
	}
	if hasPrimary {
		s.renderCatalogSpotlight(snap, opts)
	}
	agentPreviewShown := map[string]bool{}
	if len(agentFamilies) > 0 {
		fresh := retainSlice(agentFamilies, func(f mdlCatFam) bool { return !used[f.ID] && !communityShown[f.ID] })
		fallback := retainSlice(agentFamilies, func(f mdlCatFam) bool { return used[f.ID] && !communityShown[f.ID] })
		pool := append(append([]mdlCatFam{}, fresh...), fallback...)
		if len(pool) == 0 {
			pool = agentFamilies
		}
		rowLimit := max(2, modelCardGridColumns(len(pool)))
		preview := pool[:min(rowLimit, len(pool))]
		for _, fam := range preview {
			agentPreviewShown[fam.ID] = true
		}
		vStack(t.Space.Rel.Tight, func() {
			s.recommendedSectionHeader("models-recommended-agent-header", remixicon.Code, tr("models.recommended.agent.heading"), "", len(agentFamilies), tr("models.recommended.agent.caption"), tr("models.recommended.view_all"), func() {
				s.modelCatalog.recommendedCategory = recommendedCategoryAgent
			})
			renderModelCardGrid("models-recommended-agent-preview-"+opts.nodeKey, modelCardGridColumns(len(preview)), func() {
				for _, fam := range preview {
					s.renderCatalogFamilyCard(fam, opts)
				}
			})
		}).Key("models-recommended-agent-section-" + opts.nodeKey)
	}
	if len(communityFamilies) > 0 {
		renderCommunityColumnBand("models-recommended-community-section-"+opts.nodeKey, func() {
			s.recommendedSectionHeader("models-recommended-community-header", remixicon.SlidersHorizontal, tr("models.recommended.community.heading"), tr("models.recommended.community.badge"), len(communityFamilies), tr("models.recommended.community.subtitle"), tr("models.recommended.view_all"), func() {
				s.modelCatalog.recommendedCategory = recommendedCategoryCommunity
			})
			renderModelCardGrid("models-recommended-community-grid-"+opts.nodeKey, modelCardGridColumns(len(communityFamilies)), func() {
				for _, fam := range communityFamilies {
					s.renderCatalogFamilyCard(fam, opts)
				}
			})
		})
	}
	var verified, fallback []mdlCatFam
	for _, fam := range snap.Families {
		if used[fam.ID] || communityShown[fam.ID] || agentPreviewShown[fam.ID] || fam.BestVariant.Fit.Level == catalog.FitIncompatible {
			continue
		}
		if fam.CurationTier == "verified" {
			verified = append(verified, fam)
		} else {
			fallback = append(fallback, fam)
		}
	}
	more := pick(len(verified) > 0 || snap.Spotlight.Primary != nil, verified, fallback)
	if len(more) > 0 {
		vStack(t.Space.Rel.Tight, func() {
			rowOf(t.Space.Rel.Tight, func() {
				hCenter(t.Space.Rel.Tight, func() {
					heading(tr("models.recommended.more_heading"), 2)
					mutedNum(fmt.Sprintf("%d", len(more)))
				}).Style(style.MinWidth(0))
				trailingIconButton(design.ButtonGhost, tr("models.catalog.browse_all"), remixicon.ArrowRight).Style(noShrink, style.Margin(0, -design.TactileButtonMetricsFor(design.SizeMD).IconPaddingX, 0, 0)).OnClick(s.withNotify(func() { s.browseModels("all", "") }))
			}, fillMin0, style.Wrap(true), style.Justify(style.SpaceBetween))
			renderModelCardGrid("models-recommended-grid-"+opts.nodeKey, modelCardGridColumns(len(more)), func() {
				for _, fam := range more {
					s.renderCatalogFamilyCard(fam, opts)
				}
			})
		}).Key("models-recommended-more-" + opts.nodeKey)
	}
}

func (s *viewState) renderRecommendedAgentCategory(opts unifiedCatalogOpts, agentFamilies []mdlCatFam, agentSnap mdlCatSnap) {
	t := design.TokensOf()
	if len(agentFamilies) == 0 {
		emptyGuideCard(emptyGuideOptions{
			Icon: remixicon.Code, Title: tr("models.recommended.agent.empty_title"), Description: tr("models.recommended.agent.empty_desc"), Surface: emptySunken,
			Action: func() {
				hWrapCenter(t.Space.Rel.Tight, func() {
					button(tr("models.catalog.browse_all")).OnClick(s.withNotify(func() { s.browseModels("all", "") }))
				})
			},
		})
		return
	}
	s.recommendedSectionHeader("models-recommended-agent-category-header", remixicon.Code, tr("models.recommended.agent.heading"), "", len(agentFamilies), tr("models.recommended.agent.caption"), tr("models.recommended.browse_downloadable"), func() {
		s.browseModelsWithIntent(catalog.IntentAgent)
	})
	agentOpts := opts
	agentOpts.keyPrefix, agentOpts.hideHeading = "models-rec-agent", true
	s.renderCatalogSpotlight(agentSnap, agentOpts)
	used := map[string]bool{}
	if agentSnap.Spotlight.Primary != nil {
		used[agentSnap.Spotlight.Primary.FamilyID] = true
	}
	for _, sp := range agentSnap.Spotlight.SidePicks {
		used[sp.FamilyID] = true
	}
	more := retainSlice(agentFamilies, func(f mdlCatFam) bool { return !used[f.ID] })
	if len(more) > 0 {
		vStack(t.Space.Rel.Tight, func() {
			hCenter(t.Space.Rel.Tight, func() {
				heading(tr("models.recommended.agent.more_heading"), 2)
				mutedNum(fmt.Sprintf("%d", len(more)))
			})
			renderModelCardGrid("models-recommended-agent-more-"+opts.nodeKey, modelCardGridColumns(len(more)), func() {
				for _, fam := range more {
					s.renderCatalogFamilyCard(fam, opts)
				}
			})
		}).Key("models-recommended-agent-more-" + opts.nodeKey)
	}
}

func (s *viewState) renderRecommendedCommunityCategory(opts unifiedCatalogOpts, communityFamilies, communityIncompat []mdlCatFam) {
	t := design.TokensOf()
	if len(communityFamilies) > 0 {
		renderCommunityColumnBand("models-recommended-community-category-band-"+opts.nodeKey, func() {
			s.recommendedSectionHeader("models-recommended-community-category-header", remixicon.SlidersHorizontal, tr("models.recommended.community.heading"), tr("models.recommended.community.badge"), len(communityFamilies), tr("models.recommended.community.subtitle"), tr("models.recommended.browse_downloadable"), func() {
				s.browseModelsWithIntent(catalog.IntentCommunityTuned)
			})
			renderModelCardGrid("models-recommended-community-all-"+opts.nodeKey, modelCardGridColumns(len(communityFamilies)), func() {
				for _, fam := range communityFamilies {
					s.renderCatalogFamilyCard(fam, opts)
				}
			})
		})
	} else {
		s.recommendedSectionHeader("models-recommended-community-category-header", remixicon.SlidersHorizontal, tr("models.recommended.community.heading"), tr("models.recommended.community.badge"), 0, tr("models.recommended.community.subtitle"), tr("models.recommended.browse_downloadable"), func() {
			s.browseModelsWithIntent(catalog.IntentCommunityTuned)
		})
	}
	if len(communityIncompat) > 0 {
		c, in := t.Color, t.Space.Inset
		rowS := style.Of(mdlMin0, style.Padding(in.ControlY, in.NestedY), style.Radius(t.Radius.Control), style.Background(c.Sunken))
		design.FoldKeyed("models-recommended-community-unsupported-fold-"+opts.nodeKey, trf("models.catalog.fold.unsupported", "count", len(communityIncompat)), func() {
			vStack(t.Space.Rel.Atomic, func() {
				for _, f := range communityIncompat {
					v, sub, fid := f.BestVariant, mdlJoin(" / ", f.Params, f.BestVariant.Quantization), f.ID
					t1, t2 := func() { truncTextMiddle(f.Title, t.Type.Caption, 600, c.FgPrimary, false) }, func() { mdlIfTip(mutedNum(sub).Style(mdlOneLine), sub, t.Type.Caption) }
					b1, b2, b3 := func() { vGrow(t.Space.Rel.Atomic, mdlDo(t1, t2)).Style(style.MinWidth(140)) }, func() { smBadge(catalogFitReasonText(v.Fit), mdlSN, badgeOutline) }, func() {
						inlineButton(design.ButtonGhost, tr("models.catalog.drawer.inspect_req")).OnClick(func() { s.mdlOpenDrawer(opts.nodeKey, fid, v.ID) })
					}
					toolbarRow(mdlDo(b1, b2, b3)).Key("rec-community-unsup-" + opts.nodeKey + "-" + fid).Style(rowS)
				}
			})
		})
	}
	if len(communityFamilies) == 0 && len(communityIncompat) == 0 {
		emptyGuideCard(emptyGuideOptions{
			Icon: remixicon.SlidersHorizontal, Title: tr("models.recommended.community.empty_title"), Description: tr("models.recommended.community.empty_desc"), Surface: emptySunken,
			Action: func() {
				hWrapCenter(t.Space.Rel.Tight, func() {
					ghostButton(tr("models.catalog.browse_all")).OnClick(s.withNotify(func() { s.browseModels("all", "") }))
				})
			},
		})
	}
}
