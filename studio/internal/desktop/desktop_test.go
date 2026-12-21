package desktop

import (
	"bytes"
	"encoding/json"
	"image/png"
	"strings"
	"testing"
	"unicode/utf8"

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

func TestDesktopNotifications(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	suppressed := []core.Event{
		mustEvent(t, "report.created", map[string]any{"source": core.ReportEventSourceSweep, "report": map[string]any{"report_id": "r1"}}),
		mustEvent(t, "report.created", map[string]any{"source": core.ReportEventSourceManual, "report": map[string]any{"report_id": "r2"}}),
		mustEvent(t, "run.state", map[string]any{"task": map[string]any{"state": "done", "sweep_id": "sw-1"}}),
		mustEvent(t, "run.state", map[string]any{"task": map[string]any{"state": "done", "auto_report": true, "bundle": "core"}}),
		mustEvent(t, "run.state", map[string]any{"task": map[string]any{"state": "cancelled"}}),
		mustEvent(t, "sweep.updated", map[string]any{"state": core.SweepStateRunning}),
		mustEvent(t, "sweep.updated", map[string]any{"state": core.SweepStateCancelled}),
		mustEvent(t, "download.state", map[string]any{"task": map[string]any{"kind": "model", "state": "cancelled"}}),
		mustEvent(t, "engine.state", map[string]any{"engine": map[string]any{"state": "failed", "sweep_id": "sw-1"}}),
	}
	for i, ev := range suppressed {
		if msg, ok := messageFor(ev); ok {
			t.Fatalf("suppressed[%d] (%s): unexpected notification %+v", i, ev.Type, msg)
		}
	}

	incomplete := "incomplete"
	expected := []struct {
		ev       core.Event
		titleSub string
		bodySub  string
	}{
		{mustEvent(t, "report.created", map[string]any{"source": core.ReportEventSourceBenchmark, "report": map[string]any{"report_id": "rep-9"}}), "", "rep-9"},
		{mustEvent(t, "run.state", map[string]any{"task": map[string]any{"state": "failed", "auto_report": true, "bundle": "core"}}), "core", ""},
		{mustEvent(t, "run.state", map[string]any{"task": map[string]any{"state": "done", "auto_report": true, "bundle": "core", "exit": core.RunExit{ExitCode: 3, Completeness: &incomplete}}}), l10n.TRf("desktop.notif.run.failed.title", "name", l10n.TRf("desktop.notif.run.name_bundle", "bundle", "core")), ""},
		{mustEvent(t, "sweep.updated", map[string]any{"state": core.SweepStateCompleted, "label": "Qwen3-8B"}), "", "Qwen3-8B"},
		{mustEvent(t, "sweep.updated", map[string]any{"state": core.SweepStateInterrupted, "label": "Qwen3-8B"}), l10n.TR("desktop.notif.sweep.interrupted.title"), ""},
		{mustEvent(t, "download.state", map[string]any{"task": map[string]any{"kind": "engine_update", "state": "done", "display_name": "mlx-lm"}}), l10n.TR("notif.engine_update.done.title"), "mlx-lm"},
		{mustEvent(t, "download.state", map[string]any{"task": map[string]any{"kind": "engine_install", "state": "done", "out_name": "omlx"}}), l10n.TR("desktop.notif.download.kind_engine"), "omlx"},
		{mustEvent(t, "engine.state", map[string]any{"engine": map[string]any{"state": "orphaned", "sweep_id": "sw-1"}}), l10n.TR("desktop.notif.engine.orphaned.title"), ""},
	}
	for i, tc := range expected {
		msg, ok := messageFor(tc.ev)
		if !ok || (tc.titleSub != "" && !strings.Contains(msg.Title, tc.titleSub)) || (tc.bodySub != "" && !strings.Contains(msg.Body, tc.bodySub)) {
			t.Fatalf("expected[%d]: got ok=%v msg=%+v", i, ok, msg)
		}
	}
}

func TestProjectTrayServicesAndProgress(t *testing.T) {
	services := []core.EngineState{
		{ServiceID: "s1", ModelName: "Qwen3-8B", EngineName: "llama.cpp", Family: "llama-cpp", State: "running", Port: 8081, Endpoint: "http://0.0.0.0:8081", LANAccess: true},
		{ServiceID: "s2", ModelName: "SmolLM2", EngineName: "mlx-lm", Family: "mlx-lm", State: "running", Port: 8082, Endpoint: "http://127.0.0.1:8082"},
		{ServiceID: "s3", ModelName: "Qwen3-4B", EngineName: "oMLX", Family: "omlx", State: "running", Port: 8000, Endpoint: "http://0.0.0.0:8000", LANAccess: true},
	}
	st := projectServices(core.EngineState{}, services, 0)
	if len(st.Services) != 3 || st.ActiveCount != 3 || st.State != "running" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.Services[0].CopyEndpoint != "http://0.0.0.0:8081" || st.Services[0].WebUIURL != "http://127.0.0.1:8081" || !st.Services[0].CanStop {
		t.Fatalf("unexpected llama projection: %+v", st.Services[0])
	}
	if st.Services[1].WebUIURL != "" || st.Services[2].WebUIURL != "http://127.0.0.1:8000/admin" {
		t.Fatalf("unexpected mlx/omlx WebUIURLs: %+v", st.Services)
	}
	for _, svc := range projectServices(core.EngineState{}, services, 1).Services {
		if svc.CanStop {
			t.Fatalf("expected CanStop=false during active benchmark: %+v", svc)
		}
	}
	total := int64(100)
	active, pct, name := projectDownloads([]core.DownloadTask{{State: "downloading", DisplayName: "qwen.gguf", DownloadedBytes: 53, TotalBytes: &total}})
	if active != 1 || pct != 50 || name != "qwen.gguf" {
		t.Fatalf("unexpected download projection: active=%d pct=%d name=%q", active, pct, name)
	}
	if quantizeProgress(51) != 50 || quantizeProgress(54) != 50 || quantizeProgress(55) != 55 || quantizeProgress(-1) != -1 {
		t.Fatal("quantizeProgress mismatch")
	}
}

func TestTrayIconsFormattingAndMenu(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	for _, tc := range []struct {
		st       traySnapshot
		wantTmpl bool
	}{
		{traySnapshot{State: "idle"}, true},
		{traySnapshot{State: "running", ActiveCount: 1}, false},
		{traySnapshot{State: "starting", ActiveCount: 1}, false},
		{traySnapshot{State: "failed", ExitedCount: 1}, false},
		{traySnapshot{DownloadsActive: 1}, false},
	} {
		data, tmpl := trayIconForStatus(tc.st, true)
		if tmpl != tc.wantTmpl {
			t.Fatalf("state=%s tmpl=%v want %v", tc.st.State, tmpl, tc.wantTmpl)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil || img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
			t.Fatalf("invalid tray PNG for %s: err=%v bounds=%v", tc.st.State, err, img)
		}
	}

	long := strings.Repeat("中文模型Qwen3-235B🚀", 12)
	trunc := trayMiddleTruncate(long, trayMenuMaxRunes)
	if !utf8.ValidString(trunc) || len([]rune(trunc)) > trayMenuMaxRunes || !strings.Contains(trunc, "…") {
		t.Fatalf("bad truncation: %q", trunc)
	}
	if got := trayMiddleTruncate("short-model", trayMenuMaxRunes); got != "short-model" {
		t.Fatalf("unexpected short truncation: %q", got)
	}

	status := traySnapshot{
		State: "running", ActiveCount: 1, ExitedCount: 2,
		Services:        []trayServiceItem{{ServiceID: "s1", ModelName: long, EngineName: "llama.cpp", State: "running", Port: 8080, CopyEndpoint: "http://127.0.0.1:8080"}},
		DownloadsActive: 1, DownloadsProgress: 50, DownloadPrimaryName: long,
		BenchRunning: 1, BenchQueued: 2,
		Tunnels: []trayTunnelItem{{TunnelID: "t1", NodeName: "gpu-box", ModelName: long, LocalURL: "http://127.0.0.1:19090"}},
	}
	tip := trayToolTip(status)
	if !utf8.ValidString(tip) || trayUTF16Len(tip) > 127 {
		t.Fatalf("tooltip invalid or too long (%d UTF-16): %q", trayUTF16Len(tip), tip)
	}
	if buildTrayMenu(status, nil, TrayBridgeOptions{OnNavigate: func(string) {}}, func() {}, func() {}) == nil ||
		buildTrayMenu(traySnapshot{State: "idle"}, nil, TrayBridgeOptions{}, nil, nil) == nil {
		t.Fatal("buildTrayMenu returned nil")
	}
}
