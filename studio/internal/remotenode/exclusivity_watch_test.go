package remotenode

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTunnelTrackerPortTrafficCount(t *testing.T) {
	var nilTracker *tunnelTracker
	nilTracker.recordPortTraffic(8080, 10)
	if got := nilTracker.portTrafficCount(8080); got != 0 {
		t.Fatalf("nil tracker traffic=%d want 0", got)
	}
	tracker := &tunnelTracker{portActive: map[int]int{8080: 1}, portOpened: map[int]int{8080: 1}}
	if got := tracker.portTrafficCount(8080); got != 0 {
		t.Fatalf("idle tunnel traffic=%d want 0", got)
	}
	tracker.recordPortTraffic(8080, 128)
	tracker.recordPortTraffic(8080, 0)
	tracker.recordPortTraffic(8080, 64)
	if got := tracker.portTrafficCount(8080); got != 192 {
		t.Fatalf("traffic=%d want 192", got)
	}
}

func TestExclusivityWatchIgnoresIdleOpenTunnel(t *testing.T) {
	origProbe, origInterval := probeExclusivityFn, exclusivityPollInterval
	t.Cleanup(func() { probeExclusivityFn, exclusivityPollInterval = origProbe, origInterval })
	exclusivityPollInterval = 5 * time.Millisecond
	var polls atomic.Int32
	probeExclusivityFn = func(int, int) string {
		polls.Add(1)
		return exclusivityExclusive
	}
	const port, serverPID = 18080, 4242
	tunnels := &tunnelTracker{portActive: map[int]int{port: 1}, portOpened: map[int]int{port: 1}}
	record := map[string]any{}
	var mu sync.Mutex
	pid := serverPID
	stop := startExclusivityWatch(context.Background(), record, &mu, tunnels, jobServiceEndpoint{URL: "http://127.0.0.1:18080", ServerPID: &pid}, func() {})
	deadline := time.Now().Add(time.Second)
	for polls.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	withLock(&mu, func() {
		if got := stringField(record, "exclusivity"); got != exclusivityExclusive {
			t.Fatalf("exclusivity=%q want %q with idle open tunnel", got, exclusivityExclusive)
		}
	})
	if polls.Load() < 3 {
		t.Fatalf("polls=%d want >=3", polls.Load())
	}
}

func TestExclusivityWatchLatchesAfterConsecutiveTunnelTraffic(t *testing.T) {
	origProbe, origInterval := probeExclusivityFn, exclusivityPollInterval
	t.Cleanup(func() { probeExclusivityFn, exclusivityPollInterval = origProbe, origInterval })
	exclusivityPollInterval = 5 * time.Millisecond
	const port, serverPID = 18081, 4343
	tunnels := &tunnelTracker{portActive: map[int]int{port: 1}, portOpened: map[int]int{port: 1}}
	var polls atomic.Int32
	probeExclusivityFn = func(int, int) string {
		if n := polls.Add(1); n == 1 || n >= 3 {
			tunnels.recordPortTraffic(port, 32)
		}
		return exclusivityExclusive
	}
	record := map[string]any{}
	var mu sync.Mutex
	pid := serverPID
	changed := make(chan string, 8)
	stop := startExclusivityWatch(context.Background(), record, &mu, tunnels, jobServiceEndpoint{URL: "http://127.0.0.1:18081", ServerPID: &pid}, func() {
		withLock(&mu, func() { changed <- stringField(record, "exclusivity") })
	})
	defer stop()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case st := <-changed:
			if st == exclusivityExternal {
				if got := polls.Load(); got < 4 {
					t.Fatalf("latched external after %d polls, want >=4 (two consecutive hits required)", got)
				}
				return
			}
		case <-deadline:
			t.Fatalf("watch did not latch external after %d polls", polls.Load())
		}
	}
}
