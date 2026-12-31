package pages

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const modelsCategoryBigSnap = `{"hardware":{"platform":"Darwin","os_version":"15.4","apple_silicon":true,"cpu_model":"Apple M4 Max","memory_total_bytes":137438953472,"memory_available_bytes":103079215104,"disk_free_bytes":536870912000,"models_disk_free_bytes":536870912000,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M4 Max","metal_supported":true}]}}}`

func modelsCategoryTestState(t *testing.T, models []core.ModelAsset, snapshot string) *viewState {
	t.Helper()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	engs := []core.EngineAsset{
		{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"},
		{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2", Path: "/engines/mlx-lm"},
	}
	s := newLOCA24TestState("models", engs, models, snapshot)
	s.checks = eligibleChecks(engs...)
	return s
}

func clickCategoryChip(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	clickMatchedRole(t, tt, ui.RoleButton, label, false)
	settleFrames(tt)
}

func TestModelsInstalledCategoriesHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	agentEntry, okAgent := core.CatalogEntryByID("model-qwen3-14b-q4km")
	plainEntry, okPlain := core.CatalogEntryByID("model-qwen3-4b-q4km")
	t2Assert(t, okAgent && okPlain, "expected qwen3-14b and qwen3-4b catalog entries")
	agentModel := core.ModelAsset{
		Name: "Qwen3-14B-Q4_K_M.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(agentEntry.Bytes), ContextLength: ptr(int64(40960)),
		Path: "/models/Qwen3-14B-Q4_K_M.gguf", SourceURL: agentEntry.URL,
	}
	otherModel := core.ModelAsset{
		Name: "Qwen3-4B-Q4_K_M.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(plainEntry.Bytes), ContextLength: ptr(int64(32768)),
		Path: "/models/Qwen3-4B-Q4_K_M.gguf", SourceURL: plainEntry.URL,
	}

	t.Run("grouped_sections_and_category_filters", func(t *testing.T) {
		s := modelsCategoryTestState(t, []core.ModelAsset{agentModel, otherModel}, testM5Pro64GHealthyDisk)
		s.markModelsTabManual(modelsTabInstalled)
		inv := s.modelEngineInventory(s.registry.Engines)
		if ar := s.installedModelAgentReadiness(agentModel, inv); !ar.Ready {
			t.Fatalf("Qwen3-14B should be Agent Ready, got %+v", ar)
		}
		if ar := s.installedModelAgentReadiness(otherModel, inv); ar.Ready || ar.Reason != core.AgentReasonModelUnsupported {
			t.Fatalf("Qwen3-4B should be model_unsupported, got %+v", ar)
		}
		tt := renderThemed(s.view, 1280, 2200)
		defer tt.Close()
		badgeText := tr("models.installed.agent_tag")
		requireTexts(t, tt,
			trf("models.installed.category.all", "count", 2),
			trf("models.installed.category.agent", "count", 1),
			trf("models.installed.category.other", "count", 1),
			tr("models.installed.agent.heading"),
			tr("models.installed.other.heading"),
			agentModel.Name,
			otherModel.Name,
			badgeText,
		)
		t2Assert(t, countText(tt, badgeText) == 1, "only the Agent-capable card should show the micro badge, got %d", countText(tt, badgeText))
		agentBounds := requireFind(t, tt, agentModel.Name)
		otherBounds := requireFind(t, tt, otherModel.Name)
		t2Assert(t, agentBounds.Y < otherBounds.Y, "Agent section must render above Other models: agent=%+v other=%+v", agentBounds, otherBounds)
		textBounds := func(name string) ui.Rect {
			for _, info := range tt.AccessAll() {
				if !info.Offscreen && info.Role == ui.RoleText && info.Name == name {
					return info.Bounds
				}
			}
			t.Fatalf("missing text node bounds for %q", name)
			return ui.Rect{}
		}
		badgeBounds, engBounds, titleBounds := requireFind(t, tt, badgeText), requireFind(t, tt, "llama.cpp"), textBounds(agentModel.Name)
		t2Assert(t, badgeBounds.Y >= titleBounds.Y+titleBounds.H, "Agent micro badge must sit in card footer below the title, got badge=%+v title=%+v", badgeBounds, titleBounds)
		t2Assert(t, badgeBounds.X >= engBounds.X+engBounds.W, "Agent micro badge must sit right of the engine trigger, got badge=%+v engine=%+v", badgeBounds, engBounds)
		assertMidYParity(t, "Agent micro badge vs engine trigger", badgeBounds, engBounds, 2)

		clickCategoryChip(t, tt, trf("models.installed.category.agent", "count", 1))
		t2Assert(t, s.modelLibrary.installedCategoryFilter == installedCategoryAgent, "agent filter state = %q", s.modelLibrary.installedCategoryFilter)
		requireTexts(t, tt, agentModel.Name)
		requireNoTexts(t, tt, otherModel.Name)
		t2Assert(t, countText(tt, badgeText) == 0, "Agent micro badge must hide under the Agent filter tab, got %d", countText(tt, badgeText))

		clickCategoryChip(t, tt, trf("models.installed.category.other", "count", 1))
		t2Assert(t, s.modelLibrary.installedCategoryFilter == installedCategoryOther, "other filter state = %q", s.modelLibrary.installedCategoryFilter)
		requireTexts(t, tt, otherModel.Name)
		requireNoTexts(t, tt, agentModel.Name)
	})

	t.Run("narrow_card_hides_micro_badge_to_preserve_engine_trigger", func(t *testing.T) {
		s := modelsCategoryTestState(t, []core.ModelAsset{agentModel}, testM5Pro64GHealthyDisk)
		s.markModelsTabManual(modelsTabInstalled)
		tt := renderThemed(func() { s.renderContentView(false) }, 360, 800)
		defer tt.Close()
		settleFrames(tt)
		btn := requireFind(t, tt, tr("models.card.compare")+" · "+agentModel.Name)
		engName, ok := tt.Find("llama.cpp")
		t2Assert(t, ok && engName.W > 0, "engine name must stay visible on narrow cards, got ok=%v bounds=%+v", ok, engName)
		if extra, ok := tt.Find("· +1"); ok {
			t2Assert(t, extra.X+extra.W <= btn.X+btn.W+1, "engine count must stay inside selector on narrow cards: extra=%+v btn=%+v", extra, btn)
		}
		titleBounds := requireFind(t, tt, agentModel.Name)
		tagText := tr("models.installed.agent_tag")
		for _, info := range tt.AccessAll() {
			if !info.Offscreen && info.Role == ui.RoleText && info.Name == tagText && info.Bounds.Y >= titleBounds.Y {
				t.Fatalf("narrow card must hide footer Agent micro badge, found %+v below title %+v", info.Bounds, titleBounds)
			}
		}
	})

	t.Run("empty_agent_ready_cta_opens_recommended_agent_category", func(t *testing.T) {
		s := modelsCategoryTestState(t, []core.ModelAsset{otherModel}, testM5Pro64GHealthyDisk)
		s.markModelsTabManual(modelsTabInstalled)
		tt := renderThemed(s.view, 1280, 1800)
		defer tt.Close()
		clickCategoryChip(t, tt, trf("models.installed.category.agent", "count", 0))
		requireTexts(t, tt,
			tr("models.installed.agent.empty_title"),
			tr("models.installed.agent.empty_cta"),
			tr("models.installed.show_all"),
		)
		clickMatchedRole(t, tt, ui.RoleButton, tr("models.installed.agent.empty_cta"), false)
		settleFrames(tt)
		t2Assert(t, s.modelsTab == modelsTabRecommended, "CTA must switch to Recommended tab, got %d", s.modelsTab)
		t2Assert(t, s.modelCatalog.recommendedCategory == recommendedCategoryAgent, "CTA must select Agent category, got %q", s.modelCatalog.recommendedCategory)
		requireTexts(t, tt, tr("models.recommended.agent.heading"))
	})
}

func TestModelsRecommendedCategoriesHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("default_view_shows_community_column_with_derivatives", func(t *testing.T) {
		s := modelsCategoryTestState(t, nil, testM5Pro64GHealthyDisk)
		s.markModelsTabManual(modelsTabRecommended)
		baseSnap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
		snap := s.launchableSpotlight(baseSnap)
		if len(snap.Frontier.Points) < 2 || !slices.ContainsFunc(snap.Frontier.Points, func(pt catalog.FrontierPoint) bool { return pt.FamilyID == "qwen4-35b-a3b" }) {
			t.Fatalf("expected Qwen4-35B-A3B on multi-point Pareto frontier, got %+v", snap.Frontier.Points)
		}
		agentFamilies, _ := s.recommendedAgentFamilies(baseSnap)
		communityFamilies, _ := s.recommendedCommunityFamilies(baseSnap)
		t2Assert(t, len(agentFamilies) > 0, "expected Agent Ready families on 64G hardware")
		t2Assert(t, len(communityFamilies) > 0, "expected compatible community-tuned families on 64G hardware")
		tt := renderThemed(s.view, 1440, 3200)
		defer tt.Close()
		requireTexts(t, tt,
			tr("models.recommended.category.all"),
			trf("models.recommended.category.agent", "count", len(agentFamilies)),
			trf("models.recommended.category.community_tuned", "count", len(communityFamilies)),
			tr("models.recommended.agent.heading"),
			tr("models.recommended.community.heading"),
			tr("models.recommended.community.subtitle"),
			"Qwen4-35B-A3B",
			"Qwen4-35B-A3B-Uncensored",
		)
		communityBounds := requireFind(t, tt, "Qwen4-35B-A3B-Uncensored")
		t2Assert(t, communityBounds.H > 0, "community derivative card must be visible")
	})

	t.Run("switch_agent_and_community_categories", func(t *testing.T) {
		s := modelsCategoryTestState(t, nil, modelsCategoryBigSnap)
		s.markModelsTabManual(modelsTabRecommended)
		baseSnap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
		agentFamilies, _ := s.recommendedAgentFamilies(baseSnap)
		communityFamilies, communityIncompat := s.recommendedCommunityFamilies(baseSnap)
		t2Assert(t, len(communityFamilies) >= 2, "expected multiple compatible community-tuned families, got %d", len(communityFamilies))
		tt := renderThemed(s.view, 1440, 3200)
		defer tt.Close()

		clickCategoryChip(t, tt, trf("models.recommended.category.agent", "count", len(agentFamilies)))
		t2Assert(t, s.modelCatalog.recommendedCategory == recommendedCategoryAgent, "agent category state = %q", s.modelCatalog.recommendedCategory)
		requireTexts(t, tt,
			tr("models.recommended.agent.heading"),
			tr("models.recommended.agent.caption"),
			tr("models.recommended.browse_downloadable"),
			agentFamilies[0].Title,
			"tok/s",
		)

		clickCategoryChip(t, tt, trf("models.recommended.category.community_tuned", "count", len(communityFamilies)))
		t2Assert(t, s.modelCatalog.recommendedCategory == recommendedCategoryCommunity, "community category state = %q", s.modelCatalog.recommendedCategory)
		requireTexts(t, tt,
			tr("models.recommended.community.heading"),
			tr("models.recommended.community.badge"),
			tr("models.recommended.community.subtitle"),
			tr("models.recommended.browse_downloadable"),
			"Qwen4-35B-A3B-Uncensored",
			"Qwen4-35B-A3B-Fable-5-Coding-Distilled",
		)
		if len(communityIncompat) > 0 {
			overlayClickSettle(t, tt, trf("models.catalog.fold.unsupported", "count", len(communityIncompat)))
			requireTexts(t, tt, "Qwen4-27B-A3B-Heretic-REAP")
		}

		clickMatchedRole(t, tt, ui.RoleButton, tr("models.recommended.browse_downloadable"), false)
		settleFrames(tt)
		t2Assert(t, s.modelsTab == modelsTabDownloadable, "browse downloadable must switch tab, got %d", s.modelsTab)
		t2Assert(t, s.modelCatalog.intentFilter == catalog.IntentCommunityTuned, "browse downloadable intent = %q", s.modelCatalog.intentFilter)
	})

	t.Run("prior_backed_cpu_frontier_renders_score_and_estimated_speed", func(t *testing.T) {
		linuxCPU16G := `{"hardware":{"platform":"Linux","cpu_model":"Intel Core i5-12400","logical_cpus":12,"memory":{"total_bytes":17179869184},"models_disk_free_bytes":214748364800,"gpu":{"devices":[]}}}`
		s := modelsCategoryTestState(t, nil, linuxCPU16G)
		s.markModelsTabManual(modelsTabRecommended)
		snap := s.launchableSpotlight(s.modelCatalogSnapshotFor("local", s.device.Snapshot))
		t2Assert(t, len(snap.Frontier.Points) > 0 && snap.Frontier.Points[0].SpeedMetric == "estimated_tps", "expected estimated_tps prior frontier on 16G Linux CPU, got %+v", snap.Frontier.Points)
		tt := renderThemed(s.view, 1440, 1600)
		defer tt.Close()
		requireTexts(t, tt,
			"113/120",
			tr("models.catalog.metric.estimated_speed"),
		)
	})
}

func TestModelsDownloadableCategoryIntentsHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := modelsCategoryTestState(t, nil, modelsCategoryBigSnap)
	s.markModelsTabManual(modelsTabDownloadable)
	tt := renderThemed(s.view, 1440, 2800)
	defer tt.Close()
	requireTexts(t, tt,
		tr("models.catalog.intent.agent"),
		tr("models.catalog.intent.community_tuned"),
	)

	clickCategoryChip(t, tt, tr("models.catalog.intent.agent"))
	t2Assert(t, s.modelCatalog.intentFilter == catalog.IntentAgent, "agent intent state = %q", s.modelCatalog.intentFilter)
	requireTexts(t, tt, "Qwen4-35B-A3B-Uncensored", "Qwen4-35B-A3B-Fable-5-Coding-Distilled")
	requireNoTexts(t, tt, "Qwen3-4B")

	clickCategoryChip(t, tt, tr("models.catalog.intent.community_tuned"))
	t2Assert(t, s.modelCatalog.intentFilter == catalog.IntentCommunityTuned, "community intent state = %q", s.modelCatalog.intentFilter)
	requireTexts(t, tt,
		"Qwen4-35B-A3B-Uncensored",
		"Qwen4-35B-A3B-Fable-5-Coding-Distilled",
		"Qwen4-27B-A3B-Heretic-REAP",
	)
	requireNoTexts(t, tt, "Qwen3-4B")
}

func TestModelsCategoriesVisualCaptureHeadless(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy matrix/visual capture test skipped under -short")
	}
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	qwen4Entry, _ := core.CatalogEntryByID("model-qwen4-35b-a3b-ud-q4kxl")
	qwen14Entry, _ := core.CatalogEntryByID("model-qwen3-14b-q4km")
	fableEntry, _ := core.CatalogEntryByID("model-qwen4-35b-a3b-fable5-coding-q4km")
	qwen4bEntry, _ := core.CatalogEntryByID("model-qwen3-4b-q4km")
	smolEntry, _ := core.CatalogEntryByID("model-smollm2-135m")

	installed := []core.ModelAsset{
		{
			Name: "Qwen4-35B-A3B-UD-Q4_K_XL.gguf", Format: "gguf", Available: true,
			Architecture: "qwen4exp", SizeBytes: ptr(qwen4Entry.Bytes), ContextLength: ptr(int64(131072)),
			Path: "/models/Qwen4-35B-A3B-UD-Q4_K_XL.gguf", SourceURL: qwen4Entry.URL,
		},
		{
			Name: "Qwen4-35B-A3B-Fable-5-Coding-Q4_K_M.gguf", Format: "gguf", Available: true,
			Architecture: "qwen4exp", SizeBytes: ptr(fableEntry.Bytes), ContextLength: ptr(int64(131072)),
			Path: "/models/Qwen4-35B-A3B-Fable-5-Coding-Q4_K_M.gguf", SourceURL: fableEntry.URL,
		},
		{
			Name: "Qwen3-14B-Q4_K_M.gguf", Format: "gguf", Available: true,
			Architecture: "qwen3", SizeBytes: ptr(qwen14Entry.Bytes), ContextLength: ptr(int64(40960)),
			Path: "/models/Qwen3-14B-Q4_K_M.gguf", SourceURL: qwen14Entry.URL,
		},
		{
			Name: "Qwen3-4B-Q4_K_M.gguf", Format: "gguf", Available: true,
			Architecture: "qwen3", SizeBytes: ptr(qwen4bEntry.Bytes), ContextLength: ptr(int64(32768)),
			Path: "/models/Qwen3-4B-Q4_K_M.gguf", SourceURL: qwen4bEntry.URL,
		},
		{
			Name: "SmolLM2-135M-Instruct-Q4_K_M.gguf", Format: "gguf", Available: true,
			Architecture: "llama", SizeBytes: ptr(smolEntry.Bytes), ContextLength: ptr(int64(8192)),
			Path: "/models/SmolLM2-135M-Instruct-Q4_K_M.gguf", SourceURL: smolEntry.URL,
		},
	}

	s := modelsCategoryTestState(t, installed, modelsCategoryBigSnap)
	s.markModelsTabManual(modelsTabInstalled)
	tt := renderThemed(s.view, 1440, 1180)
	defer tt.Close()
	rdCapture(t, tt, "01-installed-all-zh-light.png", 1440, 1180)

	clickCategoryChip(t, tt, trf("models.installed.category.agent", "count", 3))
	rdCapture(t, tt, "02-installed-agent-zh-light.png", 1440, 1180)

	s.markModelsTabManual(modelsTabRecommended)
	ttRec := renderThemed(s.view, 1440, 2200)
	defer ttRec.Close()
	rdCapture(t, ttRec, "03-recommended-all-zh-light.png", 1440, 2200)

	baseSnap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
	agentFams, _ := s.recommendedAgentFamilies(baseSnap)
	commFams, _ := s.recommendedCommunityFamilies(baseSnap)

	clickCategoryChip(t, ttRec, trf("models.recommended.category.agent", "count", len(agentFams)))
	rdCapture(t, ttRec, "04-recommended-agent-zh-light.png", 1440, 2200)

	clickCategoryChip(t, ttRec, trf("models.recommended.category.community_tuned", "count", len(commFams)))
	rdCapture(t, ttRec, "05-recommended-community-zh-light.png", 1440, 2200)

	s.modelCatalog.recommendedCategory = recommendedCategoryAll
	ttRec.SetDark(true)
	s.themeMode = core.ThemeDark
	s.bumpUIRev()
	settleFrames(ttRec)
	rdCapture(t, ttRec, "06-recommended-all-zh-dark.png", 1440, 2200)

	s.markModelsTabManual(modelsTabInstalled)
	s.modelLibrary.installedCategoryFilter = installedCategoryAll
	tt.SetDark(true)
	s.bumpUIRev()
	settleFrames(tt)
	rdCapture(t, tt, "07-installed-all-zh-dark.png", 1440, 1180)

	s.markModelsTabManual(modelsTabDownloadable)
	tt.SetDark(false)
	s.themeMode = core.ThemeLight
	s.bumpUIRev()
	settleFrames(tt)
	rdCapture(t, tt, "08-downloadable-intents-zh-light.png", 1440, 1180)

	sEmpty := modelsCategoryTestState(t, installed[3:], modelsCategoryBigSnap)
	sEmpty.markModelsTabManual(modelsTabInstalled)
	sEmpty.modelLibrary.installedCategoryFilter = installedCategoryAgent
	ttEmpty := renderThemed(sEmpty.view, 1440, 860)
	defer ttEmpty.Close()
	rdCapture(t, ttEmpty, "09-installed-agent-empty-zh-light.png", 1440, 860)

	ttNarrow := renderThemed(s.view, 1140, 1180)
	defer ttNarrow.Close()
	s.markModelsTabManual(modelsTabInstalled)
	s.modelLibrary.installedCategoryFilter = installedCategoryAll
	s.bumpUIRev()
	settleFrames(ttNarrow)
	rdCapture(t, ttNarrow, "10-installed-all-1140-zh-light.png", 1140, 1180)

	restoreEn := l10n.SetTestLocale(l10n.LanguageEn)
	defer restoreEn()
	s.markModelsTabManual(modelsTabRecommended)
	s.modelCatalog.recommendedCategory = recommendedCategoryAll
	s.bumpUIRev()
	ttEn := renderThemed(s.view, 1440, 2200)
	defer ttEn.Close()
	rdCapture(t, ttEn, "11-recommended-all-en-light.png", 1440, 2200)
}
