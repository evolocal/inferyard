package pages

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestServicesHeadlessMultiCardsUsageProbeAndDiscovery(t *testing.T) {
	var fail503 atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail503.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("service unavailable"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": "OK"}}},
		})
	}))
	defer srv.Close()

	parsedURL, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	srvPort, err := strconv.Atoi(parsedURL.Port())
	if err != nil {
		t.Fatal(err)
	}

	const eng = "llama.cpp · Metal"
	s := newRegistryState("services",
		[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}},
		[]core.ModelAsset{
			{Name: "Preview-Model-Q4.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), Path: "/models/q4.gguf"},
			{Name: "Preview-Small.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), Path: "/models/small.gguf"},
		},
	)
	s.ctx = t.Context()
	updates := make(chan func(), 16)
	s.updateWindow = func(fn func()) { updates <- fn }

	svc1 := core.EngineState{
		ServiceID: core.ServiceIDFor("Preview-Model-Q4.gguf", eng), State: "running", Origin: core.EngineOriginStandalone, Adopted: true,
		Family: "llama-cpp", Adapter: "prism_llama_server_v1", Executable: "llama-server", EngineName: eng,
		ModelName: "Preview-Model-Q4.gguf", Model: "Preview-Model-Q4.gguf", ModelKind: "gguf", Port: 8080, RequestedPort: 8080, LANAccess: true,
		EstimatedMemoryGB: 5.9, RuntimeMemoryGB: ptr(6.1), ContextSize: 32768, Pid: 42001, Endpoint: "http://0.0.0.0:8080",
	}
	svc2 := core.EngineState{
		ServiceID: core.ServiceIDFor("Preview-Small.gguf", eng), State: "running", Origin: core.EngineOriginStandalone,
		Family: "llama-cpp", Adapter: "prism_llama_server_v1", Executable: "llama-server", EngineName: eng,
		ModelName: "Preview-Small.gguf", Model: "Preview-Small.gguf", ModelKind: "gguf", Port: srvPort,
		EstimatedMemoryGB: 2.6, ContextSize: 8192, Pid: 42002, Endpoint: srv.URL,
	}
	s.managedServices, s.engineState, s.discoveryLoaded = []core.EngineState{svc1, svc2}, svc1, true
	s.discovery = inferyard.ServiceDiscovery{Status: "complete", Services: []inferyard.DiscoveredService{{
		PID: 51802, ProcessName: "ollama",
		Endpoints: []inferyard.DiscoveredEndpoint{{URL: "http://127.0.0.1:11434", Models: []string{"qwen3:8b-q4_K_M", "nomic-embed-text"}}},
	}}}

	tt := renderThemed(s.view, 1240, 2200)
	if len(s.activeManagedServices()) != 2 {
		t.Fatalf("expected 2 active managed services, got %d", len(s.activeManagedServices()))
	}
	requireTexts(t, tt,
		"Preview-Model-Q4.gguf", "Preview-Small.gguf",
		l10n.TR("services.card.badge.adopted"), l10n.TR("services.card.badge.lan"),
		"ollama", "PID 51802 · http://127.0.0.1:11434",
	)
	lanCopyBtn := l10n.TR("services.card.copy_endpoint") + " · " + l10n.TRf("services.card.lan_listen", "addr", "0.0.0.0:8080")
	click(t, tt, lanCopyBtn)
	tt.Frame()
	if !strings.Contains(tt.Clipboard(), ":8080") {
		t.Fatalf("expected LAN endpoint copied to clipboard, got %q", tt.Clipboard())
	}

	// Sidebar multi-service popover displays both running ports.
	click(t, tt, l10n.TRf("sidebar.status.services_running_count", "count", 2))
	tt.Frame()
	settleMotion(tt)
	if !s.sidebarServiceOpen || !tt.HasText(":8080") || !tt.HasText(fmt.Sprintf(":%d", srvPort)) {
		t.Fatalf("expected sidebar multi-service popover with :8080 and :%d", srvPort)
	}
	s.sidebarServiceOpen = false
	s.notify()
	tt.Frame()

	// Usage drawer for Preview-Small.gguf: Python snippet copy + real HTTP 200 & 503 connectivity probes.
	click(t, tt, "Preview-Small.gguf")
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("common.more")+" · Preview-Small.gguf")
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("common.usage_examples"))
	tt.Frame()
	settleMotion(tt)
	if !s.serviceUsage.open || s.serviceUsage.baseURL != srv.URL+"/v1" {
		t.Fatalf("expected usage drawer for Preview-Small.gguf (%s/v1), got %+v", srv.URL, s.serviceUsage)
	}
	click(t, tt, l10n.TR("services.usage.tab.python"))
	tt.Frame()
	requireTexts(t, tt, "from openai import OpenAI")
	click(t, tt, l10n.TR("services.usage.copy_code"))
	tt.Frame()
	if !strings.Contains(tt.Clipboard(), "from openai import OpenAI") {
		t.Fatalf("expected Python usage snippet copied, got %q", tt.Clipboard())
	}

	click(t, tt, l10n.TR("services.usage.test.action"))
	drainNodeUpdates(t, updates, "HTTP 200 connectivity probe", func() bool { return !s.serviceUsage.testing && s.serviceUsage.testResult != nil })
	tt.Frame()
	if !s.serviceUsage.testResult.OK || s.serviceUsage.testResult.StatusCode != 200 || s.serviceUsage.testResult.Reply != "OK" {
		t.Fatalf("expected 200 OK endpoint probe result, got %+v", s.serviceUsage.testResult)
	}
	requireTexts(t, tt, l10n.TRf("services.usage.test.ok", "code", "200", "ms", strconv.FormatInt(s.serviceUsage.testResult.LatencyMs, 10)))

	fail503.Store(true)
	click(t, tt, l10n.TR("services.usage.test.action"))
	drainNodeUpdates(t, updates, "HTTP 503 connectivity probe", func() bool {
		return !s.serviceUsage.testing && s.serviceUsage.testResult != nil && !s.serviceUsage.testResult.OK
	})
	tt.Frame()
	if s.serviceUsage.testResult.StatusCode != 503 || !tt.HasText("service unavailable") {
		t.Fatalf("expected 503 failed endpoint probe result, got %+v", s.serviceUsage.testResult)
	}
	s.serviceUsage.open = false
	s.notify()
	tt.Frame()
	settleMotion(tt)

	// Discovered Ollama usage drawer.
	click(t, tt, l10n.TR("common.usage_examples"))
	tt.Frame()
	settleMotion(tt)
	if !s.serviceUsage.open || s.serviceUsage.baseURL != "http://127.0.0.1:11434/v1" || s.serviceUsage.model != "qwen3:8b-q4_K_M" {
		t.Fatalf("unexpected discovered Ollama usage drawer: %+v", s.serviceUsage)
	}
	s.serviceUsage.open = false
	s.notify()
	tt.Frame()
	settleMotion(tt)

	// Stop confirmation modal opens and confirms cleanly.
	click(t, tt, l10n.TR("common.stop")+" · Preview-Small.gguf")
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt, l10n.TR("services.card.stop_confirm_action"))
	click(t, tt, l10n.TR("services.card.stop_confirm_action"))
	tt.Frame()
	if s.pendingDestructive.kind != "" {
		t.Fatalf("expected stop confirmation dialog dismissed after confirm, got %+v", s.pendingDestructive)
	}
}

func TestServicesHeadlessExitedOOMAndOrphanRecovery(t *testing.T) {
	const eng, model = "llama.cpp · Metal", "Qwen3-14B-Q4.gguf"
	s := newRegistryState("services",
		[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}},
		[]core.ModelAsset{{Name: model, Format: "gguf", Available: true, SizeBytes: ptr(int64(8 << 30)), ContextLength: ptr(int64(65536)), Path: "/models/qwen.gguf"}},
	)
	s.engine, s.model = eng, model
	s.syncExitedNotices([]core.ServiceExitNotice{{
		ID: "exit-oom-1", ServiceID: core.ServiceIDFor(model, eng), Model: model, Engine: eng,
		Port: 8080, ContextSize: 32768, GPULayers: ptr(-1), LogPath: "/tmp/standalone.log",
		DetectedAt: time.Now().UTC().Format(time.RFC3339), ExitCode: ptr(137), WhileAway: true, Hint: core.ExitHintOOM,
		LogTail: []string{"llama_new_context_with_model: kv_size = 32768", "ggml_metal_buffer_init: failed to allocate buffer (out of memory)"},
	}})

	tt := renderThemed(s.view, 1200, 2200)
	requireTexts(t, tt,
		l10n.TR("services.exited.title"), l10n.TR("services.exited.while_away_badge"),
		l10n.TR("core.service.exit_hint.oom"), "ggml_metal_buffer_init: failed to allocate buffer (out of memory)",
	)
	click(t, tt, l10n.TR("services.exited.action.adjust_params"))
	tt.Frame()
	settleMotion(tt)
	if !s.serviceParams.open || s.serviceParams.mode != serviceParamsModePreset || s.serviceParams.contextPreset != "32768" {
		t.Fatalf("adjust_params did not populate preset drawer: %+v", s.serviceParams)
	}
	click(t, tt, l10n.TR("common.cancel"))
	tt.Frame()
	settleMotion(tt)

	// restart_same dispatches standalone launch attempt with same model & 32768 context.
	click(t, tt, l10n.TR("services.exited.action.restart_same"))
	tt.Frame()
	if s.standalone.lastModel != model || s.standalone.lastParams[model].context != 32768 {
		t.Fatalf("restart_same did not record expected launch params: lastModel=%q params=%+v", s.standalone.lastModel, s.standalone.lastParams)
	}
	click(t, tt, l10n.TR("services.exited.action.dismiss"))
	tt.Frame()
	if len(s.effectiveExitedNotices()) != 0 {
		t.Fatalf("dismiss did not clear exit notice: %+v", s.effectiveExitedNotices())
	}

	// Orphaned service banner + stop confirmation dialog.
	orphan := core.EngineState{
		ServiceID: core.ServiceIDFor(model, eng), State: "orphaned", Origin: core.EngineOriginStandalone,
		Family: "llama-cpp", EngineName: eng, ModelName: model, Model: model, Port: 8080, Pid: 41990,
		Endpoint: "http://127.0.0.1:8080",
		Error:    &core.ApiError{Code: "service_identity_unreadable", Message: l10n.TR("engine.notice.orphan_unconfirmed")},
	}
	s.managedServices, s.engineState = []core.EngineState{orphan}, orphan
	s.notify()
	tt.Frame()
	requireTexts(t, tt, l10n.TR("services.orphan.title"))
	click(t, tt, l10n.TR("engine.orphan.stop"))
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt, l10n.TR("engine.orphan.stop_confirm"))
	click(t, tt, l10n.TR("engine.orphan.stop_confirm"))
	tt.Frame()
	if s.pendingDestructive.kind != "" {
		t.Fatalf("expected orphan stop confirmation cleared after confirm, got %+v", s.pendingDestructive)
	}
}
