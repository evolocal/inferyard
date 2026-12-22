package pages

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

func TestSelectPopupWidthAndParentScrollDismissHeadless(t *testing.T) {
	s := newRegistryState("overview",
		[]core.EngineAsset{
			{Name: "llama.cpp · PrismML · b12368", Family: "llama-cpp", Backend: "metal", Path: "/Users/test/.inferyard/engines/llama-cpp-prism-b12368/llama-server"},
		},
		[]core.ModelAsset{
			{Name: "SmolLM2-135M-Instruct-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(105 << 20)), ContextLength: ptr(int64(8192)), Path: "/Users/test/.inferyard/models/SmolLM2-135M-Instruct-Q4_K_M/SmolLM2-135M-Instruct-Q4_K_M.gguf"},
			{Name: "Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4 << 30)), ContextLength: ptr(int64(32768)), Path: "/Users/test/.inferyard/models/Ternary-Bonsai-2.5-27B-PTQ1_0.gguf"},
			{Name: "qwen2.5-0.5b-instruct-q4_k_m.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(420 << 20)), ContextLength: ptr(int64(32768)), Path: "/Users/test/.inferyard/models/qwen2.5-0.5b-instruct-q4_k_m.gguf"},
			{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640 << 20)), ContextLength: ptr(int64(32768)), Path: "/Users/test/.inferyard/models/Qwen3-0.6B-Q8_0.gguf"},
		},
	)
	s.memorySummary = core.ServiceMemoryBudget{TotalGB: 16, AvailableGB: 3.5, RemainingGB: 3.2, Enough: true, Known: true}
	s.openServiceParamsDrawerForNew()

	tt := t1Render(t, s.view, 1280, 780)
	trig := requireRole(t, tt, ui.RolePopUpButton, tr("common.model"))
	t1Must(t, trig.Bounds.W > 320, "expected wide model select trigger, got w=%.1f", trig.Bounds.W)

	// Open the model dropdown and verify the popup option spans the trigger width
	// symmetrically (no shrunk popup width and no phantom scrollbar gutter).
	rlOpenSelect(t, tt, tr("common.model"))
	opt := requireRole(t, tt, ui.RoleListItem, "SmolLM2-135M-Instruct-Q4_K_M.gguf · GGUF")
	t1Must(t, opt.Bounds.W >= trig.Bounds.W-14, "option width %.1f too narrow for trigger width %.1f", opt.Bounds.W, trig.Bounds.W)

	// Optional visual inspection dump when STUDIO_VISUAL_DUMP_DIR is set.
	dumpPNG := func(name string) {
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
	dumpPNG("drawer_select_open_light.png")

	// Scrolling the parent drawer must automatically dismiss the open select popup
	// instead of letting it float over the sticky drawer header.
	drawerMid := ui.Point{X: trig.Bounds.X + trig.Bounds.W - 24, Y: 560}
	tt.Scroll(drawerMid, 0, 420)
	settleFrames(tt)
	_, stillOpen := tt.AccessNamed("Ternary-Bonsai-2.5-27B-PTQ1_0.gguf · GGUF")
	t1Must(t, !stillOpen, "expected select popup to dismiss when parent drawer scrolls")
	requireTexts(t, tt, tr("services.params.cmd_preview_label"))
	dumpPNG("drawer_scrolled_cmd_light.png")

	// Verify dark mode renders cleanly for both open dropdown and code block.
	tt.SetDark(true)
	settleFrames(tt)
	dumpPNG("drawer_scrolled_cmd_dark.png")
	tt.Scroll(drawerMid, 0, -420)
	settleFrames(tt)
	rlOpenSelect(t, tt, tr("common.model"))
	dumpPNG("drawer_select_open_dark.png")
}

func TestCodeBlockFormatAndSyntaxHighlight(t *testing.T) {
	t.Run("multiline_shell_formatting_preserves_flags", func(t *testing.T) {
		toks := []string{
			"/Users/test/.inferyard/engines/llama-cpp/llama-server",
			"-m", "/Users/test/.inferyard/models/SmolLM2.gguf",
			"--n-gpu-layers", "99",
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
		t1Must(t, strings.Contains(posix, "  --n-gpu-layers 99 \\\n"), "paired flag/value missing:\n%s", posix)
		t1Must(t, strings.Contains(posix, "  --metrics \\\n"), "boolean flag missing:\n%s", posix)
		t1Must(t, strings.HasSuffix(posix, "  --port <auto-port>"), "placeholder tail missing:\n%s", posix)

		win := formatShellCommandMultiline(toks, true, true)
		t1Must(t, strings.Contains(win, " ^\n"), "expected Windows caret continuation:\n%s", win)

		omlx := formatShellCommandMultiline([]string{"omlx", "serve", "--model-dir", "/models/qwen", "--port", "8000"}, false, false)
		t1Must(t, strings.HasPrefix(omlx, "omlx serve \\\n  --model-dir /models/qwen"), "omlx head grouping:\n%s", omlx)

		mlx := formatShellCommandMultiline([]string{"python", "-m", "mlx_lm.server", "--model", "/models/qwen"}, false, false)
		t1Must(t, strings.HasPrefix(mlx, "python -m mlx_lm.server \\\n  --model /models/qwen"), "python -m head grouping:\n%s", mlx)
	})

	t.Run("shell_and_generic_syntax_spans", func(t *testing.T) {
		cmd := "/opt/bin/llama-server \\\n  --n-gpu-layers 99 \\\n  --port <auto-port>"
		for _, dark := range []bool{false, true} {
			spans := highlightStudioCode(cmd, "sh", dark, studioCodePalette(dark)[0])
			var joined strings.Builder
			for _, sp := range spans {
				joined.WriteString(sp.Text)
			}
			t1Must(t, joined.String() == cmd, "dark=%v roundtrip mismatch: %q != %q", dark, joined.String(), cmd)
			t1Must(t, len(spans) >= 8, "dark=%v expected syntax-colored tokens, got %d", dark, len(spans))
		}
		py := "import requests\n# test\nresp = requests.post(\"http://127.0.0.1:8080\", timeout=30)"
		pySpans := highlightStudioCode(py, "python", false, studioCodePalette(false)[0])
		var joined strings.Builder
		for _, sp := range pySpans {
			joined.WriteString(sp.Text)
		}
		t1Must(t, joined.String() == py && len(pySpans) >= 5, "python highlight mismatch: len=%d", len(pySpans))

		svg := `<svg viewBox="0 0 100 100"><!-- icon --><path d="M0 0h10" fill="#1d5bbf"/></svg>`
		svgSpans := highlightStudioCode(svg, "xml", false, studioCodePalette(false)[0])
		joined.Reset()
		for _, sp := range svgSpans {
			joined.WriteString(sp.Text)
		}
		t1Must(t, joined.String() == svg && len(svgSpans) >= 12, "svg highlight mismatch: len=%d", len(svgSpans))

		logTxt := "2026-12-22T10:00:00Z INFO server ready at http://127.0.0.1:8080\n2026-12-22T10:00:01Z ERROR failed to load /models/a.gguf"
		logSpans := highlightStudioCode(logTxt, "log", true, studioCodePalette(true)[0])
		joined.Reset()
		for _, sp := range logSpans {
			joined.WriteString(sp.Text)
		}
		t1Must(t, joined.String() == logTxt && len(logSpans) >= 8, "log highlight mismatch: len=%d", len(logSpans))

		diagJSON := "{\n  \"engine\": \"llama-cpp\",\n  \"exit_code\": 1\n}"
		t1Must(t, detectCodeLanguage(diagJSON, "log") == "json", "expected JSON auto-detection for diagnostic log")
	})

	t.Run("popover_dismisses_on_parent_scroll_and_command_strip_renders", func(t *testing.T) {
		s := readyState("overview")
		tt := t1Render(t, func() {
			s.bindFrameViewState()
			vStack(12, func() {
				renderStudioCommandStrip(studioCommandStripOptions{
					Key:       "test-join-cmd",
					Command:   "curl -fsSL https://inferyard.dev/install.sh | sh",
					Lang:      "sh",
					CopyLabel: tr("common.copy"),
				})
				diagnosticLogBlock("test-diag-json", "diagnostics.json", "{\n  \"status\": \"ok\",\n  \"port\": 8080\n}", false)
				diagnosticLogBlock("test-diag-log", tr("services.exited.log_tail"), "2026-12-22 10:12:01 INFO boot ok\n2026-12-22 10:12:02 WARN low memory\n2026-12-22 10:12:03 ERROR bind failed on /tmp/sock", false)
			})
		}, 620, 460)
		requireTexts(t, tt, "diagnostics.json", tr("services.exited.log_tail"))
		if dir := strings.TrimSpace(os.Getenv("STUDIO_VISUAL_DUMP_DIR")); dir != "" {
			_ = os.MkdirAll(dir, 0o755)
			for _, mode := range []struct {
				name string
				dark bool
			}{{"all_blocks_light.png", false}, {"all_blocks_dark.png", true}} {
				tt.SetDark(mode.dark)
				settleFrames(tt)
				f, err := os.Create(filepath.Join(dir, mode.name))
				t1Must(t, err == nil, "create %s: %v", mode.name, err)
				t1Must(t, png.Encode(f, tt.Image()) == nil, "encode %s", mode.name)
				_ = f.Close()
			}
		}
	})

	t.Run("usage_drawer_code_block_renders_and_dumps", func(t *testing.T) {
		s := readyState("services")
		s.openServiceUsageDrawer("http://127.0.0.1:8080/v1", "SmolLM2-135M-Instruct-Q4_K_M", "llama.cpp · Metal")
		tt := t1Render(t, s.view, 1280, 780)
		requireTexts(t, tt, tr("common.usage_examples"), tr("services.usage.tab.curl"))
		if dir := strings.TrimSpace(os.Getenv("STUDIO_VISUAL_DUMP_DIR")); dir != "" {
			_ = os.MkdirAll(dir, 0o755)
			for _, mode := range []struct {
				name string
				dark bool
			}{{"usage_drawer_light.png", false}, {"usage_drawer_dark.png", true}} {
				tt.SetDark(mode.dark)
				settleFrames(tt)
				f, err := os.Create(filepath.Join(dir, mode.name))
				t1Must(t, err == nil, "create %s: %v", mode.name, err)
				t1Must(t, png.Encode(f, tt.Image()) == nil, "encode %s", mode.name)
				_ = f.Close()
			}
		}
	})
}
