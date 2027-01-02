package pages

import (
	"errors"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/clientconnect"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestWave3FrontierDeJargonAndContextCopy(t *testing.T) {
	for _, lang := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(lang, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(lang))
			badge := trf("models.catalog.spot.frontier_badge", "floor", 70)
			meta := trf("models.catalog.spot.frontier_meta", "count", 1)
			headroom := trf("models.catalog.spot.headroom", "context", "32K", "free", "12.0")
			tip := tr("models.catalog.spot.frontier_tip")
			if strings.TrimSpace(tip) == "" || tip == "models.catalog.spot.frontier_tip" {
				t.Fatalf("missing models.catalog.spot.frontier_tip in %s", lang)
			}
			if lang == l10n.LanguageZhHans {
				for _, forbidden := range []string{"帕累托前沿", "非支配解"} {
					if strings.Contains(badge, forbidden) || strings.Contains(meta, forbidden) {
						t.Fatalf("zh-Hans frontier headline still contains jargon %q: badge=%q meta=%q", forbidden, badge, meta)
					}
				}
				if strings.Contains(headroom, "记忆") || !strings.Contains(headroom, "上下文") {
					t.Fatalf("zh-Hans headroom must use 上下文 instead of 记忆: %q", headroom)
				}
			} else {
				for _, forbidden := range []string{"Pareto", "non-dominated"} {
					if strings.Contains(badge, forbidden) || strings.Contains(meta, forbidden) {
						t.Fatalf("en frontier headline still contains jargon %q: badge=%q meta=%q", forbidden, badge, meta)
					}
				}
			}

			s := readyState("overview")
			snap := inferyard.ModelCatalogSnapshot{
				Frontier: catalog.RecommendationFrontier{
					QualityFloor: 0.70,
					Points: []catalog.FrontierPoint{
						{FamilyID: "qwen3-8b", ArtifactID: "qwen3-8b-q4", Engine: "llama-cpp", Roles: []string{catalog.FrontierRoleBalanced}},
					},
				},
				Families: []inferyard.ModelCatalogFamily{
					{
						ID:    "qwen3-8b",
						Title: "Qwen3 8B",
						Variants: []inferyard.ModelCatalogVariant{
							{
								ID: "qwen3-8b-q4", Engine: "llama-cpp", Quantization: "Q4_K_M",
								Fit: inferyard.ModelCatalogFit{Level: catalog.FitFits, MemCapBytes: 32 << 30, MemUsedBytes: 8 << 30},
							},
						},
					},
				},
			}
			tt := renderThemed(func() {
				s.renderCatalogFrontier(snap, unifiedCatalogOpts{nodeKey: core.LocalNodeID, targetLabel: tr("models.catalog.local_target")})
			}, 1100, 600)
			defer tt.Close()
			requireTexts(t, tt, badge, meta)
		})
	}
}

func TestWave3QuitDialogMinimizeToTrayAndSettingsGatewayNote(t *testing.T) {
	for _, lang := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run("settings_desc_"+lang, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(lang))
			desc := tr("settings.keep_services.desc")
			if !strings.Contains(desc, "127.0.0.1:11435") {
				t.Fatalf("settings.keep_services.desc (%s) must mention local gateway 127.0.0.1:11435: %q", lang, desc)
			}
		})
	}

	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	svc := runningStandaloneSvc("svc-a", "Qwen3-8B-Q4.gguf", "llama.cpp", "llama-cpp", 8192, 8081)
	s := readyState("services")
	s.managedServices, s.engineState = []core.EngineState{svc}, svc
	minCalls, quitCalls, closeCalls := 0, 0, 0
	s.minimizeToTrayNow = func() error { minCalls++; return nil }
	s.quitDialog.quitAppFn = func() { quitCalls++ }
	s.quitDialog.closeWindow = func() { closeCalls++ }

	tt := renderThemed(s.serviceDrawersAndDialogs, 960, 640)
	defer tt.Close()

	s.handleWindowClose(&mygo.CloseEvent{})
	settleFrames(tt)
	minBtnLbl := tr("services.quit_dialog.minimize_to_tray")
	requireRole(t, tt, ui.RoleButton, minBtnLbl)
	overlayClickSettle(t, tt, minBtnLbl)
	if minCalls != 1 || quitCalls != 0 || closeCalls != 0 || s.quitDialog.open {
		t.Fatalf("minimize-to-tray action mismatch: min=%d quit=%d close=%d open=%v", minCalls, quitCalls, closeCalls, s.quitDialog.open)
	}

	s.trayUnavailable = true
	s.handleWindowClose(&mygo.CloseEvent{})
	settleFrames(tt)
	requireNoRole(t, tt, ui.RoleButton, minBtnLbl)
}

func TestWave3ClientsDetailLosslessHintRouteAliasAndUnlinkedCLIJump(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	badgeZh := tr("services.gateway.badge.current")
	if !strings.Contains(badgeZh, "默认路由") || !strings.Contains(badgeZh, "current") {
		t.Fatalf("zh services.gateway.badge.current = %q, want localized default route label", badgeZh)
	}
	if badgeEn := l10n.T(l10n.LanguageEn, "services.gateway.badge.current"); !strings.Contains(badgeEn, "Default route") || !strings.Contains(badgeEn, "current") {
		t.Fatalf("en services.gateway.badge.current = %q, want localized default route label", badgeEn)
	}
	if got := formatClientRouteDisplay("current"); got != tr("services.gateway.badge.current") {
		t.Fatalf("formatClientRouteDisplay(current) = %q, want %q", got, tr("services.gateway.badge.current"))
	}

	s := readyState("services")
	s.servicesTab = servicesTabClients
	s.cliLink.loaded = true
	s.cliLink.status = core.CLILinkStatus{State: core.CLILinkNotInstalled}
	s.gatewayStatus = core.GatewayStatus{
		Running: true,
		BaseURL: "http://127.0.0.1:11435/v1",
		Routes:  []core.GatewayRoute{{ModelID: "qwen3-8b", DisplayName: "Qwen3 8B", IsCurrent: true}},
	}
	s.clients.statuses = []core.ClientStatus{
		{
			ClientID: "codex", DisplayName: "Codex", Kind: clientconnect.ClientKindCLI,
			Installed: true, Configured: true, CanConfigure: true, CanLaunch: true, CanRestore: true,
			Phase: clientconnect.PhaseReady,
		},
	}
	s.clients.detailOpen, s.clients.detailID = true, "codex"

	tt := renderThemed(s.view, 680, 820)
	defer tt.Close()
	settleFrames(tt)

	requireTexts(t, tt,
		tr("services.clients.inspector.lossless_hint"),
		"inferyard launch codex",
		tr("services.clients.cli_link_action"),
	)
	overlayClickSettle(t, tt, tr("services.clients.cli_link_action"))
	if s.selected != "settings" || s.settingsTab != settingsTabDesktop || s.clients.detailOpen {
		t.Fatalf("CLI link jump failed: selected=%q tab=%d detailOpen=%v", s.selected, s.settingsTab, s.clients.detailOpen)
	}
}

func TestWave3SettingsCLIConflictRecoveryHint(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := readyState("settings")
	s.service = &core.Service{}
	s.cliLink.loaded = true
	s.cliLink.status = core.CLILinkStatus{
		State:      core.CLILinkConflict,
		ActivePath: "/usr/local/bin/inferyard",
		Conflicts:  []core.CLIConflictEntry{{Path: "/usr/local/bin/inferyard", CanTakeover: false}},
	}
	tt := renderThemed(s.cliSettingRow, 920, 260)
	defer tt.Close()
	wantCmd := cliConflictInspectCommand()
	if !hasTextContaining(tt, wantCmd) {
		t.Fatalf("expected conflict recovery hint mentioning %q", wantCmd)
	}
}

func TestWave3CommunitySharePreviewIneligibleErrorsAndMySpace(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	errCases := []struct {
		raw  string
		want string
	}{
		{"diagnostic_run_not_eligible", "reports.community.error_diagnostic"},
		{"ineligible_agent_outcome: timeout", "reports.community.error_agent_ineligible"},
		{"retired_agent_scenario: radix-v1", "reports.community.error_retired_scenario"},
		{"unknown_artifact: custom.gguf", "reports.community.error_unknown_artifact"},
		{"run_not_sealed", "reports.community.error_not_sealed"},
		{"external_extension_not_submittable: ext:foo", "reports.community.error_external_suite"},
		{"original_evidence_hash_mismatch: events.jsonl", "reports.community.error_evidence"},
	}
	for _, tc := range errCases {
		if got := classifyProjectShareError(errors.New(tc.raw)); got != tc.want {
			t.Fatalf("classifyProjectShareError(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if msg := tr(tc.want); msg == "" || msg == tc.want {
			t.Fatalf("missing l10n message for %q", tc.want)
		}
	}

	t.Setenv("INFERYARD_AUTH_PATH", t.TempDir()+"/auth.json")
	t4SignInSharer(t, "alex")
	runDir := t4WriteSealedRun(t, "phase2.v2", "", nil)
	run := core.ReportRun{
		Source:    inferyard.StudioSource{RunID: "run-w3", Path: runDir},
		Model:     "SmolLM2 135M Instruct",
		Facets:    inferyard.StudioFacets{BundleLabel: "zh-core-v3 · 3.1.0"},
		Profile:   inferyard.StudioProfile{Engine: inferyard.StudioEngine{Adapter: "llama_cpp", Backend: "metal", Family: ptr("llama-cpp")}, Machine: inferyard.StudioMachine{CPU: ptr("Apple M4 Max"), MemoryTotalBytes: ptr(int64(64) << 30)}},
		Dashboard: inferyard.StudioDashboard{Quality: inferyard.StudioQuality{StudioCounts: inferyard.StudioCounts{Numerator: ptr(int64(9)), Denominator: ptr(int64(10))}, Complete: true}, Throughput: &inferyard.StudioThroughput{DecodeTokensPerSecond: ptr(78.4)}},
	}

	sEligible := readyState("reports")
	tt := renderThemed(func() { sEligible.renderReportCommunityShare(ui.Column(), runDir, &run) }, 960, 520)
	requireTexts(t, tt, tr("reports.community.redaction_summary"), tr("reports.community.preview_toggle"))
	overlayClickSettle(t, tt, tr("reports.community.preview_toggle"))
	requireTexts(t, tt, "Apple M4 Max", "78.4")
	tt.Close()

	diagRun := run
	diagRun.Diagnostic = true
	ttDiag := renderThemed(func() { readyState("reports").renderReportCommunityShare(ui.Column(), runDir, &diagRun) }, 960, 320)
	requireTexts(t, ttDiag, tr("reports.community.ineligible_diagnostic"))
	requireNoTexts(t, ttDiag, tr("reports.community.share_button"), tr("reports.community.heading"))
	ttDiag.Close()

	sSpace := readyState("space")
	sSpace.community.authLoaded = true
	sSpace.community.authStatus = community.AuthStatus{Authenticated: true, UserID: "id-alex", GitHubLogin: "alex"}
	sSpace.community.space.ownerUserID = "id-alex"
	sSpace.community.space.loadedForUserID = "id-alex"
	sSpace.community.space.submissions = []community.MySubmission{
		{ID: 11, ArtifactID: "qwen3-8b-q4", Engine: "llama-cpp", Backend: "metal", Suite: "zh-core", BundleVersion: "3.1.0", Status: "rejected", RejectReason: "missing evidence", Visibility: "public"},
		{ID: 12, ArtifactID: "qwen3-8b-q4", Engine: "llama-cpp", Backend: "metal", Suite: "zh-core", BundleVersion: "3.1.0", Status: "approved", Visibility: "public"},
	}
	sSpace.community.space.tickets = []community.MyFeedbackTicket{
		{ID: 88, Category: "bug", Title: "Investigation ticket", Status: "investigating"},
	}
	ttSpace := renderThemed(sSpace.spaceView, 1100, 900)
	defer ttSpace.Close()
	if got := countText(ttSpace, tr("community.space.submissions.edit")); got != 1 {
		t.Fatalf("expected exactly 1 edit button (hidden for rejected submission), got %d", got)
	}
	sSpace.community.space.tab = spaceTabFeedback
	bumpTestTester(ttSpace)
	settleFrames(ttSpace)
	requireTexts(t, ttSpace, tr("community.space.feedback.status.investigating"))
	requireNoTexts(t, ttSpace, "investigating")
}

func TestWave3LocalizedCommunityWebURLs(t *testing.T) {
	t.Setenv("INFERYARD_COMMUNITY_WEBSITE_URL", "https://evolocal.ai")
	cases := []struct {
		loc, in, want string
	}{
		{l10n.LanguageZhHans, "https://evolocal.ai/me", "https://evolocal.ai/zh/me"},
		{l10n.LanguageZhHans, "https://evolocal.ai/me#feedback", "https://evolocal.ai/zh/me#feedback"},
		{l10n.LanguageZhHans, "https://evolocal.ai/benchmarks/core?hw=apple-m4", "https://evolocal.ai/zh/benchmarks/core?hw=apple-m4"},
		{l10n.LanguageZhHans, "https://evolocal.ai/u?login=alice", "https://evolocal.ai/zh/u?login=alice"},
		{l10n.LanguageZhHans, "https://evolocal.ai/zh/me", "https://evolocal.ai/zh/me"},
		{l10n.LanguageEn, "https://evolocal.ai/me", "https://evolocal.ai/me"},
		{l10n.LanguageZhHans, "https://github.com/org/repo/issues/1", "https://github.com/org/repo/issues/1"},
	}
	for _, tc := range cases {
		if got := localizedCommunityWebURLFor(tc.loc, tc.in); got != tc.want {
			t.Fatalf("localizedCommunityWebURLFor(%q, %q) = %q, want %q", tc.loc, tc.in, got, tc.want)
		}
	}

	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	lbSub := &leaderboardUIState{tab: leaderboardTabSubmissions}
	if got := leaderboardTabWebURL(lbSub); got != "https://evolocal.ai/zh/benchmarks/submissions" {
		t.Fatalf("leaderboardTabWebURL(submissions, zh) = %q", got)
	}
	lbPel := &leaderboardUIState{tab: leaderboardTabPelican}
	if got := leaderboardTabWebURL(lbPel); got != "https://evolocal.ai/zh/benchmarks/pelican" {
		t.Fatalf("leaderboardTabWebURL(pelican, zh) = %q", got)
	}
}

func TestWave3ChatOutOfRangeFeedbackAndSettingsThinkingLabel(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	sSet := readyState("settings")
	sSet.settingsTab = settingsTabGeneral
	ttSet := renderThemed(sSet.generalSettingsView, 980, 720)
	requireTexts(t, ttSet, tr("settings.reasoning_mode.label"), tr("settings.reasoning_mode.desc"))
	ttSet.Close()

	s, _ := t1ChatState(t, nil)
	s.chat.paramsOpen = true
	tt := renderThemed(func() { s.renderChatParamsBody() }, 420, 760)
	defer tt.Close()

	replaceTextBoxInput(t, tt, tr("chat.params.temperature"), "5.0", false)
	requireTexts(t, tt, tr("chat.params.err.temperature"))
	if s.activeChatSession().Params.Temperature > 2.0 {
		t.Fatalf("out-of-range temperature must not be saved: %v", s.activeChatSession().Params.Temperature)
	}
	tt.Key(0, ui.KeyEnter)
	settleFrames(tt)
	if s.activeChatSession().Params.Temperature != 2.0 || s.chat.tempInput != "2" {
		t.Fatalf("temperature did not clamp on submit: val=%v input=%q", s.activeChatSession().Params.Temperature, s.chat.tempInput)
	}

	replaceTextBoxInput(t, tt, tr("chat.params.top_p"), "0", false)
	requireTexts(t, tt, tr("chat.params.err.top_p"))
	tt.Key(0, ui.KeyEnter)
	settleFrames(tt)
	if s.activeChatSession().Params.TopP != 0.01 {
		t.Fatalf("top_p did not clamp on submit: val=%v input=%q", s.activeChatSession().Params.TopP, s.chat.topPInput)
	}

	replaceTextBoxInput(t, tt, tr("chat.params.max_tokens"), "10", false)
	requireTexts(t, tt, tr("chat.params.err.max_tokens"))
	tt.Key(0, ui.KeyEnter)
	settleFrames(tt)
	if s.activeChatSession().Params.MaxTokens != 64 || s.chat.maxTokensInput != "64" {
		t.Fatalf("max_tokens did not clamp on submit: val=%d input=%q", s.activeChatSession().Params.MaxTokens, s.chat.maxTokensInput)
	}
}
