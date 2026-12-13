package pages

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func settleScreenMotion(tt *ui.Tester) {
	tt.Frame()
	tt.Advance(600 * time.Millisecond)
	tt.Frame()
}

func assertIntermediateBetween(t *testing.T, label string, start, mid, end float32) {
	t.Helper()
	lo, hi := min(start, end), max(start, end)
	if hi-lo < 4 {
		t.Fatalf("%s did not move meaningfully: start=%.1f end=%.1f", label, start, end)
	}
	if mid <= lo+0.5 || mid >= hi-0.5 {
		t.Fatalf("%s snapped instead of easing: start=%.1f mid=%.1f end=%.1f", label, start, mid, end)
	}
}

func TestScreenMotionSweepThinkingToggleAndRound2Collapse(t *testing.T) {
	// #20: Combo launcher keeps Context/Speed Floor columns fixed when Thinking toggles,
	// hides promote_k when Thinking is off, and eases Round-2 axes + measure-only caption.
	s := sweepLauncherBaseState()
	l := s.sweepState()
	l.combo.init()
	l.combo.engines["llama.cpp"] = true
	l.combo.models["tiny.gguf"] = true
	s.reasoningMode = core.ReasoningModeOn

	tt := motionTester(1180, 1400, func(c *ui.Context) {
		ui.Column(c).Width(1040).Gap(12).Children(func() { s.sweepModeSwitch(c) })
	})
	settleScreenMotion(tt)

	ctxLbl, floorLbl := l10n.TR("sweep.combo.context"), l10n.TR("sweep.speed_floor.label")
	startLbl := l10n.TR("sweep.action.start")
	ctx0, floor0 := requireFind(t, tt, ctxLbl), requireFind(t, tt, floorLbl)
	belowOn := requireRole(t, tt, ui.RoleButton, startLbl).Bounds.Y

	s.reasoningMode = core.ReasoningModeOff
	tt.Frame()
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	belowMid := requireRole(t, tt, ui.RoleButton, startLbl).Bounds.Y
	assertClose(t, "combo context X", ctx0.X, requireFind(t, tt, ctxLbl).X, 0.5)
	assertClose(t, "combo speed_floor X", floor0.X, requireFind(t, tt, floorLbl).X, 0.5)

	tt.Advance(600 * time.Millisecond)
	tt.Frame()
	belowOff := requireRole(t, tt, ui.RoleButton, startLbl).Bounds.Y
	requireNoTexts(t, tt, l10n.TR("sweep.combo.promote_k"))
	requireTexts(t, tt, l10n.TR("sweep.combo.measure_only"))
	assertClose(t, "combo context X settled", ctx0.X, requireFind(t, tt, ctxLbl).X, 0.5)
	assertClose(t, "combo speed_floor X settled", floor0.X, requireFind(t, tt, floorLbl).X, 0.5)
	assertIntermediateBetween(t, "combo round2 collapse", belowOn, belowMid, belowOff)

	// Params launcher: toggling Thinking eases measure_only caption instead of snapping axes below.
	sParams := sweepLauncherState()
	sParams.reasoningMode = core.ReasoningModeOn
	ttP := motionTester(980, 1200, func(c *ui.Context) {
		ui.Column(c).Width(900).Gap(12).Children(func() { sParams.sweepSelection(c) })
	})
	settleScreenMotion(ttP)
	axesLbl := l10n.TR("sweep.section.axes")
	py0 := requireFind(t, ttP, axesLbl).Y

	sParams.reasoningMode = core.ReasoningModeOff
	ttP.Frame()
	ttP.Advance(50 * time.Millisecond)
	ttP.Frame()
	pyMid := requireFind(t, ttP, axesLbl).Y
	ttP.Advance(500 * time.Millisecond)
	ttP.Frame()
	assertIntermediateBetween(t, "params measure_only reveal", py0, pyMid, requireFind(t, ttP, axesLbl).Y)
}

func TestScreenMotionReportCommunityShareStability(t *testing.T) {
	// #21: Sign-in busy hold keeps idle width; signed-in controls stay mounted across busy/retry;
	// note toggle width, counter width, note collapse, and error updates stay stable.
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	s := shareFixture(t)
	run := &s.openedReport.index.Runs[0]
	src := &shareSource{manifest: "m-stability-1", dir: run.Source.Path, reportRun: run}

	// Signed-out busyHoldButton width stays locked when signingIn toggles.
	ttOut := testUI(func(c *ui.Context) {
		ui.Column(c).Width(760).Children(func() { s.renderCommunityShare(c, src) })
	}, 800, 260)
	ttOut.Frame()
	ttOut.Frame()
	signInLbl := l10n.TR("settings.community.sign_in")
	in0 := requireRole(t, ttOut, ui.RoleButton, signInLbl).Bounds
	s.community.signingIn = true
	ttOut.Frame()
	ttOut.Advance(450 * time.Millisecond)
	ttOut.Frame()
	in1 := requireRole(t, ttOut, ui.RoleButton, signInLbl).Bounds
	assertClose(t, "community sign_in busy width", in0.W, in1.W, 1.0)
	s.community.signingIn = false

	// Signed-in stability checks with ReduceMotion: false.
	signInSharer(t, "alex-lab")
	tt := motionTester(920, 420, func(c *ui.Context) {
		ui.Column(c).Width(840).Gap(8).Children(func() {
			s.renderCommunityShare(c, src)
			ui.Box(c.Key("probe-share-below")).FillWidth().Height(12).Label("probe-share-below").Transition(siblingPositionTransition(c))
		})
	})
	settleScreenMotion(tt)

	shareLbl, addNoteLbl := l10n.TR("reports.community.share_button"), l10n.TR("reports.community.add_note")
	hideNoteLbl, editNoteLbl := l10n.TR("reports.community.hide_note"), l10n.TR("reports.community.edit_note")
	anonLbl := l10n.TR("reports.community.visibility_anonymous")

	submit0 := requireRole(t, tt, ui.RoleButton, shareLbl).Bounds
	noteBtn0 := requireRole(t, tt, ui.RoleButton, addNoteLbl).Bounds
	seg0 := requireFind(t, tt, anonLbl)
	belowClosed := requireAccessName(t, tt, "probe-share-below").Bounds.Y

	// Opening note eases container height and keeps note toggle + submit button fixed in place.
	key := shareKey{project: community.SupabaseURL(), userID: "id-alex-lab", manifest: src.manifest}
	share := s.community.shares[key]
	share.noteOpen = true
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	belowMid := requireAccessName(t, tt, "probe-share-below").Bounds.Y
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	assertIntermediateBetween(t, "community note reveal", belowClosed, belowMid, requireAccessName(t, tt, "probe-share-below").Bounds.Y)

	noteBtnHide := requireRole(t, tt, ui.RoleButton, hideNoteLbl).Bounds
	assertClose(t, "note toggle Add->Hide width", noteBtn0.W, noteBtnHide.W, 0.5)
	assertClose(t, "submit button X Add->Hide", submit0.X, requireRole(t, tt, ui.RoleButton, shareLbl).Bounds.X, 0.5)

	// Counter right-aligned fixed width: 9 -> 10 -> 100 chars never shifts note TextBox width.
	noteFieldLbl := l10n.TR("reports.community.note_label")
	share.note = strings.Repeat("a", 9)
	tt.Frame()
	input9 := requireRole(t, tt, ui.RoleTextField, noteFieldLbl).Bounds
	share.note = strings.Repeat("a", 10)
	tt.Frame()
	input10 := requireRole(t, tt, ui.RoleTextField, noteFieldLbl).Bounds
	share.note = strings.Repeat("a", 100)
	tt.Frame()
	input100 := requireRole(t, tt, ui.RoleTextField, noteFieldLbl).Bounds
	assertClose(t, "note input width 9->10", input9.W, input10.W, 0.5)
	assertClose(t, "note input width 9->100", input9.W, input100.W, 0.5)

	// Closing note with non-empty text switches to Edit Note with identical width.
	share.noteOpen = false
	settleScreenMotion(tt)
	assertClose(t, "note toggle Add->Edit width", noteBtn0.W, requireRole(t, tt, ui.RoleButton, editNoteLbl).Bounds.W, 0.5)

	// Busy state keeps sibling controls mounted & submit CTA width locked (no ~300px -> ~110px collapse).
	share.busy = true
	settleScreenMotion(tt)
	submitBusy := requireRole(t, tt, ui.RoleButton, l10n.TR("reports.community.submitting"))
	if !submitBusy.Disabled {
		t.Fatal("expected busy submit CTA disabled")
	}
	assertClose(t, "submit CTA width while busy", submit0.W, submitBusy.Bounds.W, 0.5)
	assertClose(t, "submit CTA X while busy", submit0.X, submitBusy.Bounds.X, 0.5)
	assertClose(t, "visibility segment X while busy", seg0.X, requireFind(t, tt, anonLbl).X, 0.5)
	if !requireRole(t, tt, ui.RoleButton, editNoteLbl).Disabled {
		t.Fatal("expected note toggle disabled while busy")
	}

	// Retry label keeps identical submit width; changing error key does not bounce layout.
	share.busy, share.problem = false, "reports.community.error_limit"
	settleScreenMotion(tt)
	assertClose(t, "submit CTA width share->retry", submit0.W, requireRole(t, tt, ui.RoleButton, l10n.TR("reports.community.retry")).Bounds.W, 0.5)
	errY0 := requireAccessName(t, tt, "probe-share-below").Bounds.Y
	share.problem = "reports.community.error_network"
	tt.Frame()
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	assertClose(t, "community error swap no bounce", errY0, requireAccessName(t, tt, "probe-share-below").Bounds.Y, 2.0)
}

func TestScreenMotionShareCardDialogWidthZoomRankAndTemplateSlot(t *testing.T) {
	// #16 & #22: studioDialogWidth matches Frame-1/Frame-2 hint; Zoom button stays mounted
	// when preview==nil and locks width across zoom<->edit; template check slot keeps text width fixed;
	// Rank-by eases smoothly when switching to Leaderboard.
	restore := l10n.SetTestLocale(l10n.LanguageEn)
	defer restore()
	s := readyState("reports")
	runs := sampleBatchRuns()
	s.openShareCard(nil, buildBatchReportShareCard(l10n.LanguageEn, runs, 0, "Apple M4 Pro"))

	var hints []float32
	ttHint := testUI(func(c *ui.Context) {
		winW, winH := c.Size()
		metrics := shareCardDialogMetrics{
			modalW:   min(float32(1040), max(float32(320), winW-64)),
			previewH: min(float32(504), max(float32(240), winH-244)),
		}
		open := true
		studioDialogWidth(c.Key("share-card-hint-check"), &open, components.DialogOptions{Label: "Export"}, metrics.modalW, func(panel ui.Element) {
			panel.Children(func() {
				hints = append(hints, estimatedContentWidth(c))
				ui.Box(c).FillWidth().Height(20)
			})
		})
	}, 1120, 800)
	ttHint.Frame()
	ttHint.Frame()
	if len(hints) < 2 || !almostEq(hints[0], hints[1], 0.5) {
		t.Fatalf("share card dialog Frame-1/Frame-2 width hint mismatch: %v", hints)
	}
	st := s.shareCard
	savedPreview := st.preview
	st.preview, st.rendering = nil, true

	tt := motionTester(1120, 820, func(c *ui.Context) { s.shareCardDialog(c) })
	settleScreenMotion(tt)

	zoomLbl, editLbl := l10n.T(l10n.LanguageEn, "share_card.dialog.zoom"), l10n.T(l10n.LanguageEn, "share_card.dialog.edit")
	zoomNil := requireRole(t, tt, ui.RoleButton, zoomLbl)
	if !zoomNil.Disabled {
		t.Fatal("expected Zoom button disabled while preview is nil")
	}

	st.preview, st.rendering = savedPreview, false
	tt.Frame()
	zoomReady := requireRole(t, tt, ui.RoleButton, zoomLbl)
	if zoomReady.Disabled {
		t.Fatal("expected Zoom button enabled once preview renders")
	}
	assertClose(t, "zoom button W nil->ready", zoomNil.Bounds.W, zoomReady.Bounds.W, 0.5)
	assertClose(t, "zoom button X nil->ready", zoomNil.Bounds.X, zoomReady.Bounds.X, 0.5)

	st.zoomed = true
	tt.Frame()
	editBtn := requireRole(t, tt, ui.RoleButton, editLbl)
	assertClose(t, "zoom->edit button W", zoomReady.Bounds.W, editBtn.Bounds.W, 0.5)
	assertClose(t, "zoom->edit button X", zoomReady.Bounds.X, editBtn.Bounds.X, 0.5)
	st.zoomed = false
	settleScreenMotion(tt)

	// Template check slot: switching active template does not shrink label text width.
	paretoLbl, ratioLbl := l10n.T(l10n.LanguageEn, "share_card.template.pareto"), l10n.T(l10n.LanguageEn, "share_card.field.ratio")
	paretoTxt0, ratioY0 := requireFind(t, tt, paretoLbl), requireFind(t, tt, ratioLbl).Y

	st.opts.Template = shareTemplatePareto
	tt.Frame()
	assertClose(t, "template label W inactive->active", paretoTxt0.W, requireFind(t, tt, paretoLbl).W, 0.5)

	// Switching to Leaderboard reveals Rank-by with smooth motion on Ratio Y.
	st.opts.Template = shareTemplateLeaderboard
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	ratioYMid := requireFind(t, tt, ratioLbl).Y
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	assertIntermediateBetween(t, "share card Rank-by reveal", ratioY0, ratioYMid, requireFind(t, tt, ratioLbl).Y)
}

func TestScreenMotionEngineGroupSlotsAndCleanupCollapse(t *testing.T) {
	// #23: Async engine update detection & default toggle never shift adjacent action buttons;
	// cleanup bar collapse eases sub-rows smoothly with ReduceMotion: false.
	engines := []core.EngineAsset{
		{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Version: "0.32.2", Managed: true, Deletable: true, IsDefault: true, Path: "/ws/engines/mlx-0.32.2/installation.json"},
		{Name: "mlx-lm · 0.31.1", Family: "mlx-lm", Version: "0.31.1", Managed: true, Deletable: true, Path: "/ws/engines/mlx-0.31.1/installation.json"},
		{Name: "vLLM · 0.34.0", Family: "vllm", Version: "0.34.0", Managed: true, Deletable: true, IsDefault: true, Path: "/ws/engines/vllm-0.34.0/installation.json"},
	}
	s := newRegistryState("engines", engines, nil)
	s.engineUpdates = map[string]core.EngineUpdateInfo{}
	// Pin the host: vLLM has no Windows catalog build, so its install-another-version button is hidden there.
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	expanded := map[string]bool{"mlx-lm": true}
	var cleanPending pendingEngineCleanup
	var deletePending pendingAssetDelete

	render := func(c *ui.Context) {
		st := enginesTabState{
			reg: s.registry, expandedGroups: expanded,
			cleanupPending: &cleanPending, pending: &deletePending,
		}
		ui.Column(c).Width(980).Children(func() { s.renderInstalledEngineGroupsList(c, st) })
	}

	tt := motionTester(1040, 900, render)
	settleScreenMotion(tt)

	vllmPlusLbl := l10n.TRf("models.engine.action.install_other_version_label", "name", "vLLM")
	mlxToggleLbl := l10n.TRf("models.engine.collapse_versions_label", "name", "mlx-lm", "count", "2")
	sub031DelLbl := l10n.TRf("models.action.delete_label", "name", "mlx-lm · 0.31.1")
	sub032DelLbl := l10n.TRf("models.action.delete_label", "name", "mlx-lm · 0.32.2")
	vllmPlus0, mlxToggle0 := requireFind(t, tt, vllmPlusLbl), requireFind(t, tt, mlxToggleLbl)
	sub031Del0, sub032Del0 := requireFind(t, tt, sub031DelLbl), requireFind(t, tt, sub032DelLbl)
	assertClose(t, "default vs non-default delete X parity", sub031Del0.X, sub032Del0.X, 0.5)

	// Async engine update arrives for both vLLM and mlx-lm: adjacent icons stay locked at exact X!
	s.engineUpdates["vLLM · 0.34.0"] = core.EngineUpdateInfo{
		Engine: "vLLM · 0.34.0", Family: "vllm", InstalledVersion: "0.34.0", LatestVersion: "0.35.0",
		DownloadURL: "https://example.invalid/vllm.tgz", Action: core.EngineUpdateActionDownload, HasUpdate: true,
	}
	s.engineUpdates["mlx-lm · 0.31.1"] = core.EngineUpdateInfo{
		Engine: "mlx-lm · 0.31.1", Family: "mlx-lm", InstalledVersion: "0.31.1", LatestVersion: "0.33.0",
		DownloadURL: "https://example.invalid/mlx.tgz", Action: core.EngineUpdateActionDownload, HasUpdate: true,
	}
	settleScreenMotion(tt)
	assertClose(t, "vLLM + button X after async update", vllmPlus0.X, requireFind(t, tt, vllmPlusLbl).X, 0.5)
	assertClose(t, "mlx toggle X after async update", mlxToggle0.X, requireFind(t, tt, mlxToggleLbl).X, 0.5)
	assertClose(t, "sub 0.31.1 delete X after async update", sub031Del0.X, requireFind(t, tt, sub031DelLbl).X, 0.5)

	// Pinning 0.31.1 as default shifts 0px on tail actions and eases cleanup bar collapse smoothly.
	sub031Y0 := requireFind(t, tt, "0.31.1").Y
	s.registry.Engines[0].IsDefault, s.registry.Engines[1].IsDefault = false, true
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	sub031YMid := requireFind(t, tt, "0.31.1").Y
	assertClose(t, "sub 0.31.1 delete X after default toggle", sub031Del0.X, requireFind(t, tt, sub031DelLbl).X, 0.5)
	assertClose(t, "sub 0.32.2 delete X after default toggle", sub032Del0.X, requireFind(t, tt, sub032DelLbl).X, 0.5)
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	assertIntermediateBetween(t, "engine group cleanup bar collapse", sub031Y0, sub031YMid, requireFind(t, tt, "0.31.1").Y)
}

func TestScreenMotionEnvPopoverPrimaryAndNestedNotices(t *testing.T) {
	// #24: Sidebar environment popover primary button locks width across Cancel/Retry/Resume
	// so the adjacent Config button never shifts; nested notices in collapseReveal do not double-bounce.
	s := readyState("overview")
	s.ready.Workspace.Initialized = false
	s.sidebarEnvOpen = true
	s.envState = core.EnvironmentState{
		Phase: core.EnvPhaseRunning, Cancelable: true,
		Steps: []core.SetupStep{{ID: core.StepDirectories, Status: core.StepRunning}},
	}
	tt := motionTester(640, 420, func(c *ui.Context) {
		ui.Column(c).Width(240).Children(func() { s.sidebarEnvironmentRow(c) })
	})
	settleScreenMotion(tt)

	cfgLbl := l10n.TR("env.action.config")
	cfgRunning := requireRole(t, tt, ui.RoleButton, cfgLbl).Bounds
	cancelBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("common.cancel")).Bounds

	s.envState.Phase = core.EnvPhaseFailed
	settleScreenMotion(tt)
	assertClose(t, "env popover primary W Cancel->Retry", cancelBtn.W, requireRole(t, tt, ui.RoleButton, l10n.TR("common.retry")).Bounds.W, 0.5)
	assertClose(t, "env popover Config X Cancel->Retry", cfgRunning.X, requireRole(t, tt, ui.RoleButton, cfgLbl).Bounds.X, 0.5)

	s.envState.Phase = core.EnvPhaseCancelled
	settleScreenMotion(tt)
	assertClose(t, "env popover primary W Cancel->Resume", cancelBtn.W, requireRole(t, tt, ui.RoleButton, l10n.TR("env.action.resume_setup")).Bounds.W, 0.5)
	assertClose(t, "env popover Config X Cancel->Resume", cfgRunning.X, requireRole(t, tt, ui.RoleButton, cfgLbl).Bounds.X, 0.5)

	// Nested notice without double collapse: sweepStartRow confirm message update keeps stable height.
	sSw := sweepLauncherState()
	sSw.syncSweepSelection()
	sSw.sweepState().confirmServices = []string{"svc-alpha"}
	ttSw := motionTester(760, 260, func(c *ui.Context) {
		ui.Column(c).Width(700).Gap(8).Children(func() {
			sSw.sweepStartRow(c)
			ui.Box(c.Key("probe-sw-below")).FillWidth().Height(12).Label("probe-sw-below").Transition(siblingPositionTransition(c))
		})
	})
	settleScreenMotion(ttSw)
	requireFind(t, ttSw, l10n.TRf("sweep.confirm.services", "services", "svc-alpha"))
	swY0 := requireAccessName(t, ttSw, "probe-sw-below").Bounds.Y
	sSw.sweepState().confirmServices = []string{"svc-beta"}
	ttSw.Frame()
	ttSw.Advance(60 * time.Millisecond)
	ttSw.Frame()
	requireFind(t, ttSw, l10n.TRf("sweep.confirm.services", "services", "svc-beta"))
	assertClose(t, "sweepStartRow confirm update no bounce", swY0, requireAccessName(t, ttSw, "probe-sw-below").Bounds.Y, 1.0)

	// services_params_view formatHint notice update keeps explicit key without exit/re-enter bounce.
	sPar := newRegistryState("services", []core.EngineAsset{{Name: "llama.cpp", Family: "llama-cpp"}, {Name: "mlx-lm", Family: "mlx-lm"}}, nil)
	sPar.serviceParams.engine = "llama.cpp"
	engOpts := sPar.availableStandaloneEngineOptions()
	ttPar := motionTester(680, 260, func(c *ui.Context) {
		ui.Column(c).Width(600).Gap(8).Children(func() {
			sPar.renderServiceParamsCascade(c, engOpts)
			ui.Box(c.Key("probe-par-below")).FillWidth().Height(12).Label("probe-par-below").Transition(siblingPositionTransition(c))
		})
	})
	settleScreenMotion(ttPar)
	parY0 := requireAccessName(t, ttPar, "probe-par-below").Bounds.Y
	sPar.serviceParams.engine = "mlx-lm"
	ttPar.Frame()
	ttPar.Advance(60 * time.Millisecond)
	ttPar.Frame()
	assertClose(t, "serviceParams formatHint notice swap no bounce", parY0, requireAccessName(t, ttPar, "probe-par-below").Bounds.Y, 1.0)
}

func TestScreenMotionChatHistoryStaggerAndStreamingMarkdownTable(t *testing.T) {
	// #25: Deleting a session in Chat History drawer eases remaining rows via staggerColumn;
	// streaming markdown paragraph->table transition keeps stable block key & eases height.
	now := time.Now()
	s := readyState("chat")
	s.chat.historyOpen = true
	s.chat.sessions = []core.ChatSession{
		{ID: "s-1", Title: "Alpha Session", UpdatedAt: now.Add(-2 * time.Minute)},
		{ID: "s-2", Title: "Beta Session", UpdatedAt: now.Add(-5 * time.Minute)},
		{ID: "s-3", Title: "Gamma Session", UpdatedAt: now.Add(-9 * time.Minute)},
	}
	s.chat.activeSessionID = "s-1"

	ttHist := motionTester(1040, 720, func(c *ui.Context) { s.renderChatHistoryDrawer(c) })
	settleScreenMotion(ttHist)

	betaY0 := requireFind(t, ttHist, "Beta Session").Y
	s.chat.sessions = s.chat.sessions[1:]
	ttHist.Frame()
	ttHist.Advance(50 * time.Millisecond)
	ttHist.Frame()
	betaYMid := requireFind(t, ttHist, "Beta Session").Y
	ttHist.Advance(600 * time.Millisecond)
	ttHist.Frame()
	assertIntermediateBetween(t, "chat history row delete slide", betaY0, betaYMid, requireFind(t, ttHist, "Beta Session").Y)

	// Streaming markdown table: paragraph header line -> table with rows eases following block smoothly.
	raw := "| Model | Decode |\n\nSummary paragraph below table."
	ttMD := motionTester(760, 480, func(c *ui.Context) {
		ui.Column(c).Width(680).Gap(10).Children(func() { s.renderChatMarkdownBlocks(c, "msg-stream", raw) })
	})
	settleScreenMotion(ttMD)
	mdY0 := requireFind(t, ttMD, "Summary paragraph below table.").Y

	raw = "| Model | Decode |\n| --- | --- |\n| Qwen3-8B | 68.4 tok/s |\n| Qwen3-14B | 42.1 tok/s |\n\nSummary paragraph below table."
	ttMD.Frame()
	ttMD.Advance(50 * time.Millisecond)
	ttMD.Frame()
	mdYMid := requireFind(t, ttMD, "Summary paragraph below table.").Y
	ttMD.Advance(500 * time.Millisecond)
	ttMD.Frame()
	assertIntermediateBetween(t, "streaming markdown table height ease", mdY0, mdYMid, requireFind(t, ttMD, "Summary paragraph below table.").Y)
}
