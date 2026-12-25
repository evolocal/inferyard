package design

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"weak"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	LabelOpenDelay       = 500 * time.Millisecond
	LabelWarmWindow      = 400 * time.Millisecond
	CardOpenDelay        = 700 * time.Millisecond
	CardCloseGrace       = 300 * time.Millisecond
	CardEnterDuration    = 200 * time.Millisecond
	CardExitDuration     = 120 * time.Millisecond
	LoadingDelay         = 300 * time.Millisecond
	LoadingMinShow       = 500 * time.Millisecond
	LoadingSlowThreshold = 10 * time.Second
)

type (
	HoverCoordinator struct {
		attached, inWin       bool
		attachedRootID        uint64
		px, py                float32
		lastMoveAt, fastUntil time.Time
		suppressed            map[uint64]ui.Rect
		dismissedKey          *ui.Signal[string]
		inputListeners        []func(ui.InputEvent)
		leaveListeners        []func()
	}
	TooltipStyleOptions struct {
		FontSize   float32
		FontWeight int
		Monospace  bool
		AlignStart bool
		ShowArrow  bool
	}
	CollapseSpacing     struct{ Gap, Top, Bottom float32 }
	delayedLoadingKey   struct{ key string }
	delayedTickKey      struct{}
	delayedLoadingState struct {
		startedAt, shownAt time.Time
		showing            bool
		tick               *ui.Signal[uint64]
		cancel             func()
	}
	contentWidthHintState struct {
		shellWidth float32
		stack      []float32
	}
)

func FrameNow() time.Time {
	if c := safeCurrentContext(); c != nil && !c.Now().IsZero() {
		return c.Now()
	}
	return time.Now()
}

func PointInRect(x, y float32, r ui.Rect) bool {
	return r.W > 0 && r.H > 0 && x >= r.X && x <= r.X+r.W && y >= r.Y && y <= r.Y+r.H
}

func (h *HoverCoordinator) ensureState() {
	if h.dismissedKey == nil {
		h.dismissedKey, h.suppressed = ui.NewSignal(""), map[uint64]ui.Rect{}
	}
}

func SyncHoverCoordinator() *HoverCoordinator {
	coord := windowState("studio-hover-coord", func() HoverCoordinator { return HoverCoordinator{} })
	if coord == nil {
		coord = &HoverCoordinator{}
	}
	coord.ensureState()
	c := safeCurrentContext()
	if c == nil || !c.Root().Valid() {
		return coord
	}
	root := c.Root()
	rootID := root.ID()
	if coord.attached && coord.attachedRootID == rootID {
		return coord
	}
	coord.attached, coord.attachedRootID = true, rootID
	root.OnHover(func(in bool) {
		if !in {
			coord.recordPointer(0, 0, false, FrameNow())
			for _, fn := range coord.leaveListeners {
				if fn != nil {
					fn()
				}
			}
		}
	}).OnPointerMove(func(x, y float32) { coord.recordPointer(x, y, true, FrameNow()) })
	obs := func(ev ui.InputEvent) {
		if ev.Kind == ui.InputPointerDown || ev.Kind == ui.InputPointerUp {
			coord.recordPointer(ev.X, ev.Y, true, FrameNow())
		}
		for _, fn := range coord.inputListeners {
			if fn != nil {
				fn(ev)
			}
		}
	}
	root.ObserveInput(obs)
	wp := weak.Make(c)
	c.Post(func() {
		if ctx := wp.Value(); ctx != nil {
			if r := ctx.Root(); r.Valid() && r.ID() == rootID {
				r.ObserveInput(obs)
			}
		}
	})
	return coord
}

func AddWindowInputObserver(fn func(ui.InputEvent)) {
	if fn != nil {
		SyncHoverCoordinator().inputListeners = append(SyncHoverCoordinator().inputListeners, fn)
	}
}
func AddWindowLeaveObserver(fn func()) {
	if fn != nil {
		SyncHoverCoordinator().leaveListeners = append(SyncHoverCoordinator().leaveListeners, fn)
	}
}

func (h *HoverCoordinator) recordPointer(px, py float32, inWin bool, now time.Time) {
	if !inWin {
		h.inWin, h.fastUntil = false, time.Time{}
	} else {
		if h.inWin && !h.lastMoveAt.IsZero() {
			if dt := float64(now.Sub(h.lastMoveAt).Milliseconds()); dt > 0 && math.Hypot(float64(px-h.px), float64(py-h.py))/dt > 0.1 {
				h.fastUntil = now.Add(90 * time.Millisecond)
			}
		}
		h.px, h.py, h.inWin, h.lastMoveAt = px, py, true, now
	}
	if len(h.suppressed) == 0 {
		return
	}
	h.ensureState()
	cur, clearKey := h.dismissedKey.Peek(), false
	for id, rect := range h.suppressed {
		if !inWin || !PointInRect(px, py, rect) {
			delete(h.suppressed, id)
			clearKey = clearKey || cur == strconv.FormatUint(id, 10)
		}
	}
	if clearKey {
		h.dismissedKey.Set("")
	}
}

func (h *HoverCoordinator) Pointer() (float32, float32, bool) { return h.px, h.py, h.inWin }
func (h *HoverCoordinator) IsFast(now time.Time) bool         { return h != nil && now.Before(h.fastUntil) }

func SuppressTooltipFor(anchor ui.Element) {
	if !anchor.Valid() || anchor.ID() == 0 {
		return
	}
	h, id := SyncHoverCoordinator(), anchor.ID()
	h.suppressed[id] = elementRect(anchor)
	key := strconv.FormatUint(id, 10)
	if c := safeCurrentContext(); c != nil {
		c.Post(func() { h.dismissedKey.Set(key) })
	} else {
		h.dismissedKey.Set(key)
	}
}

func TooltipGroup(container ui.Element, children func()) ui.Element {
	if container.Valid() {
		container.Children(children)
	} else if children != nil {
		children()
	}
	return container
}

func Tooltip(anchor ui.Element, text string) ui.Element {
	if text == "" || !anchor.Valid() {
		return ui.Element{}
	}
	anchor.Description(text)
	return TooltipVisualStyled(anchor, text, TooltipStyleOptions{})
}
func TooltipDynamic(anchor ui.Element, textFn func() string) ui.Element {
	return attachStyledTooltip(anchor, textFn, TooltipStyleOptions{})
}
func TooltipVisual(anchor ui.Element, text string) ui.Element {
	return TooltipVisualStyled(anchor, text, TooltipStyleOptions{})
}
func TooltipVisualStyled(anchor ui.Element, text string, opts TooltipStyleOptions) ui.Element {
	if text == "" {
		return ui.Element{}
	}
	return attachStyledTooltip(anchor, func() string { return text }, opts)
}

func WithDisabledTooltip(tip string, render func() ui.Element) ui.Element {
	var ctrl ui.Element
	wrap := ui.Row().Style(s.NoShrink(true), s.MaxWidth(s.Percent(100)), s.MinWidth(0))
	wrap.Children(func() { ctrl = render() })
	if tip == "" {
		return ctrl
	}
	if ctrl.Valid() {
		Tooltip(ctrl, tip)
		return ctrl
	}
	wrap.Role(ui.RoleGroup).Style(s.Radius(ui.Untrack(func() float32 { return TokensOf().Radius.Control }))).Label(tip).Focusable()
	Tooltip(wrap, tip)
	return ctrl
}

func attachStyledTooltip(anchor ui.Element, textFn func() string, opts TooltipStyleOptions) ui.Element {
	if !anchor.Valid() || textFn == nil {
		return ui.Element{}
	}
	coord, id := SyncHoverCoordinator(), anchor.ID()
	key, off := strconv.FormatUint(id, 10), ui.Untrack(func() float32 { return TokensOf().Space.Rel.Tight })
	anchor.TooltipPlacement(ui.Placement{Side: ui.SideTop, Align: pick(opts.AlignStart, s.Start, s.Center), Offset: off, EdgeMargin: off})
	resolved := func() string {
		dismissed, txt := coord.dismissedKey.Get(), textFn()
		if _, sup := coord.suppressed[id]; txt == "" || dismissed == key || sup {
			return ""
		}
		return txt
	}
	ui.TooltipBase(anchor, resolved, func(tip ui.Element) {
		c, t := ui.Current(), ui.Untrack(TokensOf)
		th, reduced := ui.Untrack(c.Theme), ui.Untrack(func() bool { return c.Preferences().ReduceMotion })
		tip.Key("studio-label-tip").Lang(ContextLocale()).Style(
			s.MaxWidth(th.Space(88)), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), s.Radius(t.Radius.Control),
			s.Background(t.Color.FgPrimary), s.TextColor(t.Color.Surface),
			s.Shadow(s.BoxShadow{Y: 2, Blur: 8, Color: s.RGBA(0, 0, 0, .18)}), TooltipTransition(reduced),
		).PassThrough(true).Role(ui.RoleTooltip).Hidden(func() bool { return resolved() == "" })
		if opts.ShowArrow {
			bg := t.Color.FgPrimary
			tip.DrawOver(func(p *ui.Painter, r ui.Rect) {
				if r.W < 16 || r.H <= 0 {
					return
				}
				tr := anchor.Bounds()
				ax := pick(opts.AlignStart, r.X+min(float32(14), r.W/2), r.X+r.W/2)
				if tr.W > 0 {
					ax = max(r.X+8, min(r.X+r.W-8, pick(opts.AlignStart, tr.X+min(float32(14), tr.W/2), tr.X+tr.W/2)))
				}
				var tri ui.Path
				y, dir := pick(tr.H > 0 && r.Y >= tr.Y+tr.H-2, r.Y, r.Y+r.H), pick(tr.H > 0 && r.Y >= tr.Y+tr.H-2, float32(-4), float32(4))
				tri.MoveTo(ax-4, y).LineTo(ax, y+dir).LineTo(ax+4, y).Close()
				p.FillPath(&tri, bg)
			})
		}
		tip.Children(func() {
			attrs := []s.Attr{s.FontSize(pick(opts.FontSize > 0, opts.FontSize, t.Type.Caption)), s.TextColor(t.Color.Surface)}
			if opts.FontWeight > 0 && opts.FontWeight != 400 {
				attrs = append(attrs, s.FontWeight(pick(opts.FontWeight >= 700, s.Bold, s.Weight(opts.FontWeight))))
			}
			if opts.Monospace {
				attrs = append(attrs, s.Font("monospace"))
			}
			ui.Text(resolved).Style(attrs...)
		})
		TooltipEntrance(tip)
	})
	return ui.Element{}
}

func isShortened(displayed, full string) bool {
	return displayed != full && !strings.Contains(displayed, full)
}
func truncatedTipFn(el ui.Element, full string, fs float32) func() string {
	cut := el.Truncated()
	return func() string {
		if cut.Get() || (el.LayoutBounds().H > 0 && el.LayoutBounds().W <= 1 && fs > 0) {
			return full
		}
		return ""
	}
}

func ElementTextTruncated(el ui.Element, displayed, full string, fs float32, _ int) bool {
	return full != "" && el.Valid() && (isShortened(displayed, full) || truncatedTipFn(el, full, fs)() != "")
}

func TooltipIfTruncated(el ui.Element, displayed, full string, fs float32, bold bool) {
	TooltipIfTruncatedStyled(el, displayed, full, TooltipStyleOptions{FontSize: fs, FontWeight: pick(bold, 600, 400), AlignStart: true, ShowArrow: true})
}

func TooltipIfTruncatedStyled(el ui.Element, displayed, full string, opts TooltipStyleOptions) {
	if full == "" || !el.Valid() {
		return
	}
	if isShortened(displayed, full) {
		el.Focusable().Label(full).Description(full)
		TooltipVisualStyled(el, full, opts)
		return
	}
	tipText, made := truncatedTipFn(el, full, opts.FontSize), false
	ui.Effect(func() {
		if tipText() != "" {
			made = true
			el.TabStop(true)
		} else if made {
			el.TabStop(false)
		}
	})
	el.Label(func() string { return pick(tipText() != "", full, "") })
	attachStyledTooltip(el, tipText, opts)
}

func TooltipOnParentIfTruncated(parent, textEl ui.Element, displayed, full string, opts TooltipStyleOptions) {
	if full == "" || !parent.Valid() || !textEl.Valid() {
		return
	}
	opts.AlignStart, opts.ShowArrow = true, true
	if isShortened(displayed, full) {
		parent.Description(full)
		TooltipVisualStyled(parent, full, opts)
		return
	}
	attachStyledTooltip(parent, truncatedTipFn(textEl, full, opts.FontSize), opts)
}

func TooltipOnParentIfTruncatedDynamic(parent, textEl ui.Element, fullFn func() string, opts TooltipStyleOptions) {
	if fullFn == nil || !parent.Valid() || !textEl.Valid() {
		return
	}
	opts.AlignStart, opts.ShowArrow = true, true
	cut := textEl.Truncated()
	attachStyledTooltip(parent, func() string {
		full := fullFn()
		if full != "" && (cut.Get() || (textEl.LayoutBounds().H > 0 && textEl.LayoutBounds().W <= 1 && opts.FontSize > 0)) {
			return full
		}
		return ""
	}, opts)
}

func CollapseTransition() s.Attr {
	if !MotionAnimated() {
		return s.Attr{}
	}
	tk, col := MotionAccordion.Tokens(), s.Of(s.Collapse(true), s.Opacity(0))
	return s.Of(ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: tk.Duration, Ease: MotionEaseOut}, ExitDuration: tk.Exit, ExitEase: MotionEaseOut, Position: true, Height: true, Opacity: true, Colors: true, Pose: true}), s.Enter(col), s.Exit(col))
}
func SizeHeightTransition() s.Attr {
	if !MotionAnimated() {
		return s.Attr{}
	}
	return ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: MotionAccordion.Tokens().Duration, Ease: MotionEaseOut}, Height: true})
}
func SiblingPositionTransition() s.Attr {
	if !MotionAnimated() {
		return s.Attr{}
	}
	tk := MotionAccordion.Tokens()
	return ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: tk.Duration, Ease: MotionEaseOut}, ExitDuration: tk.Exit, ExitEase: MotionEaseIn, Position: true, Colors: true})
}

func CollapseReveal(key string, visible bool, gap float32, fn func()) {
	CollapseRevealPadded(key, visible, CollapseSpacing{Gap: gap}, fn)
}
func CollapseRevealPadded(key string, visible bool, sp CollapseSpacing, fn func()) {
	if !visible {
		return
	}
	attrs := []s.Attr{s.Width(s.Fill), s.MinWidth(0), s.Gap(sp.Gap), CollapseTransition()}
	if sp.Top > 0 || sp.Bottom > 0 {
		attrs = append(attrs, s.Padding(sp.Top, 0, sp.Bottom, 0))
	}
	ui.Column().Key(key).Style(attrs...).Children(fn)
}

func measureTextWidth(text string, size float32, weight int, tnum bool) float32 {
	st := s.Of(s.FontSize(size), s.FontWeight(s.Weight(weight)))
	if tnum {
		st = s.Of(st, s.FontFeatures("tnum"))
	}
	return float32(math.Ceil(float64(ui.Current().ShapeText(text, st, 0).Width))) + 2
}

func KVLabelWidth() float32 { return KVLabelWidthFor(EstimatedContentWidth()) }
func KVLabelWidthFor(w float32) float32 {
	base := max(float32(124), float32(math.Ceil(float64(ui.Current().Theme().Rem(11)))))
	return pick(w > 0, max(float32(88), min(base, pick(w < 440, min(w*0.34, 128), w*0.34))), min(base, 188))
}

func DelayedTick() *ui.Signal[uint64] {
	if slot := windowState(delayedTickKey{}, func() *ui.Signal[uint64] { return ui.NewSignal(uint64(0)).OwnedWrite() }); slot != nil {
		return *slot
	}
	return nil
}

func DelayedElapsed(_ ui.Element, key string, active bool) (bool, time.Duration) {
	c := safeCurrentContext()
	if c == nil {
		return active, 0
	}
	st := windowState(delayedLoadingKey{key}, func() delayedLoadingState { return delayedLoadingState{tick: ui.NewSignal(uint64(0)).OwnedWrite()} })
	if st == nil {
		return active, 0
	}
	_ = st.tick.Get()
	schedule := func(d time.Duration) {
		if st.cancel != nil {
			st.cancel()
			st.cancel = nil
		}
		if d > 0 {
			tick, wt := st.tick, DelayedTick()
			st.cancel = c.After(d, func() {
				st.cancel = nil
				tick.Set(tick.Peek() + 1)
				if wt != nil {
					wt.Set(wt.Peek() + 1)
				}
			})
		}
	}
	now := c.Now()
	if active {
		if st.startedAt.IsZero() {
			st.startedAt = now
		}
		el := now.Sub(st.startedAt)
		if el < LoadingDelay {
			schedule(LoadingDelay - el)
			return st.showing, el
		}
		if !st.showing {
			st.showing, st.shownAt = true, now
		}
		schedule(pick(el < LoadingSlowThreshold, LoadingSlowThreshold-el, time.Duration(0)))
		return true, el
	}
	st.startedAt = time.Time{}
	if st.showing && now.Sub(st.shownAt) < LoadingMinShow {
		schedule(LoadingMinShow - now.Sub(st.shownAt))
		return true, 0
	}
	st.showing, st.shownAt = false, time.Time{}
	schedule(0)
	return false, 0
}

func DelayedVisible(host ui.Element, key string, active bool) bool {
	v, _ := DelayedElapsed(host, key, active)
	return v
}

func FontScaleFactor() float32 {
	c := safeCurrentContext()
	if c == nil {
		return 1
	}
	return max(float32(1), FontSizeSpecFor(FontSizeFor()).Scale*max(float32(1), c.Preferences().TextScale))
}

func widthHintSlot() *contentWidthHintState {
	return windowState("design.content.width.hint", func() contentWidthHintState { return contentWidthHintState{} })
}
func SetContentWidthHint(w float32) {
	if st := widthHintSlot(); st != nil {
		st.shellWidth = w
	}
}
func WithContainerWidthHint(w float32, fn func()) {
	if fn == nil {
		return
	}
	if st := widthHintSlot(); st != nil && w > 0 {
		st.stack = append(st.stack, w)
		defer func() { st.stack = st.stack[:len(st.stack)-1] }()
	}
	fn()
}
func HasContainerWidthHint() bool {
	st := widthHintSlot()
	return st != nil && ((len(st.stack) > 0 && st.stack[len(st.stack)-1] > 0) || st.shellWidth > 0)
}
func EstimatedContentWidth() float32 {
	c := safeCurrentContext()
	if c == nil {
		return 520
	}
	if st := widthHintSlot(); st != nil {
		if n := len(st.stack); n > 0 && st.stack[n-1] > 0 {
			return st.stack[n-1]
		}
		if st.shellWidth > 0 {
			return st.shellWidth
		}
	}
	if w := c.Size().Get().Width; w > 0 {
		return max(float32(280), w-232-TokensOf().Space.Inset.Page*2)
	}
	return 520
}
func ContainerWidth(el ui.Element, fallback float32) float32 {
	if el.Valid() {
		if w := pick(el.LayoutBounds().W > 0, el.LayoutBounds().W, el.Bounds().W); w > 0 {
			return w
		}
	}
	if fallback > 0 {
		return fallback
	}
	return EstimatedContentWidth()
}
func CompactForWidth(containerW, threshold float32) bool {
	return containerW > 0 && containerW < threshold*FontScaleFactor()
}
func GridColumnsForWidth(containerW, minColW, gap float32, maxCols int) int {
	if maxCols <= 1 || containerW <= 0 || minColW <= 0 {
		return 1
	}
	need := minColW * FontScaleFactor()
	for cols := maxCols; cols >= 1; cols-- {
		if (containerW-gap*float32(cols-1))/float32(cols) >= need {
			return cols
		}
	}
	return 1
}

func CompactNumber(v float64) string {
	switch abs := math.Abs(v); {
	case abs >= 1e9:
		return fmt.Sprintf("%.1fB", v/1e9)
	case abs >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case abs >= 1e4:
		return fmt.Sprintf("%.1fk", v/1e3)
	case abs >= 1e3:
		return fmt.Sprintf("%.2fk", v/1e3)
	}
	return fmt.Sprintf("%.1f", v)
}

func TruncateCodeGroups(str string, keepHead, keepTail int) string {
	t := strings.TrimSpace(str)
	if t == "" || keepHead <= 0 || keepTail <= 0 {
		return t
	}
	for _, sep := range []string{"-", ":", " "} {
		if parts := strings.Split(t, sep); len(parts) > keepHead+keepTail {
			return strings.Join(parts[:keepHead], sep) + "…" + strings.Join(parts[len(parts)-keepTail:], sep)
		}
	}
	if runes := []rune(t); len(runes) > (keepHead+keepTail)*4+2 {
		return string(runes[:keepHead*4]) + "…" + string(runes[len(runes)-keepTail*4:])
	}
	return t
}

func graphemeByteOffsets(str string) []int {
	r2b := make([]int, 0, utf8.RuneCountInString(str)+1)
	for bi := range str {
		r2b = append(r2b, bi)
	}
	r2b = append(r2b, len(str))
	ly := ui.ShapeText(str, s.Attr{}, 0)
	if ly == nil || str == "" {
		return r2b
	}
	offs := []int{0}
	for pos, n := 0, len(r2b)-1; pos < n; {
		next := ly.NextBoundary(pos)
		if next <= pos || next > n {
			break
		}
		if bi := r2b[next]; bi > offs[len(offs)-1] {
			offs = append(offs, bi)
		}
		pos = next
	}
	if offs[len(offs)-1] != len(str) {
		offs = append(offs, len(str))
	}
	return offs
}

func FitCanvasSingleLine(p *ui.Painter, span ui.Span, maxW float32, middle bool) (ui.Span, float32) {
	measure := func(sp ui.Span) float32 {
		if sp.Text == "" {
			return 0
		}
		var ly *ui.TextLayout
		if p != nil {
			ly = p.ShapeText(sp.Text, sp.Style, 0)
		} else {
			ly = ui.ShapeText(sp.Text, sp.Style, 0)
		}
		if ly == nil {
			return 0
		}
		return ly.Width
	}
	if w := measure(span); maxW <= 0 || span.Text == "" || w <= maxW {
		return span, w
	}
	offs := graphemeByteOffsets(span.Text)
	best := span
	best.Text = "…"
	bestW, n := measure(best), len(offs)-1
	if n <= 0 {
		return best, bestW
	}
	if !middle {
		for lo, hi := 0, n; lo < hi; {
			mid, end := (lo+hi+1)/2, (lo+hi+1)/2
			for end > 0 {
				r, _ := utf8.DecodeLastRuneInString(span.Text[:offs[end]])
				switch r {
				case '(', '[', '{', '\uFF08', '\u300C', '\u300E', '\u300A', '\u3010', '\u3008', '\u201C', '\u2018':
					end--
					continue
				}
				if !unicode.IsSpace(r) {
					break
				}
				end--
			}
			cand := span
			cand.Text = span.Text[:offs[end]] + "…"
			if cw := measure(cand); cw <= maxW {
				lo, best, bestW = mid, cand, cw
			} else {
				hi = mid - 1
			}
		}
		return best, bestW
	}
	for lo, hi := 1, n-1; lo <= hi; {
		keep := (lo + hi) / 2
		tail := max(1, (keep*55+50)/100)
		head := max(0, keep-tail)
		cand := span
		cand.Text = strings.TrimRightFunc(span.Text[:offs[head]], unicode.IsSpace) + "…" + strings.TrimLeftFunc(span.Text[offs[n-tail]:], unicode.IsSpace)
		if cw := measure(cand); head+tail < n && cw <= maxW {
			lo, best, bestW = keep+1, cand, cw
		} else {
			hi = keep - 1
		}
	}
	return best, bestW
}
