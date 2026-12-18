package desktop

import (
	"sync/atomic"
	"testing"
)

func TestTrayUpdateStatusSkipsRunOnMainForUnchangedQuantizedSnapshot(t *testing.T) {
	icon := &fakeTrayIcon{}
	var mainCalls atomic.Int32
	c := newTrayController(trayHooks{
		createTray: func(_, _ func()) (TrayIcon, error) { return icon, nil },
		runOnMain: func(fn func()) {
			mainCalls.Add(1)
			fn()
		},
	}, true)
	defer c.Close()

	baseCalls := mainCalls.Load()
	c.UpdateStatus(TrayEngineStatus{
		State:     TrayEngineRunning,
		Downloads: TrayDownloadSummary{ActiveCount: 1, PrimaryName: "model.gguf", ProgressPct: 51},
	})
	afterFirst := mainCalls.Load()
	if afterFirst != baseCalls+1 {
		t.Fatalf("expected 1 main-thread render for 51%%->50%%, got delta=%d", afterFirst-baseCalls)
	}

	// 52%, 53%, 54% all quantize to 50% and must skip runOnMain completely.
	for _, pct := range []int{52, 53, 54} {
		c.UpdateStatus(TrayEngineStatus{
			State:     TrayEngineRunning,
			Downloads: TrayDownloadSummary{ActiveCount: 1, PrimaryName: "model.gguf", ProgressPct: pct},
		})
	}
	if got := mainCalls.Load(); got != afterFirst {
		t.Fatalf("expected 0 extra main-thread calls for unchanged quantized progress, got %d", got-afterFirst)
	}

	// 55% crosses the next 5% step and must dispatch one render.
	c.UpdateStatus(TrayEngineStatus{
		State:     TrayEngineRunning,
		Downloads: TrayDownloadSummary{ActiveCount: 1, PrimaryName: "model.gguf", ProgressPct: 55},
	})
	if got := mainCalls.Load(); got != afterFirst+1 {
		t.Fatalf("expected 1 main-thread render at 55%%, got delta=%d", got-afterFirst)
	}
}
