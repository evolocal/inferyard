package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) openNodeConfig(nodeID string) {
	node, ok := s.findNode(nodeID)
	if !ok {
		return
	}
	s.nodes.configNodeID = nodeID
	name := strings.TrimSpace(node.Record.DisplayName)
	if nodeID == core.LocalNodeID && (name == "" || name == core.LocalNodeID) {
		name = l10n.TR("nodes.role.local")
	}
	s.nodes.configNameDraft = name
	s.nodes.configWorkspaceDraft = node.Record.WorkspaceRoot
	s.nodes.configOpen = true
}

func (s *viewState) nodeConfigDrawerError(node core.NodeSnapshot) *core.ApiError {
	if node.LastProbeErr != nil {
		return node.LastProbeErr
	}
	if node.CLIUpgrade.State == core.CLIUpgradeFailed && node.CLIUpgrade.Error != nil {
		return node.CLIUpgrade.Error
	}
	if node.DeviceSnapshot.LastError != nil && (node.Record.NodeID != core.LocalNodeID || !s.suppressOutdatedCLIError(node.DeviceSnapshot.LastError)) {
		return node.DeviceSnapshot.LastError
	}
	return nil
}

func isLocalNodeSnapshot(node core.NodeSnapshot) bool {
	return node.Record.NodeID == core.LocalNodeID || node.Record.Transport == core.NodeTransportLocal
}

func (s *viewState) renderNodeConfigStatusBar(node core.NodeSnapshot) {
	t := tokens()
	checking := s.nodeChecking(node.Record.NodeID)
	statusText, statusKind := s.nodeStatusBadge(node)
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(func() {
		smBadge(s.nodeTransportBadge(node), stateNeutral, badgeSoft)
		inlineBadge(statusText, statusKind, badgeOptions{Size: sizeSM, Style: badgeDot, Live: checking, LivePattern: dots.PatternRadar}).
			Style(style.MinWidth(nodeStatusBadgeMinWidth()))
		if ver := s.nodeCLIVersion(node); ver != "" {
			outdated := s.nodeCLIOutdated(node)
			key := pick(outdated, "nodes.cli_outdated", pick(isLocalNodeSnapshot(node), "common.builtin_core_version", "common.cli_version"))
			smBadge(trf(key, "version", ver), pick(outdated, stateWarning, stateNeutral), badgeSoft)
		}
	})
}

func (s *viewState) renderNodeConfigHeaderTools(node core.NodeSnapshot, isLocal bool) {
	nodeID := node.Record.NodeID
	checking := s.nodeChecking(nodeID)
	if visible, _ := s.nodeUpgradeVisible(node); visible {
		ui.Box().Key("node-config-upgrade-"+nodeID).Style(style.NoShrink(true), collapseTransition()).Children(func() {
			s.nodeUpgradeIconButton(node)
		})
	}
	ui.Box().Key("node-config-refresh-"+nodeID).Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
		refreshIconButton(tr("nodes.config.refresh"), checking).
			Disabled(checking).OnClick(func() { s.checkNode(nodeID); s.notify() })
	})
	var items []moreMenuItem
	if isLocal {
		items = append(items, moreMenuItem{
			Label:    tr("settings.workspace.cleanup.action"),
			Icon:     remixicon.Trash,
			Danger:   true,
			Disabled: !s.canCleanWorkspaceArtifacts(),
			OnClick:  func() { s.cleanArtifactsConfirm = true },
		})
	} else {
		items = append(items,
			moreMenuItem{
				Label:    tr("nodes.settings.clean_current"),
				Icon:     remixicon.Trash,
				Danger:   true,
				Disabled: !node.Online || s.busy,
				OnClick:  func() { s.nodes.configCleanConfirm = true },
			},
			moreMenuItem{
				Label:         tr("nodes.action.remove"),
				Icon:          remixicon.Unlink,
				Danger:        true,
				Disabled:      s.busy,
				DividerBefore: true,
				OnClick:       func() { s.requestRemoveNode(nodeID) },
			},
		)
	}
	moreMenuButton(moreMenuOptions{
		ID:    "node-config-" + nodeID,
		Items: items,
	})
}

func (s *viewState) renderNodeConfigRenameField(node core.NodeSnapshot) {
	t := tokens()
	nodeID := node.Record.NodeID
	bindSignal(&s.nodes.configNameDraft, true)
	currentName := s.nodeName(node)
	trimmed := strings.TrimSpace(s.nodes.configNameDraft)
	changed := trimmed != "" && trimmed != currentName
	commitName := func() {
		live := strings.TrimSpace(s.nodes.configNameDraft)
		if live != "" && live != s.nodeName(node) && !s.busy {
			s.saveNodeName(nodeID)
			s.notify()
		}
	}
	vStack(t.Space.Rel.Atomic, func() {
		secondaryCaption(tr("nodes.config.rename_label"))
		hRow(t.Space.Rel.Tight, func() {
			studioTextBox(&s.nodes.configNameDraft, design.TextBoxOptions{
				Placeholder: tr("nodes.pairing.display_name_placeholder"),
				OnSubmit:    commitName,
			}).Style(style.Grow(1), style.MinWidth(0)).Label(tr("nodes.config.rename_label")).
				OnFocus(func(focused bool) {
					if !focused {
						commitName()
					}
				})
			if changed {
				outlineButton(tr("nodes.config.rename_save")).Disabled(s.busy).OnClick(commitName)
			}
		})
	})
}

func (s *viewState) renderNodeConfigWorkspaceField(node core.NodeSnapshot) {
	t := tokens()
	bindSignal(&s.nodes.configWorkspaceDraft, true)
	current := strings.TrimSpace(node.Record.WorkspaceRoot)
	trimmed := strings.TrimSpace(s.nodes.configWorkspaceDraft)
	valid := nodeModelDirAbsolute(node, trimmed)
	changed := trimmed != current
	validation := pick(trimmed != "" && !valid, tr("nodes.lib.path_absolute"), "")
	canSave := node.Online && !s.busy && valid && changed
	commitWorkspace := func() {
		live := strings.TrimSpace(s.nodes.configWorkspaceDraft)
		if node.Online && !s.busy && live != strings.TrimSpace(node.Record.WorkspaceRoot) && nodeModelDirAbsolute(node, live) {
			s.saveNodeWorkspace(node, live)
			s.notify()
		}
	}
	ui.Column().Key("node-workspace-field").Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
		validatedField(validatedFieldOptions{
			Label:       tr("nodes.config.workspace_label"),
			Description: tr("nodes.config.workspace_desc"),
			Error:       validation,
			Input: func() {
				hRow(t.Space.Rel.Tight, func() {
					studioTextBox(&s.nodes.configWorkspaceDraft, design.TextBoxOptions{
						Placeholder: nodeWorkspacePlaceholder(node),
						OnSubmit:    commitWorkspace,
					}).Style(style.Grow(1), style.MinWidth(0)).Label(tr("nodes.config.workspace_label")).
						OnFocus(func(focused bool) {
							if !focused {
								commitWorkspace()
							}
						})
					if changed {
						outlineButton(tr("nodes.config.workspace_save")).Disabled(!canSave).OnClick(commitWorkspace)
					}
				})
			},
		})
	})
}

func (s *viewState) renderNodeConfigDrawerFooter(node core.NodeSnapshot, isActiveView bool) {
	nodeID := node.Record.NodeID
	button(tr("common.close")).OnClick(func() { s.nodes.configOpen = false; s.notify() })
	if !isActiveView {
		primaryButton(tr("nodes.action.switch")).OnClick(func() {
			s.selectViewNode(nodeID)
			if s.nodes.activeID == nodeID {
				s.nodes.configOpen = false
			}
			s.notify()
		})
	}
}

func (s *viewState) renderNodeConfigDrawer() {
	node, ok := s.findNode(s.nodes.configNodeID)
	if !ok {
		s.nodes.configOpen = false
	}
	title := tr("nodes.action.config")
	nodeID := ""
	isLocal := false
	isActiveView := false
	if ok {
		title = trf("nodes.config.title", "node", s.nodeName(node))
		nodeID = node.Record.NodeID
		isLocal = nodeID == core.LocalNodeID
		isActiveView = s.activeNode().Record.NodeID == nodeID
	}
	opts := drawerOptions{
		Label:      title,
		Title:      title,
		ID:         nodeID,
		CopyableID: true,
		ScrollKey:  "node-config-drawer-scroll-" + nodeID,
		Width:      currentTheme().Space(144),
	}
	if ok {
		opts.HeaderTools = func() { s.renderNodeConfigHeaderTools(node, isLocal) }
		opts.Footer = func() { s.renderNodeConfigDrawerFooter(node, isActiveView) }
	}
	drawer(&s.nodes.configOpen, opts, func(panel ui.Element) {
		panel.Key("node-config-drawer")
		if !ok {
			return
		}
		t := tokens()
		snapshot, parseErr := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
		hw := nodeHardware(snapshot)

		vStack(t.Space.Rel.Section, func() {
			s.renderNodeConfigStatusBar(node)
			s.renderNodeConfigRenameField(node)
			if !isLocal {
				s.renderNodeConfigWorkspaceField(node)
			}
			nodeErr := s.nodeConfigDrawerError(node)
			collapseReveal("node-config-err-"+nodeID, nodeErr != nil, 0, func() {
				errorRecoveryBannerForNode(nodeID, nodeErr, nil)
			})
			collapseReveal("node-config-offline-"+nodeID, !isLocal && !node.Online && !s.nodeUpgrading(node), 0, func() {
				s.renderOfflineReconnectNotice()
			})
			collapseReveal("node-config-hw-"+nodeID, len(hw) > 0 && parseErr == nil, t.Space.Rel.Group, func() {
				cardDivider()
				s.renderConfigMetricTiles(hw)
				componentFoldKeyed("node-config-hw-details-"+nodeID, tr("device.hardware.title"), func() {
					renderNodeHardwareFactGrid(hw)
				})
			})
			cardDivider()
			ui.Column().Key("node-config-conn-"+nodeID).Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
				s.renderConnectionMetadataSection(node)
			})
		}).Style(style.Padding(0, 0, t.Space.Inset.NestedY, 0))
	})
}

func renderNodeHardwareFactGrid(hw deviceObject) {
	specs := collectDeviceHardwareSpecs(hw, true)
	items := make([]factGridItem, 0, len(specs))
	for _, spec := range specs {
		items = append(items, factGridItem{
			Label:   spec.label,
			Value:   spec.value,
			Leading: spec.icon,
		})
	}
	factGrid(items, factGridOptions{MaxCols: 2, MinColWidth: 180})
}

func nodeStatusBadgeMinWidth() float32 {
	c := ui.Current()
	return dotBadgeMinWidth(c.Theme().Rem(.86), 12+tokens().Space.Rel.Atomic,
		tr("nodes.status.checking"), tr("nodes.remote.offline"), tr("nodes.remote.online"), trf("nodes.status.online_ms", "ms", 999))
}

func (s *viewState) renderOfflineReconnectNotice() {
	t := tokens()
	scale := stateScale(stateWarning)
	applyNeutralNoticeStrip(ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight)), scale, false).Children(func() {
		ui.Row().Style(style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Box().Style(style.NoShrink(true)).Children(func() {
				design.Icon(remixicon.Clock).Style(style.Width(15), style.Height(15), style.TextColor(semanticAccentColor(scale))).Role(ui.RoleNone)
			})
			prettyText(tr("nodes.config.offline_banner")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0))
		})
		s.nodeCopyCommandStrip(nodeReconnectCommand, "nodes.config.reconnect_copy", t.Space.Rel.Atomic, false)
	})
}

func (s *viewState) renderConfigMetricTiles(hw deviceObject) {
	t := tokens()
	missing := tr("common.unknown")
	cpuModel := deviceMeasurementFor(hw, "cpu_model", false)
	cpuSub := ""
	if cores := hw.valueWithMissing("logical_cpus", ""); cores != "" {
		cpuSub = trf("common.gpu_cores", "cores", cores)
	}
	gpuTitle, gpuSub := "—", ""
	gpuObj := hw.object("gpu")
	devices := gpuObj.list("devices")
	if len(devices) > 0 {
		first := deviceItem(devices[0])
		gpuTitle = first.valueFor("name")
		if len(devices) > 1 {
			gpuTitle = fmt.Sprintf("%d× %s", len(devices), gpuTitle)
		}
		if vram := deviceBytesFor(first["memory_total_bytes"]); vram != missing {
			gpuSub = pick(len(devices) > 1, fmt.Sprintf("%d × %s", len(devices), vram), vram)
		} else if first.flag("metal_supported") || hw.flag("apple_silicon") {
			gpuSub = tr("nodes.config.tile.unified_metal")
		}
	} else {
		gpuSub = emptyGPUReasonLabel(gpuObj)
	}
	memTotal := deviceMeasurementFor(hw, "memory_total_bytes", true)
	memSub := ""
	if avail := deviceBytesFor(hw["memory_available_bytes"]); avail != missing {
		memSub = avail
	}
	diskFree := deviceMeasurementFor(hw, "disk_free_bytes", true)

	cpuHint := pick(hw.flag("apple_silicon"), "apple "+cpuModel, cpuModel)
	gpuHint := gpuTitle
	if len(devices) > 0 && (deviceItem(devices[0]).flag("metal_supported") || hw.flag("apple_silicon")) {
		gpuHint = "apple " + gpuHint
	}
	brandIcon := func(hint string) func() {
		if svg, _ := resolveBrandHardwareIcon(hint); svg != nil {
			return func() { renderBrandHardwareIcon(hint, 15, remixicon.Cpu, t.Color.FgPrimary) }
		}
		return nil
	}
	host := ui.Box().Key("node-config-metric-tiles").Style(style.Width(style.Fill), style.MinWidth(0))
	cols := gridColumnsForWidth(containerWidth(host, 512), 200, t.Space.Rel.Tight, 2)
	host.Children(func() {
		ui.Box().Style(style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Tight)).Children(func() {
			serviceMetricTileWithIcon(serviceMetricTileSpec{Radius: t.Radius.Inset, Label: tr("nodes.config.tile.cpu"), Value: cpuModel, Sub: cpuSub, Icon: brandIcon(cpuHint)})
			serviceMetricTileWithIcon(serviceMetricTileSpec{Radius: t.Radius.Inset, Label: tr("nodes.config.tile.gpu"), Value: gpuTitle, Sub: gpuSub, Tabular: true, Icon: brandIcon(gpuHint)})
			serviceMetricTile(t.Radius.Inset, tr("nodes.config.tile.memory"), memTotal, memSub, true)
			serviceMetricTile(t.Radius.Inset, tr("nodes.config.tile.disk"), diskFree, "", true)
		})
	})
}

func (s *viewState) renderConnectionMetadataSection(node core.NodeSnapshot) {
	t := tokens()
	missing := tr("common.unknown")
	nodeID := node.Record.NodeID
	valOrMissing := func(v string) string { return cmp.Or(strings.TrimSpace(v), missing) }

	var osIcon func()
	if osHint := nodeOSHint(node); osHint != "" {
		osIcon = func() { renderBrandOSIcon(osHint, 14, t.Color.FgPrimary) }
	}
	items := []factGridItem{
		{Label: tr("nodes.config.field.hostname"), Value: valOrMissing(node.Record.Hostname), Monospace: true, SingleLine: true},
		{Label: tr("nodes.config.field.platform"), Value: valOrMissing(nodeTargetPlatform(node)), Leading: osIcon},
	}
	if addr := cmp.Or(node.Record.LastRemoteAddr, node.Record.SSHCommandSafe); addr != "" {
		items = append(items, factGridItem{
			Label: tr("nodes.config.field.endpoint"), Value: addr,
			Monospace: true, SingleLine: true, Copyable: true, FullWidth: true,
		})
	}
	if nodeID != core.LocalNodeID {
		if node.Record.AutostartInstalled != nil {
			items = append(items, factGridItem{
				Label: tr("nodes.config.field.autostart"),
				Value: tr(pick(*node.Record.AutostartInstalled, "nodes.config.autostart_on", "common.not_installed")),
			})
		}
		if !node.Record.PairedAt.IsZero() {
			items = append(items, factGridItem{
				Label: tr("nodes.config.field.paired_at"),
				Value: node.Record.PairedAt.UTC().Format("2006-01-02 15:04 UTC"),
			})
		}
		seen := missing
		if node.Record.LastSeenAt != nil && !node.Record.LastSeenAt.IsZero() {
			lastSeen := *node.Record.LastSeenAt
			seen = s.formatNodeAgo(lastSeen) + " (" + lastSeen.UTC().Format("2006-01-02 15:04 UTC") + ")"
		}
		items = append(items, factGridItem{Label: tr("nodes.config.field.last_seen"), Value: seen})
	}
	if node.DeviceSnapshot.CapturedAt != nil {
		if captured := strings.TrimSpace(*node.DeviceSnapshot.CapturedAt); captured != "" {
			items = append(items, factGridItem{Label: tr("nodes.config.field.captured_at"), Value: captured, SingleLine: true})
		}
	}
	vStack(t.Space.Rel.Group, func() {
		heading(tr("nodes.config.section.conn"), 3)
		factGrid(items, factGridOptions{MaxCols: 2, MinColWidth: 180})
	})
}
