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
	// Render onto a distinct magenta matte so true transparency (corners & cutouts) is distinguishable from white.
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

	// Verify Dima: transparent corners show matte, green pixels (#70C70E) centered vertically & horizontally.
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

	// Verify Codex: transparent outer corners (no white square!), blue-indigo vertical gradient,
	// and punched-out >_ terminal marks (showing matte inside the blossom, NOT filled blue or white!).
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

	// Map SVG coordinates from viewBox="2.5 2.5 19 19" to 128x128 pixels.
	svgToPx := func(svgX, svgY float64) (int, int) {
		return int((svgX - 2.5) / 19.0 * float64(sz)), int((svgY - 2.5) / 19.0 * float64(sz))
	}
	// Blossom body top (12, 6) and bottom (12, 18) must be opaque blue-indigo, with top lighter than bottom.
	tx, ty := svgToPx(12, 6)
	bx, by := svgToPx(12, 18)
	topCol, botCol := codexImg.RGBAAt(tx, ty), codexImg.RGBAAt(bx, by)
	t3Assert(t, !isMatte(topCol) && !isMatte(botCol) && topCol.B > topCol.R && botCol.B > botCol.R, "codex body pixels top=%+v bot=%+v", topCol, botCol)
	t3Assert(t, int(topCol.R)+int(topCol.G) > int(botCol.R)+int(botCol.G), "codex gradient should be lighter at top (%+v) than bottom (%+v)", topCol, botCol)

	// Underscore `_` interior center: x=14.36, y=14.545 must be punched out (transparent -> matte).
	ux, uy := svgToPx(14.36, 14.545)
	t3Assert(t, isMatte(codexImg.RGBAAt(ux, uy)), "codex '_' cutout at (%d,%d) was filled instead of transparent: %+v", ux, uy, codexImg.RGBAAt(ux, uy))

	// Chevron `>` interior point: x=9.15, y=11.95 (near apex of > stroke) must be punched out (transparent -> matte).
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
		scenario:        "repo-debug-v1",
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
				ScenarioID:             "repo-debug-v1",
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
			Verification: &agentbench.VerificationResult{Passed: true, PassedCount: 5, TotalCount: 5, Score: 1.0},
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

	// Verify Mode A sampling keeps turn 0 (cold) and last turn.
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

	// Render matrix: Landscape & Portrait, Light & Dark, EN & ZH, Modes A/B/C, Dima & Codex.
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

	// Verify HideHardware visibly changes the output and redacts hardware text.
	shownOpts := shareCardOptions{Ratio: shareRatioLandscape, ThemeMode: core.ThemeLight, Accent: core.AccentCobalt, Locale: l10n.LanguageEn}
	hiddenOpts := shownOpts
	hiddenOpts.HideHardware = true
	t3Assert(t, shareCardHardwareText(dimaSpec, shownOpts) != "" && shareCardHardwareText(dimaSpec, hiddenOpts) == "", "HideHardware text mismatch")
	shownPNG, _, err1 := renderShareCardPNG(dimaSpec, shownOpts)
	hiddenPNG, _, err2 := renderShareCardPNG(dimaSpec, hiddenOpts)
	t3Assert(t, err1 == nil && err2 == nil && !bytes.Equal(shownPNG, hiddenPNG), "HideHardware did not change rendered PNG")

	// Verify share card dialog controls for Agent Interaction hide template & rank-by while keeping all other controls working.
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

	// Verify R1-B1: unknown cache (CachedTokens == nil) paints distinctly from measured 0% cache hit.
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

	// Verify R1-B2: missing usage on primary turn #1 must not mislabel primary turn #2 as Cold,
	// while an auxiliary turn before primary #1 still marks primary #1 as Cold.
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
