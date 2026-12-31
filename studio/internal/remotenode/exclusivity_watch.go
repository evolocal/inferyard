package remotenode

import (
	"context"
	"net/netip"
	"os"
	"sync"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/supervisor/proctree"
)

const exclusivityConfirmProbes = 2

var (
	probeExclusivityFn      = probeExclusivity
	exclusivityPollInterval = 3 * time.Second
)

type ownConnKey struct {
	addr netip.Addr
	port int
}

func probeExclusivity(serverPID, port int) string {
	if port <= 0 || serverPID <= 0 {
		return exclusivityUnknown
	}
	treePIDs := func(rootPID int) []int {
		out := []int{rootPID}
		if ticks, err := proctree.StartTicks(int64(rootPID)); err == nil {
			workers, _ := (proctree.Ops{}).DiscoverWorkers(proctree.Identity{PID: int64(rootPID), StartTicks: ticks}, 0, nil, false)
			for _, w := range workers {
				if pid := int(w.PID); pid > 0 {
					out = append(out, pid)
				}
			}
		}
		return dedupe(out)
	}
	conns, err := platforms.ListProcessTreeEstablishedTCP(treePIDs(serverPID))
	if err != nil {
		return exclusivityUnknown
	}
	var est []platforms.TCPSocket
	for _, c := range conns {
		if c.LocalPort == port && c.RemotePort > 0 && c.RemoteIP.IsValid() {
			est = append(est, c)
		}
	}
	if len(est) == 0 {
		return exclusivityExclusive
	}
	ownConns, err := platforms.ListProcessTreeEstablishedTCP(treePIDs(os.Getpid()))
	if err != nil {
		return exclusivityUnknown
	}
	ownExact, ownLoopback := map[ownConnKey]struct{}{}, map[int]struct{}{}
	for _, c := range ownConns {
		if c.RemotePort != port || !c.RemoteIP.IsValid() {
			continue
		}
		ownExact[ownConnKey{c.RemoteIP.Unmap(), c.LocalPort}] = struct{}{}
		if platforms.IsLoopbackAddr(c.RemoteIP) {
			ownLoopback[c.LocalPort] = struct{}{}
		}
	}
	for _, c := range est {
		_, exact := ownExact[ownConnKey{c.LocalIP.Unmap(), c.RemotePort}]
		_, loopback := ownLoopback[c.RemotePort]
		if !exact && !(loopback && platforms.IsLoopbackAddr(c.RemoteIP)) {
			return exclusivityExternal
		}
	}
	return exclusivityExclusive
}

func startExclusivityWatch(ctx context.Context, record map[string]any, recordMu *sync.Mutex, tunnels *tunnelTracker, ep jobServiceEndpoint, publish func()) func() {
	port, serverPID := endpointPort(ep.URL), deref(ep.ServerPID)
	return spawnStoppable(func(stop <-chan struct{}) {
		lastTraffic, extStreak := tunnels.portTrafficCount(port), 0
		note := func(status string) bool {
			if curTraffic := tunnels.portTrafficCount(port); curTraffic != lastTraffic {
				lastTraffic, status = curTraffic, exclusivityExternal
			}
			changed, isExt := false, false
			withLock(recordMu, func() {
				prev := stringField(record, "exclusivity")
				confirmed := status
				if status == exclusivityExternal && prev != exclusivityExternal {
					extStreak++
					if extStreak < exclusivityConfirmProbes {
						confirmed = exclusivityExclusive
					}
				} else if status != exclusivityExternal {
					extStreak = 0
				}
				merged := pick(prev == exclusivityExternal || confirmed == exclusivityExternal, exclusivityExternal,
					pick((prev == "" || prev == exclusivityExclusive) && confirmed == exclusivityExclusive, exclusivityExclusive, exclusivityUnknown))
				if changed = merged != prev; changed {
					record["exclusivity"] = merged
				}
				isExt = merged == exclusivityExternal
			})
			if changed {
				callIf(publish)
			}
			return isExt
		}
		for {
			if note(probeExclusivityFn(serverPID, port)) {
				return
			}
			t := time.NewTimer(exclusivityPollInterval)
			select {
			case <-stop:
				t.Stop()
				note(exclusivityExclusive)
				return
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	})
}
