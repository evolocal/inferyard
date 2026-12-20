package pages

import (
	"weak"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

func (h *windowSignalHub) updatePressHeldLocked() {
	h.pressHeld = h.elPressCount > 0 || h.rootPressHeld
}

func (h *windowSignalHub) installPressGuard(c *ui.Context) {
	if h == nil || c == nil {
		return
	}
	h.mu.Lock()
	if h.pressHooked {
		h.mu.Unlock()
		return
	}
	h.pressHooked = true
	h.mu.Unlock()
	wp := weak.Make(c)
	// Attach root observers from c.Post (no transient reactive owner) so
	// root.ObserveInput's cleanup never binds to a collapsible child branch
	// such as a sidebar ui.Show section.
	c.Post(func() {
		if wp.Value() == nil {
			return
		}
		design.AddWindowInputObserver(func(ev ui.InputEvent) {
			switch ev.Kind {
			case ui.InputPointerDown:
				h.beginRootPressHold()
			case ui.InputPointerUp:
				h.scheduleEndRootPressHold(wp.Value())
			}
		})
		design.AddWindowLeaveObserver(func() {
			h.scheduleEndRootPressHold(wp.Value())
		})
	})
}

func (h *windowSignalHub) beginRootPressHold() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.rootPressGen++
	h.rootPressHeld = true
	h.updatePressHeldLocked()
	h.mu.Unlock()
}

func (h *windowSignalHub) beginElementPress() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.elPressCount++
	h.updatePressHeldLocked()
	h.mu.Unlock()
}

func (h *windowSignalHub) clearPressHold() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.rootPressGen++
	h.rootPressHeld = false
	h.elPressCount = 0
	h.pressHeld = false
	h.pendingAsync = false
	h.pendingFlushPending = false
	h.mu.Unlock()
}

func (h *windowSignalHub) flushPendingAfterRelease() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.pressHeld || !h.pendingAsync {
		h.mu.Unlock()
		return
	}
	h.pendingAsync = false
	if safeCurrentContext() == nil {
		h.mu.Unlock()
		h.bump()
		return
	}
	h.pendingFlushPending = true
	if h.pendingFlushScheduled {
		h.mu.Unlock()
		return
	}
	h.pendingFlushScheduled = true
	h.mu.Unlock()
	ui.OnFrame(func(ui.Frame) bool {
		h.mu.Lock()
		h.pendingFlushScheduled = false
		if !h.pendingFlushPending {
			h.mu.Unlock()
			return false
		}
		h.pendingFlushPending = false
		if h.pressHeld {
			h.pendingAsync = true
			h.mu.Unlock()
			return false
		}
		h.mu.Unlock()
		h.bump()
		return false
	})
}

func (h *windowSignalHub) endRootPressHoldGen(gen uint64) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.rootPressGen != gen {
		h.mu.Unlock()
		return
	}
	h.rootPressHeld = false
	h.updatePressHeldLocked()
	h.mu.Unlock()
	h.flushPendingAfterRelease()
}

func (h *windowSignalHub) endElementPress() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.elPressCount > 0 {
		h.elPressCount--
	}
	h.updatePressHeldLocked()
	h.mu.Unlock()
	h.flushPendingAfterRelease()
}

func (h *windowSignalHub) scheduleEndRootPressHold(c *ui.Context) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if !h.rootPressHeld {
		h.mu.Unlock()
		return
	}
	gen := h.rootPressGen
	h.mu.Unlock()
	if c == nil {
		h.endRootPressHoldGen(gen)
		return
	}
	c.Post(func() {
		h.endRootPressHoldGen(gen)
	})
}

func (h *windowSignalHub) scheduleEndElementPress(c *ui.Context) {
	if h == nil {
		return
	}
	h.mu.Lock()
	held := h.elPressCount > 0
	h.mu.Unlock()
	if !held {
		return
	}
	if c == nil {
		h.endElementPress()
		return
	}
	c.Post(func() {
		h.endElementPress()
	})
}

// guardElementPress pairs an interactive element's OnPress(true/false) with the
// window press hold so presses inside overlay layers (such as Select popups) or
// dragged outside window bounds never lose clicks or leave pressHeld stuck.
func guardElementPress(el ui.Element) {
	if !el.Valid() {
		return
	}
	hub := activeWindowHub()
	c := safeCurrentContext()
	if hub == nil || c == nil {
		return
	}
	wp := weak.Make(c)
	pressed := false
	el.OnPress(func(down bool) {
		if down == pressed {
			return
		}
		pressed = down
		if down {
			hub.beginElementPress()
			return
		}
		hub.scheduleEndElementPress(wp.Value())
	})
	ui.OnCleanup(func() {
		if pressed {
			pressed = false
			hub.scheduleEndElementPress(wp.Value())
		}
	})
}

func (h *windowSignalHub) bindSelectState(c *ui.Context, ptr any) (open *ui.Signal[bool], query *ui.Signal[string], reopen bool) {
	if h == nil || ptr == nil {
		return ui.NewSignal(false), ui.NewSignal(""), false
	}
	if h.selects == nil {
		h.selects = map[any]*persistedSelectState{}
	}
	st, ok := h.selects[ptr]
	if !ok {
		st = &persistedSelectState{
			open:  ui.NewSignal(false),
			query: ui.NewSignal(""),
		}
		h.selects[ptr] = st
	}
	st.refs++
	reopen = st.open.Peek()
	var wp weak.Pointer[ui.Context]
	if c != nil {
		wp = weak.Make(c)
	}
	ui.OnCleanup(func() {
		st.refs--
		if st.refs > 0 {
			return
		}
		cleanup := func() {
			if cur, exists := h.selects[ptr]; exists && cur == st && st.refs <= 0 {
				st.open.Set(false)
				st.query.Set("")
				delete(h.selects, ptr)
			}
		}
		if ctx := wp.Value(); ctx != nil {
			ctx.Post(cleanup)
		} else {
			cleanup()
		}
	})
	return st.open, st.query, reopen
}
