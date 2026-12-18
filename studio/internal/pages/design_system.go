package pages

import (
	"fmt"
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	"inferyard/studio/internal/icons/kubai"
)

func heading(title string, level int) ui.Element {
	scale := tokens().Type
	size := pick(level == 1, scale.PageTitle, pick(level == 2, scale.CardTitle, scale.Section))
	return ui.Text(title).Style(style.FontWeight(style.Bold), style.FontSize(size), style.Balance(true)).Role(ui.RoleHeading).Level(level)
}

func section(title string, fn func()) {
	ui.Column().Style(style.Gap(tokens().Space.Rel.Group)).Children(func() { heading(title, 3); fn() })
}

type buttonIconSide int

const (
	buttonIconNone buttonIconSide = iota
	buttonIconLeading
	buttonIconTrailing
)

func applyButtonOpticalPaddingWithMetrics(b ui.Element, m tactileButtonMetrics, side buttonIconSide) ui.Element {
	switch side {
	case buttonIconLeading:
		return b.Style(style.Padding(0, m.PaddingX, 0, m.IconPaddingX))
	case buttonIconTrailing:
		return b.Style(style.Padding(0, m.IconPaddingX, 0, m.PaddingX))
	default:
		return b.Style(style.Padding(0, m.PaddingX))
	}
}

func sizedIconLabelButton(variant design.ButtonVariant, size controlSize, side buttonIconSide, icon func() *ui.SVG, label string) ui.Element {
	c := ui.Current()
	m := tactileButtonMetricsFor(size)
	if variant == design.ButtonLink {
		vt := tactileButtonTokensFor(variant, c.Theme().Dark)
		b := styleButtonSize(ui.ButtonBase().Role(ui.RoleButton).Style(style.Cursor(style.CursorPointer)), size).
			Style(style.Padding(0, tokens().Space.Rel.Atomic, 0, 0)).Label(label)
		labelColor, underlineColor, hovered, pressed := applyTactileButtonMaterial(b, vt, m)
		renderTactileTextButtonContent(b, m, tactileTextButtonSpec{
			label: label, leadingIcon: pick(side == buttonIconLeading, icon, nil),
			labelColor: labelColor, underlineColor: underlineColor, hovered: hovered, pressed: pressed,
		})
		return b
	}
	b := styleButtonSize(design.Button("", variant), size).Label(label)
	fg, _, _, _ := applyTactileButtonMaterial(b, tactileButtonTokensFor(variant, c.Theme().Dark), m)
	applyButtonOpticalPaddingWithMetrics(b, m, side)
	iconSlot := func() {
		kubai.Icon(icon, m.IconSize, fg, b)
	}
	b.Children(func() {
		hCenter(m.IconGap, func() {
			if side == buttonIconLeading {
				iconSlot()
			}
			ui.Text(label).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.SingleLine(true))
			if side == buttonIconTrailing {
				iconSlot()
			}
		})
	})
	return b
}

func iconLabelButton(variant design.ButtonVariant, side buttonIconSide, icon func() *ui.SVG, label string) ui.Element {
	return sizedIconLabelButton(variant, sizeMD, side, icon, label)
}
func leadingIconButton(variant design.ButtonVariant, icon func() *ui.SVG, label string) ui.Element {
	return iconLabelButton(variant, buttonIconLeading, icon, label)
}
func trailingIconButton(variant design.ButtonVariant, label string, icon func() *ui.SVG) ui.Element {
	return iconLabelButton(variant, buttonIconTrailing, icon, label)
}
func button(label string) ui.Element {
	return sizedButton(design.ButtonSecondary, sizeMD, label)
}
func primaryButton(label string) ui.Element {
	return sizedButton(design.ButtonPrimary, sizeMD, label)
}
func dangerButton(label string) ui.Element { return dangerButtonSized(sizeMD, label) }

func dangerButtonSized(size controlSize, label string) ui.Element {
	c := ui.Current()
	theme, danger, bp := c.Theme(), tokens().State.Danger, paletteFor(c.Theme().Dark).Buttons
	b := styleButtonSize(design.Button(label, design.ButtonOutline), size)
	restBg, hovBg, prsBg := theme.Surface.Mix(danger, .10), theme.Surface.Mix(danger, .18), theme.Surface.Mix(danger, .28)
	bdr, fg := danger.Alpha(.7), danger.Mix(theme.Text, .2)
	if bp.DangerBg.A > 0 && !c.Preferences().HighContrast {
		restBg, hovBg, prsBg, bdr, fg = bp.DangerBg, bp.DangerHover, bp.DangerPressed, bp.DangerBorder, bp.DangerFg
	}
	applyTactileButtonMaterial(b, tactileLightTintedTokens(restBg, hovBg, prsBg, bdr, bdr, bdr, fg, theme.Dark), tactileButtonMetricsFor(size))
	return b
}

func solidDangerButton(label string) ui.Element {
	c := ui.Current()
	t, dark := tokens(), c.Theme().Dark
	bp := paletteFor(dark).Buttons
	b := styleButtonSize(design.Button(label, design.ButtonPrimary), sizeMD)
	bg := firstColor(bp.DangerSolid, t.Color.Danger.Solid)
	applyTactileButtonMaterial(b, tactileSolidVariantTokens(bg, firstColor(bp.DangerSolidHover, bg), firstColor(bp.DangerSolidPressed, bg), style.Hex("#ffffff"), dark), tactileButtonMetricsFor(sizeMD))
	return b
}

func quietDangerButtonTokens(hovMix, prsMix, hovBdrA, prsBdrA float32) tactileVariantTokens {
	c := ui.Current()
	theme, danger := c.Theme(), tokens().State.Danger
	bp, baseSec := paletteFor(theme.Dark).Buttons, tactileSecondaryTokens(theme.Dark)
	fg := danger.Mix(theme.Text, .18)
	hovBg, prsBg := theme.Surface.Mix(danger, hovMix), theme.Surface.Mix(danger, prsMix)
	hovBorder, prsBorder := danger.Alpha(hovBdrA), danger.Alpha(prsBdrA)
	if !c.Preferences().HighContrast {
		fg = firstColor(bp.DangerFg, fg)
		if bp.DangerBg.A > 0 {
			hovBg, hovBorder = bp.DangerBg, bp.DangerBorder
		}
		if bp.DangerPressed.A > 0 {
			prsBg, prsBorder = bp.DangerPressed, bp.DangerBorder
		}
	}
	vt := tactileLightTintedTokens(baseSec.Rest.FaceTo, hovBg, prsBg, baseSec.Rest.Edge, hovBorder, prsBorder, fg, theme.Dark)
	vt.Rest.FaceFrom, vt.Rest.FaceTo = baseSec.Rest.FaceFrom, baseSec.Rest.FaceTo
	if c.Preferences().HighContrast {
		vt.Rest.Edge, vt.Hover.Edge, vt.Pressed.Edge = danger, danger, danger
	}
	return vt
}

func quietDangerButton(label string) ui.Element {
	b := styleButtonSize(design.Button(label, design.ButtonOutline), sizeMD)
	applyTactileButtonMaterial(b, quietDangerButtonTokens(.08, .16, .42, .58), tactileButtonMetricsFor(sizeMD))
	return b
}

func firstColor(primary, fallback style.Color) style.Color {
	return pick(primary.A > 0, primary, fallback)
}

func activitySpinner(label string) ui.Element {
	return dotLoader(dots.PatternOrbit, 16, tokens().Color.Active.Solid, label)
}

const defaultCompactContainerWidth = float32(760)

func compactLayout() bool { return design.CompactLayout() }

// isCompactContainer reports whether el's measured (or hinted) width is below
// threshold (scaled by active font size). Passing threshold <= 0 uses 760px.
func isCompactContainer(el ui.Element, threshold float32) bool {
	if threshold <= 0 {
		threshold = defaultCompactContainerWidth
	}
	return compactForWidth(containerWidth(el, 0), threshold)
}

// isCompactContent reports whether the current scoped container/content width
// hint is below threshold (scaled by active font size). Passing threshold <= 0
// uses 760px. Prefer this over compactLayout() inside cards, drawers, and pages.
func isCompactContent(threshold float32) bool {
	if threshold <= 0 {
		threshold = defaultCompactContainerWidth
	}
	return compactForWidth(estimatedContentWidth(), threshold)
}

// responsiveColumns chooses 1..maxCols columns for el's measured/hinted width
// using Studio's standard Rel.Group column gap.
func responsiveColumns(el ui.Element, minColW float32, maxCols int) int {
	return gridColumnsForWidth(containerWidth(el, 0), minColW, tokens().Space.Rel.Group, maxCols)
}

// contentColumns chooses 1..maxCols columns for the current scoped container
// width hint using Studio's standard Rel.Group column gap.
func contentColumns(minColW float32, maxCols int) int {
	return gridColumnsForWidth(estimatedContentWidth(), minColW, tokens().Space.Rel.Group, maxCols)
}

// responsiveHost creates a full-width measurement container, resolves its width,
// and scopes withContainerWidthHint for build so nested primitives react to
// container width rather than window width.
func responsiveHost(build func(width float32)) ui.Element {
	host := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
	w := containerWidth(host, 0)
	host.Children(func() {
		if build != nil {
			withContainerWidthHint(w, func() { build(w) })
		}
	})
	return host
}

func progressValue(done int64, total *int64) float64 {
	if total == nil || *total <= 0 || done < 0 || done > *total {
		return -1
	}
	return float64(done) / float64(*total)
}

func progressBar(value float64, label string) ui.Element {
	c := ui.Current()
	if math.IsNaN(value) || math.IsInf(value, 0) || value > 1 {
		value = -1
	}
	t := tokens()
	borderColor, trackColor := t.Color.BorderSubtle, t.Color.Sunken
	fillColor := pick(value >= 1, t.Color.Success.Solid, t.Color.Active.Solid)
	sheenColor := fillColor.Mix(style.RGB(255, 255, 255), .24)
	e := ui.Box().Style(style.Height(c.Theme().Space(2)), style.Width(style.Fill)).Role(ui.RoleProgress).Range(0, 1, value).Label(label)
	e.Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		reduced := p.ReduceMotion()
		rad := r.H / 2
		p.Fill(r, borderColor, rad)
		if r.H >= 5 {
			inner := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: max(0, r.W-2), H: max(0, r.H-2)}
			p.Fill(inner, trackColor, inner.H/2)
		}
		x, w := r.X, r.W*float32(value)
		if value < 0 {
			phase := 0.25
			if !reduced {
				p.RepaintNext()
				phase = float64(p.Now().UnixMilli()%1400) / 1400
			}
			w = r.W * 0.32
			x = r.X + (r.W-w)*float32((1-math.Cos(phase*2*math.Pi))/2)
		} else if value > 0 && value < 1 {
			w = min(r.W, max(r.H, w))
		}
		if w > 0 {
			p.Clip(r, rad, func() {
				fillRect := ui.Rect{X: x, Y: r.Y, W: w, H: r.H}
				p.Fill(fillRect, fillColor, rad)
				if !reduced && value > 0 && value < 1 && w >= 24 {
					p.RepaintNext()
					phase := float32(p.Now().UnixMilli()%1800) / 1800
					bandW := max(18, w*0.35)
					bandX := x - bandW + (w+bandW*2)*phase
					p.Clip(fillRect, rad, func() {
						p.Fill(ui.Rect{X: bandX, Y: r.Y, W: bandW, H: r.H}, sheenColor, rad)
					})
				}
			})
		}
	})
	return e
}

func errorAnnouncement(e *core.ApiError) string { return resolveErrorHeadlineText(e) }

func (s *viewState) submissionFailed(e *core.ApiError) { s.submissionFailedOnPage(s.selected, e) }

func (s *viewState) submissionFailedOnPage(originPage string, e *core.ApiError) {
	s.failure, s.failurePage = e, originPage
	delete(s.announcedErrors, errorAnnouncement(e))
}

func (s *viewState) consumeFeedback() {
	s.flushToasts()
	s.announceChanges()
}

func (s *viewState) announceChanges() {
	c := ui.Current()
	cur := canonicalPageID(s.selected)
	page := pick(cur == "benchmarks" && s.detailID != "", cur+"/"+s.detailID, cur)
	if page != s.announcedPage {
		title := tr("shell.page.run_detail")
		if s.detailID == "" || cur != "benchmarks" {
			switch cur {
			case "settings":
				title = tr("nav.settings")
			case "space":
				title = tr("community.space.title")
			default:
				for _, n := range navigation {
					if n.id == cur {
						title = tr(n.labelKey)
					}
				}
			}
		}
		c.Announce(title)
		s.announcedPage = page
	}
	var errors []string
	add := func(e *core.ApiError) {
		if e != nil {
			errors = append(errors, errorAnnouncement(e))
		}
	}
	if s.showsRefreshFailure() {
		add(s.refreshFailure)
	}
	add(s.failure)
	add(s.envErrorForAnnouncement())
	switch cur {
	case "services":
		add(s.engineState.Error)
	case "overview", "models", "engines":
		if !s.suppressOutdatedCLIError(s.device.LastError) {
			add(s.device.LastError)
		}
		if _, err := parseDeviceSnapshot(s.device.Snapshot); err != nil {
			errors = append(errors, tr("shell.announce.device_snapshot_unreadable"))
		}
		for _, d := range s.downloads {
			add(d.Error)
		}
	case "benchmarks":
		if s.detailID != "" {
			add(s.detailError)
			if s.detail != nil {
				add(s.detail.Task.Error)
			}
		} else {
			add(s.historyError)
			for _, task := range s.tasks {
				add(task.Error)
			}
		}
	case "reports":
		add(s.historyError)
		add(s.reportsError)
	}
	if s.progress != nil && cur == "benchmarks" && s.detailID == "" {
		for _, bundle := range s.progress.Bundles {
			if bundle.BlockedReason != nil && bundle.Phase != "run_incomplete" {
				errors = append(errors, trf("shell.announce.bundle_blocked", "bundle", bundle.Bundle, "reason", human(*bundle.BlockedReason)))
			}
		}
	}
	current := map[string]bool{}
	for _, message := range errors {
		if message == "" || current[message] {
			continue
		}
		current[message] = true
		if !s.announcedErrors[message] {
			c.Announce(message)
		}
	}
	s.announcedErrors = current
}

func progressTotal(total *int64) string {
	if total == nil || *total <= 0 {
		return "—"
	}
	return fmt.Sprint(*total)
}
