package design

import (
	"math"
	"strconv"
	"time"
	"weak"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	LabelOpenDelay    = 500 * time.Millisecond
	LabelWarmWindow   = 400 * time.Millisecond
	CardOpenDelay     = 700 * time.Millisecond
	CardCloseGrace    = 300 * time.Millisecond
	CardEnterDuration = 200 * time.Millisecond
	CardExitDuration  = 120 * time.Millisecond

	PointerVelocityWindow       = 90 * time.Millisecond
	PointerFastThresholdPxPerMs = 0.1
)

type pointerSample struct {
	x, y float32
	at   time.Time
}

type HoverCoordinator struct {
	attached          bool
	attachedRootID    uint64
	samples           [32]pointerSample
	sampleCount       int
	px, py            float32
	inWin, hadPointer bool
	lastPointerMoveAt time.Time
	slowSince         time.Time
	slowCheckAt       time.Time

	groupStack [8]uint64
	groupDepth int

	suppressed     map[uint64]ui.Rect
	activeKey      *ui.Signal[string]
	dismissedKey   *ui.Signal[string]
	touchID        uint64
	inputListeners []func(ui.InputEvent)
	leaveListeners []func()
}

func FrameNow() time.Time {
	c := ui.Current()
	if c != nil {
		if now := c.Now(); !now.IsZero() {
			return now
		}
	}
	return time.Now()
}

func PointInRect(x, y float32, r ui.Rect) bool {
	return r.W > 0 && r.H > 0 && x >= r.X && x <= r.X+r.W && y >= r.Y && y <= r.Y+r.H
}

func anchorKey(id uint64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatUint(id, 10)
}

func (h *HoverCoordinator) ensureState() {
	if h.activeKey == nil {
		h.activeKey = ui.NewSignal("")
	}
	if h.dismissedKey == nil {
		h.dismissedKey = ui.NewSignal("")
	}
	if h.suppressed == nil {
		h.suppressed = map[uint64]ui.Rect{}
	}
}

func SyncHoverCoordinator() *HoverCoordinator {
	coord := windowState("studio-hover-coord", func() HoverCoordinator {
		return HoverCoordinator{}
	})
	if coord == nil {
		fallback := &HoverCoordinator{}
		fallback.ensureState()
		return fallback
	}
	coord.ensureState()
	c := ui.Current()
	if c == nil {
		return coord
	}
	root := c.Root()
	if !root.Valid() {
		return coord
	}
	rootID := root.ID()
	if coord.attached && coord.attachedRootID == rootID {
		return coord
	}
	coord.attached = true
	coord.attachedRootID = rootID
	root.OnHover(func(in bool) {
		if !in {
			coord.recordPointer(0, 0, false, FrameNow())
			for _, fn := range coord.leaveListeners {
				if fn != nil {
					fn()
				}
			}
		}
	})
	root.OnPointerMove(func(x, y float32) {
		coord.recordPointer(x, y, true, FrameNow())
	})
	observeFn := func(ev ui.InputEvent) {
		switch ev.Kind {
		case ui.InputPointerDown:
			coord.recordPointer(ev.X, ev.Y, true, FrameNow())
			coord.clearTouch()
		case ui.InputPointerUp:
			coord.recordPointer(ev.X, ev.Y, true, FrameNow())
		case ui.InputKeyDown:
			if ev.Key == ui.KeyEscape {
				coord.clearTouch()
			}
		}
		for _, fn := range coord.inputListeners {
			if fn != nil {
				fn(ev)
			}
		}
	}
	root.ObserveInput(observeFn)
	// Element.ObserveInput attaches an observing-- cleanup to the current reactive owner.
	// Re-attaching once via c.Post runs outside any transient owner (e.g. ui.Show / DynamicOn)
	// so root observation persists after the first caller unmounts.
	wp := weak.Make(c)
	c.Post(func() {
		ctx := wp.Value()
		if ctx == nil {
			return
		}
		if r := ctx.Root(); r.Valid() && r.ID() == rootID {
			r.ObserveInput(observeFn)
		}
	})
	return coord
}

// AddWindowInputObserver registers a root-level input listener shared on
// HoverCoordinator's single ObserveInput slot for the active window.
func AddWindowInputObserver(fn func(ui.InputEvent)) {
	if fn == nil {
		return
	}
	coord := SyncHoverCoordinator()
	coord.inputListeners = append(coord.inputListeners, fn)
}

// AddWindowLeaveObserver registers a callback fired when the pointer leaves
// the window root, shared on HoverCoordinator's single OnHover slot.
func AddWindowLeaveObserver(fn func()) {
	if fn == nil {
		return
	}
	coord := SyncHoverCoordinator()
	coord.leaveListeners = append(coord.leaveListeners, fn)
}

func (h *HoverCoordinator) recordPointer(px, py float32, inWin bool, now time.Time) {
	if !inWin {
		h.inWin = false
		h.hadPointer = false
		h.sampleCount = 0
		h.slowSince = time.Time{}
		h.pruneSuppressed(0, 0, false)
		return
	}
	moved := h.hadPointer && (px != h.px || py != h.py)
	h.px, h.py, h.inWin = px, py, true
	h.pruneSuppressed(px, py, true)
	if !h.hadPointer {
		h.hadPointer = true
		h.samples[0] = pointerSample{x: px, y: py, at: now}
		h.sampleCount = 1
		h.slowSince = now
		return
	}
	if moved {
		h.lastPointerMoveAt = now
		if h.sampleCount == len(h.samples) {
			copy(h.samples[:], h.samples[1:])
			h.sampleCount--
		}
		h.samples[h.sampleCount] = pointerSample{x: px, y: py, at: now}
		h.sampleCount++
	}
	cutoff := now.Add(-PointerVelocityWindow)
	keepFrom := 0
	for keepFrom+1 < h.sampleCount && h.samples[keepFrom+1].at.Before(cutoff) {
		keepFrom++
	}
	if keepFrom > 0 {
		copy(h.samples[:], h.samples[keepFrom:h.sampleCount])
		h.sampleCount -= keepFrom
	}
	if h.speedPxPerMs(now) > PointerFastThresholdPxPerMs {
		h.slowSince = time.Time{}
	} else if h.slowSince.IsZero() {
		h.slowSince = now
	}
}

func (h *HoverCoordinator) speedPxPerMs(now time.Time) float64 {
	if !h.inWin || h.sampleCount == 0 {
		return 0
	}
	cutoff := now.Add(-PointerVelocityWindow)
	var dist float64
	prevX, prevY := h.samples[0].x, h.samples[0].y
	prevAt := h.samples[0].at
	for i := 1; i < h.sampleCount; i++ {
		cur := h.samples[i]
		if cur.at.After(cutoff) {
			dx := float64(cur.x - prevX)
			dy := float64(cur.y - prevY)
			seg := math.Hypot(dx, dy)
			if prevAt.Before(cutoff) && cur.at.After(prevAt) {
				frac := float64(cur.at.Sub(cutoff)) / float64(cur.at.Sub(prevAt))
				seg *= math.Max(0, math.Min(1, frac))
			}
			dist += seg
		}
		prevX, prevY, prevAt = cur.x, cur.y, cur.at
	}
	return dist / float64(PointerVelocityWindow.Milliseconds())
}

func (h *HoverCoordinator) Pointer() (x, y float32, inWin bool) {
	return h.px, h.py, h.inWin
}

func (h *HoverCoordinator) PointerInRect(r ui.Rect) bool {
	return h.inWin && PointInRect(h.px, h.py, r)
}

func (h *HoverCoordinator) IsFast(now time.Time) bool {
	if h.speedPxPerMs(now) <= PointerFastThresholdPxPerMs {
		return false
	}
	if c := ui.Current(); c != nil && !h.lastPointerMoveAt.IsZero() {
		wait := 16 * time.Millisecond
		if rem := PointerVelocityWindow - now.Sub(h.lastPointerMoveAt); rem > 0 {
			wait = rem + time.Millisecond
		}
		target := now.Add(wait)
		if target.After(h.slowCheckAt) {
			h.slowCheckAt = target
			c.After(wait, func() {
				if h.slowCheckAt.Equal(target) {
					h.slowCheckAt = time.Time{}
				}
			})
		}
	}
	return true
}

func (h *HoverCoordinator) currentGroup() uint64 {
	if h.groupDepth <= 0 {
		return 0
	}
	return h.groupStack[h.groupDepth-1]
}

func (h *HoverCoordinator) isSuppressed(id uint64) bool {
	if id == 0 || len(h.suppressed) == 0 {
		return false
	}
	_, ok := h.suppressed[id]
	return ok
}

func (h *HoverCoordinator) pruneSuppressed(px, py float32, inWin bool) {
	if len(h.suppressed) == 0 {
		return
	}
	h.ensureState()
	curDismissed := h.dismissedKey.Peek()
	clearDismissed := false
	for id, rect := range h.suppressed {
		if !inWin || !PointInRect(px, py, rect) {
			delete(h.suppressed, id)
			if curDismissed == anchorKey(id) {
				clearDismissed = true
			}
		}
	}
	if clearDismissed {
		h.dismissedKey.Set("")
	}
}

func (h *HoverCoordinator) suppressAnchor(anchor ui.Element) {
	id := anchor.ID()
	if id == 0 {
		return
	}
	h.ensureState()
	h.suppressed[id] = elementRect(anchor)
	key := anchorKey(id)
	if h.touchID == id {
		h.touchID = 0
	}
	apply := func() {
		h.dismissedKey.Set(key)
		if h.activeKey.Peek() == key {
			h.activeKey.Set("")
		}
	}
	if c := ui.Current(); c != nil {
		c.Post(apply)
		return
	}
	apply()
}

func (h *HoverCoordinator) showTouch(id uint64) {
	if id == 0 {
		return
	}
	h.ensureState()
	h.touchID = id
	h.activeKey.Set(anchorKey(id))
}

func (h *HoverCoordinator) clearTouch() {
	h.ensureState()
	h.touchID = 0
	if h.activeKey.Peek() != "" {
		h.activeKey.Set("")
	}
}

func (h *HoverCoordinator) dismiss(id uint64) {
	h.ensureState()
	if h.touchID == id {
		h.touchID = 0
	}
	key := anchorKey(id)
	if h.activeKey.Peek() == key {
		h.activeKey.Set("")
	}
}

func SuppressTooltipFor(anchor ui.Element) {
	if !anchor.Valid() {
		return
	}
	SyncHoverCoordinator().suppressAnchor(anchor)
}

func TooltipGroup(container ui.Element, children func()) ui.Element {
	if !container.Valid() {
		if children != nil {
			children()
		}
		return container
	}
	coord := SyncHoverCoordinator()
	groupID := container.ID()
	pushed := false
	if coord.groupDepth < len(coord.groupStack) {
		coord.groupStack[coord.groupDepth] = groupID
		coord.groupDepth++
		pushed = true
	}
	container.Children(children)
	if pushed {
		coord.groupDepth--
	}
	return container
}

func Tooltip(anchor ui.Element, text string) ui.Element {
	if text == "" || !anchor.Valid() {
		return ui.Element{}
	}
	anchor.Description(text)
	return TooltipVisual(anchor, text)
}

// TooltipDynamic binds a reactive tooltip and accessible Description to anchor
// without rebuilding outer elements when textFn updates.
func TooltipDynamic(anchor ui.Element, textFn func() string) ui.Element {
	if textFn == nil || !anchor.Valid() {
		return ui.Element{}
	}
	return attachStyledTooltip(anchor, textFn, TooltipStyleOptions{}, true)
}

func TooltipVisual(anchor ui.Element, text string) ui.Element {
	return TooltipVisualStyled(anchor, text, TooltipStyleOptions{})
}

func TooltipVisualStyled(anchor ui.Element, text string, opts TooltipStyleOptions) ui.Element {
	if text == "" || !anchor.Valid() {
		return ui.Element{}
	}
	return attachStyledTooltip(anchor, func() string { return text }, opts, true)
}

func WithDisabledTooltip(tip string, render func() ui.Element) ui.Element {
	var ctrl ui.Element
	wrap := ui.Row().Style(s.NoShrink(true), s.MaxWidth(s.Percent(100)), s.MinWidth(0))
	wrap.Children(func() {
		ctrl = render()
	})
	if tip == "" {
		return ctrl
	}
	if ctrl.Valid() {
		Tooltip(ctrl, tip)
		return ctrl
	}
	radius := ui.Untrack(func() float32 { return TokensOf().Radius.Control })
	wrap.Role(ui.RoleGroup).Style(s.Radius(radius)).Label(tip).Focusable()
	Tooltip(wrap, tip)
	return ctrl
}
