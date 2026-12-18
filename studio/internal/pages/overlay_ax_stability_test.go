package pages

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

func TestPairingStatusStripUpdatesCountdownWithoutRebuildingDialog(t *testing.T) {
	s := readyState("services")
	s.nodes.addOpen = true
	s.nodes.pairing = &remote.PairingSession{
		Code:          "867726",
		FormattedCode: "867-726",
		ExpiresAt:     time.Now().Add(4 * time.Second),
		UnixCommand:   "inferyardd node pair 867-726",
	}

	tt := renderThemed(s.view, 1280, 900)
	settleMotion(tt)

	revBefore := s.revSig().Peek()
	tt.Advance(1500 * time.Millisecond)
	tt.Frame()
	if got := s.revSig().Peek(); got != revBefore {
		t.Fatalf("active pairing countdown tick must not rebuild entire view: rev %d -> %d", revBefore, got)
	}

	// Once the pairing session expires, the timer triggers one view notification to switch to expired state.
	s.nodes.pairing.ExpiresAt = time.Now().Add(-time.Second)
	tt.Advance(1200 * time.Millisecond)
	tt.Frame()
	requireTexts(t, tt, l10n.TR("nodes.pairing.expired"))
}

func TestBusyHoldButtonMinShowDoesNotBumpGlobalDelayedTick(t *testing.T) {
	active := ui.NewSignal(false)
	var globalTick *ui.Signal[uint64]
	tt := renderThemed(func() {
		globalTick = design.DelayedTick()
		ui.DynamicOn(active.Get, func(isActive bool) {
			busyHoldButton(design.ButtonPrimary, "Probe Action", isActive)
		})
	}, 600, 200)

	if globalTick == nil {
		t.Fatal("expected DelayedTick signal")
	}
	baseTick := globalTick.Peek()
	busyLabel := l10n.TRf("common.loading.action_busy", "label", "Probe Action")
	if tt.HasText(busyLabel) {
		t.Fatalf("did not expect busy spinner before active, got %v", tt.Texts())
	}

	// Start active -> spinner appears after LoadingDelay (300ms) without bumping global DelayedTick.
	active.Set(true)
	tt.Frame()
	tt.Advance(design.LoadingDelay + 20*time.Millisecond)
	tt.Frame()
	if !tt.HasText(busyLabel) {
		t.Fatalf("expected spinner %q after LoadingDelay, got %v", busyLabel, tt.Texts())
	}
	if got := globalTick.Peek(); got != baseTick {
		t.Fatalf("busyHoldButton show timer bumped global DelayedTick: %d -> %d", baseTick, got)
	}

	// End active before LoadingMinShow (500ms) -> spinner holds, then clears locally without bumping DelayedTick.
	tt.Advance(200 * time.Millisecond)
	active.Set(false)
	tt.Frame()
	if !tt.HasText(busyLabel) {
		t.Fatalf("expected spinner %q to hold during LoadingMinShow, got %v", busyLabel, tt.Texts())
	}
	tt.Advance(design.LoadingMinShow)
	tt.Frame()
	if tt.HasText(busyLabel) {
		t.Fatalf("expected spinner %q cleared after LoadingMinShow, got %v", busyLabel, tt.Texts())
	}
	if got := globalTick.Peek(); got != baseTick {
		t.Fatalf("busyHoldButton min-show timer bumped global DelayedTick: %d -> %d", baseTick, got)
	}
}

func TestHostedDrawerPreservesHeaderAcrossBodyRebuilds(t *testing.T) {
	open := ui.NewSignal(true)
	bodyRev := ui.NewSignal(0)
	title := ui.NewSignal("Usage Examples")
	headerBuilds := 0
	bodyBuilds := 0

	tt := renderThemed(func() {
		ui.Column().Children(func() {
			ui.DynamicOn(func() int { return bodyRev.Get() }, func(n int) {
				curTitle := title.Get()
				design.DrawerFrame(open, design.DrawerFrameOptions{
					Label:     curTitle,
					Width:     480,
					HeaderKey: curTitle,
					Header: func(requestClose func()) {
						headerBuilds++
						design.Button("Close Drawer", design.ButtonGhost).OnClick(requestClose)
					},
				}, func(_ ui.Element) {
					bodyBuilds++
					ui.Textf("body-%d", n)
				})
			})
			design.OverlayHost()
		})
	}, 1000, 700)

	if headerBuilds != 1 || bodyBuilds != 1 {
		t.Fatalf("initial builds: header=%d body=%d, want 1/1", headerBuilds, bodyBuilds)
	}

	// Background body rebuilds with unchanged HeaderKey must NOT rebuild header.
	bodyRev.Set(1)
	tt.Frame()
	bodyRev.Set(2)
	tt.Frame()
	if headerBuilds != 1 {
		t.Fatalf("header rebuilt on unchanged HeaderKey: headerBuilds=%d, want 1", headerBuilds)
	}
	if bodyBuilds != 3 || !tt.HasText("body-2") {
		t.Fatalf("expected body to update on bodyRev: bodyBuilds=%d texts=%v", bodyBuilds, tt.Texts())
	}

	// Changing HeaderKey rebuilds the header cleanly.
	title.Set("Updated Title")
	bodyRev.Set(3)
	tt.Frame()
	if headerBuilds != 2 {
		t.Fatalf("expected header rebuild after HeaderKey change: headerBuilds=%d, want 2", headerBuilds)
	}

	// Clicking the stable header close button still closes the drawer.
	click(t, tt, "Close Drawer")
	tt.Frame()
	if open.Peek() {
		t.Fatal("expected stable header close button to dismiss drawer")
	}
}
