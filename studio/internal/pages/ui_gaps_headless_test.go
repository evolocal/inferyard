package pages

import (
	"context"
	"image"
	"image/color"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func uiGapCountChromaticPixels(img image.Image, r ui.Rect, minChroma int) int {
	b := img.Bounds()
	x0, y0 := max(b.Min.X, int(math.Floor(float64(r.X)))), max(b.Min.Y, int(math.Floor(float64(r.Y))))
	x1, y1 := min(b.Max.X, int(math.Ceil(float64(r.X+r.W)))), min(b.Max.Y, int(math.Ceil(float64(r.Y+r.H))))
	count := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			px := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
			if int(max(px.R, max(px.G, px.B))-min(px.R, min(px.G, px.B))) >= minChroma {
				count++
			}
		}
	}
	return count
}

func assertRectInViewport(t *testing.T, label string, r ui.Rect, vpW, vpH float32) {
	t.Helper()
	if r.W <= 0 || r.H <= 0 || r.X < 0 || r.Y < 0 || r.X+r.W > vpW+1 || r.Y+r.H > vpH+1 {
		t.Fatalf("%s bounds %+v invalid or clipped outside %.0fx%.0f", label, r, vpW, vpH)
	}
}

func seedOrgAvatarCatalogSnapshot() inferyard.ModelCatalogSnapshot {
	fitOpt := inferyard.ModelCatalogFit{Level: catalog.FitOptimal, Backend: "metal", MemUsedBytes: 8 << 30, MemCapBytes: 36 << 30, MemRatio: 0.22, ReasonCode: "optimal_headroom"}
	fitGood := inferyard.ModelCatalogFit{Level: catalog.FitFits, Backend: "metal", MemUsedBytes: 12 << 30, MemCapBytes: 36 << 30, MemRatio: 0.33, ReasonCode: "fits_recommended_context"}
	mkVar := func(id, title, pub, quant, url string, bytes int64, fit inferyard.ModelCatalogFit) inferyard.ModelCatalogVariant {
		return inferyard.ModelCatalogVariant{
			ID: id, Title: catalog.LocalizedText{En: title, ZhHans: title}, Publisher: pub, Engine: "llama-cpp",
			Format: "gguf", Quantization: quant, DownloadBytes: bytes, RecommendedContext: 8192, CurationTier: "verified", URL: url, Fit: fit,
		}
	}
	vPrism := mkVar("model-bonsai-2.5-27b-ptq1", "Ternary-Bonsai-2.5-27B", "PrismML", "PTQ1_0", "https://huggingface.co/prism-ml/Ternary-Bonsai-2.5-27B-GGUF/resolve/main/Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", 7<<30, fitOpt)
	vAtomic := mkVar("model-qwen4-35b-a3b-uncensored-atomicchat", "Qwen4-35B-A3B-Uncensored", "AtomicChat", "Q4_K_M", "https://huggingface.co/AtomicChat/Qwen4-35B-A3B-Uncensored-GGUF/resolve/main/Qwen4-35B-A3B-Uncensored-Q4_K_M.gguf", 11<<30, fitGood)
	vBart := mkVar("model-qwen3-8b-bartowski-q4km", "Qwen3-8B-Q4_K_M", "bartowski", "Q4_K_M", "https://huggingface.co/bartowski/Qwen3-8B-GGUF/resolve/main/Qwen3-8B-Q4_K_M.gguf", 5<<30, fitOpt)
	fams := []inferyard.ModelCatalogFamily{
		{ID: "bonsai-2.5-27b", Title: "Ternary-Bonsai-2.5-27B", Publisher: "PrismML", BaseModel: "Qwen3.8-27B", Params: "27B", Architecture: "qwen3", CurationTier: "verified", BestVariant: vPrism, Variants: []inferyard.ModelCatalogVariant{vPrism}},
		{ID: "qwen4-35b-a3b-uncensored", Title: "Qwen4-35B-A3B-Uncensored", Publisher: "Community", BaseModel: "Qwen4-35B-A3B", Params: "35B-A3B", Architecture: "qwen4_moe", CurationTier: "verified", BestVariant: vAtomic, Variants: []inferyard.ModelCatalogVariant{vAtomic}},
		{ID: "qwen3-8b-bartowski", Title: "Qwen3-8B", Publisher: "Qwen", Params: "8B", Architecture: "qwen3", CurationTier: "verified", BestVariant: vBart, Variants: []inferyard.ModelCatalogVariant{vBart}},
	}
	return inferyard.ModelCatalogSnapshot{
		Families: fams,
		Spotlight: catalog.Spotlight{
			Primary: &inferyard.ModelCatalogSpotlightPick{FamilyID: "bonsai-2.5-27b", Role: "primary"},
			SidePicks: []inferyard.ModelCatalogSpotlightPick{
				{FamilyID: "qwen4-35b-a3b-uncensored", Role: "fast"},
				{FamilyID: "qwen3-8b-bartowski", Role: "coding"},
			},
		},
	}
}

func TestOrgAvatarAndDerivedOriginHeadless(t *testing.T) {
	// Confirm chosen manifest keys decode real embedded PNG bitmaps (not SVG/monogram).
	for _, org := range []string{"bartowski", "prism-ml", "PrismML", "AtomicChat"} {
		if _, _, hasSVG := resolveBrandOrgIcon(org); hasSVG {
			t.Fatalf("%q unexpectedly resolved to SVG instead of PNG avatar", org)
		}
		if bmp, ok := resolveBrandOrgAvatar(org); !ok || bmp == nil {
			t.Fatalf("expected embedded PNG avatar for %q", org)
		}
	}

	eng := core.EngineAsset{Name: "llama-cpp · Metal", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	snap := seedOrgAvatarCatalogSnapshot()
	bartModel := core.ModelAsset{
		Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(8192)),
		Path: "/models/Qwen3-8B-Q4_K_M.gguf", SourceURL: "https://huggingface.co/bartowski/Qwen3-8B-GGUF/resolve/main/Qwen3-8B-Q4_K_M.gguf",
	}
	prismModel := core.ModelAsset{
		Name: "Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(7 << 30)), ContextLength: ptr(int64(8192)),
		Path: "/models/Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", SourceURL: snap.Families[0].BestVariant.URL,
	}
	const vpW, vpH = 1280, 1400

	t.Run("installed_models_tab", func(t *testing.T) {
		s := newRegistryState("models", []core.EngineAsset{eng}, []core.ModelAsset{bartModel, prismModel})
		s.device.Snapshot = []byte(testAppleSiliconSnapshot)
		s.markModelsTabManual(modelsTabInstalled)
		tt := renderThemed(s.view, vpW, vpH)
		defer tt.Close()
		settleFrames(tt)

		requireTexts(t, tt, "bartowski", trf("models.derived_from", "model", "Qwen3-8B"), "prism-ml", trf("models.derived_from", "model", "Qwen3.8-27B"))
		img := tt.Image()
		for _, title := range []string{"Qwen3-8B-Q4_K_M.gguf", "Ternary-Bonsai-2.5-27B-PTQ1_0.gguf"} {
			card := requireFind(t, tt, title)
			assertRectInViewport(t, title, card, vpW, vpH)
			avatarBox := ui.Rect{X: card.X, Y: card.Y, W: min(card.W, 72), H: min(card.H, 68)}
			if px := uiGapCountChromaticPixels(img, avatarBox, 18); px == 0 {
				t.Fatalf("installed card %q rendered 0 colored PNG avatar pixels in %+v", title, avatarBox)
			}
		}
	})

	t.Run("downloadable_catalog_tab", func(t *testing.T) {
		s := newRegistryState("models", []core.EngineAsset{eng}, nil)
		s.device.Snapshot = []byte(testAppleSiliconSnapshot)
		s.ensureModelCatalogUI().snapshots["local"] = snap
		s.markModelsTabManual(modelsTabDownloadable)
		tt := renderThemed(s.view, vpW, vpH)
		defer tt.Close()
		settleFrames(tt)

		requireTexts(t, tt, "PrismML", trf("models.derived_from", "model", "Qwen3.8-27B"), "AtomicChat", trf("models.derived_from", "model", "Qwen4-35B-A3B"), "bartowski", trf("models.derived_from", "model", "Qwen3-8B"))
		img := tt.Image()
		for _, fam := range snap.Families {
			card := requireFind(t, tt, trf("models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants)))
			assertRectInViewport(t, fam.Title, card, vpW, vpH)
			avatarBox := ui.Rect{X: card.X, Y: card.Y, W: min(card.W, 72), H: min(card.H, 68)}
			if px := uiGapCountChromaticPixels(img, avatarBox, 18); px == 0 {
				t.Fatalf("catalog card %q rendered 0 colored PNG avatar pixels in %+v", fam.Title, avatarBox)
			}
		}
	})

	t.Run("recommended_spotlight", func(t *testing.T) {
		s := newRegistryState("models", []core.EngineAsset{eng}, nil)
		s.device.Snapshot = []byte(testAppleSiliconSnapshot)
		s.ensureModelCatalogUI().snapshots["local"] = snap
		s.markModelsTabManual(modelsTabRecommended)
		tt := renderThemed(s.view, vpW, vpH)
		defer tt.Close()
		settleFrames(tt)

		live := s.launchableSpotlight(snap)
		if live.Spotlight.Primary == nil || len(live.Spotlight.SidePicks) < 2 {
			t.Fatalf("expected primary + 2 side picks, got primary=%+v sidePicks=%+v", live.Spotlight.Primary, live.Spotlight.SidePicks)
		}
		requireTexts(t, tt, "Ternary-Bonsai-2.5-27B", "PrismML", trf("models.derived_from", "model", "Qwen3.8-27B"), "AtomicChat", trf("models.derived_from", "model", "Qwen4-35B-A3B"), "bartowski", trf("models.derived_from", "model", "Qwen3-8B"))
		img := tt.Image()
		primaryFam, _ := findCatalogFamily(live.Families, live.Spotlight.Primary.FamilyID)
		primary := requireFind(t, tt, primaryFam.Title)
		assertRectInViewport(t, "spotlight primary", primary, vpW, vpH)
		if px := uiGapCountChromaticPixels(img, ui.Rect{X: primary.X, Y: primary.Y, W: min(primary.W, 96), H: min(primary.H, 96)}, 18); px == 0 {
			t.Fatalf("spotlight primary card rendered 0 colored PNG avatar pixels in %+v", primary)
		}
		for _, sp := range live.Spotlight.SidePicks {
			fam, _ := findCatalogFamily(live.Families, sp.FamilyID)
			row := requireFind(t, tt, tr("models.catalog.spot."+sp.Role)+" "+fam.Title)
			assertRectInViewport(t, "spotlight side "+fam.Title, row, vpW, vpH)
			if px := uiGapCountChromaticPixels(img, ui.Rect{X: row.X, Y: row.Y, W: min(row.W, 72), H: row.H}, 18); px == 0 {
				t.Fatalf("spotlight side pick %q rendered 0 colored PNG avatar pixels in %+v", fam.Title, row)
			}
		}
	})
}

func TestQuitDialogHeadless(t *testing.T) {
	loc := l10n.LanguageZhHans
	svcA := runningStandaloneSvc("svc-qwen-a", "Qwen3-8B-Q4_K_M.gguf", "llama-cpp · Metal", "llama-cpp", 8192, 8081)
	svcB := runningStandaloneSvc("svc-qwen-b", "Qwen3-14B-Q4_K_M.gguf", "llama-cpp · Metal", "llama-cpp", 8192, 8082)

	t.Run("cancel_and_escape_leave_services_and_app_running", func(t *testing.T) {
		s := readyState("services")
		s.managedServices, s.engineState = []core.EngineState{svcA}, svcA
		closeCalls, quitCalls := 0, 0
		s.quitDialog.closeWindow = func() { closeCalls++ }
		s.quitDialog.quitAppFn = func() { quitCalls++ }

		tt := renderThemed(s.serviceDrawersAndDialogs, 960, 640)
		defer tt.Close()

		s.handleWindowClose(&mygo.CloseEvent{})
		settleFrames(tt)
		if !s.quitDialog.open || s.quitDialog.quitApp {
			t.Fatalf("handleWindowClose state mismatch: %+v", s.quitDialog)
		}
		requireTexts(t, tt, l10n.T(loc, "services.quit_dialog.title"), l10n.Tf(loc, "services.quit_dialog.message", "model", s.serviceModelTitle(svcA)))

		overlayClickSettle(t, tt, l10n.T(loc, "common.cancel"))
		if s.quitDialog.open || s.quitDialog.bypassClose || closeCalls != 0 || quitCalls != 0 || len(s.localStandaloneServices()) != 1 {
			t.Fatalf("Cancel mutated state: dlg=%+v close=%d quit=%d svcs=%d", s.quitDialog, closeCalls, quitCalls, len(s.localStandaloneServices()))
		}

		s.requestTrayQuit()
		settleFrames(tt)
		if !s.quitDialog.open || !s.quitDialog.quitApp {
			t.Fatalf("requestTrayQuit state mismatch: %+v", s.quitDialog)
		}
		tt.Key(0, ui.KeyEscape)
		settleFrames(tt)
		if s.quitDialog.open || s.quitDialog.bypassClose || closeCalls != 0 || quitCalls != 0 {
			t.Fatalf("Escape must dismiss without quitting: dlg=%+v close=%d quit=%d", s.quitDialog, closeCalls, quitCalls)
		}
	})

	t.Run("keep_running_stop_all_and_client_gateway_hint", func(t *testing.T) {
		coreSvc, _ := newTestService(t, core.UserSettings{KeepServicesOnQuit: ptr(false)})
		s := readyState("services")
		s.service = coreSvc
		s.managedServices, s.engineState = []core.EngineState{svcA, svcB}, svcA
		s.clients.statuses = []core.ClientStatus{{ClientID: "codex", DisplayName: "Codex", Installed: true, UsesGateway: true}}
		closeCalls, quitCalls := 0, 0
		s.quitDialog.closeWindow = func() { closeCalls++ }
		s.quitDialog.quitAppFn = func() { quitCalls++ }

		tt := renderThemed(s.serviceDrawersAndDialogs, 960, 640)
		defer tt.Close()

		s.quitDialog.appQuitting = true
		s.handleWindowClose(&mygo.CloseEvent{})
		settleFrames(tt)
		requireTexts(t, tt, l10n.Tf(loc, "services.quit_dialog.message_multi", "count", 2), l10n.T(loc, "services.clients.quit_hint"))

		overlayClickSettle(t, tt, l10n.T(loc, "services.quit_dialog.keep_and_quit"))
		if s.quitDialog.open || !s.quitDialog.bypassClose || quitCalls != 1 || closeCalls != 0 || len(s.localStandaloneServices()) != 2 {
			t.Fatalf("keep_and_quit mismatch: dlg=%+v quit=%d close=%d svcs=%d", s.quitDialog, quitCalls, closeCalls, len(s.localStandaloneServices()))
		}

		s.quitDialog.bypassClose, s.quitDialog.appQuitting = false, false
		s.handleWindowClose(&mygo.CloseEvent{})
		settleFrames(tt)
		overlayClickSettle(t, tt, l10n.T(loc, "services.quit_dialog.stop_all_and_quit"))
		if s.quitDialog.open || !s.quitDialog.bypassClose || closeCalls != 1 || quitCalls != 1 {
			t.Fatalf("stop_all_and_quit mismatch: dlg=%+v close=%d quit=%d", s.quitDialog, closeCalls, quitCalls)
		}
	})

	t.Run("bypass_conditions", func(t *testing.T) {
		sTray := readyState("services")
		sTray.minimizeToTray, sTray.managedServices = true, []core.EngineState{svcA}
		sTray.handleWindowClose(&mygo.CloseEvent{})
		if sTray.quitDialog.open {
			t.Fatal("minimizeToTray without appQuitting should bypass quit dialog")
		}
		sTray.quitDialog.appQuitting = true
		sTray.handleWindowClose(&mygo.CloseEvent{})
		if !sTray.quitDialog.open || !sTray.quitDialog.quitApp {
			t.Fatalf("minimizeToTray with appQuitting should open quitApp dialog: %+v", sTray.quitDialog)
		}

		sBench := readyState("services")
		quitNow := 0
		sBench.quitDialog.quitAppFn = func() { quitNow++ }
		sBench.engineState = core.EngineState{Origin: core.EngineOriginBenchmark, State: "running"}
		sBench.handleWindowClose(&mygo.CloseEvent{})
		sBench.requestTrayQuit()
		if quitNow != 1 || sBench.quitDialog.open {
			t.Fatalf("non-standalone engine should bypass quit dialog: quitNow=%d open=%v", quitNow, sBench.quitDialog.open)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		sCtx := readyState("services")
		sCtx.ctx, sCtx.managedServices = ctx, []core.EngineState{svcA}
		sCtx.handleWindowClose(&mygo.CloseEvent{})
		if sCtx.quitDialog.open {
			t.Fatal("cancelled context must bypass quit dialog")
		}

		closingSvc, _ := newTestService(t, core.UserSettings{})
		if err := closingSvc.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		sClose := readyState("services")
		sClose.service, sClose.managedServices = closingSvc, []core.EngineState{svcA}
		sClose.handleWindowClose(&mygo.CloseEvent{})
		if sClose.quitDialog.open {
			t.Fatal("closing service must bypass quit dialog")
		}
	})
}

func TestLocalServiceLogViewerHeadless(t *testing.T) {
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "llama-server.log")
	initialLog := "llama-server: listening on http://127.0.0.1:8081\nllama-server: offloaded 32/32 layers to Metal\n"
	writeTestFile(t, logPath, []byte(initialLog))

	t.Run("services_overflow_opens_local_log_and_reports_missing_error", func(t *testing.T) {
		prevOpen := openLogPathFunc
		t.Cleanup(func() { openLogPathFunc = prevOpen })
		var opened []string
		var openErr error
		openLogPathFunc = func(p string) error { opened = append(opened, p); return openErr }

		svc := runningStandaloneSvc("svc-log-local", "Qwen3-8B-Q4_K_M.gguf", "llama-cpp · Metal", "llama-cpp", 8192, 8081)
		svc.LogPath = logPath
		s := readyState("services")
		s.managedServices, s.engineState = []core.EngineState{svc}, svc
		tt := renderThemed(s.view, 1200, 1200)
		defer tt.Close()
		settleFrames(tt)

		t2OpenOverflow(t, tt, tr("common.more"), tr("services.card.action.log"))
		if s.serviceLogTargetID != svc.ServiceID || len(opened) != 1 || opened[0] != logPath {
			t.Fatalf("openServiceLog mismatch: target=%q opened=%v", s.serviceLogTargetID, opened)
		}

		openErr = os.ErrNotExist
		t2OpenOverflow(t, tt, tr("common.more"), tr("services.card.action.log"))
		if s.failure == nil || s.failure.Code != "io_error" {
			t.Fatalf("expected io_error failure for missing log, got %+v", s.failure)
		}
		requireTexts(t, tt, trf("common.open_log_failed", "error", os.ErrNotExist.Error()))
	})

	t.Run("local_log_tail_fold_displays_refreshes_and_handles_missing_file", func(t *testing.T) {
		s := readyState("dashboard")
		s.engineState = core.EngineState{State: "failed", LogPath: logPath}
		tt := renderThemed(func() { s.serviceViewWithBar(false) }, 960, 720)
		defer tt.Close()
		settleFrames(tt)

		overlayClickSettle(t, tt, tr("dashboard.engine_log.tail_fold"))
		requireTexts(t, tt, "listening on http://127.0.0.1:8081", "offloaded 32/32 layers to Metal")

		writeTestFile(t, logPath, []byte(initialLog+"llama-server: prompt eval 128 tokens at 94.2 tok/s\n"))
		s.logTails.mu.Lock()
		if ent, ok := s.logTails.entries["engine:"+logPath]; ok {
			ent.fetchedAt = time.Now().Add(-time.Minute)
			s.logTails.entries["engine:"+logPath] = ent
		}
		s.logTails.mu.Unlock()
		settleFrames(tt)
		requireTexts(t, tt, "prompt eval 128 tokens at 94.2 tok/s")

		emptyPath := filepath.Join(logDir, "empty.log")
		writeTestFile(t, emptyPath, nil)
		s.engineState.LogPath = emptyPath
		settleFrames(tt)
		requireTexts(t, tt, tr("dashboard.engine_log.empty"))

		s.engineState.LogPath = filepath.Join(logDir, "missing.log")
		settleFrames(tt)
		if !hasTextContaining(tt, strings.Split(trf("dashboard.engine_log.read_failed", "error", "X"), "X")[0]) {
			t.Fatalf("expected read_failed fallback text, got %v", tt.Texts())
		}
	})

	t.Run("service_log_dialog_copy_toast_close_escape_and_error", func(t *testing.T) {
		s := seedHeadlessNodesState("services", false)
		updates := t2BindRefresh(s, nil)
		logReply, logErr := initialLog, (*core.ApiError)(nil)
		s.nodes.fetchRemoteServiceLogs = func(_, _ string) (string, *core.ApiError) { return logReply, logErr }
		tt := renderThemed(s.view, 1200, 1400)
		defer tt.Close()
		settleFrames(tt)

		t2OpenOverflow(t, tt, tr("common.more"), tr("services.card.action.log"))
		drainNodeUpdates(t, updates, "service log dialog load", func() bool { return strings.Contains(s.nodes.logText, "offloaded 32/32") })
		settleFrames(tt)
		requireTexts(t, tt, "listening on http://127.0.0.1:8081")

		overlayClickSettle(t, tt, tr("common.copy"))
		if tt.Clipboard() != initialLog {
			t.Fatalf("clipboard = %q, want %q", tt.Clipboard(), initialLog)
		}
		requireTexts(t, tt, tr("nodes.copied"))

		tt.Key(0, ui.KeyEscape)
		settleFrames(tt)
		if s.nodes.logOpen {
			t.Fatal("Escape did not dismiss log dialog")
		}

		logReply, logErr = "", &core.ApiError{Code: "io_error", Message: "log file unreadable"}
		t2OpenOverflow(t, tt, tr("common.more"), tr("services.card.action.log"))
		drainNodeUpdates(t, updates, "service log error load", func() bool { return s.nodes.logText == "log file unreadable" })
		settleFrames(tt)
		requireTexts(t, tt, "log file unreadable")
		overlayClickSettle(t, tt, tr("common.close"))
		if s.nodes.logOpen {
			t.Fatal("Close button did not dismiss log dialog")
		}
	})
}

func TestRemoteNodeUpgradeAndCleanConfirmHeadless(t *testing.T) {
	setTestCoreVersion(t, "0.9.5")
	s := seedHeadlessNodesState("overview", false)
	s.nodes.snapshots[1].Record.CLIVersion = "0.9.1"
	updates := t2BindRefresh(s, nil)

	var upgradeIDs, cleanIDs []string
	var upgradeErr *core.ApiError
	s.nodes.upgradeNodeFn = func(_ context.Context, id string) (core.NodeRecord, *core.ApiError) {
		upgradeIDs = append(upgradeIDs, id)
		if upgradeErr != nil {
			return core.NodeRecord{}, upgradeErr
		}
		s.updateViewIfActive(func() {
			s.updateNodeSnap(id, func(sn *core.NodeSnapshot) { sn.Record.CLIVersion = "0.9.5" })
		})
		return core.NodeRecord{NodeID: id, DisplayName: "Win-RTX4090", CLIVersion: "0.9.5"}, nil
	}
	s.nodes.cleanNodeFn = func(_ context.Context, id string) (core.WorkspaceCleanupResult, *core.ApiError) {
		cleanIDs = append(cleanIDs, id)
		return core.WorkspaceCleanupResult{}, nil
	}

	s.openNodeConfig(testWinNodeID)
	tt := renderThemed(s.view, 1280, 1400)
	defer tt.Close()
	settleFrames(tt)

	upgradeLabel := tr("nodes.upgrade.action") + " · Win-RTX4090"
	requireRole(t, tt, ui.RoleButton, upgradeLabel)

	t.Run("upgrade_error_recovery_and_success", func(t *testing.T) {
		upgradeErr = &core.ApiError{Code: "cli_upgrade_failed", Message: "checksum verify failed"}
		click(t, tt, upgradeLabel)
		drainNodeUpdates(t, updates, "upgrade error", func() bool { return !s.busy && s.failure != nil })
		settleFrames(tt)
		if len(upgradeIDs) != 1 || upgradeIDs[0] != testWinNodeID || s.failure == nil || s.failure.Code != "cli_upgrade_failed" {
			t.Fatalf("upgrade error mismatch: ids=%v failure=%+v", upgradeIDs, s.failure)
		}
		requireTexts(t, tt, "checksum verify failed")
		if btn := requireRole(t, tt, ui.RoleButton, upgradeLabel); btn.Disabled {
			t.Fatal("upgrade button should recover and stay enabled after error")
		}

		upgradeErr = nil
		click(t, tt, upgradeLabel)
		drainNodeUpdates(t, updates, "upgrade success", func() bool {
			n, ok := s.findNode(testWinNodeID)
			return !s.busy && ok && n.Record.CLIVersion == "0.9.5"
		})
		settleFrames(tt)
		if len(upgradeIDs) != 2 || upgradeIDs[1] != testWinNodeID || s.failure != nil {
			t.Fatalf("upgrade success mismatch: ids=%v failure=%+v", upgradeIDs, s.failure)
		}
		requireTexts(t, tt, trf("nodes.upgrade.done", "node", "Win-RTX4090", "version", "0.9.5"))
		requireNoRole(t, tt, ui.RoleButton, upgradeLabel)
	})

	t.Run("config_clean_confirm_cancel_then_confirm", func(t *testing.T) {
		openCleanConfirm := func() {
			clickMatchedRole(t, tt, ui.RoleButton, tr("common.more"), true)
			settleFrames(tt)
			clickMatchedRole(t, tt, ui.RoleMenuItem, tr("nodes.settings.clean_current"), true)
			settleFrames(tt)
		}

		openCleanConfirm()
		if !s.nodes.configCleanConfirm {
			t.Fatal("expected configCleanConfirm dialog to open")
		}
		requireTexts(t, tt, trf("nodes.settings.clean_node_title", "node", "Win-RTX4090"), tr("nodes.settings.clean_node_message"))
		overlayClickSettle(t, tt, tr("common.cancel"))
		if s.nodes.configCleanConfirm || len(cleanIDs) != 0 {
			t.Fatalf("Cancel should close confirm without cleaning: open=%v cleanIDs=%v", s.nodes.configCleanConfirm, cleanIDs)
		}

		openCleanConfirm()
		clickMatchedRole(t, tt, ui.RoleButton, tr("nodes.settings.clean_current"), true)
		drainNodeUpdates(t, updates, "remote node clean", func() bool { return !s.busy && len(cleanIDs) == 1 })
		settleFrames(tt)
		if s.nodes.configCleanConfirm || len(cleanIDs) != 1 || cleanIDs[0] != testWinNodeID {
			t.Fatalf("Confirm clean mismatch: open=%v cleanIDs=%v", s.nodes.configCleanConfirm, cleanIDs)
		}
		requireTexts(t, tt, tr("nodes.settings.clean_done"))
	})
}

func TestP0RegressionFixesChatOrderShareCardAndLiveModelSearch(t *testing.T) {
	t.Run("chat_send_on_non_first_session_preserves_session_and_promotes_to_top", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
		}))
		defer srv.Close()

		svc, err := core.New(t.Context(), core.Options{SettingsPath: filepath.Join(t.TempDir(), "settings.json")})
		if err != nil {
			t.Fatalf("core.New: %v", err)
		}
		defer func() { _ = svc.Shutdown(context.Background()) }()

		first := svc.CreateChatSession("tgt-1", core.DefaultChatParams())
		second := svc.CreateChatSession("tgt-1", core.DefaultChatParams())
		snap, apiErr := svc.SendChatMessage(core.ChatSendRequest{
			SessionID: first.ID,
			TargetID:  "tgt-1",
			Endpoint:  srv.URL,
			Model:     "demo",
			Prompt:    "hello older session",
			Params:    core.DefaultChatParams(),
		})
		if apiErr != nil {
			t.Fatalf("SendChatMessage error: %+v", apiErr)
		}
		if len(snap.Sessions) != 2 || snap.Sessions[0].ID != first.ID || snap.Sessions[1].ID != second.ID {
			t.Fatalf("unexpected session order after send: %+v", snap.Sessions)
		}
		if snap.Sessions[0].Params.MaxTokens <= 0 || snap.Sessions[0].Params.Temperature <= 0 {
			t.Fatalf("promoted session params zeroed: %+v", snap.Sessions[0].Params)
		}
		if len(snap.Sessions[0].Messages) < 2 || snap.Sessions[0].Messages[0].Content != "hello older session" {
			t.Fatalf("promoted session missing user/assistant messages: %+v", snap.Sessions[0].Messages)
		}
	})

	t.Run("batch_share_card_selection_preserves_distinct_entries_at_all_indices", func(t *testing.T) {
		mkRun := func(id, model string, passed, total int64) core.ReportRun {
			pVal, tVal := passed, total
			return core.ReportRun{
				Source:    core.ReportSource{RunID: id},
				Model:     model,
				Dashboard: core.ReportDashboard{Quality: core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: &pVal, Denominator: &tVal}, Complete: true}},
			}
		}
		runs := []core.ReportRun{
			mkRun("run-0", "Alpha-7B", 9, 10),
			mkRun("run-1", "Beta-14B", 8, 10),
			mkRun("run-2", "Gamma-32B", 7, 10),
		}
		wantNames := []string{"Alpha-7B", "Beta-14B", "Gamma-32B"}
		for selIdx, wantFirst := range wantNames {
			spec := buildBatchReportShareCard("en", runs, selIdx, "Apple M4")
			if len(spec.Entries) != 3 {
				t.Fatalf("selIdx=%d: want 3 entries, got %d", selIdx, len(spec.Entries))
			}
			if spec.Entries[0].Name != wantFirst {
				t.Fatalf("selIdx=%d: want first entry %q, got %q (all=%+v)", selIdx, wantFirst, spec.Entries[0].Name, spec.Entries)
			}
			seen := map[string]bool{}
			for _, e := range spec.Entries {
				if e.Name == "" || seen[e.Name] {
					t.Fatalf("selIdx=%d: zeroed or duplicated share card entry: %+v", selIdx, spec.Entries)
				}
				seen[e.Name] = true
			}
		}
	})

	t.Run("installed_models_search_filters_live_while_typing", func(t *testing.T) {
		s := readyState("models")
		s.modelsTab = modelsTabInstalled
		sz1, sz2 := int64(256), int64(512)
		s.registry.Models = []core.ModelAsset{
			{Name: "Demo-Small-Q4_K_M.gguf", Format: "gguf", Path: "/m/small.gguf", SizeBytes: &sz1, Available: true},
			{Name: "Demo-LongCtx-Q4_K_M.gguf", Format: "gguf", Path: "/m/long.gguf", SizeBytes: &sz2, Available: true},
		}
		tt := testUI(s.modelsPageView, 1120, 800)
		defer tt.Close()
		requireTexts(t, tt, "Demo-Small-Q4_K_M.gguf", "Demo-LongCtx-Q4_K_M.gguf")
		searchLbl := l10n.T(l10n.LanguageZhHans, "models.search.installed_placeholder")
		replaceTextBoxInput(t, tt, searchLbl, "Demo-Small", false)
		settleFrames(tt)
		requireTexts(t, tt, "Demo-Small-Q4_K_M.gguf")
		requireNoTexts(t, tt, "Demo-LongCtx-Q4_K_M.gguf")
	})
}
