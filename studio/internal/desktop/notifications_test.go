package desktop

import (
	"encoding/json"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func mustEvent(t *testing.T, typ string, payload any) core.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal %s: %v", typ, err)
	}
	return core.Event{Type: typ, Data: raw}
}

func TestDesktopNotificationFiltersNoisyEvents(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	suppressed := []struct {
		name  string
		event core.Event
	}{
		{
			name:  "sweep internal report",
			event: mustEvent(t, "report.created", map[string]any{"source": core.ReportEventSourceSweep, "report": map[string]any{"report_id": "rep-1"}}),
		},
		{
			name:  "manual report",
			event: mustEvent(t, "report.created", map[string]any{"source": core.ReportEventSourceManual, "report": map[string]any{"report_id": "rep-2"}}),
		},
		{
			name:  "sweep child run done",
			event: mustEvent(t, "run.state", map[string]any{"task": map[string]any{"task_id": "t1", "state": "done", "sweep_id": "sw-1"}}),
		},
		{
			name:  "sweep child run failed",
			event: mustEvent(t, "run.state", map[string]any{"task": map[string]any{"task_id": "t2", "state": "failed", "sweep_id": "sw-1"}}),
		},
		{
			name:  "auto report bundle done",
			event: mustEvent(t, "run.state", map[string]any{"task": map[string]any{"task_id": "t3", "state": "done", "auto_report": true, "bundle": "core"}}),
		},
		{
			name:  "cancelled run",
			event: mustEvent(t, "run.state", map[string]any{"task": map[string]any{"task_id": "t4", "state": "cancelled"}}),
		},
		{
			name:  "cancelled sweep",
			event: mustEvent(t, "sweep.updated", map[string]any{"id": "sw-1", "state": core.SweepStateCancelled}),
		},
		{
			name:  "running sweep",
			event: mustEvent(t, "sweep.updated", map[string]any{"id": "sw-1", "state": core.SweepStateRunning}),
		},
		{
			name:  "cancelled model download",
			event: mustEvent(t, "download.state", map[string]any{"task": map[string]any{"kind": "model", "state": "cancelled", "out_name": "qwen.gguf"}}),
		},
		{
			name:  "cancelled polystrata install",
			event: mustEvent(t, "download.state", map[string]any{"task": map[string]any{"kind": "polystrata", "state": "cancelled", "display_name": "PolyStrata"}}),
		},
		{
			name:  "sweep sub-service engine failure",
			event: mustEvent(t, "engine.state", map[string]any{"engine": map[string]any{"state": "failed", "sweep_id": "sw-1"}}),
		},
	}

	for _, tc := range suppressed {
		if msg, ok := messageFor(tc.event); ok {
			t.Fatalf("%s: expected no OS notification, got %+v", tc.name, msg)
		}
	}
}

func TestDesktopNotificationClassifiesSweepAndEngineDownloads(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	if msg, ok := messageFor(mustEvent(t, "report.created", map[string]any{
		"source": core.ReportEventSourceBenchmark,
		"report": map[string]any{"report_id": "rep-9"},
	})); !ok || !strings.Contains(msg.Body, "rep-9") {
		t.Fatalf("expected benchmark report notification, got ok=%v msg=%+v", ok, msg)
	}

	if msg, ok := messageFor(mustEvent(t, "run.state", map[string]any{
		"task": map[string]any{"task_id": "t1", "state": "failed", "auto_report": true, "bundle": "core"},
	})); !ok || !strings.Contains(msg.Title, "core") {
		t.Fatalf("expected failed auto_report run to notify immediately, got ok=%v msg=%+v", ok, msg)
	}

	if msg, ok := messageFor(mustEvent(t, "sweep.updated", map[string]any{
		"id": "sw-2", "state": core.SweepStateCompleted, "label": "Qwen3-8B",
	})); !ok || !strings.Contains(msg.Body, "Qwen3-8B") {
		t.Fatalf("expected completed sweep summary notification, got ok=%v msg=%+v", ok, msg)
	}

	if msg, ok := messageFor(mustEvent(t, "sweep.updated", map[string]any{
		"id": "sw-3", "state": core.SweepStateInterrupted, "label": "Qwen3-8B",
	})); !ok || msg.Title != l10n.TR("desktop.notif.sweep.interrupted.title") {
		t.Fatalf("expected interrupted sweep notification, got ok=%v msg=%+v", ok, msg)
	}

	if msg, ok := messageFor(mustEvent(t, "download.state", map[string]any{
		"task": map[string]any{"kind": "engine_update", "state": "done", "display_name": "mlx-lm"},
	})); !ok || msg.Title != l10n.TR("notif.engine_update.done.title") {
		t.Fatalf("expected engine_update to use engine update copy rather than model download, got ok=%v msg=%+v", ok, msg)
	}

	if msg, ok := messageFor(mustEvent(t, "download.state", map[string]any{
		"task": map[string]any{"kind": "engine_install", "state": "done", "out_name": "omlx"},
	})); !ok || !strings.Contains(msg.Title, l10n.TR("desktop.notif.download.kind_engine")) {
		t.Fatalf("expected engine_install to classify as engine, got ok=%v msg=%+v", ok, msg)
	}

	incomplete := "incomplete"
	if msg, ok := messageFor(mustEvent(t, "run.state", map[string]any{
		"task": map[string]any{
			"task_id": "t-inc", "state": "done", "auto_report": true, "bundle": "core",
			"exit": core.RunExit{ExitCode: 3, Completeness: &incomplete},
		},
	})); !ok || msg.Title != l10n.TRf("desktop.notif.run.failed.title", "name", l10n.TRf("desktop.notif.run.name_bundle", "bundle", "core")) {
		t.Fatalf("expected incomplete auto_report run to notify as failure, got ok=%v msg=%+v", ok, msg)
	}

	if msg, ok := messageFor(mustEvent(t, "engine.state", map[string]any{
		"engine": map[string]any{"state": "orphaned", "sweep_id": "sw-1"},
	})); !ok || msg.Title != l10n.TR("desktop.notif.engine.orphaned.title") {
		t.Fatalf("expected sweep orphaned engine to still notify, got ok=%v msg=%+v", ok, msg)
	}
}
