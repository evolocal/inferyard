package design

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestStreamBufferChunkFadeInAndSettle(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	buf := NewStreamBuffer("fade-1", "", true, t0)

	// Chunk 1 arrives at t=50ms and is immediately visible with an immutable birth time.
	buf.Sync("Hello ", true, t0.Add(50*time.Millisecond))
	if buf.VisibleText() != "Hello " {
		t.Fatalf("expected immediate chunk visibility, got %q", buf.VisibleText())
	}
	birth0, ok := buf.BirthForRune(0)
	if !ok || !birth0.Equal(t0.Add(50*time.Millisecond)) {
		t.Fatalf("unexpected chunk 0 birth: %v ok=%v", birth0, ok)
	}
	if active := buf.Advance(t0.Add(100*time.Millisecond), false); !active {
		t.Fatal("expected stream active while chunk 0 is fading in")
	}

	// Chunk 2 arrives later without resetting chunk 0's birth time.
	buf.Sync("Hello world", true, t0.Add(300*time.Millisecond))
	birth0After, _ := buf.BirthForRune(0)
	if !birth0.Equal(birth0After) {
		t.Fatalf("earlier chunk birth changed on append: %v -> %v", birth0, birth0After)
	}
	birthWorld, ok := buf.BirthForRune(6)
	if !ok || !birthWorld.Equal(t0.Add(300*time.Millisecond)) {
		t.Fatalf("unexpected chunk 1 birth: %v ok=%v", birthWorld, ok)
	}

	// Idle network stall after fade finishes stops requesting animation frames.
	if active := buf.Advance(t0.Add(600*time.Millisecond), false); active {
		t.Fatal("expected idle streaming stall not to request frames after fade completes")
	}

	// Ending the stream settles once fade completes and announces once.
	buf.Sync("Hello world", false, t0.Add(600*time.Millisecond))
	if active := buf.Advance(t0.Add(600*time.Millisecond), false); active || !buf.Settled() {
		t.Fatalf("expected settled after end, active=%v settled=%v", active, buf.Settled())
	}
	if !buf.ConsumeCompletionAnnouncement() || buf.ConsumeCompletionAnnouncement() {
		t.Fatal("expected ConsumeCompletionAnnouncement to return true exactly once")
	}
}

func TestStreamWaitTimingsAndSkipUnder300ms(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	// Fast first chunk (< 300ms): wait indicator skipped completely.
	fast := NewStreamBuffer("fast", "", true, t0)
	if vis, _, _ := fast.WaitState(t0.Add(150 * time.Millisecond)); vis {
		t.Fatal("wait should not appear before 300ms")
	}
	fast.Sync("hi ", true, t0.Add(200*time.Millisecond))
	if vis, _, _ := fast.WaitState(t0.Add(250 * time.Millisecond)); vis {
		t.Fatal("wait should be skipped when first chunk arrives within 300ms")
	}

	// Slow first chunk (> 300ms): fades in over 280ms from scale 0.9, fades out over 200ms on arrival.
	slow := NewStreamBuffer("slow", "", true, t0)
	vis, op, sc := slow.WaitState(t0.Add(440 * time.Millisecond))
	if !vis || op <= 0 || op >= 1 || sc <= 0.9 || sc >= 1.0 {
		t.Fatalf("expected mid fade-in at 440ms, got vis=%v op=%v sc=%v", vis, op, sc)
	}
	slow.Sync("hello ", true, t0.Add(700*time.Millisecond))
	visOut, opOut, _ := slow.WaitState(t0.Add(800 * time.Millisecond))
	if !visOut || opOut <= 0 || opOut >= 1 {
		t.Fatalf("expected mid fade-out at 800ms, got vis=%v op=%v", visOut, opOut)
	}
	if visDone, _, _ := slow.WaitState(t0.Add(910 * time.Millisecond)); visDone {
		t.Fatal("expected wait faded out after 200ms")
	}

	// Under reduced motion, wait fade-in keeps scheduling frames until opacity reaches 1.0, then rests.
	red := NewStreamBuffer("red-wait", "", true, t0)
	if active := red.Advance(t0.Add(400*time.Millisecond), true); !active {
		t.Fatal("expected reduced-motion wait still active while fading in at 400ms")
	}
	activeAt650 := red.Advance(t0.Add(650*time.Millisecond), true)
	visRed, opRed, _ := red.WaitState(t0.Add(650 * time.Millisecond))
	if !visRed || opRed < 0.99 || activeAt650 {
		t.Fatalf("expected reduced-motion wait settled at opacity 1.0 and idle at 650ms, got vis=%v op=%v active=%v", visRed, opRed, activeAt650)
	}
}

func TestRollingLogTailOverlapPreservesSettledLines(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	initial := "line-001: init\nline-002: ready\nline-003: ok\n"
	buf := NewStreamBuffer("log-1", initial, false, t0)
	if !buf.Settled() {
		t.Fatal("non-streaming initial buffer should start settled")
	}

	// Roll off line-001 and append line-004 while live: preserved lines must have no new birth.
	rolled := "line-002: ready\nline-003: ok\nline-004: downloading\n"
	buf.Sync(rolled, true, t0.Add(time.Second))
	if !strings.HasPrefix(buf.VisibleText(), "line-002: ready\nline-003: ok\n") {
		t.Fatalf("existing rolled lines should stay visible, got %q", buf.VisibleText())
	}
	if _, hasBirth := buf.BirthForRune(0); hasBirth {
		t.Fatal("settled rolled prefix should not re-animate")
	}
	if ts, hasBirth := buf.BirthForRune(len("line-002: ready\nline-003: ok\n")); !hasBirth || !ts.Equal(t0.Add(time.Second)) {
		t.Fatalf("new rolled tail should stamp birth at append time, got ts=%v ok=%v", ts, hasBirth)
	}

	// Mid-line byte-windowed roll must still preserve settled prefix.
	midLineRolled := "002: ready\nline-003: ok\nline-004: downloading\nline-005: done\n"
	buf.Sync(midLineRolled, true, t0.Add(2*time.Second))
	if !strings.HasPrefix(buf.VisibleText(), "002: ready\nline-003: ok\n") {
		t.Fatalf("mid-line rolled overlap failed to preserve settled prefix, got %q", buf.VisibleText())
	}
}

func TestStreamFadeInAndWaitRenderHeadlessLightDarkAndScaled(t *testing.T) {
	for _, scale := range []float32{1, 2} {
		for _, dark := range []bool{false, true} {
			var reg StreamRegistry
			tt := ui.NewTester(func() {
				ui.Dynamic(func() {
					ink := style.RGB(0x11, 0x18, 0x27)
					if dark {
						ink = style.RGB(0xf1, 0xf5, 0xf9)
					}
					buf := reg.Sync("stream-fade", "Hello world, 你好世界。12345!", true)
					ui.Column().Style(style.Padding(12), style.Gap(8)).Children(func() {
						StreamWaitIndicator(StreamWaitOptions{
							Key:    "wait",
							Label:  "Thinking",
							Font:   ui.Font{Size: 13, Weight: 500},
							Ink:    ink,
							Dark:   dark,
							Buffer: buf,
						})
						StreamText(buf.VisibleText(), StreamTextOptions{
							Key:        "text",
							Font:       ui.Font{Size: 14},
							LineHeight: 1.5,
							Color:      ink,
							Dark:       dark,
							Selectable: true,
							Buffer:     buf,
						})
					})
					reg.FlushFrame()
				})
			}, 320, 140)
			tt.SetDark(dark)
			tt.SetScale(scale)
			tt.Frame()
			tt.Advance(180 * time.Millisecond)
			img := tt.Image()
			if img == nil || img.Bounds().Dx() == 0 || img.Bounds().Dy() == 0 {
				t.Fatalf("stream fade (scale=%v dark=%v) rendered empty image", scale, dark)
			}
			if u := tt.Untracked(); len(u) > 0 {
				t.Fatalf("untracked signal reads: %v", u)
			}
			if se := tt.StaticEffects(); len(se) > 0 {
				t.Fatalf("static effects: %v", se)
			}
			if ow := tt.OwnedWrites(); len(ow) > 0 {
				t.Fatalf("owned writes: %v", ow)
			}
		}
	}
}

func TestGraphemeByteOffsetsEmojiClusters(t *testing.T) {
	sample := "A🚀B👨‍👩‍👧‍👦C"
	offs := GraphemeByteOffsets(sample)
	var clusters []string
	for i := 1; i < len(offs); i++ {
		clusters = append(clusters, sample[offs[i-1]:offs[i]])
	}
	want := []string{"A", "🚀", "B", "👨‍👩‍👧‍👦", "C"}
	if len(clusters) != len(want) {
		t.Fatalf("GraphemeByteOffsets(%q) clusters = %q, want %q", sample, clusters, want)
	}
	for i := range want {
		if clusters[i] != want[i] {
			t.Fatalf("cluster[%d] = %q, want %q", i, clusters[i], want[i])
		}
	}
}
