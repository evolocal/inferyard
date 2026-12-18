package pages

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

func TestStaticEventRefreshMasksCoversAllNodeAndCleanEvents(t *testing.T) {
	nodeEvents := []string{
		"node.updated",
		"node.switched",
		"node.download.updated",
		"node.engine_updates",
		"node.job.updated",
		"node.pairing_requested",
		"node.pairing_resolved",
		"node.service.exited",
		"node.service.updated",
		"node.tunnel.updated",
		"remote_report.imported",
	}
	for _, evType := range nodeEvents {
		mask, ok := staticEventRefreshMasks[evType]
		if !ok {
			t.Errorf("event %q missing from staticEventRefreshMasks (would fall into default:)", evType)
			continue
		}
		if mask != refreshNone {
			t.Errorf("event %q mask = %v, want refreshNone", evType, mask)
		}
	}
	if mask, ok := staticEventRefreshMasks["run.cleaned"]; !ok || mask != (refreshCore|refreshHistory|refreshProgress) {
		t.Fatalf("run.cleaned mask = (%v, %v), want refreshCore|refreshHistory|refreshProgress", mask, ok)
	}
}

func TestNodeEventsPlanOnlySyncsReportsOnTerminalJobOrImport(t *testing.T) {
	nonReportEvents := []core.Event{
		{Type: "node.updated", Data: json.RawMessage(`{"node_id":"n1"}`)},
		{Type: "node.service.updated", Data: json.RawMessage(`{"node_id":"n1"}`)},
		{Type: "node.tunnel.updated", Data: json.RawMessage(`{"node_id":"n1"}`)},
		{Type: "node.download.updated", Data: json.RawMessage(`{"node_id":"n1"}`)},
		{Type: "node.job.updated", Data: json.RawMessage(`{"node_id":"n1","job_id":"j1","progress":{"done":1}}`)},
		{Type: "node.job.updated", Data: json.RawMessage(`{"node_id":"n1","job":{"state":"running"}}`)},
	}
	for _, ev := range nonReportEvents {
		syncNodes, syncReports, _, _ := nodeEventsPlan([]core.Event{ev})
		if !syncNodes || syncReports {
			t.Errorf("nodeEventsPlan(%s %s) = (syncNodes=%v, syncReports=%v), want (true, false)", ev.Type, string(ev.Data), syncNodes, syncReports)
		}
	}

	reportEvents := []core.Event{
		{Type: "node.job.updated", Data: json.RawMessage(`{"node_id":"n1","job":{"state":"done"}}`)},
		{Type: "node.job.updated", Data: json.RawMessage(`{"node_id":"n1","job":{"state":"failed"}}`)},
		{Type: "node.job.updated", Data: json.RawMessage(`{"node_id":"n1","job":{"state":"cancelled"}}`)},
		{Type: "remote_report.imported", Data: json.RawMessage(`{"node_id":"n1","report_id":"r1"}`)},
	}
	for _, ev := range reportEvents {
		syncNodes, syncReports, _, _ := nodeEventsPlan([]core.Event{ev})
		if !syncNodes || !syncReports {
			t.Errorf("nodeEventsPlan(%s %s) = (syncNodes=%v, syncReports=%v), want (true, true)", ev.Type, string(ev.Data), syncNodes, syncReports)
		}
	}
}

func TestEventsNeedRuntimeSlicePollSkipsHighFreqLocalEvents(t *testing.T) {
	skipEvents := []core.Event{
		{Type: "run.progress"},
		{Type: "run.resources"},
		{Type: "services.memory"},
		{Type: "device.memory"},
		{Type: "download.progress"},
		{Type: "chat.updated"},
		{Type: "node.download.updated"},
		{Type: "node.job.updated", Data: json.RawMessage(`{"node_id":"n1","job_id":"j1","progress":{"done":2}}`)},
	}
	if eventsNeedRuntimeSlicePoll(skipEvents) {
		t.Fatal("expected high-frequency local and progress-only events to skip pollRuntimeSliceSerialized")
	}

	pollEvents := []core.Event{
		{Type: "node.updated"},
		{Type: "node.service.updated"},
		{Type: "node.job.updated", Data: json.RawMessage(`{"node_id":"n1","job":{"state":"running"}}`)},
	}
	for _, ev := range pollEvents {
		if !eventsNeedRuntimeSlicePoll([]core.Event{ev}) {
			t.Errorf("expected %s to trigger runtime slice poll", ev.Type)
		}
	}
}

func TestHardwareSnapshotHashIgnoresMemoryAvailableJitter(t *testing.T) {
	snapA := []byte(`{"hardware":{"cpu_model":"Apple M3 Max","memory_total_bytes":68719476736,"memory_available_bytes":31000000000},"host_memory_captured_at":"2026-12-18T00:00:01Z"}`)
	snapB := []byte(`{"hardware":{"cpu_model":"Apple M3 Max","memory_total_bytes":68719476736,"memory_available_bytes":29500000000},"host_memory_captured_at":"2026-12-18T00:00:05Z"}`)
	snapChanged := []byte(`{"hardware":{"cpu_model":"Apple M3 Max","memory_total_bytes":137438953472,"memory_available_bytes":29500000000}}`)

	hA := hardwareSnapshotHash(snapA, "fp1")
	hB := hardwareSnapshotHash(snapB, "fp1")
	hC := hardwareSnapshotHash(snapChanged, "fp1")
	if hA != hB {
		t.Fatalf("expected memory_available_bytes jitter to keep hwHash stable: %q != %q", hA, hB)
	}
	if hA == hC {
		t.Fatalf("expected total memory change to invalidate hwHash: %q == %q", hA, hC)
	}
}

func TestShouldVerifyEnginesEnforcesCooldownEvenWhenFull(t *testing.T) {
	s := &viewState{}
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	if !s.shouldVerifyEngines(true, true, t0) {
		t.Fatal("expected initial verify to be allowed")
	}
	if s.shouldVerifyEngines(true, true, t0.Add(2*time.Second)) {
		t.Fatal("expected full=true within 5s cooldown to be throttled")
	}
	if !s.shouldVerifyEngines(true, true, t0.Add(6*time.Second)) {
		t.Fatal("expected verify after 5s cooldown to be allowed")
	}
}

func TestPageScrollBoundsAndWindowHiddenCatchUpAndDiscoveryScope(t *testing.T) {
	s := &viewState{}
	// 1. Fixed scroll keys stay pinned while dynamic keys cap at maxDynamicPageScrolls.
	_ = s.touchPageScroll("overview")
	for i := range maxDynamicPageScrolls + 20 {
		_ = s.touchPageScroll(fmt.Sprintf("reports/detail-%d", i))
	}
	if _, ok := s.scrolls["overview"]; !ok {
		t.Fatal("expected fixed scroll key overview to remain pinned")
	}
	if dyn := len(s.scrollOrder); dyn > maxDynamicPageScrolls {
		t.Fatalf("expected dynamic scroll keys <= %d, got %d", maxDynamicPageScrolls, dyn)
	}

	// 2. Hidden window records pending catch-up mask & chatDirty without refreshing.
	s.windowHidden.Store(true)
	s.recordHiddenWake([]core.Event{
		{Type: "chat.updated"},
		{Type: "report.created"},
	}, false)
	mask, chatDirty, dirty := s.takeHiddenPending()
	if !dirty || !chatDirty || mask&refreshReports == 0 {
		t.Fatalf("takeHiddenPending = (mask=%v, chatDirty=%v, dirty=%v), want reports+chat+dirty", mask, chatDirty, dirty)
	}

	// 3. Discovery skips overview and runs only for services/benchmarks/chat.
	for _, p := range []string{"overview", "models", "engines", "reports", "settings"} {
		s.selected = p
		if s.pageNeedsDiscovery() {
			t.Errorf("pageNeedsDiscovery(%q) = true, want false", p)
		}
	}
	for _, p := range []string{"services", "benchmarks", "chat"} {
		s.selected = p
		if !s.pageNeedsDiscovery() {
			t.Errorf("pageNeedsDiscovery(%q) = false, want true", p)
		}
	}
}
