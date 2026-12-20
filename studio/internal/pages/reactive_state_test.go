package pages

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
)

func reactiveTester(s *viewState, fn func()) *ui.Tester {
	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		s.updateWindow = func(f func()) { c.Post(f) }
		ui.Themed(studioTheme).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			design.OverlayHost()
			s.reactiveSection(fn)()
		})
	}, 680, 480, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	return tt
}

func TestReactiveSectionDefersAsyncUpdateDuringPointerPress(t *testing.T) {
	for _, hold := range []time.Duration{100 * time.Millisecond, 350 * time.Millisecond} {
		for _, refresh := range []bool{false, true} {
			s := readyState("overview")
			tt := reactiveTester(s, s.sidebarSettingsIcon)

			btn, ok := tt.Find(tr("nav.settings"))
			if !ok {
				tt.Close()
				t.Fatal("expected settings button to be laid out")
			}
			center := btn.Center()
			tt.Press(center, 0)
			if refresh {
				s.updateView(func() { s.refreshing = true })
			}
			tt.Frame()
			tt.Advance(hold)
			tt.Frame()
			tt.Release(center)
			tt.Frame()

			if s.selected != "settings" {
				tt.Close()
				t.Fatalf("hold=%v refresh=%t: expected click to select settings, got %q", hold, refresh, s.selected)
			}
			tt.Close()
		}
	}
}

func TestReactiveSectionFlushesDeferredAsyncUpdateWhenPressEndsWithoutClick(t *testing.T) {
	s := readyState("reports")
	bgStatus := "before"

	tt := ui.NewTester(s.reactiveSection(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
			ui.Text(bgStatus)
			ui.Box().Style(style.Width(160), style.Height(36))
		})
	}), 400, 200)
	defer tt.Close()

	s.updateWindow = func(fn func()) { fn() }
	tt.Frame()

	// Press empty area (no OnClick fires on release).
	tt.Press(ui.Point{X: 300, Y: 150}, 0)
	s.updateView(func() {
		bgStatus = "flushed-after-release"
	})
	tt.Frame()
	if tt.HasText("flushed-after-release") {
		t.Fatal("expected async update to stay deferred while pointer is held")
	}
	tt.Release(ui.Point{X: 300, Y: 150})
	tt.Frame()

	if !tt.HasText("flushed-after-release") {
		t.Fatalf("expected deferred background update to flush immediately on release, texts=%v", tt.Texts())
	}
}

func TestSelectPopupSurvivesBackgroundRefresh(t *testing.T) {
	s := readyState("services")
	opts := standaloneContextOptions(core.ModelAsset{})
	value := opts[0].Value
	tt := reactiveTester(s, func() {
		selectFieldStableHint(tr("common.context_length"), "", &value, opts)
	})
	defer tt.Close()

	if err := tt.Click(opts[0].Label); err != nil {
		t.Fatalf("open select: %v", err)
	}
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	if !tt.HasText(opts[1].Label) {
		t.Fatalf("expected option %q in open popup, texts=%v", opts[1].Label, tt.Texts())
	}

	s.updateView(func() { s.refreshing = true })
	tt.Frame()
	if !tt.HasText(opts[1].Label) {
		t.Fatalf("expected open popup to survive background refresh, texts=%v", tt.Texts())
	}
	if err := tt.Click(opts[1].Label); err != nil {
		t.Fatalf("select option after refresh: %v", err)
	}
	if value != opts[1].Value {
		t.Fatalf("selected=%q want=%q", value, opts[1].Value)
	}
}

func TestChatStreamingDoesNotInterruptClickOrModelPicker(t *testing.T) {
	for _, openMenu := range []bool{false, true} {
		s := readyState("chat")
		s.chat.selectedTargetID = "a"
		targets := []chatTarget{{ID: "a", ModelName: "Model-A"}, {ID: "b", ModelName: "Model-B"}}
		tt := ui.NewTesterWith(func() {
			ui.Themed(studioTheme).Children(func() {
				s.reactiveSection(func() {
					if openMenu {
						s.renderChatHeaderModelPicker(targets, &targets[0])
					} else {
						s.sidebarSettingsIcon()
					}
				})()
				s.reactiveSection(func() {
					s.renderChatAssistantMessage(&core.ChatMessage{ID: "stream-msg", Role: "assistant", Status: core.ChatStatusStreaming}, true, new(ui.Element))
					s.streams.FlushFrame()
				})()
			})
		}, 680, 480, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		tt.Frame()

		if openMenu {
			if err := tt.Click(tr("chat.target.label")); err != nil {
				tt.Close()
				t.Fatalf("open chat model picker: %v", err)
			}
			tt.Frame()
			if !tt.HasText("Model-B") {
				tt.Close()
				t.Fatalf("expected Model-B in open picker, texts=%v", tt.Texts())
			}
		} else {
			r, ok := tt.Find(tr("nav.settings"))
			if !ok {
				tt.Close()
				t.Fatal("expected settings button")
			}
			tt.Press(r.Center(), 0)
		}

		for range 22 {
			tt.Advance(16 * time.Millisecond)
			tt.Frame()
		}

		if openMenu {
			if !tt.HasText("Model-B") {
				tt.Close()
				t.Fatalf("expected chat model picker to stay open across stream ticks, texts=%v", tt.Texts())
			}
		} else {
			r, ok := tt.Find(tr("nav.settings"))
			if !ok {
				tt.Close()
				t.Fatal("expected settings button after stream ticks")
			}
			tt.Release(r.Center())
			tt.Frame()
			if s.selected != "settings" {
				tt.Close()
				t.Fatalf("expected held settings click to succeed across stream ticks, got %q", s.selected)
			}
		}
		tt.Close()
	}
}

func TestShellSidebarCollapseKeepsDetailBackButtonVisible(t *testing.T) {
	s := readyState("benchmarks")
	s.detailID = "example"
	backLabel, _ := s.activeBackAction()
	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
	tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{})
	defer tt.Close()
	tt.Frame()
	tt.Advance(time.Second)

	if _, ok := tt.Find(backLabel); !ok {
		t.Fatalf("expected initial back button %q with expanded sidebar", backLabel)
	}
	toggleLabel := tr("common.shell.toggle_sidebar")
	if err := tt.Click(toggleLabel); err != nil {
		if err = tt.Click("Toggle sidebar"); err != nil {
			t.Fatalf("toggle sidebar collapse: %v", err)
		}
	}
	tt.Advance(time.Second)
	tt.Frame()
	if s.shell.LeftExpanded() {
		t.Fatal("expected sidebar to collapse after toggle click")
	}
	if _, ok := tt.Find(backLabel); !ok {
		t.Fatalf("expected back button %q to remain visible when sidebar collapses without manual notify", backLabel)
	}

	if err := tt.Click(toggleLabel); err != nil {
		if err = tt.Click("Toggle sidebar"); err != nil {
			t.Fatalf("toggle sidebar expand: %v", err)
		}
	}
	tt.Advance(time.Second)
	tt.Frame()
	if !s.shell.LeftExpanded() {
		t.Fatal("expected sidebar to re-expand after second toggle click")
	}
	if _, ok := tt.Find(backLabel); !ok {
		t.Fatalf("expected back button %q to remain visible after re-expanding sidebar", backLabel)
	}
}

func TestWindowStateSurvivesRepeatedRefreshes(t *testing.T) {
	t.Run("fold_stays_open", func(t *testing.T) {
		s := readyState("services")
		label := tr("services.params.advanced_fold")
		tt := reactiveTester(s, func() {
			host := ui.Column()
			design.BeginViewSwapKeyed("test.services", "services", 2, false)
			host.Children(func() {
				design.FoldKeyed("service-params-advanced", label, func() { ui.Text("check-panel") })
			})
		})
		defer tt.Close()

		if err := tt.Click(label); err != nil {
			t.Fatalf("open fold: %v", err)
		}
		tt.Advance(400 * time.Millisecond)
		if !tt.HasText("check-panel") {
			t.Fatal("expected fold panel to open")
		}
		for i := 1; i <= 520; i++ {
			s.updateView(func() { s.refreshing = !s.refreshing })
			tt.Frame()
			if !tt.HasText("check-panel") {
				t.Fatalf("fold unexpectedly closed on refresh %d", i)
			}
		}
	})

	t.Run("detail_loading_skeleton_after_520_refreshes", func(t *testing.T) {
		s := readyState("services")
		tt := reactiveTester(s, s.contentView)
		defer tt.Close()

		for range 520 {
			s.updateView(func() { s.refreshing = !s.refreshing })
			tt.Frame()
		}
		s.updateView(func() {
			s.selected = "benchmarks"
			s.detailID = "example"
			s.refreshing = false
		})
		tt.Frame()
		tt.Advance(time.Second)
		tt.Frame()
		if want := tr("common.loading.task_summary_title"); !tt.HasText(want) {
			t.Fatalf("expected detail loading skeleton %q after 520 refreshes, texts=%v", want, tt.Texts())
		}
	})
}

func TestCopyToClipboardFlushesToastWithoutManualNotify(t *testing.T) {
	s := readyState("settings")
	tt := reactiveTester(s, func() {
		s.flushToasts()
		studioToasts()
		ui.Button("Copy Info").Style(style.Width(140), style.Height(36)).OnClick(func() {
			s.copyToClipboard("v1.0.0", "Copied version info", "Copy failed", nil)
		})
	})
	defer tt.Close()

	if err := tt.Click("Copy Info"); err != nil {
		t.Fatalf("expected Copy Info button to be clickable: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !tt.HasText("Copied version info") {
		t.Fatalf("expected toast text after async clipboard write without manual bump, texts=%v", tt.Texts())
	}
}

func TestSpotlightCompactSizeColumnFitsThreeDigitMiB(t *testing.T) {
	var colW, sample400, sample100 float32
	tt := renderThemed(func() {
		t := design.TokensOf()
		colW = spotlightCompactSizeColWidth(t)
		sample400 = cachedMeasureTextWidth("400.54 MiB", t.Type.Caption, 400, true)
		sample100 = cachedMeasureTextWidth("100.57 MiB", t.Type.Caption, 400, true)
	}, 400, 120)
	defer tt.Close()
	tt.Frame()

	if colW < sample400 || colW < sample100 {
		t.Fatalf("expected spotlight size column width (%.2f) >= 400.54 MiB (%.2f) and 100.57 MiB (%.2f)", colW, sample400, sample100)
	}
}
