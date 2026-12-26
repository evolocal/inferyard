package pages

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

func runeToKeyEvent(r rune) (ui.Modifiers, ui.Key, bool) {
	switch {
	case r >= 'a' && r <= 'z':
		return 0, ui.KeyA + ui.Key(r-'a'), true
	case r >= 'A' && r <= 'Z':
		return ui.Shift, ui.KeyA + ui.Key(r-'A'), true
	case r >= '0' && r <= '9':
		return 0, ui.Key0 + ui.Key(r-'0'), true
	case r == '-':
		return 0, ui.KeyMinus, true
	case r == '.':
		return 0, ui.KeyPeriod, true
	case r == ' ':
		return 0, ui.KeySpace, true
	default:
		return 0, ui.KeyUnknown, false
	}
}

// typeRealKeyboardChars simulates real desktop keyboard typing character-by-character:
// sending KeyPressed+KeyReleased BEFORE TextInput (just as macOS/Windows/Linux do),
// asserting that no ancestor handler steals focus out of the text field, and optionally
// triggering concurrent view rebuilds between keystrokes.
func typeRealKeyboardChars(t *testing.T, tt *ui.Tester, searchLabel, input string, between func(idx int, ch rune)) {
	t.Helper()
	for idx, r := range input {
		if mods, key, ok := runeToKeyEvent(r); ok {
			tt.Key(mods, key)
			if !tt.Focused(searchLabel) {
				t.Fatalf("char %d (%q): ancestor stole focus away from %q after KeyPressed", idx, string(r), searchLabel)
			}
		}
		tt.Type(string(r))
		if between != nil {
			between(idx, r)
		}
	}
}

func TestSearchInputSelectNoCharDropUnderRapidTypingAndNotify(t *testing.T) {
	s := readyState("benchmarks")
	selected := "Alpha-1B-Q4.gguf"
	// Include options starting with every lowercase letter and digit in "Qwen3-0.6B"
	// so any leaked popup typeahead immediately triggers and would steal focus / drop chars.
	opts := []design.NativeSelectOption[string]{
		{Value: "Alpha-1B-Q4.gguf", Label: "Alpha-1B-Q4.gguf"},
		{Value: "Wan-2.1-14B.gguf", Label: "Wan-2.1-14B.gguf"},
		{Value: "Encoder-7B.gguf", Label: "Encoder-7B.gguf"},
		{Value: "Nano-3B.gguf", Label: "Nano-3B.gguf"},
		{Value: "3B-Instruct.gguf", Label: "3B-Instruct.gguf"},
		{Value: "0.5B-Base.gguf", Label: "0.5B-Base.gguf"},
		{Value: "6B-Chat.gguf", Label: "6B-Chat.gguf"},
		{Value: "Qwen3-0.6B-Q8_0.gguf", Label: "Qwen3-0.6B-Q8_0.gguf"},
	}

	tt := renderThemed(func() {
		s.reactiveSection(func() {
			ui.Column().Style(fillMin0, style.Padding(16)).Children(func() {
				s.modelSelectField("test-model-select", "Benchmark Model", "", &selected, opts)
			})
		})()
	}, 640, 480)
	defer tt.Close()

	rlOpenSelect(t, tt, "Benchmark Model")
	searchLabel := "Benchmark Model · " + tr("common.select.search_placeholder")
	requireRole(t, tt, ui.RoleTextField, searchLabel)

	// Type "Qwen3-0.6B" char-by-char while triggering concurrent s.notify() rebuilds!
	typeRealKeyboardChars(t, tt, searchLabel, "Qwen3-0.6B", func(i int, _ rune) {
		if i%2 == 0 {
			s.notify()
		}
	})
	tt.Frame()

	field := requireRole(t, tt, ui.RoleTextField, searchLabel)
	if field.Value != "Qwen3-0.6B" {
		t.Fatalf("select search query = %q, want %q (char-dropping regression!)", field.Value, "Qwen3-0.6B")
	}
	requireTexts(t, tt, "Qwen3-0.6B-Q8_0.gguf")
	requireNoTexts(t, tt, "Wan-2.1-14B.gguf", "Encoder-7B.gguf", "Nano-3B.gguf")
	requireNoRole(t, tt, ui.RoleListItem, "Alpha-1B-Q4.gguf")

	// Pressing Enter selects the matched option and closes the popup cleanly.
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if selected != "Qwen3-0.6B-Q8_0.gguf" {
		t.Fatalf("selected after Enter = %q, want Qwen3-0.6B-Q8_0.gguf", selected)
	}

	// Re-open and test digits-only query "0.6" (reproducing user's second try).
	rlOpenSelect(t, tt, "Benchmark Model")
	typeRealKeyboardChars(t, tt, searchLabel, "0.6", func(_ int, _ rune) { s.notify() })
	tt.Frame()
	if got := requireRole(t, tt, ui.RoleTextField, searchLabel).Value; got != "0.6" {
		t.Fatalf("digits query = %q, want %q", got, "0.6")
	}
	requireTexts(t, tt, "Qwen3-0.6B-Q8_0.gguf")
}

func TestSearchInputRichModelPickerGroupingAndRapidTyping(t *testing.T) {
	s := readyState("services")
	selected := "Qwen4-35B-A3B-UD-Q4_K_XL.gguf"
	var lastSelected string

	runnableAssess := core.DualLayerMemoryAssessment{
		Hardware: core.HardwareFit{Status: core.HardwareFitOptimal, Known: true, Fits: true, Pool: "unified", TotalGB: 64, CapGB: 48, EstimatedGB: 1.2},
		Live:     core.LiveLaunchability{Status: core.LiveLaunchRunnableNow, Known: true, RunnableNow: true, RunnableAfterStop: true, EstimatedGB: 1.2, LiveFreeGB: 30.1},
	}
	constrainedAssess := core.DualLayerMemoryAssessment{
		Hardware: core.HardwareFit{Status: core.HardwareFitFits, Known: true, Fits: true, Pool: "unified", TotalGB: 64, CapGB: 48, EstimatedGB: 36.4},
		Live:     core.LiveLaunchability{Status: core.LiveLaunchExceedsLiveFree, Known: true, RunnableNow: false, EstimatedGB: 36.4, LiveFreeGB: 30.1, ShortfallNowGB: 6.3},
	}

	opts := []richModelOption{
		{Value: "Qwen4-35B-A3B-UD-Q4_K_XL.gguf", DisplayName: "Qwen4-35B-A3B-UD-Q4_K_XL.gguf", Family: "qwen", Quant: "Q4_K_XL", SizeBytes: 22 << 30, Engine: "llama.cpp", Assessment: constrainedAssess},
		{Value: "Wan-2.1-Q4_K_M.gguf", DisplayName: "Wan-2.1-Q4_K_M.gguf", Family: "wan", Quant: "Q4_K_M", SizeBytes: 4 << 30, Engine: "llama.cpp", Assessment: runnableAssess},
		{Value: "Qwen3-0.6B-Q8_0.gguf", DisplayName: "Qwen3-0.6B-Q8_0.gguf", Family: "qwen", Quant: "Q8_0", SizeBytes: 640 << 20, Engine: "llama.cpp", Assessment: runnableAssess},
	}

	tt := renderThemed(func() {
		s.reactiveSection(func() {
			ui.Column().Style(fillMin0, style.Padding(16)).Children(func() {
				renderRichModelPicker("test-rich-picker", &selected, opts, "Launch Model", func(v string) {
					lastSelected = v
				})
			})
		})()
	}, 640, 520)
	defer tt.Close()

	// Trigger must preserve full variant name (never stripped to base family).
	requireTexts(t, tt, "Qwen4-35B-A3B-UD-Q4_K_XL.gguf")
	rlOpenSelect(t, tt, "Launch Model")

	// Runnable-now option must render ABOVE constrained option.
	runRect := requireRole(t, tt, ui.RoleListItem, "Qwen3-0.6B-Q8_0.gguf").Bounds
	conRect := requireRole(t, tt, ui.RoleListItem, "Qwen4-35B-A3B-UD-Q4_K_XL.gguf").Bounds
	if runRect.Y >= conRect.Y {
		t.Fatalf("runnable option (Y=%.1f) must appear before constrained option (Y=%.1f)", runRect.Y, conRect.Y)
	}

	searchLabel := "Launch Model · " + tr("common.model_picker.search_placeholder")
	typeRealKeyboardChars(t, tt, searchLabel, "Qwen3-0.6B", func(_ int, _ rune) { s.notify() })
	tt.Frame()
	if got := requireRole(t, tt, ui.RoleTextField, searchLabel).Value; got != "Qwen3-0.6B" {
		t.Fatalf("rich model picker search = %q, want Qwen3-0.6B", got)
	}
	requireTexts(t, tt, "Qwen3-0.6B-Q8_0.gguf")
	requireNoTexts(t, tt, "Wan-2.1-Q4_K_M.gguf")

	rlPickOption(t, tt, "Qwen3-0.6B-Q8_0.gguf")
	if selected != "Qwen3-0.6B-Q8_0.gguf" || lastSelected != "Qwen3-0.6B-Q8_0.gguf" {
		t.Fatalf("selected=%q lastSelected=%q, want Qwen3-0.6B-Q8_0.gguf", selected, lastSelected)
	}
}

func TestSearchInputComboboxAndReportsTableUnderConcurrentNotify(t *testing.T) {
	t.Run("searchable_select_combobox", func(t *testing.T) {
		s := readyState("benchmarks")
		selected := ""
		opts := []string{"llama-server", "Qwen3-0.6B-Q8_0", "Wan-2.1", "mlx_lm.server"}
		tt := renderThemed(func() {
			s.reactiveSection(func() {
				ui.Column().Style(fillMin0, style.Padding(16)).Children(func() {
					searchableSelectField(&selected, searchableSelectSpec{
						Name: "Process Picker", Placeholder: "Filter process...", EmptyFormat: "No match: %s", Options: opts,
					})
				})
			})()
		}, 520, 360)
		defer tt.Close()

		trig := requireRole(t, tt, ui.RoleComboBox, "Process Picker")
		tt.ClickAt(trig.Bounds.Center())
		tt.Frame()
		for i, r := range "Qwen3-0.6B" {
			if mods, key, ok := runeToKeyEvent(r); ok {
				tt.Key(mods, key)
			}
			tt.Type(string(r))
			if i%2 == 1 {
				s.notify()
			}
		}
		tt.Frame()
		if got := requireRole(t, tt, ui.RoleComboBox, "Process Picker").Value; got != "Qwen3-0.6B" {
			t.Fatalf("combobox query = %q, want Qwen3-0.6B", got)
		}
		requireTexts(t, tt, "Qwen3-0.6B-Q8_0")
	})

	t.Run("reports_table_search_box", func(t *testing.T) {
		s := readyState("reports")
		s.reports = []core.ReportSummary{
			{ReportId: "rep-1", RunIds: []string{"r1"}, RunSummaries: []core.ReportListRun{{RunID: "r1", Model: "Qwen3-0.6B-Q8_0", Engine: "llama.cpp"}}},
			{ReportId: "rep-2", RunIds: []string{"r2"}, RunSummaries: []core.ReportListRun{{RunID: "r2", Model: "Llama-3-8B-Q4", Engine: "llama.cpp"}}},
		}
		tt := renderThemed(func() {
			s.reactiveSection(func() {
				ui.Column().Style(fillMin0, style.Padding(16)).Children(func() {
					s.reportsTableView()
				})
			})()
		}, 980, 520)
		defer tt.Close()

		searchPH := tr("reports.list.search_placeholder")
		clickMatchedRole(t, tt, ui.RoleTextField, searchPH, false)
		typeRealKeyboardChars(t, tt, searchPH, "Qwen3-0.6B", func(_ int, _ rune) { s.notify() })
		tt.Frame()
		if s.reportsUI.query != "Qwen3-0.6B" {
			t.Fatalf("reportsUI.query = %q, want Qwen3-0.6B", s.reportsUI.query)
		}
		requireTexts(t, tt, "Qwen3-0.6B-Q8_0")
		requireNoTexts(t, tt, "Llama-3-8B-Q4")
	})
}

func TestSearchInputPasteClearBackspaceAndCJK(t *testing.T) {
	s := readyState("benchmarks")
	selected := "Alpha-1B"
	opts := []design.NativeSelectOption[string]{
		{Value: "Alpha-1B", Label: "Alpha-1B"},
		{Value: "Beta-2B", Label: "Beta-2B"},
		{Value: "Gamma-3B", Label: "Gamma-3B"},
		{Value: "Delta-4B", Label: "Delta-4B"},
		{Value: "Epsilon-5B", Label: "Epsilon-5B"},
		{Value: "Qwen3-0.6B-Q8_0", Label: "Qwen3-0.6B-Q8_0"},
		{Value: "千问3-0.6B-模型", Label: "千问3-0.6B-模型"},
	}
	query := ""

	tt := renderThemed(func() {
		s.reactiveSection(func() {
			ui.Column().Style(fillMin0, style.Gap(design.TokensOf().Space.Rel.Group), style.Padding(16)).Children(func() {
				searchQueryBox(&query, "Quick Search", 280)
				s.modelSelectField("cjk-model-select", "CJK Model", "", &selected, opts)
			})
		})()
	}, 640, 480)
	defer tt.Close()

	// 1. Paste + Backspace + Escape clear on searchQueryBox
	clickMatchedRole(t, tt, ui.RoleTextField, "Quick Search", false)
	tt.SetClipboard("Qwen3-0.6B")
	if !tt.Command("paste") {
		t.Fatal("paste command not handled by searchQueryBox")
	}
	tt.Frame()
	if query != "Qwen3-0.6B" {
		t.Fatalf("after paste query = %q, want Qwen3-0.6B", query)
	}
	tt.Key(0, ui.KeyBackspace)
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if query != "Qwen3-0." {
		t.Fatalf("after 2 backspaces query = %q, want Qwen3-0.", query)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if query != "" {
		t.Fatalf("after Escape clear query = %q, want empty", query)
	}

	// 2. Chinese CJK IME composition + commit on searchQueryBox
	clickMatchedRole(t, tt, ui.RoleTextField, "Quick Search", false)
	tt.Compose("qianwen", 7)
	tt.Type("千问3-0.6B")
	tt.Frame()
	if query != "千问3-0.6B" {
		t.Fatalf("after CJK commit query = %q, want 千问3-0.6B", query)
	}

	// 3. Paste + CJK + Backspace inside searchable select popover
	rlOpenSelect(t, tt, "CJK Model")
	selSearchLabel := "CJK Model · " + tr("common.select.search_placeholder")
	tt.SetClipboard("Qwen3-0.6B")
	if !tt.Command("paste") {
		t.Fatal("paste command not handled by select search field")
	}
	tt.Frame()
	if got := requireRole(t, tt, ui.RoleTextField, selSearchLabel).Value; got != "Qwen3-0.6B" {
		t.Fatalf("select search after paste = %q, want Qwen3-0.6B", got)
	}
	requireTexts(t, tt, "Qwen3-0.6B-Q8_0")

	// Clear and compose CJK inside select search field
	tt.Command("selectAll")
	tt.Key(0, ui.KeyBackspace)
	tt.Compose("qianwen", 7)
	tt.Type("千问3")
	tt.Frame()
	if got := requireRole(t, tt, ui.RoleTextField, selSearchLabel).Value; got != "千问3" {
		t.Fatalf("select search after CJK = %q, want 千问3", got)
	}
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "千问3-0.6B-模型") {
		t.Fatalf("expected CJK model option after CJK filter, got texts=%v", tt.Texts())
	}
}
