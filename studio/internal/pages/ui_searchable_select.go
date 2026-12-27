package pages

import (
	"cmp"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type selectSearchState struct{ query string }
type richSelectOption[T comparable] struct {
	Value             T
	Label, Display    string
	Disabled          bool
	Leading, Trailing func()
}
type studioSelectSpec[T comparable] struct {
	Key, Name    string
	Prefix       string
	Selected     *T
	Options      []richSelectOption[T]
	MinPopupW    float32
	MinTriggerH  float32
	CompactRad   bool
	Rich         bool
	Prominent    bool
}

func styleProminentSelectTrigger(trigger ui.Element, open *ui.Signal[bool], compactRad bool) {
	c := ui.Current()
	trigger.Style(s.Dynamic(func() s.Attr {
		t := design.TokensOf()
		hc, dark, isOpen := c.Preferences().HighContrast, c.Theme().Dark, open != nil && open.Get()
		restBg := pick(dark, t.Color.Elevated, t.Color.Surface)
		bg := pick(isOpen && !hc, t.Color.SurfaceHover.Mix(restBg, .45), restBg)
		bdr := pick(hc, t.Color.FgPrimary, pick(isOpen, t.Color.FgTertiary, t.Color.BorderStrong))
		hovBdr := pick(hc, t.Color.FgPrimary, t.Color.FgTertiary)
		rad := pick(compactRad, t.Radius.SM, t.Radius.Control)
		return s.Of(
			s.Radius(rad),
			s.Background(bg),
			s.BorderWidth(1),
			s.BorderColor(bdr),
			s.Hover(s.Background(t.Color.SurfaceHover), s.BorderColor(hovBdr)),
			s.Pressed(s.Background(t.Color.SurfacePressed), s.BorderColor(t.Color.FgTertiary)),
		)
	}))
}

func renderSelectTriggerPrefix(prefix string) {
	if prefix == "" {
		return
	}
	t := design.TokensOf()
	ui.Row().Style(noShrink, s.Align(s.Center), s.Gap(t.Space.Inset.MicroY+2)).Children(func() {
		ui.Text(prefix).Style(s.FontSize(t.Type.Caption), s.FontWeight(500), s.TextColor(t.Color.FgSecondary), noShrink, s.SingleLine(true))
		ui.Box().Style(noShrink, s.Width(1), s.Height(12), s.Background(t.Color.BorderDefault))
	})
}

func selectQueryMatches(query string, fields ...string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	return q == "" || slices.ContainsFunc(fields, func(f string) bool { return strings.Contains(strings.ToLower(f), q) })
}

func studioSelectItemRowFaded(label string, active, disabled bool) (ui.Element, bool) {
	return renderSelectItemRow(label, active, disabled, nil, nil)
}

func renderSelectItemRow(label string, active, disabled bool, leading, trailing func()) (ui.Element, bool) {
	t, txt, overflowed := design.TokensOf(), ui.Element{}, false
	fillRow(t.Space.Rel.Tight, func() {
		emitIf(leading != nil, leading)
		txt, overflowed = fadedMenuText(label, t.Type.Body, pick(active, 600, 400), pick(disabled, t.Color.FgTertiary, t.Color.FgPrimary))
		emitIf(trailing != nil, trailing)
		centeredSlot(14, 14, func() { emitIf(active, func() { svgGlyph(remixicon.Check, 14, t.Color.Accent) }) })
	})
	return txt, overflowed
}

func selectPopupWidthAttrs(trigger ui.Element, minPopupW, maxCapW float32) s.Attr {
	size := ui.Current().Size()
	var trigSize ui.Reader[ui.Size]
	if trigger.Valid() {
		trigSize = trigger.Size()
	}
	trigW := func() float32 {
		if !trigger.Valid() {
			return 0
		}
		if trigSize != nil {
			if w := trigSize.Get().Width; w > 0 {
				return w
			}
		}
		return pick(trigger.LayoutBounds().W > 0, trigger.LayoutBounds().W, trigger.Bounds().W)
	}
	minW := func() float32 {
		winW := size.Get().Width
		winMax := pick(winW > 0, max(float32(200), winW-32), max(minPopupW, maxCapW))
		return min(winMax, max(minPopupW, trigW()))
	}
	maxW := func() float32 {
		winW := size.Get().Width
		winMax := pick(winW > 0, max(float32(280), winW-32), max(minPopupW, maxCapW))
		tw := trigW()
		if tw >= max(minPopupW, float32(240)) {
			return minW()
		}
		return max(minW(), min(max(tw, maxCapW), winMax))
	}
	return s.Of(s.MinWidth(minW), s.MaxWidth(maxW))
}

func studioSelectNoMatch(query string, total int) {
	t := design.TokensOf()
	msg := pick(total > 0 && strings.TrimSpace(query) != "", trf("common.select.no_match", "query", strings.TrimSpace(query)), tr("common.select.empty"))
	boxOf(func() { prettyText(msg).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary)) }, wFill, s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))
}

func styleSelectTriggerButton(trigger ui.Element, open *ui.Signal[bool], minH float32) {
	c := ui.Current()
	chev := remixicon.ChevronDown()
	chevRot := ui.NewAnimated(pick(open.Peek(), float32(180), float32(0)), ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonColorDuration), Ease: design.MotionEaseOut})
	ui.Watch(open.Get, func(isOpen, _ bool) {
		target := pick(isOpen, float32(180), float32(0))
		if design.MotionAnimated() {
			chevRot.Set(target)
		} else {
			chevRot.Jump(target)
		}
	})
	ui.Effect(func() {
		_ = chevRot.Get()
		trigger.Repaint()
	})
	trigger.Style(s.Dynamic(func() s.Attr {
		t := design.TokensOf()
		hc, isOpen := c.Preferences().HighContrast, open.Get()
		restBdr := pick(isOpen, pick(hc, t.Color.Accent, t.Color.BorderStrong), t.Color.BorderDefault)
		hovBdr := pick(isOpen, restBdr, t.Color.BorderStrong)
		restBg := pick(isOpen && !hc, t.Color.SurfaceHover.Mix(t.Color.Surface, .55), t.Color.Surface)
		sh := s.Shadow(s.BoxShadow{})
		if !hc && t.Elevation.XS.Color.A > 0 {
			sh = s.Shadow(s.BoxShadow{X: t.Elevation.XS.X, Y: t.Elevation.XS.Y, Blur: t.Elevation.XS.Blur, Spread: t.Elevation.XS.Spread, Color: t.Elevation.XS.Color})
		}
		attrs := []s.Attr{
			s.MinHeight(minH),
			s.Padding(t.Space.Inset.ControlY, t.Space.Scale.S7, t.Space.Inset.ControlY, t.Space.Inset.ControlX),
			s.Radius(t.Radius.Control),
			s.Justify(s.Start),
			s.Background(restBg),
			s.TextColor(t.Color.FgPrimary),
			s.BorderWidth(1),
			s.BorderColor(restBdr),
			sh,
			s.Hover(s.Background(t.Color.SurfaceHover), s.BorderColor(hovBdr)),
			s.Pressed(s.Background(t.Color.SurfacePressed), s.BorderColor(t.Color.BorderStrong)),
			s.Disabled(s.Background(t.Color.Surface), s.BorderColor(t.Color.BorderSubtle), s.Opacity(0.45)),
		}
		if !design.MotionInstant() {
			attrs = append(attrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonColorDuration), Ease: design.MotionEaseOut}, Colors: true}))
		}
		return s.Of(attrs...)
	})).DrawOver(func(p *ui.Painter, r ui.Rect) {
		if chev == nil || r.W <= 0 || r.H <= 0 {
			return
		}
		th := p.Theme()
		sz := min(float32(14), max(float32(12), th.Rem(1.1)))
		iconR := ui.Rect{X: r.X + r.W - th.Space(2) - sz, Y: r.Y + (r.H-sz)/2, W: sz, H: sz}
		fg := pick(p.Disabled(), th.Text.Alpha(.38), pick(open.Peek() || p.Hovered() || p.Pressed(), th.Text, th.TextMuted))
		if deg := chevRot.Peek(); deg > 0.5 {
			p.Transform(ui.Rotation(deg).Around(iconR.X+iconR.W/2, iconR.Y+iconR.H/2), func() {
				p.Icon(chev, iconR, fg)
			})
			return
		}
		p.Icon(chev, iconR, fg)
	})
}

func popoverSearchInput(key string, query *ui.Signal[string], placeholder, ariaLabel string, focusDown, focusUp, onEnter, onEscape func()) ui.Element {
	in := design.TextBox(query, design.TextBoxOptions{
		LeadingIcon: remixicon.Search(),
		Placeholder: placeholder,
	})
	emitIf(key != "", func() { in.Key(key) })
	emitIf(ariaLabel != "", func() { in.Label(ariaLabel) })
	in.Style(s.Dynamic(func() s.Attr {
		t := design.TokensOf()
		itemRad := design.ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
		return s.Of(
			wFill,
			s.MinHeight(t.Control.SM),
			s.Background(t.Color.Sunken),
			s.BorderWidth(1),
			s.BorderColor(t.Color.BorderSubtle),
			s.Focused(s.BorderColor(t.Color.Accent)),
			s.Radius(itemRad),
			s.Margin(0, 0, t.Space.Rel.Atomic, 0),
		)
	})).AutoFocus().OnKey(func(k ui.KeyEvent) bool {
		if k.Mods != 0 {
			return false
		}
		switch k.Key {
		case ui.KeyDown:
			emitIf(focusDown != nil, focusDown)
			return true
		case ui.KeyUp:
			emitIf(focusUp != nil, focusUp)
			return true
		case ui.KeyEnter:
			if onEnter != nil {
				onEnter()
				return true
			}
		case ui.KeyEscape:
			if onEscape != nil {
				onEscape()
				return true
			}
		}
		return false
	})
	return in
}

func renderSearchableStudioSelect[T comparable](spec studioSelectSpec[T]) {
	t := design.TokensOf()
	selSig := bindSignal(spec.Selected, true)
	open, query, reopen := activeWindowHub().bindSelectState(safeCurrentContext(), spec.Selected)
	resolveCur := func(v T) (*richSelectOption[T], string, string) {
		for i := range spec.Options {
			if spec.Options[i].Value == v {
				opt := &spec.Options[i]
				return opt, opt.Label, cmp.Or(opt.Display, opt.Label)
			}
		}
		return nil, "", ""
	}
	_, curVal, curDisp := resolveCur(selSig.Peek())
	minH := max(t.Control.MD, singleLineTextHeight(t.Type.Body)+t.Space.Inset.ControlY*2+4)
	if spec.MinTriggerH > 0 {
		minH = spec.MinTriggerH
	}
	trigger := ui.ButtonBase().Role(ui.RolePopUpButton).Style(fillMin0, s.Align(s.Center)).
		Disabled(len(spec.Options) == 0).Label(spec.Name).
		Value(func() string { _, v, _ := resolveCur(selSig.Get()); return v }).
		Expanded(open.Get)
	emitIf(spec.Key != "", func() { trigger.Key(spec.Key) })
	guardElementPress(trigger)
	styleSelectTriggerButton(trigger, open, minH)
	emitIf(spec.Prominent, func() { styleProminentSelectTrigger(trigger, open, spec.CompactRad) })
	trigger.OnClick(func() { open.Set(!open.Peek()) }).OnKey(func(k ui.KeyEvent) bool {
		if k.Mods == 0 && (k.Key == ui.KeyDown || k.Key == ui.KeyUp) && !open.Peek() {
			open.Set(true)
			return true
		}
		return false
	})
	var triggerTxt ui.Element
	trigger.Children(func() {
		if !spec.Rich {
			triggerTxt = ui.Text(func() string { _, _, d := resolveCur(selSig.Get()); return d }).Style(growMin0, s.SingleLine(true)).TruncateMiddle()
			return
		}
		ui.Dynamic(func() {
			curOpt, lv, ld := resolveCur(selSig.Get())
			var el ui.Element
			fillRow(t.Space.Rel.Tight, func() {
				renderSelectTriggerPrefix(spec.Prefix)
				emitIf(curOpt != nil && curOpt.Leading != nil, func() { curOpt.Leading() })
				fg := t.Color.FgPrimary
				if curOpt != nil && curOpt.Leading == nil && curOpt.Trailing == nil {
					if zero, ok := any(selSig.Peek()).(string); ok && zero == "" {
						fg = t.Color.FgSecondary
					}
				}
				el = ui.Text(ld).Style(s.TextColor(fg), styleIf(spec.Prominent, s.FontWeight(600)), growMin0, s.SingleLine(true)).TruncateMiddle()
				emitIf(curOpt != nil && curOpt.Trailing != nil, func() { curOpt.Trailing() })
			})
			tooltipOnParentIfCut(trigger, el, ld, lv, t.Type.Body)
		})
	})
	emitIf(!spec.Rich, func() { tooltipOnParentIfCut(trigger, triggerTxt, curDisp, curVal, t.Type.Body) })

	listKey := "sel-" + spec.Key + "-" + spec.Name
	dismissGetterOnParentScroll(open.Get, func() { open.Set(false) })
	ui.Watch(open.Get, func(isOpen, _ bool) {
		resetMenuVerticalFadeScroll(listKey)
		if !isOpen {
			reopen = false
			emitIf(query.Peek() != "", func() { query.Set("") })
		}
	})
	ui.Watch(query.Get, func(_, _ string) { resetMenuVerticalFadeScroll(listKey) })

	var activePanel ui.Element
	ui.PopoverBase(trigger, open, func(panel ui.Element) {
		dark, hc := ui.Current().Theme().Dark, currentPreferences().HighContrast
		panel.Lang(uiLang()).Role(ui.RoleListBox).Label(spec.Name).Style(
			s.Direction(s.Vertical),
			s.Padding(t.Space.Inset.ControlY),
			s.Background(t.Color.Elevated),
			s.Radius(t.Radius.Surface),
			border1(pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)),
			design.FloatingMenuShadow(dark, hc),
			s.TextColor(t.Color.FgPrimary),
			selectPopupWidthAttrs(trigger, spec.MinPopupW, 420),
		)
		bindPopupPanelLifecycle(panel, &activePanel, reopen, 220, func() {
			var visEls []ui.Element
			var visVals []T
			var searchIn ui.Element
			closeToTrigger := func() { open.Set(false); trigger.Focus() }
			selectVal := func(v T) {
				selSig.Set(v)
				closeToTrigger()
			}
			focusAt := func(idx int) {
				if idx >= 0 && idx < len(visEls) && visEls[idx].Valid() {
					visEls[idx].Focus()
				}
			}
			ph := tr("common.select.search_placeholder")
			searchIn = popoverSearchInput(
				"sel-search-"+cmp.Or(spec.Key, spec.Name),
				query,
				ph,
				spec.Name+" · "+ph,
				func() { focusAt(0) },
				func() { focusAt(len(visEls) - 1) },
				func() { emitIf(len(visVals) > 0, func() { selectVal(visVals[0]) }) },
				closeToTrigger,
			)
			boxOf(func() { cardDivider() }, wFill, s.Padding(0, 0, t.Space.Inset.ControlY, 0))
			emitIf(reopen, func() { searchIn.Focus() })
			itemRad := design.ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
			menuVerticalFadeScroll(listKey, 280, spec.Name, func() {
				ui.Dynamic(func() {
					q, curSel, matched := query.Get(), selSig.Get(), 0
					visEls, visVals = visEls[:0], visVals[:0]
					for _, opt := range spec.Options {
						disp := cmp.Or(opt.Display, opt.Label)
						if !selectQueryMatches(q, opt.Label, disp) {
							continue
						}
						matched++
						o := opt
						active, overflowed := o.Value == curSel, false
						optIdx := len(visEls)
						itemAttrs := []s.Attr{
							fillMin0,
							s.MinHeight(t.Control.MD),
							s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
							s.Radius(itemRad),
							s.Align(s.Center),
							s.Justify(s.Start),
							s.Background(pick(active, t.Color.AccentSelection, s.Transparent)),
							s.TextColor(t.Color.FgPrimary),
							s.Hover(s.Background(pick(active, t.Color.AccentSelection, t.Color.SurfaceHover))),
							s.Focused(s.Background(pick(active, t.Color.AccentSelection, t.Color.SurfaceHover))),
							s.Pressed(s.Background(t.Color.SurfacePressed)),
							s.Disabled(s.Background(s.Transparent), s.Opacity(0.45)),
						}
						if !design.MotionInstant() {
							itemAttrs = append(itemAttrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonColorDuration), Ease: design.MotionEaseOut}, Colors: true}))
						}
						item := ui.ButtonBase().Role(ui.RoleOption).Label(o.Label).Disabled(o.Disabled).Checked(active).Style(itemAttrs...)
						guardElementPress(item)
						if !o.Disabled {
							item.OnClick(func() { selectVal(o.Value) }).OnKey(func(k ui.KeyEvent) bool {
								if k.Mods != 0 {
									return false
								}
								switch k.Key {
								case ui.KeyDown:
									focusAt(min(len(visEls)-1, optIdx+1))
									return true
								case ui.KeyUp:
									if optIdx == 0 && searchIn.Valid() {
										searchIn.Focus()
									} else {
										focusAt(optIdx - 1)
									}
									return true
								case ui.KeyEscape:
									closeToTrigger()
									return true
								case ui.KeyTab:
									open.Set(false)
									return false
								}
								return false
							})
							visEls = append(visEls, item)
							visVals = append(visVals, o.Value)
						}
						item.Children(func() {
							_, overflowed = renderSelectItemRow(disp, active, o.Disabled, pick(spec.Rich, o.Leading, nil), pick(spec.Rich, o.Trailing, nil))
						})
						emitIf(overflowed, func() { design.Tooltip(item, o.Label) })
					}
					emitIf(matched == 0, func() { studioSelectNoMatch(q, len(spec.Options)) })
				})
			})
		})
	}, ui.Placement{Offset: t.Space.Rel.Atomic, EdgeMargin: t.Space.Rel.Group, SwallowOutside: true})
	ui.OnCleanup(func() {
		emitIf(open.Peek() && activePanel.Valid(), func() { activePanel.Style(ui.Animate(nil)) })
	})
}
