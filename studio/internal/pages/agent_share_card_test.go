package pages

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/agentbench"
	"inferyard/internal/proxy"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func renderAgentSVGToRGBA(svg *ui.SVG, size int, bg style.Color) *image.RGBA {
	return ui.Render(func() {
		ui.Box().Style(style.Width(float32(size)), style.Height(float32(size)), style.Background(bg)).Draw(func(p *ui.Painter, r ui.Rect) {
			p.Image(svg, r, ui.Contain)
		})
	}, size, size, 1)
}

func dumpTestPNGIfConfigured(t *testing.T, name string, data []byte) {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv("INFERYARD_DUMP_AGENT_CARD_DIR"))
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir dump dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatalf("write dump png %s: %v", name, err)
	}
}

func TestAgentBrandSVGsRenderAndCodexCutout(t *testing.T) {
	dimaSVG, dimaMono := resolveAgentBrandIcon("Dima")
	codexSVG, codexMono := resolveAgentBrandIcon("codex")
	piSVG, piMono := resolveAgentBrandIcon("Pi")
	dshSVG, dshMono := resolveAgentBrandIcon("DSH")
	unkSVG, unkMono := resolveAgentBrandIcon("unknown-agent")
	t3Assert(t, dimaSVG != nil && !dimaMono, "expected full-color dima svg")
	t3Assert(t, codexSVG != nil && !codexMono, "expected full-color codex svg")
	t3Assert(t, piSVG != nil && !piMono, "expected full-color pi svg")
	t3Assert(t, dshSVG != nil && !dshMono, "expected full-color dsh svg")
	t3Assert(t, unkSVG == nil && !unkMono, "expected nil svg for unknown agent")

	const sz = 128
	matte := style.Hex("#ff00ff")
	isMatte := func(c color.RGBA) bool { return c.R > 240 && c.G < 15 && c.B > 240 }
	dimaImg := renderAgentSVGToRGBA(dimaSVG, sz, matte)
	codexImg := renderAgentSVGToRGBA(codexSVG, sz, matte)
	piImg := renderAgentSVGToRGBA(piSVG, sz, matte)
	dshImg := renderAgentSVGToRGBA(dshSVG, sz, matte)
	t3Assert(t, dimaImg != nil && !dimaImg.Bounds().Empty(), "dima svg rendered empty")
	t3Assert(t, codexImg != nil && !codexImg.Bounds().Empty(), "codex svg rendered empty")
	t3Assert(t, piImg != nil && !piImg.Bounds().Empty(), "pi svg rendered empty")
	t3Assert(t, dshImg != nil && !dshImg.Bounds().Empty(), "dsh svg rendered empty")

	if dir := strings.TrimSpace(os.Getenv("INFERYARD_DUMP_AGENT_CARD_DIR")); dir != "" {
		for name, img := range map[string]*image.RGBA{"svg-dima.png": dimaImg, "svg-codex.png": codexImg} {
			var buf bytes.Buffer
			t3Assert(t, png.Encode(&buf, img) == nil, "encode %s", name)
			dumpTestPNGIfConfigured(t, name, buf.Bytes())
		}
	}

	t3Assert(t, isMatte(dimaImg.RGBAAt(2, 2)) && isMatte(dimaImg.RGBAAt(sz-3, sz-3)), "dima corners must be transparent, got %+v", dimaImg.RGBAAt(2, 2))
	greenPx, minX, maxX, minY, maxY := 0, sz, 0, sz, 0
	for y := range sz {
		for x := range sz {
			c := dimaImg.RGBAAt(x, y)
			if c.G > 140 && c.G > c.R && c.G > c.B {
				greenPx++
				minX, maxX = min(minX, x), max(maxX, x)
				minY, maxY = min(minY, y), max(maxY, y)
			}
		}
	}
	t3Assert(t, greenPx > 1500, "dima green pixels too few: %d", greenPx)
	cx, cy := (minX+maxX)/2, (minY+maxY)/2
	t3Assert(t, cx >= sz/2-12 && cx <= sz/2+12 && cy >= sz/2-12 && cy <= sz/2+12, "dima center (%d,%d) off-center", cx, cy)

	t3Assert(t, isMatte(codexImg.RGBAAt(2, 2)) && isMatte(codexImg.RGBAAt(sz-3, 2)) && isMatte(codexImg.RGBAAt(2, sz-3)), "codex corners must be transparent, got %+v", codexImg.RGBAAt(2, 2))
	bluePx := 0
	for y := range sz {
		for x := range sz {
			c := codexImg.RGBAAt(x, y)
			if !isMatte(c) && c.B > 180 && c.B > c.R {
				bluePx++
			}
		}
	}
	t3Assert(t, bluePx > 5000, "codex blue-indigo pixels too few: %d", bluePx)

	svgToPx := func(svgX, svgY float64) (int, int) {
		return int((svgX - 2.5) / 19.0 * float64(sz)), int((svgY - 2.5) / 19.0 * float64(sz))
	}
	tx, ty := svgToPx(12, 6)
	bx, by := svgToPx(12, 18)
	topCol, botCol := codexImg.RGBAAt(tx, ty), codexImg.RGBAAt(bx, by)
	t3Assert(t, !isMatte(topCol) && !isMatte(botCol) && topCol.B > topCol.R && botCol.B > botCol.R, "codex body pixels top=%+v bot=%+v", topCol, botCol)
	t3Assert(t, int(topCol.R)+int(topCol.G) > int(botCol.R)+int(botCol.G), "codex gradient should be lighter at top (%+v) than bottom (%+v)", topCol, botCol)

	ux, uy := svgToPx(14.36, 14.545)
	t3Assert(t, isMatte(codexImg.RGBAAt(ux, uy)), "codex '_' cutout at (%d,%d) was filled instead of transparent: %+v", ux, uy, codexImg.RGBAAt(ux, uy))

	gx, gy := svgToPx(9.15, 11.95)
	t3Assert(t, isMatte(codexImg.RGBAAt(gx, gy)), "codex '>' cutout at (%d,%d) was filled instead of transparent: %+v", gx, gy, codexImg.RGBAAt(gx, gy))
}

func sampleAgentBenchTask(agentID string, proto proxy.ProtocolMode, turnCount int, curve []agentbench.DecodeCurvePoint) *agentTask {
	turns := make([]proxy.TurnRecord, 0, turnCount)
	for i := range turnCount {
		prompt := int64(136*1024 + i*9*1024)
		cached := int64(0)
		ttft := 173900.0
		if i > 0 {
			cached = int64(float64(prompt) * 0.96)
			ttft = 870.0 - float64(min(i, 5))*35.0
		}
		tps := 51.4 - float64(i)*0.25
		turns = append(turns, proxy.TurnRecord{
			TurnIndex:      i + 1,
			PrimaryIndex:   i + 1,
			Role:           proxy.TurnRolePrimary,
			ProtocolMode:   proto,
			PromptTokens:   ptr(prompt),
			CachedTokens:   ptr(cached),
			TTFTMS:         ptr(ttft),
			EngineTimings:  &proxy.EngineTimings{PredictedPerSecond: ptr(tps)},
			ToolCallsCount: 2,
		})
	}
	var minTok, maxTok *int64
	if turnCount > 0 {
		minTok = turns[0].PromptTokens
		maxTok = turns[len(turns)-1].PromptTokens
	} else {
		minTok, maxTok = ptr(int64(136*1024)), ptr(int64(194*1024))
	}
	ver := pick(agentID == "codex", "codex-cli 0.121.0", "dimcode 0.1.0-alpha.39")
	return &agentTask{
		id:              "20261225T010000Z-agent",
		model:           "Qwen/Qwen3.5-35B-A3B-Q4_K_M",
		selectionModel:  "Qwen/Qwen3.5-35B-A3B-Q4_K_M",
		engine:          "llama.cpp b8215",
		selectionEngine: "llama-cpp",
		backend:         "metal",
		agentID:         agentID,
		agentVersion:    ver,
		scenario:        agentbench.ScenarioIDRadixKVv2,
		context:         204800,
		startedAt:       "2026-12-25T01:00:00Z",
		stage:           agentDone,
		turns:           turns,
		result: &agentRes{
			Agent: &agentbench.AgentInfo{ID: agentID, Version: ver, ProtocolMode: proto},
			Metrics: &agentbench.CommunityAgentMetrics{
				AgentID:                agentID,
				AgentVersion:           ver,
				ProtocolMode:           proto,
				ScenarioID:             agentbench.ScenarioIDRadixKVv2,
				ContextTier:            204800,
				ActualContextMinTokens: minTok,
				ActualContextMaxTokens: maxTok,
				SweetSpotReached:       true,
				ColdPrefillTPS:         ptr(802.2),
				ColdTTFTS:              ptr(173.9),
				WarmTTFTP50MS:          ptr(870.0),
				CacheHitRate:           ptr(0.990),
				AgentPrefixStability:   ptr(1.0),
				DecodeTPSMedian:        ptr(50.8),
				DecodeCurve:            curve,
				PrimaryTurns:           max(turnCount, 1),
				TotalToolCalls:         16,
				ValidToolCallRate:      ptr(1.0),
				ProtocolErrors:         0,
				CompactionCount:        0,
				CompletionStatus:       agentbench.CompletionStatusCompleted,
				WallTimeS:              ptr(209.5),
				ModelTimeS:             ptr(208.7),
				AgentOverheadS:         ptr(0.8),
			},
			Verification: &agentbench.VerificationResult{Passed: true, PassedCount: 12, TotalCount: 12, Score: 1.0},
			Resources:    &agentbench.ResourceSummary{PeakRSSBytes: ptr(int64(328) * (1 << 30) / 10), PeakVRAMBytes: ptr(int64(24) * (1 << 30))},
		},
	}
}

func TestAgentShareCardVariantsAndControlsHeadless(t *testing.T) {
	multiCurve := []agentbench.DecodeCurvePoint{
		{Bucket: "128k", MinTokens: 131072, MaxTokens: 163840, Turns: 5, DecodeTPSMedian: ptr(51.2), WarmTTFTMedianMS: ptr(210.0)},
		{Bucket: "160k", MinTokens: 163840, MaxTokens: 196608, Turns: 4, DecodeTPSMedian: ptr(49.9), WarmTTFTMedianMS: ptr(285.0)},
		{Bucket: "192k", MinTokens: 196608, MaxTokens: 204800, Turns: 2, DecodeTPSMedian: ptr(48.4), WarmTTFTMedianMS: ptr(340.0)},
	}
	singleCurve := []agentbench.DecodeCurvePoint{
		{Bucket: "128k", MinTokens: 131072, MaxTokens: 147456, Turns: 1, DecodeTPSMedian: ptr(51.2), WarmTTFTMedianMS: ptr(210.0)},
	}

	dimaTurnsTask := sampleAgentBenchTask("dima", proxy.ProtocolModeNativeChat, 11, multiCurve)
	codexCurveTask := sampleAgentBenchTask("codex", proxy.ProtocolModeResponsesToChatBridge, 0, multiCurve)
	fallbackTask := sampleAgentBenchTask("dima", proxy.ProtocolModeNativeResponses, 1, singleCurve)
	fallbackTask.model, fallbackTask.selectionModel = "local-custom-35b.gguf", "local-custom-35b.gguf"

	dimaSpec := buildAgentBenchShareCard(l10n.LanguageZhHans, dimaTurnsTask, "Apple M4 Max · 64 GB")
	t3Assert(t, dimaSpec.Agent != nil && len(dimaSpec.Entries) == 0, "agent spec should not use generic Entries")
	t3Assert(t, len(dimaSpec.Agent.Turns) == 11 && dimaSpec.Agent.Turns[0].IsCold && !dimaSpec.Agent.Turns[1].IsCold, "turns extraction failed")
	sampled := scSampleTurns(dimaSpec.Agent.Turns, 8)
	t3Assert(t, len(sampled) == 8 && sampled[0].TurnIndex == 1 && sampled[7].TurnIndex == 11, "turn sampling must preserve first and last: %+v", sampled)
	t3Assert(t, strings.HasPrefix(dimaSpec.SuggestedFilename, "inferyard-agent-") && strings.HasSuffix(dimaSpec.SuggestedFilename, "-dima.png"), "filename = %q", dimaSpec.SuggestedFilename)

	codexSpec := buildAgentBenchShareCard(l10n.LanguageEn, codexCurveTask, "NVIDIA RTX 5090 · 32 GB")
	t3Assert(t, codexSpec.Agent != nil && codexSpec.Agent.IsBridge && len(codexSpec.Agent.Turns) == 0 && len(codexSpec.Agent.DecodeCurve) == 3, "codex curve spec = %+v", codexSpec.Agent)
	t3Assert(t, strings.HasSuffix(codexSpec.SuggestedFilename, "-codex.png"), "codex filename = %q", codexSpec.SuggestedFilename)

	fallbackSpec := buildAgentBenchShareCard(l10n.LanguageZhHans, fallbackTask, "Apple M4 Max · 64 GB")
	t3Assert(t, fallbackSpec.Agent != nil && len(fallbackSpec.Agent.Turns) == 1 && len(fallbackSpec.Agent.DecodeCurve) == 1, "fallback spec = %+v", fallbackSpec.Agent)

	cases := []struct {
		name  string
		spec  shareCardSpec
		opts  shareCardOptions
		wantW int
	}{
		{"modeA-dima-land-light-zh.png", dimaSpec, shareCardOptions{Ratio: shareRatioLandscape, ThemeMode: core.ThemeLight, Accent: core.AccentCobalt, Locale: l10n.LanguageZhHans}, 1120 * 2},
		{"modeA-dima-land-dark-en.png", dimaSpec, shareCardOptions{Ratio: shareRatioLandscape, ThemeMode: core.ThemeDark, Accent: core.AccentCobalt, Locale: l10n.LanguageEn}, 1120 * 2},
		{"modeA-dima-port-light-zh.png", dimaSpec, shareCardOptions{Ratio: shareRatioPortrait, ThemeMode: core.ThemeLight, Accent: core.AccentCobalt, Locale: l10n.LanguageZhHans}, 580 * 2},
		{"modeA-dima-port-dark-en.png", dimaSpec, shareCardOptions{Ratio: shareRatioPortrait, ThemeMode: core.ThemeDark, Accent: core.AccentMono, Locale: l10n.LanguageEn}, 580 * 2},
		{"modeB-codex-land-light-en.png", codexSpec, shareCardOptions{Ratio: shareRatioLandscape, ThemeMode: core.ThemeLight, Accent: core.AccentCobalt, Locale: l10n.LanguageEn}, 1120 * 2},
		{"modeB-codex-port-dark-zh.png", codexSpec, shareCardOptions{Ratio: shareRatioPortrait, ThemeMode: core.ThemeDark, Accent: core.AccentCobalt, Locale: l10n.LanguageZhHans}, 580 * 2},
		{"modeC-fallback-land-light-zh.png", fallbackSpec, shareCardOptions{Ratio: shareRatioLandscape, ThemeMode: core.ThemeLight, Accent: core.AccentCobalt, Locale: l10n.LanguageZhHans}, 1120 * 2},
		{"modeC-fallback-port-dark-en.png", fallbackSpec, shareCardOptions{Ratio: shareRatioPortrait, ThemeMode: core.ThemeDark, Accent: core.AccentCobalt, Locale: l10n.LanguageEn}, 580 * 2},
	}
	for _, tc := range cases {
		pngBytes, img, err := renderShareCardPNG(tc.spec, tc.opts)
		t3Assert(t, err == nil && len(pngBytes) > 0 && img != nil, "%s render err=%v", tc.name, err)
		t3Assert(t, img.Bounds().Dx() == tc.wantW && img.Bounds().Dy() > 300, "%s dims=%dx%d wantW=%d", tc.name, img.Bounds().Dx(), img.Bounds().Dy(), tc.wantW)
		dumpTestPNGIfConfigured(t, tc.name, pngBytes)
	}

	shownOpts := shareCardOptions{Ratio: shareRatioLandscape, ThemeMode: core.ThemeLight, Accent: core.AccentCobalt, Locale: l10n.LanguageEn}
	hiddenOpts := shownOpts
	hiddenOpts.HideHardware = true
	t3Assert(t, shareCardHardwareText(dimaSpec, shownOpts) != "" && shareCardHardwareText(dimaSpec, hiddenOpts) == "", "HideHardware text mismatch")
	shownPNG, _, err1 := renderShareCardPNG(dimaSpec, shownOpts)
	hiddenPNG, _, err2 := renderShareCardPNG(dimaSpec, hiddenOpts)
	t3Assert(t, err1 == nil && err2 == nil && !bytes.Equal(shownPNG, hiddenPNG), "HideHardware did not change rendered PNG")

	sink, s := &t3ShareCardSink{}, readyState("reports")
	s.shareCardSink = sink
	s.openShareCard(dimaSpec)
	st := s.shareCard
	t3Assert(t, st != nil && st.open && st.canExport() && st.preview != nil, "agent share card dialog not ready")
	tt := t3Render(t, s.shareCardDialog, 1280, 900)
	requireNoTexts(t, tt, tr("share_card.field.template"), tr("share_card.field.rank_by"))
	requireTexts(t, tt, tr("share_card.field.ratio"), tr("common.appearance"), tr("share_card.field.hide_hardware"))

	t3ClickCheck(t, tt, tr("share_card.ratio.portrait"), func() bool {
		return st.opts.Ratio == shareRatioPortrait && st.imgW == shareCardCanvasWidth(shareRatioPortrait)*int(shareCardRenderScale) && st.canExport()
	})
	t3ClickCheck(t, tt, tr("common.theme.dark"), func() bool { return st.opts.ThemeMode == core.ThemeDark && st.canExport() })
	t3ClickCheck(t, tt, tr("share_card.field.hide_hardware"), func() bool { return st.opts.HideHardware && st.canExport() })
	t3ClickCheck(t, tt, tr("share_card.dialog.zoom"), func() bool { return st.zoomed && st.open })
	t3ClickCheck(t, tt, tr("share_card.dialog.edit"), func() bool { return !st.zoomed && st.open })
	rlClickSettle(t, tt, tr("share_card.dialog.copy"))
	rlClickSettle(t, tt, tr("share_card.dialog.save"))
	t3Assert(t, len(sink.copied) == 1 && len(sink.saved) == 1 && strings.HasSuffix(sink.saved[0], "-dima.png"), "export sink copied=%d saved=%v", len(sink.copied), sink.saved)

	makeCacheImg := func(cached *int64) []byte {
		task := sampleAgentBenchTask("dima", proxy.ProtocolModeNativeChat, 3, nil)
		task.turns[1].CachedTokens = cached
		task.turns[2].CachedTokens = ptr(int64(0))
		spec := buildAgentBenchShareCard(l10n.LanguageZhHans, task, "Apple M4 Max · 64 GB")
		b, _, err := renderShareCardPNG(spec, shownOpts)
		t3Assert(t, err == nil && len(b) > 0, "cache variant render: %v", err)
		return b
	}
	t3Assert(t, !bytes.Equal(makeCacheImg(nil), makeCacheImg(ptr(int64(0)))), "nil CachedTokens must render distinctly from measured 0 cached tokens")

	missingFirstTask := sampleAgentBenchTask("codex", proxy.ProtocolModeResponsesToChatBridge, 3, nil)
	missingFirstTask.turns[0].PromptTokens, missingFirstTask.turns[0].CachedTokens = nil, nil
	missingSpec := buildAgentBenchShareCard(l10n.LanguageZhHans, missingFirstTask, "Apple M4 Max · 64 GB")
	t3Assert(t, missingSpec.Agent != nil && len(missingSpec.Agent.Turns) == 2 && !missingSpec.Agent.Turns[0].IsCold && !missingSpec.Agent.Turns[1].IsCold, "mislabeled warm turn as cold: %+v", missingSpec.Agent.Turns)

	auxFirstTask := sampleAgentBenchTask("dima", proxy.ProtocolModeNativeChat, 2, nil)
	auxFirstTask.turns = append([]proxy.TurnRecord{{TurnIndex: 1, Role: proxy.TurnRoleAuxiliary, PromptTokens: ptr(int64(800))}}, auxFirstTask.turns...)
	auxFirstTask.turns[1].TurnIndex, auxFirstTask.turns[1].PrimaryIndex = 2, 1
	auxFirstTask.turns[2].TurnIndex, auxFirstTask.turns[2].PrimaryIndex = 3, 2
	auxSpec := buildAgentBenchShareCard(l10n.LanguageZhHans, auxFirstTask, "Apple M4 Max · 64 GB")
	t3Assert(t, auxSpec.Agent != nil && len(auxSpec.Agent.Turns) == 2 && auxSpec.Agent.Turns[0].IsCold && auxSpec.Agent.Turns[0].TurnIndex == 2 && !auxSpec.Agent.Turns[1].IsCold, "auxiliary prefix cold turn mismatch: %+v", auxSpec.Agent.Turns)
}

func TestAgentBenchV2AssertionsPartialPassAndUploadEligibility(t *testing.T) {
	v2IDs := []string{
		"l1_module_loads_clean",
		"l1_basic_page_conservation",
		"l1_basic_prefix_sharing",
		"l2_cow_isolation_no_corruption",
		"l2_cascading_lru_eviction",
		"l2_regression_pass_to_pass",
		"l3_priority_preemption_and_resume",
		"l3_mid_decode_oom_and_abort_safety",
		"l3_anti_starvation_and_unsatisfiable_guard",
		"l4_dst_200_step_invariants",
		"l4_dst_adversarial_tiny_pool",
		"l4_test_integrity_intact",
	}
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run("assertions_and_status_"+loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			for _, id := range v2IDs {
				got := agentAssertionLabel(id)
				t3Assert(t, got != "" && got != id && got != "—", "assertion %s missing label in %s: %q", id, loc, got)
			}
			lbl, kind := agentCompletionLabelFor(loc, agentbench.CompletionStatusTaskFailed, 10, 12)
			t3Assert(t, lbl == l10n.T(loc, "agent_bench.status.partial_pass") && kind == design.StateInfo, "partial pass = (%q, %v)", lbl, kind)
			zLbl, zKind := agentCompletionLabelFor(loc, agentbench.CompletionStatusTaskFailed, 0, 12)
			t3Assert(t, zLbl == l10n.T(loc, "agent_bench.status.task_failed") && zKind == design.StateDanger, "zero pass = (%q, %v)", zLbl, zKind)

			partialTask := sampleAgentBenchTask("dima", proxy.ProtocolModeNativeChat, 3, nil)
			partialTask.result.Metrics.CompletionStatus = agentbench.CompletionStatusTaskFailed
			partialTask.result.Verification = &agentbench.VerificationResult{Passed: false, PassedCount: 10, TotalCount: 12, Score: 10.0 / 12.0}
			spec := buildAgentBenchShareCard(loc, partialTask, "Apple M4 Max · 64 GB")
			t3Assert(t, spec.Agent != nil && spec.Agent.CompletionLabel == l10n.T(loc, "agent_bench.status.partial_pass"), "share card label = %q", spec.Agent.CompletionLabel)
			pngBytes, img, err := renderShareCardPNG(spec, shareCardOptions{Ratio: shareRatioLandscape, ThemeMode: core.ThemeLight, Accent: core.AccentCobalt, Locale: loc})
			t3Assert(t, err == nil && len(pngBytes) > 0 && img != nil, "partial pass share card render err=%v", err)
		})
	}

	t.Run("result_view_badge_and_community_share_visibility", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		manifest := strings.Repeat("a", 64)
		makeRes := func(status string, passed, total int, exec *agentbench.ExecutionSummary, scenarioID string) *agentRes {
			return &agentRes{
				RunID:          "ab-elig-1",
				Sealed:         true,
				ManifestSHA256: &manifest,
				Scenario:       &agentbench.ScenarioInfo{ID: scenarioID, Version: "2.0.0", ContextTier: 204800},
				Metrics: &agentbench.CommunityAgentMetrics{
					AgentID:          "dima",
					ScenarioID:       scenarioID,
					ContextTier:      204800,
					ProtocolMode:     proxy.ProtocolModeNativeChat,
					CompletionStatus: status,
					PrimaryTurns:     4,
				},
				Verification: &agentbench.VerificationResult{Passed: passed == total && total > 0, PassedCount: passed, TotalCount: total},
				Execution:    exec,
			}
		}
		okExec := &agentbench.ExecutionSummary{DriverExitCode: 0}
		t3Assert(t, isAgentBenchResultUploadEligible(makeRes(agentbench.CompletionStatusCompleted, 12, 12, okExec, agentbench.ScenarioIDRadixKVv2)), "12/12 completed must be eligible")
		t3Assert(t, isAgentBenchResultUploadEligible(makeRes(agentbench.CompletionStatusTaskFailed, 10, 12, okExec, agentbench.ScenarioIDRadixKVv2)), "10/12 task_failed must be eligible")
		t3Assert(t, isAgentBenchResultUploadEligible(makeRes(agentbench.CompletionStatusCompleted, 12, 12, nil, agentbench.ScenarioIDRadixKVv2)), "legacy nil execution completed must be eligible")
		for name, bad := range map[string]*agentRes{
			"zero_pass":        makeRes(agentbench.CompletionStatusTaskFailed, 0, 12, okExec, agentbench.ScenarioIDRadixKVv2),
			"timeout":          makeRes(agentbench.CompletionStatusTimeout, 6, 12, okExec, agentbench.ScenarioIDRadixKVv2),
			"cancelled":        makeRes(agentbench.CompletionStatusCancelled, 6, 12, okExec, agentbench.ScenarioIDRadixKVv2),
			"proto_error":      makeRes(agentbench.CompletionStatusToolProtocolError, 6, 12, okExec, agentbench.ScenarioIDRadixKVv2),
			"engine_error":     makeRes(agentbench.CompletionStatusEngineError, 6, 12, okExec, agentbench.ScenarioIDRadixKVv2),
			"context_overflow": makeRes(agentbench.CompletionStatusContextOverflow, 6, 12, okExec, agentbench.ScenarioIDRadixKVv2),
			"nonzero_exit":     makeRes(agentbench.CompletionStatusTaskFailed, 10, 12, &agentbench.ExecutionSummary{DriverExitCode: 1}, agentbench.ScenarioIDRadixKVv2),
			"exec_timeout":     makeRes(agentbench.CompletionStatusTaskFailed, 10, 12, &agentbench.ExecutionSummary{TimedOut: true}, agentbench.ScenarioIDRadixKVv2),
			"exec_cancelled":   makeRes(agentbench.CompletionStatusTaskFailed, 10, 12, &agentbench.ExecutionSummary{Cancelled: true}, agentbench.ScenarioIDRadixKVv2),
			"retired_v1":       makeRes(agentbench.CompletionStatusCompleted, 5, 5, okExec, "agent-repo-debug-v1"),
		} {
			t3Assert(t, !isAgentBenchResultUploadEligible(bad), "ineligible case %s must be rejected", name)
		}

		renderResult := func(res *agentRes) *ui.Tester {
			s := readyState("reports")
			w := s.ensureAgentBenchWorkspace()
			w.opened = &agentTask{
				id: "ab-ui-1", model: "Qwen3-32B", engine: "llama.cpp", agentID: "dima",
				context: 204800, stage: agentDone, runDir: "/tmp/ab-ui-1", result: res,
			}
			return t3Render(t, s.agentBenchResultView, 1120, 1000)
		}
		ttPartial := renderResult(makeRes(agentbench.CompletionStatusTaskFailed, 10, 12, okExec, agentbench.ScenarioIDRadixKVv2))
		requireTexts(t, ttPartial, tr("agent_bench.status.partial_pass"), tr("reports.community.heading"))
		requireNoTexts(t, ttPartial, tr("agent_bench.status.task_failed"))

		ttZero := renderResult(makeRes(agentbench.CompletionStatusTaskFailed, 0, 12, okExec, agentbench.ScenarioIDRadixKVv2))
		requireTexts(t, ttZero, tr("agent_bench.status.task_failed"))
		requireNoTexts(t, ttZero, tr("agent_bench.status.partial_pass"), tr("reports.community.heading"))

		ttTimeout := renderResult(makeRes(agentbench.CompletionStatusTimeout, 6, 12, &agentbench.ExecutionSummary{TimedOut: true}, agentbench.ScenarioIDRadixKVv2))
		requireTexts(t, ttTimeout, tr("agent_bench.status.timeout"))
		requireNoTexts(t, ttTimeout, tr("reports.community.heading"))
	})
}
