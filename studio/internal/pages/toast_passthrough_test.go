package pages

import (
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
)

func TestPassiveToastPassesClicksThroughWhileInteractiveRemainsClickable(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("overview")
	underClicks := 0
	undone := false
	viewed := false

	tt := renderThemed(func() {
		s.flushToasts()
		studioToasts()
		// Position an interactive control directly beneath the top-center toast viewport.
		ui.Column().Style(
			style.Width(style.Fill),
			style.Height(style.Fill),
			style.Align(style.Center),
			style.Justify(style.Start),
			style.Padding(12, 0, 0, 0),
		).Children(func() {
			ui.Button("Underlying Control").Style(style.Width(220), style.Height(36)).OnClick(func() {
				underClicks++
			})
		})
	}, 900, 300)
	defer tt.Close()
	settleFrames(tt)

	// 1. Passive status toast must not intercept clicks meant for controls underneath,
	// while still remaining exposed as RoleStatus in the AX tree for assistive technology.
	s.enqueueStatusToast("工作区已更新，已同步新的模型目录")
	settleFrames(tt)
	requireTexts(t, tt, "工作区已更新，已同步新的模型目录")
	requireRole(t, tt, ui.RoleStatus, "工作区已更新，已同步新的模型目录")
	click(t, tt, "Underlying Control")
	tt.Frame()
	if underClicks != 1 {
		t.Fatalf("expected click to pass through passive status toast, got underClicks=%d", underClicks)
	}

	// 2. Passive progress toast must also be click-through, then become interactive when resolved with an action.
	s.enqueueProgressToast("prog-pass", "正在生成报告…")
	settleFrames(tt)
	click(t, tt, "Underlying Control")
	tt.Frame()
	if underClicks != 2 {
		t.Fatalf("expected click to pass through passive progress toast, got underClicks=%d", underClicks)
	}
	s.resolveProgressToast("prog-pass", "报告已生成", "查看报告", func() { viewed = true })
	settleFrames(tt)
	overlayClickSettle(t, tt, "查看报告")
	if !viewed {
		t.Fatal("expected interactive resolved progress toast action to remain clickable")
	}

	// 3. Interactive action toast stays clickable, and once it transitions to passive restored status,
	// pointer clicks pass through to underlying controls again.
	s.enqueueActionToast("undo-pass", "已删除预设", "撤销", "已恢复预设", 6*time.Second, func() { undone = true })
	settleFrames(tt)
	overlayClickSettle(t, tt, "撤销")
	if !undone {
		t.Fatal("expected Undo action button on interactive toast to remain clickable")
	}
	requireTexts(t, tt, "已恢复预设")
	click(t, tt, "Underlying Control")
	tt.Frame()
	if underClicks != 3 {
		t.Fatalf("expected click to pass through after action toast transitioned to passive status, got underClicks=%d", underClicks)
	}

	// 4. Dismissing an interactive toast via its close button restores pass-through immediately.
	s.enqueueActionToast("undo-dismiss", "已归档条目", "撤销", "", 6*time.Second, func() {})
	settleFrames(tt)
	overlayClickSettle(t, tt, l10n.TR("common.toast.dismiss"))
	requireNoTexts(t, tt, "已归档条目")
	click(t, tt, "Underlying Control")
	tt.Frame()
	if underClicks != 4 {
		t.Fatalf("expected click to pass through after dismissing interactive toast, got underClicks=%d", underClicks)
	}
}

func TestInteractiveToastStaysClickableAcrossReactiveRebuilds(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("overview")
	undone := false
	underClicks := 0
	tt := reactiveTester(s, func() {
		s.flushToasts()
		studioToasts()
		ui.Column().Style(
			style.Width(style.Fill), style.Height(style.Fill),
			style.Align(style.Center), style.Justify(style.Start),
			style.Padding(12, 0, 0, 0),
		).Children(func() {
			ui.Button("Underlying After Rebuild").Style(style.Width(220), style.Height(36)).OnClick(func() {
				underClicks++
			})
		})
	})
	defer tt.Close()
	settleFrames(tt)

	s.enqueueActionToast("undo-rebuild", "已移除引擎", "撤销", "已恢复引擎", 6*time.Second, func() { undone = true })
	s.notify()
	settleFrames(tt)

	// Trigger another reactive rebuild (re-invoking studioToasts) while the interactive toast is live.
	s.notify()
	settleFrames(tt)

	overlayClickSettle(t, tt, "撤销")
	if !undone {
		t.Fatal("expected interactive Undo toast to remain clickable after reactive rebuild")
	}
	requireTexts(t, tt, "已恢复引擎")
	click(t, tt, "Underlying After Rebuild")
	tt.Frame()
	if underClicks != 1 {
		t.Fatalf("expected underlying button clickable after transition to passive restored toast, got %d", underClicks)
	}
}

func TestHoveredUndoWithSyncNotifyAutoDismissesRestoredToast(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("overview")
	undone := false
	tt := reactiveTester(s, func() {
		s.flushToasts()
		studioToasts()
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
	})
	defer tt.Close()
	settleFrames(tt)

	s.enqueueActionToast("undo-hover-notify", "已移除引擎注册", "撤销", "已恢复引擎注册", 6*time.Second, func() {
		undone = true
		s.notify()
	})
	s.notify()
	settleFrames(tt)
	requireTexts(t, tt, "已移除引擎注册", "撤销")

	// Hover the Undo button (pausing toaster.hover), click it while OnAction triggers s.notify(),
	// then move the pointer away and advance past the restored passive status toast timeout.
	undoRect := requireFind(t, tt, "撤销")
	tt.MoveTo(undoRect.Center())
	tt.Frame()
	tt.ClickAt(undoRect.Center())
	settleFrames(tt)
	if !undone {
		t.Fatal("expected Undo callback to run")
	}
	requireTexts(t, tt, "已恢复引擎注册")

	tt.MoveTo(ui.Point{X: 10, Y: 280})
	tt.Frame()
	tt.Advance(3 * time.Second)
	settleFrames(tt)
	requireNoTexts(t, tt, "已恢复引擎注册")
}

func TestFullShellToastTracksStudioThemeAndDarkSwitch(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("overview")
	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
	tt := ui.NewTester(func() {
		c := ui.Current()
		s.updateWindow = func(f func()) { c.Post(f) }
		view()
	}, 1280, 900)
	defer tt.Close()
	settleFrames(tt)

	rgbAt := func(x, y int) color.RGBA {
		return color.RGBAModel.Convert(tt.Image().At(x, y)).(color.RGBA)
	}
	nearColor := func(got color.RGBA, wantR, wantG, wantB uint8) bool {
		diff := func(a, b uint8) int {
			if a > b {
				return int(a - b)
			}
			return int(b - a)
		}
		return diff(got.R, wantR) <= 4 && diff(got.G, wantG) <= 4 && diff(got.B, wantB) <= 4
	}

	s.updateView(func() { s.enqueueProgressToast("prog-theme", "正在生成报告…") })
	settleFrames(tt)
	info := requireRole(t, tt, ui.RoleStatus, "正在生成报告…")
	borderX := int(info.Bounds.X + info.Bounds.W/2)
	borderY := int(info.Bounds.Y)
	fillY := int(info.Bounds.Y + 4)

	// Light mode uses Studio palette border (#DCE1EA), not MyGo default (#D9D9DE), and white elevated fill (#FFFFFF).
	if got := rgbAt(borderX, borderY); !nearColor(got, 0xDC, 0xE1, 0xEA) {
		t.Fatalf("light toast border = #%02X%02X%02X, want Studio #DCE1EA", got.R, got.G, got.B)
	}
	if got := rgbAt(borderX, fillY); !nearColor(got, 0xFF, 0xFF, 0xFF) {
		t.Fatalf("light toast fill = #%02X%02X%02X, want Studio #FFFFFF", got.R, got.G, got.B)
	}

	// Switching system appearance to dark updates the ALREADY-VISIBLE progress toast to Studio dark surface (#242934) and border (#343B49).
	tt.SetDark(true)
	settleFrames(tt)
	if got := rgbAt(borderX, fillY); !nearColor(got, 0x24, 0x29, 0x34) {
		t.Fatalf("dark live toast fill = #%02X%02X%02X, want Studio #242934", got.R, got.G, got.B)
	}
	if got := rgbAt(borderX, borderY); !nearColor(got, 0x34, 0x3B, 0x49) {
		t.Fatalf("dark live toast border = #%02X%02X%02X, want Studio #343B49", got.R, got.G, got.B)
	}

	// A fresh dark-mode toast also uses Studio dark border (#343B49) and fill (#242934).
	s.updateView(func() { s.enqueueStatusToast("深色模式新提示") })
	settleFrames(tt)
	darkInfo := requireRole(t, tt, ui.RoleStatus, "深色模式新提示")
	dx, dy := int(darkInfo.Bounds.X+darkInfo.Bounds.W/2), int(darkInfo.Bounds.Y)
	if got := rgbAt(dx, dy); !nearColor(got, 0x34, 0x3B, 0x49) {
		t.Fatalf("new dark toast border = #%02X%02X%02X, want Studio #343B49", got.R, got.G, got.B)
	}
	if got := rgbAt(dx, dy+4); !nearColor(got, 0x24, 0x29, 0x34) {
		t.Fatalf("new dark toast fill = #%02X%02X%02X, want Studio #242934", got.R, got.G, got.B)
	}
}
