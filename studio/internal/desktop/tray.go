package desktop

import (
	"errors"
	"sync"

	"inferyard/studio/internal/l10n"
)

type trayHooks struct {
	win            TrayWindow
	createTray     func(onShow, onQuit func()) (TrayIcon, error)
	refreshMenu    func(icon TrayIcon, status TrayEngineStatus, onShow, onQuit func())
	runOnMain      func(func())
	focusApp       func()
	quitApp        func()
	logf           func(string, ...any)
	onClose        func(shouldHide func() bool) func()
	onClosed       func(func()) func()
	onBeforeQuit   func(func()) func()
	onQuitCanceled func(func()) func()
	onActivate     func(func(bool)) func()
}

type trayRenderKey struct {
	tray        TrayIcon
	fingerprint string
	dark        bool
	locale      string
	localeEpoch uint64
}

type TrayController struct {
	hooks         trayHooks
	nativeMu      sync.Mutex
	mu            sync.Mutex
	enabled       bool
	quitting      bool
	closed        bool
	hiddenToTray  bool
	tray          TrayIcon
	appearanceOff func()
	status        TrayEngineStatus
	icons         *trayIconSet
	localeEpoch   uint64
	hasRendered   bool
	lastRendered  trayRenderKey
	offs          []func()
}

func newTrayController(hooks trayHooks, initialEnabled bool) *TrayController {
	c := &TrayController{hooks: hooks, status: TrayEngineStatus{State: TrayEngineIdle}, icons: newTrayIconSet()}
	var offs []func()
	for _, register := range []func() func(){
		func() func() {
			if hooks.onBeforeQuit == nil {
				return nil
			}
			return hooks.onBeforeQuit(c.markQuitting)
		},
		func() func() {
			if hooks.onQuitCanceled == nil {
				return nil
			}
			return hooks.onQuitCanceled(c.clearQuitting)
		},
		func() func() {
			if hooks.onActivate == nil {
				return nil
			}
			return hooks.onActivate(c.handleActivate)
		},
		func() func() {
			if hooks.onClose == nil {
				return nil
			}
			return hooks.onClose(c.shouldHideOnClose)
		},
		func() func() {
			if hooks.onClosed == nil {
				return nil
			}
			return hooks.onClosed(c.Close)
		},
	} {
		if off := register(); off != nil {
			offs = append(offs, off)
		}
	}
	c.offs = offs
	if initialEnabled {
		_ = c.SetEnabled(true)
	}
	return c
}

func (c *TrayController) SetEnabled(enabled bool) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.enabled = enabled
	checkRestore := !enabled && c.tray != nil
	win := c.hooks.win
	c.mu.Unlock()
	if checkRestore && win != nil && !win.IsVisible() {
		c.RestoreWindow()
	}

	c.mu.Lock()
	needed := c.trayNeededLocked()
	var oldTray TrayIcon
	var oldOff func()
	if !needed {
		oldTray, oldOff = c.detachTrayLocked()
	}
	c.mu.Unlock()
	if !needed {
		c.destroyTray(oldTray, oldOff)
		return nil
	}
	if err := c.ensureTray(); err != nil {
		if enabled {
			c.mu.Lock()
			if c.tray == nil {
				c.enabled = false
			}
			c.mu.Unlock()
		}
		return err
	}
	c.renderTray()
	return nil
}

func (c *TrayController) trayNeededLocked() bool {
	return c.enabled || c.status.HasActive() || c.hiddenToTray
}

func (c *TrayController) detachTrayLocked() (TrayIcon, func()) {
	oldTray, oldOff := c.tray, c.appearanceOff
	c.tray = nil
	c.appearanceOff = nil
	c.hasRendered = false
	c.lastRendered = trayRenderKey{}
	return oldTray, oldOff
}

func (c *TrayController) runNative(fn func()) {
	if c.hooks.runOnMain != nil {
		c.hooks.runOnMain(fn)
		return
	}
	c.nativeMu.Lock()
	defer c.nativeMu.Unlock()
	fn()
}

func (c *TrayController) destroyTray(tray TrayIcon, off func()) {
	if tray == nil && off == nil {
		return
	}
	c.runNative(func() {
		destroyDetachedTray(tray, off)
	})
}

func destroyDetachedTray(tray TrayIcon, off func()) {
	if off != nil {
		off()
	}
	if tray != nil {
		tray.Destroy()
	}
}

func (c *TrayController) ensureTray() error {
	c.mu.Lock()
	if c.closed || c.tray != nil {
		c.mu.Unlock()
		return nil
	}
	create := c.hooks.createTray
	c.mu.Unlock()
	if create == nil {
		return errors.New("tray unavailable")
	}
	var err error
	ran := false
	c.runNative(func() {
		ran = true
		c.mu.Lock()
		skip := c.closed || c.tray != nil || !c.trayNeededLocked()
		c.mu.Unlock()
		if skip {
			return
		}
		var created TrayIcon
		created, err = create(c.RestoreWindow, c.quit)
		if err != nil || created == nil {
			return
		}
		off := created.OnAppearanceChange(c.handleAppearanceChange)
		c.mu.Lock()
		if c.closed || c.tray != nil || !c.trayNeededLocked() {
			c.mu.Unlock()
			destroyDetachedTray(created, off)
			return
		}
		c.tray = created
		c.appearanceOff = off
		c.hasRendered = false
		c.mu.Unlock()
	})
	if !ran {
		return errors.New("tray unavailable")
	}
	if err != nil {
		if c.hooks.logf != nil {
			c.hooks.logf("Studio tray: %v", err)
		}
		return err
	}
	c.mu.Lock()
	ok := c.tray != nil || c.closed || !c.trayNeededLocked()
	c.mu.Unlock()
	if !ok {
		return errors.New("tray unavailable")
	}
	return nil
}

func (c *TrayController) UpdateStatus(status TrayEngineStatus) {
	if c == nil {
		return
	}
	if status.State == "" {
		status.State = TrayEngineIdle
	}
	if status.Downloads.ActiveCount > 0 && status.Downloads.ProgressPct >= 0 {
		status.Downloads.ProgressPct = QuantizeTrayProgress(status.Downloads.ProgressPct)
	}
	fp := trayStatusFingerprint(status)
	locale := l10n.CurrentLocale()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.status = status
	needed := c.trayNeededLocked()
	checkCleanup := c.tray != nil && !c.enabled && !c.status.HasActive() && !c.hiddenToTray
	unchanged := needed && !checkCleanup && c.tray != nil && c.hasRendered &&
		c.lastRendered.tray == c.tray &&
		c.lastRendered.fingerprint == fp &&
		c.lastRendered.localeEpoch == c.localeEpoch &&
		c.lastRendered.locale == locale
	win := c.hooks.win
	c.mu.Unlock()
	if unchanged {
		return
	}
	if checkCleanup && (win == nil || win.IsVisible()) {
		c.mu.Lock()
		var oldTray TrayIcon
		var oldOff func()
		if !c.closed && !c.enabled && !c.status.HasActive() && !c.hiddenToTray {
			oldTray, oldOff = c.detachTrayLocked()
		}
		c.mu.Unlock()
		c.destroyTray(oldTray, oldOff)
		return
	}
	if needed && c.ensureTray() == nil {
		c.renderTray()
	}
}

func (c *TrayController) MinimizeToTray() error {
	if c == nil || c.hooks.win == nil {
		return errors.New("tray window unavailable")
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	previous := c.hiddenToTray
	c.hiddenToTray = true
	c.mu.Unlock()
	if err := c.ensureTray(); err != nil {
		c.mu.Lock()
		c.hiddenToTray = previous
		c.mu.Unlock()
		return err
	}
	c.renderTray()
	c.hooks.win.Hide()
	return nil
}

func (c *TrayController) RefreshLocale() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.localeEpoch++
	c.mu.Unlock()
	c.renderTray()
}

func (c *TrayController) handleAppearanceChange() { c.renderTray() }

func (c *TrayController) renderTray() {
	if c == nil {
		return
	}
	c.runNative(func() {
		c.mu.Lock()
		icon, closed := c.tray, c.closed
		c.mu.Unlock()
		if closed || icon == nil {
			return
		}
		dark := icon.Dark()
		locale := l10n.CurrentLocale()

		c.mu.Lock()
		if c.closed || c.tray != icon {
			c.mu.Unlock()
			return
		}
		status := c.status
		key := trayRenderKey{
			tray:        icon,
			fingerprint: trayStatusFingerprint(status),
			dark:        dark,
			locale:      locale,
			localeEpoch: c.localeEpoch,
		}
		if c.hasRendered && c.lastRendered == key {
			c.mu.Unlock()
			return
		}
		c.hasRendered = true
		c.lastRendered = key
		icons, refresh := c.icons, c.hooks.refreshMenu
		c.mu.Unlock()

		if icons != nil {
			pngBytes, template := icons.forStatus(status, dark)
			if err := icon.SetIcon(pngBytes, template); err != nil && c.hooks.logf != nil {
				c.hooks.logf("Studio tray icon: %v", err)
			}
		}
		icon.SetTitle("")
		icon.SetToolTip(trayToolTip(status))
		if refresh != nil {
			refresh(icon, status, c.RestoreWindow, c.quit)
		}
	})
}

func (c *TrayController) RestoreWindow() {
	if c == nil || c.hooks.win == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.hiddenToTray = false
	c.mu.Unlock()
	if c.hooks.win.IsMinimized() {
		c.hooks.win.Restore()
	}
	c.hooks.win.Show()
	c.hooks.win.Focus()
	if c.hooks.focusApp != nil {
		c.hooks.focusApp()
	}
	c.mu.Lock()
	var oldTray TrayIcon
	var oldOff func()
	if !c.trayNeededLocked() {
		oldTray, oldOff = c.detachTrayLocked()
	}
	c.mu.Unlock()
	c.destroyTray(oldTray, oldOff)
}

func (c *TrayController) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	oldTray, oldOff := c.detachTrayLocked()
	offs := c.offs
	c.offs = nil
	c.mu.Unlock()
	for _, off := range offs {
		off()
	}
	c.destroyTray(oldTray, oldOff)
}

func (c *TrayController) shouldHideOnClose() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.enabled || c.quitting || c.closed || c.tray == nil {
		return false
	}
	c.hiddenToTray = true
	return true
}

func (c *TrayController) markQuitting()  { c.mu.Lock(); c.quitting = true; c.mu.Unlock() }
func (c *TrayController) clearQuitting() { c.mu.Lock(); c.quitting = false; c.mu.Unlock() }

func (c *TrayController) handleActivate(hasVisibleWindows bool) {
	if hasVisibleWindows {
		return
	}
	c.mu.Lock()
	shouldRestore := !c.quitting && !c.closed
	c.mu.Unlock()
	if shouldRestore {
		c.RestoreWindow()
	}
}

func (c *TrayController) quit() {
	if c.hooks.quitApp != nil {
		c.hooks.quitApp()
	}
}
