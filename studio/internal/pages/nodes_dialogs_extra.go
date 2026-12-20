package pages

import (
	"cmp"
	"maps"
	"path"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) renderRemoveNodeSummaryCard(node core.NodeSnapshot, name, statusText string, statusKind design.StateKind) {
	t := design.TokensOf()
	cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX))).Style(style.Radius(t.Radius.Control)).Children(func() {
		renderBrandOSIcon(nodeOSHint(node), 18, t.Color.FgSecondary)
		vGrow(t.Space.Rel.Atomic, func() {
			truncTextMiddle(name, t.Type.CardTitle, 700, t.Color.FgPrimary, false)
			if hw := s.nodeHardwareLabel(node); hw != "" {
				hwPlatform := hw + " · " + nodeTargetPlatform(node)
				renderHardwareCaptionLine(nodeGPUHint(node, hw), hwPlatform, true)
			}
		})
		smBadge(statusText, statusKind, badgeDot).Style(style.MinWidth(nodeStatusBadgeMinWidth()))
	})
}

func renderRemoveNodeImpactNotice(tunnelCount int, isActiveView bool) {
	if tunnelCount <= 0 && !isActiveView {
		return
	}
	t, scale := design.TokensOf(), design.StateScale(design.StateWarning)
	impactRow := func(icon func() *ui.SVG, text string) {
		hCenter(t.Space.Rel.Atomic, func() {
			design.Icon(icon).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(semanticAccentColor(scale))).Role(ui.RoleNone)
			prettyText(text).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0))
		}).Style(style.Width(style.Fill), style.MinWidth(0))
	}
	applyNeutralNoticeStrip(ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)), scale, false).Children(func() {
		if tunnelCount > 0 {
			impactRow(remixicon.Link, trf("nodes.remove.impact_tunnels", "count", tunnelCount))
		}
		if isActiveView {
			impactRow(remixicon.Info, tr("nodes.remove.impact_active"))
		}
	})
}

func (s *viewState) renderRemoveNodeDialogBody(node core.NodeSnapshot) {
	t := design.TokensOf()
	nodeID := node.Record.NodeID
	statusText, statusKind := s.nodeStatusBadge(node)
	s.renderRemoveNodeSummaryCard(node, s.nodeName(node), statusText, statusKind)
	prettyText(tr("nodes.remove.desc")).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
	renderRemoveNodeImpactNotice(s.nodeTunnelCount(nodeID), s.activeNode().Record.NodeID == nodeID)
	if cachedCount := s.nodeCachedReportCount(nodeID); cachedCount > 0 {
		studioCheckbox(&s.nodes.removeCleanCache, trf("nodes.remove.clean_reports", "count", cachedCount)).Disabled(s.busy)
	}
}

func (s *viewState) renderRemoveNodeDialog() {
	node, ok := s.findNode(s.nodes.removeTargetID)
	if !ok && s.nodes.removeOpen {
		s.nodes.removeOpen = false
	}
	t := design.TokensOf()
	title := tr("nodes.remove.title")
	studioDialogWidth(&s.nodes.removeOpen, design.DialogOptions{
		Label: title,
	}, currentTheme().Space(136), func(panel ui.Element) {
		panel.Key("remove-node-dialog").Style(style.MaxWidth(style.Percent(92)))
		if !ok {
			return
		}
		nodeID := node.Record.NodeID
		design.DialogScrollScaffold("remove-node-dialog-scroll",
			func() {
				titleEl := heading(title, 2).Style(style.Width(style.Fill), style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(titleEl, title, title, t.Type.CardTitle, true)
			},
			func() { s.renderRemoveNodeDialogBody(node) },
			func() {
				button(tr("common.cancel")).Disabled(s.busy).OnClick(func() {
					s.nodes.removeOpen = false
					s.nodes.removeTargetID = ""
					s.notify()
				})
				dangerButton(tr("nodes.remove.confirm")).Disabled(s.busy).OnClick(func() {
					s.confirmRemoveNode(nodeID, s.nodes.removeCleanCache)
					s.notify()
				})
			},
		)
	})
}

func (s *viewState) renderAddRemoteDirDialog() {
	node, ok := s.findNode(s.nodes.addDirNodeID)
	if !ok && s.nodes.addDirOpen {
		s.nodes.addDirOpen = false
	}
	t := design.TokensOf()
	title := tr("nodes.lib.add_model_dir")
	if ok {
		title = trf("nodes.lib.add_dir_title", "node", s.nodeName(node))
	}
	studioDialogWidth(&s.nodes.addDirOpen, design.DialogOptions{Label: title}, currentTheme().Space(128), func(panel ui.Element) {
		panel.Key("add-remote-dir-dialog").Style(style.MaxWidth(style.Percent(92)))
		if !ok {
			return
		}
		bindSignal(&s.nodes.addDirDraft, true)
		trimmed := strings.TrimSpace(s.nodes.addDirDraft)
		validPath := nodeModelDirAbsolute(node, trimmed)
		validation := pick(trimmed != "" && !validPath, tr("nodes.lib.path_absolute"), "")
		design.DialogScrollScaffold("add-remote-dir-dialog-scroll",
			func() {
				titleEl := heading(title, 2).Style(style.Width(style.Fill), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				design.TooltipIfTruncated(titleEl, title, title, t.Type.CardTitle, true)
			},
			func() {
				prettyText(tr("nodes.lib.add_dir_desc")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
				monoFieldWithSubmit(tr("nodes.lib.add_dir_label"), "", nodeModelDirPlaceholder(node), validation, &s.nodes.addDirDraft, func() {
					if !s.busy && node.Online && validPath {
						s.changeNodeModelRoot(node, trimmed, false)
						s.notify()
					}
				})
			},
			func() {
				button(tr("common.cancel")).Disabled(s.busy).OnClick(func() { s.nodes.addDirOpen = false; s.notify() })
				primaryButton(tr("nodes.lib.add_dir_confirm")).Disabled(s.busy || !node.Online || !validPath).
					OnClick(func() { s.changeNodeModelRoot(node, trimmed, false); s.notify() })
			},
		)
	})
}

func (s *viewState) renderNodeConfigCleanupDialog() {
	node, ok := s.findNode(s.nodes.configNodeID)
	if !ok || node.Record.NodeID == core.LocalNodeID {
		s.nodes.configCleanConfirm = false
	}
	confirmAlertDialog(&s.nodes.configCleanConfirm, tr("nodes.settings.cleanup_title"), trf("nodes.settings.clean_node_title", "node", s.nodeName(node)), tr("nodes.settings.clean_node_message"), tr("nodes.settings.clean_current"), "", true, func() {
		if !node.Online {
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

func (s *viewState) nodeUpgradeLabel(running bool) string {
	return tr(pick(running, "nodes.upgrade.running", "nodes.upgrade.action"))
}

func (s *viewState) nodeUpgradeIconButton(node core.NodeSnapshot) {
	visible, running := s.nodeUpgradeVisible(node)
	if !visible {
		return
	}
	label := s.nodeUpgradeLabel(running)
	a11y := label + " · " + nodeDisplayName(node)
	if running {
		t, m := design.TokensOf(), design.TactileButtonMetricsFor(design.SizeMD)
		b := ui.ButtonBase().Style(style.Width(m.Height), style.Height(m.Height), style.NoShrink(true), style.AlignSelf(style.Start), style.Align(style.Center), style.Justify(style.Center)).Label(a11y).Disabled(true)
		applyTactileButtonMaterial(b, neutralTactileIconFace(), m)
		b.Children(func() { design.DotLoader(dots.PatternOrbit, 14, t.Color.Accent, "") })
		design.Tooltip(b, label)
		return
	}
	outlineIconButton(remixicon.CircleArrowUp, label).
		Label(a11y).Disabled(s.busy).OnClick(func() { s.upgradeRemoteNode(node); s.notify() })
}

func (s *viewState) nodeSwitcherUpgradeButton(node core.NodeSnapshot) {
	visible, running := s.nodeUpgradeVisible(node)
	if !visible {
		return
	}
	t := design.TokensOf()
	label := s.nodeUpgradeLabel(running)
	nodeSwitcherGhostBtn(label, nodeDisplayName(node), running || s.busy, func(b ui.Element) {
		if running {
			design.DotLoader(dots.PatternOrbit, 14, t.Color.Accent, "")
			return
		}
		design.Icon(remixicon.CircleArrowUp).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.Accent)).Role(ui.RoleNone)
	}).OnClick(func() { s.upgradeRemoteNode(node); s.notify() })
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
