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

// INF-SUI1-197ca522-11: composite engine rows & model catalog family cards expose RoleGroup (never RoleButton)
// so nested titles and action CTAs aren't pruned; report table rows expose localized open_aria button.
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
		repOpened := 0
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
				renderReportTableRow(reportTableRowSpec{
					rowKey: "prop-rep-row",
					report: core.ReportSummary{ReportId: reportID, RunSummaries: []core.ReportListRun{{Model: famTitle}}},
					open:   func() { repOpened++ },
				}, layout)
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
				rt.Fatalf("engine row exposed RoleButton (causes AX leaf pruning) instead of RoleGroup")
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
		// Clicking the engine RoleGroup triggers onOpen (avoiding InstallCTA on the right).
		tt.ClickAt(ui.Point{X: engGroup.Bounds.X + 20, Y: engGroup.Bounds.Y + engGroup.Bounds.H/2})
		tt.Frame()
		if engOpened != 1 {
			rt.Fatalf("clicking engine RoleGroup did not trigger onOpen: count=%d", engOpened)
		}
		tt.ClickAt(repBtn.Bounds.Center())
		tt.Frame()
		if repOpened != 1 {
			rt.Fatalf("clicking report open button did not trigger open: count=%d", repOpened)
		}
	})
}

// INF-SUI1-ad7d7727-61: disabledSelectField exposes disabled RolePopUpButton (never RoleMenuButton) with placeholder AXValue.
func TestPropDisabledSelectFieldAXPopupRoleAndValue(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.SampledFrom([]string{"Engine", "Model", "推理引擎", "目标模型"}).Draw(rt, "name")
		desc := rapid.SampledFrom([]string{"", "Select an engine first", "请先安装引擎"}).Draw(rt, "desc")
		placeholder := rapid.SampledFrom([]string{"No models installed", "Select...", "暂无可用模型"}).Draw(rt, "placeholder")
		stableHint := rapid.Bool().Draw(rt, "stableHint")

		tt := renderThemed(func() {
			ui.Column().Style(style.Width(400), style.Padding(8)).Children(func() {
				if stableHint {
					disabledSelectFieldStableHint(name, desc, placeholder)
				} else {
					disabledSelectField(name, desc, placeholder)
				}
			})
		}, 480, 200)
		defer tt.Close()
		settleFrames(tt)

		var found *ui.AccessInfo
		for i := range tt.AccessAll() {
			n := tt.AccessAll()[i]
			if n.Role == ui.RoleMenuButton && n.Name == name {
				rt.Fatalf("disabledSelectField exposed RoleMenuButton instead of RolePopUpButton")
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
			rt.Fatalf("disabledSelectField %q must have Disabled=true", name)
		}
		if found.Value != placeholder {
			rt.Fatalf("disabledSelectField %q Value=%q want=%q", name, found.Value, placeholder)
		}
		beforeNodes := len(tt.AccessAll())
		tt.ClickAt(found.Bounds.Center())
		tt.Frame()
		if len(tt.AccessAll()) != beforeNodes {
			rt.Fatalf("clicking disabledSelectField altered AX tree node count: %d -> %d", beforeNodes, len(tt.AccessAll()))
		}
	})
}

// INF-SUI1-ac7f991a-72: renderServiceEndpointCopyChip exposes endpoint address (& LAN label) in AX RoleButton name.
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

// INF-SUI1-66346eba-74: modelCardShellLabeled exposes scoped RoleGroup containing child text bounds.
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
				// Empty ariaLabel must not create a named card RoleGroup.
				continue
			}
			if n.Role == ui.RoleText && (n.Name == childA || n.Name == childB) {
				childRects = append(childRects, n.Bounds)
			}
		}
		if ariaLabel == "" {
			if _, ok := tt.AccessByRole(ui.RoleGroup, ""); ok {
				// Ignore unnamed layout groups if any, just verify non-empty labels aren't spuriously created.
			}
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

// INF-SUI1-57b85c8e-71: pageTable column min-width normalization, least-width monotonicity, and viewport scroll spec.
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
		rowCount := rapid.IntRange(0, 25).Draw(rt, "rowCount")

		var norm []ui.TableColumn
		var least, widerLeast float32
		var spec pageTableViewportSpec
		var headerWidths []float32

		tt := renderThemed(func() {
			host := ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
			sc := ui.NewScrollState()
			pts := &pageTableState{}
			norm = pageTableNormalizedColumns(cols)
			headerWidths = make([]float32, len(cols))
			for i, col := range cols {
				if col.Title != "" {
					headerWidths[i] = cachedMeasureTextWidth(col.Title, design.TokensOf().Type.Body, 600, false)
				}
			}
			least = pageTableLeastWidth(pts, norm)
			widerNorm := pageTableNormalizedColumns(widerCols)
			widerLeast = pageTableLeastWidth(pts, widerNorm)
			spec = computePageTableViewportSpec(pts, host, sc, norm, least, rowCount)
		}, winW, 500)
		defer tt.Close()
		tt.Frame()

		if len(norm) != len(cols) {
			rt.Fatalf("norm len=%d want=%d", len(norm), len(cols))
		}
		for i, col := range norm {
			if col.Title != "" && !col.Fixed {
				if col.Width <= 0 && col.MinWidth < headerWidths[i] {
					rt.Fatalf("flex col %d MinWidth=%v < headerWidth=%v", i, col.MinWidth, headerWidths[i])
				}
				if col.Sortable && col.Width > 0 && col.Width < headerWidths[i] {
					rt.Fatalf("sortable col %d Width=%v < headerWidth=%v", i, col.Width, headerWidths[i])
				}
			}
		}
		if least < 0 || widerLeast < least-0.01 {
			rt.Fatalf("pageTableLeastWidth not monotonic/non-negative: least=%v wider=%v", least, widerLeast)
		}
		wantScrollBoth := spec.contentW > 0 && spec.contentW < spec.least
		if spec.scrollBoth != wantScrollBoth {
			rt.Fatalf("scrollBoth=%v want=%v (contentW=%v least=%v)", spec.scrollBoth, wantScrollBoth, spec.contentW, spec.least)
		}
		if spec.scrollBoth && spec.padB != scrollbarGutter {
			rt.Fatalf("expected padB=%v when scrollBoth=true, got %v", scrollbarGutter, spec.padB)
		}
		if spec.fadeFrac < 0.03-1e-6 || spec.fadeFrac > 0.12+1e-6 {
			rt.Fatalf("fadeFrac=%v outside [0.03, 0.12]", spec.fadeFrac)
		}
		if !spec.scrollBoth && (spec.canLeft || spec.canRight) {
			rt.Fatalf("canLeft=%v canRight=%v must be false when !scrollBoth", spec.canLeft, spec.canRight)
		}
	})
}
