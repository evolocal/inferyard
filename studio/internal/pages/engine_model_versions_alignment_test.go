package pages

import (
	"encoding/json"
	"inferyard/studio/internal/design"
	"math"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func assertCloseFloat(t *testing.T, desc string, got, want, tol float32) {
	t.Helper()
	if diff := math.Abs(float64(got - want)); diff > float64(tol) {
		t.Fatalf("%s: got %.2f, want %.2f (diff=%.2f > tol=%.2f)", desc, got, want, diff, tol)
	}
}

func TestEngineVersionSubRowsAlignTextAndButtons(t *testing.T) {
	for _, lang := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(lang, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(lang))

			engines := []core.EngineAsset{
				{
					Name: "llama-cpp · b13171", Family: "llama-cpp", Version: "b13171",
					Backend: "metal", Managed: true, IsDefault: true, Deletable: true,
					Path: "/w/engines/llama-cpp-b13171/installation.json",
				},
				{
					Name: "llama-cpp-1.1.0", Family: "llama-cpp", Version: "llama-cpp-1.1.0",
					Backend: "metal", Managed: false, Kind: "local_installation",
					Path: "/ext/llama-cpp-1.1.0/installation.json",
				},
				{
					Name: "llama-cpp-prism · b12368", Family: "llama-cpp", Version: "prism-b12368",
					Distribution: "prismml", Backend: "metal", Managed: true, IsDefault: true, Deletable: true,
					Path: "/w/engines/llama-cpp-prism-b12368/installation.json",
				},
				{
					Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Version: "0.32.2",
					Backend: "metal", Managed: true, IsDefault: true, Deletable: true,
					Path: "/w/engines/mlx-lm-0.32.2/installation.json",
				},
			}
			s := newRegistryState("engines", engines, nil)
			s.ctx = t.Context()
			s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
			s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
			s.engineUpdates = map[string]core.EngineUpdateInfo{
				"llama-cpp · b13171": {
					Engine: "llama-cpp · b13171", Family: "llama-cpp",
					InstalledVersion: "b13171", LatestVersion: "b13435",
					HasUpdate: true, Action: core.EngineUpdateActionDownload,
				},
				"llama-cpp-1.1.0": {
					Engine: "llama-cpp-1.1.0", Family: "llama-cpp",
					InstalledVersion: "1.1.0", LatestVersion: "b13435",
					HasUpdate: true, HintCommand: "brew upgrade llama.cpp",
				},
			}

			tt := renderThemed(s.view, 1100, 800)
			defer tt.Close()
			settleFrames(tt)
			meClickSettle(t, tt, l10n.TRf("models.engine.expand_versions_label", "name", "llama.cpp", "count", "3"))

			hdrTitle := requireFind(t, tt, "llama.cpp")
			mlxTitle := requireFind(t, tt, "mlx-lm")
			sub1Title := requireFind(t, tt, "b13171")
			sub2Title := requireFind(t, tt, "llama-cpp-1.1.0")
			sub3Title := requireFind(t, tt, "b12368")

			// Expanded version sub-rows must align horizontally with parent and sibling engine titles.
			assertCloseFloat(t, "mlx-lm title X vs llama.cpp", mlxTitle.X, hdrTitle.X, 0.5)
			assertCloseFloat(t, "b13171 title X vs llama.cpp", sub1Title.X, hdrTitle.X, 0.5)
			assertCloseFloat(t, "llama-cpp-1.1.0 title X vs llama.cpp", sub2Title.X, hdrTitle.X, 0.5)
			assertCloseFloat(t, "b12368 title X vs llama.cpp", sub3Title.X, hdrTitle.X, 0.5)

			// Right-side action buttons across header, sub-rows, and single-engine row must align cleanly.
			hdrSup := requireRole(t, tt, ui.RoleButton, l10n.TRf("models.engine.action.supported_models_label", "name", "llama.cpp")).Bounds
			sub1Sup := requireRole(t, tt, ui.RoleButton, l10n.TRf("models.engine.action.supported_models_label", "name", "llama-cpp · b13171")).Bounds
			sub2Sup := requireRole(t, tt, ui.RoleButton, l10n.TRf("models.engine.action.supported_models_label", "name", "llama-cpp-1.1.0")).Bounds
			sub3Sup := requireRole(t, tt, ui.RoleButton, l10n.TRf("models.engine.action.supported_models_label", "name", "llama-cpp-prism · b12368")).Bounds
			mlxSup := requireRole(t, tt, ui.RoleButton, l10n.TRf("models.engine.action.supported_models_label", "name", "mlx-lm")).Bounds

			sub1Upd := requireRole(t, tt, ui.RoleButton, l10n.TRf("models.engine.action.update_label", "name", "llama-cpp · b13171")).Bounds
			sub2Upd := requireRole(t, tt, ui.RoleButton, l10n.TRf("models.engine.action.update_label", "name", "llama-cpp-1.1.0")).Bounds
			sub1More := requireRole(t, tt, ui.RoleButton, l10n.TR("common.more")+" · llama-cpp · b13171").Bounds
			hdrMore := requireRole(t, tt, ui.RoleButton, l10n.TR("common.more")+" · llama.cpp").Bounds

			for name, r := range map[string]ui.Rect{
				"sub1-supported": sub1Sup,
				"sub2-supported": sub2Sup,
				"sub3-supported": sub3Sup,
				"mlx-supported":  mlxSup,
			} {
				assertCloseFloat(t, name+" rightX vs header", r.X+r.W, hdrSup.X+hdrSup.W, 0.5)
				assertCloseFloat(t, name+" height vs header", r.H, hdrSup.H, 0.5)
			}
			assertCloseFloat(t, "sub1 more rightX vs header more", sub1More.X+sub1More.W, hdrMore.X+hdrMore.W, 0.5)
			assertCloseFloat(t, "sub1 update centerY vs supported", sub1Upd.Y+sub1Upd.H/2, sub1Sup.Y+sub1Sup.H/2, 0.5)
			assertCloseFloat(t, "sub1 update height vs supported", sub1Upd.H, sub1Sup.H, 0.5)
			assertCloseFloat(t, "sub2 copy-update centerY vs supported", sub2Upd.Y+sub2Upd.H/2, sub2Sup.Y+sub2Sup.H/2, 0.5)
			assertCloseFloat(t, "sub2 copy-update height vs supported", sub2Upd.H, sub2Sup.H, 0.5)
		})
	}
}

func TestFactGridValueNodeAndCopyableRowAlignment(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("engine_drawer_channel_badge_aligns_with_sibling_values", func(t *testing.T) {
		s := readyState("engines")
		s.ctx = t.Context()
		s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
		st := s.ensureDownloadsUI()
		st.hostPlatform = "darwin/arm64"
		st.engineDrawerFamilyID = "llama-cpp"
		st.engineDrawerOpen = true

		tt := renderThemed(s.view, 1100, 900)
		defer tt.Close()
		settleFrames(tt)

		channelLbl := requireFind(t, tt, l10n.TR("downloads.engine_drawer.field.channel"))
		platLbl := requireFind(t, tt, l10n.TR("downloads.engine_drawer.field.platform"))
		findBelow := func(text string, minY float32) ui.Rect {
			t.Helper()
			for _, n := range tt.AccessAll() {
				if n.Role == ui.RoleText && n.Name == text && n.Bounds.W > 0 && n.Bounds.H > 0 && n.Bounds.Y >= minY {
					return n.Bounds
				}
			}
			t.Fatalf("missing text %q below Y=%.1f", text, minY)
			return ui.Rect{}
		}
		channelBadge := findBelow(core.ChannelLabel(core.ReleaseStable), channelLbl.Y)
		distVal := findBelow(core.DistributionLabel("ggml-org"), channelLbl.Y)
		platVal := findBelow(core.PlatformLabel("darwin/arm64"), platLbl.Y)

		assertCloseFloat(t, "channel badge centerY vs distribution", channelBadge.Y+channelBadge.H/2, distVal.Y+distVal.H/2, 2.0)
		assertCloseFloat(t, "channel badge centerY vs platform", channelBadge.Y+channelBadge.H/2, platVal.Y+platVal.H/2, 2.0)
	})

	t.Run("engine_drawer_artifact_buttons_align", func(t *testing.T) {
		s := readyState("engines")
		s.ctx = t.Context()
		build := core.EnginePlatformBuild{ID: "llama-cpp-darwin-arm64", Platform: "darwin/arm64"}
		art := core.EngineArtifact{
			Label:    "llama-cpp-darwin-arm64.tar.gz",
			Filename: "llama-cpp-darwin-arm64.tar.gz",
			URL:      "https://example.invalid/llama-cpp-darwin-arm64.tar.gz",
			Bytes:    128 * 1024 * 1024,
			SHA256:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		}
		tt := renderThemed(func() {
			s.renderEngineDrawerArtifactTile(build, 0, art)
		}, 600, 300)
		defer tt.Close()
		settleFrames(tt)

		copyBtn := requireRole(t, tt, ui.RoleButton, l10n.TRf("downloads.engine_drawer.copy_url_label", "buildId", build.ID, "index", "0")).Bounds
		moreBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("common.more")+" · "+art.Label).Bounds
		assertCloseFloat(t, "engine artifact more button height vs copy button", moreBtn.H, copyBtn.H, 0.5)
		assertCloseFloat(t, "engine artifact more button centerY vs copy button", moreBtn.Y+moreBtn.H/2, copyBtn.Y+copyBtn.H/2, 0.5)
	})

	t.Run("model_drawer_version_value_and_source_buttons_align", func(t *testing.T) {
		s := readyState("models")
		s.ctx = t.Context()
		s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
		st := s.ensureDownloadsUI()
		st.hostPlatform = "darwin/arm64"
		st.modelSource = core.DownloadSourceHuggingFace
		entry := core.CatalogEntry{
			ID:                 "model-align-test",
			Kind:               core.CatalogModel,
			Title:              "Gemma 4 26B",
			Publisher:          "Unsloth",
			Format:             "gguf",
			Parameters:         "26B-A4B",
			Quantization:       "UD-Q4_K_M",
			Platform:           "any",
			Bytes:              16943645696,
			MinRAMBytes:        25769803776,
			RecommendedContext: 4096,
			Revision:           "c099eb48e663fd284577b04978a94ffcc261841",
			URL:                "https://huggingface.co/unsloth/gemma-4-26b/blob/c099eb48e663fd284577b04978a94ffcc261841/model.gguf",
			SHA256:             "f2c28b3dc4776931ac6f879e11f203dec637ea0f14267a86ec8f6165f63f293f",
		}
		open := true
		tt := renderThemed(func() {
			s.renderCatalogModelDrawer(&open, catalogModelDrawerOpts{
				drawerKey: "test-model-drawer", scrollKey: "test-model-drawer-scroll",
				hostPlatform: "darwin/arm64", entry: entry, source: &st.modelSource,
				copyURL: func(string) {}, copySHA: func(string) {}, renderCTA: func(string) {},
			})
		}, 1100, 900)
		defer tt.Close()
		settleFrames(tt)

		ramVal := requireFind(t, tt, formatDownloadBytes(entry.MinRAMBytes))
		ctxVal := requireFind(t, tt, starterContextShort(entry.RecommendedContext))
		verVal := requireFind(t, tt, entry.Revision)
		assertCloseFloat(t, "version value centerY vs ram", verVal.Y+verVal.H/2, ramVal.Y+ramVal.H/2, 1.0)
		assertCloseFloat(t, "version value centerY vs context", verVal.Y+verVal.H/2, ctxVal.Y+ctxVal.H/2, 1.0)

		copyBtn := requireRole(t, tt, ui.RoleButton, l10n.TRf("downloads.model_drawer.copy_url_label", "id", entry.ID)).Bounds
		moreBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("common.more")+" · "+entry.ID).Bounds
		assertCloseFloat(t, "source more button height vs copy button", moreBtn.H, copyBtn.H, 0.5)
		assertCloseFloat(t, "source more button centerY vs copy button", moreBtn.Y+moreBtn.H/2, copyBtn.Y+copyBtn.H/2, 0.5)
	})
}

func TestModelDrawerAndBatchPanelButtonAlignment(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("batch_panel_header_button_and_badge_column_align", func(t *testing.T) {
		s := readyState("models")
		s.ctx = t.Context()
		snap := inferyard.ModelCatalogSnapshot{
			PendingForHardware: []inferyard.ModelCatalogPendingItem{
				{
					ArtifactID: "a1", FamilyTitle: "Qwen3-4B", Quantization: "Q4_K_M", Engine: "llama-cpp",
					DownloadBytes: 2501818450, Fit: inferyard.ModelCatalogFit{Level: "runnable"},
				},
				{
					ArtifactID: "a2", FamilyTitle: "Qwen3-0.6B", Quantization: "Q8_0", Engine: "llama-cpp",
					DownloadBytes: 639444009, Fit: inferyard.ModelCatalogFit{Level: "runnable"},
				},
				{
					ArtifactID: "a3", FamilyTitle: "Inkling-2-Mini", Quantization: "UD-Q4_K_XL", Engine: "llama-cpp",
					DownloadBytes: 17630839808, Fit: inferyard.ModelCatalogFit{Level: "runnable"},
				},
			},
		}
		tt := renderThemed(func() {
			s.renderCatalogPendingBatchPanel(snap, unifiedCatalogOpts{nodeKey: "local", targetLabel: "本机"})
		}, 900, 500)
		defer tt.Close()
		settleFrames(tt)

		head := requireFind(t, tt, l10n.TRf("models.catalog.batch.heading", "target", "本机"))
		sub := requireFind(t, tt, l10n.TR("models.catalog.batch.sub"))
		copyBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("models.catalog.batch.copy_cmd")).Bounds
		textMidY := (head.Y + sub.Y + sub.H) / 2
		assertCloseFloat(t, "batch copy button centerY vs header text midpoint", copyBtn.Y+copyBtn.H/2, textMidY, 1.5)

		size1 := requireFind(t, tt, catalogHumanSize(snap.PendingForHardware[0].DownloadBytes))
		size2 := requireFind(t, tt, catalogHumanSize(snap.PendingForHardware[1].DownloadBytes))
		size3 := requireFind(t, tt, catalogHumanSize(snap.PendingForHardware[2].DownloadBytes))
		assertCloseFloat(t, "batch size2 rightX vs size1", size2.X+size2.W, size1.X+size1.W, 0.5)
		assertCloseFloat(t, "batch size3 rightX vs size1", size3.X+size3.W, size1.X+size1.W, 0.5)

		var badgeRights []float32
		runnableLbl := catalogFitLabel("runnable")
		for _, n := range tt.AccessAll() {
			if n.Role == ui.RoleText && n.Name == runnableLbl && n.Bounds.W > 0 && n.Bounds.H > 0 {
				badgeRights = append(badgeRights, n.Bounds.X+n.Bounds.W)
			}
		}
		if len(badgeRights) != 3 {
			t.Fatalf("expected 3 runnable badges, got %d", len(badgeRights))
		}
		for i := 1; i < len(badgeRights); i++ {
			assertCloseFloat(t, "runnable badge rightX alignment", badgeRights[i], badgeRights[0], 0.5)
		}
	})

	t.Run("themed_measure_matches_rendered_tabular_size_width", func(t *testing.T) {
		var measured, colW float32
		const sample = "609.82 MiB"
		tt := renderThemed(func() {
			tk := design.TokensOf()
			measured = cachedMeasureTextWidth(sample, tk.Type.ShellDetail, 400, true)
			colW = tabularSampleWidth("999.99 MiB", tk.Type.ShellDetail, 400)
			ui.Row().Children(func() {
				mutedNum(sample).Style(style.FontSize(tk.Type.ShellDetail), style.NoShrink(true), style.SingleLine(true))
			})
		}, 400, 120)
		defer tt.Close()
		settleFrames(tt)

		rendered := requireFind(t, tt, sample)
		assertCloseFloat(t, "cachedMeasureTextWidth vs rendered mutedNum width", measured, rendered.W, 0.5)
		if rendered.W > colW {
			t.Fatalf("rendered tabular size width %.2f exceeds tabularSampleWidth %.2f", rendered.W, colW)
		}
	})

	t.Run("installed_model_card_launch_button_centers_vertically", func(t *testing.T) {
		engines := []core.EngineAsset{{
			Name: "llama-cpp · b13171", Family: "llama-cpp", Version: "b13171",
			Backend: "metal", Managed: true, IsDefault: true,
		}}
		models := []core.ModelAsset{{
			Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true,
			SizeBytes: ptr(int64(5196910592)), Path: "/w/models/Qwen3-8B-Q4_K_M.gguf",
		}}
		s := newRegistryState("models", engines, models)
		s.ctx = t.Context()
		s.modelsTab = modelsTabInstalled
		s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)

		tt := renderThemed(s.view, 1360, 800)
		defer tt.Close()
		settleFrames(tt)

		recTitle := requireFind(t, tt, l10n.TRf("models.card.recommended_engine", "engine", "llama.cpp"))
		startBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("common.start")+" · Qwen3-8B-Q4_K_M.gguf").Bounds
		var subRect ui.Rect
		for _, n := range tt.AccessAll() {
			if n.Role == ui.RoleText && n.Bounds.W > 0 && n.Bounds.H > 0 &&
				n.Bounds.Y > recTitle.Y && n.Bounds.Y < recTitle.Y+32 &&
				n.Bounds.X >= recTitle.X-32 && n.Bounds.X < startBtn.X {
				subRect = n.Bounds
				break
			}
		}
		if subRect.H == 0 {
			t.Fatalf("missing recommendation subtitle below %+v", recTitle)
		}
		textMidY := (recTitle.Y + subRect.Y + subRect.H) / 2
		assertCloseFloat(t, "start button centerY vs recommendation text midpoint", startBtn.Y+startBtn.H/2, textMidY, 1.0)
	})

	t.Run("model_family_drawer_footer_buttons_align", func(t *testing.T) {
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
		s := readyState("models")
		s.ctx = t.Context()
		s.modelsTab = modelsTabDownloadable
		s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
		st := s.ensureDownloadsUI()
		st.hostPlatform = "darwin/arm64"
		st.modelSource = core.DownloadSourceHuggingFace

		snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
		if len(snap.Families) == 0 {
			t.Fatal("expected at least one catalog model family")
		}
		fam := snap.Families[0]
		sel := fam.BestVariant
		s.openModelFamilyDrawer("local", fam.ID, sel.ID)

		tt := renderThemed(s.view, 1100, 900)
		defer tt.Close()
		settleFrames(tt)

		closeBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("common.close")).Bounds
		ctaBtn := requireRole(t, tt, ui.RoleButton, l10n.TRf("downloads.model_drawer.download_this_label", "id", sel.ID)).Bounds
		assertCloseFloat(t, "family drawer close button centerY vs CTA", closeBtn.Y+closeBtn.H/2, ctaBtn.Y+ctaBtn.H/2, 0.5)
		assertCloseFloat(t, "family drawer close button height vs CTA", closeBtn.H, ctaBtn.H, 0.5)
	})
}
