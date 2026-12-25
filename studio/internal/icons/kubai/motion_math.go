package kubai

import "math"

const (
	motionTau  = math.Pi * 2
	motionSeg  = 150.0
	motionHome = 0.42
)

// Pose holds the evaluated transform, alpha, stroke progress, and path bend for one layer group.
type Pose struct {
	X, Y      float64
	R         float64
	S, SX, SY float64
	GX, GY    float64
	HasGX     bool
	HasGY     bool
	A         float64
	HasA      bool
	W         float64
	HasW      bool
	ClipX     float64
	HasClipX  bool
	ClipY     float64
	HasClipY  bool
	Origin    [2]float64
	HasOrigin bool
}

func identityPose() Pose {
	return Pose{S: 1, SX: 1, SY: 1, GX: 1, GY: 1, A: 1, W: 1, Origin: [2]float64{12, 12}}
}

func mergeOptMul(dst *float64, dstSet *bool, src float64, srcSet bool) {
	if !srcSet {
		return
	}
	if *dstSet {
		*dst *= src
		return
	}
	*dst, *dstSet = src, true
}

func mergeOptMin(dst *float64, dstSet *bool, src float64, srcSet bool) {
	if !srcSet {
		return
	}
	if *dstSet {
		*dst = min(*dst, src)
		return
	}
	*dst, *dstSet = src, true
}

func mergePose(a, b Pose) Pose {
	out := a
	out.X += b.X
	out.Y += b.Y
	out.R += b.R
	out.S *= b.S
	out.SX *= b.SX
	out.SY *= b.SY
	mergeOptMul(&out.A, &out.HasA, b.A, b.HasA)
	mergeOptMin(&out.W, &out.HasW, b.W, b.HasW)
	mergeOptMul(&out.GX, &out.HasGX, b.GX, b.HasGX)
	mergeOptMul(&out.GY, &out.HasGY, b.GY, b.HasGY)
	mergeOptMin(&out.ClipX, &out.HasClipX, b.ClipX, b.HasClipX)
	mergeOptMin(&out.ClipY, &out.HasClipY, b.ClipY, b.HasClipY)
	if b.HasOrigin {
		out.Origin, out.HasOrigin = b.Origin, true
	}
	return out
}

type compiledFX struct {
	spec      FXSpec
	def       effectDef
	groups    [][]string
	lengthMs  float64
	loop      bool
	origin    [2]float64
	hasOrigin bool
}

func (s *MotionSpec) compileFX() {
	s.compiledFX = make([]compiledFX, 0, len(s.FX))
	s.durationMs = 0
	s.loops = false
	for _, fx := range s.FX {
		def, ok := effectRegistry[fx.Type]
		if !ok {
			continue
		}
		gs := fxGroups(fx)
		dur := def.length(fx, len(gs))
		origin, hasOrigin := s.resolveFXOrigin(fx, gs)
		s.compiledFX = append(s.compiledFX, compiledFX{
			spec:      fx,
			def:       def,
			groups:    gs,
			lengthMs:  dur,
			loop:      def.loop,
			origin:    origin,
			hasOrigin: hasOrigin,
		})
		if dur > s.durationMs {
			s.durationMs = dur
		}
		if def.loop {
			s.loops = true
		}
	}
}

func (s *MotionSpec) resolveFXOrigin(fx FXSpec, gs [][]string) ([2]float64, bool) {
	if fx.OBadge && len(gs) > 0 && len(gs[0]) > 0 {
		return s.layerCenter(gs[0][0]), true
	}
	if len(fx.Origin) >= 2 {
		return [2]float64{fx.Origin[0], fx.Origin[1]}, true
	}
	return [2]float64{}, false
}

// DurationMs returns the total one-shot duration (or single-cycle period if looping) in ms.
func (s *MotionSpec) DurationMs() float64 {
	if s == nil {
		return 0
	}
	return s.durationMs
}

// Loops reports whether any effect in this icon loops continuously while hovered.
func (s *MotionSpec) Loops() bool {
	return s != nil && s.loops
}

// HasMotion reports whether the icon defines at least one motion effect.
func (s *MotionSpec) HasMotion() bool {
	return s != nil && len(s.compiledFX) > 0 && s.durationMs > 0
}

// Eval evaluates all layer poses at elapsedMs since motion start.
func (s *MotionSpec) Eval(elapsedMs float64) map[string]Pose {
	if s == nil || len(s.compiledFX) == 0 {
		return nil
	}
	poses := make(map[string]Pose, len(s.Layers)+1)
	for _, cf := range s.compiledFX {
		for i, grp := range cf.groups {
			q := cf.def.eval(cf.spec, elapsedMs, i, len(cf.groups))
			if cf.hasOrigin {
				q.Origin, q.HasOrigin = cf.origin, true
			}
			for _, name := range grp {
				prev, ok := poses[name]
				if !ok {
					prev = identityPose()
				}
				poses[name] = mergePose(prev, q)
			}
		}
	}
	return poses
}

func fxGroups(spec FXSpec) [][]string {
	if spec.On.all || len(spec.On.groups) == 0 {
		return [][]string{{"all"}}
	}
	grouped := spec.By
	switch spec.Type {
	case "draw", "variable", "turn", "leaf", "scan":
		grouped = true
	}
	if grouped {
		return spec.On.groups
	}
	var flat []string
	for _, g := range spec.On.groups {
		flat = append(flat, g...)
	}
	return [][]string{flat}
}

func impulse(t, hz, z float64) float64 {
	if t <= 0 {
		return 0
	}
	w := motionTau * hz
	wd := w * math.Sqrt(1-z*z)
	tp := math.Atan(wd/(z*w)) / wd
	peak := math.Exp(-z*w*tp) * math.Sin(wd*tp)
	return (math.Exp(-z*w*t) * math.Sin(wd*t)) / peak
}

func settle(t, hz, z float64) float64 {
	if t <= 0 {
		return 1
	}
	w := motionTau * hz
	wd := w * math.Sqrt(1-z*z)
	return math.Exp(-z*w*t) * (math.Cos(wd*t) + ((z*w)/wd)*math.Sin(wd*t))
}

func easeOutCubic(u float64) float64 {
	c := 1 - clamp01(u)
	return 1 - c*c*c
}

func easeInOutCubic(u float64) float64 {
	u = clamp01(u)
	if u < 0.5 {
		return 4 * u * u * u
	}
	c := -2*u + 2
	return 1 - c*c*c/2
}

func clamp01(v float64) float64 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func optFloat(p *float64, fallback float64) float64 {
	if p == nil {
		return fallback
	}
	return *p
}
