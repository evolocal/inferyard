package pages

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func testDeviceSnapshotWithInterference(t *testing.T, processes []map[string]any, total int, truncated bool) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"kind": "device_preflight.v1",
		"hardware": map[string]any{
			"platform":               "Darwin",
			"architecture":           "arm64",
			"apple_silicon":          true,
			"cpu_model":              "Apple M4",
			"logical_cpus":           10,
			"memory_total_bytes":     int64(16 << 30),
			"memory_available_bytes": int64(4 << 30),
			"disk_free_bytes":        int64(100 << 30),
			"ac_online":              true,
			"gpu": map[string]any{
				"status": "available",
				"devices": []map[string]any{{
					"name":            "Apple M4",
					"memory_kind":     "shared_host",
					"metal_supported": true,
				}},
			},
		},
		"process_interference": map[string]any{
			"status":        "ok",
			"total_matched": total,
			"truncated":     truncated,
			"processes":     processes,
		},
		"models":                []any{},
		"recommendation":        map[string]any{},
		"platform_capabilities": map[string]any{"live_single_run": true, "live_experiments": true},
	})
	if err != nil {
		t.Fatalf("marshal device snapshot: %v", err)
	}
	return raw
}

func TestExtractProcessInterferenceExcludesReusedServicePID(t *testing.T) {
	raw := testDeviceSnapshotWithInterference(t, []map[string]any{
		{
			"name":      "llama.cpp",
			"pids":      []int{4242},
			"reasons":   []string{"ai_runtime"},
			"rss_bytes": int64(3 << 30),
		},
		{
			"name":        "Google Chrome",
			"pids":        []int{5001, 5002},
			"reasons":     []string{"high_memory"},
			"rss_bytes":   int64(2 << 30),
			"cpu_percent": 1.2,
		},
	}, 2, false)
	snap, err := parseDeviceSnapshot(raw)
	if err != nil {
		t.Fatalf("parseDeviceSnapshot: %v", err)
	}

	all := extractProcessInterference(snap)
	if len(all.Processes) != 2 || all.TotalMatched != 2 {
		t.Fatalf("expected 2 processes without exclusion, got %+v", all)
	}

	filtered := extractProcessInterference(snap, 4242)
	if len(filtered.Processes) != 1 || filtered.Processes[0].Name != "Google Chrome" || filtered.TotalMatched != 1 {
		t.Fatalf("expected reused llama.cpp PID 4242 excluded, got %+v", filtered)
	}
}

func TestBenchmarkPagesRenderNonBlockingProcessInterferenceHint(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	snap := testDeviceSnapshotWithInterference(t, []map[string]any{
		{
			"name":             "Ollama",
			"pids":             []int{101},
			"reasons":          []string{"ai_runtime", "gpu_memory"},
			"gpu_memory_bytes": int64(6 << 30),
			"rss_bytes":        int64(2 << 30),
		},
		{
			"name":        "Google Chrome",
			"pids":        []int{201, 202},
			"reasons":     []string{"high_memory", "high_cpu"},
			"rss_bytes":   int64(3 << 30),
			"cpu_percent": 28.0,
		},
	}, 2, false)

	// 1. Standard Benchmark tab shows warning notice, stays non-blocking (Start remains clickable/allowed).
	s := readyState("benchmarks")
	s.ready.Workspace.Configured = true
	s.envState.Phase = core.EnvPhaseReady
	s.registry = core.Registry{
		Engines: []core.EngineAsset{{
			Name:    "llama-cpp · official",
			Family:  "llama-cpp",
			Kind:    "managed",
			Path:    "/opt/llama-server",
			Managed: true,
		}},
		Models: []core.ModelAsset{{
			Name:          "Qwen3-4B-Q4_K_M",
			Format:        "gguf",
			Available:     true,
			Path:          "/models/Qwen3-4B-Q4_K_M.gguf",
			SizeBytes:     ptr(int64(2500 << 20)),
			ContextLength: ptr(int64(32768)),
		}},
	}
	s.checks = core.EngineCheckOverview{
		Supported: true,
		Engines: map[string]core.EngineEligibility{
			"llama-cpp · official": {State: core.EngineCheckEligible},
		},
	}
	s.progress = &inferyard.WorkspaceProgress{
		Workspace:  "/tmp/ws",
		NextAction: "prepare_candidate",
		DevicePreflight: inferyard.ProgressPreflight{
			Status: "ok",
			Path:   ptr("/tmp/ws/device-preflight.json"),
		},
		Bundles: []inferyard.BundleProgress{{Bundle: inferyard.DefaultBundleCore, Phase: "unconfigured"}},
	}
	s.selectedBundles = map[string]bool{inferyard.DefaultBundleCore: true}
	s.device.Snapshot = snap
	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)
	click(t, tt, l10n.TR("benchmarks.action.new"))
	s.engine = "llama-cpp · official"
	s.model = "Qwen3-4B-Q4_K_M"
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("device.interference.title"), "Ollama", "Google Chrome")
	requireFind(t, tt, l10n.TR("dashboard.candidate.start"))
	if !s.canStartLocalBenchmark(s.checkedBundles()) {
		t.Fatalf("expected non-blocking Start: envMissing=%v preflight=%v busy=%v bundles=%v model=%q engine=%q usableEng=%v localErr=%q",
			s.environmentMissing(), s.preflightReady(), s.busy, s.checkedBundles(), s.model, s.engine, s.hasSelectedUsableEngine(), s.localSelectionError())
	}

	// 2. Reused matching standalone service PID is hidden from Standard Benchmark warning.
	s.managedServices = []core.EngineState{{
		ServiceID:   "svc-1",
		State:       "running",
		Origin:      "standalone",
		Pid:         101,
		Port:        11434,
		Endpoint:    "http://127.0.0.1:11434",
		ContextSize: 32768,
		Model:       "/models/Qwen3-4B-Q4_K_M.gguf",
		ModelName:   s.model,
		EngineName:  s.engine,
		Family:      "llama-cpp",
	}}
	settleFrames(tt)
	if got := s.reusableStandalonePIDForBenchmark(); got != 101 {
		t.Fatalf("expected reusableStandalonePIDForBenchmark=101, got %d", got)
	}
	requireTexts(t, tt, l10n.TR("device.interference.title"), "Google Chrome")
	requireNoTexts(t, tt, "Ollama")
	s.managedServices = nil

	// 3. Long-Context Speed tab shows warning notice.
	s.ensureSpeedWorkspace().selected = true
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("device.interference.title"), "Ollama", "Google Chrome")

	// 4. Best Config (Sweep) tab shows warning notice.
	s.speed.selected = false
	s.speed.sweep = true
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("device.interference.title"), "Ollama", "Google Chrome")

	// 5. Empty process_interference hides notice cleanly.
	s.device.Snapshot = testDeviceSnapshotWithInterference(t, []map[string]any{}, 0, false)
	s.speed.sweep = false
	settleFrames(tt)
	requireNoTexts(t, tt, l10n.TR("device.interference.title"))
}

func TestOverviewAndSidebarHardwareShowProcessInterferenceHint(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	snap := testDeviceSnapshotWithInterference(t, []map[string]any{
		{
			"name":        "Docker",
			"pids":        []int{301},
			"reasons":     []string{"high_memory"},
			"rss_bytes":   int64(4 << 30),
			"cpu_percent": 1.0,
		},
	}, 1, false)

	s := readyState("overview")
	s.device.Snapshot = snap
	s.overviewHwExpanded = true
	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("device.interference.title"), "Docker")
	if strings.Contains(strings.Join(tt.Texts(), "\n"), "CPU 1%") {
		t.Fatalf("did not expect low non-high_cpu metric in rendered summary")
	}

	s.overviewHwExpanded = false
	s.libraryHwExpanded = true
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("device.interference.title"), "Docker")
}

func TestProcessInterferenceCloseConfirmFlow(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	snap := testDeviceSnapshotWithInterference(t, []map[string]any{
		{
			"name":             "Ollama",
			"pids":             []int{101},
			"reasons":          []string{"ai_runtime", "gpu_memory"},
			"gpu_memory_bytes": int64(6 << 30),
			"closable":         true,
			"targets":          []map[string]any{{"pid": 101, "start_ticks": int64(9001)}},
		},
		{
			"name":        "corespotlightd",
			"pids":        []int{202},
			"reasons":     []string{"high_cpu"},
			"cpu_percent": 32.0,
			"closable":    false,
		},
	}, 2, false)

	s := readyState("overview")
	s.device.Snapshot = snap
	s.overviewHwExpanded = true
	var gotReq platforms.ProcessCloseRequest
	closeCalls := 0
	s.closeInterferenceProcessFn = func(_ context.Context, req platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *core.ApiError) {
		closeCalls++
		gotReq = req
		return platforms.ProcessCloseResult{Status: "closed", ClosedPIDs: []int{101}}, nil
	}

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	// Closable app has a close button; non-closable system daemon does not.
	closeOllama := l10n.TRf("device.interference.close.action", "name", "Ollama")
	closeSpot := l10n.TRf("device.interference.close.action", "name", "corespotlightd")
	requireFind(t, tt, closeOllama)
	if _, found := tt.Find(closeSpot); found {
		t.Fatalf("did not expect close button for non-closable system process corespotlightd")
	}

	// Click close -> opens confirmation dialog; Cancel does not close.
	click(t, tt, closeOllama)
	settleFrames(tt)
	dialogTitle := l10n.TRf("device.interference.close.dialog_title", "name", "Ollama")
	requireTexts(t, tt, dialogTitle)
	click(t, tt, l10n.TR("common.cancel"))
	settleFrames(tt)
	if closeCalls != 0 {
		t.Fatalf("expected 0 close calls on cancel, got %d", closeCalls)
	}

	// Click close again -> Confirm invokes close callback with verified PID + start_ticks.
	click(t, tt, closeOllama)
	settleFrames(tt)
	click(t, tt, l10n.TR("device.interference.close.confirm"))
	settleFrames(tt)
	if closeCalls != 1 || gotReq.Name != "Ollama" || len(gotReq.Targets) != 1 || gotReq.Targets[0].PID != 101 || gotReq.Targets[0].StartTicks != 9001 {
		t.Fatalf("unexpected close request: calls=%d req=%+v", closeCalls, gotReq)
	}

	// Active benchmark primary engine must be excluded from interference close buttons on Overview.
	s.engineState = core.EngineState{State: "running", Origin: core.EngineOriginBenchmark, Pid: 101}
	settleFrames(tt)
	if _, found := tt.Find(closeOllama); found {
		t.Fatalf("did not expect close button for active benchmark primary engine PID 101")
	}

	// Partial failure with skipped reasons must toast blocked error rather than closed.
	s.pendingToasts = nil
	s.applyProcessCloseOutcome("Ollama", platforms.ProcessCloseResult{
		Status:         "requested",
		ClosedPIDs:     []int{101},
		SkippedReasons: map[int]string{102: "permission_denied"},
	}, nil)
	if len(s.pendingToasts) == 0 || s.pendingToasts[len(s.pendingToasts)-1].Kind != toastKindDanger {
		t.Fatalf("expected danger toast on partial close failure, got %+v", s.pendingToasts)
	}
}
