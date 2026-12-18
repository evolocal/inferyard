package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	defaultFactGridMaxCols     = 3
	defaultFactGridMinColWidth = float32(180)
)

// factGridItem describes a single label-above-value entry in factGrid.
type factGridItem struct {
	Label      string
	Value      string
	ValueNode  func() // Optional custom value builder; replaces default Value rendering when non-nil.
	Leading    func() // Optional 14x14 leading icon rendered beside the value.
	Subtext    string
	FullWidth  bool
	Monospace  bool
	SingleLine bool
	Copyable   bool
	CopyText   string // Optional text copied when Copyable is true; defaults to Value.
}

// factGridOptions tunes responsive column behavior for factGrid and factGridWell.
type factGridOptions struct {
	MaxCols     int     // Maximum columns (defaults to 3).
	MinColWidth float32 // Minimum width per column before dropping a column (defaults to 180).
	HintWidth   float32 // Optional fallback width passed to containerWidth (0 uses scoped hint).
	Gap         float32 // Grid gap (defaults to t.Space.Rel.Group).
}

func resolveFactGridOptions(opts []factGridOptions) (maxCols int, minColW, hintW, gap float32) {
	t := tokens()
	maxCols = defaultFactGridMaxCols
	minColW = defaultFactGridMinColWidth
	gap = t.Space.Rel.Group
	if len(opts) == 0 {
		return maxCols, minColW, hintW, gap
	}
	o := opts[0]
	if o.MaxCols > 0 {
		maxCols = o.MaxCols
	}
	if o.MinColWidth > 0 {
		minColW = o.MinColWidth
	}
	if o.HintWidth > 0 {
		hintW = o.HintWidth
	}
	if o.Gap > 0 {
		gap = o.Gap
	}
	return maxCols, minColW, hintW, gap
}

// factGrid renders a responsive label-above-value grid that drops columns
// cleanly (3 -> 2 -> 1 or 2 -> 1) as its container narrows without truncating text.
func factGrid(items []factGridItem, opts ...factGridOptions) {
	if len(items) == 0 {
		return
	}
	maxCols, minColW, hintW, gap := resolveFactGridOptions(opts)
	host := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
	cols := gridColumnsForWidth(containerWidth(host, hintW), minColW, gap, maxCols)
	host.Children(func() {
		ui.Box().Style(
			style.Width(style.Fill),
			style.MinWidth(0),
			style.Columns(style.Repeat(cols, style.Fr(1))),
			style.Gap(gap),
		).Children(func() {
			for _, item := range items {
				renderFactGridCell(item, cols)
			}
		})
	})
}

// factGridWell wraps factGrid inside a borderless pale-fill cardInsetWell
// (with a BorderStrong outline preserved in HighContrast mode).
func factGridWell(items []factGridItem, opts ...factGridOptions) {
	if len(items) == 0 {
		return
	}
	t := tokens()
	well := cardInsetWell(ui.Column().Style(
		style.Width(style.Fill),
		style.MinWidth(0),
		style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface),
	))
	innerW := max(float32(160), containerWidth(well, 0)-t.Space.Inset.Surface*2)
	well.Children(func() {
		withContainerWidthHint(innerW, func() {
			factGrid(items, opts...)
		})
	})
}

func renderFactGridCell(item factGridItem, cols int) {
	t := tokens()
	cellAttrs := []style.Attr{style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)}
	if item.FullWidth && cols > 1 {
		cellAttrs = append(cellAttrs, style.ColumnSpan(cols))
	}
	ui.Column().Style(cellAttrs...).Children(func() {
		if item.Label != "" {
			lblEl := ui.Text(item.Label).Style(
				style.FontSize(t.Type.Caption),
				style.TextColor(t.Color.FgTertiary),
				style.MinWidth(0),
				style.SingleLine(true),
			)
			studioTooltipIfTruncated(lblEl, item.Label, item.Label, t.Type.Caption, false)
		}
		renderFactGridValue(item)
		if item.Subtext != "" {
			prettyText(item.Subtext).Style(
				style.FontSize(t.Type.Caption),
				style.TextColor(t.Color.FgSecondary),
				style.MinWidth(0),
			)
		}
	})
}

func renderFactGridValue(item factGridItem) {
	t := tokens()
	copyTarget := strings.TrimSpace(cmp.Or(item.CopyText, item.Value))
	showCopy := item.Copyable && copyTarget != ""

	renderValueContent := func() {
		if item.ValueNode != nil {
			ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Justify(style.Start)).Children(item.ValueNode)
			return
		}
		display := item.Value
		fg := t.Color.FgPrimary
		if strings.TrimSpace(display) == "" {
			display = tr("common.missing")
			fg = t.Color.FgTertiary
		}
		valAttrs := []style.Attr{
			style.FontSize(t.Type.Body),
			style.FontWeight(500),
			style.TextColor(fg),
			style.Grow(1),
			style.MinWidth(0),
		}
		if item.Monospace || hasDigit(display) {
			valAttrs = append(valAttrs, style.FontFeatures("tnum"))
		}
		if item.SingleLine {
			valAttrs = append(valAttrs, style.SingleLine(true))
		}
		valEl := ui.Text(display).Style(valAttrs...).Selectable()
		if item.SingleLine {
			valEl.TruncateMiddle()
			if item.Value != "" {
				studioTooltipIfTruncated(valEl, display, item.Value, t.Type.Body, false)
			}
		}
	}

	if item.Leading == nil && !showCopy {
		renderValueContent()
		return
	}
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		if item.Leading != nil {
			ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(item.Leading)
		}
		renderValueContent()
		if showCopy {
			copyLabel := tr("common.copy")
			if item.Label != "" {
				copyLabel = copyLabel + " " + item.Label
			}
			iconButton(remixicon.Copy, copyLabel, design.IconButtonCompact).
				Style(style.Width(t.Control.XS), style.Height(t.Control.XS), style.Padding(0)).
				OnClick(func() {
					copyStudioText(copyTarget)
				})
		}
	})
}

// overflowBadgeChip renders a neutral "+N" pill with an optional hover tooltip
// summarizing the hidden badges.
func overflowBadgeChip(hiddenCount int, tooltip string) ui.Element {
	if hiddenCount <= 0 {
		return ui.Element{}
	}
	el := smBadge(fmt.Sprintf("+%d", hiddenCount), stateNeutral, badgeSoft)
	if tooltip != "" {
		studioTooltip(el, tooltip)
	}
	return el
}

// capBadges renders at most maxVisible badge builders and replaces any remaining
// entries with a neutral "+N" overflowBadgeChip carrying overflowTooltip.
func capBadges(badges []func(), maxVisible int, overflowTooltip string) {
	if len(badges) == 0 {
		return
	}
	if maxVisible < 0 {
		maxVisible = 0
	}
	limit := min(len(badges), maxVisible)
	for i := 0; i < limit; i++ {
		if badges[i] != nil {
			badges[i]()
		}
	}
	if hidden := len(badges) - limit; hidden > 0 {
		overflowBadgeChip(hidden, overflowTooltip)
	}
}

// capBadgeLabels renders at most maxVisible smBadge items from labels and caps
// the remainder into a neutral "+N" chip whose tooltip lists the hidden labels.
func capBadgeLabels(labels []string, maxVisible int, kind stateKind, st badgeStyle) {
	if len(labels) == 0 {
		return
	}
	if maxVisible < 0 {
		maxVisible = 0
	}
	limit := min(len(labels), maxVisible)
	for i := 0; i < limit; i++ {
		smBadge(labels[i], kind, st)
	}
	if hidden := len(labels) - limit; hidden > 0 {
		overflowBadgeChip(hidden, strings.Join(labels[limit:], tr("common.list_separator")))
	}
}
