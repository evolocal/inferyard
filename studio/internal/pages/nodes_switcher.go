package pages

import (
	"cmp"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func nodeDisplayName(node core.NodeSnapshot) string {
	return cmp.Or(strings.TrimSpace(node.Record.DisplayName), strings.TrimSpace(node.Record.Hostname), node.Record.NodeID)
}

func nodeHardware(snapshot deviceObject) deviceObject {
	if snapshot == nil {
		return nil
	}
	if hw := snapshot.object("hardware"); len(hw) > 0 {
		return hw
	}
	return snapshot
}

func (s *viewState) nodeName(node core.NodeSnapshot) string {
	name := strings.TrimSpace(node.Record.DisplayName)
	if node.Record.NodeID == core.LocalNodeID && (name == "" || name == core.LocalNodeID) {
		return tr("nodes.role.local")
	}
	return nodeDisplayName(node)
}

func (s *viewState) nodeHardwareLabel(node core.NodeSnapshot) string {
	if summary := core.FormatNodeHardwareSummary(node.Record.HardwareSummary, node.DeviceSnapshot.Snapshot); summary != "" {
		return summary
	}
	if snapshot, err := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot); snapshot != nil && err == nil {
		if summary := s.hardwareCompactSummary(snapshot, nil); summary != "" {
			return summary
		}
	}
	return nodeTargetPlatform(node)
}

func (s *viewState) nodeChecking(nodeID string) bool {
	return s.nodes.checkAllBusy || s.nodes.checking[nodeID] ||
		(nodeID == core.LocalNodeID && (s.device.Refreshing || s.actionBusy("refresh-device")))
}

func nodeDotKind(checking, online bool) design.StateKind {
	if checking {
		return design.StateActive
	}
	return pick(online, design.StateSuccess, design.StateNeutral)
}

func (s *viewState) nodeTransportBadge(node core.NodeSnapshot) string {
	if node.Record.NodeID == core.LocalNodeID || node.Record.Transport == core.NodeTransportLocal {
		return tr("nodes.role.local")
	}
	if node.Record.Transport == core.NodeTransportSSH {
		return tr("nodes.transport.ssh")
	}
	switch strings.ToLower(node.Record.NetworkHint) {
	case "lan":
		return tr("nodes.transport.lan")
	case "tailscale":
		return tr("nodes.transport.tailscale")
	}
	return tr("nodes.transport.mtls")
}

func (s *viewState) nodeStatusBadge(node core.NodeSnapshot) (string, design.StateKind) {
	if s.nodeChecking(node.Record.NodeID) {
		return tr("nodes.status.checking"), design.StateActive
	}
	if !node.Online {
		return tr("nodes.remote.offline"), design.StateNeutral
	}
	if node.LatencyMS != nil {
		return trf("nodes.status.online_ms", "ms", *node.LatencyMS), design.StateSuccess
	}
	return tr("nodes.remote.online"), design.StateSuccess
}

func (s *viewState) nodeCLIVersion(node core.NodeSnapshot) string {
	if node.Record.NodeID == core.LocalNodeID {
		if ver := strings.TrimPrefix(strings.TrimSpace(emptyText(s.ready.CLI.Version)), "v"); ver != "" {
			return ver
		}
		if s.ready.CLI.Status != "" {
			return ""
		}
	}
	return strings.TrimPrefix(strings.TrimSpace(node.Record.CLIVersion), "v")
}

func (s *viewState) nodeCLIOutdated(node core.NodeSnapshot) bool {
	if node.Record.NodeID == core.LocalNodeID {
		return s.ready.CLI.Status == "outdated"
	}
	return core.NodeCLIOutdated(strings.TrimPrefix(node.Record.CLIVersion, "v"), strings.TrimPrefix(core.Version, "v"))
}

func (s *viewState) formatNodeAgo(ts time.Time) string {
	if ts.IsZero() {
		return tr("nodes.last_seen_unknown")
	}
	diff := s.currentTime().Sub(ts)
	switch {
	case diff < time.Minute:
		return tr("nodes.time.just_now")
	case diff < time.Hour:
		return trf("common.time.minutes_ago", "count", max(1, int(diff.Minutes())))
	case diff < 24*time.Hour:
		return trf("common.time.hours_ago", "count", max(1, int(diff.Hours())))
	default:
		return trf("nodes.time.days_ago", "count", max(1, int(diff.Hours()/24)))
	}
}

func renderHardwareCaptionLine(gpuHint, text string, withTooltip bool) ui.Element {
	t := design.TokensOf()
	var el ui.Element
	renderText := func(grow bool) {
		attrs := []style.Attr{style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true)}
		if grow {
			attrs = append(attrs, style.Grow(1))
		}
		el = ui.Text(text).Style(attrs...)
		if withTooltip {
			design.TooltipIfTruncated(el, text, text, t.Type.Caption, false)
		}
	}
	if svg, _ := resolveBrandHardwareIcon(gpuHint); gpuHint != "" && svg != nil {
		hRow(t.Space.Rel.Atomic, func() {
			renderBrandHardwareIcon(gpuHint, 12, remixicon.Cpu, t.Color.FgSecondary)
			renderText(true)
		}).Style(style.MinWidth(0))
		return el
	}
	renderText(false)
	return el
}

type truncatedTextCandidate struct {
	el     ui.Element
	text   string
	size   float32
	weight int
}

func tooltipOnParentIfAnyTruncated(parent ui.Element, items ...truncatedTextCandidate) {
	if !parent.Valid() {
		return
	}
	var parts []string
	for _, it := range items {
		if it.text != "" && design.ElementTextTruncated(it.el, it.text, it.text, it.size, it.weight) {
			parts = append(parts, it.text)
		}
	}
	if len(parts) == 0 {
		return
	}
	tip := strings.Join(parts, "\n")
	parent.Description(tip)
	design.TooltipVisualStyled(parent, tip, design.TooltipStyleOptions{
		FontSize:   design.TokensOf().Type.Caption,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func nodeSwitcherGhostBtn(tip, name string, disabled bool, content func(b ui.Element)) ui.Element {
	t := design.TokensOf()
	b := design.Button("", design.ButtonGhost).
		Style(style.Width(28), style.Height(28), style.Padding(0), style.Radius(t.Radius.Control)).
		Label(tip + " · " + name).Disabled(disabled)
	b.Children(func() { content(b) })
	design.Tooltip(b, tip)
	return b
}

func (s *viewState) renderNodeSwitcherTrigger(active core.NodeSnapshot) ui.Element {
	t := design.TokensOf()
	activeChecking := s.nodeChecking(active.Record.NodeID)
	dotKind := nodeDotKind(activeChecking, active.Online)
	activeName := s.nodeName(active)
	activeHW := s.nodeHardwareLabel(active)
	borderColor := pick(s.nodes.switcherOpen, t.Color.BorderStrong, t.Color.BorderDefault)
	trigger := ui.Row().Key("node-switcher-trigger").Style(
		style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center),
		style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
		style.Radius(t.Radius.Control), style.Background(t.Color.Surface),
		style.BorderWidth(1), style.BorderColor(borderColor),
		style.Hover(style.BorderColor(t.Color.BorderStrong)),
		style.Pressed(style.Background(t.Color.SurfacePressed), style.BorderColor(t.Color.BorderStrong)),
	).
		Role(ui.RolePopUpButton).Focusable().Expanded(s.nodes.switcherOpen).
		Label(tr("nodes.switcher.list_aria")).Value(activeName)
	trigger.OnClick(func() {
		next := !s.nodes.switcherOpen
		s.closeSidebarPopoversExcept(nil)
		s.nodes.switcherOpen = next
		s.notify()
	})
	var nameEl, hwEl ui.Element
	trigger.Children(func() {
		vGrow(t.Space.Rel.Atomic, func() {
			hRow(t.Space.Rel.Atomic, func() {
				ui.Box().Style(style.Width(12), style.Height(12), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					if activeChecking {
						design.DotLoader(dots.PatternRadar, 12, design.TokensOf().State.ForKind(design.StateActive), "")
					} else {
						ui.Box().Style(style.Width(7), style.Height(7), style.NoShrink(true), style.Radius(t.Radius.Full), style.Background(design.TokensOf().State.ForKind(dotKind)))
					}
				})
				ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					renderBrandOSIcon(nodeOSHint(active), 13, t.Color.FgSecondary)
				})
				nameEl = ui.Text(activeName).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
			}).Style(style.MinWidth(0))
			ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(captionLineHeight())).Children(func() {
				if activeHW != "" {
					hwEl = renderHardwareCaptionLine(distinctNodeGPUHint(active, activeHW), activeHW, false)
				}
			})
		})
		design.Icon(pick(s.nodes.switcherOpen, remixicon.ChevronUp, remixicon.ChevronDown)).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
	})
	tooltipOnParentIfAnyTruncated(trigger,
		truncatedTextCandidate{el: nameEl, text: activeName, size: t.Type.Body, weight: 700},
		truncatedTextCandidate{el: hwEl, text: activeHW, size: t.Type.Caption, weight: 400},
	)
	return trigger
}

func (s *viewState) nodeSwitcher() {
	t := design.TokensOf()
	active := s.activeNode()
	nodes := s.nodes.snapshots
	if len(nodes) == 0 {
		nodes = []core.NodeSnapshot{active}
	}
	vStack(t.Space.Rel.Atomic, func() {
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(0, t.Space.Inset.ControlY), style.Gap(t.Space.Rel.Atomic)), func() {
			ui.Text(tr("nodes.switcher.label")).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			iconButton(remixicon.Eye, tr("nodes.action.config_current"), design.IconButtonCompact).Style(style.Width(24), style.Height(24), style.Padding(0)).
				OnClick(func() { s.nodes.switcherOpen = false; s.openNodeConfig(active.Record.NodeID); s.notify() })
			iconButton(remixicon.Plus, tr("nodes.dialog.title"), design.IconButtonCompact).Style(style.Width(24), style.Height(24), style.Padding(0)).
				OnClick(func() { s.nodes.switcherOpen = false; s.openAddNodeDialog(); s.notify() })
		})
		trigger := s.renderNodeSwitcherTrigger(active)
		popWidth := currentTheme().Space(112)
		studioPopover(trigger, &s.nodes.switcherOpen, popoverMotion{kind: design.MotionMenu, width: popWidth}, func(panel ui.Element) {
			panel.Style(
				style.Margin(t.Space.Rel.Atomic, 0, 0, 0),
				style.Width(popWidth),
				style.MaxWidth(style.Percent(96)),
			).Label(tr("nodes.switcher.list_aria"))
			popoverBody(panel, func() { s.renderNodeSwitcherPopoverBody(nodes, active.Record.NodeID) })
		}, ui.Placement{Side: ui.SideBottom, Align: style.Start, EdgeMargin: t.Space.Rel.Group})
	}).Style(style.MinWidth(0))
}

type switcherRowSlots struct {
	hasUpgrade bool
	hasRemove  bool
}

func (s *viewState) renderNodeSwitcherPopoverBody(nodes []core.NodeSnapshot, activeID string) {
	t := design.TokensOf()
	online := 0
	var slots switcherRowSlots
	for _, n := range nodes {
		if n.Online {
			online++
		}
		if n.Record.NodeID != core.LocalNodeID {
			slots.hasRemove = true
		}
		if visible, _ := s.nodeUpgradeVisible(n); visible {
			slots.hasUpgrade = true
		}
	}
	col := ui.Column().Key("node-switcher-popover-body").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), sizeHeightTransition())
	searchSt := pageWindowState("node-switcher-search", func() selectSearchState { return selectSearchState{} })
	if searchSt == nil {
		searchSt = &selectSearchState{}
	}
	col.Children(func() {
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
			ui.Text(tr("nodes.popover.title")).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
			popSummary := trf("nodes.popover.summary", "online", online, "total", len(nodes))
			truncText(popSummary, t.Type.Caption, 400, t.Color.FgSecondary, true).Style(style.Grow(1))
			refreshIconButton(tr("nodes.popover.check_all"), s.nodes.checkAllBusy).
				Style(style.Width(28), style.Height(28)).Disabled(s.busy || s.nodes.checkAllBusy || len(s.nodes.checking) > 0).OnClick(func() { s.checkAllNodes(); s.notify() })
		})

		if len(nodes) >= selectSearchThreshold {
			bindSignal(&searchSt.query, true)
			ph := tr("common.select.search_placeholder")
			studioTextBox(&searchSt.query, design.TextBoxOptions{LeadingIcon: remixicon.Search(), Placeholder: ph}).
				Key("node-switcher-search-box").
				Style(style.Width(style.Fill)).Label(tr("nodes.popover.title") + " · " + ph)
		} else if searchSt.query != "" {
			searchSt.query = ""
		}

		matched := 0
		verticalFadeScrollBleed("node-switcher-list", 310, tr("nodes.switcher.list_aria"), t.Card.Padding, func() {
			vStack(t.Space.Rel.Atomic, func() {
				for _, node := range nodes {
					if selectQueryMatches(searchSt.query, s.nodeName(node), s.nodeHardwareLabel(node)) {
						matched++
						s.renderNodeSwitcherRow(node, node.Record.NodeID == activeID, slots)
					}
				}
			})
		})
		if matched == 0 {
			studioSelectNoMatch(searchSt.query, len(nodes))
		}

		cardDivider()
		addLabel := tr("nodes.switcher.add")
		addRow := ui.Row().Key("popover-add-node").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)).Role(ui.RoleButton).Focusable().Label(addLabel)
		applyHoverPressBg(addRow, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
		addRow.OnClick(func() { s.nodes.switcherOpen = false; s.openAddNodeDialog(); s.notify() })
		addRow.Children(func() {
			ui.Box().Style(style.Width(34), style.Height(20), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				design.Icon(remixicon.Plus).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.Accent)).Role(ui.RoleNone)
			})
			addTxt := ui.Text(addLabel).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			tooltipOnParentIfTruncated(addRow, addTxt, addLabel, t.Type.Body, 400)
		})
	})
}
