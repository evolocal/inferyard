package pages

import (
	"cmp"
	"maps"
	"path"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) requestRemoveNode(nodeID string) {
	if nodeID == "" || nodeID == core.LocalNodeID {
		return
	}
	if _, ok := s.findNode(nodeID); !ok {
		return
	}
	s.nodes.removeTargetID = nodeID
	s.nodes.removeCleanCache = false
	s.nodes.removeOpen = true
}

func (s *viewState) openAddRemoteModelDir(nodeID string) {
	node, ok := s.findNode(nodeID)
	if !ok || !node.Online || nodeID == core.LocalNodeID {
		return
	}
	s.nodes.addDirNodeID = nodeID
	s.nodes.addDirDraft = ""
	s.nodes.addDirOpen = true
}

func nodeUsesWindowsPaths(node core.NodeSnapshot) bool {
	return strings.EqualFold(node.Record.OS, "windows") || strings.HasPrefix(nodeTargetPlatform(node), "windows/")
}

func nodeModelDirPlaceholder(node core.NodeSnapshot) string {
	return pick(nodeUsesWindowsPaths(node), `E:\LLM-Models`, "/data/llm-models")
}

func nodeModelDirAbsolute(node core.NodeSnapshot, dir string) bool {
	if strings.ContainsRune(dir, 0) {
		return false
	}
	if !nodeUsesWindowsPaths(node) {
		return path.IsAbs(dir)
	}
	dir = strings.ReplaceAll(dir, `\`, "/")
	if rest, unc := strings.CutPrefix(dir, "//"); unc {
		server, share, _ := strings.Cut(rest, "/")
		return server != "" && share != "" && share[0] != '/'
	}
	return len(dir) >= 3 && strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", rune(dir[0])) && dir[1:3] == ":/"
}

func (s *viewState) nodeTunnelCount(nodeID string) int {
	count := 0
	for _, tunnel := range s.nodes.tunnels {
		if tunnel.NodeID == nodeID {
			count++
		}
	}
	return count
}

func (s *viewState) nodeCachedReportCount(nodeID string) int {
	count := 0
	for _, rep := range s.reportSummaries() {
		if rep.IsRemote && rep.NodeID == nodeID {
			count++
		}
	}
	return count
}

func (s *viewState) renderRemoveNodeSummaryCard(c *ui.Context, node core.NodeSnapshot, name, statusText string, statusKind stateKind) {
	t := tokens(c)
	applyMaterial(c, ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedX).Radius(t.Radius.Control).Border(1, t.Color.BorderSubtle), materialSunken).Children(func() {
		renderBrandOSIcon(c, nodeOSHint(node), 18, t.Color.FgSecondary)
		vGrow(c, t.Space.Rel.Atomic, func() {
			truncTextMiddle(c, name, t.Type.CardTitle, 700, t.Color.FgPrimary, false)
			if hw := s.nodeHardwareLabel(c, node); hw != "" {
				hwPlatform := hw + " · " + nodeTargetPlatform(node)
				renderHardwareCaptionLine(c, nodeGPUHint(node, hw), hwPlatform, true)
			}
		})
		smBadge(c, statusText, statusKind, badgeDot).MinWidth(nodeStatusBadgeMinWidth(c))
	})
}

func renderRemoveNodeImpactNotice(c *ui.Context, tunnelCount int, isActiveView bool) {
	if tunnelCount <= 0 && !isActiveView {
		return
	}
	t, scale := tokens(c), stateScale(c, stateWarning)
	impactRow := func(icon func() *ui.SVG, text string) {
		hCenter(c, t.Space.Rel.Atomic, func() {
			components.Icon(c, icon).Size(14, 14).Shrink(0).TextColor(semanticAccentColor(c, scale)).Role(ui.RoleNone)
			prettyText(c, text).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0)
		}).FillWidth().MinWidth(0)
	}
	applyNeutralNoticeStrip(c, ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic), scale, false).Children(func() {
		if tunnelCount > 0 {
			impactRow(remixicon.Link, trf(c, "nodes.remove.impact_tunnels", "count", tunnelCount))
		}
		if isActiveView {
			impactRow(remixicon.Info, tr(c, "nodes.remove.impact_active"))
		}
	})
}

func (s *viewState) renderRemoveNodeDialogBody(c *ui.Context, node core.NodeSnapshot) {
	t := tokens(c)
	nodeID := node.Record.NodeID
	statusText, statusKind := s.nodeStatusBadge(c, node)
	s.renderRemoveNodeSummaryCard(c, node, s.nodeName(c, node), statusText, statusKind)
	prettyText(c, tr(c, "nodes.remove.desc")).FontSize(t.Type.Body).TextColor(t.Color.FgSecondary)
	renderRemoveNodeImpactNotice(c, s.nodeTunnelCount(nodeID), s.activeNode().Record.NodeID == nodeID)
	if cachedCount := s.nodeCachedReportCount(nodeID); cachedCount > 0 {
		components.Checkbox(c, &s.nodes.removeCleanCache, trf(c, "nodes.remove.clean_reports", "count", cachedCount)).Disabled(s.busy)
	}
}

func (s *viewState) renderRemoveNodeDialog(c *ui.Context) {
	node, ok := s.findNode(s.nodes.removeTargetID)
	if !ok && s.nodes.removeOpen {
		s.nodes.removeOpen = false
	}
	t := tokens(c)
	title := tr(c, "nodes.remove.title")
	studioDialog(c.Key("remove-node-dialog"), &s.nodes.removeOpen, components.DialogOptions{
		Label: title,
	}, func(panel ui.Element) {
		panel.Width(c.Theme().Space(136)).MaxWidthPercent(92)
		if !ok {
			return
		}
		nodeID := node.Record.NodeID
		design.DialogScrollScaffold(c, "remove-node-dialog-scroll",
			func() {
				titleEl := heading(c, title, 2).FillWidth().MinWidth(0).SingleLine()
				studioTooltipIfTruncated(c, titleEl, title, title, t.Type.CardTitle, true)
			},
			func() { s.renderRemoveNodeDialogBody(c, node) },
			func() {
				button(c, tr(c, "common.cancel")).Disabled(s.busy).OnClick(func() {
					s.nodes.removeOpen = false
					s.nodes.removeTargetID = ""
				})
				dangerButton(c, tr(c, "nodes.remove.confirm")).Disabled(s.busy).OnClick(func() {
					s.confirmRemoveNode(nodeID, s.nodes.removeCleanCache)
				})
			},
		)
	})
}

func (s *viewState) renderAddRemoteDirDialog(c *ui.Context) {
	node, ok := s.findNode(s.nodes.addDirNodeID)
	if !ok && s.nodes.addDirOpen {
		s.nodes.addDirOpen = false
	}
	t := tokens(c)
	title := tr(c, "nodes.lib.add_model_dir")
	if ok {
		title = trf(c, "nodes.lib.add_dir_title", "node", s.nodeName(c, node))
	}
	studioDialog(c.Key("add-remote-dir-dialog"), &s.nodes.addDirOpen, components.DialogOptions{Label: title}, func(panel ui.Element) {
		panel.Width(c.Theme().Space(128)).MaxWidthPercent(92)
		if !ok {
			return
		}
		trimmed := strings.TrimSpace(s.nodes.addDirDraft)
		validPath := nodeModelDirAbsolute(node, trimmed)
		validation := pick(trimmed != "" && !validPath, tr(c, "nodes.lib.path_absolute"), "")
		design.DialogScrollScaffold(c, "add-remote-dir-dialog-scroll",
			func() {
				titleEl := heading(c, title, 2).FillWidth().MinWidth(0).SingleLine().TruncateMiddle()
				studioTooltipIfTruncated(c, titleEl, title, title, t.Type.CardTitle, true)
			},
			func() {
				prettyText(c, tr(c, "nodes.lib.add_dir_desc")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
				monoFieldWithSubmit(c, tr(c, "nodes.lib.add_dir_label"), "", nodeModelDirPlaceholder(node), validation, &s.nodes.addDirDraft, func() {
					if !s.busy && node.Online && validPath {
						s.changeNodeModelRoot(node, trimmed, false)
					}
				})
			},
			func() {
				button(c, tr(c, "common.cancel")).Disabled(s.busy).OnClick(func() { s.nodes.addDirOpen = false })
				primaryButton(c, tr(c, "nodes.lib.add_dir_confirm")).Disabled(s.busy || !node.Online || !validPath).
					OnClick(func() { s.changeNodeModelRoot(node, trimmed, false) })
			},
		)
	})
}

func (s *viewState) renderNodeConfigCleanupDialog(c *ui.Context) {
	c.Key("node-config-cleanup-dialog")
	node, ok := s.findNode(s.nodes.configNodeID)
	if !ok || node.Record.NodeID == core.LocalNodeID {
		s.nodes.configCleanConfirm = false
	}
	if confirmAlertDialog(c, &s.nodes.configCleanConfirm, tr(c, "nodes.settings.cleanup_title"), trf(c, "nodes.settings.clean_node_title", "node", s.nodeName(c, node)), tr(c, "nodes.settings.clean_node_message"), tr(c, "nodes.settings.clean_current"), "", true) != components.DialogConfirmed || !node.Online {
		return
	}
	clean := s.nodes.cleanNodeFn
	if clean == nil && s.service != nil {
		clean = s.service.CleanNodeWorkspace
	}
	if clean == nil {
		return
	}
	s.performRemoteAction("clean-remote-node", func() (string, *core.ApiError) {
		if _, err := clean(s.nodeContext(), node.Record.NodeID); err != nil {
			return "", err
		}
		s.syncNodeStateFromBG(false)
		return l10n.TR("nodes.settings.clean_done"), nil
	})
}

var nodeUpgradeErrorKeys = map[string]string{
	"method_not_found":              "nodes.upgrade.err.manual",
	"run_active":                    "nodes.upgrade.err.busy",
	"upgrade_in_progress":           "nodes.upgrade.err.in_progress",
	"cli_upgrade_failed":            "nodes.upgrade.err.failed",
	"node_upgrade_timeout":          "nodes.upgrade.err.timeout",
	"node_upgrade_version_mismatch": "nodes.upgrade.err.mismatch",
	"runtime_checksum_mismatch":     "nodes.upgrade.err.checksum_mismatch",
	"untrusted_download_host":       "nodes.upgrade.err.untrusted_host",
}

func nodeUpgradeAction(nodeID string) string { return "upgrade-node-" + nodeID }

func (s *viewState) nodeUpgrading(node core.NodeSnapshot) bool {
	return s.actionBusy(nodeUpgradeAction(node.Record.NodeID))
}

func (s *viewState) nodeNeedsUpgrade(node core.NodeSnapshot) bool {
	return s.nodeCLIOutdated(node)
}

func (s *viewState) nodeUpgradeVisible(node core.NodeSnapshot) (visible bool, running bool) {
	running = s.nodeUpgrading(node)
	if node.Record.NodeID == core.LocalNodeID || !running && (!node.Online || !s.nodeNeedsUpgrade(node)) {
		return false, false
	}
	return true, running
}

func (s *viewState) nodeUpgradeLabel(c *ui.Context, running bool) string {
	return tr(c, pick(running, "nodes.upgrade.running", "nodes.upgrade.action"))
}

func (s *viewState) nodeUpgradeIconButton(c *ui.Context, node core.NodeSnapshot) {
	visible, running := s.nodeUpgradeVisible(node)
	if !visible {
		return
	}
	label := s.nodeUpgradeLabel(c, running)
	a11y := label + " · " + nodeDisplayName(node)
	if running {
		t, m := tokens(c), tactileButtonMetricsFor(c, sizeMD)
		b := ui.ButtonBase(c).Size(m.Height, m.Height).Shrink(0).AlignSelf(ui.Start).
			AlignItems(ui.Center).Justify(ui.Center).Label(a11y).Disabled(true)
		applyTactileButtonMaterial(c, b, neutralTactileIconFace(c), m)
		b.Children(func() { dotLoader(c, dots.PatternOrbit, 14, t.Color.Accent, "") })
		studioTooltip(c, b, label)
		return
	}
	outlineIconButton(c, remixicon.CircleArrowUp, label).
		Label(a11y).Disabled(s.busy).OnClick(func() { s.upgradeRemoteNode(node) })
}

func (s *viewState) nodeSwitcherUpgradeButton(c *ui.Context, node core.NodeSnapshot) {
	visible, running := s.nodeUpgradeVisible(node)
	if !visible {
		return
	}
	t := tokens(c)
	label := s.nodeUpgradeLabel(c, running)
	nodeSwitcherGhostBtn(c, label, nodeDisplayName(node), running || s.busy, func(b ui.Element) {
		if running {
			dotLoader(c, dots.PatternOrbit, 14, t.Color.Accent, "")
			return
		}
		remixicon.Icon(c, remixicon.CircleArrowUp, 14, t.Color.Accent, b)
	}).OnClick(func() { s.upgradeRemoteNode(node) })
}

func (s *viewState) upgradeRemoteNode(node core.NodeSnapshot) {
	if node.Record.NodeID == core.LocalNodeID || !node.Online || s.busy || !s.nodeNeedsUpgrade(node) {
		return
	}
	upgrade := s.nodes.upgradeNodeFn
	if upgrade == nil && s.service != nil {
		upgrade = s.service.UpgradeNode
	}
	if upgrade == nil {
		return
	}
	nodeID := node.Record.NodeID
	s.performRemoteAction(nodeUpgradeAction(nodeID), func() (string, *core.ApiError) {
		record, err := upgrade(s.nodeContext(), nodeID)
		if err != nil {
			return "", nodeUpgradeError(err)
		}
		s.syncNodeStateFromBG(false)
		return l10n.TRf("nodes.upgrade.done", "node", nodeDisplayName(node), "version", strings.TrimPrefix(record.CLIVersion, "v")), nil
	})
}

func cloneErrorDetails(src map[string]any) map[string]any {
	if len(src) == 0 {
		return map[string]any{}
	}
	return maps.Clone(src)
}

func nodeUpgradeUnsupportedError(e *core.ApiError) *core.ApiError {
	reason := strings.TrimSpace(stringDetail(e.Details, "reason"))
	unknownDir, _ := e.Details["state_dir_unknown"].(bool)
	manualCmd := strings.TrimSpace(stringDetail(e.Details, "manual_command"))
	if reason == "legacy_agent" {
		cmd := cmp.Or(manualCmd, core.NodeManualInstallOnlyCommand(core.Version))
		out := *e
		out.Message = l10n.TRf("nodes.upgrade.err.unsupported_legacy_agent", "command", cmd)
		out.Details = cloneErrorDetails(e.Details)
		out.Details["manual_command"] = cmd
		out.Details["state_dir_unknown"] = true
		return &out
	}
	if unknownDir || manualCmd == "" {
		cmd := cmp.Or(manualCmd, core.NodeManualInstallOnlyCommand(core.Version))
		out := *e
		out.Message = l10n.TRf("nodes.upgrade.err.unsupported_legacy", "command", cmd)
		out.Details = cloneErrorDetails(e.Details)
		out.Details["manual_command"] = cmd
		out.Details["state_dir_unknown"] = true
		return &out
	}
	out := *e
	out.Message = l10n.TRf("nodes.upgrade.err.unsupported", "command", manualCmd)
	out.Details = cloneErrorDetails(e.Details)
	return &out
}

func nodeUpgradeConflictError(e *core.ApiError) (*core.ApiError, bool) {
	reason := strings.TrimSpace(stringDetail(e.Details, "reason"))
	if reason == "" {
		return nil, false
	}
	if key, ok := nodeUpgradeErrorKeys[reason]; ok {
		out := *e
		out.Code = reason
		out.Message = l10n.TRf(key, "version", strings.TrimPrefix(core.Version, "v"))
		out.Details = cloneErrorDetails(e.Details)
		out.Details[internalErrorScopeKey] = "node_upgrade"
		return &out, true
	}
	if label := conflictReasonLabel(reason); label != "" {
		out := *e
		out.Message = label
		return &out, true
	}
	return nil, false
}

func nodeUpgradeFallbackError(e *core.ApiError) *core.ApiError {
	msg, known := humanKnown(e.Code)
	if !known || e.Message == "" || e.Message == msg {
		return e
	}
	out := *e
	if strings.TrimSpace(stringDetail(e.Details, "detail")) == "" && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details) {
		out.Details = cloneErrorDetails(e.Details)
		out.Details["detail"] = strings.TrimSpace(e.Message)
	}
	out.Message = msg
	return &out
}

func nodeUpgradeError(e *core.ApiError) *core.ApiError {
	if e == nil {
		return nil
	}
	if e.Code == "cli_upgrade_unsupported" {
		return nodeUpgradeUnsupportedError(e)
	}
	if e.Code == "conflict" {
		if resolved, ok := nodeUpgradeConflictError(e); ok {
			return resolved
		}
	}
	key, ok := nodeUpgradeErrorKeys[e.Code]
	if !ok {
		return nodeUpgradeFallbackError(e)
	}
	out := *e
	reason := l10n.TRf(key, "version", strings.TrimPrefix(core.Version, "v"))
	out.Message = reason
	detail := strings.TrimSpace(e.Message)
	hasDistinct := e.Code == "cli_upgrade_failed" && detail != "" && !isBoilerplateErrorMessage(e.Code, detail, e.Details)
	out.Details = cloneErrorDetails(e.Details)
	out.Details[internalErrorScopeKey] = "node_upgrade"
	if hasDistinct {
		out.Message = l10n.TRf("nodes.lib.dl_error_detail", "reason", reason, "detail", detail)
		if strings.TrimSpace(stringDetail(out.Details, "detail")) == "" {
			out.Details["detail"] = detail
		}
	}
	return &out
}
