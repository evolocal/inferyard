package desktop

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"inferyard/studio/internal/l10n"
)

type fakeTrayWindow struct {
	mu        sync.Mutex
	visible   bool
	minimized bool
	hideCalls int
	showCalls int
	focusCall int
}

func (w *fakeTrayWindow) Hide() {
	w.mu.Lock()
	w.visible = false
	w.hideCalls++
	w.mu.Unlock()
}

func (w *fakeTrayWindow) Show() {
	w.mu.Lock()
	w.visible = true
	w.showCalls++
	w.mu.Unlock()
}

func (w *fakeTrayWindow) Restore() {
	w.mu.Lock()
	w.minimized = false
	w.mu.Unlock()
}

func (w *fakeTrayWindow) Focus() {
	w.mu.Lock()
	w.focusCall++
	w.mu.Unlock()
}

func (w *fakeTrayWindow) IsMinimized() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.minimized
}

func (w *fakeTrayWindow) IsVisible() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.visible
}

type fakeTrayIcon struct {
	mu             sync.Mutex
	dark           bool
	destroyed      int
	appearanceFn   func()
	appearanceOffs int
	iconCalls      int
	lastPNG        []byte
	lastTemplate   bool
	titleCalls     int
	lastTitle      string
	toolTipCalls   int
	lastToolTip    string
	menuCalls      int
	lastMenu       *mygo.Menu
}

func (f *fakeTrayIcon) SetMenu(m *mygo.Menu) {
	f.mu.Lock()
	f.menuCalls++
	f.lastMenu = m
	f.mu.Unlock()
}

func (f *fakeTrayIcon) SetToolTip(tip string) {
	f.mu.Lock()
	f.toolTipCalls++
	f.lastToolTip = tip
	f.mu.Unlock()
}

func (f *fakeTrayIcon) SetTitle(title string) {
	f.mu.Lock()
	f.titleCalls++
	f.lastTitle = title
	f.mu.Unlock()
}

func (f *fakeTrayIcon) SetIcon(pngBytes []byte, template bool) error {
	f.mu.Lock()
	f.iconCalls++
	f.lastPNG = append([]byte(nil), pngBytes...)
	f.lastTemplate = template
	f.mu.Unlock()
	return nil
}

func (f *fakeTrayIcon) Dark() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dark
}

func (f *fakeTrayIcon) setDarkAndNotify(dark bool) {
	f.mu.Lock()
	f.dark = dark
	fn := f.appearanceFn
	f.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (f *fakeTrayIcon) OnAppearanceChange(fn func()) func() {
	f.mu.Lock()
	f.appearanceFn = fn
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		f.appearanceOffs++
		f.appearanceFn = nil
		f.mu.Unlock()
	}
}

func (f *fakeTrayIcon) Destroy() {
	f.mu.Lock()
	f.destroyed++
	f.mu.Unlock()
}

func TestTrayUpdateStatusDoesNotDestroyTrayWhileMinimizingToTray(t *testing.T) {
	win := &fakeTrayWindow{visible: true}
	var icon *fakeTrayIcon
	c := newTrayController(trayHooks{
		win: win,
		createTray: func(onShow, onQuit func()) (TrayIcon, error) {
			icon = &fakeTrayIcon{}
			return icon, nil
		},
		refreshMenu: func(ic TrayIcon, status TrayEngineStatus, onShow, onQuit func()) {
			ic.SetMenu(nil)
		},
	}, false)

	c.UpdateStatus(TrayEngineStatus{State: TrayEngineRunning, ActiveCount: 1})
	if icon == nil || icon.destroyed != 0 {
		t.Fatal("expected active tray icon")
	}
	c.mu.Lock()
	c.hiddenToTray = true
	c.mu.Unlock()
	c.UpdateStatus(TrayEngineStatus{State: TrayEngineIdle})
	if icon.destroyed != 0 {
		t.Fatalf("UpdateStatus(idle) destroyed tray while hiddenToTray=true: destroyed=%d", icon.destroyed)
	}
}

type mainLoopTrayIcon struct {
	fakeTrayIcon
	onDark func() bool
}

func (m *mainLoopTrayIcon) Dark() bool {
	if m.onDark != nil {
		return m.onDark()
	}
	return m.fakeTrayIcon.Dark()
}

func testGoroutineID() int64 {
	var buf [64]byte
	fields := strings.Fields(string(buf[:runtime.Stack(buf[:], false)]))
	if len(fields) < 2 {
		return 0
	}
	id, _ := strconv.ParseInt(fields[1], 10, 64)
	return id
}

func TestTrayBackgroundUpdateDoesNotDeadlockWithAppearanceCallback(t *testing.T) {
	restoreLocale := l10n.SetTestLocale(l10n.LanguageEn)
	defer restoreLocale()

	queue := make(chan func(), 16)
	stopLoop := make(chan struct{})
	loopReady := make(chan struct{})
	var mainGID atomic.Int64
	go func() {
		mainGID.Store(testGoroutineID())
		close(loopReady)
		for {
			select {
			case <-stopLoop:
				return
			case fn := <-queue:
				fn()
			}
		}
	}()
	<-loopReady
	defer close(stopLoop)

	runOnMain := func(fn func()) {
		if testGoroutineID() == mainGID.Load() {
			fn()
			return
		}
		done := make(chan struct{})
		queue <- func() {
			defer close(done)
			fn()
		}
		<-done
	}

	var offMainDark atomic.Bool
	var icon *mainLoopTrayIcon
	icon = &mainLoopTrayIcon{
		onDark: func() bool {
			if testGoroutineID() != mainGID.Load() {
				offMainDark.Store(true)
			}
			var dark bool
			runOnMain(func() { dark = icon.fakeTrayIcon.Dark() })
			return dark
		},
	}
	win := &fakeTrayWindow{visible: true}
	c := newTrayController(trayHooks{
		win:        win,
		runOnMain:  runOnMain,
		createTray: func(func(), func()) (TrayIcon, error) { return icon, nil },
		refreshMenu: func(target TrayIcon, status TrayEngineStatus, onShow, onQuit func()) {
			target.SetMenu(buildTrayMenu(status, onShow, onQuit))
		},
	}, true)
	defer c.Close()

	mainEntered := make(chan struct{})
	releaseMain := make(chan struct{})
	bgDone := make(chan struct{})
	mainDone := make(chan struct{})

	queue <- func() {
		defer close(mainDone)
		close(mainEntered)
		<-releaseMain
		icon.setDarkAndNotify(true)
	}
	<-mainEntered
	go func() {
		defer close(bgDone)
		c.UpdateStatus(TrayEngineStatus{State: TrayEngineRunning, ActiveCount: 1})
	}()
	time.Sleep(15 * time.Millisecond)
	close(releaseMain)

	deadline := time.After(2 * time.Second)
	for _, ch := range []chan struct{}{mainDone, bgDone} {
		select {
		case <-ch:
		case <-deadline:
			t.Fatal("deadlock between background UpdateStatus and main-thread OnAppearanceChange")
		}
	}
	if offMainDark.Load() {
		t.Fatal("icon.Dark() was called off the main UI thread")
	}
}
