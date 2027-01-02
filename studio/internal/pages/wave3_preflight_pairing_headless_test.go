package pages

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

func TestWave3ThinkingHintAndScorerRootCauseDisplay(t *testing.T) {
	for _, lang := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(lang, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(lang))
			hint := tr("dashboard.candidate.reasoning_mode_hint")
			if lang == l10n.LanguageZhHans {
				if !strings.Contains(hint, "延迟") || !strings.Contains(hint, "token") {
					t.Fatalf("zh thinking hint must mention latency & token budget: %q", hint)
				}
			} else {
				low := strings.ToLower(hint)
				if !strings.Contains(low, "latency") || !strings.Contains(low, "token") {
					t.Fatalf("en thinking hint must mention latency & token budget: %q", hint)
				}
			}
			for _, code := range []string{"thinking_tag_leak", "thinking_budget_exhausted"} {
				msg, ok := humanKnownFor(lang, code)
				if !ok || strings.TrimSpace(msg) == "" || msg == code {
					t.Fatalf("humanKnownFor(%s, %q) = (%q, %v), want localized text", lang, code, msg, ok)
				}
				if got := localizeRuleCheckMessage(code); got == code || strings.TrimSpace(got) == "" {
					t.Fatalf("localizeRuleCheckMessage(%q) in %s returned raw %q", code, lang, got)
				}
			}
		})
	}

	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	checks := []core.RuleCheck{
		{Rule: "score_verdict", Label: "Score verdict", Passed: false, Message: "thinking_tag_leak"},
		{Rule: "thinking_budget_exhausted", Label: "thinking_budget_exhausted", Passed: false, Message: "thinking_budget_exhausted"},
	}
	tt := renderThemed(func() { renderRuleChecksPanel("wave3-rc", checks, false) }, 820, 520)
	defer tt.Close()
	requireTexts(t, tt, tr("err.thinking_tag_leak"), tr("err.thinking_budget_exhausted"))
}

func TestWave3AgentBenchETAAndBundleWorkloadPelicanUnscored(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama"}
	mod := core.ModelAsset{Name: "Qwen3-8B-Q4.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(262144)), Path: "/models/qwen.gguf"}
	s := newRegistryState("benchmarks", []core.EngineAsset{eng}, []core.ModelAsset{mod})
	s.engine, s.model = eng.Name, mod.Name
	w := s.ensureAgentBenchWorkspace()
	w.selected = true
	w.driversLoaded = true
	w.drivers = []inferyard.AgentDriverInfo{{ID: "dima", DisplayName: "Dima", Available: true, Version: "0.2.0"}}
	w.agentID = "dima"

	for _, tier := range []int{inferyard.AgentInteractionTier128K, inferyard.AgentInteractionTier200K, inferyard.AgentInteractionTier256K} {
		w.context = tier
		minM, maxM := agentContextTierETARange(tier)
		if minM <= 0 || maxM <= minM {
			t.Fatalf("invalid agent ETA range for tier %d: %d-%d", tier, minM, maxM)
		}
		tt := renderThemed(func() { _ = s.agentBenchSelection() }, 960, 720)
		wantETA := trf("agent_bench.select.eta_summary", "min", minM, "max", maxM, "timeout", agentBenchTimeoutMinutes)
		requireTexts(t, tt, wantETA)
		tt.Close()
	}

	s.selectedBundles = map[string]bool{inferyard.DefaultBundleCore: true}
	bundles := []inferyard.BundleProgress{
		{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing"},
		{Bundle: inferyard.DefaultBundleOSOps, Phase: "candidate_missing"},
		{Bundle: inferyard.DefaultBundleVision, Phase: "candidate_missing"},
		{Bundle: inferyard.DefaultBundlePelican, Phase: "candidate_missing"},
	}
	ttB := renderThemed(func() {
		s.renderBundlePicker("w3-bundle-", "w3-req", bundles, false, 1)
	}, 1200, 700)
	defer ttB.Close()

	requireTexts(t, ttB,
		tr("dashboard.bundle.badge_unscored"),
		trf("dashboard.bundle.predicts_workload", "workload", tr("dashboard.bundle.workload_core")),
		trf("dashboard.bundle.predicts_workload", "workload", tr("dashboard.bundle.workload_os_ops")),
		trf("dashboard.bundle.predicts_workload", "workload", tr("dashboard.bundle.workload_vision")),
		trf("dashboard.bundle.predicts_workload", "workload", tr("dashboard.bundle.workload_pelican")),
	)
}

func TestWave3ManagedResumeDialogDefaultAndAdvancedAttach(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := readyState("benchmarks")
	src := core.RunSummary{RunId: "run-w3-res", Path: "/ws/results/batch/runs/run-w3-res", Resumable: true, Status: "partial"}
	s.resumeSource = &src

	tt := renderThemed(s.resumeDialog, 960, 720)
	defer tt.Close()

	requireTexts(t, tt, tr("dashboard.resume.managed_default_desc"), tr("dashboard.resume.advanced_attach_fold"))
	requireNoTexts(t, tt, tr("dashboard.resume.endpoint_label"), tr("dashboard.resume.pid_label"))

	overlayClickSettle(t, tt, tr("dashboard.resume.advanced_attach_fold"))
	requireTexts(t, tt, tr("dashboard.resume.endpoint_label"), tr("dashboard.resume.pid_label"))
}

func TestWave3PairingErrorsAndWaitOver15sTroubleshooting(t *testing.T) {
	codes := []string{
		"pairing_code_invalid",
		"pairing_code_locked",
		"pairing_expired",
		"pair_rejected",
		"node_cert_revoked",
	}
	for _, lang := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		for _, code := range codes {
			msg, ok := humanKnownFor(lang, code)
			if !ok || strings.TrimSpace(msg) == "" || msg == code {
				t.Fatalf("humanKnownFor(%s, %q) = (%q, %v), want localized error", lang, code, msg, ok)
			}
		}
	}

	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	now := time.Date(2027, 1, 2, 12, 0, 30, 0, time.UTC)
	prevClock := pairingClock
	pairingClock = func() time.Time { return now }
	t.Cleanup(func() { pairingClock = prevClock })
	s := readyState("overview")
	s.nodes.addOpen = true
	s.nodes.pairMode = 0
	s.nodes.pairing = &remote.PairingSession{
		Code:          "123456",
		FormattedCode: "123-456",
		CLICommand:    "inferyardd node join 123-456",
		CreatedAt:     now.Add(-5 * time.Second),
		ExpiresAt:     now.Add(5 * time.Minute),
	}

	tt := renderThemed(s.addNodeDialog, 960, 760)
	defer tt.Close()
	requireNoTexts(t, tt, tr("nodes.pairing.troubleshoot_title"))

	s.nodes.pairing.CreatedAt = now.Add(-20 * time.Second)
	bumpTestTester(tt)
	settleFrames(tt)
	requireTexts(t, tt, tr("nodes.pairing.troubleshoot_title"))
	if !hasTextContaining(tt, "48860") || !hasTextContaining(tt, "--tsnet") {
		t.Fatalf("expected pairing troubleshooting strip to mention default port 48860 and --tsnet")
	}
	s.nodes.pairing.CandidateAddrs = []string{"192.168.1.10:49123"}
	bumpTestTester(tt)
	settleFrames(tt)
	if !hasTextContaining(tt, "49123") {
		t.Fatalf("expected pairing troubleshooting strip to show active session port 49123")
	}

	overlayClickSettle(t, tt, tr("nodes.pairing.troubleshoot_switch_tsnet"))
	if s.nodes.pairMode != 2 {
		t.Fatalf("expected switch-to-tsnet action to set pairMode=2, got %d", s.nodes.pairMode)
	}
}

func TestWave3SweepABBALeaningGlossaryAndOOMFallback(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	sweepKeys := []string{
		"sweep.strata.progress.abba_baseline_drift",
		"sweep.strata.progress.abba_failed",
		"sweep.strata.progress.abba_leaning",
		"sweep.strata.progress.abba_no_gain",
		"sweep.strata.progress.abba_thermal_carryover",
		"sweep.strata.progress.abba_washout",
		"sweep.strata.progress.budget_exhausted_confirm",
		"sweep.strata.progress.confirming_abba",
		"sweep.strata.result.leaning",
		"sweep.strata.result.leaning_desc",
		"sweep.strata.result.leaning_drift",
		"sweep.strata.result.leaning_drift_desc",
		"sweep.strata.result.leaning_thermal",
		"sweep.strata.result.leaning_thermal_desc",
	}
	for _, k := range sweepKeys {
		val := tr(k)
		if strings.Contains(val, "ABBA") || strings.Contains(strings.ToLower(val), "leaning") {
			t.Fatalf("zh key %s still exposes raw ABBA/leaning jargon: %q", k, val)
		}
	}

	for _, check := range [][2]string{
		{"community.leaderboard.filter.suite", "题包"},
		{"community.leaderboard.filter.include_smoke", "冒烟"},
		{"sweep.stage.benchmark", "评测"},
		{"sweep.stage.smoke", "预检"},
		{"dashboard.preflight.ready_summary", "预检"},
		{"models.launch.rescue.switch_node", "节点"},
		{"nodes.overview.assets_heading", "节点"},
	} {
		if strings.Contains(tr(check[0]), check[1]) {
			t.Fatalf("zh key %s still contains forbidden glossary term %q: %q", check[0], check[1], tr(check[0]))
		}
	}
	if !strings.Contains(tr("dashboard.memory_rescue.stop_services"), "GiB") {
		t.Fatalf("dashboard.memory_rescue.stop_services must use GiB: %q", tr("dashboard.memory_rescue.stop_services"))
	}
	if splashMsg := tr("err.splash_draft_snapshot_missing"); strings.Contains(splashMsg, "显式传入 --draft-model") {
		t.Fatalf("err.splash_draft_snapshot_missing should be softened for Studio users: %q", splashMsg)
	}

	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	huge := core.ModelAsset{Name: "Qwen3-32B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(34) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-32B-Q8_0.gguf"}
	s := newLOCA24TestState("benchmarks", []core.EngineAsset{eng}, []core.ModelAsset{huge}, c2Snap16G14Free)
	s.device.Snapshot = json.RawMessage(c2Snap16G14Free)
	s.benchFlowOpen = true
	s.engine, s.model = eng.Name, huge.Name
	s.progress = &inferyard.WorkspaceProgress{NextAction: "prepare_candidate", Bundles: []inferyard.BundleProgress{{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing"}}}
	s.selectedBundles = map[string]bool{inferyard.DefaultBundleCore: true}

	tt := renderThemed(s.view, 1280, 1400)
	defer tt.Close()
	browseLbl := tr("dashboard.memory_rescue.browse_smaller")
	requireRole(t, tt, ui.RoleButton, browseLbl)
	overlayClickSettle(t, tt, browseLbl)
	if s.selected != "models" || s.modelsTab != modelsTabRecommended {
		t.Fatalf("browse smaller models action failed: selected=%q modelsTab=%d", s.selected, s.modelsTab)
	}
}
