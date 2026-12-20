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
	t := design.TokensOf()
	groups := s.groupInstalledEngines(st)
	nodeID := st.node.Record.NodeID
	design.ApplyMaterial(ui.Column().Style(style.MinWidth(0), style.Width(style.Fill), style.Padding(t.Space.Inset.ControlY, 0), style.Gap(0)), design.MaterialCard).Children(func() {
		staggerColumn("library-installed-engines-list", 0, func(items *design.StaggerList) {
			for i, grp := range groups {
				idx, group := i, grp
				itemKey := pick(st.isRemote, "remote-"+nodeID+"-"+group.FamilyID, "local-"+group.FamilyID)
				items.Item("inst-eng-grp-"+itemKey, func() {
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

func (s *viewState) renderEngineSubtitleLine(parts []string) {
	t := design.TokensOf()
	text := joinParts(parts)
	if text == "" {
		return
	}
	truncTextMiddle(text, t.Type.Caption, 400, t.Color.FgSecondary, true).Style(style.Width(style.Fill))
}

func (s *viewState) engineOverflowMenuItems(st enginesTabState, group engineFamilyGroup, eng core.EngineAsset, includeInstallMore, includeSetDefault bool) []moreMenuItem {
	var items []moreMenuItem
	if includeInstallMore && group.CatalogFamilyID != "" {
		items = append(items, moreMenuItem{
			Label:    tr("models.engine.action.install_other_version"),
			Icon:     remixicon.Plus,
			Disabled: s.busy || (st.isRemote && !st.node.Online),
			OnClick: func() {
				s.openEngineInstallDrawer(group.CatalogFamilyID, st.isRemote)
			},
		})
	}
	if includeSetDefault && !st.isRemote && s.eligibility(eng.Name).State != core.EngineCheckIneligible {
		items = append(items, moreMenuItem{
			Label:    tr("models.engine.action.set_default"),
			Icon:     remixicon.Star,
			Disabled: s.busy,
			OnClick:  func() { s.setDefaultEngineAction(eng) },
		})
	}
	if homepage := core.EngineFamilyHomepageURL(eng.Family, eng.Name, eng.Version, eng.Distribution); homepage != "" {
		items = append(items, moreMenuItem{
			Label:   trf("models.engine.action.homepage_label", "name", eng.Name),
			Icon:    remixicon.Globe,
			OnClick: func() { s.openDownloadURL(eng.Name, homepage) },
		})
	}
	if !st.isRemote && eng.Path != "" {
		items = append(items, moreMenuItem{
			Label:    tr("models.card.open_dir_action"),
			Icon:     remixicon.FolderOpen,
			Disabled: s.busy,
			OnClick:  func() { s.revealAsset("engine", eng.Name) },
		})
	}
	if !st.isRemote && eng.Kind == "local_installation" && !eng.Managed {
		items = append(items, moreMenuItem{
			Label:         trf("models.action.unlink_engine_label", "name", eng.Name),
			Icon:          remixicon.Unlink,
			Disabled:      s.busy,
			DividerBefore: len(items) > 0,
			OnClick:       func() { s.removeInstallationWithUndo(eng.Path) },
		})
	}
	if eng.Deletable {
		if st.isRemote {
			items = append(items, moreMenuItem{
				Label:         tr("nodes.lib.delete_remote_asset"),
				Icon:          remixicon.Trash,
				Danger:        true,
				Disabled:      !st.node.Online || s.busy,
				DividerBefore: len(items) > 0,
				OnClick: func() {
					s.openRemoteDeleteConfirm(st.pending, st.node.Record.NodeID, "engine", eng.Name, eng.Path, eng.DeletePath, nil)
				},
			})
		} else {
			items = append(items, moreMenuItem{
				Label:         trf("models.action.delete_label", "name", eng.Name),
				Icon:          remixicon.Trash,
				Danger:        true,
				Disabled:      s.busy || st.pending.inspecting,
				DividerBefore: len(items) > 0,
				OnClick: func() {
					s.openDeleteConfirm(st.pending, assetDeleteTarget{kind: "engine", name: eng.Name, path: eng.Path, family: eng.Family})
				},
			})
		}
	}
	return items
}

func (s *viewState) hasVisibleEngineUpdateAction(eng core.EngineAsset) bool {
	upd, ok := s.activeEngineUpdateMap()[eng.Name]
	return ok && upd.HasUpdate && !upd.LatestInstalled && (upd.IsComponentRepairOnly() || strings.TrimSpace(upd.LatestVersion) != "")
}

const engineRowIconSize float32 = 34

func (s *viewState) installedEngineRow(key string, group engineFamilyGroup, versionName string, details, actions func()) {
	t := design.TokensOf()
	sub := versionName != ""
	padY := pick(sub, t.Space.Inset.NestedY, t.Space.Inset.NestedX)
	padX := pick(sub, float32(0), t.Card.PaddingX)
	row := ui.Row().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(padY, padX))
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
				engineIconBox(group.Title+" "+group.FamilyID, engineRowIconSize, t.Radius.Control)
			}
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(details)
		})
		toolAttrs := []style.Attr{style.NoShrink(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)}
		if stacked {
			toolAttrs = append(toolAttrs, style.Wrap(true))
		}
		tools := ui.Row().Style(toolAttrs...)
		tools.Children(func() {
			actionAttrs := []style.Attr{style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)}
			if stacked {
				actionAttrs = append(actionAttrs, style.Wrap(true), style.Justify(style.End), style.MaxWidth(style.Percent(100)))
			}
			design.TooltipGroup(ui.Row().Style(actionAttrs...), actions)
		})
	})
}

func (s *viewState) installedSingleEngineRow(st enginesTabState, group engineFamilyGroup, eng core.EngineAsset) {
	t := design.TokensOf()
	rowKey := pick(st.isRemote, "remote-inst-eng-"+eng.Path, "local-inst-eng-"+eng.Name)
	s.installedEngineRow(rowKey, group, "", func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			truncTextMiddle(group.Title, t.Type.Body, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			if !st.isRemote {
				badgeLabel, badgeKind := s.engineBadgeState(eng)
				inlineBadge(badgeLabel, badgeKind, badgeOptions{Style: badgeDot, Size: design.SizeSM}).Style(style.MinWidth(engineEligibilityBadgeMinWidth()))
			}
			s.renderEngineUpdateBadge(eng)
		}).Style(style.MinWidth(0))
		s.renderEngineSubtitleLine(s.engineMetaSubtitleParts(eng, st.isRemote, false, false))
	}, func() {
		if s.hasVisibleEngineUpdateAction(eng) {
			s.renderEngineUpdateAction(eng)
		}
		s.renderSupportedModelsButton(group, "")
		moreMenuButton(moreMenuOptions{
			ID:      "eng-single-" + rowKey,
			Tooltip: tr("common.more") + " · " + eng.Name,
			Items:   s.engineOverflowMenuItems(st, group, eng, true, false),
		})
	})
}

func (s *viewState) renderGroupCollapsedStatusSignal(group engineFamilyGroup, isRemote bool) {
	switch {
	case group.HasPrimaryUpdate && group.UpdateCount > 1:
		upd := s.activeEngineUpdateMap()[group.Primary.Name]
		dispVer := displayEngineUpdateVersion(group.Primary, upd.LatestVersion)
		label := trf("models.engine.update_available_more", "version", dispVer, "more", strconv.Itoa(group.UpdateCount-1))
		badge := smBadge(label, design.StateInfo, badgeSoft)
		design.TooltipVisual(badge, trf("models.engine.summary.updates_available", "count", group.UpdateCount))
	case group.HasPrimaryUpdate:
		s.renderEngineUpdateBadge(group.Primary)
	case group.UpdateCount > 0:
		smBadge(trf("models.engine.summary.updates_available", "count", group.UpdateCount), design.StateInfo, badgeSoft)
	case !isRemote && group.UnavailableCount > 0 && s.eligibility(group.Primary.Name).State != core.EngineCheckIneligible:
		smBadge(trf("models.engine.summary.unavailable_count", "count", group.UnavailableCount), design.StateDanger, badgeSoft)
	}
}

func (s *viewState) renderEngineGroupHeaderSubtitle(st enginesTabState, group engineFamilyGroup, expanded bool) {
	primary := group.Primary
	if expanded {
		var parts []string
		if ver := core.EngineDisplayVersion(primary); ver != "" {
			parts = append(parts, trf("models.engine.expanded_summary", "count", strconv.Itoa(len(group.Engines)), "version", ver))
		} else {
			parts = append(parts, trf("models.engine.expanded_summary_plain", "count", strconv.Itoa(len(group.Engines))))
		}
		if len(group.Variants) > 0 {
			parts = append(parts, strings.Join(group.Variants, " / "))
		}
		s.renderEngineSubtitleLine(parts)
		return
	}
	var extra []string
	if len(group.Variants) > 0 {
		extra = append(extra, trf("models.engine.summary.with_variant", "variants", strings.Join(group.Variants, " / ")))
	}
	if !st.isRemote && group.CleanableCount > 0 {
		extra = append(extra, trf("models.engine.cleanup.subtitle_hint", "count", group.CleanableCount))
	}
	s.renderEngineSubtitleLine(s.engineMetaSubtitleParts(primary, st.isRemote, false, group.DuplicateVer[core.EngineDisplayVersion(primary)], extra...))
}

func (s *viewState) renderEngineGroupHeader(st enginesTabState, group engineFamilyGroup, expanded bool) {
	t, primary := design.TokensOf(), group.Primary
	s.installedEngineRow("eng-grp-hdr-"+group.FamilyID, group, "", func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			truncTextMiddle(group.Title, t.Type.Body, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			if !expanded {
				if !st.isRemote {
					badgeLabel, badgeKind := s.engineBadgeState(primary)
					inlineBadge(badgeLabel, badgeKind, badgeOptions{Style: badgeDot, Size: design.SizeSM}).Style(style.MinWidth(engineEligibilityBadgeMinWidth()))
				}
				s.renderGroupCollapsedStatusSignal(group, st.isRemote)
			}
		}).Style(style.MinWidth(0))
		s.renderEngineGroupHeaderSubtitle(st, group, expanded)
	}, func() {
		if !expanded && s.hasVisibleEngineUpdateAction(primary) {
			s.renderEngineUpdateAction(primary)
		}
		toggleText := trf("models.engine.versions_count", "count", strconv.Itoa(len(group.Engines)))
		toggleAria := trf(pick(expanded, "models.engine.collapse_versions_label", "models.engine.expand_versions_label"),
			"name", group.Title, "count", strconv.Itoa(len(group.Engines)))
		sizedIconLabelButton(design.ButtonSecondary, design.SizeMD, buttonIconTrailing, pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown), toggleText).
			Style(style.AlignSelf(style.Center)).Label(toggleAria).OnClick(func() {
			st.expandedGroups[group.FamilyID] = !expanded
			s.notify()
		})
		s.renderSupportedModelsButton(group, "")
		var menuItems []moreMenuItem
		if group.CatalogFamilyID != "" {
			menuItems = append(menuItems, moreMenuItem{
				Label:    tr("models.engine.action.install_other_version"),
				Icon:     remixicon.Plus,
				Disabled: s.busy || (st.isRemote && !st.node.Online),
				OnClick:  func() { s.openEngineInstallDrawer(group.CatalogFamilyID, st.isRemote) },
			})
		}
		if homepage := core.EngineFamilyHomepageURL(primary.Family, primary.Name, primary.Version, primary.Distribution); homepage != "" {
			menuItems = append(menuItems, moreMenuItem{
				Label:   trf("models.engine.action.homepage_label", "name", primary.Name),
				Icon:    remixicon.Globe,
				OnClick: func() { s.openDownloadURL(primary.Name, homepage) },
			})
		}
		moreMenuButton(moreMenuOptions{
			ID:      "eng-grp-more-" + group.FamilyID,
			Tooltip: tr("common.more") + " · " + group.Title,
			Items:   menuItems,
		})
	})
}

func (s *viewState) renderEngineGroupSubList(st enginesTabState, group engineFamilyGroup) {
	t := design.TokensOf()
	ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)).Children(func() {
		cardDivider()
		ui.Column().Style(
			style.Width(style.Fill), style.MinWidth(0), style.Gap(0),
			style.Background(t.Color.Sunken),
			style.PaddingStart(t.Card.PaddingX+engineRowIconSize+t.Space.Rel.Group),
			style.PaddingEnd(t.Card.PaddingX),
			style.PaddingY(t.Space.Inset.ControlY),
			sizeHeightTransition(),
		).Children(func() {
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
		})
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
	t := design.TokensOf()
	isDefault := group.DefaultNames[eng.Name]
	dispVer := core.EngineDisplayVersion(eng)
	titleVer := cmp.Or(dispVer, core.EngineDisambiguatorLabel(eng), tr("models.engine.version_unknown"))
	subKey := pick(st.isRemote, "remote-sub-eng-"+eng.Path, "local-sub-eng-"+eng.Name)

	s.installedEngineRow(subKey, group, eng.Name, func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			verEl := truncTextMiddle(titleVer, t.Type.Body, 600, t.Color.FgPrimary, true).Style(style.MaxWidth(style.Percent(100)))
			if raw := strings.TrimSpace(eng.Version); raw != "" && raw != titleVer {
				design.TooltipVisual(verEl, raw)
			}
			if !st.isRemote {
				badgeLabel, badgeKind := s.engineBadgeState(eng)
				inlineBadge(badgeLabel, badgeKind, badgeOptions{Style: badgeDot, Size: design.SizeSM}).Style(style.MinWidth(engineEligibilityBadgeMinWidth()))
			}
			s.renderEngineUpdateBadge(eng)
		}).Style(style.MinWidth(0))
		subParts := s.engineMetaSubtitleParts(eng, st.isRemote, isDefault, group.DuplicateVer[dispVer])
		if len(subParts) > 0 && dispVer != "" && subParts[0] == dispVer {
			subParts = subParts[1:]
		}
		s.renderEngineSubtitleLine(subParts)
	}, func() {
		hasUpd := s.hasVisibleEngineUpdateAction(eng)
		canSetDefault := !st.isRemote && !isDefault && s.eligibility(eng.Name).State != core.EngineCheckIneligible
		if hasUpd {
			s.renderEngineUpdateAction(eng)
		} else if canSetDefault {
			defLabel := trf("models.engine.action.set_default_label", "name", eng.Name)
			outlineIconButton(remixicon.Star, tr("models.engine.action.set_default")).
				Label(defLabel).Disabled(s.busy).OnClick(func() { s.setDefaultEngineAction(eng) })
		}
		s.renderSupportedModelsButton(group, eng.Name)
		moreMenuButton(moreMenuOptions{
			ID:      "eng-sub-" + subKey,
			Tooltip: tr("common.more") + " · " + eng.Name,
			Items:   s.engineOverflowMenuItems(st, group, eng, false, canSetDefault && hasUpd),
		})
	})
}
