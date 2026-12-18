package pages

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

func findAXNodeID(t *testing.T, tt *ui.Tester, label string) uint64 {
	t.Helper()
	tree := tt.Access()
	if tree == nil {
		t.Fatalf("nil AX tree while looking for %q", label)
	}
	for _, n := range tree.Nodes {
		if n.Label == label {
			return n.ID
		}
	}
	t.Fatalf("missing AX node labeled %q", label)
	return 0
}

func TestPairingStatusStripUpdatesCountdownWithoutRebuildingDialog(t *testing.T) {
	s := readyState("services")
	s.nodes.addOpen = true
	s.nodes.pairing = &remote.PairingSession{
		Code:          "867726",
		FormattedCode: "867-726",
		ExpiresAt:     time.Now().Add(4 * time.Second),
		UnixCommand:   "inferyardd node pair 867-726",
	}

	var hub *windowSignalHub
	tt := renderThemed(func() {
		hub = activeWindowHub()
		s.view()
	}, 1280, 900)
	settleMotion(tt)

	if hub == nil {
		t.Fatal("expected active window hub")
	}
	segLabel := l10n.TR("nodes.pairing.mode_install")
	segIDBefore := findAXNodeID(t, tt, segLabel)
	hubRevBefore := hub.rev.Peek()
	uiRevBefore := s.revSig().Peek()

	tt.Advance(1500 * time.Millisecond)
	tt.Frame()
	if got := hub.rev.Peek(); got != hubRevBefore {
		t.Fatalf("active pairing countdown tick must not bump hub.rev: %d -> %d", hubRevBefore, got)
	}
	if got := s.revSig().Peek(); got != uiRevBefore {
		t.Fatalf("active pairing countdown tick must not bump uiRev: %d -> %d", uiRevBefore, got)
	}
	if segIDAfter := findAXNodeID(t, tt, segLabel); segIDAfter != segIDBefore {
		t.Fatalf("pairing segment AX ID changed across countdown tick: %d -> %d", segIDBefore, segIDAfter)
	}

	// Once the pairing session expires, the timer triggers one notification to switch to expired state.
	s.nodes.pairing.ExpiresAt = time.Now().Add(-time.Second)
	tt.Advance(1200 * time.Millisecond)
	tt.Frame()
	requireTexts(t, tt, l10n.TR("nodes.pairing.expired"))
}

func TestBusyHoldButtonMinShowAndRapidRetryDoNotBumpGlobalDelayedTick(t *testing.T) {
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

	// 1. Start active -> spinner appears after LoadingDelay (300ms) without bumping global DelayedTick.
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

	// 2. End active before LoadingMinShow (500ms) -> spinner holds, then clears locally without bumping DelayedTick.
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

	// 3. Rapid retry while spinner is still holding during LoadingMinShow must NOT restart shownAt.
	active.Set(true)
	tt.Frame()
	tt.Advance(350 * time.Millisecond) // spinner shown at 300ms (shownFor=50ms)
	active.Set(false)
	tt.Frame()
	tt.Advance(250 * time.Millisecond) // still holding (shownFor=300ms < 500ms)
	if !tt.HasText(busyLabel) {
		t.Fatalf("expected spinner still holding before rapid retry, got %v", tt.Texts())
	}
	active.Set(true)
	tt.Frame()
	tt.Advance(340 * time.Millisecond) // continuous display now 640ms > 500ms
	active.Set(false)
	tt.Frame()
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
	if tt.HasText(busyLabel) {
		t.Fatalf("rapid retry must not restart 500ms LoadingMinShow after continuous >500ms display, got %v", tt.Texts())
	}
	if got := globalTick.Peek(); got != baseTick {
		t.Fatalf("rapid retry bumped global DelayedTick: %d -> %d", baseTick, got)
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
			design.OverlayHost()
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
		})
	}, 1000, 700)

	if headerBuilds != 1 || bodyBuilds != 1 {
		t.Fatalf("initial builds: header=%d body=%d, want 1/1", headerBuilds, bodyBuilds)
	}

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

	title.Set("Updated Title")
	bodyRev.Set(3)
	tt.Frame()
	if headerBuilds != 2 {
		t.Fatalf("expected header rebuild after HeaderKey change: headerBuilds=%d, want 2", headerBuilds)
	}

	click(t, tt, "Close Drawer")
	tt.Frame()
	if open.Peek() {
		t.Fatal("expected stable header close button to dismiss drawer")
	}
}

func TestFullShellServiceUsageDrawerCloseButtonAXIDStableAcrossMemoryEvents(t *testing.T) {
	s := readyState("services")
	s.managedServices = []core.EngineState{
		{ServiceID: "svc-1", State: "running", ModelName: "SmolLM2", Family: "llama-cpp", Endpoint: "http://127.0.0.1:18080", RuntimeMemoryGB: ptr(0.25)},
	}

	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("Studio"))
	tt := ui.NewTester(func() {
		c := ui.Current()
		s.updateWindow = func(f func()) { c.Post(f) }
		view()
	}, 1280, 900)
	defer tt.Close()
	tt.Frame()
	tt.Advance(time.Second)

	// Open the usage drawer after the shell has mounted (matching real user click flow).
	s.updateView(func() {
		s.openServiceUsageDrawer("http://127.0.0.1:18080", "SmolLM2", "llama.cpp")
	})
	tt.Frame()
	tt.Advance(time.Second)

	closeLabel := l10n.TRf("common.drawer.close_title", "title", l10n.TR("common.usage_examples"))
	initialID := findAXNodeID(t, tt, closeLabel)

	for i, memGB := range []float64{0.31, 0.36} {
		payload, err := json.Marshal(map[string]any{
			"services": []core.EngineState{
				{ServiceID: "svc-1", State: "running", ModelName: "SmolLM2", Family: "llama-cpp", Endpoint: "http://127.0.0.1:18080", RuntimeMemoryGB: ptr(memGB)},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		s.updateView(func() {
			s.ingestCoreEvent(core.Event{ID: uint64(i + 1), Type: "services.memory", Data: payload})
		})
		tt.Frame()
		tt.Advance(50 * time.Millisecond)
		if gotID := findAXNodeID(t, tt, closeLabel); gotID != initialID {
			t.Fatalf("services.memory event %d replaced drawer close button %q AX ID: %d -> %d", i+1, closeLabel, initialID, gotID)
		}
	}

	// Real appearance changes must still trigger a header refresh so themed chrome updates.
	s.updateView(func() {
		s.themeMode = core.ThemeDark
	})
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	darkID := findAXNodeID(t, tt, closeLabel)
	if darkID == initialID {
		t.Fatalf("switching theme to dark should refresh drawer header chrome (AX ID stayed %d)", darkID)
	}

	// Clicking the close button dismisses the drawer cleanly.
	click(t, tt, closeLabel)
	tt.Frame()
	if s.serviceUsage.open {
		t.Fatal("expected stable drawer close button to dismiss serviceUsageDrawer")
	}
}
