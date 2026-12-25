package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

// Captured at package init before any test resolves a brand icon.
var t4LoadedBrandSVGsAtInit = loadedBrandSVGCount()

func t4InitWorkspaceDir(t *testing.T, dir string) string {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(dir)); err == nil {
		dir = filepath.Join(resolved, filepath.Base(dir))
	}
	if _, err := provisioning.InitWorkspace(context.Background(), provisioning.InitWorkspaceOptions{OutDir: dir}); err != nil {
		t.Fatalf("InitWorkspace(%s): %v", dir, err)
	}
	return dir
}

func t4InitWorkspace(t *testing.T) (*core.Service, string) {
	t.Helper()
	ws := t4InitWorkspaceDir(t, filepath.Join(t.TempDir(), "ws"))
	svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &ws})
	return svc, ws
}

func t4QueuedRefreshState(t *testing.T, page string, svc *core.Service) (*viewState, chan func()) {
	s, updates := readyState(page), make(chan func(), 32)
	s.ctx, s.service, s.discovering, s.discoveryLoaded = t.Context(), svc, true, true
	s.updateWindow = func(fn func()) { updates <- fn }
	return s, updates
}

func t4RequireDefaultBundles(t *testing.T, progress *inferyard.WorkspaceProgress) {
	t.Helper()
	for _, want := range []string{inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps} {
		if progress == nil || !slices.ContainsFunc(progress.Bundles, func(b inferyard.BundleProgress) bool { return b.Bundle == want }) {
			t.Fatalf("missing bundle %q in %+v", want, progress)
		}
	}
}

func t4InterferenceSnapshot(t *testing.T, processes ...map[string]any) json.RawMessage {
	if processes == nil {
		processes = []map[string]any{}
	}
	procs, _ := json.Marshal(processes)
	return json.RawMessage(fmt.Sprintf(`{"kind":"device_preflight.v1","hardware":{"platform":"Darwin","architecture":"arm64","apple_silicon":true,"cpu_model":"Apple M4","logical_cpus":10,"memory_total_bytes":17179869184,"memory_available_bytes":4294967296,"disk_free_bytes":107374182400,"ac_online":true,"gpu":{"status":"available","devices":[{"name":"Apple M4","memory_kind":"shared_host","metal_supported":true}]}},"process_interference":{"status":"ok","total_matched":%d,"truncated":false,"processes":%s},"models":[],"recommendation":{},"platform_capabilities":{"live_single_run":true,"live_experiments":true}}`, len(processes), procs))
}

func TestWorkspaceRefreshProgressRace(t *testing.T) {
	for _, tc := range []struct {
		name, page string
		trigger    func(*testing.T, *viewState, string) string
	}{
		{"cleanup", "benchmarks", func(t *testing.T, s *viewState, ws string) string {
			writeTestFile(t, filepath.Join(ws, "candidates", "zh-core-1", "candidate.toml"), []byte("schema_version = 3\n"))
			s.cleanWorkspaceArtifacts()
			return ""
		}},
		{"persist_workspace", "settings", func(t *testing.T, s *viewState, _ string) string {
			ws2 := t4InitWorkspaceDir(t, filepath.Join(t.TempDir(), "ws2"))
			raw, _ := json.Marshal(ws2)
			s.applySettingsPatch("save-workspace", map[string]json.RawMessage{"workspace_root": raw}, "saved")
			return ws2
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, ws := t4InitWorkspace(t)
			s, updates := t4QueuedRefreshState(t, tc.page, svc)
			s.refreshMask(refreshAll)
			drainUpdates(t, updates, 2)
			t4RequireDefaultBundles(t, s.progress)

			refreshDone := make(chan struct{}, 1)
			s.workRefreshHook = func(mask refreshMask) { s.refreshMask(mask); refreshDone <- struct{}{} }
			epochBefore, wantWS := s.settingsSequence(), tc.trigger(t, s, ws)
			select {
			case <-refreshDone:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for post-work refreshMask")
			}
			if s.settingsSequence() <= epochBefore {
				t.Fatalf("settingsEpoch did not advance from %d", epochBefore)
			}
			drainUpdates(t, updates, 4) // clear/sync, finishWorkOnTarget, refreshing=true, commitRefreshBatch
			s.staleRetryMu.Lock()
			stale := s.staleRetryRunning || s.staleRetryMask != refreshNone
			s.staleRetryMu.Unlock()
			if stale {
				t.Fatal("unexpected stale retry scheduled")
			}
			t4RequireDefaultBundles(t, s.progress)
			if wantWS == "" {
				if len(s.checkedBundles()) == 0 || s.refreshFailure != nil {
					t.Fatalf("post-cleanup broken: checked=%v err=%+v", s.checkedBundles(), s.refreshFailure)
				}
			} else if filepath.Clean(s.progress.Workspace) != filepath.Clean(wantWS) {
				t.Fatalf("progress workspace = %q, want %q", s.progress.Workspace, wantWS)
			}
		})
	}

	t.Run("stale_refresh_rejected_and_retried", func(t *testing.T) {
		svc, _ := t4InitWorkspace(t)
		s, updates := t4QueuedRefreshState(t, "benchmarks", svc)
		s.progress, s.hydrating = nil, true
		s.refreshMask(refreshAll)
		s.bumpSettingsEpoch()
		drainUpdates(t, updates, 2)
		if s.progress != nil {
			t.Fatal("expected stale batch rejected before retry commits")
		}
		drainNodeUpdates(t, updates, "coalesced retry commit", func() bool { return s.progress != nil && !s.hydrating })
		t4RequireDefaultBundles(t, s.progress)
	})
}

func TestReactiveStateSyncAndStability(t *testing.T) {
	tick := func(tt *ui.Tester, d time.Duration) { tt.Advance(d); tt.Frame() }

	t.Run("press_defers_async_update_and_flushes_on_release", func(t *testing.T) {
		for _, tc := range []struct {
			hold    time.Duration
			refresh bool
		}{{100 * time.Millisecond, false}, {100 * time.Millisecond, true}, {350 * time.Millisecond, false}, {350 * time.Millisecond, true}} {
			s := readyState("overview")
			tt := reactiveTester(s, s.sidebarSettingsIcon)
			c := requireFind(t, tt, tr("nav.settings")).Center()
			tt.Press(c, 0)
			if tc.refresh {
				s.updateView(func() { s.refreshing = true })
			}
			tick(tt, tc.hold)
			tt.Release(c)
			tt.Frame()
			tt.Close()
			if s.selected != "settings" {
				t.Fatalf("tc=%+v: selected=%q want=settings", tc, s.selected)
			}
		}

		s, bg := readyState("reports"), "before"
		tt := ui.NewTester(s.reactiveSection(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() { ui.Text(bg); ui.Box().Style(style.Width(160), style.Height(36)) })
		}), 400, 200)
		defer tt.Close()
		s.updateWindow = func(fn func()) { fn() }
		tt.Frame()
		pt := ui.Point{X: 300, Y: 150}
		tt.Press(pt, 0)
		s.updateView(func() { bg = "flushed-after-release" })
		tt.Frame()
		requireNoTexts(t, tt, "flushed-after-release")
		tt.Release(pt)
		tt.Frame()
		requireTexts(t, tt, "flushed-after-release")
	})

	t.Run("select_popup_and_chat_streaming", func(t *testing.T) {
		s, opts := readyState("services"), standaloneContextOptions(core.ModelAsset{})
		val := opts[0].Value
		tt := reactiveTester(s, func() { selectFieldStableHint(tr("common.context_length"), "", &val, opts) })
		defer tt.Close()
		click(t, tt, opts[0].Label)
		tick(tt, 400*time.Millisecond)
		requireTexts(t, tt, opts[1].Label)
		s.updateView(func() { s.refreshing = true })
		tt.Frame()
		requireTexts(t, tt, opts[1].Label)
		click(t, tt, opts[1].Label)
		if val != opts[1].Value {
			t.Fatalf("selected=%q want=%q", val, opts[1].Value)
		}

		for _, openMenu := range []bool{false, true} {
			cs, targets := readyState("chat"), []chatTarget{{ID: "a", ModelName: "Model-A"}, {ID: "b", ModelName: "Model-B"}}
			cs.chat.selectedTargetID = "a"
			header := cs.sidebarSettingsIcon
			if openMenu {
				header = func() { cs.renderChatHeaderModelPicker(targets, &targets[0]) }
			}
			ctt := ui.NewTesterWith(func() {
				ui.Themed(studioTheme).Children(func() {
					cs.reactiveSection(header)()
					cs.reactiveSection(func() {
						cs.renderChatAssistantMessage(&core.ChatMessage{ID: "stream-msg", Role: "assistant", Status: core.ChatStatusStreaming}, true, new(ui.Element))
						cs.streams.FlushFrame()
					})()
				})
			}, 680, 480, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			ctt.Frame()
			if openMenu {
				click(t, ctt, tr("chat.target.label"))
				ctt.Frame()
			} else {
				ctt.Press(requireFind(t, ctt, tr("nav.settings")).Center(), 0)
			}
			for range 22 {
				tick(ctt, 16*time.Millisecond)
			}
			if openMenu {
				requireTexts(t, ctt, "Model-B")
			} else {
				ctt.Release(requireFind(t, ctt, tr("nav.settings")).Center())
				ctt.Frame()
				if cs.selected != "settings" {
					t.Fatalf("held click failed across stream ticks: %q", cs.selected)
				}
			}
			ctt.Close()
		}
	})

	t.Run("sidebar_fold_skeleton_clipboard_and_spotlight", func(t *testing.T) {
		s := readyState("benchmarks")
		s.detailID = "example"
		backLabel, _ := s.activeBackAction()
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
		tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{})
		defer tt.Close()
		tt.Frame()
		tick(tt, time.Second)
		requireFind(t, tt, backLabel)
		for _, want := range []bool{false, true} {
			click(t, tt, tr("common.shell.toggle_sidebar"))
			tick(tt, time.Second)
			if s.shell.LeftExpanded() != want {
				t.Fatalf("LeftExpanded=%v want=%v", s.shell.LeftExpanded(), want)
			}
			requireFind(t, tt, backLabel)
		}

		// Fold stays open across 520 refreshes; detail skeleton still renders after 520 refreshes.
		sf, foldLabel := readyState("services"), tr("services.params.advanced_fold")
		ftt := reactiveTester(sf, func() {
			host := ui.Column()
			design.BeginViewSwapKeyed("test.services", "services", 2, false)
			host.Children(func() { design.FoldKeyed("service-params-advanced", foldLabel, func() { ui.Text("check-panel") }) })
		})
		defer ftt.Close()
		click(t, ftt, foldLabel)
		tick(ftt, 400*time.Millisecond)
		sd := readyState("services")
		dtt := reactiveTester(sd, sd.contentView)
		defer dtt.Close()
		for i := 1; i <= 520; i++ {
			sf.updateView(func() { sf.refreshing = !sf.refreshing })
			sd.updateView(func() { sd.refreshing = !sd.refreshing })
			ftt.Frame()
			dtt.Frame()
			if !ftt.HasText("check-panel") {
				t.Fatalf("fold closed on refresh %d", i)
			}
		}
		sd.updateView(func() { sd.selected, sd.detailID, sd.refreshing = "benchmarks", "example", false })
		dtt.Frame()
		tick(dtt, time.Second)
		requireTexts(t, dtt, tr("common.loading.task_summary_title"))

		// Clipboard copy flushes toast without manual notify; spotlight column fits 3-digit MiB.
		sc := readyState("settings")
		var colW, w400, w100 float32
		ctt := reactiveTester(sc, func() {
			tok := design.TokensOf()
			colW, w400, w100 = spotlightCompactSizeColWidth(tok), cachedMeasureTextWidth("400.54 MiB", tok.Type.Caption, 400, true), cachedMeasureTextWidth("100.57 MiB", tok.Type.Caption, 400, true)
			sc.flushToasts()
			studioToasts()
			ui.Button("Copy Info").Style(style.Width(140), style.Height(36)).OnClick(func() { sc.copyToClipboard("v1.0.0", "Copied version info", "Copy failed", nil) })
		})
		defer ctt.Close()
		click(t, ctt, "Copy Info")
		ctt.Frame()
		ctt.Frame()
		requireTexts(t, ctt, "Copied version info")
		if colW < w400 || colW < w100 {
			t.Fatalf("spotlight colW %.2f < max(%.2f, %.2f)", colW, w400, w100)
		}
	})
}

func TestProcessInterferenceExtractDisplayAndClose(t *testing.T) {
	t.Run("extract_and_benchmark_tabs", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		title := tr("device.interference.title")
		parsed, err := parseDeviceSnapshot(t4InterferenceSnapshot(t,
			map[string]any{"name": "llama.cpp", "pids": []int{4242}, "reasons": []string{"ai_runtime"}, "rss_bytes": int64(3 << 30)},
			map[string]any{"name": "Google Chrome", "pids": []int{5001, 5002}, "reasons": []string{"high_memory"}, "rss_bytes": int64(2 << 30), "cpu_percent": 1.2},
		))
		if err != nil {
			t.Fatalf("parseDeviceSnapshot: %v", err)
		}
		if all, f := extractProcessInterference(parsed), extractProcessInterference(parsed, 4242); len(all.Processes) != 2 || len(f.Processes) != 1 || f.Processes[0].Name != "Google Chrome" {
			t.Fatalf("extract mismatch: all=%+v filtered=%+v", all, f)
		}

		eng := core.EngineAsset{Name: "llama-cpp · official", Family: "llama-cpp", Kind: "managed", Path: "/opt/llama-server", Managed: true}
		mod := core.ModelAsset{Name: "Qwen3-4B-Q4_K_M", Format: "gguf", Available: true, Path: "/models/Qwen3-4B-Q4_K_M.gguf", SizeBytes: ptr(int64(2500 << 20)), ContextLength: ptr(int64(32768))}
		s := newRegistryState("benchmarks", []core.EngineAsset{eng}, []core.ModelAsset{mod})
		s.ready.Workspace.Configured, s.envState.Phase = true, core.EnvPhaseReady
		s.progress = &inferyard.WorkspaceProgress{Workspace: "/tmp/ws", NextAction: "prepare_candidate", DevicePreflight: inferyard.ProgressPreflight{Status: "ok", Path: ptr("/tmp/ws/device-preflight.json")}, Bundles: []inferyard.BundleProgress{{Bundle: inferyard.DefaultBundleCore, Phase: "unconfigured"}}}
		s.selectedBundles = map[string]bool{inferyard.DefaultBundleCore: true}
		s.device.Snapshot = t4InterferenceSnapshot(t,
			map[string]any{"name": "Ollama", "pids": []int{101}, "reasons": []string{"ai_runtime", "gpu_memory"}, "gpu_memory_bytes": int64(6 << 30), "rss_bytes": int64(2 << 30)},
			map[string]any{"name": "Google Chrome", "pids": []int{201, 202}, "reasons": []string{"high_memory", "high_cpu"}, "rss_bytes": int64(3 << 30), "cpu_percent": 28.0},
		)

		tt := renderThemed(s.view, 1120, 820)
		defer tt.Close()
		settleFrames(tt)
		click(t, tt, tr("benchmarks.action.new"))
		s.engine, s.model = eng.Name, mod.Name
		settleFrames(tt)
		requireTexts(t, tt, title, "Ollama", "Google Chrome")
		requireFind(t, tt, tr("dashboard.candidate.start"))
		// Reused matching standalone service PID hides Ollama; Speed & Sweep show warning; empty hides it.
		s.managedServices = []core.EngineState{{ServiceID: "svc-1", State: "running", Origin: "standalone", Pid: 101, Port: 11434, Endpoint: "http://127.0.0.1:11434", ContextSize: 32768, Model: mod.Path, ModelName: s.model, EngineName: s.engine, Family: "llama-cpp"}}
		settleFrames(tt)
		if !s.canStartLocalBenchmark(s.checkedBundles()) || s.reusableStandalonePIDForBenchmark() != 101 {
			t.Fatalf("benchmark start/reuse mismatch: pid=%d err=%q", s.reusableStandalonePIDForBenchmark(), s.localSelectionError())
		}
		requireTexts(t, tt, title, "Google Chrome")
		requireNoTexts(t, tt, "Ollama")
		s.managedServices = nil
		for _, mode := range []string{"agent", "sweep"} {
			s.ensureAgentBenchWorkspace().selected, s.agentBench.sweep = mode == "agent", mode == "sweep"
			settleFrames(tt)
			requireTexts(t, tt, title, "Ollama", "Google Chrome")
		}
		s.device.Snapshot, s.agentBench.sweep = t4InterferenceSnapshot(t), false
		settleFrames(tt)
		requireNoTexts(t, tt, title)
	})

	t.Run("overview_sidebar_and_close_confirm_flow", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		s := readyState("overview")
		s.overviewHwExpanded = true
		s.device.Snapshot = t4InterferenceSnapshot(t, map[string]any{"name": "Docker", "pids": []int{301}, "reasons": []string{"high_memory"}, "rss_bytes": int64(4 << 30), "cpu_percent": 1.0})
		tt := renderThemed(s.view, 1120, 820)
		defer tt.Close()
		settleFrames(tt)
		requireTexts(t, tt, tr("device.interference.title"), "Docker")
		if hasTextContaining(tt, "CPU 1%") {
			t.Fatal("did not expect low non-high_cpu metric in summary")
		}
		s.overviewHwExpanded, s.libraryHwExpanded = false, true
		settleFrames(tt)
		requireTexts(t, tt, tr("device.interference.title"), "Docker")

		// Close confirm flow, non-closable daemon guard, active benchmark engine exclusion, and partial failure toast.
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s.overviewHwExpanded, s.libraryHwExpanded = true, false
		s.device.Snapshot = t4InterferenceSnapshot(t,
			map[string]any{"name": "Ollama", "pids": []int{101}, "reasons": []string{"ai_runtime", "gpu_memory"}, "gpu_memory_bytes": int64(6 << 30), "closable": true, "targets": []map[string]any{{"pid": 101, "start_ticks": int64(9001)}}},
			map[string]any{"name": "corespotlightd", "pids": []int{202}, "reasons": []string{"high_cpu"}, "cpu_percent": 32.0, "closable": false},
		)
		var gotReq platforms.ProcessCloseRequest
		closeCalls := 0
		s.closeInterferenceProcessFn = func(_ context.Context, req platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *core.ApiError) {
			closeCalls++
			gotReq = req
			return platforms.ProcessCloseResult{Status: "closed", ClosedPIDs: []int{101}}, nil
		}
		settleFrames(tt)
		closeOllama := trf("device.interference.close.action", "name", "Ollama")
		requireFind(t, tt, closeOllama)
		if _, found := tt.Find(trf("device.interference.close.action", "name", "corespotlightd")); found {
			t.Fatal("unexpected close button for non-closable daemon")
		}
		overlayClickSettle(t, tt, closeOllama)
		requireTexts(t, tt, trf("device.interference.close.dialog_title", "name", "Ollama"))
		overlayClickSettle(t, tt, tr("common.cancel"))
		if closeCalls != 0 {
			t.Fatalf("expected 0 close calls on cancel, got %d", closeCalls)
		}
		overlayClickSettle(t, tt, closeOllama)
		overlayClickSettle(t, tt, tr("device.interference.close.confirm"))
		if closeCalls != 1 || gotReq.Name != "Ollama" || len(gotReq.Targets) != 1 || gotReq.Targets[0].PID != 101 || gotReq.Targets[0].StartTicks != 9001 {
			t.Fatalf("unexpected close request: calls=%d req=%+v", closeCalls, gotReq)
		}
		s.engineState = core.EngineState{State: "running", Origin: core.EngineOriginBenchmark, Pid: 101}
		settleFrames(tt)
		s.pendingToasts = nil
		s.applyProcessCloseOutcome("Ollama", platforms.ProcessCloseResult{Status: "requested", ClosedPIDs: []int{101}, SkippedReasons: map[int]string{102: "permission_denied"}}, nil)
		if _, found := tt.Find(closeOllama); found || len(s.pendingToasts) == 0 || s.pendingToasts[len(s.pendingToasts)-1].Kind != toastKindDanger {
			t.Fatalf("active engine exclusion or partial failure toast failed: found=%v toasts=%+v", found, s.pendingToasts)
		}
	})
}

func TestBrandIconsLazyLoadedOnDemand(t *testing.T) {
	entry := newLazyBrandSVG("qwen-color.svg")
	if t4LoadedBrandSVGsAtInit != 0 || entry.loaded.Load() {
		t.Fatalf("expected lazy init state: initLoaded=%d entryLoaded=%v", t4LoadedBrandSVGsAtInit, entry.loaded.Load())
	}
	var wg sync.WaitGroup
	results := make([]any, 8)
	for i := range results {
		wg.Add(1)
		go func(idx int) { defer wg.Done(); results[idx] = entry.get() }(i)
	}
	wg.Wait()
	if !entry.loaded.Load() || results[0] == nil || slices.ContainsFunc(results[1:], func(v any) bool { return v != results[0] }) {
		t.Fatalf("unstable or nil lazyBrandSVG load: loaded=%v", entry.loaded.Load())
	}
	svgOS, mono := resolveBrandOSIcon("darwin")
	if svgHW, _ := resolveBrandHardwareIcon("Apple M4 Max"); svgOS == nil || !mono || svgHW != svgOS {
		t.Fatalf("apple icon mismatch: os=%v mono=%v hw=%v", svgOS, mono, svgHW)
	}
	if loaded := loadedBrandSVGCount(); loaded >= len(allLazyBrandSVGs) {
		t.Fatalf("expected lazy loading to skip most of %d icons, loaded=%d", len(allLazyBrandSVGs), loaded)
	}
	for _, item := range allLazyBrandSVGs {
		if item.get() == nil {
			t.Fatalf("embedded brand icon %q parsed to nil", item.file)
		}
	}
}
