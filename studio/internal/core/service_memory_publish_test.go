package core

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestMaybeSampleRuntimeMemoryThresholdAndPresenceTransitions(t *testing.T) {
	ws := t.TempDir()
	s := newTestService(t, Options{SettingsPath: filepath.Join(ws, "settings.json")})
	prevSampler := sampleProcessTreeRSSFunc
	t.Cleanup(func() { sampleProcessTreeRSSFunc = prevSampler })

	var nextSample *float64
	sampleProcessTreeRSSFunc = func([]int) *float64 { return nextSample }

	entry := &engineEntry{
		state: EngineState{
			ServiceID: "svc-mem",
			State:     "running",
			Pid:       4242,
		},
	}
	s.mu.Lock()
	s.services = map[string]*engineEntry{"svc-mem": entry}
	s.mu.Unlock()
	t.Cleanup(func() {
		s.mu.Lock()
		delete(s.services, "svc-mem")
		s.mu.Unlock()
	})

	_, off, cursor := s.Bus.Subscribe()
	defer off()

	drainMemEvents := func() int {
		events, _, next := s.Bus.After(cursor)
		cursor = next
		n := 0
		for _, ev := range events {
			if ev.Type == "services.memory" {
				n++
			}
		}
		return n
	}

	var last time.Time

	// 1. nil -> non-nil always publishes.
	v0 := 4.00
	nextSample = &v0
	s.maybeSampleRuntimeMemory(entry, &last, true)
	if got := drainMemEvents(); got != 1 {
		t.Fatalf("nil -> non-nil published %d events, want 1", got)
	}
	if entry.state.RuntimeMemoryGB == nil || *entry.state.RuntimeMemoryGB != 4.00 {
		t.Fatalf("expected RuntimeMemoryGB=4.00, got %v", entry.state.RuntimeMemoryGB)
	}

	// 2. Small jitter (< 16 MiB = 0.015625 GiB) must NOT publish.
	vJitter := 4.01
	nextSample = &vJitter
	s.maybeSampleRuntimeMemory(entry, &last, true)
	if got := drainMemEvents(); got != 0 {
		t.Fatalf("0.01 GiB jitter published %d events, want 0", got)
	}
	if *entry.state.RuntimeMemoryGB != 4.00 {
		t.Fatalf("suppressed jitter should keep baseline 4.00, got %v", *entry.state.RuntimeMemoryGB)
	}

	// 3. Delta >= 16 MiB (0.02 GiB) MUST publish.
	vBig := 4.02
	nextSample = &vBig
	s.maybeSampleRuntimeMemory(entry, &last, true)
	if got := drainMemEvents(); got != 1 {
		t.Fatalf("0.02 GiB delta published %d events, want 1", got)
	}
	if *entry.state.RuntimeMemoryGB != 4.02 {
		t.Fatalf("expected RuntimeMemoryGB=4.02, got %v", *entry.state.RuntimeMemoryGB)
	}

	// 4. non-nil -> nil transition always publishes.
	nextSample = nil
	s.maybeSampleRuntimeMemory(entry, &last, true)
	if got := drainMemEvents(); got != 1 {
		t.Fatalf("non-nil -> nil published %d events, want 1", got)
	}
	if entry.state.RuntimeMemoryGB != nil {
		t.Fatalf("expected RuntimeMemoryGB=nil, got %v", *entry.state.RuntimeMemoryGB)
	}

	// 5. nil -> nil does NOT publish.
	s.maybeSampleRuntimeMemory(entry, &last, true)
	if got := drainMemEvents(); got != 0 {
		t.Fatalf("nil -> nil published %d events, want 0", got)
	}
}

func TestEventBusCoalescesDownloadProgress(t *testing.T) {
	bus := NewEventBus()
	_, off, cursor := bus.Subscribe()
	defer off()

	_ = bus.Publish("download.state", map[string]any{"task": map[string]any{"task_id": "dl-1", "state": "downloading"}})
	for i := range 2500 {
		_ = bus.Publish("download.progress", map[string]any{"task_id": "dl-1", "downloaded_bytes": i + 1})
	}
	_ = bus.Publish("download.state", map[string]any{"task": map[string]any{"task_id": "dl-1", "state": "done"}})

	events, reset, _ := bus.After(cursor)
	if reset {
		t.Fatal("expected coalesced download.progress events not to trigger replay reset")
	}
	var stateCount, progressCount, lastBytes int
	for _, ev := range events {
		switch ev.Type {
		case "download.state":
			stateCount++
		case "download.progress":
			progressCount++
			var p struct {
				DownloadedBytes int `json:"downloaded_bytes"`
			}
			_ = json.Unmarshal(ev.Data, &p)
			lastBytes = p.DownloadedBytes
		}
	}
	if stateCount != 2 || progressCount != 1 || lastBytes != 2500 {
		t.Fatalf("got state=%d progress=%d lastBytes=%d, want 2/1/2500", stateCount, progressCount, lastBytes)
	}
}
