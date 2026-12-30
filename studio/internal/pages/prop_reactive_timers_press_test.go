package pages

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"pgregory.net/rapid"
)

func TestPropWindowSignalHubPressHoldAndAsyncFrameRaceFree(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nGoroutines := rapid.IntRange(2, 6).Draw(rt, "nGoroutines")
		opsPerWorker := rapid.IntRange(8, 32).Draw(rt, "opsPerWorker")

		s := readyState("overview")
		var synced atomic.Int64
		var dummy int
		hub := &windowSignalHub{
			rev: ui.NewSignal(uint64(0)),
			entries: map[any]*boundSignalEntry{
				&dummy: {sync: func() { synced.Add(1) }},
			},
		}
		s.attachWindowHub(hub)

		var uiHub *windowSignalHub
		var btnEl ui.Element
		tt := renderThemed(func() {
			c := ui.Current()
			uiHub = activeWindowHub()
			uiHub.installPressGuard(c)
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				btnEl = ui.Button("PressMe").Style(style.Width(100), style.Height(40))
				guardElementPress(btnEl)
			})
		}, 240, 120)
		defer tt.Close()
		tt.Frame()
		tt.Frame()
		btnRect, ok := tt.Find("PressMe")
		if !ok {
			rt.Fatalf("missing PressMe button")
		}
		btnPt, bgPt := btnRect.Center(), ui.Point{X: 200, Y: 100}
		for _, op := range rapid.SliceOfN(rapid.IntRange(0, 4), 1, 18).Draw(rt, "seqOps") {
			switch op {
			case 0:
				tt.Press(bgPt, 0)
				if !uiHub.isPressHeld() {
					rt.Fatalf("root pointer down did not set pressHeld")
				}
			case 1:
				tt.Release(bgPt)
				tt.Frame()
			case 2:
				tt.Press(btnPt, 0)
				if !uiHub.isPressHeld() {
					rt.Fatalf("element press did not set pressHeld")
				}
			case 3:
				tt.Release(btnPt)
				tt.Frame()
			case 4:
				uiHub.clearPressHold()
				if uiHub.isPressHeld() {
					rt.Fatalf("clearPressHold left pressHeld=true")
				}
			}
			uiHub.mu.Lock()
			elCount, held, wantHeld := uiHub.elPressCount, uiHub.pressHeld, uiHub.elPressCount > 0 || uiHub.rootPressHeld
			uiHub.mu.Unlock()
			if elCount < 0 || held != wantHeld {
				rt.Fatalf("press invariant broken: el=%d held=%v want=%v", elCount, held, wantHeld)
			}
		}

		tt.Press(bgPt, 0)
		uiHub.clearPressHold()
		tt.Release(bgPt)
		tt.Press(bgPt, 0)
		tt.Frame()
		if !uiHub.isPressHeld() {
			rt.Fatalf("stale root press release cleared newer press generation")
		}
		uiHub.clearPressHold()

		nBegins := rapid.IntRange(1, 6).Draw(rt, "nBegins")
		hub.clearPressHold()
		hub.consumeAsyncFrame()
		trueCount := 0
		for range nBegins {
			if hub.beginAsyncFrame() {
				trueCount++
			}
		}
		if trueCount != 1 {
			rt.Fatalf("beginAsyncFrame returned true %d times before consume, want 1", trueCount)
		}
		if !hub.consumeAsyncFrame() {
			rt.Fatalf("expected consumeAsyncFrame to report pending")
		}
		if !hub.beginAsyncFrame() {
			rt.Fatalf("expected beginAsyncFrame true after consumeAsyncFrame")
		}
		hub.consumeAsyncFrame()

		runBG := func(workerOps []int) {
			for _, op := range workerOps {
				switch op {
				case 0:
					_ = hub.isPressHeld()
				case 1:
					_ = hub.deferIfPressHeld()
				case 2:
					if hub.beginAsyncFrame() {
						_ = hub.consumeAsyncFrame()
					}
				case 3:
					s.notifyAsync()
				case 4:
					hub.clearAsyncFramePending()
				}
			}
		}
		revBefore := hub.rev.Peek()
		var wg sync.WaitGroup
		for w := range nGoroutines {
			ops := rapid.SliceOfN(rapid.IntRange(0, 4), opsPerWorker, opsPerWorker).Draw(rt, fmt.Sprintf("bg_ops_%d", w))
			wg.Add(1)
			go func(workerOps []int) { defer wg.Done(); runBG(workerOps) }(ops)
		}
		wg.Wait()
		if synced.Load() != 0 {
			rt.Fatalf("notifyAsync with nil context invoked hub.entries sync %d times", synced.Load())
		}
		if hub.rev.Peek() != revBefore {
			rt.Fatalf("off-thread notifyAsync bumped hub.rev: %d -> %d", revBefore, hub.rev.Peek())
		}

		uiOps := rapid.SliceOfN(rapid.IntRange(0, 4), opsPerWorker, opsPerWorker).Draw(rt, "ui_ops")
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, op := range uiOps {
				switch op {
				case 0:
					hub.withLock(func() { hub.rootPressGen++; hub.rootPressHeld, hub.pressHeld = true, true })
				case 1:
					hub.withLock(func() { hub.elPressCount++; hub.pressHeld = true })
				case 2:
					hub.withLock(func() { hub.elPressCount = max(0, hub.elPressCount-1); hub.pressHeld = hub.elPressCount > 0 || hub.rootPressHeld })
				case 3:
					hub.withLock(func() { hub.rootPressHeld = false; hub.pressHeld = hub.elPressCount > 0 })
				case 4:
					hub.clearPressHold()
				}
			}
		}()
		for w := range nGoroutines - 1 {
			ops := rapid.SliceOfN(rapid.IntRange(0, 3), opsPerWorker, opsPerWorker).Draw(rt, fmt.Sprintf("conc_bg_%d", w))
			wg.Add(1)
			go func(workerOps []int) { defer wg.Done(); runBG(workerOps) }(ops)
		}
		wg.Wait()
		hub.mu.Lock()
		elFinal := hub.elPressCount
		heldFinal := hub.pressHeld
		wantHeldFinal := hub.elPressCount > 0 || hub.rootPressHeld
		hub.mu.Unlock()
		if elFinal < 0 || heldFinal != wantHeldFinal {
			rt.Fatalf("post-concurrency hub invariant violated: el=%d held=%v want=%v", elFinal, heldFinal, wantHeldFinal)
		}
	})
}

type bindSignalMachine struct {
	s           *viewState
	tt          *ui.Tester
	hub         *windowSignalHub
	field       int
	nextUIVal   int
	sig         *ui.Signal[int]
	onChangeCnt int
	modelVal    int
	pressHeld   bool
	pending     bool
}

func (m *bindSignalMachine) init(rt *rapid.T) {
	m.field = rapid.IntRange(-50, 50).Draw(rt, "initVal")
	m.modelVal = m.field
	m.s = readyState("overview")
	m.tt = renderThemed(func() {
		c := ui.Current()
		m.hub = activeWindowHub()
		m.hub.installPressGuard(c)
		m.s.attachWindowHub(m.hub)
		m.sig = bindSignal(&m.field, false, func(int) {
			m.onChangeCnt++
		})
		ui.Button("SetUI").Style(style.Width(60), style.Height(24)).OnClick(func() {
			m.sig.Set(m.nextUIVal)
			m.hub.syncAll()
		})
	}, 240, 120)
	m.tt.Frame()
	m.tt.Frame()
}

func (m *bindSignalMachine) UISet(rt *rapid.T) {
	v := rapid.IntRange(-50, 50).Draw(rt, "uiVal")
	if v == m.sig.Peek() {
		v++
	}
	beforeCnt := m.onChangeCnt
	m.nextUIVal = v
	if m.pressHeld {
		m.sig.Set(v)
		m.hub.syncAll()
	} else if err := m.tt.Click("SetUI"); err != nil {
		rt.Fatalf("click SetUI failed: %v", err)
	}
	if m.field != v {
		rt.Fatalf("syncAll clobbered pending UI write: field=%d want=%d", m.field, v)
	}
	m.tt.Frame()
	if m.field != v || m.sig.Peek() != v {
		rt.Fatalf("after frame UI write diverged: field=%d sig=%d want=%d", m.field, m.sig.Peek(), v)
	}
	if delta := m.onChangeCnt - beforeCnt; delta != 1 {
		rt.Fatalf("onChange fired %d times for single UI write, want 1", delta)
	}
	m.modelVal = v
}

func (m *bindSignalMachine) GoMutate(rt *rapid.T) {
	v := rapid.IntRange(-50, 50).Draw(rt, "goVal")
	if v == m.field {
		v++
	}
	beforeCnt := m.onChangeCnt
	m.field = v
	m.hub.syncAll()
	m.tt.Frame()
	if m.sig.Peek() != v || m.field != v {
		rt.Fatalf("Go write did not sync to signal: field=%d sig=%d want=%d", m.field, m.sig.Peek(), v)
	}
	if m.onChangeCnt != beforeCnt {
		rt.Fatalf("Go-side mutation triggered UI onChange %d times, want 0", m.onChangeCnt-beforeCnt)
	}
	m.modelVal = v
}

func (m *bindSignalMachine) HoldPress(_ *rapid.T) {
	if m.pressHeld {
		return
	}
	m.tt.Press(ui.Point{X: 200, Y: 100}, 0)
	m.pressHeld = true
}

func (m *bindSignalMachine) NotifyAsync(rt *rapid.T) {
	revBefore := m.hub.rev.Peek()
	nCalls := rapid.IntRange(1, 4).Draw(rt, "coalesceCalls")
	for range nCalls {
		m.s.notifyAsync()
	}
	m.tt.Frame()
	if m.pressHeld {
		if m.hub.rev.Peek() != revBefore {
			rt.Fatalf("notifyAsync bumped hub.rev while press held: %d -> %d", revBefore, m.hub.rev.Peek())
		}
		m.pending = true
	} else {
		m.tt.Frame()
		if m.hub.rev.Peek() <= revBefore {
			rt.Fatalf("notifyAsync did not bump hub.rev when unheld: %d", m.hub.rev.Peek())
		}
		m.pending = false
	}
}

func (m *bindSignalMachine) ReleasePress(rt *rapid.T) {
	if !m.pressHeld {
		return
	}
	revBefore := m.hub.rev.Peek()
	m.tt.Release(ui.Point{X: 200, Y: 100})
	m.pressHeld = false
	m.tt.Frame()
	m.tt.Frame()
	if m.pending {
		if m.hub.rev.Peek() <= revBefore {
			rt.Fatalf("pendingAsync lost on press release: rev stayed %d", m.hub.rev.Peek())
		}
		m.pending = false
	}
}

func (m *bindSignalMachine) Check(rt *rapid.T) {
	if m.field != m.modelVal || m.sig.Peek() != m.modelVal {
		rt.Fatalf("state drift: field=%d sig=%d model=%d", m.field, m.sig.Peek(), m.modelVal)
	}
	if m.hub.isPressHeld() != m.pressHeld {
		rt.Fatalf("pressHeld mismatch: hub=%v model=%v", m.hub.isPressHeld(), m.pressHeld)
	}
}

func TestPropBindSignalBidirectionalSyncAndPressHoldCoalescing(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := &bindSignalMachine{}
		m.init(rt)
		defer m.tt.Close()
		rt.Repeat(rapid.StateMachineActions(m))
	})
}

func TestPropLiveElapsedTimerLocalityMonotonicityAndCleanup(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		bad := rapid.SampledFrom([]string{"", "   ", "not-a-date", "2026-13-99"}).Draw(rt, "badStart")
		sig, init := liveElapsedSignal(nil, bad, func(d time.Duration) string { return d.String() }, nil)
		if sig != nil || init != "" {
			rt.Fatalf("invalid startedAt %q returned (%v, %q), want (nil, \"\")", bad, sig, init)
		}
		sig, init = liveElapsedSignal(nil, time.Now().Format(time.RFC3339Nano), nil, nil)
		if sig != nil || init != "" {
			rt.Fatalf("nil format returned (%v, %q), want (nil, \"\")", sig, init)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		offsetSec := rapid.IntRange(-60, 15).Draw(rt, "offsetSec")
		stepsMs := rapid.SliceOfN(rapid.IntRange(50, 2500), 1, 6).Draw(rt, "stepsMs")

		mounted := ui.NewSignal(true)
		var outerBuilds int
		var sig *ui.Signal[string]
		var startedAt string

		tt := renderThemed(func() {
			outerBuilds++
			ui.Show(mounted.Get, func() {
				c := ui.Current()
				if startedAt == "" {
					startedAt = c.Now().Add(time.Duration(offsetSec) * time.Second).Format(time.RFC3339Nano)
				}
				var initial string
				sig, initial = liveElapsedSignal(c, startedAt, func(d time.Duration) string {
					return strconv.FormatInt(int64(d/time.Millisecond), 10)
				}, nil)
				if sig != nil {
					ui.Textf("%s", sig)
				} else if initial != "" {
					ui.Text(initial)
				}
			})
		}, 200, 80)
		defer tt.Close()
		tt.Frame()
		buildsAfterMount := outerBuilds
		if sig == nil {
			rt.Fatalf("expected non-nil liveElapsedSignal for %q", startedAt)
		}
		parseMs := func(s string) int64 {
			v, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				rt.Fatalf("non-integer elapsed %q: %v", s, err)
			}
			return v
		}
		prev := parseMs(sig.Peek())
		if prev < 0 {
			rt.Fatalf("elapsed negative on mount: %d", prev)
		}
		for _, ms := range stepsMs {
			tt.Advance(time.Duration(ms) * time.Millisecond)
			tt.Frame()
			cur := parseMs(sig.Peek())
			if cur < prev {
				rt.Fatalf("elapsed regressed: %d -> %d", prev, cur)
			}
			if outerBuilds != buildsAfterMount {
				rt.Fatalf("liveElapsedSignal triggered outer rebuild: %d -> %d", buildsAfterMount, outerBuilds)
			}
			prev = cur
		}
		mounted.Set(false)
		tt.Frame()
		frozen := sig.Peek()
		tt.Advance(5 * time.Second)
		tt.Frame()
		if sig.Peek() != frozen {
			rt.Fatalf("timer fired after unmount: %q -> %q", frozen, sig.Peek())
		}
	})
}

func TestPropChatHistoryDrawerTruncationConvergesWithoutRebuildLoop(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nSess := rapid.IntRange(1, 5).Draw(rt, "nSess")
		width := rapid.IntRange(260, 720).Draw(rt, "width")
		now := time.Now()
		sessions := make([]core.ChatSession, nSess)
		s := readyState("chat")
		for i := range nSess {
			isLong := rapid.Bool().Draw(rt, fmt.Sprintf("long_%d", i))
			title := rapid.SampledFrom([]string{"Chat", "调试上下文", "SQL"}).Draw(rt, fmt.Sprintf("t_%d", i))
			if isLong {
				title = strings.Repeat(title+"-very-long-session-title-", 4)
			}
			model := rapid.SampledFrom([]string{"", "Qwen3-8B", "DeepSeek-R1-Distill-Qwen-32B-Q4_K_M-ExtraLong"}).Draw(rt, fmt.Sprintf("m_%d", i))
			tgtID := ""
			if model != "" {
				svc := runningStandaloneSvc(fmt.Sprintf("svc-%d", i), model, "llama-1", "llama-cpp", 8192, 18080+i)
				svc.Endpoint = fmt.Sprintf("http://127.0.0.1:%d", 18080+i)
				s.managedServices = append(s.managedServices, svc)
				tgtID = "managed:" + svc.ServiceID
			}
			sessions[i] = core.ChatSession{
				ID:        fmt.Sprintf("s-%d", i),
				Title:     title,
				TargetID:  tgtID,
				UpdatedAt: now.Add(-time.Duration(i+1) * time.Minute),
				Messages:  []core.ChatMessage{{Role: "user", Content: "hi"}, {Role: "assistant", Content: "ok"}},
			}
		}
		s.chat.sessions = sessions
		s.chat.activeSessionID = sessions[0].ID
		s.pushNotification(studioNotification{Title: "Sync done", Kind: design.StateSuccess})
		rev := ui.NewSignal(0)
		dynBuilds := 0
		tt := renderThemed(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Dynamic(func() {
					_ = rev.Get()
					dynBuilds++
					s.renderChatHistoryContent(true)
				})
			})
			s.studioNotifications()
		}, width, 400)
		defer tt.Close()

		tt.Frame()
		tt.Frame()
		buildsAt2 := dynBuilds
		madeAt2 := tt.Stats().Made
		tt.Frame()
		tt.Frame()
		if dynBuilds != buildsAt2 || dynBuilds > 4 || tt.Stats().Made != madeAt2 {
			rt.Fatalf("renderChatHistoryContent/notifications caused rebuild loop: dynBuilds=%d->%d made=%d->%d",
				buildsAt2, dynBuilds, madeAt2, tt.Stats().Made)
		}
		for _, node := range tt.AccessAll() {
			if node.Role == ui.RoleButton && node.Description != "" && !strings.Contains(node.Description, "\n") {
				rt.Fatalf("unexpected malformed description %q", node.Description)
			}
		}
	})
}
