package desktop

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"inferyard/internal/engine"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const trayID = "inferyard-studio"

type trayServiceItem struct {
	ServiceID, ModelName, EngineName, State string
	Port                                    int
	Endpoint, CopyEndpoint, WebUIURL        string
	LANAccess, CanStop                      bool
}

type trayTunnelItem struct{ TunnelID, NodeName, ModelName, LocalURL string }

type traySnapshot struct {
	State                              string
	ActiveCount, ExitedCount           int
	Services                           []trayServiceItem
	DownloadsActive, DownloadsProgress int
	DownloadPrimaryName                string
	BenchRunning, BenchQueued          int
	Tunnels                            []trayTunnelItem
}

func (s traySnapshot) benchActive() int { return s.BenchRunning + s.BenchQueued }
func (s traySnapshot) hasActive() bool {
	return s.ExitedCount > 0 || s.DownloadsActive > 0 || s.benchActive() > 0 ||
		len(s.Tunnels) > 0 || len(s.Services) > 0 || s.ActiveCount > 0 || (s.State != "" && s.State != "idle")
}

type TrayConfig struct {
	Window         *mygo.Window
	ToolTip        string
	InitialEnabled bool
	OnQuit         func()
	Logf           func(string, ...any)
}

type TrayBridgeOptions struct {
	OnNavigate     func(page string)
	WriteClipboard func(text string)
	OpenExternal   func(rawURL string) error
}

func (o TrayBridgeOptions) nav(page string) func() {
	if o.OnNavigate == nil {
		return nil
	}
	return func() { o.OnNavigate(page) }
}

type TrayController struct {
	win                               *mygo.Window
	toolTip, lastRender, lastFP       string
	onQuit                            func()
	logf                              func(string, ...any)
	mu                                sync.Mutex
	enabled, quitting, closed, hidden bool
	tray                              *mygo.Tray
	appearOff                         func()
	status                            traySnapshot
	svc                               *core.Service
	bridgeOpts                        TrayBridgeOptions
	epoch                             uint64
	offs                              []func()
}

func NewTrayController(cfg TrayConfig) *TrayController {
	quitFn := cfg.OnQuit
	if quitFn == nil {
		quitFn = mygo.App.Quit
	}
	c := &TrayController{
		win: cfg.Window, toolTip: firstNonEmpty(cfg.ToolTip, l10n.TR("app.name")),
		onQuit: quitFn, logf: cfg.Logf, status: traySnapshot{State: "idle", DownloadsProgress: -1},
	}
	c.offs = []func(){
		mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { c.mu.Lock(); c.quitting = true; c.mu.Unlock() }),
		mygo.App.OnQuitCanceled(func() { c.mu.Lock(); c.quitting = false; c.mu.Unlock() }),
		mygo.App.OnActivate(func(visible bool) {
			if visible {
				return
			}
			var restore bool
			c.setOpenState(func() { restore = !c.quitting })
			if restore {
				c.RestoreWindow()
			}
		}),
	}
	if cfg.Window != nil {
		c.offs = append(c.offs, cfg.Window.OnClose(func(e *mygo.CloseEvent) {
			hide := false
			c.setOpenState(func() {
				if c.enabled && !c.quitting && c.tray != nil {
					c.hidden, hide = true, true
				}
			})
			if hide {
				e.PreventDefault()
				cfg.Window.Hide()
			}
		}), cfg.Window.OnClosed(c.Close))
	}
	if cfg.InitialEnabled {
		_ = c.SetEnabled(true)
	}
	return c
}

func (c *TrayController) setOpenState(fn func()) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	fn()
	return true
}

func (c *TrayController) SetEnabled(enabled bool) error {
	var checkRestore bool
	var win *mygo.Window
	if !c.setOpenState(func() { c.enabled, checkRestore, win = enabled, !enabled && c.tray != nil, c.win }) {
		return nil
	}
	if checkRestore && win != nil && !win.IsVisible() {
		c.RestoreWindow()
	}
	if err := c.syncTray(); err != nil {
		if enabled {
			c.setOpenState(func() {
				if c.tray == nil {
					c.enabled = false
				}
			})
		}
		return err
	}
	return nil
}

func (c *TrayController) updateSnapshot(status traySnapshot) {
	if status.State == "" {
		status.State = "idle"
	}
	if status.DownloadsActive > 0 && status.DownloadsProgress >= 0 {
		status.DownloadsProgress = quantizeProgress(status.DownloadsProgress)
	}
	rawFP, locale := trayStatusFingerprint(status), l10n.CurrentLocale()
	var skip, checkWin bool
	var win *mygo.Window
	if !c.setOpenState(func() {
		c.status = status
		needed := c.neededLocked()
		fp := fmt.Sprintf("%s|%s|%d", rawFP, locale, c.epoch)
		skip = (needed && c.tray != nil && c.lastFP == fp) || (!needed && c.tray == nil)
		checkWin, win = !needed && c.tray != nil && c.win != nil, c.win
	}) {
		return
	}
	if !skip && (!checkWin || win.IsVisible()) {
		_ = c.syncTray()
	}
}

func (c *TrayController) MinimizeToTray() error {
	if c == nil || c.win == nil {
		return errors.New("tray window unavailable")
	}
	var prev bool
	if !c.setOpenState(func() { prev, c.hidden = c.hidden, true }) {
		return nil
	}
	if err := c.syncTray(); err != nil {
		c.setOpenState(func() { c.hidden = prev })
		return err
	}
	c.win.Hide()
	return nil
}

func (c *TrayController) RefreshLocale() {
	if c.setOpenState(func() { c.epoch++ }) {
		_ = c.syncTray()
	}
}

func (c *TrayController) RestoreWindow() {
	if c == nil || c.win == nil || !c.setOpenState(func() { c.hidden = false }) {
		return
	}
	if c.win.IsMinimized() {
		c.win.Restore()
	}
	c.win.Show()
	c.win.Focus()
	mygo.App.Focus()
	_ = c.syncTray()
}

func (c *TrayController) Close() {
	var oldTray *mygo.Tray
	var oldOff func()
	var offs []func()
	if !c.setOpenState(func() {
		c.closed = true
		oldTray, oldOff = c.detachLocked()
		offs, c.offs = c.offs, nil
	}) {
		return
	}
	for _, off := range offs {
		if off != nil {
			off()
		}
	}
	if oldTray != nil || oldOff != nil {
		mygo.RunOnMain(func() { destroyDetachedTray(oldTray, oldOff) })
	}
}

func (c *TrayController) detachLocked() (*mygo.Tray, func()) {
	t, off := c.tray, c.appearOff
	c.tray, c.appearOff, c.lastRender, c.lastFP = nil, nil, "", ""
	return t, off
}
func (c *TrayController) neededLocked() bool { return c.enabled || c.status.hasActive() || c.hidden }
func destroyDetachedTray(t *mygo.Tray, off func()) {
	if off != nil {
		off()
	}
	if t != nil {
		t.Destroy()
	}
}

func (c *TrayController) syncTray() error {
	var createErr error
	mygo.RunOnMain(func() {
		c.mu.Lock()
		if c.closed || !c.neededLocked() {
			oldTray, oldOff := c.detachLocked()
			c.mu.Unlock()
			destroyDetachedTray(oldTray, oldOff)
			return
		}
		icon := c.tray
		c.mu.Unlock()

		if icon == nil {
			created, err := mygo.NewTray(mygo.TrayOptions{
				ID: trayID, Icon: trayPNG("idle"), IconIsTemplate: true, ToolTip: c.toolTip,
				Menu: buildTrayMenu(traySnapshot{State: "idle"}, nil, TrayBridgeOptions{}, c.RestoreWindow, c.onQuit),
			})
			if err != nil || created == nil {
				if err == nil {
					err = errors.New("tray unavailable")
				}
				createErr = err
				return
			}
			if runtime.GOOS == "windows" {
				created.OnClick(c.RestoreWindow)
			}
			off := created.OnAppearanceChange(func() { _ = c.syncTray() })
			c.mu.Lock()
			if c.closed || c.tray != nil || !c.neededLocked() {
				c.mu.Unlock()
				destroyDetachedTray(created, off)
				return
			}
			c.tray, c.appearOff, c.lastRender, c.lastFP, icon = created, off, "", "", created
			c.mu.Unlock()
		}

		dark, locale := icon.Dark(), l10n.CurrentLocale()
		c.mu.Lock()
		if c.closed || c.tray != icon {
			c.mu.Unlock()
			return
		}
		status, svc, opts := c.status, c.svc, c.bridgeOpts
		statusFP := fmt.Sprintf("%s|%s|%d", trayStatusFingerprint(status), locale, c.epoch)
		if rk := fmt.Sprintf("%p|%t|%s", icon, dark, statusFP); c.lastRender == rk {
			c.mu.Unlock()
			return
		} else {
			c.lastRender, c.lastFP = rk, statusFP
		}
		c.mu.Unlock()

		if pngBytes, tmpl := trayIconForStatus(status, dark); pngBytes != nil {
			if err := icon.SetIcon(pngBytes, tmpl); err != nil && c.logf != nil {
				c.logf("Studio tray icon: %v", err)
			}
		}
		icon.SetTitle("")
		icon.SetToolTip(trayToolTip(status))
		icon.SetMenu(buildTrayMenu(status, svc, opts, c.RestoreWindow, c.onQuit))
	})
	if createErr != nil && c.logf != nil {
		c.logf("Studio tray: %v", createErr)
	}
	return createErr
}

func trayStatusFingerprint(s traySnapshot) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%d|%d|%d:%d:%s|%d:%d|", s.State, s.ActiveCount, s.ExitedCount, s.DownloadsActive, s.DownloadsProgress, s.DownloadPrimaryName, s.BenchRunning, s.BenchQueued)
	for _, svc := range s.Services {
		fmt.Fprintf(&b, "s:%s:%s:%s:%s:%d:%s:%s:%s:%t:%t|", svc.ServiceID, svc.ModelName, svc.EngineName, svc.State, svc.Port, svc.Endpoint, svc.CopyEndpoint, svc.WebUIURL, svc.LANAccess, svc.CanStop)
	}
	for _, tun := range s.Tunnels {
		fmt.Fprintf(&b, "t:%s:%s:%s:%s|", tun.TunnelID, tun.NodeName, tun.ModelName, tun.LocalURL)
	}
	return b.String()
}

var (
	trayStatePrio = map[string]int{"idle": 1, "running": 2, "stopping": 3, "starting": 4, "failed": 5, "orphaned": 6}
	trayEventSet  = map[string]bool{
		"engine.state": true, "services.state": true, "service.exit": true, "service.exited": true,
		"service.exit_notice_cleared": true, "node.tunnel.updated": true, "download.state": true,
		"download.progress": true, "run.state": true, "sync.reset": true,
	}
)

func StartTrayStatusBridgeWithOptions(ctx context.Context, svc *core.Service, tray *TrayController, opts TrayBridgeOptions) {
	if svc == nil || tray == nil {
		return
	}
	tray.mu.Lock()
	tray.svc, tray.bridgeOpts = svc, opts
	tray.mu.Unlock()
	push := func() { tray.updateSnapshot(projectTraySnapshot(svc)) }
	if svc.Bus == nil {
		push()
		return
	}
	wake, unsub, cursor := svc.Bus.Subscribe()
	push()
	go func() {
		defer unsub()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				events, gap, next := svc.Bus.After(cursor)
				cursor = next
				for i := 0; gap || i < len(events); i++ {
					if gap || trayEventSet[events[i].Type] {
						push()
						break
					}
				}
			}
		}
	}()
}

func projectTraySnapshot(svc *core.Service) traySnapshot {
	if svc == nil {
		return traySnapshot{State: "idle", DownloadsProgress: -1}
	}
	var benchRun, benchQ int
	for _, t := range svc.RunTasks() {
		if t.State == "" || t.State == "done" || t.State == "failed" || t.State == "cancelled" {
			continue
		}
		if t.Queued || t.State == "queued" {
			benchQ++
		} else {
			benchRun++
		}
	}
	snap := projectServices(svc.Engine(), svc.ManagedServices(), benchRun+benchQ)
	snap.BenchRunning, snap.BenchQueued = benchRun, benchQ
	snap.DownloadsActive, snap.DownloadsProgress, snap.DownloadPrimaryName = projectDownloads(svc.Downloads())
	for _, t := range svc.Tunnels() {
		snap.Tunnels = append(snap.Tunnels, trayTunnelItem{t.TunnelID, t.NodeName, t.ModelName, t.LocalURL})
	}
	for _, n := range svc.ExitedServiceNotices() {
		if !n.Dismissed {
			snap.ExitedCount++
		}
	}
	return snap
}

func projectServices(engine core.EngineState, services []core.EngineState, benchmarksActive int) traySnapshot {
	status, seen := traySnapshot{State: "idle", DownloadsProgress: -1}, map[string]bool{}
	for _, st := range append(append([]core.EngineState(nil), services...), engine) {
		if trayStatePrio[st.State] <= 1 {
			continue
		}
		model := firstNonEmpty(st.ModelName, st.ServedModel, st.Model, st.Candidate)
		if model != "" {
			model = filepath.Base(model)
		}
		item := trayServiceItem{
			ServiceID: strings.TrimSpace(st.ServiceID), ModelName: model,
			EngineName: firstNonEmpty(st.EngineName, st.Family, st.Adapter), State: st.State,
			Port: st.Port, Endpoint: st.Endpoint, CopyEndpoint: trayServiceCopyEndpoint(st), WebUIURL: trayServiceWebUIURL(st),
			LANAccess: st.LANAccess, CanStop: (st.State == "running" || st.State == "orphaned") && benchmarksActive == 0,
		}
		if key := firstNonEmpty(item.ServiceID, item.ModelName+"\x00"+item.EngineName+"\x00"+item.Endpoint); seen[key] {
			continue
		} else {
			seen[key] = true
		}
		status.Services = append(status.Services, item)
		if st.State == "starting" || st.State == "running" || st.State == "stopping" {
			status.ActiveCount++
		}
		if trayStatePrio[st.State] > trayStatePrio[status.State] {
			status.State = st.State
		}
	}
	return status
}

func parseLocalHTTP(raw string, allowWildcard bool) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, false
	}
	ip := net.ParseIP(u.Hostname())
	return u, strings.EqualFold(u.Hostname(), "localhost") || (ip != nil && (ip.IsLoopback() || (allowWildcard && ip.IsUnspecified())))
}

func trayServiceCopyEndpoint(st core.EngineState) string {
	if raw := strings.TrimSpace(st.Endpoint); raw != "" {
		if _, ok := parseLocalHTTP(raw, true); ok {
			return raw
		}
	}
	if st.Port <= 0 {
		return ""
	}
	host := "127.0.0.1"
	if st.LANAccess {
		host = "0.0.0.0"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(st.Port))
}

func trayServiceWebUIURL(st core.EngineState) string {
	if st.State != "running" || st.WebUIDisabled {
		return ""
	}
	base, raw := "", strings.TrimSpace(st.Endpoint)
	if raw == "" && st.Port > 0 {
		base = "http://127.0.0.1:" + strconv.Itoa(st.Port)
	} else if _, ok := parseLocalHTTP(raw, false); ok {
		base = raw
	} else if u, ok := parseLocalHTTP(raw, true); ok {
		if port := u.Port(); port != "" {
			base = u.Scheme + "://" + net.JoinHostPort("127.0.0.1", port)
		} else if st.Port > 0 {
			base = u.Scheme + "://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(st.Port))
		}
	}
	if base == "" {
		return ""
	}
	if strings.TrimSpace(st.Family) == "" {
		return base
	}
	return engine.WebUIURL(st.Family, base, st.WebUIDisabled)
}

func projectDownloads(tasks []core.DownloadTask) (active, progressPct int, primary string) {
	progressPct = -1
	var totalBytes, doneBytes int64
	var singlePct *float64
	for _, t := range tasks {
		if st := strings.TrimSpace(t.State); st != "downloading" && st != "queued" && st != "preparing" {
			continue
		}
		active++
		if active == 1 {
			fn, outBase := "", ""
			if t.FileName != nil {
				fn = strings.TrimSuffix(strings.TrimSpace(*t.FileName), ".part")
			}
			if d := strings.TrimSpace(t.OutDir); d != "" {
				outBase = filepath.Base(d)
			}
			primary, singlePct = firstNonEmpty(t.DisplayName, t.OutName, fn, outBase), t.Percent
		} else {
			primary, singlePct = "", nil
		}
		if t.TotalBytes != nil && *t.TotalBytes > 0 {
			totalBytes += *t.TotalBytes
			doneBytes += min(max(t.DownloadedBytes, 0), *t.TotalBytes)
		}
	}
	if totalBytes > 0 {
		progressPct = quantizeProgress(int(min(max(doneBytes, 0), totalBytes) * 100 / totalBytes))
	} else if active == 1 && singlePct != nil {
		progressPct = quantizeProgress(int(*singlePct))
	}
	return
}

func quantizeProgress(pct int) int {
	if pct < 0 {
		return -1
	}
	return min(100, (pct/5)*5)
}
