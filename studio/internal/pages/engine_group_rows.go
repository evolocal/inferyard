package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderInstalledEngineGroupsList(st enginesTabState) {
	t := tokens()
	groups := s.groupInstalledEngines(st)
	nodeID := st.node.Record.NodeID
	applyMaterial(ui.Column().Style(style.MinWidth(0), style.Width(style.Fill), style.Padding(t.Space.Inset.ControlY, t.Card.PaddingX), style.Gap(0)), materialCard).Children(func() {
		staggerColumn("library-installed-engines-list", 0, func(items *staggerList) {
			for i, grp := range groups {
				idx, group := i, grp
				itemKey := pick(st.isRemote, "remote-"+nodeID+"-"+group.FamilyID, "local-"+group.FamilyID)
				items.item("inst-eng-grp-"+itemKey, func() {
					if idx > 0 {
						cardDivider()
					}
					if len(group.Engines) == 1 {
						s.installedSingleEngineRow(st, group, group.Engines[0])
					} else {
						s.installedEngineGroupBlock(st, group)
					}
				})
			}
		})
	})
}

func renderEngineVersionBadge(eng core.EngineAsset, keyPrefix string) {
	disp := core.EngineDisplayVersion(eng)
	if disp == "" {
		return
	}
	raw := strings.TrimSpace(eng.Version)
	ui.Box().Key(keyPrefix+eng.Name).Style(style.NoShrink(true), style.AlignSelf(style.Center), siblingPositionTransition()).Children(func() {
		badge := smBadge(disp, stateNeutral, badgeSoft)
		if raw != "" && raw != disp {
			studioTooltipVisual(badge, raw)
		}
	})
}

func (s *viewState) renderEngineInstallMoreButton(group engineFamilyGroup, isRemote bool, node core.NodeSnapshot) {
	if group.CatalogFamilyID == "" {
		return
	}
	label := trf("models.engine.action.install_other_version_label", "name", group.Title)
	outlineIconButton(remixicon.Plus, label).Label(label).
		Disabled(s.busy || (isRemote && !node.Online)).
		OnClick(func() {
			s.openEngineInstallDrawer(group.CatalogFamilyID, isRemote)
			s.notify()
		})
}

func (s *viewState) renderEngineBackendBadge(eng core.EngineAsset, isRemote bool) {
	backend := s.engineComputeBackend(eng)
	backendLabel := strings.TrimSpace(core.ComputeBackendLabel(backend))
	if backendLabel == "" {
		return
	}
	if isRemote {
		computeBackendBadge(backend)
		return
	}
	inlineBadge(backendLabel, stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
}

func (s *viewState) renderEngineSubtitle(eng core.EngineAsset, isRemote, showDisambiguator bool) {
	if isRemote {
		truncText(eng.Path, tokens().Type.Caption, 400, tokens().Color.FgSecondary, true).TruncateMiddle()
		return
	}
	secondaryCaption(s.engineCleanSubtitle(eng, showDisambiguator))
}

func (s *viewState) renderEngineRowTailActions(st enginesTabState, eng core.EngineAsset) {
	if !st.isRemote && eng.Kind == "local_installation" && !eng.Managed {
		outlineIconButton(remixicon.Unlink, trf("models.action.unlink_engine_label", "name", eng.Name)).
			Disabled(s.busy).OnClick(func() { s.removeInstallationWithUndo(eng.Path) })
	}
	if st.isRemote {
		if eng.Deletable {
			dangerIconButton(remixicon.Trash, tr("nodes.lib.delete_remote_asset")).
				Label(tr("nodes.lib.delete_remote_asset") + " · " + eng.Name).
				Disabled(!st.node.Online || s.busy).
				OnClick(func() {
					s.openRemoteDeleteConfirm(st.pending, st.node.Record.NodeID, "engine", eng.Name, eng.Path, eng.DeletePath, nil)
					s.notify()
				})
		}
		return
	}
	s.assetRowActions(assetDeleteTarget{kind: "engine", name: eng.Name, path: eng.Path, family: eng.Family}, eng.Deletable, st.pending)
}

func (s *viewState) hasVisibleEngineUpdateAction(eng core.EngineAsset) bool {
	upd, ok := s.activeEngineUpdateMap()[eng.Name]
	return ok && upd.HasUpdate && !upd.LatestInstalled && (upd.IsComponentRepairOnly() || strings.TrimSpace(upd.LatestVersion) != "")
}

func (s *viewState) renderOptionalEngineUpdateAction(key string, eng core.EngineAsset, show bool) {
	slotSz := squareIconButtonSize()
	ui.Box().Key(key).Style(style.Width(slotSz), style.Height(slotSz), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		if show && s.hasVisibleEngineUpdateAction(eng) {
			s.renderEngineUpdateAction(eng)
		}
	})
}

func (s *viewState) installedEngineRow(key string, group engineFamilyGroup, versionName string, details, actions func()) {
	t := tokens()
	sub := versionName != ""
	row := ui.Row().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(pick(sub, float32(9), float32(11)), 0))
	stacked := compactForWidth(containerWidth(row, 0), 690)
	if stacked {
		row.Style(style.Direction(style.Vertical), style.Align(style.Stretch), style.Gap(t.Space.Rel.Tight))
	}
	row.Children(func() {
		infoAttrs := []style.Attr{style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group)}
		if !stacked {
			infoAttrs = append(infoAttrs, style.Grow(1))
		}
		info := ui.Row().Style(infoAttrs...)
		info.Children(func() {
			if !sub {
				engineIconBox(group.Title+" "+group.FamilyID, 34, t.Radius.Control)
			}
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(details)
		})
		toolAttrs := []style.Attr{style.NoShrink(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Group)}
		if stacked {
			toolAttrs = append(toolAttrs, style.Wrap(true))
		}
		tools := ui.Row().Style(toolAttrs...)
		tools.Children(func() {
			studioTooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), actions)
			s.renderSupportedModelsButton(group, versionName)
		})
	})
}

func (s *viewState) installedSingleEngineRow(st enginesTabState, group engineFamilyGroup, eng core.EngineAsset) {
	t := tokens()
	rowKey := pick(st.isRemote, "remote-inst-eng-"+eng.Path, "local-inst-eng-"+eng.Name)
	s.installedEngineRow(rowKey, group, "", func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			truncTextMiddle(group.Title, t.Type.Body, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			if variant := core.EngineVariantLabel(eng); variant != "" {
				smBadge(variant, stateNeutral, badgeSoft)
			}
			renderEngineVersionBadge(eng, "eng-ver-badge-")
			if !st.isRemote {
				badgeLabel, badgeKind := s.engineBadgeState(eng)
				inlineBadge(badgeLabel, badgeKind, badgeOptions{Style: badgeDot, Size: sizeSM}).Style(style.MinWidth(engineEligibilityBadgeMinWidth()))
			}
			inlineBadge(tr(pick(eng.Managed, "models.engine.badge.managed", "common.badge.linked")), stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
			s.renderEngineBackendBadge(eng, st.isRemote)
			s.renderEngineUpdateBadge(eng)
		}).Style(style.MinWidth(0))
		s.renderEngineSubtitle(eng, st.isRemote, false)
	}, func() {
		s.renderOptionalEngineUpdateAction("eng-update-slot-"+eng.Name, eng, true)
		s.renderEngineInstallMoreButton(group, st.isRemote, st.node)
		s.engineHomepageButton(eng)
		s.renderEngineRowTailActions(st, eng)
	})
}

func (s *viewState) renderGroupCollapsedSummaryBadges(group engineFamilyGroup, isRemote bool) {
	if len(group.Variants) > 0 {
		smBadge(trf("models.engine.summary.with_variant", "variants", strings.Join(group.Variants, " / ")), stateNeutral, badgeSoft)
	}
	switch {
	case group.HasPrimaryUpdate && group.UpdateCount > 1:
		upd := s.activeEngineUpdateMap()[group.Primary.Name]
		dispVer := displayEngineUpdateVersion(group.Primary, upd.LatestVersion)
		label := trf("models.engine.update_available_more", "version", dispVer, "more", strconv.Itoa(group.UpdateCount-1))
		badge := smBadge(label, stateInfo, badgeSoft)
		studioTooltipVisual(badge, trf("models.engine.summary.updates_available", "count", group.UpdateCount))
	case group.HasPrimaryUpdate:
		s.renderEngineUpdateBadge(group.Primary)
	case group.UpdateCount > 0:
		smBadge(trf("models.engine.summary.updates_available", "count", group.UpdateCount), stateInfo, badgeSoft)
	}
	if !isRemote && group.UnavailableCount > 0 && s.eligibility(group.Primary.Name).State != core.EngineCheckIneligible {
		smBadge(trf("models.engine.summary.unavailable_count", "count", group.UnavailableCount), stateDanger, badgeSoft)
	}
}

func (s *viewState) renderEngineGroupHeaderSubtitle(st enginesTabState, group engineFamilyGroup, expanded bool) {
	primary := group.Primary
	if expanded {
		ver := core.EngineDisplayVersion(primary)
		if ver != "" {
			secondaryCaption(trf("models.engine.expanded_summary", "count", strconv.Itoa(len(group.Engines)), "version", ver))
		} else {
			secondaryCaption(trf("models.engine.expanded_summary_plain", "count", strconv.Itoa(len(group.Engines))))
		}
		return
	}
	if st.isRemote {
		truncText(primary.Path, tokens().Type.Caption, 400, tokens().Color.FgSecondary, true).TruncateMiddle()
		return
	}
	var hint string
	if group.CleanableCount > 0 {
		hint = trf("models.engine.cleanup.subtitle_hint", "count", group.CleanableCount)
	}
	secondaryCaption(s.engineCleanSubtitle(primary, group.DuplicateVer[core.EngineDisplayVersion(primary)], hint))
}

func (s *viewState) renderEngineGroupHeader(st enginesTabState, group engineFamilyGroup, expanded bool) {
	t, primary := tokens(), group.Primary
	s.installedEngineRow("eng-grp-hdr-"+group.FamilyID, group, "", func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			truncTextMiddle(group.Title, t.Type.Body, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			if !expanded {
				renderEngineVersionBadge(primary, "eng-grp-primary-ver-")
				if !st.isRemote {
					badgeLabel, badgeKind := s.engineBadgeState(primary)
					inlineBadge(badgeLabel, badgeKind, badgeOptions{Style: badgeDot, Size: sizeSM}).Style(style.MinWidth(engineEligibilityBadgeMinWidth()))
				}
				s.renderEngineBackendBadge(primary, st.isRemote)
				s.renderGroupCollapsedSummaryBadges(group, st.isRemote)
			} else if len(group.Variants) > 0 {
				smBadge(trf("models.engine.summary.with_variant", "variants", strings.Join(group.Variants, " / ")), stateNeutral, badgeSoft)
			}
		}).Style(style.MinWidth(0))
		s.renderEngineGroupHeaderSubtitle(st, group, expanded)
	}, func() {
		s.renderOptionalEngineUpdateAction("eng-grp-upd-slot-"+group.FamilyID, primary, !expanded)
		toggleText := trf("models.engine.versions_count", "count", strconv.Itoa(len(group.Engines)))
		toggleAria := trf(pick(expanded, "models.engine.collapse_versions_label", "models.engine.expand_versions_label"),
			"name", group.Title, "count", strconv.Itoa(len(group.Engines)))
		sizedIconLabelButton(design.ButtonSecondary, sizeMD, buttonIconTrailing, pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown), toggleText).
			Style(style.AlignSelf(style.Center)).Label(toggleAria).OnClick(func() {
			st.expandedGroups[group.FamilyID] = !expanded
			s.notify()
		})
		s.renderEngineInstallMoreButton(group, st.isRemote, st.node)
		s.engineHomepageButton(primary)
	})
}

func (s *viewState) renderEngineGroupSubList(st enginesTabState, group engineFamilyGroup) {
	t := tokens()
	ui.Box().Style(style.Width(style.Fill), style.Padding(0, 0, t.Space.Inset.NestedX, t.Space.Scale.S12)).Children(func() {
		sunkenColumn(t.Space.Inset.ControlY, t.Space.Inset.NestedX, 0, func() {
			collapseReveal("eng-grp-cleanup-"+group.FamilyID, !st.isRemote && group.CleanableCount > 0, 0, func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
					secondaryCaption(trf("models.engine.cleanup.bar_summary", "count", group.CleanableCount)).Style(style.Grow(1), style.MinWidth(0))
					cleanLabel := trf("models.engine.action.cleanup_old", "count", strconv.Itoa(group.CleanableCount))
					cleanAria := trf("models.engine.action.cleanup_old_label", "name", group.Title, "count", strconv.Itoa(group.CleanableCount))
					tactileLabeledButton(labeledActionQuietDanger, remixicon.Trash, cleanLabel).
						Style(style.AlignSelf(style.Center)).Label(cleanAria).Disabled(s.busy || st.cleanupPending.inspecting).
						OnClick(func() {
							s.openEngineCleanupConfirm(st.cleanupPending, group.FamilyID, group.Title)
							s.notify()
						})
				})
				cardDivider()
			})
			for i, eng := range group.Engines {
				ui.Column().Key("eng-sub-item-"+pick(st.isRemote, eng.Path, eng.Name)).Style(style.Width(style.Fill), style.Gap(0), siblingPositionTransition()).Children(func() {
					if i > 0 {
						cardDivider()
					}
					s.installedEngineVersionSubRow(st, group, eng)
				})
			}
		}).Style(sizeHeightTransition())
	})
}

func (s *viewState) installedEngineGroupBlock(st enginesTabState, group engineFamilyGroup) {
	expanded := st.expandedGroups[group.FamilyID]
	ui.Column().Key("eng-grp-col-"+group.FamilyID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)).Children(func() {
		s.renderEngineGroupHeader(st, group, expanded)
		revealKey := "eng-grp-versions-" + pick(st.isRemote, st.node.Record.NodeID+"-", "local-") + group.FamilyID
		collapseReveal(revealKey, expanded, 0, func() { s.renderEngineGroupSubList(st, group) })
	})
}

func (s *viewState) installedEngineVersionSubRow(st enginesTabState, group engineFamilyGroup, eng core.EngineAsset) {
	t := tokens()
	isDefault := group.DefaultNames[eng.Name]
	dispVer := core.EngineDisplayVersion(eng)
	titleVer := cmp.Or(dispVer, core.EngineDisambiguatorLabel(eng), tr("models.engine.version_unknown"))
	subKey := pick(st.isRemote, "remote-sub-eng-"+eng.Path, "local-sub-eng-"+eng.Name)

	s.installedEngineRow(subKey, group, eng.Name, func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			if variant := core.EngineVariantLabel(eng); variant != "" {
				smBadge(variant, stateNeutral, badgeSoft)
			}
			verEl := truncTextMiddle(titleVer, t.Type.Body, 600, t.Color.FgPrimary, true).Style(style.MaxWidth(style.Percent(100)))
			if raw := strings.TrimSpace(eng.Version); raw != "" && raw != titleVer {
				studioTooltipVisual(verEl, raw)
			}
			if isDefault {
				ui.Box().Key("eng-sub-def-badge-"+eng.Name).Style(style.NoShrink(true), style.AlignSelf(style.Center), collapseTransition()).Children(func() {
					smBadge(tr("models.engine.badge.default"), stateInfo, badgeSoft)
				})
			}
			if !st.isRemote {
				badgeLabel, badgeKind := s.engineBadgeState(eng)
				inlineBadge(badgeLabel, badgeKind, badgeOptions{Style: badgeDot, Size: sizeSM}).Style(style.MinWidth(engineEligibilityBadgeMinWidth()))
			}
			inlineBadge(tr(pick(eng.Managed, "models.engine.badge.managed", "common.badge.linked")), stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
			s.renderEngineBackendBadge(eng, st.isRemote)
			s.renderEngineUpdateBadge(eng)
		}).Style(style.MinWidth(0))
		s.renderEngineSubtitle(eng, st.isRemote, group.DuplicateVer[dispVer])
	}, func() {
		s.renderOptionalEngineUpdateAction("eng-sub-upd-slot-"+eng.Name, eng, true)
		if !st.isRemote {
			slotSz := squareIconButtonSize()
			ui.Box().Key("eng-sub-def-slot-"+eng.Name).Style(style.Width(slotSz), style.Height(slotSz), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				if !isDefault && s.eligibility(eng.Name).State != core.EngineCheckIneligible {
					defLabel := trf("models.engine.action.set_default_label", "name", eng.Name)
					outlineIconButton(remixicon.Star, tr("models.engine.action.set_default")).
						Label(defLabel).Disabled(s.busy).OnClick(func() { s.setDefaultEngineAction(eng) })
				}
			})
		}
		s.renderEngineRowTailActions(st, eng)
	})
}
