package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/internal/community"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type pageMatrixRoute struct {
	name  string
	page  string
	apply func(*viewState)
}

var pageMatrixCanonicalPages = []string{
	"overview", "chat", "services", "models", "engines",
	"benchmarks", "optimize", "reports", "leaderboard", "space", "settings",
}

func pageMatrixRoutes() []pageMatrixRoute {
	return []pageMatrixRoute{
		{name: "overview", page: "overview"},
		{name: "chat", page: "chat"},
		{name: "services/services", page: "services", apply: func(s *viewState) { s.servicesTab = servicesTabServices }},
		{name: "services/clients", page: "services", apply: func(s *viewState) { s.servicesTab = servicesTabClients }},
		{name: "models/recommended", page: "models", apply: func(s *viewState) { s.markModelsTabManual(modelsTabRecommended) }},
		{name: "models/installed", page: "models", apply: func(s *viewState) { s.markModelsTabManual(modelsTabInstalled) }},
		{name: "models/downloadable", page: "models", apply: func(s *viewState) { s.markModelsTabManual(modelsTabDownloadable) }},
		{name: "engines", page: "engines"},
		{name: "benchmarks/tasks", page: "benchmarks", apply: func(s *viewState) { s.benchmarksTab = benchmarksTabTasks }},
		{name: "benchmarks/history", page: "benchmarks", apply: func(s *viewState) { s.benchmarksTab = benchmarksTabHistory }},
		{name: "optimize/combo", page: "optimize", apply: func(s *viewState) { s.sweepState().mode = sweepModeCombo }},
		{name: "optimize/params", page: "optimize", apply: func(s *viewState) { s.sweepState().mode = sweepModeParams }},
		{name: "reports/list", page: "reports", apply: func(s *viewState) { s.reportsTab = reportsTabList }},
		{name: "reports/agent_bench", page: "reports", apply: func(s *viewState) { s.reportsTab = reportsTabAgentBench }},
		{name: "reports/sweeps", page: "reports", apply: func(s *viewState) { s.reportsTab = reportsTabSweeps }},
		{name: "leaderboard/official", page: "leaderboard", apply: func(s *viewState) { s.community.leaderboard.tab = leaderboardTabOfficial }},
		{name: "leaderboard/aggregates", page: "leaderboard", apply: func(s *viewState) { s.community.leaderboard.tab = leaderboardTabAggregates }},
		{name: "leaderboard/submissions", page: "leaderboard", apply: func(s *viewState) { s.community.leaderboard.tab = leaderboardTabSubmissions }},
		{name: "leaderboard/pelican", page: "leaderboard", apply: func(s *viewState) { s.community.leaderboard.tab = leaderboardTabPelican }},
		{name: "space/submissions", page: "space", apply: func(s *viewState) { s.community.space.tab = spaceTabSubmissions }},
		{name: "space/feedback", page: "space", apply: func(s *viewState) { s.community.space.tab = spaceTabFeedback }},
		{name: "settings/general", page: "settings", apply: func(s *viewState) { s.settingsTab = settingsTabGeneral }},
		{name: "settings/network", page: "settings", apply: func(s *viewState) { s.settingsTab = settingsTabNetwork }},
		{name: "settings/desktop", page: "settings", apply: func(s *viewState) { s.settingsTab = settingsTabDesktop }},
		{name: "settings/workspace", page: "settings", apply: func(s *viewState) { s.settingsTab = settingsTabWorkspace }},
		{name: "settings/about", page: "settings", apply: func(s *viewState) { s.settingsTab = settingsTabAbout }},
	}
}

func seedRichPageMatrixState(t *testing.T, page string, dark bool) *viewState {
	t.Helper()
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", "off")
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	invalidateCommunityAuthDiskCache()
	t.Cleanup(invalidateCommunityAuthDiskCache)

	s := readyState(page)
	s.ctx = t.Context()
	s.themeMode = pick(dark, core.ThemeDark, core.ThemeLight)
	s.appliedThemeMode = s.themeMode
	s.settingsLoaded = true
	s.workspace = "/Users/dev/.inferyard/workspace"
	s.serveSupported = true
	s.ready.CLI = core.InferyardProbe{Status: "ok", Version: ptr("0.32.0"), Source: "builtin"}
	s.buildInfo = func() core.BuildInfo {
		return core.BuildInfo{Version: "0.32.0", GitCommit: "abc1234def5678", BuildTime: "2026-12-25T10:00:00Z"}
	}
	s.device = core.DeviceResponse{Snapshot: json.RawMessage(testAppleSiliconSnapshot)}

	engines := []core.EngineAsset{
		{Name: "llama.cpp · b8500", Family: "llama-cpp", Backend: "metal", Path: "/ws/engines/llama-cpp-b8500/llama-server"},
		{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Path: "/ws/engines/mlx-lm/bin/mlx_lm.server"},
	}
	models := []core.ModelAsset{
		{Name: "Qwen3-32B-Q4_K_M.gguf", Format: "gguf", QuantFormat: "Q4_K_M", Available: true, SizeBytes: ptr(int64(19 << 30)), ContextLength: ptr(int64(32768))},
		{Name: "Qwen3-4B-Q4_K_M.gguf", Format: "gguf", QuantFormat: "Q4_K_M", Available: true, SizeBytes: ptr(int64(2500 << 20)), ContextLength: ptr(int64(32768))},
		{Name: "Qwen3-0.6B-4bit", Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(351 << 20)), ContextLength: ptr(int64(32768))},
	}
	s.registry = core.Registry{Engines: engines, Models: models}
	s.checks = eligibleChecks(engines...)
	s.engine, s.model = engines[0].Name, models[0].Name

	runningSvc := core.EngineState{
		ServiceID: "svc-qwen3-32b", State: "running", Origin: core.EngineOriginStandalone,
		Family: "llama-cpp", EngineName: engines[0].Name, ModelName: models[0].Name,
		ServedModel: "Qwen3-32B-Q4_K_M", ContextSize: 32768, Port: 48857,
		Endpoint: "http://127.0.0.1:48857", RuntimeMemoryGB: ptr(19.4),
	}
	route := core.GatewayRoute{
		ServiceID: runningSvc.ServiceID, ModelID: "Qwen3-32B-Q4_K_M", DisplayName: "Qwen3-32B-Q4_K_M",
		EngineName: runningSvc.EngineName, BaseURL: runningSvc.Endpoint, IsCurrent: true,
	}
	s.managedServices = []core.EngineState{runningSvc}
	s.engineState = runningSvc
	s.recentServices = []core.ServicePreset{{
		NodeID: core.LocalNodeID, Model: models[1].Name, Engine: engines[0].Name,
		Port: 48858, ContextSize: 32768, LastStartedAt: "2026-12-25T09:00:00Z",
	}}
	s.gatewayStatus = core.GatewayStatus{
		Running: true, Port: 48880, BaseURL: "http://127.0.0.1:48880/v1",
		CurrentModel: "Qwen3-32B-Q4_K_M", CurrentTarget: &route, Routes: []core.GatewayRoute{route},
	}
	s.clients = clientConnectState{
		checked: true,
		statuses: []core.ClientStatus{
			{
				ClientID: "claude_code", DisplayName: "Claude Code", Installed: true, Configured: true, Ready: true,
				UsesGateway: true, CanConfigure: true, CanLaunch: true, CanRestore: true, Version: "1.0.32",
				Phase: clientconnect.PhaseReady, ConfigPath: "/Users/dev/.claude/settings.json",
			},
			{
				ClientID: "codex", DisplayName: "Codex CLI", Installed: true, UsesGateway: true,
				CanConfigure: true, CanLaunch: true, Version: "0.18.0", Phase: clientconnect.PhaseNeedsConnect,
			},
		},
	}

	now := time.Date(2026, 12, 25, 11, 30, 0, 0, time.UTC)
	s.chat.sessions = []core.ChatSession{{
		ID: "sess-matrix-1", Title: "Local inference tuning", TargetID: "svc-" + runningSvc.ServiceID, UpdatedAt: now,
		Messages: []core.ChatMessage{
			{ID: "m1", Role: "user", Content: "Compare Metal decode throughput for Qwen3-32B.", Status: core.ChatStatusDone, CreatedAt: now.Add(-time.Minute)},
			{ID: "m2", Role: "assistant", Content: "Qwen3-32B Q4_K_M sustains ~42 tok/s with Flash Attention enabled on Apple M4 Pro.", Status: core.ChatStatusDone, ModelLabel: "Qwen3-32B-Q4_K_M", EngineLabel: engines[0].Name, CreatedAt: now},
		},
	}}
	s.chat.activeSessionID = "sess-matrix-1"
	s.chat.selectedTargetID = "svc-" + runningSvc.ServiceID

	s.nodes.snapshots = []core.NodeSnapshot{
		{
			Record:         core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Mac M4 Pro", Hostname: "mac-m4", OS: "darwin", Arch: "arm64", Platform: "darwin/arm64", CLIVersion: "0.32.0", HardwareSummary: "Apple M4 Pro · 48GB", Transport: core.NodeTransportLocal},
			Online:         true,
			DeviceSnapshot: s.device,
		},
		{
			Record:         core.NodeRecord{NodeID: testWinNodeID, DisplayName: "Win-RTX4090", Hostname: "win-4090", OS: "windows", Arch: "amd64", Platform: "windows/amd64", CLIVersion: "0.32.0", HardwareSummary: "RTX 4090 · 24GB", Transport: core.NodeTransportMTLS},
			Online:         true,
			LatencyMS:      ptr(8),
			DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("windows", "amd64", "Ryzen 9", 64, "NVIDIA GeForce RTX 4090", 24, 1)},
		},
	}
	s.nodes.activeID = core.LocalNodeID
	s.nodes.reportsLoaded = true

	s.progress = &inferyard.WorkspaceProgress{
		NextAction: "run",
		Bundles: []inferyard.BundleProgress{
			{Bundle: "zh-core", Phase: "run_complete", BoundPath: ptr("/ws/bound/zh-core")},
			{Bundle: "en-core", Phase: "bound_ready", BoundPath: ptr("/ws/bound/en-core")},
		},
	}
	s.history = core.RunHistoryResponse{
		StandaloneRuns: []core.RunSummary{
			{RunId: "run-2026-001", Path: "/ws/runs/run-2026-001", ModelName: ptr(models[0].Name), Bundle: ptr("zh-core"), Engine: ptr(engines[0].Name), Status: "complete", StartedAt: ptr("2026-12-25T09:30:00Z"), Sealed: true},
			{RunId: "run-2026-002", Path: "/ws/runs/run-2026-002", ModelName: ptr(models[1].Name), Bundle: ptr("en-core"), Engine: ptr(engines[1].Name), Status: "complete", StartedAt: ptr("2026-12-25T10:15:00Z"), Sealed: true},
		},
	}
	s.reports = []core.ReportSummary{{
		ReportId: "rep-2026-001", Path: "/ws/reports/rep-2026-001", ModifiedAt: ptr("2026-12-25T11:00:00Z"),
		RunIds: []string{"run-2026-001", "run-2026-002"},
		RunSummaries: []core.ReportListRun{
			{RunID: "run-2026-001", Model: models[0].Name, Engine: engines[0].Name, BundleLabel: "zh-core", Backend: "metal", DecodeTPS: ptr(42.6), LatencyP50MS: ptr(185.0)},
			{RunID: "run-2026-002", Model: models[1].Name, Engine: engines[1].Name, BundleLabel: "en-core", Backend: "metal", DecodeTPS: ptr(88.4), LatencyP50MS: ptr(92.0)},
		},
	}}

	ab := s.ensureAgentBenchWorkspace()
	ab.driversLoaded = true
	ab.history = []*agentTask{{
		nodeID: core.LocalNodeID, id: "ab-001", model: models[0].Name, engine: engines[0].Name,
		backend: "metal", startedAt: "2026-12-25T10:40:00Z", agentID: "codex", agentVersion: "0.18.0",
		scenario: "code-fix", context: 32768, primaryTurns: 6, toolCallsCount: 9,
		passedAssertions: 5, totalAssertions: 5, lastDecodeTPS: ptr(41.2), lastTTFTMS: ptr(210.0), stage: agentDone,
	}}

	sweepReq := core.StandaloneStartRequest{Model: models[0].Name, Engine: engines[0].Name, ContextSize: 32768}
	s.sweeps = []core.SweepRecord{{
		ID: "sweep-2026-001", NodeID: core.LocalNodeID, State: core.SweepStateCompleted,
		CreatedAt: "2026-12-25T08:00:00Z", UpdatedAt: "2026-12-25T08:20:00Z",
		Family: "llama-cpp", Base: sweepReq, Bundle: "zh-core",
		Items: []core.SweepItem{{
			SweepPlanItem: core.SweepPlanItem{Index: 0, Status: "done", Request: sweepReq},
			ReportPath:    "/ws/reports/rep-2026-001",
		}},
	}}

	s.sweepState().mode = sweepModeCombo
	s.sweepState().combo.init()
	s.sweepState().combo.engines[engines[0].Name] = true
	s.sweepState().combo.models[models[0].Name] = true
	est := 6.0
	s.strataTuneState().planFn = func(_ context.Context, _, _ string, _ int64, opts tuning.StrataTuneOptions) (tuning.StrataTunePlan, *core.ApiError) {
		return tuning.StrataTunePlan{
			Supported: true, Mode: opts.Mode, Use: opts.Use, Goal: opts.Goal, EstimatedMinutes: &est,
			Try: []tuning.StrataTunePlanArm{
				{Name: "flash_attn_on", Description: "Flash Attention", AnswerClass: "exact"},
				{Name: "batch_2048", Description: "Batch 2048", AnswerClass: "exact"},
			},
		}, nil
	}

	lb := s.ensureLeaderboardInited()
	lb.publicLoaded, lb.pelicanLoaded, lb.pelicanHasTotal = true, true, true
	lb.aggregateTotal, lb.submissionTotal, lb.pelicanTotal = 1, 1, 1
	lb.aggregates = []community.AggregateEntry{{
		ArtifactID: "qwen3-32b-q4km", HardwareClass: "apple-m4-pro-48gb", Engine: "llama-cpp", Backend: "metal",
		Suite: "zh-core", BundleVersion: "2026.12", ReasoningMode: "off", SpeedMetric: "decode_tps",
		MedianTPS: ptr(42.6), P25TPS: ptr(40.1), P75TPS: ptr(44.2), MedianPassRate: ptr(0.92),
		SampleCount: 14, ContributorCount: 6, UpdatedAt: "2026-12-25T10:00:00Z",
		MedianPeakMemBytes: ptr(int64(21 << 30)), MedianLatencyP50Ms: ptr(185.0),
	}}
	lb.submissions = []community.PublicSubmission{{
		ID: 101, ArtifactID: "qwen3-32b-q4km", ModelTitle: "Qwen3 32B", ModelQuantization: "Q4_K_M",
		ModelPublisher: "Qwen", Engine: "llama-cpp", Backend: "metal", Suite: "zh-core", BundleVersion: "2026.12",
		ReasoningMode: "off", SpeedMetric: "decode_tps", SpeedTPS: ptr(42.6), Passed: ptr(46), Total: ptr(50),
		PassRate: ptr(0.92), PeakMemBytes: ptr(int64(21 << 30)), LatencyP50Ms: ptr(185.0),
		HardwareLabel: "Apple M4 Pro (48GB)", HardwareClass: "apple-m4-pro-48gb",
		Visibility: "public", SubmitterLogin: "evolocal", CreatedAt: "2026-12-25T10:00:00Z",
	}}
	lb.pelicanRows = []community.PublicSVGEntry{{
		SubmissionID: 101, CaseID: "pelican-bike-01",
		SVG:        `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 80"><rect width="120" height="80" fill="#eef2ff"/><circle cx="40" cy="56" r="14" stroke="#1d4ed8" fill="none" stroke-width="3"/><circle cx="84" cy="56" r="14" stroke="#1d4ed8" fill="none" stroke-width="3"/></svg>`,
		ArtifactID: "qwen3-32b-q4km", ModelTitle: "Qwen3 32B", ModelQuantization: "Q4_K_M",
		Engine: "llama-cpp", Backend: "metal", SpeedTPS: ptr(42.6),
		HardwareLabel: "Apple M4 Pro (48GB)", SubmitterLogin: "evolocal", VerifiedAt: "2026-12-25T10:00:00Z",
	}}

	t4SignInSharer(t, "evolocal")
	s.recordCommunityAuthStatus(csAuth{Authenticated: true, UserID: "id-evolocal", GitHubLogin: "evolocal"})
	s.community.space = spaceUIState{
		tab: spaceTabSubmissions, ownerUserID: "id-evolocal", loadedForUserID: "id-evolocal",
		profile: &community.UserProfile{
			ID: 1, UserID: "id-evolocal", GitHubLogin: "evolocal", DisplayName: "EvoLocal Lab",
			Bio: "Local LLM benchmarking and inference optimization", TrustLevel: "trusted",
		},
		submissions: []community.MySubmission{{
			ID: 101, ArtifactID: "qwen3-32b-q4km", Engine: "llama-cpp", Backend: "metal",
			Suite: "zh-core", BundleVersion: "2026.12", ReasoningMode: "off", SpeedMetric: "decode_tps",
			SpeedTPS: ptr(42.6), Passed: ptr(46), Total: ptr(50), PassRate: ptr(0.92),
			HardwareLabel: "Apple M4 Pro (48GB)", Visibility: "public", Status: "approved",
			Note: "Metal flash-attn baseline", CreatedAt: "2026-12-25T10:00:00Z",
		}},
		tickets: []community.MyFeedbackTicket{{
			ID: 501, Category: "ux", Title: "Keyboard navigation polish",
			Description: "Tab strip focus outline looks great on dark mode.",
			Status:      "open", AppVersion: "0.32.0", CreatedAt: "2026-12-25T09:00:00Z",
		}},
	}

	s.pushNotification(studioNotification{
		Key: "matrix-seed-notif", Title: "Benchmark complete", Body: "zh-core finished with 92% pass rate",
		Kind: design.StateSuccess, CreatedAt: now, Read: true,
	})
	return s
}

func mountPageMatrixShell(t *testing.T, s *viewState, w, h float32, locale string, dark bool) *ui.Tester {
	t.Helper()
	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
	tt := ui.NewTesterWith(view, w, h, ui.TesterOptions{
		Dark:        dark,
		Preferences: ui.Preferences{ReduceMotion: true},
	})
	tt.SetLocale(locale)
	tt.Frame()
	advanceSettle(tt, time.Second)
	return tt
}

func assertDesktopUnderlineTabsClean(t *testing.T, tt *ui.Tester, width float32, ctxLabel string) {
	t.Helper()
	all := tt.AccessAll()
	byParent := map[uint64][]ui.AccessInfo{}
	var scrollArrows []ui.AccessInfo
	scrollL, scrollR := tr("common.scroll_left"), tr("common.scroll_right")
	for _, info := range all {
		if info.Offscreen || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
			continue
		}
		if info.Role == ui.RoleTab {
			byParent[info.ParentID] = append(byParent[info.ParentID], info)
		}
		if info.Role == ui.RoleButton && (info.Name == scrollL || info.Name == scrollR) {
			scrollArrows = append(scrollArrows, info)
		}
	}
	for parentID, tabs := range byParent {
		if len(tabs) < 2 {
			continue
		}
		slices.SortFunc(tabs, func(a, b ui.AccessInfo) int {
			return pick(a.Bounds.X < b.Bounds.X, -1, pick(a.Bounds.X > b.Bounds.X, 1, 0))
		})
		minY, maxY, maxBottom := tabs[0].Bounds.Y, tabs[0].Bounds.Y, tabs[0].Bounds.Y+tabs[0].Bounds.H
		for i, tab := range tabs {
			minY = min(minY, tab.Bounds.Y)
			maxY = max(maxY, tab.Bounds.Y)
			maxBottom = max(maxBottom, tab.Bounds.Y+tab.Bounds.H)
			if tab.UnclippedBounds.X < -1.5 || tab.UnclippedBounds.X+tab.UnclippedBounds.W > width+1.5 {
				t.Errorf("%s: tab %q (parent=%d) overflows viewport %.0f: bounds=%+v unclipped=%+v",
					ctxLabel, tab.Name, parentID, width, tab.Bounds, tab.UnclippedBounds)
			}
			if i > 0 {
				prev := tabs[i-1]
				if prev.Bounds.X+prev.Bounds.W > tab.Bounds.X+1.5 {
					t.Errorf("%s: sibling tabs overlap (%q=%+v vs %q=%+v)",
						ctxLabel, prev.Name, prev.Bounds, tab.Name, tab.Bounds)
				}
			}
		}
		if maxY-minY > 4.0 {
			t.Errorf("%s: underline tabs wrapped across rows (parent=%d minY=%.1f maxY=%.1f)", ctxLabel, parentID, minY, maxY)
		}
		// Under wider Linux Pango fallback fonts, 4 long English Leaderboard tabs intentionally scroll inside
		// horizontalFadeStrip at 1024px desktop; all other routes (and all routes at >=1200px) must fit without arrows.
		allowCompactLeaderboardScroll := width < 1200 && strings.Contains(ctxLabel, "/leaderboard/")
		if !allowCompactLeaderboardScroll {
			for _, arr := range scrollArrows {
				if arr.Bounds.Y+arr.Bounds.H >= minY-6 && arr.Bounds.Y <= maxBottom+6 {
					t.Errorf("%s: underline tab bar shows unexpected overflow scroll arrow %q at %+v (tabs Y=[%.1f, %.1f])",
						ctxLabel, arr.Name, arr.Bounds, minY, maxBottom)
				}
			}
		}
	}
}

func TestPageMatrixHelpersUnit(t *testing.T) {
	namespaces := allLocaleTopLevelNamespaces(t)
	for _, want := range []string{"common", "models", "nav", "reports", "services", "settings"} {
		if !slices.Contains(namespaces, want) {
			t.Fatalf("allLocaleTopLevelNamespaces missing %q (got %v)", want, namespaces)
		}
	}
	escaped := make([]string, len(namespaces))
	for i, ns := range namespaces {
		escaped[i] = regexp.QuoteMeta(ns)
	}
	re := regexp.MustCompile(`(?:` + strings.Join(escaped, "|") + `)(?:\.[a-z][a-z0-9_]*)+`)
	for _, leak := range []string{"settings.title", "common.action.missing_key", "Error: nav.unknown_tab", "中文 (models.tab.missing)"} {
		if got := findLeakedI18nKey(re, leak); got == "" {
			t.Errorf("expected leaked i18n key in %q, got none", leak)
		}
	}
	for _, benign := range []string{
		"Demo-Small-Q4_K_M.gguf", "http://127.0.0.1:48857/v1", "https://community.inferyard.ai/u/alice",
		"community.inferyard.ai", "v1.0.0", "Qwen3-32B-Q4_K_M", "/Users/dev/.inferyard/settings.json",
		"settings.json", "llama.cpp · b8500",
	} {
		if got := findLeakedI18nKey(re, benign); got != "" {
			t.Errorf("false positive leaked i18n key %q for benign text %q", got, benign)
		}
	}
}

func TestPageMatrixShellCoverageHeadless(t *testing.T) {
	routes := pageMatrixRoutes()
	covered := make(map[string]bool, len(pageMatrixCanonicalPages))
	for _, rt := range routes {
		covered[rt.page] = true
	}
	for _, page := range pageMatrixCanonicalPages {
		if !covered[page] {
			t.Fatalf("canonical page %q missing from pageMatrixRoutes", page)
		}
	}

	viewports := []struct {
		name   string
		w, h   float32
		mobile bool
	}{
		{name: "1280x860", w: 1280, h: 860, mobile: false},
		{name: "1024x800", w: 1024, h: 800, mobile: false},
		{name: "420x844", w: 420, h: 844, mobile: true},
	}
	locales := []string{l10n.LanguageZhHans, l10n.LanguageEn}
	themes := []struct {
		name string
		dark bool
	}{
		{name: "light", dark: false},
		{name: "dark", dark: true},
	}

	for _, loc := range locales {
		for _, th := range themes {
			for _, vp := range viewports {
				subName := fmt.Sprintf("%s_%s_%s", loc, th.name, vp.name)
				t.Run(subName, func(t *testing.T) {
					t.Cleanup(l10n.SetTestLocale(loc))
					s := seedRichPageMatrixState(t, "overview", th.dark)
					tt := mountPageMatrixShell(t, s, vp.w, vp.h, loc, th.dark)
					defer tt.Close()

					if vp.mobile {
						if !s.shell.IsMobile() || s.shell.MobileDrawerOpen() {
							t.Fatalf("%s: expected mobile shell closed by default (isMobile=%v drawerOpen=%v)", subName, s.shell.IsMobile(), s.shell.MobileDrawerOpen())
						}
						if pw := s.shell.PageWidth(); pw < vp.w-sidebar.InsetGap*2-4 {
							t.Errorf("%s: mobile page width %.1f did not span full viewport %.0f", subName, pw, vp.w)
						}
						click(t, tt, tr("common.shell.toggle_sidebar"))
						advanceSettle(tt, time.Second)
						if !s.shell.MobileDrawerOpen() {
							t.Fatalf("%s: clicking sidebar toggle did not open mobile drawer", subName)
						}
						nav, ok := tt.AccessNamed(tr("common.shell.sidebar_nav"))
						if !ok || nav.Role != ui.RoleNavigation || nav.Offscreen || nav.Bounds.W <= 0 || nav.Bounds.H <= 0 {
							t.Errorf("%s: expected visible RoleNavigation in mobile drawer, got ok=%v info=%+v", subName, ok, nav)
						}
						tt.Key(0, ui.KeyEscape)
						advanceSettle(tt, time.Second)
						if s.shell.MobileDrawerOpen() {
							t.Fatalf("%s: Escape did not close mobile drawer", subName)
						}
					} else {
						chatNav, ok := tt.AccessNamed(tr("chat.nav.label"))
						if !ok || chatNav.Offscreen || chatNav.Bounds.W <= 0 {
							t.Errorf("%s: expected visible chat nav item in desktop sidebar, got ok=%v info=%+v", subName, ok, chatNav)
						}
					}

					for _, rt := range routes {
						ctxLabel := fmt.Sprintf("%s/%s", subName, rt.name)
						s.selected = rt.page
						s.detailID, s.historyDetailPath, s.openedReport = "", "", nil
						s.nodes.compareOpen, s.chat.historyOpen = false, false
						if s.agentBench != nil {
							s.agentBench.opened = nil
						}
						if rt.apply != nil {
							rt.apply(s)
						}
						s.notify()
						advanceSettle(tt, time.Second)

						if got := canonicalPageID(s.selected); got != rt.page {
							t.Errorf("%s: routed to %q instead of %q", ctxLabel, got, rt.page)
						}
						assertNoLeakedI18nKeys(t, tt, ctxLabel)
						assertPageBoundsWithinViewport(t, tt, vp.w, vp.h, ctxLabel)
						if !vp.mobile {
							assertDesktopUnderlineTabsClean(t, tt, vp.w, ctxLabel)
						} else if s.shell.MobileDrawerOpen() {
							t.Errorf("%s: mobile drawer unexpectedly open", ctxLabel)
						} else if math.Abs(float64(s.shell.EffectiveSidebarWidth())) > 0.5 {
							t.Errorf("%s: expected desktop sidebar hidden at 420px, got EffectiveSidebarWidth=%.1f", ctxLabel, s.shell.EffectiveSidebarWidth())
						}
					}
				})
			}
		}
	}
}

func TestPageMatrixReactiveHygieneHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	for _, rt := range pageMatrixRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			s := seedRichPageMatrixState(t, rt.page, false)
			if rt.apply != nil {
				rt.apply(s)
			}
			tt := mountPageMatrixShell(t, s, 1280, 860, l10n.LanguageZhHans, false)
			defer tt.Close()
			assertCleanPageReactive(t, tt, "reactive/"+rt.name)
		})
	}
}
