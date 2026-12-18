package remotenode

import (
	"context"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/platforms"
	"inferyard/studio/internal/core/proctree"
)

const (
	exclusivityExclusive    = "exclusive"
	exclusivityExternal     = "external"
	exclusivityUnknown      = "unknown"
	exclusivityPollInterval = 3 * time.Second
)

func mergeExclusivity(current, next string) string {
	if current == exclusivityExternal || next == exclusivityExternal {
		return exclusivityExternal
	}
	if current == "" {
		if next == exclusivityExclusive || next == exclusivityUnknown {
			return next
		}
		return exclusivityUnknown
	}
	if current == exclusivityExclusive && next == exclusivityExclusive {
		return exclusivityExclusive
	}
	return exclusivityUnknown
}

func isLoopbackIP(addr netip.Addr) bool {
	return platforms.IsLoopbackAddr(addr)
}

func processTreePIDs(rootPID int) []int {
	if rootPID <= 0 {
		return nil
	}
	ops := proctree.Ops{}
	seen := map[int]struct{}{rootPID: {}}
	out := []int{rootPID}
	ticks, err := proctree.StartTicks(int64(rootPID))
	if err != nil {
		return out
	}
	root := proctree.Identity{PID: int64(rootPID), StartTicks: ticks}
	workers, err := ops.DiscoverWorkers(root, 0, nil, false)
	if err != nil {
		return out
	}
	for _, w := range workers {
		pid := int(w.PID)
		if pid <= 0 {
			continue
		}
		if _, exists := seen[pid]; !exists {
			seen[pid] = struct{}{}
			out = append(out, pid)
		}
	}
	return out
}

func ownClientPorts(port int) (map[int]struct{}, error) {
	conns, err := platforms.ListProcessTreeEstablishedTCP(processTreePIDs(os.Getpid()))
	if err != nil {
		return nil, err
	}
	own := make(map[int]struct{})
	for _, c := range conns {
		if c.RemotePort == port && isLoopbackIP(c.RemoteIP) {
			own[c.LocalPort] = struct{}{}
		}
	}
	return own, nil
}

func establishedOnServerPort(serverPID, port int) ([]platforms.TCPSocket, error) {
	conns, err := platforms.ListProcessTreeEstablishedTCP(processTreePIDs(serverPID))
	if err != nil {
		return nil, err
	}
	out := make([]platforms.TCPSocket, 0, len(conns))
	for _, c := range conns {
		if c.LocalPort == port && c.RemotePort > 0 && c.RemoteIP.IsValid() {
			out = append(out, c)
		}
	}
	return out, nil
}

func hasExternalPeer(conns []platforms.TCPSocket, own map[int]struct{}) bool {
	for _, c := range conns {
		if !isLoopbackIP(c.RemoteIP) {
			return true
		}
		if _, isOwn := own[c.RemotePort]; !isOwn {
			return true
		}
	}
	return false
}

func probeExclusivity(tunnels *tunnelTracker, serverPID, port int) string {
	if port <= 0 || serverPID <= 0 {
		return exclusivityUnknown
	}
	if active, _ := tunnels.portStats(port); active > 0 {
		return exclusivityExternal
	}
	established, err := establishedOnServerPort(serverPID, port)
	if err != nil {
		return exclusivityUnknown
	}
	if len(established) == 0 {
		return exclusivityExclusive
	}
	own, err := ownClientPorts(port)
	if err != nil {
		return exclusivityUnknown
	}
	if !hasExternalPeer(established, own) {
		return exclusivityExclusive
	}
	stillServed, err := establishedOnServerPort(serverPID, port)
	if err != nil {
		return exclusivityUnknown
	}
	moreOwn, err := ownClientPorts(port)
	if err != nil {
		return exclusivityUnknown
	}
	for p := range moreOwn {
		own[p] = struct{}{}
	}
	if hasExternalPeer(stillServed, own) {
		return exclusivityExternal
	}
	return exclusivityExclusive
}

func endpointPort(rawURL string) int {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Port() == "" {
		return 0
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil || p < 1 || p > 65535 {
		return 0
	}
	return p
}

type exclusivityWatchConfig struct {
	record   map[string]any
	recordMu *sync.Mutex
	tunnels  *tunnelTracker
	endpoint jobServiceEndpoint
	publish  func()
}

func startExclusivityWatch(ctx context.Context, cfg exclusivityWatchConfig) func() {
	port := endpointPort(cfg.endpoint.URL)
	serverPID := 0
	if cfg.endpoint.ServerPID != nil {
		serverPID = *cfg.endpoint.ServerPID
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		runExclusivityLoop(ctx, cfg, serverPID, port, stopCh)
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stopCh)
			<-doneCh
		})
	}
}

func runExclusivityLoop(
	ctx context.Context, cfg exclusivityWatchConfig, serverPID, port int, stopCh <-chan struct{},
) {
	activeBefore, openedTotal := cfg.tunnels.portStats(port)
	openedBefore := openedTotal - activeBefore

	note := func(status string) bool {
		if _, curOpened := cfg.tunnels.portStats(port); curOpened != openedBefore {
			status = exclusivityExternal
		}
		cfg.recordMu.Lock()
		prev := stringField(cfg.record, "exclusivity")
		merged := mergeExclusivity(prev, status)
		changed := merged != prev
		if changed {
			cfg.record["exclusivity"] = merged
		}
		cfg.recordMu.Unlock()
		if changed && cfg.publish != nil {
			cfg.publish()
		}
		return merged == exclusivityExternal
	}

	for {
		if note(probeExclusivity(cfg.tunnels, serverPID, port)) {
			return
		}
		timer := time.NewTimer(exclusivityPollInterval)
		select {
		case <-stopCh:
			timer.Stop()
			note(exclusivityExclusive)
			return
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
