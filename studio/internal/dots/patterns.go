package dots

import "math"

type Outcome string

const (
	OutcomeNone    Outcome = ""
	OutcomeSuccess Outcome = "success"
	OutcomeFailure Outcome = "failure"
)

type PatternName string

const (
	PatternOrbit        PatternName = "orbit"
	PatternSpinner      PatternName = "spinner"
	PatternPulse        PatternName = "pulse"
	PatternScan         PatternName = "scan"
	PatternRadar        PatternName = "radar"
	PatternEqualizer    PatternName = "equalizer"
	PatternTyping       PatternName = "typing"
	PatternHelix        PatternName = "helix"
	PatternHeartbeat    PatternName = "heartbeat"
	PatternProgressRing PatternName = "progressRing"
	PatternCheck        PatternName = "check"
	PatternCross        PatternName = "cross"
)

type sampleState struct {
	t, input, u, v, unit, width, height float64
	index, col                          int
}

type sampleFunc func(s *sampleState) float64

type ScenePattern struct {
	Key              string
	DurationMs       float64
	Most, InputSteps int
	Once             bool
	StaticT          float64
	Outcome          Outcome
	light, tint      sampleFunc
}

func (p *ScenePattern) StaticPhase() float64 {
	if p == nil {
		return 0.25
	}
	if p.Once {
		return 1.0
	}
	if p.StaticT > 0 {
		return Clamp01(p.StaticT)
	}
	return 0.25
}

func coverage(d, unit float64) float64 { return Clamp01(0.75 - d/unit) }

func pulseWave(low, high, t, beats float64) float64 {
	return mix(low, high, 0.5-math.Cos(tau*t*beats)/2)
}

func paint(d, unit, light, glow float64) float64 {
	sd := d/unit - 0.25
	fill := Clamp01(0.5 - sd)
	if glow > 0 && sd > 0 {
		fill = max(fill, math.Exp(-sd/glow)*0.45)
	}
	return fill * light
}

func withFit(fn sampleFunc) sampleFunc {
	return func(s *sampleState) float64 {
		scale := min(s.width, s.height)
		if scale == 0 {
			scale = 1
		}
		f := *s
		f.u, f.v, f.unit, f.width, f.height = s.u/scale, s.v/scale, s.unit/scale, s.width/scale, s.height/scale
		return fn(&f)
	}
}

func withTrail(length float64, samples int, fn sampleFunc) sampleFunc {
	return func(s *sampleState) float64 {
		light, savedT := fn(s), s.t
		for step := 1; step <= samples; step++ {
			s.t = wrap(savedT-(length*float64(step))/float64(samples), 1)
			light = max(light, fn(s)*math.Pow(1-float64(step)/float64(samples+1), 1.6))
		}
		s.t = savedT
		return light
	}
}

var (
	heartbeatPts = []Point{{-1, 0}, {-0.35, 0}, {-0.2, -0.25}, {-0.08, 0.75}, {0.06, -0.95}, {0.2, 0.3}, {0.32, 0}, {1, 0}}
	checkPts     = []Point{{-0.58, 0.02}, {-0.16, 0.44}, {0.6, -0.42}}
	crossPts     = [2][]Point{{{-0.5, -0.5}, {0.5, 0.5}}, {{0.5, -0.5}, {-0.5, 0.5}}}
)

var builtinPatterns = map[PatternName]*ScenePattern{
	PatternOrbit: {
		Key: "orbit", DurationMs: 1400, StaticT: 0.18,
		light: withFit(withTrail(0.3, 8, func(s *sampleState) float64 {
			cx, cy := math.Sin(s.t*tau)*0.62, -math.Cos(s.t*tau)*0.62
			return paint(min(math.Hypot(s.u-cx, s.v-cy), math.Hypot(s.u+cx, s.v+cy))-0.17, s.unit, 1, 0)
		})),
	},
	PatternSpinner: {
		Key: "spinner", DurationMs: 1600, StaticT: 0.35,
		light: withFit(func(s *sampleState) float64 {
			const growth = 3.9
			sweep, tailBump := 0.5+growth*easeInOut(s.t*2), 0.0
			if s.t > 0.5 {
				k := easeInOut((s.t - 0.5) * 2)
				sweep, tailBump = (0.5+growth)-growth*k, growth*k
			}
			tail := s.t*(tau*2-growth) + tailBump
			return paint(sdArc(s.u, s.v, 0.62, tail+sweep*0.5, sweep)-0.13, s.unit, 1, 0)
		}),
	},
	PatternPulse: {
		Key: "pulse", DurationMs: 1800, StaticT: 0.30,
		light: withFit(func(s *sampleState) float64 {
			r := math.Hypot(s.u, s.v)
			ring := func(off float64) float64 {
				k := wrap(s.t+off, 1)
				return paint(math.Abs(r-(0.08+k*0.92))-0.15, s.unit, math.Pow(1-k, 0.8), 0)
			}
			return max(ring(0), ring(0.5))
		}),
	},
	PatternScan: {
		Key: "scan", DurationMs: 1800, StaticT: 0.25,
		light: withTrail(0.14, 6, func(s *sampleState) float64 {
			pos := -1 + 2*easeInOut(s.t*2)
			if s.t > 0.5 {
				pos = 1 - 2*easeInOut((s.t-0.5)*2)
			}
			return paint(sdBox(s.u-pos*(s.width+s.unit), s.v, s.unit*0.45, s.height+s.unit), s.unit, 1, 0)
		}),
	},
	PatternRadar: {
		Key: "radar", DurationMs: 2000, StaticT: 0.15,
		light: withFit(func(s *sampleState) float64 {
			r := math.Hypot(s.u, s.v)
			behind := wrap(s.t*tau-wrap(angleOf(s.u, s.v), tau), tau)
			beam := coverage(min(behind, tau-behind)*r, s.unit)
			wake := 0.7 * math.Pow(Clamp01(1-behind/(math.Pi*0.9)), 3)
			return Clamp01(Clamp01(0.5+(0.95-r)/s.unit) * max(beam, wake))
		}),
	},
	PatternEqualizer: {
		Key: "equalizer", DurationMs: 1600, StaticT: 0.35,
		light: func(s *sampleState) float64 {
			level := 0.12 + 0.78*math.Pow(math.Abs(noise3(float64(s.col)*1.7, 0.3, s.t*5, 5)), 1.6)
			top := s.height - level*2*(s.height+s.unit*0.5)
			return Clamp01(0.5 + (s.v-top)/s.unit)
		},
	},
	PatternTyping: {
		Key: "typing", DurationMs: 1400, StaticT: 0.36,
		light: func(s *sampleState) float64 {
			wide := s.width > s.height*1.35
			xStep := pickFloat(wide, s.width*0.66, min(0.55, s.width*0.55))
			yBase := pickFloat(wide, s.height, 0)
			yLift := pickFloat(wide, s.height*2.0, min(0.42, s.height*0.9))
			rad := pickFloat(wide, s.unit*0.25, 0.2)
			d := math.Inf(1)
			for i := 0; i < 3; i++ {
				hop := math.Sin(math.Pi * min(1.0, wrap(s.t-float64(i)*0.14, 1)/0.45))
				vDot := yBase - hop*hop*yLift
				d = min(d, math.Hypot(s.u-float64(i-1)*xStep, s.v-vDot)-rad)
			}
			return paint(d, s.unit, 1, 0)
		},
	},
	PatternHelix: {
		Key: "helix", DurationMs: 2000, StaticT: 0.20,
		light: func(s *sampleState) float64 {
			phase := s.t*tau + s.v*2.6
			strand, depth := math.Sin(phase)*min(0.7, s.width*0.8), 0.45*math.Cos(phase)
			a := coverage(math.Abs(s.u-strand)-s.unit*0.3, s.unit) * (0.55 + depth)
			b := coverage(math.Abs(s.u+strand)-s.unit*0.3, s.unit) * (0.55 - depth)
			return Clamp01(max(a, b))
		},
	},
	PatternHeartbeat: {
		Key: "heartbeat", DurationMs: 1800, StaticT: 0.48,
		light: withTrail(0.3, 12, func(s *sampleState) float64 {
			pt := pointAlong(heartbeatPts, s.t)
			return paint(math.Hypot(s.u-pt[0]*s.width, s.v-pt[1]*s.height)-s.unit*0.45, s.unit, 1, 0)
		}),
	},
	PatternProgressRing: {
		Key: "progressRing", DurationMs: 1600, InputSteps: 33, StaticT: 0.25,
		light: withFit(func(s *sampleState) float64 {
			d := sdArc(s.u, s.v, 0.66, s.input*math.Pi, s.input*tau) - 0.12
			return paint(d, s.unit, 0.75+0.25*pulseWave(0, 1, s.t, 2), 0)
		}),
	},
	PatternCheck: {
		Key: "check", DurationMs: 900, Once: true, Outcome: OutcomeSuccess,
		light: withFit(func(s *sampleState) float64 {
			upTo := easeOut(Clamp01((s.t - 0.05) / 0.50))
			lit := 0.75 + 0.25*easeInOut(Clamp01(s.t/0.55))
			if s.t > 0.55 {
				lit = 1.0 - 0.08*easeInOut(Clamp01((s.t-0.55)/0.45))
			}
			return paint(sdPolyline(s.u, s.v, checkPts, upTo)-0.135, s.unit, lit, 0)
		}),
	},
	PatternCross: {
		Key: "cross", DurationMs: 900, Once: true, Outcome: OutcomeFailure,
		light: withFit(func(s *sampleState) float64 {
			late := max(0.0, s.t-0.6)
			x := s.u - math.Sin(late*40)*0.12*(1-easeOut(Clamp01(late/0.4)))
			d1 := sdPolyline(x, s.v, crossPts[0], easeOut(Clamp01((s.t-0.05)/0.30)))
			d2 := sdPolyline(x, s.v, crossPts[1], easeOut(Clamp01((s.t-0.30)/0.30)))
			return paint(min(d1, d2)-0.135, s.unit, 1, 0)
		}),
	},
}

func pickFloat(cond bool, a, b float64) float64 {
	if cond {
		return a
	}
	return b
}

func PatternOf(name PatternName) *ScenePattern {
	if p, ok := builtinPatterns[name]; ok {
		return p
	}
	return builtinPatterns[PatternOrbit]
}
