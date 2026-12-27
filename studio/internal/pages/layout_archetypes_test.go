package pages

import (
	"math"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

func TestAdaptiveGridColumnsMath(t *testing.T) {
	cases := []struct {
		name     string
		availW   float32
		minCardW float32
		gap      float32
		maxCols  int
		want     int
	}{
		{"window_1140_content_842_one_col", 842, modelCardMinWidth, 12, 3, 1},
		{"window_1230_content_932_two_cols", 932, modelCardMinWidth, 12, 3, 2},
		{"window_1260_content_1260_two_cols", 1260, modelCardMinWidth, 12, 3, 2},
		{"window_880_content_880_one_col", 880, modelCardMinWidth, 12, 3, 1},
		{"window_1380_content_1380_three_cols", 1380, modelCardMinWidth, 12, 3, 3},
		{"window_1740_content_1442_three_cols", 1442, modelCardMinWidth, 12, 3, 3},
		{"exact_two_col_boundary", 892, modelCardMinWidth, 12, 3, 2},
		{"just_below_two_col_boundary", 891, modelCardMinWidth, 12, 3, 1},
		{"exact_three_col_boundary", 1344, modelCardMinWidth, 12, 3, 3},
		{"just_below_three_col_boundary", 1343, modelCardMinWidth, 12, 3, 2},
		{"narrow_single_col", 600, modelCardMinWidth, 12, 3, 1},
		{"engine_cards_wide_two_cols", 1442, 520, 12, 2, 2},
		{"engine_cards_narrow_one_col", 842, 520, 12, 2, 1},
		{"clamped_to_max_cols", 2400, 300, 12, 3, 3},
		{"zero_width_safe", 0, modelCardMinWidth, 12, 3, 1},
		{"max_cols_one", 1600, modelCardMinWidth, 12, 1, 1},
		{"negative_gap_clamped", 800, 400, -10, 3, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := adaptiveGridColumns(tc.availW, tc.minCardW, tc.gap, tc.maxCols); got != tc.want {
				t.Fatalf("adaptiveGridColumns(%.1f, %.1f, %.1f, %d) = %d, want %d", tc.availW, tc.minCardW, tc.gap, tc.maxCols, got, tc.want)
			}
		})
	}
}

func TestLayoutArchetypesHeadless(t *testing.T) {
	t.Run("centered_canvas_bounds_and_width_hint", func(t *testing.T) {
		var observedWide, observedNarrow float32
		ttWide := renderThemed(func() {
			withContainerWidthHint(1740, func() {
				centeredCanvas(layoutMaxFocusedFlow, func() {
					observedWide = estimatedContentWidth()
					ui.Box().Label("canvas-probe").Style(wFill, style.Height(40))
				})
			})
		}, 1740, 400)
		defer ttWide.Close()
		rWide := requireFind(t, ttWide, "canvas-probe")
		if math.Abs(float64(rWide.W-layoutMaxFocusedFlow)) > 2 {
			t.Fatalf("wide centeredCanvas width = %.1f, want %.1f", rWide.W, layoutMaxFocusedFlow)
		}
		wantX := (1740 - layoutMaxFocusedFlow) / 2
		if math.Abs(float64(rWide.X-wantX)) > 2 {
			t.Fatalf("wide centeredCanvas X = %.1f, want centered %.1f", rWide.X, wantX)
		}
		if math.Abs(float64(observedWide-layoutMaxFocusedFlow)) > 2 {
			t.Fatalf("wide width hint = %.1f, want %.1f", observedWide, layoutMaxFocusedFlow)
		}

		ttNarrow := renderThemed(func() {
			withContainerWidthHint(900, func() {
				centeredCanvas(layoutMaxFocusedFlow, func() {
					observedNarrow = estimatedContentWidth()
					ui.Box().Label("canvas-probe-narrow").Style(wFill, style.Height(40))
				})
			})
		}, 900, 400)
		defer ttNarrow.Close()
		rNarrow := requireFind(t, ttNarrow, "canvas-probe-narrow")
		if math.Abs(float64(rNarrow.W-900)) > 2 || rNarrow.X > 2 {
			t.Fatalf("narrow centeredCanvas rect = %+v, want X=0 W=900", rNarrow)
		}
		if math.Abs(float64(observedNarrow-900)) > 2 {
			t.Fatalf("narrow width hint = %.1f, want 900", observedNarrow)
		}
	})

	t.Run("workbench_side_by_side_wide_and_stacked_narrow", func(t *testing.T) {
		ttWide := renderThemed(func() {
			withContainerWidthHint(1600, func() {
				layoutWorkbench(
					func() { ui.Box().Label("wb-primary").Style(wFill, style.Height(80)) },
					func() { ui.Box().Label("wb-secondary").Style(wFill, style.Height(80)) },
				)
			})
		}, 1600, 400)
		defer ttWide.Close()
		pW := requireFind(t, ttWide, "wb-primary")
		sW := requireFind(t, ttWide, "wb-secondary")
		if sW.X <= pW.X+pW.W {
			t.Fatalf("wide workbench should place secondary to the right of primary: primary=%+v secondary=%+v", pW, sW)
		}
		if math.Abs(float64(pW.Y-sW.Y)) > 2 {
			t.Fatalf("wide workbench columns misaligned vertically: primary.Y=%.1f secondary.Y=%.1f", pW.Y, sW.Y)
		}
		if pW.W <= sW.W {
			t.Fatalf("7:5 workbench primary (%.1f) should be wider than secondary (%.1f)", pW.W, sW.W)
		}
		totalW := (sW.X + sW.W) - pW.X
		if math.Abs(float64(totalW-layoutMaxWorkbench)) > 4 {
			t.Fatalf("wide workbench span = %.1f, want %.1f", totalW, layoutMaxWorkbench)
		}

		ttNarrow := renderThemed(func() {
			withContainerWidthHint(960, func() {
				layoutWorkbench(
					func() { ui.Box().Label("wb-primary-n").Style(wFill, style.Height(80)) },
					func() { ui.Box().Label("wb-secondary-n").Style(wFill, style.Height(80)) },
				)
			})
		}, 960, 400)
		defer ttNarrow.Close()
		pN := requireFind(t, ttNarrow, "wb-primary-n")
		sN := requireFind(t, ttNarrow, "wb-secondary-n")
		if sN.Y < pN.Y+pN.H {
			t.Fatalf("narrow workbench should stack vertically: primary=%+v secondary=%+v", pN, sN)
		}

		ttSections := renderThemed(func() {
			withContainerWidthHint(1600, func() {
				g := design.TokensOf().Space.Rel.Group
				layoutWorkbench(
					func() {
						workbenchSection(g, "Left Section", nil, func() {
							ui.Box().Role(ui.RoleGroup).Label("left-section-card").Style(wFill, style.Height(80))
						})
					},
					func() {
						workbenchSection(g, "Right Section", func() {
							refreshIconButton("Refresh", false)
						}, func() {
							ui.Box().Role(ui.RoleGroup).Label("right-section-card").Style(wFill, style.Height(80))
						})
					},
				)
			})
		}, 1600, 400)
		defer ttSections.Close()
		lCard := requireRole(t, ttSections, ui.RoleGroup, "left-section-card").Bounds
		rCard := requireRole(t, ttSections, ui.RoleGroup, "right-section-card").Bounds
		if math.Abs(float64(lCard.Y-rCard.Y)) > 0.5 {
			t.Fatalf("workbenchSection cards misaligned with asymmetric trailing action: left=%+v right=%+v", lCard, rCard)
		}
	})

	t.Run("split_inspector_clamping_and_responsive_stack", func(t *testing.T) {
		if clampInspectorWidth(0) != layoutInspectorDefaultW || clampInspectorWidth(200) != layoutInspectorMinW || clampInspectorWidth(600) != layoutInspectorMaxW {
			t.Fatalf("clampInspectorWidth failed: 0->%.0f 200->%.0f 600->%.0f", clampInspectorWidth(0), clampInspectorWidth(200), clampInspectorWidth(600))
		}
		ttWide := renderThemed(func() {
			withContainerWidthHint(1680, func() {
				layoutSplitInspector(
					func() { ui.Box().Label("si-main").Style(wFill, style.Height(90)) },
					func() { ui.Box().Label("si-insp").Style(wFill, style.Height(90)) },
					0,
				)
			})
		}, 1680, 400)
		defer ttWide.Close()
		mR := requireFind(t, ttWide, "si-main")
		iR := requireFind(t, ttWide, "si-insp")
		if iR.X <= mR.X+mR.W {
			t.Fatalf("wide splitInspector should sit side-by-side: main=%+v insp=%+v", mR, iR)
		}
		if math.Abs(float64(iR.W-layoutInspectorDefaultW)) > 2 {
			t.Fatalf("splitInspector width = %.1f, want %.1f", iR.W, layoutInspectorDefaultW)
		}

		ttNarrow := renderThemed(func() {
			withContainerWidthHint(920, func() {
				layoutSplitInspector(
					func() { ui.Box().Label("si-main-n").Style(wFill, style.Height(90)) },
					func() { ui.Box().Label("si-insp-n").Style(wFill, style.Height(90)) },
					380,
				)
			})
		}, 920, 400)
		defer ttNarrow.Close()
		mN := requireFind(t, ttNarrow, "si-main-n")
		iN := requireFind(t, ttNarrow, "si-insp-n")
		if iN.Y < mN.Y+mN.H {
			t.Fatalf("narrow splitInspector should stack vertically: main=%+v insp=%+v", mN, iN)
		}
	})

	t.Run("focused_dual_empty_wide_and_narrow", func(t *testing.T) {
		ttWide := renderThemed(func() {
			withContainerWidthHint(1400, func() {
				layoutFocusedDualEmpty(
					func() { ui.Box().Label("de-left").Style(wFill, style.Height(70)) },
					func() { ui.Box().Label("de-right").Style(wFill, style.Height(70)) },
				)
			})
		}, 1400, 300)
		defer ttWide.Close()
		lR := requireFind(t, ttWide, "de-left")
		rR := requireFind(t, ttWide, "de-right")
		if rR.X <= lR.X+lR.W || math.Abs(float64(lR.W-rR.W)) > 2 {
			t.Fatalf("wide dualEmpty should be 2 equal columns: left=%+v right=%+v", lR, rR)
		}
		if span := (rR.X + rR.W) - lR.X; math.Abs(float64(span-layoutMaxFocusedDualEmpty)) > 4 {
			t.Fatalf("dualEmpty span = %.1f, want %.1f", span, layoutMaxFocusedDualEmpty)
		}

		ttNarrow := renderThemed(func() {
			withContainerWidthHint(840, func() {
				layoutFocusedDualEmpty(
					func() { ui.Box().Label("de-left-n").Style(wFill, style.Height(70)) },
					func() { ui.Box().Label("de-right-n").Style(wFill, style.Height(70)) },
				)
			})
		}, 840, 300)
		defer ttNarrow.Close()
		lN := requireFind(t, ttNarrow, "de-left-n")
		rN := requireFind(t, ttNarrow, "de-right-n")
		if rN.Y < lN.Y+lN.H {
			t.Fatalf("narrow dualEmpty should stack vertically: left=%+v right=%+v", lN, rN)
		}
	})

	t.Run("adaptive_grid_columns_and_data_canvas_table", func(t *testing.T) {
		var colsWide, cols1140 int
		ttWide := renderThemed(func() {
			withContainerWidthHint(1442, func() {
				layoutAdaptiveGrid(modelCardMinWidth, 3, 12, func(cols int) {
					colsWide = cols
					for i := range 3 {
						ui.Box().Label(string(rune('A'+i))+"-card").Style(wFill, style.Height(60))
					}
				})
			})
		}, 1442, 300)
		defer ttWide.Close()
		if colsWide != 3 {
			t.Fatalf("1442px adaptiveGrid cols = %d, want 3", colsWide)
		}
		rA, rC := requireFind(t, ttWide, "A-card"), requireFind(t, ttWide, "C-card")
		if math.Abs(float64(rA.Y-rC.Y)) > 2 || rC.X <= rA.X+rA.W {
			t.Fatalf("expected 3 cards on one row: A=%+v C=%+v", rA, rC)
		}

		tt1140 := renderThemed(func() {
			withContainerWidthHint(932, func() {
				layoutAdaptiveGrid(modelCardMinWidth, 3, 12, func(cols int) {
					cols1140 = cols
					for i := range 3 {
						ui.Box().Label(string(rune('A'+i))+"-card-sm").Style(wFill, style.Height(60))
					}
				})
			})
		}, 932, 300)
		defer tt1140.Close()
		if cols1140 != 2 {
			t.Fatalf("932px adaptiveGrid cols = %d, want 2", cols1140)
		}
		rA2, rB2, rC2 := requireFind(t, tt1140, "A-card-sm"), requireFind(t, tt1140, "B-card-sm"), requireFind(t, tt1140, "C-card-sm")
		if math.Abs(float64(rA2.Y-rB2.Y)) > 2 || rC2.Y < rA2.Y+rA2.H {
			t.Fatalf("expected 2 cols then wrap: A=%+v B=%+v C=%+v", rA2, rB2, rC2)
		}

		tbl := pageTableState{
			Key:   func(i int) any { return i },
			Label: func(i int) string { return "row-0" },
		}
		cols := []ui.TableColumn{
			{Title: "Name", Width: 200},
			{Title: "Engine", Width: 180},
			numericColumnOf(ui.TableColumn{Title: "Speed", Width: 120}),
			{Title: "Note", Width: 200},
		}
		ttTbl := renderThemed(func() {
			withContainerWidthHint(1600, func() {
				layoutDataCanvas(func() {
					pageTable(&tbl, "wide-data-table", cols, 1, func(_, col int) {
						ui.Text([]string{"Qwen3-0.6B", "llama.cpp", "156.9", "ok"}[col])
					})
				})
			})
		}, 1600, 300)
		defer ttTbl.Close()
		tblRect := requireFind(t, ttTbl, "wide-data-table")
		noteRect := requireFind(t, ttTbl, "Note")
		trailingGap := (tblRect.X + tblRect.W) - (noteRect.X + noteRect.W)
		if trailingGap > 420 {
			t.Fatalf("pageTable left excessive trailing gap %.1fpx (table=%+v noteHeader=%+v)", trailingGap, tblRect, noteRect)
		}
	})

	t.Run("dual_layer_memory_truth_and_global_task_pill", func(t *testing.T) {
		assess := core.DualLayerMemoryAssessment{
			Hardware: core.HardwareFit{
				Status:      core.HardwareFitOptimal,
				Known:       true,
				Fits:        true,
				Pool:        "unified",
				TotalGB:     64,
				CapGB:       48,
				EstimatedGB: 8.3,
			},
			Live: core.LiveLaunchability{
				Status:               core.LiveLaunchRunnableAfterStop,
				Known:                true,
				RunnableNow:          false,
				RunnableAfterStop:    true,
				EstimatedGB:          8.3,
				LiveFreeGB:           1.1,
				AvailableAfterStopGB: 31.1,
				ManagedUsedGB:        30.0,
				ReclaimableGB:        30.0,
				ShortfallNowGB:       7.2,
			},
		}
		tot, osGB, mgGB, freeGB, ok := liveMemoryBarSegments(assess)
		if !ok || tot != 64 || math.Abs(osGB-32.9) > 0.05 || mgGB != 30.0 || freeGB != 1.1 {
			t.Fatalf("liveMemoryBarSegments = (tot=%.1f os=%.1f mg=%.1f free=%.1f ok=%v)", tot, osGB, mgGB, freeGB, ok)
		}

		clicked := false
		tt := renderThemed(func() {
			ui.Column().Style(style.Width(240), style.Gap(design.TokensOf().Space.Rel.Group), style.Padding(12)).Children(func() {
				renderDualLayerMemoryBadges(assess)
				renderLiveMemoryBar(assess)
				renderGlobalActiveTaskPill(globalActiveTask{
					Kind:     "sweep",
					Title:    "Qwen3-0.6B-Q8_0 Tuning",
					Detail:   "4/120 · ~6m",
					Fraction: 0.35,
					OnClick:  func() { clicked = true },
				})
			})
		}, 320, 400)
		defer tt.Close()
		allText := strings.Join(tt.Texts(), "\n")
		if strings.Contains(allText, "内存充足") {
			t.Fatalf("must NEVER display '内存充足' when Live.Status != LiveLaunchRunnableNow; texts=%q", allText)
		}
		requireTexts(t, tt, tr("common.memory_status.runnable_after_stop"), "Qwen3-0.6B-Q8_0 Tuning", "4/120 · ~6m")
		clickMatchedRoleWhere(t, tt, ui.RoleButton, "task-pill", false, func(name string) bool {
			return strings.Contains(name, "Qwen3-0.6B-Q8_0 Tuning")
		})
		if !clicked {
			t.Fatal("clicking global active task pill did not invoke OnClick")
		}
	})
}
