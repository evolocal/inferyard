package design

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestSegmentStreamUnitsCJKWordAndPhrase(t *testing.T) {
	// Chinese Word reveals one character at a time, keeping closing punctuation with the character before it.
	zhUnits := SegmentStreamUnits("你好，世界！", StreamUnitWord)
	var zhGot []string
	raw := "你好，世界！"
	for _, u := range zhUnits {
		zhGot = append(zhGot, raw[u.StartByte:u.EndByte])
	}
	wantZh := []string{"你", "好，", "世", "界！"}
	if len(zhGot) != len(wantZh) {
		t.Fatalf("CJK word units = %q, want %q", zhGot, wantZh)
	}
	for i := range wantZh {
		if zhGot[i] != wantZh[i] {
			t.Fatalf("CJK word unit[%d] = %q, want %q", i, zhGot[i], wantZh[i])
		}
	}

	// Phrase holds back an incomplete trailing phrase while streaming.
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	buf := NewStreamBuffer("phrase-1", StreamConfig{
		Effect: StreamEffectBlurIn,
		Unit:   StreamUnitPhrase,
		Speed:  110,
	}, "Waiting for punctuation", true, t0)
	buf.Advance(t0.Add(500*time.Millisecond), false)
	if got := buf.VisibleText(); got != "" {
		t.Fatalf("incomplete phrase should not show while streaming, got %q", got)
	}

	// Once punctuation arrives, the entire phrase releases together with one birth time.
	buf.Sync("Waiting for punctuation, next part", true, t0.Add(516*time.Millisecond))
	for step := 1; step <= 25; step++ {
		buf.Advance(t0.Add(time.Duration(516+step*16)*time.Millisecond), false)
	}
	if got := buf.VisibleText(); got != "Waiting for punctuation, " {
		t.Fatalf("expected only complete phrase released, got %q", got)
	}
}

func TestStreamBufferUnevenPaceAndEndFlush(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	buf := NewStreamBuffer("uneven-1", StreamConfig{
		Effect: StreamEffectBlurIn,
		Unit:   StreamUnitLetter,
		Speed:  110,
	}, "", true, t0)

	// Burst 1: 80 chars arrive at once at t=50ms.
	burst1 := strings.Repeat("a", 80)
	buf.Sync(burst1, true, t0.Add(50*time.Millisecond))

	// After one 16ms frame, pace must NOT dump all 80 chars immediately.
	buf.Advance(t0.Add(66*time.Millisecond), false)
	if n := utf8.RuneCountInString(buf.VisibleText()); n == 0 || n >= 20 {
		t.Fatalf("expected smooth paced reveal after 1 frame, got %d of 80 runes", n)
	}

	// Run 12 frames (192ms) during a stall, then burst 2 (100 more chars), then end stream.
	now := t0.Add(66 * time.Millisecond)
	for range 12 {
		now = now.Add(16 * time.Millisecond)
		buf.Advance(now, false)
	}
	midShown := utf8.RuneCountInString(buf.VisibleText())
	if midShown >= 80 {
		t.Fatalf("expected buffer to pace ~0.4s behind burst, already showed %d/80", midShown)
	}

	full := burst1 + strings.Repeat("b", 100)
	buf.Sync(full, true, now)
	now = now.Add(16 * time.Millisecond)
	buf.Advance(now, false)

	// End stream: all remaining text must be visible within ~0.3s.
	endAt := now
	buf.Sync(full, false, endAt)
	for ms := 16; ms <= 304; ms += 16 {
		buf.Advance(endAt.Add(time.Duration(ms)*time.Millisecond), false)
	}
	if buf.VisibleText() != full {
		t.Fatalf("expected full text revealed within 0.3s of end; got %d/%d runes",
			utf8.RuneCountInString(buf.VisibleText()), utf8.RuneCountInString(full))
	}

	// Birth timestamps of earlier units must never restart on re-sync.
	birth0, ok := buf.UnitBirth(0)
	if !ok {
		t.Fatal("missing birth timestamp for rune 0")
	}
	buf.Sync(full, false, endAt.Add(350*time.Millisecond))
	birth0After, _ := buf.UnitBirth(0)
	if !birth0.Equal(birth0After) {
		t.Fatalf("earlier unit birth changed on re-render: %v -> %v", birth0, birth0After)
	}
}

func TestStreamWaitTimingsAndSkipUnder300ms(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	// Fast first chunk (< 300ms): wait indicator skipped completely.
	fast := NewStreamBuffer("fast", StreamConfig{Effect: StreamEffectBlurIn, Unit: StreamUnitWord}, "", true, t0)
	if vis, _, _ := fast.WaitState(t0.Add(150 * time.Millisecond)); vis {
		t.Fatal("wait should not appear before 300ms")
	}
	fast.Sync("hi ", true, t0.Add(200*time.Millisecond))
	if vis, _, _ := fast.WaitState(t0.Add(250 * time.Millisecond)); vis {
		t.Fatal("wait should be skipped when first chunk arrives within 300ms")
	}

	// Slow first chunk (> 300ms): fades in over 280ms from scale 0.9, fades out over 200ms on arrival.
	slow := NewStreamBuffer("slow", StreamConfig{Effect: StreamEffectBlurIn, Unit: StreamUnitWord}, "", true, t0)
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

	// Under reduced motion, wait fade-in must keep scheduling frames until opacity reaches 1.0, then rest.
	red := NewStreamBuffer("red-wait", StreamConfig{Effect: StreamEffectBlurIn, Unit: StreamUnitWord}, "", true, t0)
	if _, active := red.Advance(t0.Add(400*time.Millisecond), true); !active {
		t.Fatal("expected reduced-motion wait still active while fading in at 400ms")
	}
	_, activeAt650 := red.Advance(t0.Add(650*time.Millisecond), true)
	visRed, opRed, _ := red.WaitState(t0.Add(650 * time.Millisecond))
	if !visRed || opRed < 0.99 || activeAt650 {
		t.Fatalf("expected reduced-motion wait settled at opacity 1.0 and idle at 650ms, got vis=%v op=%v active=%v", visRed, opRed, activeAt650)
	}
}

func TestRollingLogTailOverlapPreservesSettledLines(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	initial := "line-001: init\nline-002: ready\nline-003: ok\n"
	buf := NewStreamBuffer("log-1", StreamConfig{Effect: StreamEffectPixelTrail, Unit: StreamUnitLetter}, initial, false, t0)
	if !buf.Settled() {
		t.Fatal("non-streaming initial buffer should start settled")
	}
	// Roll off line-001 and append line-004 while live.
	rolled := "line-002: ready\nline-003: ok\nline-004: downloading\n"
	buf.Sync(rolled, true, t0.Add(time.Second))
	if !strings.HasPrefix(buf.VisibleText(), "line-002: ready\nline-003: ok\n") {
		t.Fatalf("existing rolled lines should stay visible without restarting, got %q", buf.VisibleText())
	}

	// Mid-line byte-windowed roll (like readLogTail seeking to size-4096): must still preserve settled lines.
	midLineRolled := "002: ready\nline-003: ok\nline-004: downloading\nline-005: done\n"
	buf.Sync(midLineRolled, true, t0.Add(2*time.Second))
	if !strings.HasPrefix(buf.VisibleText(), "002: ready\nline-003: ok\n") {
		t.Fatalf("mid-line rolled overlap failed to preserve settled prefix, got %q", buf.VisibleText())
	}
}

func TestPrefixAppendFreezesShownUnitsAndStopsIdleFrames(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	buf := NewStreamBuffer("freeze-1", StreamConfig{Effect: StreamEffectBlurIn, Unit: StreamUnitWord}, "v0.", true, t0)
	// Release "v0." (complete because it ends in closing punct).
	for ms := 16; ms <= 80; ms += 16 {
		buf.Advance(t0.Add(time.Duration(ms)*time.Millisecond), false)
	}
	if got := buf.VisibleText(); got != "v0." {
		t.Fatalf("expected initial shown unit 'v0.', got %q", got)
	}
	// Append "4.2" right onto "v0.": must NOT mutate the frozen unit and teleport "4.2" onto screen!
	buf.Sync("v0.4.2", true, t0.Add(96*time.Millisecond))
	if got := buf.VisibleText(); got != "v0." {
		t.Fatalf("frozen shown unit mutated after append, teleported %q", got)
	}

	// After animations expire during a streaming network stall, Advance must report active=false.
	_, active := buf.Advance(t0.Add(2*time.Second), false)
	if active {
		t.Fatal("expected idle streaming stall not to request 60Hz tree rebuilds")
	}
}

func TestPixelTrailRendersPast4096DevicePixels(t *testing.T) {
	var b strings.Builder
	for i := range 160 {
		b.WriteString("2026-12-14 INFO installing runtime chunk line ")
		b.WriteString(strings.Repeat("x", 10))
		if i < 159 {
			b.WriteByte('\n')
		}
	}
	longLog := b.String()
	var reg StreamRegistry
	tt := ui.NewTester(func() {
		ui.Dynamic(func() {
			buf := reg.Sync("tall-log", StreamConfig{Effect: StreamEffectPixelTrail, Unit: StreamUnitLetter}, longLog, true)
			ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				StreamText(buf.VisibleText(), StreamTextOptions{
					Key:        "tall-log",
					Font:       ui.Font{Family: "monospace", Size: 13},
					LineHeight: 1.5,
					Color:      style.RGB(0x11, 0x18, 0x27),
					Buffer:     buf,
				})
			})
			reg.FlushFrame()
		})
	}, 480, 320)
	tt.SetScale(2)
	tt.Frame()
	for range 12 {
		tt.Advance(24 * time.Millisecond)
	}
	if img := tt.Image(); img == nil || img.Bounds().Dx() == 0 {
		t.Fatal("expected tall >4096px Pixel Trail log to render cleanly via tight sub-rect canvas")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected static effects: %v", se)
	}
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected owned writes: %v", ow)
	}
}

func TestBlurInDropsShadowBeforeOpacitySettles(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	buf := NewStreamBuffer("blur-1", StreamConfig{Effect: StreamEffectBlurIn, Unit: StreamUnitWord}, "Hello ", true, t0)
	buf.Advance(t0.Add(100*time.Millisecond), false)
	birth, ok := buf.UnitBirth(0)
	if !ok {
		t.Fatal("expected unit 0 stamped")
	}
	spans := []ui.Span{{Text: "Hello "}}
	ink := style.RGB(0x11, 0x18, 0x27)

	// At 100ms (< 240ms clear threshold): blur shadow is active.
	midBlur := styleSpansBlurIn(spans, 0, nil, 16, ink, buf, birth.Add(100*time.Millisecond))
	if len(midBlur) == 0 {
		t.Fatalf("expected non-empty styled spans at 100ms")
	}
	renderSpans := func(sp []ui.Span) []byte {
		return ui.Render(func() {
			ui.Box().Style(style.Width(120), style.Height(36), style.Background(style.RGB(255, 255, 255))).Children(func() {
				ui.Spans(sp).Style(style.FontSize(16))
			})
		}, 120, 36, 1).Pix
	}
	midRes := style.Resolve(midBlur[0].Style)
	midPlain := []ui.Span{{Text: midBlur[0].Text, Style: style.TextColor(midRes.TextColor())}}
	if bytes.Equal(renderSpans(midBlur), renderSpans(midPlain)) {
		t.Fatalf("expected active blur shadow at 100ms to affect rendered pixels")
	}
	// At 260ms (>= 240ms, < 400ms): blur shadow MUST be dropped while opacity is still fading in.
	postBlur := styleSpansBlurIn(spans, 0, nil, 16, ink, buf, birth.Add(260*time.Millisecond))
	if len(postBlur) == 0 {
		t.Fatalf("expected non-empty styled spans at 260ms")
	}
	postRes := style.Resolve(postBlur[0].Style)
	postPlain := []ui.Span{{Text: postBlur[0].Text, Style: style.TextColor(postRes.TextColor())}}
	if !bytes.Equal(renderSpans(postBlur), renderSpans(postPlain)) {
		t.Fatalf("expected blur shadow dropped after 60%% duration")
	}
	if a := postRes.TextColor().A; a == 0 || a == 255 {
		t.Fatalf("expected unit still fading in at 260ms, got alpha=%d", a)
	}
}

func TestDecodeWidthMatchedStandIns(t *testing.T) {
	for tick := uint64(0); tick < 10; tick++ {
		if s := pickDecodeStandIn('i', 3, tick); !strings.ContainsRune(decodeNarrowStandIns, s) {
			t.Fatalf("narrow char 'i' got non-narrow stand-in %q", s)
		}
		if s := pickDecodeStandIn('中', 5, tick); !isCJKChar(s) {
			t.Fatalf("CJK char '中' got non-CJK stand-in %q", s)
		}
		if s := pickDecodeStandIn('A', 7, tick); !strings.ContainsRune(decodeWideStandIns, s) {
			t.Fatalf("wide char 'A' got unexpected stand-in %q", s)
		}
	}
}

func TestAllEffectsAndWaitRenderHeadlessLightDarkAndScaled(t *testing.T) {
	effects := []struct {
		name   string
		effect StreamEffect
		unit   StreamUnit
	}{
		{"BlurIn", StreamEffectBlurIn, StreamUnitWord},
		{"Decode", StreamEffectDecode, StreamUnitLetter},
		{"PixelTrail", StreamEffectPixelTrail, StreamUnitLetter},
		{"SoftEdge", StreamEffectSoftEdge, StreamUnitLetter},
		{"Rise", StreamEffectRise, StreamUnitPhrase},
	}

	for _, tc := range effects {
		for _, scale := range []float32{1, 2} {
			for _, dark := range []bool{false, true} {
				var reg StreamRegistry
				tt := ui.NewTester(func() {
					ui.Dynamic(func() {
						ink := style.RGB(0x11, 0x18, 0x27)
						if dark {
							ink = style.RGB(0xf1, 0xf5, 0xf9)
						}
						buf := reg.Sync(tc.name, StreamConfig{
							Effect: tc.effect,
							Unit:   tc.unit,
						}, "Hello world, 你好世界。12345!", true)
						ui.Column().Style(style.Padding(12), style.Gap(8)).Children(func() {
							StreamWaitIndicator(StreamWaitOptions{
								Key:    tc.name,
								Label:  "Thinking",
								Font:   ui.Font{Size: 13, Weight: 500},
								Ink:    ink,
								Dark:   dark,
								Buffer: buf,
							})
							StreamText(buf.VisibleText(), StreamTextOptions{
								Key:        tc.name,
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
					t.Fatalf("%s (scale=%v dark=%v) rendered empty image", tc.name, scale, dark)
				}
				if u := tt.Untracked(); len(u) > 0 {
					t.Fatalf("%s (scale=%v dark=%v) untracked signal reads: %v", tc.name, scale, dark, u)
				}
				if se := tt.StaticEffects(); len(se) > 0 {
					t.Fatalf("%s (scale=%v dark=%v) static effects: %v", tc.name, scale, dark, se)
				}
				if ow := tt.OwnedWrites(); len(ow) > 0 {
					t.Fatalf("%s (scale=%v dark=%v) owned writes: %v", tc.name, scale, dark, ow)
				}
			}
		}
	}
}

func TestRuneIndexedEmojiBoundariesAndOverlaySelection(t *testing.T) {
	// Non-BMP emoji occupies 2 UTF-16 code units but 1 rune (and ZWJ sequences span multiple runes).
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

	// Verify runeBoxAndBaseline resolves every rune after a non-BMP emoji via rune indices.
	layout := ui.ShapeRichText([]ui.Span{{Text: "A🚀Z"}}, style.FontSize(14), 0)
	if layout == nil {
		t.Fatal("expected non-nil TextLayout")
	}
	boxA, _, okA := runeBoxAndBaseline(layout, 0, 1)
	boxZ, _, okZ := runeBoxAndBaseline(layout, 2, 3)
	if !okA || !okZ || boxZ.X <= boxA.X {
		t.Fatalf("expected valid rune boxes after non-BMP emoji, got A=(%v,%v) Z=(%v,%v)", boxA, okA, boxZ, okZ)
	}
}
