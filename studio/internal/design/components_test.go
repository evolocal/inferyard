package design

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/dots"
)

func TestDotsEngineVariants(t *testing.T) {
	if DotLoaderGrid(12) != 3 || DotLoaderGrid(14) != 5 || DotLoaderGrid(36) != 7 {
		t.Fatalf("unexpected DotLoaderGrid thresholds: 12=%d 14=%d 36=%d", DotLoaderGrid(12), DotLoaderGrid(14), DotLoaderGrid(36))
	}
	if hb := dots.PatternOf(dots.PatternHeartbeat).StaticPhase(); hb <= 0.35 || hb >= 0.65 {
		t.Fatalf("PatternHeartbeat StaticPhase should sit on ECG spike, got %v", hb)
	}
	if ck := dots.PatternOf(dots.PatternCheck).StaticPhase(); ck != 1.0 {
		t.Fatalf("PatternCheck StaticPhase should settle at 1.0, got %v", ck)
	}
	pat := ui.NewSignal(dots.PatternOrbit)
	for _, prefs := range []ui.Preferences{{}, {ReduceMotion: true}, {HighContrast: true}} {
		tt := ui.NewTesterWith(func() {
			ui.Dynamic(func() {
				ui.Row().Style(s.Gap(8)).Children(func() {
					DotLoader(pat.Get(), 14, s.RGB(60, 120, 220), "Loading")
					DotTyping(10, s.RGB(60, 120, 220), "Typing")
					DotEqualizer("eq-test", 15, s.RGB(60, 120, 220), "Running")
					DotStatusMorph("st-morph", dots.PatternCheck, 18, s.RGB(30, 160, 90), "Ready")
					DotProgressRing("ring", 0.65, 24, s.RGB(60, 120, 220), "65 percent")
				})
			})
		}, 280, 80, ui.TesterOptions{Preferences: prefs})
		tt.Frame()
		pat.Set(dots.PatternCheck)
		tt.Advance(200 * time.Millisecond)
		assertCleanReactive(t, tt, true)
	}
}

func TestChartsAndPipelineRail(t *testing.T) {
	grp, st := &ResourceHoverGroupState{}, &ChartState{}
	data := ChartData{
		Labels: []string{"10:00", "10:01", "10:02", "10:03"},
		Series: []ChartSeries{
			{ID: "cpu", Label: "CPU", Values: []float64{22, 48, 35, 64}, Color: s.RGB(50, 120, 220)},
			{ID: "mem", Label: "Memory", Values: []float64{40, 44, 52, 58}, Color: s.RGB(40, 170, 110)},
		},
	}
	rev := ui.NewSignal(0)
	tt := ui.NewTesterWith(func() {
		ui.DynamicOn(rev.Get, func(_ int) {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				ResourceLinePlot(grp, st, data, ResourcePlotOptions{
					ID: "usage", Label: "Resource chart", Height: 140,
					Detail: func(idx int) { ui.Text(data.Labels[idx]) },
				})
				PipelineCard(PipelineCardOptions{
					Key: "pipe-1",
					Steps: []WorkflowStepItem{
						{Label: "Download", Summary: "Fetched weights"},
						{Label: "Load", Summary: "Mapping GPU layers"},
						{Label: "Ready", Summary: "Serving"},
					},
					Current:  1,
					RowLabel: "Startup pipeline",
					Progress: WorkflowProgressInfo{Active: true, Value: 0.45, PercentLabel: "45%"},
					Body:     func(bool) { ui.Text("Active step body") },
				})
			})
		})
	}, 640, 440, ui.TesterOptions{})
	tt.Frame()
	if !tt.HasText("Active step body") {
		t.Fatal("PipelineCard body did not render")
	}
	if err := tt.Focus("Resource chart"); err != nil {
		t.Fatalf("focus chart: %v", err)
	}
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	rev.Set(1)
	tt.Frame()
	assertCleanReactive(t, tt, false)
}

func TestStreamBufferRegistryAndViews(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	buf := NewStreamBuffer("s1", "", true, t0)

	// Wait indicator skips fast responses (<300ms), fades in after 300ms, fades out after first chunk.
	if vis, _, _ := buf.WaitState(t0.Add(150 * time.Millisecond)); vis {
		t.Fatal("wait indicator should stay hidden before 300ms skip")
	}
	if vis, a, _ := buf.WaitState(t0.Add(450 * time.Millisecond)); !vis || a <= 0 {
		t.Fatalf("wait indicator should fade in at 450ms, got vis=%v a=%v", vis, a)
	}
	buf.Sync("Hello ", true, t0.Add(500*time.Millisecond))
	buf.Sync("Hello world", false, t0.Add(560*time.Millisecond))
	if buf.Settled() {
		t.Fatal("buffer should remain animating until chunk fade completes")
	}
	if buf.Advance(t0.Add(900*time.Millisecond), false) || !buf.Settled() {
		t.Fatal("buffer should settle after fade + wait fade-out")
	}
	if !buf.ConsumeCompletionAnnouncement() || buf.ConsumeCompletionAnnouncement() {
		t.Fatal("completion announcement must fire exactly once")
	}

	// Rolling log tail preserves overlap birth times.
	logBuf := NewStreamBuffer("log", "line 1\nline 2\nline 3\n", true, t0)
	logBuf.Sync("line 2\nline 3\nline 4\n", true, t0.Add(100*time.Millisecond))
	if ts, ok := logBuf.BirthForRune(0); !ok || !ts.Equal(t0) {
		t.Fatalf("rolling overlap lost birth time: got (%v, %v), want %v", ts, ok, t0)
	}

	// Headless render of StreamRegistry + StreamText + StreamWaitIndicator across light/dark.
	for _, dark := range []bool{false, true} {
		var reg StreamRegistry
		raw := ui.NewSignal("")
		streaming := ui.NewSignal(true)
		tt := ui.NewTesterWith(func() {
			c := ui.Current()
			c.SetTheme(BasePalette(dark))
			ui.Dynamic(func() {
				b := reg.Sync("msg", raw.Get(), streaming.Get())
				ui.Column().Style(s.Gap(8)).Children(func() {
					StreamWaitIndicator(StreamWaitOptions{Key: "w", Label: "Thinking…", Dark: dark, Buffer: b})
					StreamText(b.VisibleText(), StreamTextOptions{Key: "t", Buffer: b, Dark: dark, Color: TokensOf().Color.FgPrimary})
				})
				reg.FlushFrame()
			})
		}, 480, 160, ui.TesterOptions{})
		tt.Frame()
		tt.Advance(380 * time.Millisecond)
		raw.Set("Streamed response")
		tt.Advance(80 * time.Millisecond)
		streaming.Set(false)
		tt.Advance(300 * time.Millisecond)
		if !tt.HasText("Streamed response") {
			t.Fatalf("dark=%v streamed text missing", dark)
		}
		assertCleanReactive(t, tt, true)
	}
}
