package pages

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func advanceMotionFrames(tt *ui.Tester, steps int, step time.Duration, check func(stepIdx int)) {
	for i := range steps {
		if i > 0 {
			tt.Advance(step)
		}
		tt.Frame()
		check(i)
	}
}

func makeCatalogFamily(id, title, engine, quant string, fitLevel catalog.FitTier, summary string, speed *float64, refOnly, hfOnly bool) inferyard.ModelCatalogFamily {
	passed, total := 108, 120
	v := inferyard.ModelCatalogVariant{
		ID: id + "-var", Engine: engine, Format: "gguf", Quantization: quant,
		DownloadBytes: 5 << 30, CurationTier: "verified", ReferenceOnly: refOnly,
		URL:       "https://huggingface.co/Org/" + id + "/resolve/main/" + id + ".gguf",
		MirrorURL: pick(hfOnly, "", "https://modelscope.cn/models/Org/"+id+"/resolve/master/"+id+".gguf"),
		Fit: inferyard.ModelCatalogFit{
			Level: fitLevel, Backend: "metal", ReasonCode: "optimal_headroom",
			MemUsedBytes: 6 << 30, MemCapBytes: 32 << 30, MemRatio: 0.25,
		},
		Summary: inferyard.LocalizedText{En: summary, ZhHans: summary},
	}
	if speed != nil {
		v.Evidence = &inferyard.ModelCatalogEvidence{
			ReasoningMode: "on", Engine: engine, Passed: &passed, Total: &total, SpeedTPS: speed,
		}
	}
	return inferyard.ModelCatalogFamily{
		ID: id, Title: title, Publisher: "Org", Params: "8B", Architecture: "Qwen3",
		CurationTier: "verified", Summary: v.Summary, BestVariant: v,
		Variants: []inferyard.ModelCatalogVariant{v},
	}
}

func TestModelCardsMotionCatalogGridFilterAndPagingNoOverlap(t *testing.T) {
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run(loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			s := newRegistryState("models", []core.EngineAsset{
				{Name: "llama-new", Family: "llama-cpp", Version: "b12973", Backend: "metal"},
				{Name: "llama-old", Family: "llama-cpp", Version: "b12800", Backend: "metal"},
			}, nil)
			s.modelsTab = modelsTabDownloadable
			s.device.Snapshot = json.RawMessage(`{"hardware":{"apple_silicon":true,"memory_total_bytes":68719476736,"memory_available_bytes":51539607552}}`)
			spd := 82.4
			var fams []inferyard.ModelCatalogFamily
			for i := range 7 {
				fams = append(fams, makeCatalogFamily(
					fmt.Sprintf("fam-%d", i), fmt.Sprintf("Model Family %d", i),
					"llama-cpp", "Q4_K_M", "optimal", "Balanced general model.", &spd, false, false,
				))
			}
			incompat := makeCatalogFamily("fam-big", "Huge Model 235B", "llama-cpp", "Q4_K_M", "incompatible", "Too large.", nil, false, false)
			incompat.BestVariant.DownloadBytes = 140 << 30
			incompat.Variants[0].DownloadBytes = 140 << 30
			fams = append(fams, incompat)

			st := s.ensureModelCatalogUI()
			st.snapshots["local"] = inferyard.ModelCatalogSnapshot{
				Families:           fams,
				PendingForHardware: []inferyard.ModelCatalogPendingItem{{ArtifactID: "pend-1", FamilyTitle: "Pending"}},
			}
			st.onlyCompatible = true
			src := core.DownloadSourceModelScope
			opts := unifiedCatalogOpts{nodeKey: "local", targetLabel: "Local", source: &src}

			tt := motionTester(1120, 1400, func(c *ui.Context) {
				ui.Column(c).Width(1040).Children(func() { s.renderCatalogDirectory(c, st, st.snapshots["local"], opts) })
			})
			tt.Frame()
			tt.Advance(400 * time.Millisecond)
			tt.Frame()

			compatChip0 := requireAccessName(t, tt, l10n.TR("models.catalog.only_compatible")).Bounds
			source0 := requireFind(t, tt, "ModelScope")
			foldLbl := l10n.TRf("models.catalog.fold.unsupported", "count", 1)

			// Switch engineFilter all -> llama-cpp (mounts versions + spotlight primary):
			// assert no grid card ever overlaps Spotlight or overflows catalog-unsupported-fold mid-motion.
			st.engineFilter = "llama-cpp"
			advanceMotionFrames(tt, 22, 16*time.Millisecond, func(step int) {
				spot := requireRole(t, tt, ui.RoleGroup, "Model Family 0").Bounds
				firstCard := requireRole(t, tt, ui.RoleGroup, "Model Family 1").Bounds
				fold := requireFind(t, tt, foldLbl)
				if firstCard.Y < spot.Y+spot.H-1 {
					t.Fatalf("%s step=%d grid card overlapped spotlight: spot=%+v card=%+v", loc, step, spot, firstCard)
				}
				for i := 1; i <= 4; i++ {
					if card, ok := tt.AccessByRole(ui.RoleGroup, fmt.Sprintf("Model Family %d", i)); ok && card.Bounds.Y+card.Bounds.H > fold.Y+1 {
						t.Fatalf("%s step=%d card %d overflowed unsupported fold: card=%+v fold=%+v", loc, step, i, card.Bounds, fold)
					}
				}
				srcNow := requireFind(t, tt, "ModelScope")
				assertClose(t, loc+" source X stays anchored", source0.X, srcNow.X, 1.0)
				compatNow := requireAccessName(t, tt, l10n.TR("models.catalog.only_compatible")).Bounds
				assertClose(t, loc+" Compatible only stays in filter bar", compatChip0.Y, compatNow.Y, 1.5)
			})

			// Flip page 1 -> page 2 (partial last page) and verify pagination bar Y stays anchored
			// once full-page height is measured, and cards never overlap unsupported fold.
			st.engineFilter = "all"
			tt.Frame()
			tt.Advance(400 * time.Millisecond)
			tt.Frame()
			nextLbl := l10n.TR("models.pagination.next") + " · " + l10n.TR("library.section.catalog_models")
			pagerY0 := requireRole(t, tt, ui.RoleButton, nextLbl).Bounds.Y
			s.modelLibrary.catalogPage = 1
			advanceMotionFrames(tt, 12, 16*time.Millisecond, func(step int) {
				pagerY1 := requireRole(t, tt, ui.RoleButton, nextLbl).Bounds.Y
				assertClose(t, loc+" catalog pager Y on partial last page", pagerY0, pagerY1, 1.5)
			})

			// Mounting version filter beside search control must not flicker placeholder on Frame 1.
			st.engineFilter, st.engineName = "llama-cpp", "llama-new"
			ttNarrow := motionTester(780, 200, func(c *ui.Context) {
				ui.Column(c).Width(540).Children(func() { s.renderCatalogFilterBar(c, st) })
			})
			ttNarrow.Frame()
			ph1 := requireRole(t, ttNarrow, ui.RoleTextField, l10n.TR("models.search.catalog_placeholder")).Description
			ttNarrow.Frame()
			ph2 := requireRole(t, ttNarrow, ui.RoleTextField, l10n.TR("models.search.catalog_placeholder")).Description
			if ph1 != ph2 {
				t.Fatalf("%s search placeholder flickered Frame1->Frame2: %q -> %q", loc, ph1, ph2)
			}
		})
	}
}

func TestModelCardsMotionInstalledCardCheckingEvidenceAndStandalone(t *testing.T) {
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run(loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			eng := core.EngineAsset{Name: "llama-cpp", Family: "llama-cpp", Backend: "metal", Path: "/e/llama"}
			m1 := core.ModelAsset{
				Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen3",
				ContextLength: ptr(int64(32768)), SizeBytes: ptr(int64(5 << 30)),
				Available: true, Deletable: true, Path: "/root-a/Qwen3-8B-Q4_K_M.gguf",
			}
			m2 := m1
			m2.Path = "/root-b/Qwen3-8B-Q4_K_M.gguf"

			s := newRegistryState("models", []core.EngineAsset{eng}, []core.ModelAsset{m1})
			s.ensureDownloadsUI().hostPlatform = "linux/amd64"
			s.checks.Engines[eng.Name] = core.EngineEligibility{State: core.EngineCheckChecking, Family: "llama-cpp"}
			s.checks.Checking = 1
			pending := &pendingAssetDelete{}

			tt := motionTester(500, 560, func(c *ui.Context) {
				ui.Column(c).Width(440).Children(func() {
					inv := s.modelEngineInventory(s.registry.Engines)
					s.installedModelCard(c, m1, inv, pending)
				})
			})
			tt.Frame()
			tt.Advance(400 * time.Millisecond)
			tt.Frame()

			card0 := requireRole(t, tt, ui.RoleGroup, m1.Name).Bounds
			dirLbl := l10n.TRf("models.card.dir_popover_label", "name", m1.Name)
			delLbl := l10n.TRf("models.action.delete_label", "name", m1.Name)
			dir0 := requireRole(t, tt, ui.RoleButton, dirLbl).Bounds
			del0 := requireRole(t, tt, ui.RoleButton, delLbl).Bounds

			// Settle checking -> ready AND arrive async modelEvidence (single-engine with ReportRef):
			// card height and footer icon X coordinates must remain stable.
			s.checks = eligibleChecks(eng)
			s.checks.Checking = 0
			rec := thinkingSpeedRecord("llama-cpp", 64.2)
			rec.ReportRef = "rep-1"
			s.modelEvidence = map[string]core.ModelEvidenceSummary{
				core.NormalizeModelEvidenceKey(m1.Name): {Best: &rec, ByEngine: []core.EngineSpeedRecord{rec}},
			}
			tt.Frame()
			tt.Advance(400 * time.Millisecond)
			tt.Frame()

			cardReady := requireRole(t, tt, ui.RoleGroup, m1.Name).Bounds
			assertClose(t, loc+" checking->ready+evidence card H", card0.H, cardReady.H, 2.0)
			assertClose(t, loc+" checking->ready dir X", dir0.X, requireRole(t, tt, ui.RoleButton, dirLbl).Bounds.X, 0.5)
			assertClose(t, loc+" checking->ready del X", del0.X, requireRole(t, tt, ui.RoleButton, delLbl).Bounds.X, 0.5)
			requireRole(t, tt, ui.RoleButton, l10n.TRf("models.evidence.open_report_label", "model", m1.Name))

			// Standalone lifecycle: idle -> preparing -> running (long endpoint) -> stopping -> failed -> idle.
			// Footer icon X must NEVER shift, header title+badge stays 1 line, subrow stays 1 line.
			title0 := requireRole(t, tt, ui.RoleText, m1.Name).Bounds
			s.standalone.setPreparing(m1.Name, true)
			advanceMotionFrames(tt, 8, 16*time.Millisecond, func(step int) {
				assertClose(t, loc+" preparing dir X", dir0.X, requireRole(t, tt, ui.RoleButton, dirLbl).Bounds.X, 0.5)
				assertClose(t, loc+" preparing del X", del0.X, requireRole(t, tt, ui.RoleButton, delLbl).Bounds.X, 0.5)
				badge := requireAccessName(t, tt, l10n.TR("models.serve.badge.preparing")).Bounds
				assertClose(t, loc+" preparing badge stays on title line", title0.Y+title0.H/2, badge.Y+badge.H/2, 4.0)
				assertClose(t, loc+" preparing card H matches idle", cardReady.H, requireRole(t, tt, ui.RoleGroup, m1.Name).Bounds.H, 2.0)
			})

			s.standalone.setPreparing(m1.Name, false)
			svc := runningStandaloneSvc("svc-1", m1.Name, eng.Name, "llama-cpp", 8192, 48861)
			svc.Endpoint = "http://127.0.0.1:48861/v1/chat/completions/very-long-endpoint-path"
			svc.LogPath = "/tmp/llama-standalone.log"
			s.managedServices = []core.EngineState{svc}
			advanceMotionFrames(tt, 14, 16*time.Millisecond, func(step int) {
				assertClose(t, loc+" running dir X", dir0.X, requireRole(t, tt, ui.RoleButton, dirLbl).Bounds.X, 0.5)
				copyBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("engine.action.copy_endpoint")).Bounds
				logBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("common.action.open_log")).Bounds
				assertClose(t, loc+" standalone subrow icons single line", copyBtn.Y, logBtn.Y, 1.0)
			})

			s.managedServices = nil
			s.standalone.setLastError(m1.Name, core.Err("start_failed"))
			tt.Frame()
			assertClose(t, loc+" failed dir X", dir0.X, requireRole(t, tt, ui.RoleButton, dirLbl).Bounds.X, 0.5)

			// Distinct ExtraModelsRoots with identical Name keep unique keys.
			if installedModelKey(m1) == installedModelKey(m2) {
				t.Fatalf("expected distinct keys for duplicate names across roots: %q", installedModelKey(m1))
			}
		})
	}
}

func TestModelCardsMotionFamilyCardMemoryBarTabsAndSpotlightParity(t *testing.T) {
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run(loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			s := readyState("models")
			s.device.Snapshot = json.RawMessage(`{"platform":"Darwin","architecture":"arm64","apple_silicon":true,"memory_total_bytes":68719476736,"models_disk_free_bytes":549755813888,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M3 Max","metal_supported":true}]}}`)
			spd := 148.6
			shortFam := makeCatalogFamily("short", "Qwen3 8B", "llama-cpp", "Q4_K_M", "fits", "Short summary.", &spd, true, false)
			longFam := makeCatalogFamily("long", "Qwen3 8B Long", "llama-cpp", "Q4_K_M", "optimal",
				"This is a deliberately long model description that spans well beyond two lines on a compact catalog family card to verify clamping and equal card height.",
				&spd, true, false)
			longFam.BestVariant.URL, longFam.BestVariant.MirrorURL = "", ""
			longFam.Variants[0].URL, longFam.Variants[0].MirrorURL = "", ""

			var hShort, hLong float32
			ttCards := batch4Tester(440, 720, 0, func(c *ui.Context) {
				ui.Column(c).Width(360).Gap(12).Children(func() {
					ui.Column(c).FillWidth().Label("card-short").Children(func() {
						s.renderCatalogFamilyCard(c, shortFam, unifiedCatalogOpts{nodeKey: "local"})
					})
					ui.Column(c).FillWidth().Label("card-long").Children(func() {
						s.renderCatalogFamilyCard(c, longFam, unifiedCatalogOpts{nodeKey: "local"})
					})
				})
			})
			ttCards.Frame()
			hShort = requireAccessName(t, ttCards, "card-short").Bounds.H
			hLong = requireAccessName(t, ttCards, "card-long").Bounds.H
			assertClose(t, loc+" short vs long summary + homepage parity", hShort, hLong, 1.5)

			// Live Fit level transitions must NOT change card height or wrap variant well.
			for _, lvl := range []catalog.FitTier{"optimal", "tight", "hybrid", "incompatible", "fits"} {
				shortFam.BestVariant.Fit.Level = lvl
				shortFam.Variants[0].Fit.Level = lvl
				ttCards.Frame()
				assertClose(t, loc+" live Fit "+string(lvl)+" card H", hShort, requireAccessName(t, ttCards, "card-short").Bounds.H, 1.0)
			}

			// Memory bar stays single-line at Larger font.
			setActiveFontSize(core.FontSizeLarger)
			var memBarH float32
			ttBar := batch4Tester(360, 80, 1.35, func(c *ui.Context) {
				ui.Column(c).Width(300).Children(func() {
					ui.Column(c).FillWidth().Label("mem-bar-host").Children(func() {
						renderCatalogMemoryBar(c, shortFam.BestVariant.Fit)
					})
				})
			})
			ttBar.Frame()
			memBarH = requireAccessName(t, ttBar, "mem-bar-host").Bounds.H
			setActiveFontSize(core.FontSizeDefault)
			if memBarH > 32 {
				t.Fatalf("%s memory bar wrapped at Larger font: H=%.1f", loc, memBarH)
			}

			// Spotlight skeleton vs loaded height parity (within 50px, not ~240px).
			snap := s.launchableSpotlight(s.modelCatalogSnapshotFor("local", s.device.Snapshot))
			opts := s.modelsCatalogOpts(nil, false, core.NodeSnapshot{})
			opts.showBrowseAll = true
			var skelH, loadedH float32
			ttSpot := batch4Tester(920, 900, 0, func(c *ui.Context) {
				ui.Column(c).Width(860).Gap(16).Children(func() {
					ui.Column(c).FillWidth().Gap(tokens(c).Density.Row).Label("spot-skel-host").Children(func() {
						renderCatalogSpotlightSkeleton(c, opts)
					})
					ui.Column(c).FillWidth().Gap(tokens(c).Density.Row).Label("spot-loaded-host").Children(func() {
						s.renderCatalogSpotlightHeader(c, opts)
						if snap.Spotlight.Primary != nil {
							if pf, ok := findCatalogFamily(snap.Families, snap.Spotlight.Primary.FamilyID); ok {
								s.renderCatalogSpotlightPrimary(c, pf, opts)
							}
						}
						s.renderCatalogSpotlightSidePicks(c, snap, opts)
					})
				})
			})
			ttSpot.Frame()
			skelH = requireAccessName(t, ttSpot, "spot-skel-host").Bounds.H
			loadedH = requireAccessName(t, ttSpot, "spot-loaded-host").Bounds.H
			if diff := skelH - loadedH; diff > 40 || diff < -40 {
				t.Fatalf("%s spotlight skeleton vs loaded height mismatch: skel=%.1f loaded=%.1f (diff=%.1f, sidePicks=%d)", loc, skelH, loadedH, diff, len(snap.Spotlight.SidePicks))
			}

			// Spotlight metrics reserve memory column height when MemUsedBytes == 0,
			// and side picks stay single-line and column-aligned across measured/reference/unmeasured rows.
			vMetric := shortFam.BestVariant
			ttMet := batch4Tester(640, 200, 0, func(c *ui.Context) {
				ui.Column(c).Width(600).Label("spot-metrics-host").Children(func() {
					renderCatalogSpotlightMetrics(c, vMetric, 0)
				})
			})
			ttMet.Frame()
			metH0 := requireAccessName(t, ttMet, "spot-metrics-host").Bounds.H
			vMetric.Fit.MemUsedBytes = 0
			ttMet.Frame()
			assertClose(t, loc+" spotlight metrics reserved memory column H", metH0, requireAccessName(t, ttMet, "spot-metrics-host").Bounds.H, 0.5)

			spd1, spd2 := 148.6, 82.0
			spSnap := inferyard.ModelCatalogSnapshot{
				Families: []inferyard.ModelCatalogFamily{
					makeCatalogFamily("sp-ref", "Ref Model", "llama-cpp", "Q4_K_M", "optimal", "Ref", &spd1, true, false),
					makeCatalogFamily("sp-meas", "Meas Model", "llama-cpp", "Q4_K_M", "fits", "Meas", &spd2, false, false),
					makeCatalogFamily("sp-none", "Unmeas Model", "llama-cpp", "Q4_K_M", "fits", "Unmeas", nil, false, false),
				},
				Spotlight: inferyard.ModelCatalogSpotlight{
					SidePicks: []inferyard.ModelCatalogSpotlightPick{
						{FamilyID: "sp-ref", Role: "fast"}, {FamilyID: "sp-meas", Role: "coding"}, {FamilyID: "sp-none", Role: "stretch"},
					},
				},
			}
			ttSide := batch4Tester(720, 320, 0, func(c *ui.Context) {
				ui.Column(c).Width(680).Children(func() { s.renderCatalogSpotlightSidePicks(c, spSnap, opts) })
			})
			ttSide.Frame()
			rRef := requireRole(t, ttSide, ui.RoleButton, l10n.TR("models.catalog.spot.fast")+" Ref Model").Bounds
			rMeas := requireRole(t, ttSide, ui.RoleButton, l10n.TR("models.catalog.spot.coding")+" Meas Model").Bounds
			rNone := requireRole(t, ttSide, ui.RoleButton, l10n.TR("models.catalog.spot.stretch")+" Unmeas Model").Bounds
			assertClose(t, loc+" side-pick uniform row H (ref vs meas)", rRef.H, rMeas.H, 1.0)
			assertClose(t, loc+" side-pick uniform row H (ref vs unmeasured)", rRef.H, rNone.H, 1.0)

			// models-tabs-header stays identical height across all 3 tabs even at narrow 520px width.
			var tabPanelY float32
			sTabs := readyState("models")
			sTabs.device.Snapshot = s.device.Snapshot
			pending := &pendingAssetDelete{}
			ttTabs := batch4Tester(560, 900, 0, func(c *ui.Context) {
				ui.Column(c).Width(520).Children(func() {
					sTabs.libraryModelsTab(c, false, core.NodeSnapshot{}, sTabs.registry, pending)
				})
			})
			for idx, tab := range []int{modelsTabRecommended, modelsTabInstalled, modelsTabDownloadable} {
				sTabs.modelsTab = tab
				ttTabs.Frame()
				tabRect := requireRole(t, ttTabs, ui.RoleTab, l10n.TR("models.tab.recommended")).Bounds
				if idx == 0 {
					tabPanelY = tabRect.Y + tabRect.H
				} else {
					assertClose(t, loc+" models-tabs-header bottom Y", tabPanelY, tabRect.Y+tabRect.H, 0.5)
				}
			}
		})
	}
}

func TestModelCardsMotionPolystrataDrawerStarterAndDirTrigger(t *testing.T) {
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run(loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			// #8: PolyStrata guided install row preserves badge width, action slot, and running body height.
			s := readyState("engines")
			task := core.DownloadTask{
				TaskId: "poly-stab", Kind: "polystrata", DisplayName: "PolyStrata Runtime",
				State: "downloading", Stage: "setup_engine", StartedAt: time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339Nano),
			}
			ttPoly := batch4Tester(820, 320, 0, func(c *ui.Context) {
				ui.Column(c).Width(760).Label("poly-host").Children(func() { s.polystrataDownloadTaskCard(c, task) })
			})
			ttPoly.Frame()
			hNoDetail := requireAccessName(t, ttPoly, "poly-host").Bounds.H
			badgeW0 := requireAccessName(t, ttPoly, l10n.TR("downloads.badge.installing")).Bounds.W
			task.Detail = ptr("Installing runtime wheels 14/40")
			ttPoly.Frame()
			assertClose(t, loc+" polystrata height on Detail arrival", hNoDetail, requireAccessName(t, ttPoly, "poly-host").Bounds.H, 0.5)
			task.State = "done"
			ttPoly.Frame()
			assertClose(t, loc+" polystrata badge width downloading->done", badgeW0, requireAccessName(t, ttPoly, l10n.TR("downloads.badge.installed")).Bounds.W, 0.5)

			// #8: Remote download row Failed badge slot does not shift progress text.
			sRem := remoteFormTestState("models", true)
			node := sRem.nodes.snapshots[0]
			rdl := core.RemoteDownloadTask{TaskID: "r1", Kind: "model", Title: "Qwen3-8B", Source: "modelscope", State: "downloading", DownloadedBytes: 2 << 20, TotalBytes: 8 << 20}
			ttRem := batch4Tester(860, 200, 0, func(c *ui.Context) {
				ui.Column(c).Width(800).Children(func() { sRem.renderRemoteDownloadRow(c, node, rdl) })
			})
			ttRem.Frame()
			prog0 := requireFind(t, ttRem, "2.00 MiB / 8.00 MiB")
			rdl.State = "failed"
			ttRem.Frame()
			prog1 := requireFind(t, ttRem, "2.00 MiB / 8.00 MiB")
			assertClose(t, loc+" remote download progress X on failed", prog0.X, prog1.X, 1.0)

			// #9: Model family drawer variant switch between two HF-only variants causes 0px bounce.
			sDraw := readyState("models")
			vA := makeCatalogFamily("hf", "HF Model", "llama-cpp", "Q4_K_M", "optimal", "HF model", nil, false, true).BestVariant
			vA.ID = "hf-q4"
			vB := vA
			vB.ID, vB.Quantization, vB.DownloadBytes = "hf-q8", "Q8_0", 9<<30
			hfFam := makeCatalogFamily("hf", "HF Model", "llama-cpp", "Q4_K_M", "optimal", "HF model", nil, false, true)
			hfFam.BestVariant, hfFam.Variants = vA, []inferyard.ModelCatalogVariant{vA, vB}
			stDraw := sDraw.ensureModelCatalogUI()
			stDraw.snapshots["local"] = inferyard.ModelCatalogSnapshot{Families: []inferyard.ModelCatalogFamily{hfFam}}
			sDraw.openModelFamilyDrawer("local", "hf", "hf-q4")
			ttDraw := motionTester(700, 760, func(c *ui.Context) { sDraw.renderModelFamilyDrawer(c) })
			ttDraw.Frame()
			ttDraw.Advance(400 * time.Millisecond)
			ttDraw.Frame()
			varRow0 := requireRole(t, ttDraw, ui.RoleButton, "Q4_K_M llama-cpp").Bounds
			stDraw.drawerVariantID = "hf-q8"
			advanceMotionFrames(ttDraw, 14, 16*time.Millisecond, func(step int) {
				varRowNow := requireRole(t, ttDraw, ui.RoleButton, "Q4_K_M llama-cpp").Bounds
				assertClose(t, loc+" drawer HF-only switch no bounce", varRow0.Y, varRowNow.Y, 1.0)
			})

			// #10: Starter action bar stays single-height across radio switches + dir-trigger has no border jump.
			sSt := readyState("overview")
			dlUI := sSt.ensureDownloadsUI()
			opts := []starterOption{
				{Engine: "polystrata", ModelID: "poly-1", ModelTitle: "Poly"},
				{Engine: "llama-cpp", ModelID: "model-qwen3-8b-q4km", ModelTitle: "Qwen3 8B"},
				{Engine: "mlx-lm", ModelID: "hf-only-unlisted", ModelTitle: "HF Only"},
			}
			chosenIdx := 0
			ttBar := batch4Tester(820, 140, 0, func(c *ui.Context) {
				ui.Column(c).Width(760).Label("starter-bar-host").Children(func() {
					sSt.renderStarterActionBar(c, dlUI, opts[chosenIdx], "overview", true)
				})
			})
			ttBar.Frame()
			barH0 := requireAccessName(t, ttBar, "starter-bar-host").Bounds.H
			for i := 1; i < len(opts); i++ {
				chosenIdx = i
				ttBar.Frame()
				assertClose(t, loc+" starter action bar H across radios", barH0, requireAccessName(t, ttBar, "starter-bar-host").Bounds.H, 1.0)
			}

			var wantSz float32
			ttDir := batch4Tester(320, 120, 0, func(c *ui.Context) {
				wantSz = squareIconButtonSize(c)
				ui.Row(c).Children(func() { sSt.modelCardDirHoverButton(c, "k1", "Model", "/tmp/m.gguf", true) })
			})
			ttDir.Frame()
			dirLbl := l10n.TRf("models.card.dir_popover_label", "name", "Model")
			dirClosed := requireRole(t, ttDir, ui.RoleButton, dirLbl).Bounds
			assertClose(t, loc+" dir-trigger size matches squareIconButtonSize", wantSz, dirClosed.W, 0.5)
			click(t, ttDir, dirLbl)
			ttDir.Frame()
			dirOpen := requireRole(t, ttDir, ui.RoleButton, dirLbl).Bounds
			assertClose(t, loc+" dir-trigger open width parity", dirClosed.W, dirOpen.W, 0.2)
			assertClose(t, loc+" dir-trigger open height parity", dirClosed.H, dirOpen.H, 0.2)
		})
	}
}
