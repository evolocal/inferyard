package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) renderNodeConfigStatusBar(c *ui.Context, node core.NodeSnapshot) {
	t := tokens(c)
	nodeID := node.Record.NodeID
	checking := s.nodeChecking(nodeID)
	statusText, statusKind := s.nodeStatusBadge(c, node)
	studioTooltipGroup(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Density.Tight).Transition(sizeHeightTransition(c)), func() {
		ui.Row(c).Grow(1).MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Density.Tight).Children(func() {
			smBadge(c, s.nodeTransportBadge(c, node), stateNeutral, badgeSoft)
			inlineBadge(c, statusText, statusKind, badgeOptions{Size: sizeSM, Style: badgeDot, Live: checking, LivePattern: dots.PatternRadar}).
				MinWidth(nodeStatusBadgeMinWidth(c))
			if ver := s.nodeCLIVersion(node); ver != "" {
				outdated := s.nodeCLIOutdated(node)
				key := pick(outdated, "nodes.cli_outdated", pick(isLocalNodeSnapshot(node), "common.builtin_core_version", "common.cli_version"))
				smBadge(c, trf(c, key, "version", ver), pick(outdated, stateWarning, stateNeutral), badgeSoft)
			}
		})
		ui.Row(c.Key("node-config-actions-" + nodeID)).Shrink(0).AlignItems(ui.Center).Gap(t.Density.Tight).
			Transition(siblingPositionTransition(c)).Children(func() {
			if visible, _ := s.nodeUpgradeVisible(node); visible {
				ui.Box(c.Key("node-config-upgrade-" + nodeID)).Shrink(0).Transition(collapseTransition(c)).Children(func() {
					s.nodeUpgradeIconButton(c, node)
				})
			}
			ui.Box(c.Key("node-config-refresh-" + nodeID)).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
				refreshIconButton(c, tr(c, "nodes.config.refresh"), checking).
					Disabled(checking).OnClick(func() { s.checkNode(nodeID) })
			})
		})
	})
}

func (s *viewState) renderNodeConfigRenameField(c *ui.Context, node core.NodeSnapshot) {
	t := tokens(c)
	nodeID := node.Record.NodeID
	currentName := s.nodeName(c, node)
	trimmed := strings.TrimSpace(s.nodes.configNameDraft)
	changed := trimmed != "" && trimmed != currentName
	vStack(c, t.Density.Tight, func() {
		secondaryCaption(c, tr(c, "nodes.config.rename_label"))
		hRow(c, t.Density.Row, func() {
			nameBox := studioTextBox(c, &s.nodes.configNameDraft).
				Placeholder(tr(c, "nodes.pairing.display_name_placeholder")).
				Grow(1).MinWidth(0).Label(tr(c, "nodes.config.rename_label"))
			if nameBox.Submitted() && changed && !s.busy {
				s.saveNodeName(nodeID)
			}
			outlineButton(c, tr(c, "nodes.config.rename_save")).Disabled(!changed || s.busy).OnClick(func() { s.saveNodeName(nodeID) })
		})
	})
}

func (s *viewState) renderNodeConfigDrawerFooter(c *ui.Context, node core.NodeSnapshot, isLocal, isActiveView bool) {
	nodeID := node.Record.NodeID
	if isLocal {
		s.cleanWorkspaceArtifactsButton(c)
	} else {
		quietDangerButton(c, tr(c, "nodes.settings.clean_current")).Disabled(!node.Online || s.busy).
			OnClick(func() { s.nodes.configCleanConfirm = true })
		quietDangerButton(c, tr(c, "nodes.action.remove")).Disabled(s.busy).
			OnClick(func() { s.requestRemoveNode(nodeID) })
	}
	ui.Box(c).Grow(1)
	button(c, tr(c, "common.close")).OnClick(func() { s.nodes.configOpen = false })
	if !isActiveView {
		primaryButton(c, tr(c, "nodes.action.switch")).OnClick(func() {
			s.selectViewNode(nodeID)
			if s.nodes.activeID == nodeID {
				s.nodes.configOpen = false
				s.enqueueStatusToast(trf(c, "nodes.toast.switched", "node", s.nodeName(c, node)))
			}
		})
	}
}

func (s *viewState) renderNodeConfigDrawer(c *ui.Context) {
	node, ok := s.findNode(s.nodes.configNodeID)
	if !ok {
		s.nodes.configOpen = false
	}
	title := tr(c, "nodes.action.config")
	if ok {
		title = trf(c, "nodes.config.title", "node", s.nodeName(c, node))
	}
	drawer(c.Key("node-config-drawer"), &s.nodes.configOpen, drawerOptions{
		Label: title, Title: title, Width: c.Theme().Space(144),
	}, func(_ ui.Element) {
		if !ok {
			return
		}
		t := tokens(c)
		nodeID := node.Record.NodeID
		isLocal := nodeID == core.LocalNodeID
		isActiveView := s.activeNode().Record.NodeID == nodeID
		snapshot, parseErr := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
		hw := nodeHardware(snapshot)

		drawerScrollScaffold(c, "", func() {
			vStack(c, t.Density.Section, func() {
				s.renderNodeConfigStatusBar(c, node)
				s.renderNodeConfigRenameField(c, node)
				if !isLocal {
					s.renderNodeWorkspaceField(c, node)
				}
				nodeErr := s.nodeConfigDrawerError(node)
				collapseReveal(c, "node-config-err-"+nodeID, nodeErr != nil, 0, func() {
					errorRecoveryBannerForNode(c, nodeID, nodeErr, nil)
				})
				collapseReveal(c, "node-config-offline-"+nodeID, !isLocal && !node.Online && !s.nodeUpgrading(node), 0, func() {
					s.renderOfflineReconnectNotice(c)
				})
				collapseReveal(c, "node-config-hw-"+nodeID, len(hw) > 0 && parseErr == nil, t.Density.Section, func() {
					s.renderConfigMetricTiles(c, hw)
					ui.Column(c.Key("node-config-hw-card-" + nodeID)).FillWidth().MinWidth(0).Transition(siblingPositionTransition(c)).Children(func() {
						card(c, tr(c, "device.hardware.title"), func() { deviceHardwareRows(c, hw) })
					})
				})
				ui.Column(c.Key("node-config-conn-" + nodeID)).FillWidth().MinWidth(0).Transition(siblingPositionTransition(c)).Children(func() {
					s.renderConnectionMetadataCard(c, node)
				})
			}).Padding(0, 2, t.Density.Row, 0)
		}, func() {
			s.renderNodeConfigDrawerFooter(c, node, isLocal, isActiveView)
		})
	})
}

func nodeStatusBadgeMinWidth(c *ui.Context) float32 {
	return dotBadgeMinWidth(c, c.Theme().Rem(.86), 12+tokens(c).Density.Tight,
		tr(c, "nodes.status.checking"), tr(c, "nodes.remote.offline"), tr(c, "nodes.remote.online"), trf(c, "nodes.status.online_ms", "ms", 999))
}

func (s *viewState) renderOfflineReconnectNotice(c *ui.Context) {
	t := tokens(c)
	scale := stateScale(c, stateWarning)
	applyNeutralNoticeStrip(c, ui.Column(c).FillWidth().Gap(t.Density.Row), scale, false).Children(func() {
		ui.Row(c).AlignItems(ui.Start).Gap(t.Density.Row).Children(func() {
			ui.Box(c).Padding(2, 0, 0, 0).Shrink(0).Children(func() {
				components.Icon(c, remixicon.Clock).Size(15, 15).TextColor(semanticAccentColor(c, scale)).Role(ui.RoleNone)
			})
			prettyText(c, tr(c, "nodes.config.offline_banner")).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0)
		})
		s.nodeCopyCommandStrip(c, nodeReconnectCommand, "nodes.config.reconnect_copy", t.Density.Tight, false)
	})
}

func (s *viewState) renderConfigMetricTiles(c *ui.Context, hw deviceObject) {
	t := tokens(c)
	missing := tr(c, "common.unknown")
	cpuModel := deviceMeasurementFor(c, hw, "cpu_model", false)
	cpuSub := ""
	if cores := hw.valueWithMissing("logical_cpus", ""); cores != "" {
		cpuSub = trf(c, "common.gpu_cores", "cores", cores)
	}
	gpuTitle, gpuSub := "—", ""
	gpuObj := hw.object("gpu")
	devices := gpuObj.list("devices")
	if len(devices) > 0 {
		first := deviceItem(devices[0])
		gpuTitle = first.valueFor(c, "name")
		if len(devices) > 1 {
			gpuTitle = fmt.Sprintf("%d× %s", len(devices), gpuTitle)
		}
		if vram := deviceBytesFor(c, first["memory_total_bytes"]); vram != missing {
			gpuSub = pick(len(devices) > 1, fmt.Sprintf("%d × %s", len(devices), vram), vram)
		} else if first.flag("metal_supported") || hw.flag("apple_silicon") {
			gpuSub = tr(c, "nodes.config.tile.unified_metal")
		}
	} else {
		gpuSub = emptyGPUReasonLabel(c, gpuObj)
	}
	memTotal := deviceMeasurementFor(c, hw, "memory_total_bytes", true)
	memSub := ""
	if avail := deviceBytesFor(c, hw["memory_available_bytes"]); avail != missing {
		memSub = avail
	}
	diskFree := deviceMeasurementFor(c, hw, "disk_free_bytes", true)

	cpuHint := pick(hw.flag("apple_silicon"), "apple "+cpuModel, cpuModel)
	gpuHint := gpuTitle
	if len(devices) > 0 && (deviceItem(devices[0]).flag("metal_supported") || hw.flag("apple_silicon")) {
		gpuHint = "apple " + gpuHint
	}
	brandIcon := func(hint string) func() {
		if svg, _ := resolveBrandHardwareIcon(hint); svg != nil {
			return func() { renderBrandHardwareIcon(c, hint, 15, remixicon.Cpu, t.Color.FgPrimary) }
		}
		return nil
	}
	host := ui.Box(c.Key("node-config-metric-tiles")).FillWidth().MinWidth(0)
	cols := gridColumnsForWidth(c, containerWidth(c, host, 512), 200, t.Density.Row, 2)
	host.Children(func() {
		ui.Grid(c).Columns(cols).Gap(t.Density.Row).Children(func() {
			serviceMetricTileWithIcon(c, serviceMetricTileSpec{Radius: t.Radius.Inset, Label: tr(c, "nodes.config.tile.cpu"), Value: cpuModel, Sub: cpuSub, Icon: brandIcon(cpuHint)})
			serviceMetricTileWithIcon(c, serviceMetricTileSpec{Radius: t.Radius.Inset, Label: tr(c, "nodes.config.tile.gpu"), Value: gpuTitle, Sub: gpuSub, Tabular: true, Icon: brandIcon(gpuHint)})
			serviceMetricTile(c, t.Radius.Inset, tr(c, "nodes.config.tile.memory"), memTotal, memSub, true)
			serviceMetricTile(c, t.Radius.Inset, tr(c, "nodes.config.tile.disk"), diskFree, "", true)
		})
	})
}

func (s *viewState) renderConnectionMetadataCard(c *ui.Context, node core.NodeSnapshot) {
	missing := tr(c, "common.unknown")
	nodeID := node.Record.NodeID
	valOrMissing := func(v string) string { return cmp.Or(strings.TrimSpace(v), missing) }
	card(c, tr(c, "nodes.config.section.conn"), func() {
		deviceRow(c, tr(c, "nodes.config.field.hostname"), valOrMissing(node.Record.Hostname))
		deviceRow(c, tr(c, "nodes.config.field.node_id"), valOrMissing(node.Record.NodeID))
		var osIcon func()
		if osHint := nodeOSHint(node); osHint != "" {
			t := tokens(c)
			osIcon = func() { renderBrandOSIcon(c, osHint, 14, t.Color.FgPrimary) }
		}
		deviceRowWithIcon(c, tr(c, "nodes.config.field.platform"), valOrMissing(nodeTargetPlatform(node)), osIcon)
		deviceRow(c, tr(c, "nodes.config.field.transport"), s.nodeTransportBadge(c, node))
		addr := cmp.Or(node.Record.LastRemoteAddr, node.Record.SSHCommandSafe)
		collapseReveal(c, "node-meta-endpoint-"+nodeID, addr != "", 0, func() {
			deviceRow(c, tr(c, "nodes.config.field.endpoint"), addr)
		})
		cliVer := s.nodeCLIVersion(node)
		if cliVer != "" {
			cliVer = "v" + cliVer
		}
		cliLabelKey := pick(isLocalNodeSnapshot(node), "common.builtin_core_version_label", "common.cli_version_label")
		ui.Box(c.Key("node-meta-cli-" + nodeID)).FillWidth().Transition(siblingPositionTransition(c)).Children(func() {
			deviceRow(c, tr(c, cliLabelKey), valOrMissing(cliVer))
		})
		if nodeID != core.LocalNodeID {
			collapseReveal(c, "node-meta-autostart-"+nodeID, node.Record.AutostartInstalled != nil, 0, func() {
				deviceRow(c, tr(c, "nodes.config.field.autostart"),
					tr(c, pick(*node.Record.AutostartInstalled, "nodes.config.autostart_on", "common.not_installed")))
			})
			collapseReveal(c, "node-meta-paired-"+nodeID, !node.Record.PairedAt.IsZero(), 0, func() {
				deviceRow(c, tr(c, "nodes.config.field.paired_at"), node.Record.PairedAt.UTC().Format("2006-01-02 15:04 UTC"))
			})
			seen := missing
			if node.Record.LastSeenAt != nil && !node.Record.LastSeenAt.IsZero() {
				lastSeen := *node.Record.LastSeenAt
				seen = s.formatNodeAgo(c, lastSeen) + " (" + lastSeen.UTC().Format("2006-01-02 15:04 UTC") + ")"
			}
			ui.Box(c.Key("node-meta-seen-" + nodeID)).FillWidth().Transition(siblingPositionTransition(c)).Children(func() {
				deviceRow(c, tr(c, "nodes.config.field.last_seen"), seen)
			})
		}
		captured := ""
		if node.DeviceSnapshot.CapturedAt != nil {
			captured = strings.TrimSpace(*node.DeviceSnapshot.CapturedAt)
		}
		collapseReveal(c, "node-meta-captured-"+nodeID, captured != "", 0, func() {
			deviceRow(c, tr(c, "nodes.config.field.captured_at"), captured)
		})
	})
}
