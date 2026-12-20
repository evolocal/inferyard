package pages

import (
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	"inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderNodeSwitcherAvatar(node core.NodeSnapshot, selected bool, dotKind design.StateKind) {
	t := design.TokensOf()
	tileBg := pick(selected, t.Color.Elevated, t.Color.Sunken)
	iconTint := pick(selected, t.Color.FgPrimary, t.Color.FgSecondary)
	ui.Box().Style(style.Width(34), style.Height(34), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		ui.Box().Style(style.Width(32), style.Height(32), style.Radius(t.Radius.Control), style.Background(tileBg), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			renderBrandOSIcon(nodeOSHint(node), 16, iconTint)
		})
		ui.Box().Style(style.Position(style.Absolute), style.Bottom(0), style.Right(0), style.Width(10), style.Height(10), style.Radius(t.Radius.Full), style.Background(t.Color.Elevated), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(t.Radius.Full), style.Background(design.TokensOf().State.ForKind(dotKind)))
		})
	})
}

func (s *viewState) nodeSwitcherRowMeta(node core.NodeSnapshot, name string, isLocal, checking bool) (string, style.Color, []string) {
	t := design.TokensOf()
	statusText, statusColor := "", t.Color.FgTertiary
	switch {
	case checking:
		statusText, statusColor = tr("nodes.status.checking"), design.TokensOf().State.ForKind(design.StateActive)
	case isLocal:
		if name != tr("nodes.role.local") {
			statusText = tr("nodes.role.local")
		}
	case !node.Online:
		statusText = tr("nodes.remote.offline")
	case node.LatencyMS != nil:
		statusText = trf("nodes.status.latency_short", "ms", *node.LatencyMS)
	}
	subParts := appendNonEmpty(nil, s.nodeHardwareLabel(node))
	if !node.Online {
		lastSeen := tr("nodes.last_seen_unknown")
		if seen := node.Record.LastSeenAt; seen != nil && !seen.IsZero() {
			lastSeen = trf("nodes.last_seen", "time", s.formatNodeAgo(*seen))
		}
		subParts = append(subParts, lastSeen)
	} else if active := activeNodeServiceCount(node); active > 0 {
		subParts = append(subParts, trf("nodes.activity.services", "count", active))
	}
	if count := activeNodeDownloadCount(node); count > 0 {
		subParts = append(subParts, trf("nodes.activity.downloads", "count", count))
	}
	return statusText, statusColor, subParts
}

func nodeSwitcherStatusMinWidth() float32 {
	t := design.TokensOf()
	var maxW float32
	for _, sample := range []string{
		tr("nodes.status.checking"),
		tr("nodes.remote.offline"),
		tr("nodes.role.local"),
		trf("nodes.status.latency_short", "ms", 999),
	} {
		maxW = max(maxW, tabularSampleWidth(sample, t.Type.ShellLabel, 400))
	}
	return maxW
}

func (s *viewState) renderNodeSwitcherRow(node core.NodeSnapshot, selected bool, slots switcherRowSlots) {
	t := design.TokensOf()
	nodeID := node.Record.NodeID
	name := s.nodeName(node)
	isLocal := nodeID == core.LocalNodeID
	checking := s.nodeChecking(nodeID)
	dotKind := nodeDotKind(checking, node.Online)
	statusText, statusColor, subParts := s.nodeSwitcherRowMeta(node, name, isLocal, checking)

	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic),
		style.Padding(0, t.Space.Inset.NestedY, 0, 0), style.Radius(t.Radius.Control),
		siblingPositionTransition(),
	}
	if selected {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection))
	} else {
		rowAttrs = append(rowAttrs,
			style.Hover(style.Background(t.Color.SurfaceHover)),
			style.Pressed(style.Background(t.Color.SurfacePressed)),
		)
	}
	row := ui.Row().Key("switcher-row-" + nodeID).Style(rowAttrs...)
	row.Children(func() {
		s.renderNodeSwitcherSelectBtn(row, node, nodeSwitcherSelectSpec{
			name: name, selected: selected, dotKind: dotKind,
			statusText: statusText, statusColor: statusColor, subParts: subParts,
		})
		s.renderNodeSwitcherActions(node, name, isLocal, checking, slots)
	})
}

type nodeSwitcherSelectSpec struct {
	name        string
	selected    bool
	dotKind     design.StateKind
	statusText  string
	statusColor style.Color
	subParts    []string
}

func (s *viewState) renderNodeSwitcherSelectBtn(row ui.Element, node core.NodeSnapshot, spec nodeSwitcherSelectSpec) {
	t, nodeID := design.TokensOf(), node.Record.NodeID
	_ = row
	selectBtn := ui.Row().Key("switcher-sel-"+nodeID).Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)).FocusRingOffset(-2).
		Role(ui.RoleButton).Focusable().AccessSelected(spec.selected).Label(tr("nodes.action.switch") + " · " + spec.name)
	selectBtn.OnClick(func() { s.nodes.switcherOpen = false; s.selectViewNode(nodeID); s.notify() })
	var nameEl, hwEl ui.Element
	hwText := strings.Join(spec.subParts, " · ")
	selectBtn.Children(func() {
		s.renderNodeSwitcherAvatar(node, spec.selected, spec.dotKind)
		vGrow(t.Space.Rel.Atomic, func() {
			outdatedVer := ""
			if ver := s.nodeCLIVersion(node); s.nodeCLIOutdated(node) && ver != "" {
				outdatedVer = "v" + ver
			}
			statusSlotW := nodeSwitcherStatusMinWidth()
			hRow(t.Space.Rel.Tight, func() {
				ui.Box().Style(style.Basis(boldStableWidth(spec.name, t.Type.Body)), style.Shrink(1), style.MinWidth(0), style.Align(style.Start)).Children(func() {
					nameAttrs := []style.Attr{style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)}
					if spec.selected {
						nameAttrs = append(nameAttrs, style.FontWeight(style.Bold))
					}
					nameEl = ui.Text(spec.name).Style(nameAttrs...).TruncateMiddle()
				})
				if outdatedVer != "" {
					ui.Box().Key("switcher-outdated-"+nodeID).Style(style.NoShrink(true), collapseTransition()).Children(func() {
						smBadge(outdatedVer, design.StateWarning, badgeSoft)
					})
				}
				ui.Box().Style(style.MinWidth(statusSlotW), style.NoShrink(true), style.Align(style.Start), style.Justify(style.Center)).Children(func() {
					if spec.statusText != "" {
						ui.Text(spec.statusText).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(spec.statusColor), style.SingleLine(true))
					}
				})
				ui.Spacer()
				ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					if spec.selected {
						design.Icon(kubai.Check).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.Accent)).Role(ui.RoleNone)
					}
				})
			}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
			hRow(t.Space.Rel.Atomic, func() {
				if hwText != "" {
					hwEl = renderHardwareCaptionLine(distinctNodeGPUHint(node, hwText), hwText, false)
				}
			}).Style(style.MinWidth(0), style.MinHeight(captionLineHeight()))
		})
	})
	tooltipOnParentIfAnyTruncated(selectBtn,
		truncatedTextCandidate{el: nameEl, text: spec.name, size: t.Type.Body, weight: pick(spec.selected, 700, 400)},
		truncatedTextCandidate{el: hwEl, text: hwText, size: t.Type.Caption, weight: 400},
	)
}

func (s *viewState) renderNodeSwitcherActions(node core.NodeSnapshot, name string, isLocal, checking bool, slots switcherRowSlots) {
	t, nodeID := design.TokensOf(), node.Record.NodeID
	design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
		if slots.hasUpgrade {
			ui.Box().Key("node-upgrade-slot-"+nodeID).Style(style.Width(28), style.Height(28), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center), collapseTransition()).Children(func() {
				if visible, _ := s.nodeUpgradeVisible(node); visible {
					s.nodeSwitcherUpgradeButton(node)
				}
			})
		}
		ui.Row().Key("node-actions-trailing-"+nodeID).Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), siblingPositionTransition()).Children(func() {
			nodeSwitcherGhostBtn(tr("nodes.action.check"), name, checking || s.busy, func(b ui.Element) {
				if checking {
					design.DotLoader(dots.PatternRadar, 14, design.TokensOf().State.ForKind(design.StateActive), "")
				} else {
					design.Icon(kubai.RefreshCw).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
				}
			}).OnClick(func() { s.checkNode(nodeID); s.notify() })
			nodeSwitcherGhostBtn(tr("nodes.action.config"), name, false, func(b ui.Element) {
				design.Icon(kubai.Eye).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			}).OnClick(func() { s.nodes.switcherOpen = false; s.openNodeConfig(nodeID); s.notify() })
			if slots.hasRemove {
				if !isLocal {
					nodeSwitcherGhostBtn(tr("nodes.action.remove"), name, false, func(b ui.Element) {
						design.Icon(kubai.Trash).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(design.TokensOf().State.ForKind(design.StateDanger))).Role(ui.RoleNone)
					}).OnClick(func() { s.nodes.switcherOpen = false; s.requestRemoveNode(nodeID); s.notify() })
				} else {
					ui.Box().Style(style.Width(28), style.Height(28), style.NoShrink(true))
				}
			}
		})
	})
}
