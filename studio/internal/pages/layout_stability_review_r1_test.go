package pages

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestReviewR1FilteredCatalogPaginationAnchorsPager(t *testing.T) {
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run(loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			s := newRegistryState("models", []core.EngineAsset{
				{Name: "llama-new", Family: "llama-cpp", Version: "b12973", Backend: "metal"},
			}, nil)
			s.modelsTab = modelsTabDownloadable
			s.device.Snapshot = json.RawMessage(`{"platform":"Darwin","architecture":"arm64","apple_silicon":true,"memory_total_bytes":68719476736,"models_disk_free_bytes":549755813888,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M3 Max","metal_supported":true}]}}`)
			st := s.ensureModelCatalogUI()
			st.engineFilter = "llama-cpp"
			st.onlyCompatible = true

			tt := motionTester(1200, 1440, func(c *ui.Context) { s.view(c) })
			tt.Frame()
			tt.Advance(time.Second)
			tt.Frame()

			nextLbl := l10n.TR("models.pagination.next") + " · " + l10n.TR("library.section.catalog_models")
			prevLbl := l10n.TR("models.pagination.prev") + " · " + l10n.TR("library.section.catalog_models")
			next0 := requireRole(t, tt, ui.RoleButton, nextLbl).Bounds

			// Forward: page 0 (with Spotlight) -> page 1 (without Spotlight).
			tt.ClickAt(next0.X+next0.W/2, next0.Y+next0.H/2)
			advanceMotionFrames(tt, 21, 16*time.Millisecond, func(step int) {
				nextNow := requireRole(t, tt, ui.RoleButton, nextLbl).Bounds
				assertClose(t, fmt.Sprintf("%s step=%d filtered next Y", loc, step), next0.Y, nextNow.Y, 1.0)
			})
			if s.modelLibrary.catalogPage != 1 {
				t.Fatalf("%s expected catalogPage=1 after next click, got %d", loc, s.modelLibrary.catalogPage)
			}

			// Backward: page 1 -> page 0 (Spotlight returns) keeps pager Y anchored.
			prev0 := requireRole(t, tt, ui.RoleButton, prevLbl).Bounds
			tt.ClickAt(prev0.X+prev0.W/2, prev0.Y+prev0.H/2)
			advanceMotionFrames(tt, 21, 16*time.Millisecond, func(step int) {
				prevNow := requireRole(t, tt, ui.RoleButton, prevLbl).Bounds
				assertClose(t, fmt.Sprintf("%s step=%d filtered prev Y", loc, step), next0.Y, prevNow.Y, 1.0)
			})
			if s.modelLibrary.catalogPage != 0 {
				t.Fatalf("%s expected catalogPage=0 after prev click, got %d", loc, s.modelLibrary.catalogPage)
			}
		})
	}
}

func TestReviewR1InstalledCheckingMatchesReadyAcrossLargerFontWidths(t *testing.T) {
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run(loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			setActiveFontSize(core.FontSizeLarger)
			defer setActiveFontSize(core.FontSizeDefault)

			for _, winW := range []int{1080, 1160, 1180, 1200, 1220} {
				eng := core.EngineAsset{Name: "llama-cpp", Family: "llama-cpp", Backend: "metal", Path: "/e/llama"}
				m := core.ModelAsset{
					Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true,
					Architecture: "qwen3", Path: "/m/Qwen3-8B-Q4_K_M.gguf", Deletable: true,
				}
				s := newRegistryState("models", []core.EngineAsset{eng}, []core.ModelAsset{m})
				s.modelsTab = modelsTabInstalled
				s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
				s.checks.Engines[eng.Name] = core.EngineEligibility{State: core.EngineCheckChecking, Family: "llama-cpp"}
				s.checks.Checking = 1

				tt := motionTester(winW, 1000, func(c *ui.Context) { s.view(c) })
				tt.Frame()
				tt.Advance(time.Second)
				tt.Frame()

				cardBefore := requireRole(t, tt, ui.RoleGroup, m.Name).Bounds
				dirLbl := l10n.TRf("models.card.dir_popover_label", "name", m.Name)
				dirBefore := requireRole(t, tt, ui.RoleButton, dirLbl).Bounds

				s.checks = eligibleChecks(eng)
				s.checks.Checking = 0
				tt.Frame()
				tt.Advance(time.Second)
				tt.Frame()

				cardAfter := requireRole(t, tt, ui.RoleGroup, m.Name).Bounds
				dirAfter := requireRole(t, tt, ui.RoleButton, dirLbl).Bounds
				assertClose(t, fmt.Sprintf("%s w=%d checking->ready card H", loc, winW), cardBefore.H, cardAfter.H, 1.0)
				assertClose(t, fmt.Sprintf("%s w=%d checking->ready dir Y", loc, winW), dirBefore.Y, dirAfter.Y, 1.0)
			}
		})
	}
}

func TestReviewR1FailedModelWithoutReadyEngineKeepsInstallAction(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	eng := core.EngineAsset{Name: "old", Family: "llama-cpp", Version: "b11000", Distribution: "ggml-org"}
	m := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, Path: "/m/Qwen3-8B-Q4_K_M.gguf"}
	s := newRegistryState("models", []core.EngineAsset{eng}, []core.ModelAsset{m})
	s.modelsTab = modelsTabInstalled
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	s.standalone.setLastError(m.Name, &core.ApiError{Message: "Start failed"})

	tt := motionTester(1200, 1260, func(c *ui.Context) { s.view(c) })
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()

	// Remove the only ready engine while keeping the startup error visible.
	s.registry.Engines = nil
	s.checks = eligibleChecks()
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()

	installLbl := l10n.TRf("models.card.install_engine_label", "engine", "llama.cpp", "model", m.Name)
	installBtn := requireRole(t, tt, ui.RoleButton, installLbl)
	if installBtn.Disabled {
		t.Fatalf("expected enabled install button when failed without ready engine: %+v", installBtn)
	}
	// Error dismiss control remains available alongside install action.
	requireRole(t, tt, ui.RoleButton, l10n.TR("models.serve.action.dismiss_error")+" · "+m.Name)
	click(t, tt, installLbl)
	tt.Frame()
	if !s.downloadsUI.engineDrawerOpen {
		t.Fatal("expected clicking install action to open engine install drawer without dismissing error")
	}
}
