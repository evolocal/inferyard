package pages

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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
	// while still remaining visible in the AX tree for assistive technology.
	s.enqueueStatusToast("工作区已更新，已同步新的模型目录")
	settleFrames(tt)
	requireTexts(t, tt, "工作区已更新，已同步新的模型目录")
	if tree := tt.Access(); tree == nil {
		t.Fatal("expected non-nil AX tree")
	} else {
		foundStatus := false
		for _, n := range tree.Nodes {
			if n.Label == "工作区已更新，已同步新的模型目录" {
				foundStatus = true
				break
			}
		}
		if !foundStatus {
			t.Fatal("expected passive status toast to remain exposed in AX tree")
		}
	}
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
