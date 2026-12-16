package pages

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderInstalledEngineGroupsList(c *ui.Context, st enginesTabState) {
	t := tokens(c)
	groups := s.groupInstalledEngines(st)
	nodeID := st.node.Record.NodeID
	applyMaterial(c, ui.Column(c).MinWidth(0).FillWidth().Padding(t.Space.Inset.ControlY, t.Card.PaddingX).Gap(0), materialCard).Children(func() {
		staggerColumn(c, "library-installed-engines-list", 0, func(items *staggerList) {
			for i, grp := range groups {
				idx, group := i, grp
				itemKey := pick(st.isRemote, "remote-"+nodeID+"-"+group.FamilyID, "local-"+group.FamilyID)
				items.item("inst-eng-grp-"+itemKey, func() {
					if idx > 0 {
						cardDivider(c)
					}
					c.Key("eng-group-" + itemKey)
					if len(group.Engines) == 1 {
						s.installedSingleEngineRow(c, st, group, group.Engines[0])
					} else {
						s.installedEngineGroupBlock(c, st, group)
					}
				})
			}
		})
	})
}

func renderEngineVersionBadge(c *ui.Context, eng core.EngineAsset, keyPrefix string) {
	disp := core.EngineDisplayVersion(eng)
	if disp == "" {
		return
	}
	raw := strings.TrimSpace(eng.Version)
	ui.Box(c.Key(keyPrefix + eng.Name)).Shrink(0).AlignSelf(ui.Center).Transition(siblingPositionTransition(c)).Children(func() {
		badge := smBadge(c, disp, stateNeutral, badgeSoft)
		if raw != "" && raw != disp {
			studioTooltipVisual(c, badge, raw)
		}
	})
}

func (s *viewState) renderEngineInstallMoreButton(c *ui.Context, group engineFamilyGroup, isRemote bool, node core.NodeSnapshot) {
	if group.CatalogFamilyID == "" {
		return
	}
	label := trf(c, "models.engine.action.install_other_version_label", "name", group.Title)
	outlineIconButton(c, remixicon.Plus, label).Label(label).
		Disabled(s.busy || (isRemote && !node.Online)).
		OnClick(func() { s.openEngineInstallDrawer(group.CatalogFamilyID, isRemote) })
}

func (s *viewState) renderEngineBackendBadge(c *ui.Context, eng core.EngineAsset, isRemote bool) {
	backend := s.engineComputeBackend(eng)
	backendLabel := strings.TrimSpace(core.ComputeBackendLabel(backend))
	if backendLabel == "" {
		return
	}
	if isRemote {
		computeBackendBadge(c, backend)
		return
	}
	inlineBadge(c, backendLabel, stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
}

func (s *viewState) renderEngineSubtitle(c *ui.Context, eng core.EngineAsset, isRemote, showDisambiguator bool) {
	if isRemote {
		truncText(c, eng.Path, tokens(c).Type.Caption, 400, tokens(c).Color.FgSecondary, true).TruncateMiddle()
		return
	}
	secondaryCaption(c, s.engineCleanSubtitle(eng, showDisambiguator))
}

func (s *viewState) renderEngineRowTailActions(c *ui.Context, st enginesTabState, eng core.EngineAsset) {
	if !st.isRemote && eng.Kind == "local_installation" && !eng.Managed {
		outlineIconButton(c, remixicon.Unlink, trf(c, "models.action.unlink_engine_label", "name", eng.Name)).
			Disabled(s.busy).OnClick(func() { s.removeInstallationWithUndo(eng.Path) })
	}
	if st.isRemote {
		if eng.Deletable {
			dangerIconButton(c, remixicon.Trash, tr(c, "nodes.lib.delete_remote_asset")).
				Label(tr(c, "nodes.lib.delete_remote_asset") + " · " + eng.Name).
				Disabled(!st.node.Online || s.busy).
				OnClick(func() {
					s.openRemoteDeleteConfirm(st.pending, st.node.Record.NodeID, "engine", eng.Name, eng.Path, eng.DeletePath, nil)
				})
		}
		return
	}
	s.assetRowActions(c, assetDeleteTarget{kind: "engine", name: eng.Name, path: eng.Path, family: eng.Family}, eng.Deletable, st.pending)
}

func (s *viewState) hasVisibleEngineUpdateAction(eng core.EngineAsset) bool {
	upd, ok := s.activeEngineUpdateMap()[eng.Name]
	return ok && upd.HasUpdate && !upd.LatestInstalled && (upd.IsComponentRepairOnly() || strings.TrimSpace(upd.LatestVersion) != "")
}

func (s *viewState) renderOptionalEngineUpdateAction(c *ui.Context, key string, eng core.EngineAsset, show bool) {
	slotSz := squareIconButtonSize(c)
	ui.Box(c.Key(key)).Size(slotSz, slotSz).Shrink(0).
		AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		if show && s.hasVisibleEngineUpdateAction(eng) {
			s.renderEngineUpdateAction(c, eng)
		}
	})
}

func (s *viewState) installedEngineRow(c *ui.Context, key string, group engineFamilyGroup, versionName string, details, actions func()) {
	t := tokens(c)
	sub := versionName != ""
	row := ui.Row(c.Key(key)).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Group).Padding(pick(sub, float32(9), float32(11)), 0)
	stacked := compactForWidth(c, containerWidth(c, row, 0), 690)
	if stacked {
		row.Column().AlignItems(ui.Stretch).Gap(t.Space.Rel.Tight)
	}
	row.Children(func() {
		info := ui.Row(c).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Group)
		if !stacked {
			info.Grow(1)
		}
		info.Children(func() {
			if !sub {
				engineIconBox(c, group.Title+" "+group.FamilyID, 34, t.Radius.Control)
			}
			ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Transition(sizeHeightTransition(c)).Children(details)
		})
		tools := ui.Row(c).Shrink(0).AlignItems(ui.Center).Justify(ui.End).Gap(t.Space.Rel.Group)
		if stacked {
			tools.Wrap()
		}
		tools.Children(func() {
			studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight), actions)
			s.renderSupportedModelsButton(c, group, versionName)
		})
	})
}

func (s *viewState) installedSingleEngineRow(c *ui.Context, st enginesTabState, group engineFamilyGroup, eng core.EngineAsset) {
	t := tokens(c)
	rowKey := pick(st.isRemote, "remote-inst-eng-"+eng.Path, "local-inst-eng-"+eng.Name)
	s.installedEngineRow(c, rowKey, group, "", func() {
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			truncTextMiddle(c, group.Title, t.Type.Body, 700, t.Color.FgPrimary, false).MaxWidthPercent(100)
			if variant := core.EngineVariantLabel(eng); variant != "" {
				smBadge(c, variant, stateNeutral, badgeSoft)
			}
			renderEngineVersionBadge(c, eng, "eng-ver-badge-")
			if !st.isRemote {
				badgeLabel, badgeKind := s.engineBadgeState(eng)
				inlineBadge(c, badgeLabel, badgeKind, badgeOptions{Style: badgeDot, Size: sizeSM}).MinWidth(engineEligibilityBadgeMinWidth(c))
			}
			inlineBadge(c, tr(c, pick(eng.Managed, "models.engine.badge.managed", "common.badge.linked")), stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
			s.renderEngineBackendBadge(c, eng, st.isRemote)
			s.renderEngineUpdateBadge(c, eng)
		}).MinWidth(0)
		s.renderEngineSubtitle(c, eng, st.isRemote, false)
	}, func() {
		s.renderOptionalEngineUpdateAction(c, "eng-update-slot-"+eng.Name, eng, true)
		s.renderEngineInstallMoreButton(c, group, st.isRemote, st.node)
		s.engineHomepageButton(c, eng)
		s.renderEngineRowTailActions(c, st, eng)
	})
}

func (s *viewState) renderGroupCollapsedSummaryBadges(c *ui.Context, group engineFamilyGroup, isRemote bool) {
	if len(group.Variants) > 0 {
		smBadge(c, trf(c, "models.engine.summary.with_variant", "variants", strings.Join(group.Variants, " / ")), stateNeutral, badgeSoft)
	}
	switch {
	case group.HasPrimaryUpdate && group.UpdateCount > 1:
		upd := s.activeEngineUpdateMap()[group.Primary.Name]
		dispVer := displayEngineUpdateVersion(group.Primary, upd.LatestVersion)
		label := trf(c, "models.engine.update_available_more", "version", dispVer, "more", strconv.Itoa(group.UpdateCount-1))
		badge := smBadge(c, label, stateInfo, badgeSoft)
		studioTooltipVisual(c, badge, trf(c, "models.engine.summary.updates_available", "count", group.UpdateCount))
	case group.HasPrimaryUpdate:
		s.renderEngineUpdateBadge(c, group.Primary)
	case group.UpdateCount > 0:
		smBadge(c, trf(c, "models.engine.summary.updates_available", "count", group.UpdateCount), stateInfo, badgeSoft)
	}
	if !isRemote && group.UnavailableCount > 0 && s.eligibility(group.Primary.Name).State != core.EngineCheckIneligible {
		smBadge(c, trf(c, "models.engine.summary.unavailable_count", "count", group.UnavailableCount), stateDanger, badgeSoft)
	}
}

func (s *viewState) renderEngineGroupHeaderSubtitle(c *ui.Context, st enginesTabState, group engineFamilyGroup, expanded bool) {
	primary := group.Primary
	if expanded {
		ver := core.EngineDisplayVersion(primary)
		if ver != "" {
			secondaryCaption(c, trf(c, "models.engine.expanded_summary", "count", strconv.Itoa(len(group.Engines)), "version", ver))
		} else {
			secondaryCaption(c, trf(c, "models.engine.expanded_summary_plain", "count", strconv.Itoa(len(group.Engines))))
		}
		return
	}
	if st.isRemote {
		truncText(c, primary.Path, tokens(c).Type.Caption, 400, tokens(c).Color.FgSecondary, true).TruncateMiddle()
		return
	}
	var hint string
	if group.CleanableCount > 0 {
		hint = trf(c, "models.engine.cleanup.subtitle_hint", "count", group.CleanableCount)
	}
	secondaryCaption(c, s.engineCleanSubtitle(primary, group.DuplicateVer[core.EngineDisplayVersion(primary)], hint))
}

func (s *viewState) renderEngineGroupHeader(c *ui.Context, st enginesTabState, group engineFamilyGroup, expanded bool) {
	t, primary := tokens(c), group.Primary
	s.installedEngineRow(c, "eng-grp-hdr-"+group.FamilyID, group, "", func() {
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			truncTextMiddle(c, group.Title, t.Type.Body, 700, t.Color.FgPrimary, false).MaxWidthPercent(100)
			if !expanded {
				renderEngineVersionBadge(c, primary, "eng-grp-primary-ver-")
				if !st.isRemote {
					badgeLabel, badgeKind := s.engineBadgeState(primary)
					inlineBadge(c, badgeLabel, badgeKind, badgeOptions{Style: badgeDot, Size: sizeSM}).MinWidth(engineEligibilityBadgeMinWidth(c))
				}
				s.renderEngineBackendBadge(c, primary, st.isRemote)
				s.renderGroupCollapsedSummaryBadges(c, group, st.isRemote)
			} else if len(group.Variants) > 0 {
				smBadge(c, trf(c, "models.engine.summary.with_variant", "variants", strings.Join(group.Variants, " / ")), stateNeutral, badgeSoft)
			}
		}).MinWidth(0)
		s.renderEngineGroupHeaderSubtitle(c, st, group, expanded)
	}, func() {
		s.renderOptionalEngineUpdateAction(c, "eng-grp-upd-slot-"+group.FamilyID, primary, !expanded)
		toggleText := trf(c, "models.engine.versions_count", "count", strconv.Itoa(len(group.Engines)))
		toggleAria := trf(c, pick(expanded, "models.engine.collapse_versions_label", "models.engine.expand_versions_label"),
			"name", group.Title, "count", strconv.Itoa(len(group.Engines)))
		sizedIconLabelButton(c, components.ButtonSecondary, sizeMD, buttonIconTrailing, pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown), toggleText).
			AlignSelf(ui.Center).Label(toggleAria).OnClick(func() { st.expandedGroups[group.FamilyID] = !expanded })
		s.renderEngineInstallMoreButton(c, group, st.isRemote, st.node)
		s.engineHomepageButton(c, primary)
	})
}

func (s *viewState) renderEngineGroupSubList(c *ui.Context, st enginesTabState, group engineFamilyGroup) {
	t := tokens(c)
	ui.Box(c).FillWidth().Padding(0, 0, t.Space.Inset.NestedX, t.Space.Scale.S12).Children(func() {
		sunkenColumn(c, t.Space.Inset.ControlY, t.Space.Inset.NestedX, 0, func() {
			collapseReveal(c, "eng-grp-cleanup-"+group.FamilyID, !st.isRemote && group.CleanableCount > 0, 0, func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, 0).Children(func() {
					secondaryCaption(c, trf(c, "models.engine.cleanup.bar_summary", "count", group.CleanableCount)).Grow(1).MinWidth(0)
					cleanLabel := trf(c, "models.engine.action.cleanup_old", "count", strconv.Itoa(group.CleanableCount))
					cleanAria := trf(c, "models.engine.action.cleanup_old_label", "name", group.Title, "count", strconv.Itoa(group.CleanableCount))
					tactileLabeledButton(c, labeledActionQuietDanger, remixicon.Trash, cleanLabel).
						AlignSelf(ui.Center).Label(cleanAria).Disabled(s.busy || st.cleanupPending.inspecting).
						OnClick(func() { s.openEngineCleanupConfirm(st.cleanupPending, group.FamilyID, group.Title) })
				})
				cardDivider(c)
			})
			for i, eng := range group.Engines {
				ui.Column(c.Key("eng-sub-item-" + pick(st.isRemote, eng.Path, eng.Name))).FillWidth().Gap(0).
					Transition(siblingPositionTransition(c)).Children(func() {
					if i > 0 {
						cardDivider(c)
					}
					s.installedEngineVersionSubRow(c, st, group, eng)
				})
			}
		}).Transition(sizeHeightTransition(c))
	})
}

func (s *viewState) installedEngineGroupBlock(c *ui.Context, st enginesTabState, group engineFamilyGroup) {
	expanded := st.expandedGroups[group.FamilyID]
	ui.Column(c.Key("eng-grp-col-" + group.FamilyID)).FillWidth().MinWidth(0).Gap(0).Children(func() {
		s.renderEngineGroupHeader(c, st, group, expanded)
		revealKey := "eng-grp-versions-" + pick(st.isRemote, st.node.Record.NodeID+"-", "local-") + group.FamilyID
		collapseReveal(c, revealKey, expanded, 0, func() { s.renderEngineGroupSubList(c, st, group) })
	})
}

func (s *viewState) installedEngineVersionSubRow(c *ui.Context, st enginesTabState, group engineFamilyGroup, eng core.EngineAsset) {
	t := tokens(c)
	isDefault := group.DefaultNames[eng.Name]
	dispVer := core.EngineDisplayVersion(eng)
	titleVer := cmp.Or(dispVer, core.EngineDisambiguatorLabel(eng), tr(c, "models.engine.version_unknown"))
	subKey := pick(st.isRemote, "remote-sub-eng-"+eng.Path, "local-sub-eng-"+eng.Name)

	s.installedEngineRow(c, subKey, group, eng.Name, func() {
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			if variant := core.EngineVariantLabel(eng); variant != "" {
				smBadge(c, variant, stateNeutral, badgeSoft)
			}
			verEl := truncTextMiddle(c, titleVer, t.Type.Body, 600, t.Color.FgPrimary, true).MaxWidthPercent(100)
			if raw := strings.TrimSpace(eng.Version); raw != "" && raw != titleVer {
				studioTooltipVisual(c, verEl, raw)
			}
			if isDefault {
				ui.Box(c.Key("eng-sub-def-badge-" + eng.Name)).Shrink(0).AlignSelf(ui.Center).Transition(collapseTransition(c)).Children(func() {
					smBadge(c, tr(c, "models.engine.badge.default"), stateInfo, badgeSoft)
				})
			}
			if !st.isRemote {
				badgeLabel, badgeKind := s.engineBadgeState(eng)
				inlineBadge(c, badgeLabel, badgeKind, badgeOptions{Style: badgeDot, Size: sizeSM}).MinWidth(engineEligibilityBadgeMinWidth(c))
			}
			inlineBadge(c, tr(c, pick(eng.Managed, "models.engine.badge.managed", "common.badge.linked")), stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
			s.renderEngineBackendBadge(c, eng, st.isRemote)
			s.renderEngineUpdateBadge(c, eng)
		}).MinWidth(0)
		s.renderEngineSubtitle(c, eng, st.isRemote, group.DuplicateVer[dispVer])
	}, func() {
		s.renderOptionalEngineUpdateAction(c, "eng-sub-upd-slot-"+eng.Name, eng, true)
		if !st.isRemote {
			slotSz := squareIconButtonSize(c)
			ui.Box(c.Key("eng-sub-def-slot-"+eng.Name)).Size(slotSz, slotSz).Shrink(0).
				AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				if !isDefault && s.eligibility(eng.Name).State != core.EngineCheckIneligible {
					defLabel := trf(c, "models.engine.action.set_default_label", "name", eng.Name)
					outlineIconButton(c, remixicon.Star, tr(c, "models.engine.action.set_default")).
						Label(defLabel).Disabled(s.busy).OnClick(func() { s.setDefaultEngineAction(eng) })
				}
			})
		}
		s.renderEngineRowTailActions(c, st, eng)
	})
}
