package pages

import (
	"fmt"
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	"inferyard/studio/internal/icons/kubai"
)

func heading(c *ui.Context, title string, level int) ui.Element {
	scale := tokens(c).Type
	size := pick(level == 1, scale.PageTitle, pick(level == 2, scale.CardTitle, scale.Section))
	return ui.Text(c, title).Bold().FontSize(size).Role(ui.RoleHeading).Level(level).Balance()
}

func section(c *ui.Context, title string, fn func()) {
	ui.Column(c).Gap(tokens(c).Space.Rel.Group).Children(func() { heading(c, title, 3); fn() })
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
		return b.Padding(0, m.PaddingX, 0, m.IconPaddingX)
	case buttonIconTrailing:
		return b.Padding(0, m.IconPaddingX, 0, m.PaddingX)
	default:
		return b.Padding(0, m.PaddingX)
	}
}

func sizedIconLabelButton(c *ui.Context, variant components.ButtonVariant, size controlSize, side buttonIconSide, icon func() *ui.SVG, label string) ui.Element {
	m := tactileButtonMetricsFor(c, size)
	if variant == components.ButtonLink {
		vt := tactileButtonTokensFor(variant, c.Theme().Dark)
		b := styleButtonSize(c, ui.ButtonBase(c).Role(ui.RoleButton).Cursor(ui.CursorPointer), size).
			Padding(0, tokens(c).Space.Rel.Atomic, 0, 0).Label(label)
		labelColor, underlineColor, hovered, pressed := applyTactileButtonMaterial(c, b, vt, m)
		renderTactileTextButtonContent(c, b, m, tactileTextButtonSpec{
			label: label, leadingIcon: pick(side == buttonIconLeading, icon, nil),
			labelColor: labelColor, underlineColor: underlineColor, hovered: hovered, pressed: pressed,
		})
		return b
	}
	b := styleButtonSize(c, components.Button(c, "", variant), size).Label(label)
	fg, _, _, _ := applyTactileButtonMaterial(c, b, tactileButtonTokensFor(variant, c.Theme().Dark), m)
	applyButtonOpticalPaddingWithMetrics(b, m, side)
	iconSlot := func() {
		kubai.Icon(c, icon, m.IconSize, fg, b)
	}
	b.Children(func() {
		hCenter(c, m.IconGap, func() {
			if side == buttonIconLeading {
				iconSlot()
			}
			ui.Text(c, label).FontSize(m.LabelSize).FontWeight(600).SingleLine()
			if side == buttonIconTrailing {
				iconSlot()
			}
		})
	})
	return b
}

func iconLabelButton(c *ui.Context, variant components.ButtonVariant, side buttonIconSide, icon func() *ui.SVG, label string) ui.Element {
	return sizedIconLabelButton(c, variant, sizeMD, side, icon, label)
}
func leadingIconButton(c *ui.Context, variant components.ButtonVariant, icon func() *ui.SVG, label string) ui.Element {
	return iconLabelButton(c, variant, buttonIconLeading, icon, label)
}
func trailingIconButton(c *ui.Context, variant components.ButtonVariant, label string, icon func() *ui.SVG) ui.Element {
	return iconLabelButton(c, variant, buttonIconTrailing, icon, label)
}
func button(c *ui.Context, label string) ui.Element {
	return sizedButton(c, components.ButtonSecondary, sizeMD, label)
}
func primaryButton(c *ui.Context, label string) ui.Element {
	return sizedButton(c, components.ButtonPrimary, sizeMD, label)
}
func dangerButton(c *ui.Context, label string) ui.Element { return dangerButtonSized(c, sizeMD, label) }

func dangerButtonSized(c *ui.Context, size controlSize, label string) ui.Element {
	theme, danger, bp := c.Theme(), tokens(c).State.Danger, paletteFor(c, c.Theme().Dark).Buttons
	b := styleButtonSize(c, components.Button(c, label, components.ButtonOutline), size)
	restBg, hovBg, prsBg := theme.Surface.Mix(danger, .10), theme.Surface.Mix(danger, .18), theme.Surface.Mix(danger, .28)
	bdr, fg := danger.Alpha(.7), danger.Mix(theme.Text, .2)
	if bp.DangerBg.A > 0 && !c.Preferences().HighContrast {
		restBg, hovBg, prsBg, bdr, fg = bp.DangerBg, bp.DangerHover, bp.DangerPressed, bp.DangerBorder, bp.DangerFg
	}
	applyTactileButtonMaterial(c, b, tactileLightTintedTokens(restBg, hovBg, prsBg, bdr, bdr, bdr, fg, theme.Dark), tactileButtonMetricsFor(c, size))
	return b
}

func solidDangerButton(c *ui.Context, label string) ui.Element {
	t, dark := tokens(c), c.Theme().Dark
	bp := paletteFor(c, dark).Buttons
	b := styleButtonSize(c, components.Button(c, label, components.ButtonPrimary), sizeMD)
	bg := firstColor(bp.DangerSolid, t.Color.Danger.Solid)
	applyTactileButtonMaterial(c, b, tactileSolidVariantTokens(bg, firstColor(bp.DangerSolidHover, bg), firstColor(bp.DangerSolidPressed, bg), ui.Hex("#ffffff"), dark), tactileButtonMetricsFor(c, sizeMD))
	return b
}

func quietDangerButtonTokens(c *ui.Context, hovMix, prsMix, hovBdrA, prsBdrA float32) tactileVariantTokens {
	theme, danger := c.Theme(), tokens(c).State.Danger
	bp, baseSec := paletteFor(c, theme.Dark).Buttons, tactileSecondaryTokens(theme.Dark)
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

func quietDangerButton(c *ui.Context, label string) ui.Element {
	b := styleButtonSize(c, components.Button(c, label, components.ButtonOutline), sizeMD)
	applyTactileButtonMaterial(c, b, quietDangerButtonTokens(c, .08, .16, .42, .58), tactileButtonMetricsFor(c, sizeMD))
	return b
}

func firstColor(primary, fallback ui.Color) ui.Color { return pick(primary.A > 0, primary, fallback) }

func activitySpinner(c *ui.Context, label string) ui.Element {
	return dotLoader(c, dots.PatternOrbit, 16, tokens(c).Color.Active.Solid, label)
}

func compactLayout(c *ui.Context) bool { return design.CompactLayout(c) }

func progressValue(done int64, total *int64) float64 {
	if total == nil || *total <= 0 || done < 0 || done > *total {
		return -1
	}
	return float64(done) / float64(*total)
}

func progressBar(c *ui.Context, value float64, label string) ui.Element {
	if math.IsNaN(value) || math.IsInf(value, 0) || value > 1 {
		value = -1
	}
	t, reduced := tokens(c), c.Preferences().ReduceMotion
	borderColor, trackColor := t.Color.BorderSubtle, t.Color.Sunken
	fillColor := pick(value >= 1, t.Color.Success.Solid, t.Color.Active.Solid)
	sheenColor := fillColor.Mix(ui.RGB(255, 255, 255), .24)
	e := ui.Box(c).Height(c.Theme().Space(2)).FillWidth().Role(ui.RoleProgress).Range(0, 1, value).Label(label)
	e.Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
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
				p.AnimationFrame()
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
					p.AnimationFrame()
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

func (s *viewState) consumeFeedback(c *ui.Context) {
	s.flushToasts(c)
	s.announceChanges(c)
}

func (s *viewState) announceChanges(c *ui.Context) {
	cur := canonicalPageID(s.selected)
	page := pick(cur == "benchmarks" && s.detailID != "", cur+"/"+s.detailID, cur)
	if page != s.announcedPage {
		title := tr(c, "shell.page.run_detail")
		if s.detailID == "" || cur != "benchmarks" {
			switch cur {
			case "settings":
				title = tr(c, "nav.settings")
			case "space":
				title = tr(c, "community.space.title")
			default:
				for _, n := range navigation {
					if n.id == cur {
						title = tr(c, n.labelKey)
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
			errors = append(errors, tr(c, "shell.announce.device_snapshot_unreadable"))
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
				errors = append(errors, trf(c, "shell.announce.bundle_blocked", "bundle", bundle.Bundle, "reason", human(*bundle.BlockedReason)))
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
