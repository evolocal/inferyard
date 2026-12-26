package dots

import (
	"bytes"
	"math"
	"testing"
)

var allBuiltinPatterns = []PatternName{
	PatternOrbit,
	PatternSpinner,
	PatternPulse,
	PatternScan,
	PatternRadar,
	PatternEqualizer,
	PatternTyping,
	PatternHelix,
	PatternHeartbeat,
	PatternProgressRing,
	PatternCheck,
	PatternCross,
}

func assertFiniteUnit(t *testing.T, label string, v float64) {
	t.Helper()
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
		t.Fatalf("%s = %v, want finite value in [0, 1]", label, v)
	}
}

func assertApprox(t *testing.T, label string, got, want, tol float64) {
	t.Helper()
	if math.IsNaN(got) || math.IsInf(got, 0) || math.Abs(got-want) > tol {
		t.Fatalf("%s = %v, want %v (±%v)", label, got, want, tol)
	}
}

func TestLookupDotFloorAndCore(t *testing.T) {
	for _, shape := range []DotShape{DotRound, DotShape("square"), DotShape("")} {
		gotShape, spec := LookupDot(shape)
		if gotShape != DotRound || spec.Form.Kind != DotFormBox || spec.Form.Corner != 0.5 || spec.Fill != 0.70 {
			t.Fatalf("LookupDot(%q) = (%q, %+v), want round box spec", shape, gotShape, spec)
		}
	}

	cases := []struct {
		pitch float64
		dark  bool
		want  float64
	}{
		{3.0, false, 0.08},
		{5.0, false, 0.12},
		{3.0, true, 0.10},
		{5.0, true, 0.14},
	}
	for _, tc := range cases {
		assertApprox(t, "FloorOf", FloorOf(tc.pitch, tc.dark), tc.want, 1e-12)
	}
	if FloorOf(4.0, true) <= FloorOf(4.0, false) || FloorOf(6.0, true) <= FloorOf(6.0, false) {
		t.Fatal("dark floor should exceed light floor at equal pitch")
	}

	if got := CoreOf(0); got != 0 {
		t.Fatalf("CoreOf(0) = %v, want 0", got)
	}
	if got := CoreOf(0.62); got != 0 {
		t.Fatalf("CoreOf(0.62) = %v, want 0", got)
	}
	assertApprox(t, "CoreOf(1.0)", CoreOf(1.0), 1.0, 1e-12)
	prev := 0.0
	for i := 1; i <= 10; i++ {
		v := CoreOf(0.62 + 0.38*float64(i)/10.0)
		assertFiniteUnit(t, "CoreOf", v)
		if v < prev {
			t.Fatalf("CoreOf not monotonic: %v < %v", v, prev)
		}
		prev = v
	}
}

func TestMathHelpers(t *testing.T) {
	assertApprox(t, "Clamp01(-1)", Clamp01(-1), 0, 1e-12)
	assertApprox(t, "Clamp01(0.42)", Clamp01(0.42), 0.42, 1e-12)
	assertApprox(t, "Clamp01(2.5)", Clamp01(2.5), 1, 1e-12)

	if quantize(-0.5) != 0 || quantize(0) != 0 || quantize(0.5) != 128 || quantize(1) != 255 || quantize(1.5) != 255 {
		t.Fatalf("unexpected quantize outputs: %d %d %d %d %d", quantize(-0.5), quantize(0), quantize(0.5), quantize(1), quantize(1.5))
	}

	assertApprox(t, "wrap zero", wrap(1.5, 0), 0, 1e-12)
	assertApprox(t, "wrap positive", wrap(1.25, 1), 0.25, 1e-12)
	assertApprox(t, "wrap negative", wrap(-0.25, 1), 0.75, 1e-12)
	assertApprox(t, "wrap exact multiple", wrap(2.0, 1), 0, 1e-12)

	assertApprox(t, "mix", mix(2, 6, 0.25), 3, 1e-12)
	assertApprox(t, "smoothStep low", smoothStep(0.2, 0.8, 0.1), 0, 1e-12)
	assertApprox(t, "smoothStep mid", smoothStep(0.2, 0.8, 0.5), 0.5, 1e-12)
	assertApprox(t, "smoothStep high", smoothStep(0.2, 0.8, 0.9), 1, 1e-12)
	assertFiniteUnit(t, "smoothStep equal bounds", smoothStep(0.5, 0.5, 0.5))

	assertApprox(t, "easeOut(0)", easeOut(0), 0, 1e-12)
	assertApprox(t, "easeOut(1)", easeOut(1), 1, 1e-12)
	assertApprox(t, "easeInOut(0)", easeInOut(0), 0, 1e-12)
	assertApprox(t, "easeInOut(0.5)", easeInOut(0.5), 0.5, 1e-12)
	assertApprox(t, "easeInOut(1)", easeInOut(1), 1, 1e-12)
	for i := 1; i <= 20; i++ {
		a, b := float64(i-1)/20.0, float64(i)/20.0
		if easeOut(b) < easeOut(a) || easeInOut(b) < easeInOut(a) {
			t.Fatalf("easing not monotonic between %v and %v", a, b)
		}
	}

	h1, h2 := hash(42.5), hash(42.5)
	if h1 != h2 || h1 < 0 || h1 >= 1 {
		t.Fatalf("hash not deterministic or out of [0,1): %v vs %v", h1, h2)
	}
	n1, n2 := noise3(1.7, 0.3, 2.4, 5), noise3(1.7, 0.3, 7.4, 5)
	assertFiniteUnit(t, "noise3", n1)
	assertApprox(t, "noise3 z-periodicity", n1, n2, 1e-12)

	if sdBox(0, 0, 0.5, 0.5) >= 0 || sdBox(1, 0, 0.5, 0.5) <= 0 {
		t.Fatal("sdBox sign mismatch")
	}
	assertApprox(t, "sdSegment degenerate", sdSegment(3, 4, Point{0, 0}, Point{0, 0}), 5, 1e-12)
	poly := []Point{{0, 0}, {1, 0}, {1, 1}}
	assertApprox(t, "polylineLength", polylineLength(poly), 2, 1e-12)
	assertApprox(t, "sdPolyline at vertex", sdPolyline(1, 0, poly, 0.5), 0, 1e-12)
	if pt := pointAlong(nil, 0.5); pt != (Point{}) {
		t.Fatalf("pointAlong(nil) = %v, want zero", pt)
	}
	if pt := pointAlong(poly, 0.5); math.Abs(pt[0]-1) > 1e-9 || math.Abs(pt[1]) > 1e-9 {
		t.Fatalf("pointAlong mid = %v, want {1, 0}", pt)
	}
	assertApprox(t, "sdArc on arc", sdArc(0, -0.5, 0.5, 0, math.Pi), 0, 1e-12)
}

func TestLatticesSamplingAndBounds(t *testing.T) {
	for _, name := range AllLattices {
		for _, n := range []int{3, 5, 7} {
			l := LatticeFor(name, n)
			if l.Count <= 0 || len(l.Xs) != l.Count || len(l.Us) != l.Count || len(l.Vs) != l.Count {
				t.Fatalf("lattice %s(%d) invalid counts: %+v", name, n, l)
			}
			if p := PitchOf(l, 24); p <= 0 || math.IsNaN(p) || math.IsInf(p, 0) {
				t.Fatalf("PitchOf(%s,%d) = %v", name, n, p)
			}
			box := BoxOf(l, 24)
			if box.Width <= 0 || box.Height != 24 {
				t.Fatalf("BoxOf(%s,%d) = %+v", name, n, box)
			}
			for i := range l.Count {
				px, py := PlaceOf(l, i)
				assertFiniteUnit(t, "PlaceOf.x", px)
				assertFiniteUnit(t, "PlaceOf.y", py)
			}
		}
	}

	cap3 := LatticeFor(LatticeCapsule, 3)
	if cap3.Cols != 7 || cap3.Rows != 3 || cap3.Width <= cap3.Height*1.35 {
		t.Fatalf("LatticeCapsule(3) unexpected geometry: cols=%d rows=%d w=%v h=%v", cap3.Cols, cap3.Rows, cap3.Width, cap3.Height)
	}
	if box := BoxOf(cap3, 12); box.Width <= box.Height*2 {
		t.Fatalf("LatticeCapsule(3) box should be wide, got %+v", box)
	}

	rnd5 := LatticeFor(LatticeRounded, 5)
	if rnd5.Cols != 5 || rnd5.Rows != 5 || rnd5.Count == 0 || rnd5.Count > 25 {
		t.Fatalf("LatticeRounded(5) unexpected geometry: cols=%d rows=%d count=%d", rnd5.Cols, rnd5.Rows, rnd5.Count)
	}

	hex5 := LatticeFor(LatticeHex, 5)
	if !hex5.Hex || hex5.Rows != 7 || math.Abs(hex5.RowStep-math.Sqrt(3)/2) > 1e-12 {
		t.Fatalf("LatticeHex(5) unexpected hex geometry: %+v", hex5)
	}

	a := LatticeOf(LatticeSpec{Cols: 0, Rows: -2, Mask: Mask("invalid")})
	b := LatticeOf(LatticeSpec{Cols: 1, Rows: 1, Mask: MaskRect})
	if a != b || a.Key != "1x1:rect" || a.Count != 1 {
		t.Fatalf("LatticeOf normalization/cache mismatch: a=%p(%s) b=%p(%s)", a, a.Key, b, b.Key)
	}

	for _, tc := range []struct {
		size float64
		most int
		want int
	}{
		{8, 9, 3},
		{16, 9, 3},
		{20, 9, 5},
		{40, 0, 9},
		{40, 6, 5},
	} {
		if got := DensityFor(tc.size, tc.most); got != tc.want || got%2 == 0 || got < 3 {
			t.Fatalf("DensityFor(%v, %d) = %d, want %d", tc.size, tc.most, got, tc.want)
		}
	}
}

func latticeForPattern(name PatternName) *Lattice {
	switch name {
	case PatternTyping:
		return LatticeFor(LatticeCapsule, 3)
	case PatternEqualizer:
		return LatticeFor(LatticeRounded, 5)
	default:
		return LatticeFor(LatticeCircle, 7)
	}
}

func snapshotAt(tr *Track, t, input float64) []float64 {
	out := make([]float64, tr.Lattice.Count)
	for i := range out {
		out[i] = LevelAt(tr, i, t, input)
	}
	return out
}

func TestAllBuiltinPatternsStaticPhaseAndSilhouettes(t *testing.T) {
	if got := (*ScenePattern)(nil).StaticPhase(); got != 0.25 {
		t.Fatalf("nil StaticPhase() = %v, want 0.25", got)
	}
	if PatternOf(PatternName("does-not-exist")) != PatternOf(PatternOrbit) {
		t.Fatal("unknown pattern should fall back to PatternOrbit")
	}

	for _, name := range allBuiltinPatterns {
		t.Run(string(name), func(t *testing.T) {
			p := PatternOf(name)
			phase := p.StaticPhase()
			if phase <= 0 || phase > 1 {
				t.Fatalf("StaticPhase() = %v, want in (0, 1]", phase)
			}
			if p.Once && phase != 1.0 {
				t.Fatalf("Once pattern %s StaticPhase = %v, want 1.0", name, phase)
			}

			l := latticeForPattern(name)
			tr := BakeTrack(p, l)
			in := 0.0
			if name == PatternProgressRing {
				in = 0.65
			}
			vals := snapshotAt(tr, phase, in)
			minV, maxV, lit := 1.0, 0.0, 0
			for i, v := range vals {
				assertFiniteUnit(t, "LevelAt", v)
				minV = min(minV, v)
				maxV = max(maxV, v)
				if v > 0.35 {
					lit++
				}
				_ = i
			}
			if lit == 0 || maxV <= 0.35 || maxV-minV <= 0.15 {
				t.Fatalf("pattern %s static frame not legible: lit=%d min=%.3f max=%.3f", name, lit, minV, maxV)
			}
		})
	}

	// Typing pattern supports both wide capsule and compact square lattices.
	for _, l := range []*Lattice{LatticeFor(LatticeCapsule, 3), LatticeFor(LatticeSquare, 3)} {
		tr := BakeTrack(PatternOf(PatternTyping), l)
		peak := 0.0
		for _, phase := range []float64{0.0, 0.2, 0.36, 0.6, 0.85} {
			for _, v := range snapshotAt(tr, phase, 0) {
				assertFiniteUnit(t, "typing", v)
				peak = max(peak, v)
			}
		}
		if peak < 0.5 {
			t.Fatalf("PatternTyping on %s peak=%v too dim", l.Key, peak)
		}
	}

	// Equalizer varies over time across the 5x5 rounded lattice.
	eq := BakeTrack(PatternOf(PatternEqualizer), LatticeFor(LatticeRounded, 5))
	eqA, eqB := snapshotAt(eq, 0.1, 0), snapshotAt(eq, 0.6, 0)
	diff := 0.0
	for i := range eqA {
		diff += math.Abs(eqA[i] - eqB[i])
	}
	if diff <= 0.2 {
		t.Fatalf("PatternEqualizer barely changes over time: diff=%v", diff)
	}

	// ProgressRing total lit energy increases monotonically with input.
	ring := BakeTrack(PatternOf(PatternProgressRing), LatticeFor(LatticeCircle, 7))
	prevSum := -1.0
	for _, in := range []float64{0.0, 0.35, 0.70, 1.0} {
		sum := 0.0
		for _, v := range snapshotAt(ring, PatternOf(PatternProgressRing).StaticPhase(), in) {
			sum += v
		}
		if sum < prevSum {
			t.Fatalf("ProgressRing lit sum decreased at input=%v: %v < %v", in, sum, prevSum)
		}
		prevSum = sum
	}
	if prevSum <= 2.0 {
		t.Fatalf("ProgressRing at input=1.0 lit sum too low: %v", prevSum)
	}

	// Distinct silhouettes across semantic states on shared 7x7 circle lattice.
	shared := LatticeFor(LatticeCircle, 7)
	semantic := []PatternName{PatternOrbit, PatternSpinner, PatternPulse, PatternScan, PatternRadar, PatternHelix, PatternHeartbeat, PatternCheck, PatternCross}
	snaps := make([][]float64, len(semantic))
	for i, name := range semantic {
		p := PatternOf(name)
		snaps[i] = snapshotAt(BakeTrack(p, shared), p.StaticPhase(), 0)
	}
	for i := 0; i < len(semantic); i++ {
		for j := i + 1; j < len(semantic); j++ {
			l1 := 0.0
			for k := range snaps[i] {
				l1 += math.Abs(snaps[i][k] - snaps[j][k])
			}
			if l1 <= 0.5 {
				t.Fatalf("patterns %s and %s have near-identical static silhouettes (L1=%.3f)", semantic[i], semantic[j], l1)
			}
		}
	}
}

func TestTrackBakeCacheWrapAndInterpolation(t *testing.T) {
	l := LatticeFor(LatticeCircle, 5)
	if BakeTrack(nil, l) != BakeTrack(PatternOf(PatternOrbit), l) {
		t.Fatal("BakeTrack(nil, l) should reuse PatternOrbit cache")
	}

	// Determinism across fresh bakes.
	p := PatternOf(PatternEqualizer)
	eqL := LatticeFor(LatticeRounded, 5)
	b1, b2 := bakeTrack(p, eqL), bakeTrack(p, eqL)
	if !bytes.Equal(b1.Light, b2.Light) || b1.Frames < 2 || len(b1.Light) != b1.Steps*eqL.Count*b1.Frames {
		t.Fatal("bakeTrack is non-deterministic or malformed")
	}

	// DarkTrack defaults & channelRest defaults.
	dk := DarkTrack(l, 0)
	if !dk.Once || dk.DurationMs != 1000 || dk.Frames != 2 {
		t.Fatalf("DarkTrack unexpected header: %+v", dk)
	}
	for dot := range l.Count {
		assertApprox(t, "dark light", LevelAt(dk, dot, 0.5, 0), 0, 1e-12)
	}
	assertApprox(t, "rest scale", ValueAt(dk, ChannelScale, 0, 0.5, 0), 1.0/ScaleMax, 1e-12)
	assertApprox(t, "rest hue", ValueAt(dk, ChannelHue, 0, 0.5, 0), 1.0, 1e-12)
	assertApprox(t, "rest angle", ValueAt(dk, ChannelAngle, 0, 0.5, 0), 0.0, 1e-12)
	assertApprox(t, "rest tint", ValueAt(dk, ChannelTint, 0, 0.5, 0), 0.0, 1e-12)

	// Once track clamps out-of-range t; looping track wraps periodically.
	checkTr := BakeTrack(PatternOf(PatternCheck), l)
	for dot := range l.Count {
		assertApprox(t, "once clamp low", LevelAt(checkTr, dot, -0.5, 0), LevelAt(checkTr, dot, 0, 0), 1e-12)
		assertApprox(t, "once clamp high", LevelAt(checkTr, dot, 2.5, 0), LevelAt(checkTr, dot, 1, 0), 1e-12)
	}
	orbitTr := BakeTrack(PatternOf(PatternOrbit), l)
	for dot := range l.Count {
		base := LevelAt(orbitTr, dot, 0.37, 0)
		assertApprox(t, "loop wrap +1", LevelAt(orbitTr, dot, 1.37, 0), base, 1e-9)
		assertApprox(t, "loop wrap -1", LevelAt(orbitTr, dot, -0.63, 0), base, 1e-9)
	}

	// Input clamping on multi-step tracks.
	ringTr := BakeTrack(PatternOf(PatternProgressRing), l)
	for dot := range l.Count {
		assertApprox(t, "input clamp low", LevelAt(ringTr, dot, 0.25, -0.4), LevelAt(ringTr, dot, 0.25, 0), 1e-12)
		assertApprox(t, "input clamp high", LevelAt(ringTr, dot, 0.25, 1.8), LevelAt(ringTr, dot, 0.25, 1), 1e-12)
	}
}

func TestMorphTrackBoundariesSmoothnessAndVariants(t *testing.T) {
	c5, c7 := LatticeFor(LatticeCircle, 5), LatticeFor(LatticeCircle, 7)
	orbit5 := BakeTrack(PatternOf(PatternOrbit), c5)
	check5 := BakeTrack(PatternOf(PatternCheck), c5)
	check7 := BakeTrack(PatternOf(PatternCheck), c7)
	dark5 := DarkTrack(c5, 500)

	const quantTol = 1.0/255.0 + 1e-6

	// Same-lattice morphs across all morph kinds.
	for _, kind := range AllMorphs {
		t.Run("same_lattice/"+string(kind), func(t *testing.T) {
			from := Showing{Track: orbit5}
			tr := MorphTrack(from, check5, MorphOptions{NowMs: 420, Speed: 1, DurationMs: DefaultMorphDurationMs, Kind: kind})
			if !tr.Once || tr.Frames < 2 || tr.DurationMs != check5.DurationMs {
				t.Fatalf("unexpected morph header for %s: once=%v frames=%d dur=%v", kind, tr.Once, tr.Frames, tr.DurationMs)
			}
			// Intermediate bounds & non-NaN checks.
			for _, phase := range []float64{0.0, 0.25, 0.5, 0.75, 1.0} {
				hueSum := 0.0
				for dot := range c5.Count {
					lVal := LevelAt(tr, dot, phase, 0)
					hVal := ValueAt(tr, ChannelHue, dot, phase, 0)
					assertFiniteUnit(t, "morph light", lVal)
					assertFiniteUnit(t, "morph hue", hVal)
					hueSum += hVal
				}
				if phase == 0.0 {
					assertApprox(t, "hue at t=0", hueSum/float64(c5.Count), 0, quantTol)
				}
				if phase == 1.0 {
					assertApprox(t, "hue at t=1", hueSum/float64(c5.Count), 1, quantTol)
				}
			}

			// Exact boundary equality at t=0 (non-fly) and t=1 (all morphs).
			t0Src := showingProgress(from, 420, 1)
			for dot := range c5.Count {
				if kind != MorphFly {
					assertApprox(t, "t=0 light", LevelAt(tr, dot, 0, 0), LevelAt(orbit5, dot, t0Src, 0), quantTol)
				}
				assertApprox(t, "t=1 light", LevelAt(tr, dot, 1, 0), LevelAt(check5, dot, 1, 0), quantTol)
			}
		})
	}

	// Cross-lattice morph & dark-source MorphFly fallback (exercises latticeMapping & morphCrossfade).
	cross := MorphTrack(Showing{Track: orbit5}, check7, MorphOptions{Kind: MorphWave})
	if cross.Lattice != c7 || cross.DurationMs < DefaultMorphDurationMs {
		t.Fatalf("cross-lattice morph header mismatch: lattice=%s dur=%v", cross.Lattice.Key, cross.DurationMs)
	}
	for dot := range c7.Count {
		assertFiniteUnit(t, "cross mid", LevelAt(cross, dot, 0.5, 0))
		assertApprox(t, "cross t=1", LevelAt(cross, dot, 1, 0), LevelAt(check7, dot, 1, 0), quantTol)
	}

	flyFromDark := MorphTrack(Showing{Track: dark5, HasStart: true, StartMs: 0}, orbit5, MorphOptions{NowMs: 0, Kind: MorphFly})
	for dot := range c5.Count {
		assertApprox(t, "dark->orbit t=0", LevelAt(flyFromDark, dot, 0, 0), 0, quantTol)
		assertFiniteUnit(t, "dark->orbit mid", LevelAt(flyFromDark, dot, 0.5, 0))
	}

	// Custom tinted scene propagates Tint channel smoothly through MorphTrack.
	tintedScene := &ScenePattern{
		Key: "tinted-test", DurationMs: 400, Once: true,
		light: func(*sampleState) float64 { return 0.8 },
		tint:  func(*sampleState) float64 { return 1.0 },
	}
	tintedTr := bakeTrack(tintedScene, c5)
	tintMorph := MorphTrack(Showing{Track: dark5}, tintedTr, MorphOptions{DurationMs: 400, Kind: MorphSweep})
	if tintMorph.Tint == nil {
		t.Fatal("expected MorphTrack to preserve Tint channel")
	}
	assertApprox(t, "tint t=0", ValueAt(tintMorph, ChannelTint, 0, 0, 0), 0, quantTol)
	assertApprox(t, "tint t=1", ValueAt(tintMorph, ChannelTint, 0, 1, 0), 1, quantTol)
}
