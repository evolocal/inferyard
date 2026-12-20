package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"pgregory.net/rapid"
)

// INF-696-studio-pages-08: windowSignalHub press-hold and async-frame concurrency invariants.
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

		// Sequential model check of elPressCount non-underflow and isPressHeld equivalence.
		seqOps := rapid.SliceOfN(rapid.IntRange(0, 5), 1, 24).Draw(rt, "seqOps")
		elCount := 0
		rootHeld := false
		var gen uint64
		for _, op := range seqOps {
			switch op {
			case 0:
				hub.beginRootPressHold()
				gen++
				rootHeld = true
			case 1:
				hub.beginElementPress()
				elCount++
			case 2:
				hub.endElementPress()
				if elCount > 0 {
					elCount--
				}
			case 3:
				hub.endRootPressHoldGen(gen)
				rootHeld = false
			case 4:
				hub.endRootPressHoldGen(gen + 99) // stale gen must be ignored
			case 5:
				hub.clearPressHold()
				gen++
				elCount = 0
				rootHeld = false
			}
			wantHeld := elCount > 0 || rootHeld
			if hub.isPressHeld() != wantHeld {
				rt.Fatalf("isPressHeld()=%v want=%v (el=%d root=%v)", hub.isPressHeld(), wantHeld, elCount, rootHeld)
			}
			if hub.elPressCount < 0 {
				rt.Fatalf("elPressCount underflowed: %d", hub.elPressCount)
			}
		}

		// asyncFrame coalescing: beginAsyncFrame returns true once until consumeAsyncFrame.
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

		// Concurrent hammer 1: N background goroutines calling off-thread APIs with nil context
		// must be race-free and never touch hub.entries or bump hub.rev.
		revBefore := hub.rev.Peek()
		var wg sync.WaitGroup
		for w := range nGoroutines {
			ops := rapid.SliceOfN(rapid.IntRange(0, 4), opsPerWorker, opsPerWorker).Draw(rt, fmt.Sprintf("bg_ops_%d", w))
			wg.Add(1)
			go func(workerOps []int) {
				defer wg.Done()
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
						hub.clearAsyncFramePending()
					case 4:
						s.notifyAsync()
					}
				}
			}(ops)
		}
		wg.Wait()
		if synced.Load() != 0 {
			rt.Fatalf("notifyAsync with nil context invoked hub.entries sync %d times", synced.Load())
		}
		if hub.rev.Peek() != revBefore {
			rt.Fatalf("off-thread notifyAsync bumped hub.rev: %d -> %d", revBefore, hub.rev.Peek())
		}

		// Concurrent hammer 2: single UI goroutine executing press-hold transitions concurrently
		// with background goroutines reading press state, deferring async frames, and calling notifyAsync.
		uiOps := rapid.SliceOfN(rapid.IntRange(0, 5), opsPerWorker, opsPerWorker).Draw(rt, "ui_ops")
		wg.Add(1)
		go func() {
			defer wg.Done()
			var localGen uint64
			for _, op := range uiOps {
				switch op {
				case 0:
					hub.beginRootPressHold()
					hub.mu.Lock()
					localGen = hub.rootPressGen
					hub.mu.Unlock()
				case 1:
					hub.beginElementPress()
				case 2:
					hub.endElementPress()
				case 3:
					hub.endRootPressHoldGen(localGen)
				case 4:
					hub.clearPressHold()
				case 5:
					hub.endRootPressHoldGen(localGen + 1)
				}
			}
		}()
		for w := range nGoroutines - 1 {
			ops := rapid.SliceOfN(rapid.IntRange(0, 3), opsPerWorker, opsPerWorker).Draw(rt, fmt.Sprintf("conc_bg_%d", w))
			wg.Add(1)
			go func(workerOps []int) {
				defer wg.Done()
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
					}
				}
			}(ops)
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

// INF-SUI1-9d7ee33b-18: bindSignal bidirectional sync & press-hold async frame coalescing.
type bindSignalMachine struct {
	s           *viewState
	tt          *ui.Tester
	hub         *windowSignalHub
	field       int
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
		m.hub = activeWindowHub()
		m.s.attachWindowHub(m.hub)
		m.sig = bindSignal(&m.field, false, func(int) {
			m.onChangeCnt++
		})
	}, 240, 120)
	m.tt.Frame()
}

func (m *bindSignalMachine) UISet(rt *rapid.T) {
	v := rapid.IntRange(-50, 50).Draw(rt, "uiVal")
	if v == m.sig.Peek() {
		v++
	}
	beforeCnt := m.onChangeCnt
	m.sig.Set(v)
	// Sync before effect flush: UI write must NOT be clobbered by stale Go field.
	m.hub.syncAll()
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
	m.hub.beginRootPressHold()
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
	m.hub.scheduleEndRootPressHold(m.hub.context())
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
		rt.Repeat(rapid.StateMachineActions(m))
	})
}

// INF-SUI1-316ba6d8-02: liveElapsedSignal locality, non-negative clamping, monotonicity, cleanup.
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
		// Unmount: cleanup stops timer so advancing clock never updates sig.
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

// INF-SUI1-8d6a57e9-12: chat history drawer truncation and notification overlay converge without rebuild loop.
func TestPropChatHistoryDrawerTruncationConvergesWithoutRebuildLoop(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nSess := rapid.IntRange(1, 6).Draw(rt, "nSess")
		width := rapid.IntRange(320, 960).Draw(rt, "width")
		infos := make([]chatHistoryRowInfo, nSess)
		for i := range nSess {
			isLong := rapid.Bool().Draw(rt, fmt.Sprintf("long_%d", i))
			title := rapid.SampledFrom([]string{"Chat", "调试上下文", "SQL"}).Draw(rt, fmt.Sprintf("t_%d", i))
			if isLong {
				title = strings.Repeat(title+"-very-long-session-title-", 4)
			}
			model := rapid.SampledFrom([]string{"", "Qwen3-8B", "DeepSeek-R1-Distill-Qwen-32B-Q4_K_M-ExtraLong"}).Draw(rt, fmt.Sprintf("m_%d", i))
			infos[i] = chatHistoryRowInfo{
				title:        title,
				targetModel:  model,
				turnsAndTime: "2 turns · 1m",
				fullMeta:     strings.TrimPrefix(model+" · 2 turns · 1m", " · "),
				active:       i == 0,
			}
		}

		s := readyState("chat")
		s.pushNotification(studioNotification{Title: "Sync done", Kind: design.StateSuccess})
		rev := ui.NewSignal(0)
		dynBuilds := 0
		tt := renderThemed(func() {
			ui.Column().Style(style.Width(style.Fill)).Children(func() {
				ui.Dynamic(func() {
					_ = rev.Get()
					dynBuilds++
					for i, info := range infos {
						s.renderChatHistorySelectButton(fmt.Sprintf("s-%d", i), info)
					}
				})
			})
			s.studioNotifications()
		}, width, 400)

		tt.Frame()
		tt.Frame()
		buildsAt2 := dynBuilds
		tt.Frame()
		tt.Frame()
		if dynBuilds != buildsAt2 || dynBuilds > 4 {
			rt.Fatalf("renderChatHistorySelectButton/notifications caused Dynamic rebuild loop: buildsAt2=%d final=%d", buildsAt2, dynBuilds)
		}
		for _, node := range tt.AccessAll() {
			if node.Role == ui.RoleButton && node.Description != "" && !strings.Contains(node.Description, "\n") {
				rt.Fatalf("unexpected malformed description %q", node.Description)
			}
		}
	})
}
