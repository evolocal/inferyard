package pages

import (
	"cmp"
	"encoding/json"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) nodeName(c *ui.Context, node core.NodeSnapshot) string {
	name := strings.TrimSpace(node.Record.DisplayName)
	if node.Record.NodeID == core.LocalNodeID && (name == "" || name == core.LocalNodeID) {
		return tr(c, "nodes.role.local")
	}
	return nodeDisplayName(node)
}

func (s *viewState) nodeHardwareLabel(c *ui.Context, node core.NodeSnapshot) string {
	if summary := core.FormatNodeHardwareSummary(node.Record.HardwareSummary, node.DeviceSnapshot.Snapshot); summary != "" {
		return summary
	}
	if snapshot, err := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot); snapshot != nil && err == nil {
		if raw, err := json.Marshal(nodeHardware(snapshot)); err == nil {
			if summary := core.FormatNodeHardwareSummary("", raw); summary != "" {
				return summary
			}
		}
		if summary := s.hardwareCompactSummary(c, snapshot, nil); summary != "" {
			return summary
		}
	}
	return nodeTargetPlatform(node)
}

func (s *viewState) nodeChecking(nodeID string) bool {
	return s.nodes.checkAllBusy || s.nodes.checking[nodeID] ||
		(nodeID == core.LocalNodeID && (s.device.Refreshing || s.actionBusy("refresh-device")))
}

func nodeDotKind(checking, online bool) stateKind {
	if checking {
		return stateActive
	}
	return pick(online, stateSuccess, stateNeutral)
}

func (s *viewState) nodeTransportBadge(c *ui.Context, node core.NodeSnapshot) string {
	if node.Record.NodeID == core.LocalNodeID || node.Record.Transport == core.NodeTransportLocal {
		return tr(c, "nodes.role.local")
	}
	if node.Record.Transport == core.NodeTransportSSH {
		return tr(c, "nodes.transport.ssh")
	}
	switch strings.ToLower(node.Record.NetworkHint) {
	case "lan":
		return tr(c, "nodes.transport.lan")
	case "tailscale":
		return tr(c, "nodes.transport.tailscale")
	}
	return tr(c, "nodes.transport.mtls")
}

func (s *viewState) nodeStatusBadge(c *ui.Context, node core.NodeSnapshot) (string, stateKind) {
	if s.nodeChecking(node.Record.NodeID) {
		return tr(c, "nodes.status.checking"), stateActive
	}
	if !node.Online {
		return tr(c, "nodes.remote.offline"), stateNeutral
	}
	if node.LatencyMS != nil {
		return trf(c, "nodes.status.online_ms", "ms", *node.LatencyMS), stateSuccess
	}
	return tr(c, "nodes.remote.online"), stateSuccess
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

func (s *viewState) formatNodeAgo(c *ui.Context, ts time.Time) string {
	if ts.IsZero() {
		return tr(c, "nodes.last_seen_unknown")
	}
	diff := s.currentTime().Sub(ts)
	switch {
	case diff < time.Minute:
		return tr(c, "nodes.time.just_now")
	case diff < time.Hour:
		return trf(c, "common.time.minutes_ago", "count", max(1, int(diff.Minutes())))
	case diff < 24*time.Hour:
		return trf(c, "common.time.hours_ago", "count", max(1, int(diff.Hours())))
	default:
		return trf(c, "nodes.time.days_ago", "count", max(1, int(diff.Hours()/24)))
	}
}

func renderHardwareCaptionLine(c *ui.Context, gpuHint, text string, withTooltip bool) ui.Element {
	t := tokens(c)
	var el ui.Element
	renderText := func(grow bool) {
		el = ui.Text(c, text).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
		if grow {
			el.Grow(1)
		}
		if withTooltip {
			studioTooltipIfTruncated(c, el, text, text, t.Type.Caption, false)
		}
	}
	if svg, _ := resolveBrandHardwareIcon(gpuHint); gpuHint != "" && svg != nil {
		hRow(c, t.Space.Rel.Atomic, func() {
			renderBrandHardwareIcon(c, gpuHint, 12, remixicon.Cpu, t.Color.FgSecondary)
			renderText(true)
		}).MinWidth(0)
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

func tooltipOnParentIfAnyTruncated(c *ui.Context, parent ui.Element, items ...truncatedTextCandidate) {
	if !parent.Valid() {
		return
	}
	var parts []string
	for _, it := range items {
		if it.text != "" && design.ElementTextTruncated(c, it.el, it.text, it.text, it.size, it.weight) {
			parts = append(parts, it.text)
		}
	}
	if len(parts) == 0 {
		return
	}
	tip := strings.Join(parts, "\n")
	parent.Description(tip)
	design.TooltipVisualStyled(c, parent, tip, design.TooltipStyleOptions{
		FontSize:   tokens(c).Type.Caption,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func nodeSwitcherGhostBtn(c *ui.Context, tip, name string, disabled bool, content func(b ui.Element)) ui.Element {
	t := tokens(c)
	b := components.Button(c, "", components.ButtonGhost).Size(28, 28).Padding(0).Radius(t.Radius.Control).
		Label(tip + " · " + name).Disabled(disabled)
	b.Children(func() { content(b) })
	studioTooltip(c, b, tip)
	return b
}

func (s *viewState) renderNodeSwitcherTrigger(c *ui.Context, active core.NodeSnapshot) ui.Element {
	t := tokens(c)
	activeChecking := s.nodeChecking(active.Record.NodeID)
	dotKind := nodeDotKind(activeChecking, active.Online)
	activeName := s.nodeName(c, active)
	activeHW := s.nodeHardwareLabel(c, active)
	trigger := ui.Row(c.Key("node-switcher-trigger")).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.Control).
		Background(t.Color.Surface).Border(1, t.Color.BorderDefault).
		Role(ui.RolePopUpButton).Focusable().Expanded(s.nodes.switcherOpen).
		Label(tr(c, "nodes.switcher.list_aria")).Value(activeName)
	if trigger.Pressed() {
		trigger.Background(t.Color.SurfacePressed).Border(1, t.Color.BorderStrong)
	} else if trigger.Hovered() || s.nodes.switcherOpen {
		trigger.Border(1, t.Color.BorderStrong)
	}
	if trigger.Clicked() {
		next := !s.nodes.switcherOpen
		s.closeSidebarPopoversExcept(nil)
		s.nodes.switcherOpen = next
	}
	var nameEl, hwEl ui.Element
	trigger.Children(func() {
		vGrow(c, t.Space.Rel.Atomic, func() {
			hRow(c, t.Space.Rel.Atomic, func() {
				ui.Box(c).Size(12, 12).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					if activeChecking {
						dotLoader(c, dots.PatternRadar, 12, stateColor(c, stateActive), "")
					} else {
						ui.Box(c).Size(7, 7).Shrink(0).Radius(t.Radius.Full).Background(stateColor(c, dotKind))
					}
				})
				ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					renderBrandOSIcon(c, nodeOSHint(active), 13, t.Color.FgSecondary)
				})
				nameEl = ui.Text(c, activeName).Bold().FontSize(t.Type.Body).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
			}).MinWidth(0)
			ui.Box(c).FillWidth().MinWidth(0).MinHeight(captionLineHeight(c)).Children(func() {
				if activeHW != "" {
					hwEl = renderHardwareCaptionLine(c, distinctNodeGPUHint(active, activeHW), activeHW, false)
				}
			})
		})
		components.Icon(c, pick(s.nodes.switcherOpen, remixicon.ChevronUp, remixicon.ChevronDown)).Size(14, 14).Shrink(0).TextColor(t.Color.FgSecondary).Role(ui.RoleNone)
	})
	tooltipOnParentIfAnyTruncated(c, trigger,
		truncatedTextCandidate{el: nameEl, text: activeName, size: t.Type.Body, weight: 700},
		truncatedTextCandidate{el: hwEl, text: activeHW, size: t.Type.Caption, weight: 400},
	)
	return trigger
}

func (s *viewState) nodeSwitcher(c *ui.Context) {
	t := tokens(c)
	active := s.activeNode()
	nodes := s.nodes.snapshots
	if len(nodes) == 0 {
		nodes = []core.NodeSnapshot{active}
	}
	vStack(c, t.Space.Rel.Atomic, func() {
		studioTooltipGroup(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Padding(0, t.Space.Inset.ControlY).Gap(t.Space.Rel.Atomic), func() {
			ui.Text(c, tr(c, "nodes.switcher.label")).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).Grow(1).MinWidth(0).SingleLine()
			iconButton(c, remixicon.Eye, tr(c, "nodes.action.config_current"), components.IconButtonCompact).Size(24, 24).Padding(0).
				OnClick(func() { s.nodes.switcherOpen = false; s.openNodeConfig(active.Record.NodeID) })
			iconButton(c, remixicon.Plus, tr(c, "nodes.dialog.title"), components.IconButtonCompact).Size(24, 24).Padding(0).
				OnClick(func() { s.nodes.switcherOpen = false; s.openAddNodeDialog() })
		})
		trigger := s.renderNodeSwitcherTrigger(c, active)
		popWidth := c.Theme().Space(112)
		studioPopover(c, trigger, &s.nodes.switcherOpen, popoverMotion{kind: motionMenu, width: popWidth}, func(panel ui.Element) {
			panel.AttachTo(trigger, ui.AnchorBottomLeft, ui.AnchorTopLeft).
				Margin(t.Space.Rel.Atomic, 0, 0, 0).Width(popWidth).MaxWidthPercent(96).
				Label(tr(c, "nodes.switcher.list_aria"))
			popoverBody(c, panel, func() { s.renderNodeSwitcherPopoverBody(c, nodes, active.Record.NodeID) })
		})
	}).MinWidth(0)
}

type switcherRowSlots struct {
	hasUpgrade bool
	hasRemove  bool
}

func (s *viewState) renderNodeSwitcherPopoverBody(c *ui.Context, nodes []core.NodeSnapshot, activeID string) {
	t := tokens(c)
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
	col := ui.Column(c.Key("node-switcher-popover-body")).FillWidth().Gap(t.Space.Rel.Tight).Transition(sizeHeightTransition(c))
	searchSt := ui.Local(col, "node-switcher-search", func() selectSearchState { return selectSearchState{} })
	col.Children(func() {
		studioTooltipGroup(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
			ui.Text(c, tr(c, "nodes.popover.title")).Bold().FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
			popSummary := trf(c, "nodes.popover.summary", "online", online, "total", len(nodes))
			truncText(c, popSummary, t.Type.Caption, 400, t.Color.FgSecondary, true).Grow(1)
			refreshIconButton(c, tr(c, "nodes.popover.check_all"), s.nodes.checkAllBusy).
				Size(28, 28).Disabled(s.busy || s.nodes.checkAllBusy || len(s.nodes.checking) > 0).OnClick(s.checkAllNodes)
		})

		if len(nodes) >= selectSearchThreshold {
			ph := tr(c, "common.select.search_placeholder")
			studioTextBox(c.Key("node-switcher-query"), &searchSt.query, components.TextBoxOptions{LeadingIcon: remixicon.Search()}).
				FillWidth().Placeholder(ph).Label(tr(c, "nodes.popover.title") + " · " + ph)
		} else if searchSt.query != "" {
			searchSt.query = ""
		}

		matched := 0
		verticalFadeScrollBleed(c, "node-switcher-list", 310, tr(c, "nodes.switcher.list_aria"), t.Card.Padding, func() {
			vStack(c, t.Space.Rel.Atomic, func() {
				for _, node := range nodes {
					if selectQueryMatches(searchSt.query, s.nodeName(c, node), s.nodeHardwareLabel(c, node)) {
						matched++
						s.renderNodeSwitcherRow(c, node, node.Record.NodeID == activeID, slots)
					}
				}
			})
		})
		if matched == 0 {
			studioSelectNoMatch(c, searchSt.query, len(nodes))
		}

		cardDivider(c)
		addLabel := tr(c, "nodes.switcher.add")
		addRow := ui.Row(c.Key("popover-add-node")).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
			Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY).Radius(t.Radius.Control).Role(ui.RoleButton).Focusable().Label(addLabel)
		applyHoverPressBg(addRow, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
		addRow.OnClick(func() { s.nodes.switcherOpen = false; s.openAddNodeDialog() })
		addRow.Children(func() {
			ui.Box(c).Size(34, 20).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				remixicon.Icon(c, remixicon.Plus, 14, t.Color.Accent, addRow)
			})
			addTxt := ui.Text(c, addLabel).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine()
			tooltipOnParentIfTruncated(c, addRow, addTxt, addLabel, t.Type.Body, 400)
		})
	})
}
