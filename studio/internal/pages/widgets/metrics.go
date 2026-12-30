package widgets

import (
	"cmp"
	"fmt"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	defaultFactGridMaxCols     = 3
	defaultFactGridMinColWidth = float32(180)
)

type KPIStripItem struct {
	Icon                    func() *ui.SVG
	Label, Value, Unit, Sub string
	DotKind, BarKind        design.StateKind
	ShowDot, ShowBar        bool
	BarRatio                float64
}
type KPIStripOptions struct {
	FitMetricScale    func(samples []string, baseSize float32, weight int, availW float32) float32
	CaptionLineHeight float32
}

func defaultFitMetricScale(samples []string, baseSize float32, weight int, availW float32) float32 {
	if ui.Current() == nil || availW <= 0 || baseSize <= 0 || len(samples) == 0 {
		return baseSize
	}
	var maxW float32
	for _, sample := range samples {
		EmitIf(sample != "", func() { maxW = max(maxW, defaultMeasureTextWidth(sample, baseSize, weight, true)) })
	}
	return Pick(maxW <= availW || maxW <= 0, baseSize, baseSize*max(float32(0.85), availW/max(1, maxW)))
}
func KPIStrip(items []KPIStripItem, opts ...KPIStripOptions) {
	if len(items) == 0 {
		return
	}
	t, host := design.TokensOf(), ui.Box().Style(FillMin0)
	fitFn, capH := defaultFitMetricScale, float32(0)
	if len(opts) > 0 {
		if opts[0].FitMetricScale != nil {
			fitFn = opts[0].FitMetricScale
		}
		capH = opts[0].CaptionLineHeight
	}
	if capH <= 0 {
		capH = defaultSingleLineHeight(t.Type.Caption, 16)
	}
	hostW := design.ContainerWidth(host, 0)
	cols := design.GridColumnsForWidth(hostW, 158, t.Space.Rel.Group, len(items))
	perTileInner := max(float32(110), (hostW-t.Space.Rel.Group*float32(max(0, cols-1)))/float32(cols)-t.Space.Inset.Surface*2-2)
	valSamples := make([]string, 0, len(items)*2)
	for _, it := range items {
		valSamples = append(valSamples, strings.TrimSpace(it.Value+" "+it.Unit))
		EmitIf(HasDigit(it.Value) || it.Value == "—", func() { valSamples = append(valSamples, strings.TrimSpace("999.9 "+it.Unit)) })
	}
	metricSize, valRowMinH := fitFn(valSamples, t.Type.Metric, 600, perTileInner), max(capH, float32(math.Ceil(float64(t.Type.Metric*1.25))))
	host.Children(func() {
		GridCols(cols, t.Space.Rel.Group).Children(func() {
			for _, item := range items {
				tile := design.ApplyMaterial(ui.Column().Style(FillMin0, style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)), design.MaterialCard)
				EmitIf(HighContrast(), func() { design.ApplyBorderOverlay(tile, 1.5, t.Color.BorderDefault, t.Radius.Surface) })
				tile.Children(func() {
					HRow(t.Space.Rel.Atomic, func() {
						TipTrunc(CapTxt(item.Label, t.Color.FgSecondary, SingleMin0), item.Label, t.Type.Caption, false)
					})
					fullVal, valEl := strings.TrimSpace(item.Value+" "+item.Unit), ui.Element{}
					ui.Row().Style(FillMin0, style.MinHeight(valRowMinH), style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Label(fullVal).Children(func() {
						valEl = TxtOf(item.Value, metricSize, t.Color.FgPrimary, style.FontWeight(600), TNumSingle, style.MinWidth(0))
						EmitIf(item.Unit != "", func() { CapTxt(item.Unit, t.Color.FgTertiary, TNumSingle, NoShrink) })
					})
					design.TooltipIfTruncatedStyled(valEl, item.Value, fullVal, design.TooltipStyleOptions{FontSize: metricSize, FontWeight: 600, AlignStart: true, ShowArrow: true})
					RowOf(0, func() {
						if item.ShowBar {
							MiniProgressBar(item.BarRatio, Pick(item.BarKind != design.StateNeutral, design.StateScale(item.BarKind).Solid, t.Color.Accent), 0)
						} else if item.Sub != "" {
							TruncText(item.Sub, t.Type.Caption, 400, t.Color.FgTertiary, true)
						}
					}, WFill, style.MinHeight(capH))
				})
			}
		})
	})
}

type PhaseProgressOptions struct {
	Labels          []string
	Current         int
	RowLabel        string
	Failed          bool
	BoldStableWidth func(label string, size float32) float32
}

func PhaseProgress(o PhaseProgressOptions) {
	t, stepFont := design.TokensOf(), CurrentTheme().Rem(.86)
	boldW := o.BoldStableWidth
	if boldW == nil {
		boldW = func(label string, size float32) float32 {
			return float32(math.Ceil(float64(defaultMeasureTextWidth(label, size, 700, HasDigit(label))))) + 2
		}
	}
	row := ui.Row().Style(WFill, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Label(o.RowLabel)
	showConn := !design.CompactForWidth(design.ContainerWidth(row, 0), 500)
	row.Children(func() {
		for i, label := range o.Labels {
			EmitIf(i > 0 && showConn, func() {
				ui.Box().Style(style.Height(2), style.MinWidth(10), style.MaxWidth(28), style.Grow(1), style.Radius(t.Radius.Full), style.Background(Pick(i <= o.Current, t.Color.Success.Solid.Alpha(.55), t.Color.BorderDefault)))
			})
			stepNum, labelW, curScale := fmt.Sprintf("%d", i+1), boldW(label, t.Type.Caption), Pick(o.Failed, t.Color.Danger, t.Color.Active)
			pill := ui.Row().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX, t.Space.Inset.MicroY, t.Space.Inset.MicroY), style.Radius(t.Radius.Control), Border1(style.Transparent))
			var cBg, cBdr, lblFg style.Color
			var circleBody func()
			switch {
			case i < o.Current:
				cBg, cBdr, lblFg, circleBody = t.Color.Success.SubtleBg, t.Color.Success.Border, t.Color.FgPrimary, func() { SVGGlyph(remixicon.Check, 12, t.Color.Success.Fg) }
			case i == o.Current:
				pill.Style(style.Background(curScale.SubtleBg), style.BorderColor(curScale.Border)).Description(trf("common.phase.current", "label", label))
				lblFg = curScale.Fg
				if o.Failed {
					cBg, cBdr, circleBody = curScale.Solid, style.Transparent, func() { TxtOf(stepNum, stepFont, SolidContrastFg(curScale.Solid), style.FontWeight(style.Bold), TNumSingle) }
				} else {
					cBg, cBdr, circleBody = curScale.SubtleBg, curScale.Border, func() { design.DotLoader(dots.PatternSpinner, 14, curScale.Fg, "") }
				}
			default:
				cBg, cBdr, lblFg, circleBody = t.Color.Sunken, t.Color.BorderSubtle, t.Color.FgTertiary, func() { TxtOf(stepNum, stepFont, t.Color.FgTertiary, TNumSingle) }
			}
			pill.Children(func() {
				CenteredSlot(20, 20, circleBody).Style(style.Radius(t.Radius.Full), style.Background(cBg), Border1(cBdr))
				BoxOf(func() { CapTxt(label, lblFg, style.SingleLine(true), StyleIf(i == o.Current, style.FontWeight(style.Bold))) }, style.MinWidth(labelW))
			})
		}
	})
}

type FactGridItem struct {
	Label, Value, Subtext, CopyText            string
	ValueNode, Leading                         func()
	FullWidth, Monospace, SingleLine, Copyable bool
}
type FactGridOptions struct {
	MaxCols                     int
	MinColWidth, HintWidth, Gap float32
	CopyAction                  func(text string) func()
}

func defaultCopyAction(text string) func() {
	trimmed := strings.TrimSpace(text)
	return func() {
		if trimmed != "" {
			if c := ui.Current(); c != nil {
				c.WriteClipboard(trimmed)
			}
		}
	}
}
func FactGrid(items []FactGridItem, opts ...FactGridOptions) {
	if len(items) == 0 {
		return
	}
	t := design.TokensOf()
	maxCols, minColW, hintW, gap, copyFn := defaultFactGridMaxCols, defaultFactGridMinColWidth, float32(0), t.Space.Rel.Group, defaultCopyAction
	if len(opts) > 0 {
		o := opts[0]
		maxCols, minColW, hintW, gap = cmp.Or(o.MaxCols, maxCols), cmp.Or(o.MinColWidth, minColW), o.HintWidth, cmp.Or(o.Gap, gap)
		if o.CopyAction != nil {
			copyFn = o.CopyAction
		}
	}
	host := ui.Box().Style(FillMin0)
	cols := design.GridColumnsForWidth(design.ContainerWidth(host, hintW), minColW, gap, maxCols)
	rowNeed := make([]bool, len(items))
	rowStart, colUsed, hasCtrl := 0, 0, false
	flush := func(end int) {
		if hasCtrl {
			for j := rowStart; j < end; j++ {
				rowNeed[j] = true
			}
		}
		rowStart, colUsed, hasCtrl = end, 0, false
	}
	for i, it := range items {
		span := Pick(cols <= 1 || it.FullWidth, max(1, cols), 1)
		EmitIf(colUsed > 0 && colUsed+span > cols, func() { flush(i) })
		hasCtrl = hasCtrl || it.ValueNode != nil || (it.Copyable && strings.TrimSpace(cmp.Or(it.CopyText, it.Value)) != "")
		colUsed += span
		EmitIf(colUsed >= cols, func() { flush(i + 1) })
	}
	flush(len(items))
	host.Children(func() {
		GridCols(cols, gap, style.MinWidth(0)).Children(func() {
			for i, item := range items {
				valMinH := Pick(rowNeed[i], t.Control.XS, float32(0))
				ui.Column().Style(style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), StyleIf(item.FullWidth && cols > 1, style.ColumnSpan(cols))).Children(func() {
					EmitIf(item.Label != "", func() {
						TipTrunc(CapTxt(item.Label, t.Color.FgTertiary, SingleMin0), item.Label, t.Type.Caption, false)
					})
					copyTarget := strings.TrimSpace(cmp.Or(item.CopyText, item.Value))
					showCopy := item.Copyable && copyTarget != ""
					inRow := item.Leading != nil || showCopy || valMinH > 0
					renderVal := func() {
						wAttr := Pick(inRow, style.Grow(1), WFill)
						if item.ValueNode != nil {
							RowOf(0, item.ValueNode, style.MinWidth(0), style.Justify(style.Start), wAttr)
							return
						}
						disp := Pick(strings.TrimSpace(item.Value) != "", item.Value, tr("common.missing"))
						el := BodyTxt(disp, Pick(strings.TrimSpace(item.Value) != "", t.Color.FgPrimary, t.Color.FgTertiary), style.FontWeight(500), style.MinWidth(0), wAttr,
							StyleIf(item.Monospace || HasDigit(disp), style.FontFeatures("tnum")), StyleIf(item.SingleLine, style.SingleLine(true))).Selectable()
						EmitIf(item.SingleLine, func() {
							el.TruncateMiddle()
							if copyTarget != "" && copyTarget != disp {
								design.Tooltip(el, copyTarget)
							} else if item.Value != "" {
								design.TooltipIfTruncated(el, disp, item.Value, t.Type.Body, false)
							}
						})
					}
					if !inRow {
						renderVal()
					} else {
						FillRow(t.Space.Rel.Atomic, func() {
							EmitIf(item.Leading != nil, func() { CenteredSlot(14, 14, item.Leading) })
							renderVal()
							EmitIf(showCopy, func() {
								IconButton(remixicon.Copy, tr("common.copy")+Pick(item.Label != "", " "+item.Label, ""), design.IconButtonCompact).Style(style.Width(t.Control.XS), style.Height(t.Control.XS), style.Padding(0)).OnClick(copyFn(copyTarget))
							})
						}).Style(StyleIf(valMinH > 0, style.MinHeight(valMinH)))
					}
					EmitIf(item.Subtext != "", func() {
						PrettyText(item.Subtext).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0))
					})
				})
			}
		})
	})
}
func FactGridWell(items []FactGridItem, opts ...FactGridOptions) {
	if len(items) == 0 {
		return
	}
	t := design.TokensOf()
	well := ui.Column().Style(FillMin0, style.Padding(t.Space.Inset.NestedY, 0))
	innerW := max(float32(160), design.ContainerWidth(well, 0))
	well.Children(func() { design.WithContainerWidthHint(innerW, func() { FactGrid(items, opts...) }) })
}
