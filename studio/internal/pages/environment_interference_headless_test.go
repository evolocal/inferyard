package pages

import (
	"context"
	"testing"

	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestInterferenceIdentityAndCloseFlowHeadless(t *testing.T) {
	t.Run("managed_and_external_llama_coexist_with_owner_dialogs_and_view_services", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		const (
			managedModel  = "Managed-Qwen3-4B.gguf"
			externalModel = "External-Qwen3-8B"
		)
		managed := runningStandaloneSvc("svc-managed", managedModel, "llama.cpp", "llama-cpp", 8192, 8080)
		managed.Pid, managed.Endpoint = 501, "http://127.0.0.1:8080"
		s := readyState("overview")
		s.managedServices = []core.EngineState{managed}
		s.closeInterferenceProcessFn = func(context.Context, platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *core.ApiError) {
			return platforms.ProcessCloseResult{Status: "closed"}, nil
		}
		s.discovery = inferyard.ServiceDiscovery{Services: []inferyard.DiscoveredService{{PID: 602, ProcessName: "llama.cpp", Endpoints: []inferyard.DiscoveredEndpoint{{URL: "http://127.0.0.1:18080", Models: []string{externalModel}}}}}}
		s.device.Snapshot = t4InterferenceSnapshot(t,
			map[string]any{"name": "llama.cpp", "pids": []int{501}, "reasons": []string{"ai_runtime"}, "rss_bytes": int64(300 << 20), "closable": true, "targets": []map[string]any{{"pid": 501, "start_ticks": int64(11)}}},
			map[string]any{"name": "llama.cpp", "pids": []int{602}, "reasons": []string{"ai_runtime", "gpu_memory"}, "gpu_memory_bytes": int64(6 << 30), "rss_bytes": int64(2 << 30), "closable": true, "targets": []map[string]any{{"pid": 602, "start_ticks": int64(22)}}},
			map[string]any{"name": "Ollama", "pids": []int{703}, "reasons": []string{"ai_runtime"}, "rss_bytes": int64(300 << 20), "closable": false},
		)
		snapshot, err := parseDeviceSnapshot(s.device.Snapshot)
		if err != nil {
			t.Fatalf("parseDeviceSnapshot: %v", err)
		}
		tt := renderThemed(func() {
			defer s.bindFrameViewState()()
			s.renderProcessInterferenceNotice("test-interference", true, snapshot, deviceDetailInterferenceMaxShown, false)
			s.serviceDrawersAndDialogs()
		}, 1120, 600)
		t.Cleanup(tt.Close)
		settleFrames(tt)

		requireTexts(t, tt, tr("device.interference.title"), tr("device.interference.owner.managed"), tr("device.interference.owner.external"),
			managedModel, externalModel, ":8080", ":18080", "PID 602", "300 MiB", "Ollama", "PID 703")
		managedClose := trf("device.interference.close.stop_action", "name", managedModel+" · PID 501")
		externalClose := trf("device.interference.close.stop_action", "name", "llama.cpp ("+externalModel+") · PID 602")
		requireFind(t, tt, managedClose)
		requireFind(t, tt, externalClose)
		if countText(tt, tr("device.interference.close.stop_label")) < 2 {
			t.Fatalf("expected visible stop labels, got texts=%v", tt.Texts())
		}

		overlayClickSettle(t, tt, managedClose)
		requireTexts(t, tt, trf("device.interference.close.dialog_title", "name", managedModel), tr("device.interference.owner.managed"),
			tr("device.interference.dialog.owner"), tr("device.interference.dialog.process"), "llama.cpp", ":8080", "501", tr("device.interference.close.impact_managed"))
		requireNoTexts(t, tt, tr("device.interference.close.external_warning"))
		overlayClickSettle(t, tt, tr("common.cancel"))

		overlayClickSettle(t, tt, externalClose)
		requireTexts(t, tt, trf("device.interference.close.dialog_title", "name", "llama.cpp ("+externalModel+")"), tr("device.interference.owner.external"),
			externalModel, ":18080", "602", tr("device.interference.close.external_warning"))
		requireFind(t, tt, tr("device.interference.close.external_warning"))
		overlayClickSettle(t, tt, tr("common.cancel"))

		overlayClickSettle(t, tt, tr("device.interference.action.view_services"))
		if s.selected != "services" {
			t.Fatalf("view services button must navigate to services, selected=%q", s.selected)
		}
	})

	t.Run("remote_view_skips_local_discovery_on_pid_collision", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s := readyState("overview")
		s.discovery = inferyard.ServiceDiscovery{Services: []inferyard.DiscoveredService{{PID: 602, ProcessName: "llama.cpp", Endpoints: []inferyard.DiscoveredEndpoint{{URL: "http://127.0.0.1:18080", Models: []string{"LocalOnly"}}}}}}
		s.nodes.activeID = "node-r"
		s.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-r"}, Online: true}}
		ident := s.resolveInterferenceIdentity(interferenceProcessItem{Name: "Ollama", PIDs: []int{602}})
		if ident.kind != interferenceOwnerProcess || ident.primary != "Ollama" || ident.model != "" || ident.port != 0 {
			t.Fatalf("remote view must not bind local discovery on PID collision: %+v", ident)
		}
	})
}
