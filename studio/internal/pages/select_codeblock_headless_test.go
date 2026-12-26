package pages

import (
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type pixelChromaMetrics struct {
	inkPixels     int
	coloredPixels int
	coloredPct    float64
	hueBuckets    int
}

func relLumColor(c s.Color) float64 {
	lin := func(ch uint8) float64 {
		v := float64(ch) / 255.0
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

func wcagContrast(fg, bg s.Color) float64 {
	l1, l2 := relLumColor(fg), relLumColor(bg)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func measureCodeBlockHighlightPixels(img *image.RGBA, r ui.Rect) pixelChromaMetrics {
	if img == nil || r.W <= 4 || r.H <= 4 {
		return pixelChromaMetrics{}
	}
	b := img.Bounds()
	x0, y0 := max(b.Min.X, int(r.X)+2), max(b.Min.Y, int(r.Y)+2)
	x1, y1 := min(b.Max.X, int(r.X+r.W)-2), min(b.Max.Y, int(r.Y+r.H)-2)
	if x1 <= x0 || y1 <= y0 {
		return pixelChromaMetrics{}
	}
	// Dominant background color inside the code area.
	type rgb struct{ r, g, b uint8 }
	counts := map[rgb]int{}
	var bg rgb
	best := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := img.RGBAAt(x, y)
			k := rgb{c.R &^ 3, c.G &^ 3, c.B &^ 3}
			counts[k]++
			if counts[k] > best {
				best, bg = counts[k], k
			}
		}
	}
	var m pixelChromaMetrics
	buckets := [6]int{}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := img.RGBAAt(x, y)
			dr, dg, db := int(c.R)-int(bg.r), int(c.G)-int(bg.g), int(c.B)-int(bg.b)
			if dr*dr+dg*dg+db*db < 26*26 {
				continue
			}
			m.inkPixels++
			mx := max(int(c.R), max(int(c.G), int(c.B)))
			mn := min(int(c.R), min(int(c.G), int(c.B)))
			chroma := mx - mn
			if chroma < 24 {
				continue
			}
			m.coloredPixels++
			var hue float64
			switch mx {
			case int(c.R):
				hue = 60 * math.Mod(float64(int(c.G)-int(c.B))/float64(chroma)+6, 6)
			case int(c.G):
				hue = 60 * (float64(int(c.B)-int(c.R))/float64(chroma) + 2)
			default:
				hue = 60 * (float64(int(c.R)-int(c.G))/float64(chroma) + 4)
			}
			// 6 coarse semantic hue buckets: red/amber/green/teal/blue/violet.
			switch {
			case hue < 20 || hue >= 335:
				buckets[0]++
			case hue < 65:
				buckets[1]++
			case hue < 150:
				buckets[2]++
			case hue < 195:
				buckets[3]++
			case hue < 245:
				buckets[4]++
			default:
				buckets[5]++
			}
		}
	}
	if m.inkPixels > 0 {
		m.coloredPct = float64(m.coloredPixels) * 100 / float64(m.inkPixels)
	}
	for _, n := range buckets {
		if n >= 8 {
			m.hueBuckets++
		}
	}
	return m
}

func dumpVisualPNG(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv("STUDIO_VISUAL_DUMP_DIR"))
	if dir == "" {
		return
	}
	_ = os.MkdirAll(dir, 0o755)
	f, err := os.Create(filepath.Join(dir, name))
	t1Must(t, err == nil, "create %s: %v", name, err)
	defer f.Close()
	t1Must(t, png.Encode(f, tt.Image()) == nil, "encode %s", name)
}

func TestCodeBlockWCAGContrastMatrix(t *testing.T) {
	names := []string{"keyword/flag", "string/path", "number/host", "call/type", "comment", "param/key", "log-error", "log-warn", "log-info"}
	minAll, minTag := 99.0, ""
	totalChecks := 0
	for _, spec := range design.AllAccentSpecs() {
		for _, dark := range []bool{false, true} {
			p := design.PaletteForAccent(spec.ID, dark)
			bgs := pick(dark, []struct {
				label string
				col   s.Color
			}{{"Sunken", p.Sunken}}, []struct {
				label string
				col   s.Color
			}{{"Canvas", p.Background}, {"Surface", p.Surface}})
			pal := studioCodePalette(dark)
			errC, warnC, infoC := studioLogSeverityColors(dark)
			tokens := [9]s.Color{pal[0], pal[1], pal[2], pal[3], pal[4], pal[5], errC, warnC, infoC}
			for _, bg := range bgs {
				for i, fg := range tokens {
					cr := wcagContrast(fg, bg.col)
					totalChecks++
					if cr < minAll {
						minAll = cr
						minTag = spec.ID + "/" + pick(dark, "dark", "light") + "/" + bg.label + "/" + names[i]
					}
					if cr < 4.5 {
						t.Errorf("WCAG AA failed: %s dark=%v bg=%s token=%s contrast=%.2f:1 (< 4.50:1)", spec.ID, dark, bg.label, names[i], cr)
					}
				}
			}
		}
	}
	t.Logf("EMPIRICAL WCAG MATRIX: %d/%d checks passed AA (>=4.50:1); min=%.2f:1 (%s)", totalChecks, totalChecks, minAll, minTag)
}

func TestSelectPopupWidthAndParentScrollDismissHeadless(t *testing.T) {
	s := newRegistryState("overview",
		[]core.EngineAsset{
			{Name: "llama.cpp · PrismML · b12368", Family: "llama-cpp", Backend: "metal", Path: "/opt/inferyard/engines/llama-cpp-prism-b12368/llama-server"},
		},
		[]core.ModelAsset{
			{Name: "SmolLM2-135M-Instruct-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(105 << 20)), ContextLength: ptr(int64(8192)), Path: "/opt/inferyard/models/SmolLM2-135M-Instruct-Q4_K_M/SmolLM2-135M-Instruct-Q4_K_M.gguf"},
			{Name: "Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4 << 30)), ContextLength: ptr(int64(32768)), Path: "/opt/inferyard/models/Ternary-Bonsai-2.5-27B-PTQ1_0.gguf"},
			{Name: "qwen2.5-0.5b-instruct-q4_k_m.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(420 << 20)), ContextLength: ptr(int64(32768)), Path: "/opt/inferyard/models/qwen2.5-0.5b-instruct-q4_k_m.gguf"},
			{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640 << 20)), ContextLength: ptr(int64(32768)), Path: "/opt/inferyard/models/Qwen3-0.6B-Q8_0.gguf"},
		},
	)
	s.memorySummary = core.ServiceMemoryBudget{TotalGB: 16, AvailableGB: 3.5, RemainingGB: 3.2, Enough: true, Known: true}
	s.openServiceParamsDrawerForNew()

	tt := t1Render(t, s.view, 1280, 780)
	trig := requireRole(t, tt, ui.RolePopUpButton, tr("common.model"))
	t1Must(t, trig.Bounds.W > 320, "expected wide model select trigger, got w=%.1f", trig.Bounds.W)

	// Capture baseline drawer sticky header pixels before opening select.
	headerRect := ui.Rect{X: trig.Bounds.X, Y: 4, W: trig.Bounds.W, H: 44}
	baselineImg := tt.Image()

	// Open the model dropdown and verify option width & left/right symmetry.
	rlOpenSelect(t, tt, tr("common.model"))
	opt := requireRole(t, tt, ui.RoleListItem, "SmolLM2-135M-Instruct-Q4_K_M.gguf")
	leftInset := opt.Bounds.X - trig.Bounds.X
	rightInset := (trig.Bounds.X + trig.Bounds.W) - (opt.Bounds.X + opt.Bounds.W)
	widthDelta := math.Abs(float64(trig.Bounds.W - (opt.Bounds.W + leftInset + rightInset)))
	symmetryDelta := math.Abs(float64(leftInset - rightInset))
	t.Logf("EMPIRICAL SELECT GEOMETRY: triggerW=%.1fpx optionW=%.1fpx leftInset=%.1fpx rightInset=%.1fpx symmetryDelta=%.1fpx",
		trig.Bounds.W, opt.Bounds.W, leftInset, rightInset, symmetryDelta)
	t1Must(t, opt.Bounds.W >= trig.Bounds.W-14, "option width %.1f too narrow for trigger width %.1f", opt.Bounds.W, trig.Bounds.W)
	t1Must(t, symmetryDelta <= 1.5 && widthDelta <= 1.5, "asymmetric popup insets: left=%.1f right=%.1f", leftInset, rightInset)
	dumpVisualPNG(t, tt, "drawer_select_open_light.png")

	// Scrolling the parent drawer must automatically dismiss the open select popup
	// and leave 0 overlapping pixels on the sticky drawer header.
	scrollY := float32(680)
	if pop, ok := tt.AccessNamed(tr("common.model")); ok {
		if b := pop.Bounds.Y + pop.Bounds.H + 24; b > scrollY && b < 740 {
			scrollY = b
		}
	}
	drawerMid := ui.Point{X: trig.Bounds.X + trig.Bounds.W - 24, Y: scrollY}
	tt.Scroll(drawerMid, 0, 760)
	settleFrames(tt)
	_, stillOpen := tt.AccessNamed("Ternary-Bonsai-2.5-27B-PTQ1_0.gguf")
	t1Must(t, !stillOpen, "expected select popup to dismiss when parent drawer scrolls")
	afterImg := tt.Image()
	headerDiffPx := 0
	for y := int(headerRect.Y); y < int(headerRect.Y+headerRect.H); y++ {
		for x := int(headerRect.X); x < int(headerRect.X+headerRect.W); x++ {
			if baselineImg.RGBAAt(x, y) != afterImg.RGBAAt(x, y) {
				headerDiffPx++
			}
		}
	}
	t.Logf("EMPIRICAL SCROLL DISMISS: stillOpen=%v stickyHeaderDiffPx=%d (want 0)", stillOpen, headerDiffPx)
	t1Must(t, headerDiffPx == 0, "expected 0 changed pixels on sticky drawer header after scroll dismiss, got %d", headerDiffPx)
	requireTexts(t, tt, tr("services.params.cmd_preview_label"))

	// Measure rendered syntax highlight pixel chromaticity inside the launch command preview body.
	cmdRect := ui.Rect{X: trig.Bounds.X + 4, Y: 518, W: trig.Bounds.W - 8, H: 180}
	lightCmdM := measureCodeBlockHighlightPixels(afterImg, cmdRect)
	t.Logf("EMPIRICAL CODE PIXELS [launch-cmd light]: ink=%dpx colored=%dpx (%.1f%%) hueBuckets=%d",
		lightCmdM.inkPixels, lightCmdM.coloredPixels, lightCmdM.coloredPct, lightCmdM.hueBuckets)
	t1Must(t, lightCmdM.inkPixels > 400 && lightCmdM.coloredPct >= 30 && lightCmdM.hueBuckets >= 3, "weak launch-cmd light highlight: %+v", lightCmdM)
	dumpVisualPNG(t, tt, "drawer_scrolled_cmd_light.png")

	tt.SetDark(true)
	settleFrames(tt)
	darkCmdM := measureCodeBlockHighlightPixels(tt.Image(), cmdRect)
	t.Logf("EMPIRICAL CODE PIXELS [launch-cmd dark]:  ink=%dpx colored=%dpx (%.1f%%) hueBuckets=%d",
		darkCmdM.inkPixels, darkCmdM.coloredPixels, darkCmdM.coloredPct, darkCmdM.hueBuckets)
	t1Must(t, darkCmdM.inkPixels > 400 && darkCmdM.coloredPct >= 30 && darkCmdM.hueBuckets >= 3, "weak launch-cmd dark highlight: %+v", darkCmdM)
	dumpVisualPNG(t, tt, "drawer_scrolled_cmd_dark.png")

	tt.Scroll(drawerMid, 0, -560)
	settleFrames(tt)
	rlOpenSelect(t, tt, tr("common.model"))
	dumpVisualPNG(t, tt, "drawer_select_open_dark.png")
}

func TestCodeBlockFormatAndSyntaxHighlight(t *testing.T) {
	t.Run("multiline_shell_formatting_preserves_flags", func(t *testing.T) {
		toks := []string{
			"/opt/inferyard/engines/llama-cpp/llama-server",
			"-m", "/opt/inferyard/models/SmolLM2.gguf",
			"--n-gpu-layers", "-1",
			"-c", "8192",
			"--metrics",
			"--jinja",
			"--host", "127.0.0.1",
			"--port", previewAutoPortSentinel,
		}
		posix := formatShellCommandMultiline(toks, false, true)
		lines := strings.Split(posix, "\n")
		t1Must(t, len(lines) == 8, "posix lines=%d:\n%s", len(lines), posix)
		t1Must(t, strings.HasSuffix(lines[0], ` \`), "line 0 continuation: %q", lines[0])
		t1Must(t, strings.Contains(posix, "  --n-gpu-layers -1 \\\n"), "paired negative flag/value missing:\n%s", posix)
		t1Must(t, strings.Contains(posix, "  --metrics \\\n"), "boolean flag missing:\n%s", posix)
		t1Must(t, strings.HasSuffix(posix, "  --port <auto-port>"), "placeholder tail missing:\n%s", posix)

		win := formatShellCommandMultiline(toks, true, true)
		t1Must(t, strings.Contains(win, " ^\n"), "expected Windows caret continuation:\n%s", win)

		omlx := formatShellCommandMultiline([]string{"omlx", "serve", "--model-dir", "/models/qwen", "--port", "8000"}, false, false)
		t1Must(t, strings.HasPrefix(omlx, "omlx serve \\\n  --model-dir /models/qwen"), "omlx head grouping:\n%s", omlx)

		mlx := formatShellCommandMultiline([]string{"python", "-m", "mlx_lm.server", "--model", "/models/qwen"}, false, false)
		t1Must(t, strings.HasPrefix(mlx, "python -m mlx_lm.server \\\n  --model /models/qwen"), "python -m head grouping:\n%s", mlx)
	})

	t.Run("all_language_tokenizers_preserve_exact_text", func(t *testing.T) {
		cases := []struct {
			lang     string
			code     string
			minSpans int
		}{
			{"sh", "/opt/bin/llama-server \\\n  --n-gpu-layers 99 \\\n  --port <auto-port> # run", 10},
			{"python", "@dataclass\nfrom openai import OpenAI\n# client\nresp = client.chat.completions.create(model=\"qwen3\", timeout=30)\nprint(resp)", 12},
			{"go", "package main\n/* comment */\nfunc run(port int) string {\n\treturn fmt.Sprintf(\"%d\", port)\n}", 10},
			{"xml", `<svg viewBox="0 0 100 100"><!-- icon --><path d="M0 0h10" fill="#1d5bbf"/></svg>`, 12},
			{"log", "2026-12-22 10:00:00 INFO [llama-server] ready port=8080 url=http://127.0.0.1:8080\n2026-12-22 10:00:01 ERROR failed path=/models/a.gguf", 12},
			{"yaml", "engine: llama-cpp\nport: 8080\n# comment\nflash_attn: true", 8},
		}
		for _, tc := range cases {
			for _, dark := range []bool{false, true} {
				spans := highlightStudioCode(tc.code, tc.lang, dark, studioCodePalette(dark)[0])
				var joined strings.Builder
				for _, sp := range spans {
					joined.WriteString(sp.Text)
				}
				t1Must(t, joined.String() == tc.code, "lang=%s dark=%v roundtrip mismatch", tc.lang, dark)
				t1Must(t, len(spans) >= tc.minSpans, "lang=%s dark=%v spans=%d < %d", tc.lang, dark, len(spans), tc.minSpans)
			}
		}
		t1Must(t, detectCodeLanguage("{\n  \"engine\": \"llama-cpp\",\n  \"exit_code\": 1\n}", "log") == "json", "expected JSON auto-detection")
	})

	t.Run("usage_drawer_all_tabs_pixel_highlight_proof", func(t *testing.T) {
		s := readyState("services")
		s.openServiceUsageDrawer("http://127.0.0.1:8080/v1", "SmolLM2-135M-Instruct-Q4_K_M", "llama.cpp · Metal")
		tt := t1Render(t, s.view, 1280, 780)
		for _, tab := range []struct {
			id      string
			marker  string
			minHues int
		}{{"curl", "curl ", 3}, {"python", "from openai import", 3}, {"env", "export OPENAI_BASE_URL", 3}} {
			s.serviceUsage.tab = tab.id
			for _, dark := range []bool{false, true} {
				tt.SetDark(dark)
				settleFrames(tt)
				mode := pick(dark, "dark", "light")
				dumpVisualPNG(t, tt, "usage_"+tab.id+"_"+mode+".png")
				var codeBody ui.Rect
				for _, info := range tt.AccessAll() {
					if (strings.Contains(info.Name, tab.marker) || strings.Contains(info.Value, tab.marker)) && info.Bounds.W > 100 && info.Bounds.H > 20 {
						codeBody = ui.Rect{X: info.Bounds.X - 4, Y: info.Bounds.Y - 4, W: info.Bounds.W + 8, H: info.Bounds.H + 8}
						break
					}
				}
				t1Must(t, codeBody.W > 0, "usage-%s %s code block bounds not found", tab.id, mode)
				m := measureCodeBlockHighlightPixels(tt.Image(), codeBody)
				t.Logf("EMPIRICAL CODE PIXELS [usage-%s %s] rect=%+v: ink=%dpx colored=%dpx (%.1f%%) hueBuckets=%d",
					tab.id, mode, codeBody, m.inkPixels, m.coloredPixels, m.coloredPct, m.hueBuckets)
				t1Must(t, m.inkPixels > 200 && m.coloredPct >= 35 && m.hueBuckets >= tab.minHues,
					"usage-%s %s highlight too weak: %+v", tab.id, mode, m)
			}
		}
	})

	t.Run("command_strip_json_log_svg_and_stream_log_pixel_proof", func(t *testing.T) {
		vs := readyState("overview")
		sampleLog := "2026-12-22 10:12:01 INFO [llama-server] listening port=8080\n2026-12-22 10:12:02 WARN [kv-cache] utilization=92% path=/tmp/kv\n2026-12-22 10:12:03 ERROR [engine] exit_code=1 http://127.0.0.1:8080/health"
		tt := t1Render(t, func() {
			vs.bindFrameViewState()
			logBuf := vs.streams.Sync("test-live-log", sampleLog, false)
			ui.Column().Style(fillMin0, s.Background(design.TokensOf().Color.Surface), s.Padding(16), s.Gap(12)).Children(func() {
				renderStudioCommandStrip(studioCommandStripOptions{
					Key:       "test-join-cmd",
					Command:   "curl -fsSL https://inferyard.dev/install.sh | sh",
					Lang:      "sh",
					CopyLabel: tr("common.copy"),
				})
				diagnosticLogBlock("test-diag-json", "diagnostics.json", "{\n  \"status\": \"ok\",\n  \"engine\": \"llama-cpp\",\n  \"port\": 8080\n}", false)
				renderStudioCodeBlock(studioCodeBlockOptions{
					Key:       "test-svg-src",
					Title:     "pelican.svg",
					Lang:      "xml",
					LangLabel: "svg",
					Code:      "<svg viewBox=\"0 0 120 80\">\n  <!-- vector -->\n  <path d=\"M10 10 L110 70\" fill=\"#1d5bbf\" />\n</svg>",
					CopyLabel: tr("common.copy"),
					Compact:   true,
				})
				_, bodyBg, bdrCol := studioCodeSurfaceColors(false)
				ui.Column().Style(fillMin0, s.Radius(design.TokensOf().Radius.Floating), s.Background(bodyBg), border1(bdrCol), s.Padding(12, 16)).Children(func() {
					renderStudioStreamCode("test-live-log", logBuf.VisibleText(), "log", ui.Font{Family: "monospace", Size: 12, Lang: uiLang()}, 1.55, design.TokensOf().Color.FgPrimary, false, logBuf)
				})
			})
		}, 680, 520)

		zones := []struct {
			name    string
			rect    ui.Rect
			minHues int
		}{
			{"cmd-strip", ui.Rect{X: 20, Y: 20, W: 600, H: 36}, 3},
			{"diag-json", ui.Rect{X: 20, Y: 108, W: 640, H: 100}, 3},
			{"svg-src", ui.Rect{X: 20, Y: 268, W: 640, H: 84}, 3},
			{"stream-log", ui.Rect{X: 20, Y: 374, W: 640, H: 74}, 4},
		}
		for _, dark := range []bool{false, true} {
			tt.SetDark(dark)
			settleFrames(tt)
			mode := pick(dark, "dark", "light")
			dumpVisualPNG(t, tt, "all_blocks_"+mode+".png")
			img := tt.Image()
			for _, z := range zones {
				m := measureCodeBlockHighlightPixels(img, z.rect)
				t.Logf("EMPIRICAL CODE PIXELS [%s %s]: ink=%dpx colored=%dpx (%.1f%%) hueBuckets=%d",
					z.name, mode, m.inkPixels, m.coloredPixels, m.coloredPct, m.hueBuckets)
				t1Must(t, m.inkPixels > 250 && m.coloredPct >= 45 && m.hueBuckets >= z.minHues,
					"%s %s highlight weak: %+v", z.name, mode, m)
			}
		}
	})

	t.Run("chat_markdown_codeblock_pixel_proof", func(t *testing.T) {
		vs := readyState("chat")
		md := "```go\npackage main\n\n// benchmark entry\nfunc serve(port int) string {\n\treturn fmt.Sprintf(\"http://127.0.0.1:%d/v1\", port)\n}\n```\n\n```python\n@dataclass\nclass RunConfig:\n    model: str = \"Qwen3-4B\"\n    ctx: int = 8192\n```"
		tt := t1Render(t, func() {
			vs.bindFrameViewState()
			ui.Column().Style(fillMin0, s.Background(design.TokensOf().Color.Canvas), s.Padding(16)).Children(func() {
				vs.chatMarkdownBlocks("demo-msg", md, nil)
			})
		}, 620, 420)
		zones := []struct {
			name    string
			rect    ui.Rect
			minHues int
		}{
			{"chat-go", ui.Rect{X: 24, Y: 58, W: 572, H: 124}, 3},
			{"chat-python", ui.Rect{X: 24, Y: 230, W: 572, H: 92}, 4},
		}
		for _, dark := range []bool{false, true} {
			tt.SetDark(dark)
			settleFrames(tt)
			mode := pick(dark, "dark", "light")
			dumpVisualPNG(t, tt, "chat_codeblock_"+mode+".png")
			img := tt.Image()
			for _, z := range zones {
				m := measureCodeBlockHighlightPixels(img, z.rect)
				t.Logf("EMPIRICAL CODE PIXELS [%s %s]: ink=%dpx colored=%dpx (%.1f%%) hueBuckets=%d",
					z.name, mode, m.inkPixels, m.coloredPixels, m.coloredPct, m.hueBuckets)
				t1Must(t, m.inkPixels > 250 && m.coloredPct >= 45 && m.hueBuckets >= z.minHues,
					"%s %s highlight weak: %+v", z.name, mode, m)
			}
		}
	})
}

func TestAllDropdownVariantsHeadless(t *testing.T) {
	t.Run("searchable_combobox_geometry_and_visual", func(t *testing.T) {
		vs := readyState("overview")
		selected := "llama-server"
		opts := []string{"llama-server", "mlx_lm.server", "omlx-serve", "vllm-openai"}
		tt := t1Render(t, func() {
			vs.bindFrameViewState()
			ui.Column().Style(fillMin0, s.Background(design.TokensOf().Color.Surface), s.Padding(24)).Children(func() {
				searchableSelectField(&selected, searchableSelectSpec{
					Name: "Engine Process", Placeholder: "Search process...", EmptyFormat: "No match for %s", Options: opts,
				})
			})
		}, 480, 340)
		trig := requireRole(t, tt, ui.RoleComboBox, "Engine Process")
		tt.ClickAt(trig.Bounds.Center())
		settleFrames(tt)
		opt := requireRole(t, tt, ui.RoleListItem, "llama-server")
		leftInset := opt.Bounds.X - trig.Bounds.X
		rightInset := (trig.Bounds.X + trig.Bounds.W) - (opt.Bounds.X + opt.Bounds.W)
		symDelta := math.Abs(float64(leftInset - rightInset))
		t.Logf("EMPIRICAL COMBOBOX GEOMETRY: triggerW=%.1fpx optionW=%.1fpx leftInset=%.1fpx rightInset=%.1fpx symmetryDelta=%.1fpx",
			trig.Bounds.W, opt.Bounds.W, leftInset, rightInset, symDelta)
		dumpVisualPNG(t, tt, "combobox_open_light.png")
		t1Must(t, opt.Bounds.W >= trig.Bounds.W-14 && symDelta <= 1.5, "combobox asymmetric: left=%.1f right=%.1f", leftInset, rightInset)
		tt.SetDark(true)
		settleFrames(tt)
		dumpVisualPNG(t, tt, "combobox_open_dark.png")
	})

	t.Run("node_switcher_and_more_menu_popovers_visual", func(t *testing.T) {
		vs := readyState("overview")
		vs.nodes.snapshots = []core.NodeSnapshot{
			{Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Mac Studio M4", OS: "darwin", Arch: "arm64", Platform: "darwin/arm64", HardwareSummary: "Apple M4 · 32GB RAM", Transport: core.NodeTransportLocal}, Online: true},
			{Record: core.NodeRecord{NodeID: "gpu-01", DisplayName: "Win-RTX5090", OS: "windows", Arch: "amd64", Platform: "windows/amd64", HardwareSummary: "RTX 5090 · 32GB VRAM", Transport: core.NodeTransportMTLS, NetworkHint: "LAN"}, Online: true, LatencyMS: ptr(4)},
			{Record: core.NodeRecord{NodeID: "cloud-01", DisplayName: "Lab-H100", OS: "linux", Arch: "amd64", Platform: "linux/amd64", HardwareSummary: "2× H100 · 80GB", Transport: core.NodeTransportMTLS, NetworkHint: "Tailscale"}, Online: false},
		}
		vs.nodes.switcherOpen = true
		tt := t1Render(t, vs.view, 1280, 780)
		dumpVisualPNG(t, tt, "node_switcher_light.png")
		tt.SetDark(true)
		settleFrames(tt)
		dumpVisualPNG(t, tt, "node_switcher_dark.png")

		vs2 := readyState("overview")
		tt2 := t1Render(t, func() {
			vs2.bindFrameViewState()
			ui.Row().Style(fillMin0, s.Background(design.TokensOf().Color.Surface), s.Padding(24), s.Justify(s.End)).Children(func() {
				moreMenuButton(moreMenuOptions{
					ID: "demo-more", Tooltip: "Actions",
					Items: []moreMenuItem{
						{Label: "View Logs", Icon: remixicon.Code},
						{Label: "Copy Endpoint", Icon: remixicon.Copy},
						{Label: "Remove Service", Icon: remixicon.Trash, Danger: true, DividerBefore: true},
					},
				})
			})
		}, 320, 220)
		btn := requireRole(t, tt2, ui.RoleButton, "Actions")
		tt2.ClickAt(btn.Bounds.Center())
		settleFrames(tt2)
		requireRole(t, tt2, ui.RoleMenuItem, "View Logs")
		dumpVisualPNG(t, tt2, "more_menu_light.png")
		tt2.SetDark(true)
		settleFrames(tt2)
		dumpVisualPNG(t, tt2, "more_menu_dark.png")
	})
}
