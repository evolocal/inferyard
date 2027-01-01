package pages

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

func TestPropCompositeRowAndCardAXSubtreeNonPruning(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		engID := rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", "omlx"}).Draw(rt, "engID")
		engName := rapid.SampledFrom([]string{"llama.cpp", "MLX-LM", "vLLM Engine", "oMLX"}).Draw(rt, "engName")
		famTitle := rapid.SampledFrom([]string{"Qwen3 8B", "DeepSeek R1", "Gemma 3 12B"}).Draw(rt, "famTitle")
		nVariants := rapid.IntRange(1, 3).Draw(rt, "nVariants")
		reportID := fmt.Sprintf("rep-%d", rapid.IntRange(100, 9999).Draw(rt, "repNum"))

		variants := make([]inferyard.ModelCatalogVariant, nVariants)
		for i := range nVariants {
			variants[i] = inferyard.ModelCatalogVariant{
				ID:            fmt.Sprintf("var-%d", i),
				Quantization:  fmt.Sprintf("Q4_%d", i),
				Format:        "gguf",
				Engine:        "llama-cpp",
				DownloadBytes: 4 << 30,
				URL:           "https://example.com/model.gguf",
			}
		}
		fam := inferyard.ModelCatalogFamily{
			ID:          "fam-1",
			Title:       famTitle,
			Publisher:   "TestPub",
			BestVariant: variants[0],
			Variants:    variants,
		}

		s := readyState("engines")
		engOpened := 0
		tt := renderThemed(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				s.renderCatalogEngineRow(catalogEngineRowSpec{
					key:    "prop-eng-row",
					fam:    core.EngineFamilyCatalog{ID: engID, Name: engName, Description: "Fast engine"},
					onOpen: func() { engOpened++ },
					actions: func() {
						inlineButton(design.ButtonPrimary, "InstallCTA").OnClick(func() {})
					},
				})
				s.renderCatalogFamilyCard(fam, unifiedCatalogOpts{nodeKey: core.LocalNodeID, keyPrefix: "prop"})
				layout := reportTableLayout{padX: 12, colGap: 8, engineW: 110, passW: 110, throughputW: 110, memoryW: 100, actionsW: 60}
				s.renderUnifiedReportRow(core.UnifiedReportSummary{
					ReportRef: reportID,
					ReportSummary: core.ReportSummary{
						ReportId:     reportID,
						RunSummaries: []core.ReportListRun{{Model: famTitle}},
					},
				}, false, "", layout)
			})
		}, 980, 720)
		defer tt.Close()
		settleFrames(tt)

		all := tt.AccessAll()
		var engGroup, famGroup, repBtn *ui.AccessInfo
		hasEngTitleText := false
		hasInstallCTA := false
		hasFamTitleText := false
		wantFamAria := trf("models.catalog.variants_aria", "model", famTitle, "count", nVariants)
		wantRepAria := l10n.TRf("reports.list.open_aria", "id", reportID)

		for i := range all {
			n := &all[i]
			if n.Name == engName && n.Role == ui.RoleButton {
				rt.Fatalf("engine row exposed RoleButton instead of RoleGroup")
			}
			if n.Name == engName && n.Role == ui.RoleGroup {
				engGroup = n
			}
			if n.Name == engName && n.Role == ui.RoleText {
				hasEngTitleText = true
			}
			if n.Name == "InstallCTA" && n.Role == ui.RoleButton {
				hasInstallCTA = true
			}
			if n.Name == wantFamAria && n.Role == ui.RoleButton {
				rt.Fatalf("family card exposed RoleButton instead of RoleGroup")
			}
			if n.Name == wantFamAria && n.Role == ui.RoleGroup {
				famGroup = n
			}
			if n.Name == famTitle && n.Role == ui.RoleText {
				hasFamTitleText = true
			}
			if n.Name == wantRepAria && n.Role == ui.RoleButton {
				repBtn = n
			}
		}

		if engGroup == nil || !hasEngTitleText || !hasInstallCTA {
			rt.Fatalf("engine row AX subtree pruned: group=%v title=%v cta=%v", engGroup != nil, hasEngTitleText, hasInstallCTA)
		}
		if famGroup == nil || !hasFamTitleText {
			rt.Fatalf("family card AX subtree pruned: group=%v title=%v", famGroup != nil, hasFamTitleText)
		}
		if repBtn == nil {
			rt.Fatalf("report row missing RoleButton labeled %q", wantRepAria)
		}
		tt.ClickAt(ui.Point{X: engGroup.Bounds.X + 20, Y: engGroup.Bounds.Y + engGroup.Bounds.H/2})
		tt.Frame()
		if engOpened != 1 {
			rt.Fatalf("clicking engine RoleGroup did not trigger onOpen: count=%d", engOpened)
		}
		tt.ClickAt(repBtn.Bounds.Center())
		tt.Frame()
		if s.openedReport == nil || s.openedReport.reference != reportID {
			rt.Fatalf("clicking report open button did not open %q: opened=%+v", reportID, s.openedReport)
		}
	})
}

func TestPropDisabledSelectFieldStableHintWithMinHAXPopupRoleAndValue(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.SampledFrom([]string{"Engine", "Model", "推理引擎", "目标模型"}).Draw(rt, "name")
		desc := rapid.SampledFrom([]string{"", "Select an engine first", "请先安装引擎"}).Draw(rt, "desc")
		placeholder := rapid.SampledFrom([]string{"No models installed", "Select...", "暂无可用模型"}).Draw(rt, "placeholder")
		minH := float32(rapid.SampledFrom([]int{0, 32, 44}).Draw(rt, "minH"))

		tt := renderThemed(func() {
			ui.Column().Style(style.Width(400), style.Padding(8)).Children(func() {
				disabledSelectFieldStableHintWithMinH(name, desc, placeholder, minH)
			})
		}, 480, 200)
		defer tt.Close()
		settleFrames(tt)

		var found *ui.AccessInfo
		for i := range tt.AccessAll() {
			n := tt.AccessAll()[i]
			if n.Role == ui.RoleMenuButton && n.Name == name {
				rt.Fatalf("disabledSelectFieldStableHintWithMinH exposed RoleMenuButton instead of RolePopUpButton")
			}
			if n.Role == ui.RolePopUpButton && n.Name == name {
				cp := n
				found = &cp
			}
		}
		if found == nil {
			rt.Fatalf("missing RolePopUpButton named %q", name)
		}
		if !found.Disabled {
			rt.Fatalf("disabledSelectFieldStableHintWithMinH %q must have Disabled=true", name)
		}
		if found.Value != placeholder {
			rt.Fatalf("disabledSelectFieldStableHintWithMinH %q Value=%q want=%q", name, found.Value, placeholder)
		}
		beforeNodes := len(tt.AccessAll())
		tt.ClickAt(found.Bounds.Center())
		tt.Frame()
		if len(tt.AccessAll()) != beforeNodes {
			rt.Fatalf("clicking disabledSelectFieldStableHintWithMinH altered AX tree node count: %d -> %d", beforeNodes, len(tt.AccessAll()))
		}
	})
}

func TestPropServiceEndpointCopyChipExposesAddressInAXLabel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https"}).Draw(rt, "scheme")
		host := rapid.SampledFrom([]string{"127.0.0.1", "localhost", "192.168.1.42"}).Draw(rt, "host")
		port1 := rapid.IntRange(1024, 30000).Draw(rt, "port1")
		port2 := port1 + rapid.IntRange(1, 500).Draw(rt, "portDelta")
		lan1 := rapid.Bool().Draw(rt, "lan1")
		lan2 := rapid.Bool().Draw(rt, "lan2")

		s := readyState("services")
		st1 := core.EngineState{ServiceID: "svc-1", State: "running", Endpoint: fmt.Sprintf("%s://%s:%d", scheme, host, port1), Port: port1, LANAccess: lan1}
		st2 := core.EngineState{ServiceID: "svc-2", State: "running", Endpoint: fmt.Sprintf("%s://%s:%d", scheme, host, port2), Port: port2, LANAccess: lan2}

		tt := renderThemed(func() {
			ui.Column().Style(style.Width(500), style.Gap(8)).Children(func() {
				s.renderServiceEndpointCopyChip(st1, 8)
				s.renderServiceEndpointCopyChip(st2, 8)
			})
		}, 560, 200)
		defer tt.Close()
		settleFrames(tt)

		var labels []string
		for _, n := range tt.AccessAll() {
			if n.Role == ui.RoleButton && strings.HasPrefix(n.Name, tr("services.card.copy_endpoint")+" · ") {
				labels = append(labels, n.Name)
			}
		}
		if len(labels) != 2 {
			rt.Fatalf("expected 2 endpoint copy buttons, got %d (%v)", len(labels), labels)
		}
		if labels[0] == labels[1] {
			rt.Fatalf("distinct endpoints produced identical AX labels: %q", labels[0])
		}
		for idx, st := range []core.EngineState{st1, st2} {
			displayURL, _ := serviceEndpointDisplay(st)
			shortAddr := strings.TrimPrefix(strings.TrimPrefix(displayURL, "http://"), "https://")
			wantPill := pick(st.LANAccess, trf("services.card.lan_listen", "addr", shortAddr), shortAddr)
			wantLabel := tr("services.card.copy_endpoint") + " · " + wantPill
			if labels[idx] != wantLabel {
				rt.Fatalf("chip %d AX label=%q want=%q", idx, labels[idx], wantLabel)
			}
		}
	})
}

func TestPropModelCardShellLabeledExposesScopedAXGroup(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ariaLabel := rapid.SampledFrom([]string{"", "Qwen3-8B-Q4", "模型卡片 · Gemma 3", "DeepSeek-R1"}).Draw(rt, "ariaLabel")
		selected := rapid.Bool().Draw(rt, "selected")
		childA := rapid.SampledFrom([]string{"GGUF", "4.9 GiB", "Q4_K_M"}).Draw(rt, "childA")
		childB := rapid.SampledFrom([]string{"llama.cpp", "Context 32K"}).Draw(rt, "childB")

		tt := renderThemed(func() {
			ui.Column().Style(style.Width(420), style.Padding(12)).Children(func() {
				modelCardShellLabeled("prop-card", ariaLabel, selected, func() {
					ui.Text(childA)
					ui.Text(childB)
				})
			})
		}, 480, 240)
		defer tt.Close()
		settleFrames(tt)

		var group *ui.AccessInfo
		var childRects []ui.Rect
		for _, n := range tt.AccessAll() {
			if n.Role == ui.RoleGroup && n.Name == ariaLabel && ariaLabel != "" {
				cp := n
				group = &cp
			}
			if n.Role == ui.RoleGroup && ariaLabel == "" && n.Name == "" {
				continue
			}
			if n.Role == ui.RoleText && (n.Name == childA || n.Name == childB) {
				childRects = append(childRects, n.Bounds)
			}
		}
		if ariaLabel == "" {
			return
		}
		if group == nil {
			rt.Fatalf("missing RoleGroup labeled %q", ariaLabel)
		}
		if len(childRects) < 2 {
			rt.Fatalf("expected 2 child RoleText nodes, got %d", len(childRects))
		}
		for _, r := range childRects {
			if r.X < group.Bounds.X-1 || r.Y < group.Bounds.Y-1 ||
				r.X+r.W > group.Bounds.X+group.Bounds.W+1 || r.Y+r.H > group.Bounds.Y+group.Bounds.H+1 {
				rt.Fatalf("child text bounds %+v outside RoleGroup %q bounds %+v", r, ariaLabel, group.Bounds)
			}
		}
	})
}

func TestPropPageTableColumnMinWidthAndHorizontalScrollSpec(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nCols := rapid.IntRange(1, 5).Draw(rt, "nCols")
		cols := make([]ui.TableColumn, nCols)
		widerCols := make([]ui.TableColumn, nCols)
		for i := range nCols {
			title := rapid.SampledFrom([]string{"", "ID", "Model Name", "Throughput (tok/s)"}).Draw(rt, fmt.Sprintf("title_%d", i))
			fixed := rapid.Bool().Draw(rt, fmt.Sprintf("fixed_%d", i))
			sortable := rapid.Bool().Draw(rt, fmt.Sprintf("sort_%d", i))
			w := float32(rapid.SampledFrom([]int{0, 60, 120, 200}).Draw(rt, fmt.Sprintf("w_%d", i)))
			minW := float32(rapid.SampledFrom([]int{0, 40, 100}).Draw(rt, fmt.Sprintf("minW_%d", i)))
			cols[i] = ui.TableColumn{ID: fmt.Sprintf("c%d", i), Title: title, Fixed: fixed, Sortable: sortable, Width: w, MinWidth: minW}
			wider := cols[i]
			if wider.Width > 0 {
				wider.Width += 25
			} else {
				wider.Title += " Extended"
			}
			widerCols[i] = wider
		}
		winW := rapid.IntRange(220, 1400).Draw(rt, "winW")
		rowCount := rapid.IntRange(0, 12).Draw(rt, "rowCount")

		var minFlex, least, widerLeast float32
		var headerWidths, minWidths, widerMinWidths []float32
		pts := &pageTableState{Key: func(i int) any { return i }}

		tt := renderThemed(func() {
			minFlex = ui.Untrack(ui.Current().Theme).Rem(5.5)
			headerWidths = make([]float32, len(cols))
			minWidths = make([]float32, len(cols))
			widerMinWidths = make([]float32, len(cols))
			least, widerLeast = 0, 0
			for i, col := range cols {
				if col.Title != "" {
					headerWidths[i] = cachedMeasureTextWidth(col.Title, design.TokensOf().Type.Body, 600, false)
				}
				minWidths[i] = pageTableMinColWidth(col, minFlex)
				widerMinWidths[i] = pageTableMinColWidth(widerCols[i], minFlex)
				effW := col.Width
				if col.Sortable && col.Width > 0 && !col.Fixed {
					effW = max(effW, pageTableMinColWidth(col, 0))
				}
				least += pick(effW > 0, effW, minWidths[i])
				wEffW := widerCols[i].Width
				if widerCols[i].Sortable && widerCols[i].Width > 0 && !widerCols[i].Fixed {
					wEffW = max(wEffW, pageTableMinColWidth(widerCols[i], 0))
				}
				widerLeast += pick(wEffW > 0, wEffW, widerMinWidths[i])
			}
			pageTable(pts, "prop-table", cols, rowCount, func(row, col int) {
				ui.Text(fmt.Sprintf("%d-%d", row, col))
			})
		}, winW, 500)
		defer tt.Close()
		tt.Frame()
		tt.Frame()

		for i, col := range cols {
			if minWidths[i] < max(col.MinWidth, minFlex)-0.01 {
				rt.Fatalf("col %d minWidth=%v < max(MinWidth=%v, minFlex=%v)", i, minWidths[i], col.MinWidth, minFlex)
			}
			if col.Title != "" && minWidths[i] < headerWidths[i] {
				rt.Fatalf("col %d minWidth=%v < headerWidth=%v", i, minWidths[i], headerWidths[i])
			}
			if widerMinWidths[i] < minWidths[i]-0.01 {
				rt.Fatalf("col %d wider minWidth=%v < minWidth=%v", i, widerMinWidths[i], minWidths[i])
			}
		}
		if least < 0 || widerLeast < least-0.01 {
			rt.Fatalf("least width not monotonic/non-negative: least=%v wider=%v", least, widerLeast)
		}
		if pts.lastViewportW > 0 {
			contentW := max(float32(0), pts.lastViewportW-pts.lastPadR)
			if contentW > 0 && contentW < least && pts.lastPadB != scrollbarGutter {
				rt.Fatalf("expected padB=%v when contentW=%v < least=%v, got %v", scrollbarGutter, contentW, least, pts.lastPadB)
			}
		}
	})
}
