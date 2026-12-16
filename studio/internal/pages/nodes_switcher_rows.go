package pages

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	"inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderNodeSwitcherAvatar(c *ui.Context, node core.NodeSnapshot, selected bool, dotKind stateKind) {
	t := tokens(c)
	tileBg := pick(selected, t.Color.Elevated, t.Color.Sunken)
	iconTint := pick(selected, t.Color.FgPrimary, t.Color.FgSecondary)
	ui.Box(c).Size(34, 34).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		ui.Box(c).Size(32, 32).Radius(t.Radius.Control).Background(tileBg).Border(1, t.Color.BorderSubtle).
			AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			renderBrandOSIcon(c, nodeOSHint(node), 16, iconTint)
		})
		ui.Box(c).Absolute().Bottom(0).Right(0).Size(10, 10).Radius(t.Radius.Full).Background(t.Color.Elevated).
			AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			ui.Box(c).Size(7, 7).Radius(t.Radius.Full).Background(stateColor(c, dotKind))
		})
	})
}

func (s *viewState) nodeSwitcherRowMeta(c *ui.Context, node core.NodeSnapshot, name string, isLocal, checking bool) (string, ui.Color, []string) {
	t := tokens(c)
	statusText, statusColor := "", t.Color.FgTertiary
	switch {
	case checking:
		statusText, statusColor = tr(c, "nodes.status.checking"), stateColor(c, stateActive)
	case isLocal:
		if name != tr(c, "nodes.role.local") {
			statusText = tr(c, "nodes.role.local")
		}
	case !node.Online:
		statusText = tr(c, "nodes.remote.offline")
	case node.LatencyMS != nil:
		statusText = trf(c, "nodes.status.latency_short", "ms", *node.LatencyMS)
	}
	subParts := appendNonEmpty(nil, s.nodeHardwareLabel(c, node))
	if !node.Online {
		lastSeen := tr(c, "nodes.last_seen_unknown")
		if seen := node.Record.LastSeenAt; seen != nil && !seen.IsZero() {
			lastSeen = trf(c, "nodes.last_seen", "time", s.formatNodeAgo(c, *seen))
		}
		subParts = append(subParts, lastSeen)
	} else if active := activeNodeServiceCount(node); active > 0 {
		subParts = append(subParts, trf(c, "nodes.activity.services", "count", active))
	}
	if count := activeNodeDownloadCount(node); count > 0 {
		subParts = append(subParts, trf(c, "nodes.activity.downloads", "count", count))
	}
	return statusText, statusColor, subParts
}

func nodeSwitcherStatusMinWidth(c *ui.Context) float32 {
	t := tokens(c)
	var maxW float32
	for _, sample := range []string{
		tr(c, "nodes.status.checking"),
		tr(c, "nodes.remote.offline"),
		tr(c, "nodes.role.local"),
		trf(c, "nodes.status.latency_short", "ms", 999),
	} {
		maxW = max(maxW, tabularSampleWidth(c, sample, t.Type.ShellLabel, 400))
	}
	return maxW
}

func (s *viewState) renderNodeSwitcherRow(c *ui.Context, node core.NodeSnapshot, selected bool, slots switcherRowSlots) {
	t := tokens(c)
	nodeID := node.Record.NodeID
	name := s.nodeName(c, node)
	isLocal := nodeID == core.LocalNodeID
	checking := s.nodeChecking(nodeID)
	dotKind := nodeDotKind(checking, node.Online)
	statusText, statusColor, subParts := s.nodeSwitcherRowMeta(c, node, name, isLocal, checking)

	row := ui.Row(c.Key("switcher-row-"+nodeID)).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(0, t.Space.Inset.NestedY, 0, 0).Radius(t.Radius.Control).
		Transition(siblingPositionTransition(c))
	row.Children(func() {
		s.renderNodeSwitcherSelectBtn(c, row, node, nodeSwitcherSelectSpec{
			name: name, selected: selected, dotKind: dotKind,
			statusText: statusText, statusColor: statusColor, subParts: subParts,
		})
		s.renderNodeSwitcherActions(c, node, name, isLocal, checking, slots)
	})
}

type nodeSwitcherSelectSpec struct {
	name        string
	selected    bool
	dotKind     stateKind
	statusText  string
	statusColor ui.Color
	subParts    []string
}

func (s *viewState) renderNodeSwitcherSelectBtn(c *ui.Context, row ui.Element, node core.NodeSnapshot, spec nodeSwitcherSelectSpec) {
	t, nodeID := tokens(c), node.Record.NodeID
	selectBtn := ui.Row(c.Key("switcher-sel-"+nodeID)).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Inset.NestedY).
		Radius(t.Radius.Control).FocusRingOffset(-2).
		Role(ui.RoleButton).Focusable().AccessSelected(spec.selected).Label(tr(c, "nodes.action.switch") + " · " + spec.name)
	if spec.selected {
		row.Background(t.Color.AccentSelection)
	} else if selectBtn.Pressed() {
		row.Background(t.Color.SurfacePressed)
	} else if selectBtn.Hovered() {
		row.Background(t.Color.SurfaceHover)
	}
	selectBtn.OnClick(func() { s.nodes.switcherOpen = false; s.selectViewNode(nodeID) })
	var nameEl, hwEl ui.Element
	hwText := strings.Join(spec.subParts, " · ")
	selectBtn.Children(func() {
		s.renderNodeSwitcherAvatar(c, node, spec.selected, spec.dotKind)
		vGrow(c, t.Space.Rel.Atomic, func() {
			outdatedVer := ""
			if ver := s.nodeCLIVersion(node); s.nodeCLIOutdated(node) && ver != "" {
				outdatedVer = "v" + ver
			}
			statusSlotW := nodeSwitcherStatusMinWidth(c)
			hRow(c, t.Space.Rel.Tight, func() {
				ui.Box(c).Basis(boldStableWidth(c, spec.name, t.Type.Body)).Shrink(1).MinWidth(0).AlignItems(ui.Start).Children(func() {
					nameEl = ui.Text(c, spec.name).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).
						MinWidth(0).SingleLine().TruncateMiddle()
					if spec.selected {
						nameEl.Bold()
					}
				})
				if outdatedVer != "" {
					ui.Box(c.Key("switcher-outdated-" + nodeID)).Shrink(0).Transition(collapseTransition(c)).Children(func() {
						smBadge(c, outdatedVer, stateWarning, badgeSoft)
					})
				}
				ui.Box(c).MinWidth(statusSlotW).Shrink(0).AlignItems(ui.Start).Justify(ui.Center).Children(func() {
					if spec.statusText != "" {
						ui.Text(c, spec.statusText).FontSize(t.Type.ShellLabel).FontFeatures("tnum").TextColor(spec.statusColor).SingleLine()
					}
				})
				ui.Spacer(c)
				ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					if spec.selected {
						components.Icon(c, kubai.Check).Size(14, 14).Shrink(0).TextColor(t.Color.Accent).Role(ui.RoleNone)
					}
				})
			}).MinWidth(0).MinHeight(badgeRowMinHeight(c))
			hRow(c, t.Space.Rel.Atomic, func() {
				if hwText != "" {
					hwEl = renderHardwareCaptionLine(c, distinctNodeGPUHint(node, hwText), hwText, false)
				}
			}).MinWidth(0).MinHeight(captionLineHeight(c))
		})
	})
	tooltipOnParentIfAnyTruncated(c, selectBtn,
		truncatedTextCandidate{el: nameEl, text: spec.name, size: t.Type.Body, weight: pick(spec.selected, 700, 400)},
		truncatedTextCandidate{el: hwEl, text: hwText, size: t.Type.Caption, weight: 400},
	)
}

func (s *viewState) renderNodeSwitcherActions(c *ui.Context, node core.NodeSnapshot, name string, isLocal, checking bool, slots switcherRowSlots) {
	t, nodeID := tokens(c), node.Record.NodeID
	studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
		if slots.hasUpgrade {
			ui.Box(c.Key("node-upgrade-slot-"+nodeID)).Size(28, 28).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).
				Transition(collapseTransition(c)).Children(func() {
				if visible, _ := s.nodeUpgradeVisible(node); visible {
					s.nodeSwitcherUpgradeButton(c, node)
				}
			})
		}
		ui.Row(c.Key("node-actions-trailing-" + nodeID)).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
			Transition(siblingPositionTransition(c)).Children(func() {
			nodeSwitcherGhostBtn(c, tr(c, "nodes.action.check"), name, checking || s.busy, func(b ui.Element) {
				if checking {
					dotLoader(c, dots.PatternRadar, 14, stateColor(c, stateActive), "")
				} else {
					kubai.Icon(c, kubai.RefreshCw, 14, t.Color.FgSecondary, b)
				}
			}).OnClick(func() { s.checkNode(nodeID) })
			nodeSwitcherGhostBtn(c, tr(c, "nodes.action.config"), name, false, func(b ui.Element) {
				kubai.Icon(c, kubai.Eye, 14, t.Color.FgSecondary, b)
			}).OnClick(func() { s.nodes.switcherOpen = false; s.openNodeConfig(nodeID) })
			if slots.hasRemove {
				if !isLocal {
					nodeSwitcherGhostBtn(c, tr(c, "nodes.action.remove"), name, false, func(b ui.Element) {
						kubai.Icon(c, kubai.Trash, 14, stateColor(c, stateDanger), b)
					}).OnClick(func() { s.nodes.switcherOpen = false; s.requestRemoveNode(nodeID) })
				} else {
					ui.Box(c).Size(28, 28).Shrink(0)
				}
			}
		})
	})
}
