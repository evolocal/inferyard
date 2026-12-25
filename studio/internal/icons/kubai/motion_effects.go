package kubai

import "math"

type effectDef struct {
	loop   bool
	length func(p FXSpec, n int) float64
	eval   func(p FXSpec, t float64, i, n int) Pose
}

var effectRegistry = map[string]effectDef{
	"bounce":   {length: lenBounce, eval: evalBounce},
	"beat":     {length: lenBeat, eval: evalBeat},
	"wiggle":   {length: lenWiggle, eval: evalWiggle},
	"shake":    {length: lenShake, eval: evalShake},
	"rotate":   {length: lenRotate, eval: evalRotate},
	"flip":     {length: lenFlip, eval: evalFlip},
	"orbit":    {length: lenOrbit, eval: evalOrbit},
	"draw":     {length: lenDraw, eval: evalDraw},
	"variable": {loop: true, length: lenVariable, eval: evalVariable},
	"from":     {length: lenFrom, eval: evalFrom},
	"keys":     {length: lenKeys, eval: evalKeys},
	"turn":     {loop: true, length: lenTurn, eval: evalTurn},
	"leaf":     {length: lenLeaf, eval: evalLeaf},
	"scan":     {length: lenScan, eval: evalScan},
}

func lenBounce(p FXSpec, n int) float64 {
	if p.By && n > 1 {
		return 720 + float64(n-1)*optFloat(p.Stagger, 90)
	}
	return 720
}

func evalBounce(p FXSpec, t float64, i, _ int) Pose {
	out := identityPose()
	stagger := 0.0
	if p.By {
		stagger = float64(i) * optFloat(p.Stagger, 90)
	}
	u := (t - stagger) / 1000
	amp := optFloat(p.Amp, 1.6)
	lift := impulse(u-0.07, 1.9, 0.45)
	pre := 0.0
	if u > 0 && u < 0.07 {
		pre = math.Sin(math.Pi * u / 0.07)
	}
	land := impulse(u-0.07, 3.8, 0.5)
	if p.Dir == "down" {
		out.Y = amp * lift
	} else {
		out.Y = -amp * max(lift, -0.35)
	}
	out.SY = 1 - 0.07*pre + 0.03*max(land, -0.6)
	out.SX = 1 + 0.04*pre
	return out
}

func lenBeat(FXSpec, int) float64 { return 760 }

func evalBeat(p FXSpec, t float64, _, _ int) Pose {
	out := identityPose()
	amp := optFloat(p.Amp, 0.12)
	pulse := func(c float64) float64 {
		u := (t - c) / 200
		if u <= 0 || u >= 1 {
			return 0
		}
		s := math.Sin(math.Pi * u)
		return s * s
	}
	tail := impulse((t-420)/1000, 3, 0.5)
	out.S = 1 + amp*pulse(0) + amp*0.7*pulse(240) + 0.015*max(0, tail)
	return out
}

func lenWiggle(p FXSpec, _ int) float64 { return 1000 + optFloat(p.Delay, 0) }

func evalWiggle(p FXSpec, t float64, _, _ int) Pose {
	out := identityPose()
	u := (t - optFloat(p.Delay, 0)) / 1000
	if u > 0 {
		hz := optFloat(p.HZ, 3)
		env := math.Exp(-u*3.6) * clamp01(u/0.05)
		out.R = optFloat(p.Deg, 10) * env * math.Sin(motionTau*hz*u)
	}
	return out
}

func lenShake(p FXSpec, _ int) float64 { return optFloat(p.MS, 520) }

func evalShake(p FXSpec, t float64, _, _ int) Pose {
	out := identityPose()
	L := optFloat(p.MS, 520)
	u := t / L
	amp := 0.7
	if p.X.set && len(p.X.values) > 0 {
		amp = p.X.values[0]
	}
	out.X = amp * math.Sin(motionTau*7*u) * math.Sin(math.Pi*clamp01(u))
	return out
}

func lenRotate(p FXSpec, _ int) float64 {
	if math.Abs(optFloat(p.Deg, 360)) >= 180 {
		return 1050
	}
	return 820
}

func evalRotate(p FXSpec, t float64, _, _ int) Pose {
	out := identityPose()
	u := t / 1000
	deg := optFloat(p.Deg, 360)
	hz, z, L := 1.9, 0.5, 820.0
	if math.Abs(deg) >= 180 {
		hz, z, L = 1.25, 0.62, 1050.0
	}
	out.R = deg * (1 - settle(u, hz, z))
	if dip := optFloat(p.Dip, 0); dip != 0 {
		out.S = 1 - dip*clamp01(t/50)*clamp01((L-t)/260)
	}
	return out
}

func lenFlip(p FXSpec, _ int) float64 { return 820 * optFloat(p.Turns, 1) }

func evalFlip(p FXSpec, t float64, _, _ int) Pose {
	out := identityPose()
	turns := optFloat(p.Turns, 1)
	L := 820 * turns
	out.SX = math.Cos(motionTau * turns * easeInOutCubic(t/L))
	return out
}

func lenOrbit(p FXSpec, _ int) float64 { return 700 * optFloat(p.Turns, 1) }

func evalOrbit(p FXSpec, t float64, _, _ int) Pose {
	out := identityPose()
	turns := optFloat(p.Turns, 1)
	L := 700 * turns
	q := motionTau * turns * easeInOutCubic(t/L)
	R := optFloat(p.Radius, 0.9)
	out.X = R * math.Sin(q)
	out.Y = R * (math.Cos(q) - 1) * 0.9
	return out
}

func lenDraw(p FXSpec, n int) float64 {
	return 380 + float64(max(0, n-1))*optFloat(p.Stagger, 150) + 40
}

func evalDraw(p FXSpec, t float64, i, _ int) Pose {
	out := identityPose()
	u := (t - float64(i)*optFloat(p.Stagger, 150)) / 380
	out.W = easeOutCubic(u)
	out.HasW = true
	return out
}

func lenVariable(p FXSpec, n int) float64 {
	return 120 + float64(n)*optFloat(p.Step, 160) + 460
}

func evalVariable(p FXSpec, t float64, i, n int) Pose {
	out := identityPose()
	out.HasA = true
	step := optFloat(p.Step, 160)
	P := 120 + float64(n)*step + 460
	q := math.Mod(max(0, t), P)
	const dim = 0.25
	if q < 120 {
		out.A = 1 - (1-dim)*clamp01(q/120)
		return out
	}
	on := q - 120 - float64(i)*step
	if p.Mode != "iterative" {
		if on < 0 {
			out.A = dim
		} else {
			out.A = dim + (1-dim)*clamp01(on/120)
		}
		return out
	}
	out.A = evalVariableIterative(q, on, step, P, dim)
	return out
}

func evalVariableIterative(q, on, step, period, dim float64) float64 {
	lit := 0.0
	if on >= 0 {
		if on < step*1.5 {
			lit = clamp01(on / 120)
		} else {
			lit = 1 - clamp01((on-step*1.5)/120)
		}
	}
	back := 0.0
	if q > period-140 {
		back = clamp01((q - (period - 140)) / 120)
	}
	return dim + (1-dim)*max(lit, back)
}

func lenFrom(p FXSpec, n int) float64 {
	extra := 0.0
	if p.By && n > 1 {
		extra = float64(n-1) * optFloat(p.Stagger, 80)
	}
	return 760 + optFloat(p.Delay, 0) + extra
}

func evalFrom(p FXSpec, t float64, i, _ int) Pose {
	out := identityPose()
	stagger := 0.0
	if p.By {
		stagger = float64(i) * optFloat(p.Stagger, 80)
	}
	u := (t - optFloat(p.Delay, 0) - stagger) / 1000
	k := settle(max(0, u), optFloat(p.HZ, 2.2), optFloat(p.Z, 0.55))
	applyFromScalar(&out.X, p.X, 0, k)
	applyFromScalar(&out.Y, p.Y, 0, k)
	applyFromScalar(&out.R, p.R, 0, k)
	applyFromScalar(&out.S, p.S, 1, k)
	applyFromScalar(&out.SX, p.SX, 1, k)
	applyFromScalar(&out.SY, p.SY, 1, k)
	if p.GX.set {
		out.GX, out.HasGX = 1+(p.GX.values[0]-1)*k, true
	}
	if p.GY.set {
		out.GY, out.HasGY = 1+(p.GY.values[0]-1)*k, true
	}
	if p.A.set {
		out.A, out.HasA = p.A.values[0]+(1-p.A.values[0])*easeOutCubic(u/0.18), true
	}
	return out
}

func applyFromScalar(dst *float64, s floatSeries, rest, k float64) {
	if s.set {
		*dst = rest + (s.values[0]-rest)*k
	}
}

func lenKeys(p FXSpec, _ int) float64 {
	if p.MS != nil && *p.MS > 0 {
		return *p.MS + motionHome*1000
	}
	extra := 0.0
	if p.By {
		extra = 70
	}
	return 190 + float64(maxKeyCount(p)-1)*motionSeg + motionHome*1000 + extra
}

type keyEvalCtx struct {
	t, goMs float64
	ghost   bool
}

func (k keyEvalCtx) apply(dst *float64, has *bool, series floatSeries, rest float64, isAlpha bool) {
	if !series.set || len(series.values) == 0 {
		return
	}
	*dst = evalKeySeries(series.values, rest, k.t, k.goMs, isAlpha, k.ghost)
	if has != nil {
		*has = true
	}
}

func evalKeys(p FXSpec, t float64, i, _ int) Pose {
	out := identityPose()
	if p.By {
		t -= float64(i) * optFloat(p.Stagger, 70)
	}
	goMs := 190 + float64(maxKeyCount(p)-1)*motionSeg
	if p.MS != nil && *p.MS > 0 {
		goMs = *p.MS
	}
	ctx := keyEvalCtx{t: t, goMs: goMs, ghost: p.Ghost}
	ctx.apply(&out.X, nil, p.X, 0, false)
	ctx.apply(&out.Y, nil, p.Y, 0, false)
	ctx.apply(&out.R, nil, p.R, 0, false)
	ctx.apply(&out.S, nil, p.S, 1, false)
	ctx.apply(&out.SX, nil, p.SX, 1, false)
	ctx.apply(&out.SY, nil, p.SY, 1, false)
	ctx.apply(&out.GX, &out.HasGX, p.GX, 1, false)
	ctx.apply(&out.GY, &out.HasGY, p.GY, 1, false)
	ctx.apply(&out.A, &out.HasA, p.A, 1, true)
	return out
}

func evalKeySeries(v []float64, rest, t, goMs float64, isAlpha, ghost bool) float64 {
	home := rest
	if isAlpha && ghost {
		home = 0
	}
	if t <= 0 {
		return home
	}
	last := v[len(v)-1]
	if t >= goMs {
		if isAlpha {
			return last + (home-last)*easeOutCubic((t-goMs)/(motionHome*600))
		}
		return rest + (last-rest)*settle((t-goMs)/1000, 2.2, 0.55)
	}
	pts := make([]float64, 0, len(v)+1)
	pts = append(pts, home)
	pts = append(pts, v...)
	seg := goMs / float64(len(v))
	a, b := keyRunSpan(pts, min(len(v)-1, int(math.Floor(t/seg))))
	u := (t - float64(a)*seg) / (float64(b-a) * seg)
	if a == 0 {
		return pts[a] + (pts[b]-pts[a])*easeOutCubic(u)
	}
	return pts[a] + (pts[b]-pts[a])*easeInOutCubic(u)
}

func keyRunSpan(pts []float64, idx int) (int, int) {
	way := func(q int) int {
		if diff := pts[q+1] - pts[q]; diff > 0 {
			return 1
		} else if diff < 0 {
			return -1
		}
		return 0
	}
	a, b := idx, idx+1
	d := way(a)
	if d == 0 {
		return a, b
	}
	for a > 0 && way(a-1) == d {
		a--
	}
	for b < len(pts)-1 && way(b) == d {
		b++
	}
	return a, b
}

func maxKeyCount(p FXSpec) int {
	k := 1
	for _, s := range []floatSeries{p.X, p.Y, p.R, p.S, p.SX, p.SY, p.GX, p.GY, p.A} {
		if len(s.values) > k {
			k = len(s.values)
		}
	}
	return k
}

func lenTurn(p FXSpec, _ int) float64 { return optFloat(p.MS, 1100) }

func evalTurn(p FXSpec, t float64, i, _ int) Pose {
	out := identityPose()
	if i >= len(p.At) {
		return out
	}
	L := optFloat(p.MS, 1100)
	rad := math.Pi / 180
	at := p.At[i]
	q := at + optFloat(p.Step, 60)*(math.Mod(max(0, t), L)/L)
	e0, e1 := 70.0, 90.0
	if len(p.Edge) >= 2 {
		e0, e1 = p.Edge[0], p.Edge[1]
	}
	off := math.Abs(math.Mod(q+540, 360) - 180)
	if denom := math.Sin(at * rad); math.Abs(denom) > 1e-6 {
		out.GX, out.HasGX = math.Sin(q*rad)/denom, true
	}
	out.A, out.HasA = 1-clamp01((off-e0)/(e1-e0)), true
	return out
}

func lenLeaf(p FXSpec, n int) float64 {
	return optFloat(p.MS, 560) + float64(max(0, n-1))*optFloat(p.Stagger, 200)
}

func evalLeaf(p FXSpec, t float64, i, _ int) Pose {
	out := identityPose()
	out.HasA = true
	u := (t - float64(i)*optFloat(p.Stagger, 200)) / optFloat(p.MS, 560)
	if u <= 0 || u >= 1 {
		out.A = 0
		return out
	}
	out.A = 1
	v := math.Cos(math.Pi * easeInOutCubic(u))
	if p.Axis == "y" {
		out.GY, out.HasGY = v, true
	} else {
		out.GX, out.HasGX = v, true
	}
	return out
}

func lenScan(p FXSpec, _ int) float64 {
	return 2*optFloat(p.MS, 460) + optFloat(p.Hold, 200) + 120
}

func evalScan(p FXSpec, t float64, i, _ int) Pose {
	out := identityPose()
	S, H := optFloat(p.MS, 460), optFloat(p.Hold, 200)
	vertical := p.Axis == "y"
	p0, p1 := optFloat(p.X0, 3), optFloat(p.X1, 21)
	if vertical {
		p0, p1 = optFloat(p.Y0, 3), optFloat(p.Y1, 21)
	}
	back := t >= S+H
	pos := scanPos(t, S, H, p0, p1, back)
	if i > 0 {
		if vertical {
			out.ClipY, out.HasClipY = pos, true
		} else {
			out.ClipX, out.HasClipX = pos, true
		}
		return out
	}
	out.HasA = true
	if back {
		out.A = clamp01((t-S-H)/90) * (1 - clamp01((t-2*S-H)/120))
	} else {
		out.A = clamp01(t/60) * (1 - clamp01((t-S+90)/90))
	}
	if vertical {
		out.Y = pos - 12
	} else {
		out.X = pos - 12
	}
	return out
}

func scanPos(t, s, h, p0, p1 float64, back bool) float64 {
	if t < s {
		return p1 + (p0-p1)*easeInOutCubic(t/s)
	}
	if back {
		return p0 + (p1-p0)*easeInOutCubic((t-s-h)/s)
	}
	return p0
}
