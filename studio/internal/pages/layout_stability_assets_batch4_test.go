package pages

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func batch4Tester(w, h int, scale float32, fn func(*ui.Context)) *ui.Tester {
	return ui.NewTesterWith(func(c *ui.Context) {
		ui.Themed(c, studioTheme(c)).Fill().Children(func() { fn(c) })
	}, w, h, ui.TesterOptions{Preferences: ui.Preferences{TextScale: scale, ReduceMotion: true}})
}

func requireAccessName(t *testing.T, tt *ui.Tester, name string) ui.AccessInfo {
	t.Helper()
	acc, ok := tt.Access(name)
	if !ok || acc.Bounds.W <= 0 {
		t.Fatalf("missing accessible element %q (ok=%v bounds=%+v)", name, ok, acc.Bounds)
	}
	return acc
}

func assertRectStable(t *testing.T, label string, before, after ui.Rect) {
	t.Helper()
	if !almostEq(before.X, after.X, 0.5) || !almostEq(before.Y, after.Y, 0.5) || !almostEq(before.W, after.W, 0.5) {
		t.Fatalf("%s shifted: %+v -> %+v", label, before, after)
	}
}

func TestLayoutStabilityBatch4CatalogChipsAndEngineSelect(t *testing.T) {
	s := readyState("models")
	st := s.ensureModelCatalogUI()

	curLabels := []string{
		l10n.TR("models.catalog.curation.all"), l10n.TR("models.catalog.curation.verified"), l10n.TR("models.catalog.curation.pending"),
	}
	intLabels := []string{
		l10n.TR("models.catalog.intent.all"), l10n.TR("models.catalog.intent.balanced"), l10n.TR("models.catalog.intent.coding"),
		l10n.TR("models.catalog.intent.fast"), l10n.TR("models.catalog.intent.quality"), l10n.TR("models.catalog.intent.long_context"),
	}

	ttChips := batch4Tester(900, 220, 0, func(c *ui.Context) {
		ui.Column(c).FillWidth().Gap(8).Children(func() {
			s.renderCatalogCurationPills(c, st)
			s.renderCatalogIntentChips(c, st)
		})
	})
	ttChips.Frame()
	capture := func(labels []string) map[string]ui.Rect {
		out := make(map[string]ui.Rect, len(labels))
		for _, lbl := range labels {
			out[lbl] = requireRole(t, ttChips, ui.RoleButton, lbl).Bounds
		}
		return out
	}
	cur0, int0 := capture(curLabels), capture(intLabels)
	for _, id := range []string{"verified", "pending", "all"} {
		st.curationFilter = id
		ttChips.Frame()
		for lbl, got := range capture(curLabels) {
			assertRectStable(t, "curation "+lbl+" ("+id+")", cur0[lbl], got)
		}
	}
	for _, id := range []string{"balanced", "coding", "fast", "quality", "long_context", "all"} {
		st.intentFilter = id
		ttChips.Frame()
		for lbl, got := range capture(intLabels) {
			assertRectStable(t, "intent "+lbl+" ("+id+")", int0[lbl], got)
		}
	}

	// Engine select fixed width across oMLX / PolyStrata / llama-cpp / all.
	ttSel := batch4Tester(640, 120, 0, func(c *ui.Context) {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			s.renderCatalogEngineSelect(c, st)
			ui.Box(c).Size(60, 28).Label("engine-select-sib")
		})
	})
	st.engineFilter = "omlx"
	ttSel.Frame()
	engName := l10n.TR("models.catalog.engine.label")
	trig0 := requireRole(t, ttSel, ui.RolePopUpButton, engName).Bounds
	sibX0 := requireAccessName(t, ttSel, "engine-select-sib").Bounds.X
	for _, eng := range []string{"strata", "polystrata", "llama-cpp", "all", "omlx"} {
		st.engineFilter = eng
		ttSel.Frame()
		trig1 := requireRole(t, ttSel, ui.RolePopUpButton, engName).Bounds
		sibX1 := requireAccessName(t, ttSel, "engine-select-sib").Bounds.X
		if !almostEq(trig0.W, trig1.W, 0.5) || !almostEq(sibX0, sibX1, 0.5) {
			t.Fatalf("engine select shifted for %s: trigW %.1f->%.1f sibX %.1f->%.1f", eng, trig0.W, trig1.W, sibX0, sibX1)
		}
	}

	// Family card evidence column height stays stable with or without SpeedTPS.
	passed, total, speed := 112, 120, 48.6
	fam := inferyard.ModelCatalogFamily{
		ID: "qwen3-8b", Title: "Qwen3 8B", Publisher: "Qwen", Params: "8B", Architecture: "dense", CurationTier: "verified",
		Summary: inferyard.LocalizedText{En: "General purpose model."},
		BestVariant: inferyard.ModelCatalogVariant{
			ID: "qwen3-8b-q4", Engine: "llama-cpp", Quantization: "Q4_K_M", DownloadBytes: 5 << 30,
			Fit:      inferyard.ModelCatalogFit{Level: "fits", MemUsedBytes: 6 << 30, MemCapBytes: 16 << 30, MemRatio: 0.375},
			Evidence: &inferyard.ModelCatalogEvidence{Passed: &passed, Total: &total, SpeedTPS: &speed},
		},
	}
	fam.Variants = []inferyard.ModelCatalogVariant{fam.BestVariant}
	ttCard := batch4Tester(480, 320, 0, func(c *ui.Context) {
		ui.Column(c).Width(420).Children(func() {
			ui.Column(c).FillWidth().Label("catalog-family-card-host").Children(func() {
				s.renderCatalogFamilyCard(c, fam, unifiedCatalogOpts{nodeKey: "local"})
			})
		})
	})
	ttCard.Frame()
	hWithSpeed := requireAccessName(t, ttCard, "catalog-family-card-host").Bounds.H
	fam.BestVariant.Evidence = &inferyard.ModelCatalogEvidence{Passed: &passed, Total: &total}
	ttCard.Frame()
	if hNoSpeed := requireAccessName(t, ttCard, "catalog-family-card-host").Bounds.H; hWithSpeed <= 0 || !almostEq(hWithSpeed, hNoSpeed, 0.5) {
		t.Fatalf("catalog family card height jumped without SpeedTPS: %.1f -> %.1f", hWithSpeed, hNoSpeed)
	}
}

func TestLayoutStabilityBatch4PaginationActiveTwoDigitZeroShift(t *testing.T) {
	page, totalPages := 9, 12
	scope := l10n.TR("models.section.installed_models")
	nextLbl := l10n.TR("models.pagination.next") + " · " + scope
	pLbl := func(p int) string { return l10n.TRf("models.pagination.page_btn_label", "page", p) + " · " + scope }

	tt := batch4Tester(680, 120, 0, func(c *ui.Context) {
		ui.Column(c).Width(640).Children(func() {
			modelCardPaginationBar(c, "installed-pager", &page, totalPages, totalPages*6)
		})
	})
	tt.Frame()
	base := map[string]ui.Rect{
		"p10":  requireRole(t, tt, ui.RoleButton, pLbl(10)).Bounds,
		"p11":  requireRole(t, tt, ui.RoleButton, pLbl(11)).Bounds,
		"p12":  requireRole(t, tt, ui.RoleButton, pLbl(12)).Bounds,
		"next": requireRole(t, tt, ui.RoleButton, nextLbl).Bounds,
	}
	for _, nextPage := range []int{10, 11, 9} {
		page = nextPage
		tt.Frame()
		assertRectStable(t, "p10", base["p10"], requireRole(t, tt, ui.RoleButton, pLbl(10)).Bounds)
		assertRectStable(t, "p11", base["p11"], requireRole(t, tt, ui.RoleButton, pLbl(11)).Bounds)
		assertRectStable(t, "p12", base["p12"], requireRole(t, tt, ui.RoleButton, pLbl(12)).Bounds)
		assertRectStable(t, "next", base["next"], requireRole(t, tt, ui.RoleButton, nextLbl).Bounds)
	}
}

func TestLayoutStabilityBatch4StandalonePreparingAndBadge(t *testing.T) {
	defer setActiveFontSize(core.FontSizeDefault)
	setActiveFontSize(core.FontSizeLarge)

	model := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, Path: "/models/qwen.gguf"}
	eng := core.EngineAsset{Name: "llama-cpp", Family: "llama-cpp", Path: "/engines/llama-server"}
	s := newRegistryState("models", []core.EngineAsset{eng}, []core.ModelAsset{model})
	s.checks.Engines[eng.Name] = core.EngineEligibility{State: core.EngineCheckEligible, Family: "llama-cpp"}

	var wantSz float32
	tt := batch4Tester(640, 140, 1.5, func(c *ui.Context) {
		wantSz = squareIconButtonSize(c)
		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			s.renderModelStandalonePrimaryAction(c, model, len(s.standaloneEngineOptions(model)) > 0)
			s.renderModelStandaloneBadge(c, model)
			ui.Box(c).Size(40, 20).Label("standalone-badge-sib")
		})
	})
	tt.Frame()
	tt.Frame()
	if wantSz <= 28 {
		t.Fatalf("expected scaled Large font squareIconButtonSize > 28, got %.1f", wantSz)
	}
	idleBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("common.start")+" · "+model.Name).Bounds

	s.standalone.setPreparing(model.Name, true)
	tt.Frame()
	prepBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("models.serve.badge.preparing")+" · "+model.Name).Bounds
	badgeSibX0 := requireAccessName(t, tt, "standalone-badge-sib").Bounds.X
	if !almostEq(prepBtn.W, wantSz, 0.5) || !almostEq(prepBtn.H, wantSz, 0.5) || !almostEq(prepBtn.W, idleBtn.W, 0.5) {
		t.Fatalf("preparing button mismatch at scaled Large font: prep=%+v idle=%+v wantSz=%.1f", prepBtn, idleBtn, wantSz)
	}

	s.standalone.setPreparing(model.Name, false)
	for _, stName := range []string{"starting", "running", "stopping"} {
		svc := runningStandaloneSvc("svc-1", model.Name, eng.Name, "llama-cpp", 8192, 48861)
		svc.State = stName
		s.managedServices = []core.EngineState{svc}
		tt.Frame()
		if x := requireAccessName(t, tt, "standalone-badge-sib").Bounds.X; !almostEq(x, badgeSibX0, 0.5) {
			t.Fatalf("standalone badge shifted sibling on %s: %.1f -> %.1f", stName, badgeSibX0, x)
		}
	}
	s.managedServices = nil
	s.standalone.setLastError(model.Name, core.Err("start_failed"))
	tt.Frame()
	if x := requireAccessName(t, tt, "standalone-badge-sib").Bounds.X; !almostEq(x, badgeSibX0, 0.5) {
		t.Fatalf("standalone badge shifted sibling on failed: %.1f -> %.1f", badgeSibX0, x)
	}
}

func TestLayoutStabilityBatch4DownloadTaskCardAndETA(t *testing.T) {
	for _, tc := range []struct {
		sec  float64
		want string
	}{{5, "05s"}, {65, "1m 05s"}, {3665, "1h 01m"}} {
		if got := formatDownloadETA(tc.sec); got != tc.want {
			t.Fatalf("formatDownloadETA(%.0f) = %q, want %q", tc.sec, got, tc.want)
		}
	}

	s := readyState("downloads")
	totalBytes, rate := int64(4_800_000_000), 45_200_000.0
	task := core.DownloadTask{
		TaskId: "dl-1", Kind: "model", DisplayName: "Qwen3-8B-Q4_K_M.gguf", OutName: "Qwen3-8B-Q4_K_M.gguf",
		State: "downloading", DownloadedBytes: 12_000_000, TotalBytes: &totalBytes, BytesPerSecond: &rate,
	}
	tt := batch4Tester(820, 320, 0, func(c *ui.Context) {
		ui.Column(c).Width(760).Children(func() {
			ui.Column(c).FillWidth().Label("download-card-host").Children(func() { s.downloadTaskCard(c, task) })
			ui.Row(c).Shrink(0).MinWidth(downloadActionSlotWidth(c, false)).MinHeight(tokens(c).Control.MD).
				Justify(ui.End).AlignItems(ui.Center).Gap(tokens(c).Density.Row).
				Label("download-action-slot").Children(func() { s.downloadActions(c, task) })
		})
	})
	tt.Frame()
	h0 := requireAccessName(t, tt, "download-card-host").Bounds.H
	slotW0 := requireAccessName(t, tt, "download-action-slot").Bounds.W
	cancelBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("common.action.cancel_download")).Bounds
	badgeW0 := requireAccessName(t, tt, stateLabel("downloading")).Bounds.W

	task.DownloadedBytes, rate = 987_654_321, 123_456_789.0
	tt.Frame()
	if h1 := requireAccessName(t, tt, "download-card-host").Bounds.H; !almostEq(h1, h0, 0.5) {
		t.Fatalf("downloadTaskCard bounced height on live tick: %.1f -> %.1f", h0, h1)
	}

	for _, stName := range []string{"done", "failed", "cancelled"} {
		task.State, task.BytesPerSecond = stName, nil
		tt.Frame()
		if bw := requireAccessName(t, tt, stateLabel(stName)).Bounds.W; !almostEq(bw, badgeW0, 0.5) {
			t.Fatalf("download badge width shifted on %s: %.1f -> %.1f", stName, badgeW0, bw)
		}
		if sw := requireAccessName(t, tt, "download-action-slot").Bounds.W; !almostEq(sw, slotW0, 1.0) {
			t.Fatalf("download action slot shifted on %s: %.1f -> %.1f", stName, slotW0, sw)
		}
		if stName != "done" {
			dismiss := requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · "+task.DisplayName).Bounds
			if !almostEq(dismiss.X+dismiss.W, cancelBtn.X+cancelBtn.W, 1.5) {
				t.Fatalf("download action right edge shifted on %s: %.1f -> %.1f", stName, cancelBtn.X+cancelBtn.W, dismiss.X+dismiss.W)
			}
		}
	}

	polyTask := core.DownloadTask{TaskId: "poly-1", Kind: "polystrata", DisplayName: "PolyStrata Runtime", State: "downloading"}
	ttPoly := batch4Tester(820, 260, 0, func(c *ui.Context) {
		ui.Column(c).Width(760).Children(func() { s.polystrataDownloadTaskCard(c, polyTask) })
	})
	ttPoly.Frame()
	requireRole(t, ttPoly, ui.RoleButton, l10n.TR("downloads.polystrata.cancel_install"))
	polyTask.State = "done"
	ttPoly.Frame()
	requireNoRole(t, ttPoly, ui.RoleButton, l10n.TR("downloads.polystrata.cancel_install"))
	requireAccessName(t, ttPoly, l10n.TR("downloads.badge.installed"))
}

func TestLayoutStabilityBatch4ModelDrawerSourceAndEngineUpdateBadge(t *testing.T) {
	s := readyState("models")
	entry := core.CatalogEntry{
		ID: "test-gguf", Kind: core.CatalogModel, Title: "Qwen3-8B", Format: "gguf",
		URL:       "https://huggingface.co/Qwen/Qwen3-8B-GGUF/resolve/main/qwen3-8b.gguf",
		MirrorURL: "https://modelscope.cn/models/Qwen/Qwen3-8B-GGUF/resolve/master/qwen3-8b.gguf",
		Bytes:     5 << 30, SHA256: "abc123",
	}
	src, sizeText := core.DownloadSourceHuggingFace, catalogHumanSize(entry.Bytes)
	ttSrc := batch4Tester(520, 260, 0, func(c *ui.Context) {
		ui.Column(c).Width(480).Children(func() {
			u, lbl := modelCatalogSource(entry, src)
			s.renderCatalogModelDrawerSource(c, catalogModelDrawerOpts{
				drawerKey: "test-model-drawer", entry: entry, source: &src, copyURL: func(string) {}, copySHA: func(string) {},
			}, u, lbl)
		})
	})
	ttSrc.Frame()
	sizeHF := requireAccessName(t, ttSrc, sizeText).Bounds
	src = core.DownloadSourceModelScope
	ttSrc.Frame()
	if sizeMS := requireAccessName(t, ttSrc, sizeText).Bounds; !almostEq(sizeHF.X, sizeMS.X, 0.5) {
		t.Fatalf("model drawer size badge shifted on source toggle: %.1f -> %.1f", sizeHF.X, sizeMS.X)
	}

	eng := core.EngineAsset{Name: "llama-cpp", Family: "llama-cpp", Version: "b5000", Path: "/engines/llama-server"}
	s.engineUpdates = map[string]core.EngineUpdateInfo{
		eng.Name: {HasUpdate: true, LatestVersion: "b5200", Family: "llama-cpp", ReleaseID: "b5200"},
	}
	ttUpd := batch4Tester(480, 100, 0, func(c *ui.Context) {
		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			s.renderEngineUpdateBadge(c, eng)
			ui.Box(c).Size(40, 20).Label("eng-update-badge-sib")
		})
	})
	ttUpd.Frame()
	sibX0 := requireAccessName(t, ttUpd, "eng-update-badge-sib").Bounds.X
	availW := requireAccessName(t, ttUpd, l10n.TRf("models.engine.update_available", "version", "b5200")).Bounds.W
	s.downloads = []core.DownloadTask{{TaskId: "upd-1", Kind: "engine_update", State: "downloading", DisplayName: eng.Name, OutName: eng.Name}}
	ttUpd.Frame()
	sibX1 := requireAccessName(t, ttUpd, "eng-update-badge-sib").Bounds.X
	updW := requireAccessName(t, ttUpd, l10n.TR("models.engine.action.updating")).Bounds.W
	if !almostEq(availW, updW, 0.5) || !almostEq(sibX0, sibX1, 0.5) {
		t.Fatalf("engine update badge shifted: W %.1f->%.1f sibX %.1f->%.1f", availW, updW, sibX0, sibX1)
	}

	rs := readyState("engines")
	node := core.NodeSnapshot{Online: true, Record: core.NodeRecord{NodeID: "node-mac", DisplayName: "Mac Mini", Platform: "darwin/arm64"}}
	rs.nodes.catalog = []core.EngineFamilyCatalog{{
		ID: "polystrata", Name: "PolyStrata", Description: "Managed setup engine",
		Releases: []core.EngineRelease{{
			ID: "rel-1", Version: "0.2.26", Channel: core.ReleaseStable, Recommended: true,
			Builds: []core.EnginePlatformBuild{{
				ID: "build-cli", Platform: nodeTargetPlatform(node), Variant: "metal", AcquireMode: core.EngineAcquireManagedSetup,
				Artifacts: []core.EngineArtifact{{Role: "source", Filename: "strata.tar.gz", URL: "https://example.invalid/strata.tar.gz"}},
			}},
		}},
	}}
	rs.nodes.remoteEngineDetails = "polystrata"
	ttRem := batch4Tester(900, 720, 0, func(c *ui.Context) { rs.remoteEngineDrawer(c, node) })
	ttRem.Frame()
	if btn, ok := ttRem.AccessByRole(ui.RoleButton, l10n.TR("nodes.lib.cli_setup_badge")); !ok || !btn.Disabled {
		t.Fatalf("expected disabled non-installable remoteEngineDrawer CTA, got ok=%v btn=%+v", ok, btn)
	}
}
