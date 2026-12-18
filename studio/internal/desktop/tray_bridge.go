package desktop

import (
	"context"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"inferyard/studio/internal/core"
)

type TrayBridgeOptions struct {
	OnNavigate     func(page string)
	WriteClipboard func(text string)
	OpenExternal   func(rawURL string) error
}

func (o TrayBridgeOptions) clipboardWriter() func(string) {
	if o.WriteClipboard != nil {
		return o.WriteClipboard
	}
	return mygo.Clipboard.WriteText
}

func (o TrayBridgeOptions) externalOpener() func(string) error {
	if o.OpenExternal != nil {
		return o.OpenExternal
	}
	return mygo.Shell.OpenExternal
}

func (o TrayBridgeOptions) navCallback(page string) func() {
	if o.OnNavigate == nil {
		return nil
	}
	nav := o.OnNavigate
	return func() { nav(page) }
}

func ProjectTraySnapshot(svc *core.Service, opts TrayBridgeOptions) TrayEngineStatus {
	if svc == nil {
		return TrayEngineStatus{State: TrayEngineIdle, Downloads: TrayDownloadSummary{ProgressPct: -1}}
	}
	benchmarks := ProjectTrayBenchmarks(svc.RunTasks(), opts.navCallback("benchmarks"))
	downloads := ProjectTrayDownloads(svc.Downloads(), opts.navCallback("models"))
	status := projectTrayServices(svc.Engine(), svc.ManagedServices(), benchmarks.ActiveCount(), svc, opts)
	status.Benchmarks = benchmarks
	status.Downloads = downloads
	status.Tunnels = projectTrayTunnelsWithClipboard(svc.Tunnels(), svc.CloseNodeTunnel, opts.clipboardWriter())
	exited := 0
	for _, notice := range svc.ExitedServiceNotices() {
		if !notice.Dismissed {
			exited++
		}
	}
	if exited > 0 {
		status.ExitedCount = exited
		status.OnOpenServices = opts.navCallback("services")
	}
	return status
}

func projectTrayServices(
	engine core.EngineState,
	services []core.EngineState,
	benchmarksActive int,
	svc *core.Service,
	opts TrayBridgeOptions,
) TrayEngineStatus {
	status := TrayEngineStatus{
		State:     TrayEngineIdle,
		Downloads: TrayDownloadSummary{ProgressPct: -1},
	}
	writeClipboard := opts.clipboardWriter()
	openExternal := opts.externalOpener()
	openServices := opts.navCallback("services")
	seen := make(map[string]bool)

	for _, snapshot := range append(append([]core.EngineState(nil), services...), engine) {
		snapshot := snapshot
		state := projectTrayState(snapshot.State)
		if state == TrayEngineIdle {
			continue
		}
		copyURL := trayServiceCopyEndpoint(snapshot)
		webUIURL := trayServiceWebUIURL(snapshot)
		canStop := (state == TrayEngineRunning || state == TrayEngineOrphaned) && benchmarksActive == 0
		summary := TrayServiceSummary{
			ServiceID:    strings.TrimSpace(snapshot.ServiceID),
			ModelName:    trayModelName(snapshot),
			EngineName:   trayEngineName(snapshot),
			State:        state,
			Port:         snapshot.Port,
			Endpoint:     snapshot.Endpoint,
			CopyEndpoint: copyURL,
			WebUIURL:     webUIURL,
			LANAccess:    snapshot.LANAccess,
			CanStop:      canStop,
		}
		if svc != nil || opts.OnNavigate != nil || opts.WriteClipboard != nil || opts.OpenExternal != nil {
			if copyURL != "" && writeClipboard != nil {
				summary.OnCopyEndpoint = func() { writeClipboard(copyURL) }
			}
			if webUIURL != "" && openExternal != nil {
				summary.OnOpenWebUI = func() {
					go func() { _ = openExternal(webUIURL) }()
				}
			}
			summary.OnViewService = openServices
			if svc != nil {
				summary.OnStop = func() { stopTrayServiceAsync(svc, snapshot) }
			}
		}
		key := summary.ServiceID
		if key == "" {
			key = summary.ModelName + "\x00" + summary.EngineName + "\x00" + summary.Endpoint
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		status.Services = append(status.Services, summary)
		if state == TrayEngineStarting || state == TrayEngineRunning || state == TrayEngineStopping {
			status.ActiveCount++
		}
		if trayStatePriority(state) > trayStatePriority(status.State) {
			status.State = state
		}
	}
	return status
}

func stopTrayServiceAsync(svc *core.Service, snapshot core.EngineState) {
	go func() {
		id := strings.TrimSpace(snapshot.ServiceID)
		if snapshot.State == "orphaned" {
			if id != "" {
				_, _ = svc.StopOrphanService(id)
				return
			}
			_, _ = svc.StopOrphanEngine()
			return
		}
		if id != "" {
			_, _ = svc.StopManagedService(id)
			return
		}
		_, _ = svc.StopEngine()
	}()
}

func trayServiceCopyEndpoint(st core.EngineState) string {
	raw := strings.TrimSpace(st.Endpoint)
	if isLocalOrWildcardHTTPURL(raw) {
		return raw
	}
	if st.Port > 0 {
		host := "127.0.0.1"
		if st.LANAccess {
			host = "0.0.0.0"
		}
		return "http://" + net.JoinHostPort(host, strconv.Itoa(st.Port))
	}
	return ""
}

func resolveWildcardEndpointBase(raw string, fallbackPort int) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return ""
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsUnspecified() {
		return ""
	}
	port := u.Port()
	if port == "" && fallbackPort > 0 {
		port = strconv.Itoa(fallbackPort)
	}
	if port == "" {
		return ""
	}
	return u.Scheme + "://" + net.JoinHostPort("127.0.0.1", port)
}

func trayServiceWebUIBaseURL(st core.EngineState) string {
	raw := strings.TrimSpace(st.Endpoint)
	if raw == "" {
		if st.Port > 0 {
			return "http://127.0.0.1:" + strconv.Itoa(st.Port)
		}
		return ""
	}
	if isLoopbackHTTPURL(raw) {
		return raw
	}
	return resolveWildcardEndpointBase(raw, st.Port)
}

func trayServiceWebUIURL(st core.EngineState) string {
	if st.State != "running" || st.WebUIDisabled || st.Family == "mlx-lm" {
		return ""
	}
	base := trayServiceWebUIBaseURL(st)
	if base == "" {
		return ""
	}
	if st.Family == "omlx" {
		return strings.TrimRight(base, "/") + "/admin"
	}
	return base
}

func isLoopbackHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isLocalOrWildcardHTTPURL(raw string) bool {
	if isLoopbackHTTPURL(raw) {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsUnspecified()
}

func trayModelName(state core.EngineState) string {
	for _, value := range []string{state.ModelName, state.ServedModel, state.Model, state.Candidate} {
		if value = strings.TrimSpace(value); value != "" {
			return filepath.Base(value)
		}
	}
	return ""
}

func trayEngineName(state core.EngineState) string {
	for _, value := range []string{state.EngineName, state.Family, state.Adapter} {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func StartTrayStatusBridgeWithOptions(ctx context.Context, svc *core.Service, tray *TrayController, opts TrayBridgeOptions) {
	if svc == nil || tray == nil {
		return
	}
	var (
		lastFP  string
		hasLast bool
	)
	push := func() {
		snap := ProjectTraySnapshot(svc, opts)
		fp := trayStatusFingerprint(snap)
		if hasLast && fp == lastFP {
			return
		}
		lastFP = fp
		hasLast = true
		tray.UpdateStatus(snap)
	}
	if svc.Bus == nil {
		push()
		return
	}
	wake, unsubscribe, cursor := svc.Bus.Subscribe()
	push()
	go func() {
		defer unsubscribe()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				events, gap, next := svc.Bus.After(cursor)
				cursor = next
				if gap || trayStatusEvents(events) {
					push()
				}
			}
		}
	}()
}

func trayStatusEvents(events []core.Event) bool {
	for _, event := range events {
		switch event.Type {
		case "engine.state",
			"services.state",
			"service.exit",
			"service.exited",
			"service.exit_notice_cleared",
			"node.tunnel.updated",
			"download.state",
			"download.progress",
			"run.state",
			"sync.reset":
			return true
		}
	}
	return false
}
