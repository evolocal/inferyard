package dots

import (
	"math"
	"sync"
)

type Channel int

const (
	ChannelLight Channel = iota
	ChannelScale
	ChannelAngle
	ChannelTint
	ChannelHue

	bakeFPS  = 30.0
	ScaleMax = 1.6
)

func channelRest(ch Channel) float64 {
	if ch == ChannelScale {
		return 1.0 / ScaleMax
	}
	if ch == ChannelHue {
		return 1.0
	}
	return 0.0
}

type Track struct {
	Lattice                        *Lattice
	Frames, Steps                  int
	DurationMs                     float64
	Once                           bool
	Light, Scale, Angle, Tint, Hue []uint8
}

func (tr *Track) channelData(ch Channel) []uint8 {
	switch ch {
	case ChannelLight:
		return tr.Light
	case ChannelScale:
		return tr.Scale
	case ChannelAngle:
		return tr.Angle
	case ChannelTint:
		return tr.Tint
	case ChannelHue:
		return tr.Hue
	}
	return nil
}

type trackCacheKey struct {
	scene   *ScenePattern
	lattice string
}

var trackCache sync.Map

func BakeTrack(scene *ScenePattern, l *Lattice) *Track {
	if scene == nil {
		scene = PatternOf(PatternOrbit)
	}
	ck := trackCacheKey{scene: scene, lattice: l.Key}
	if hit, ok := trackCache.Load(ck); ok {
		return hit.(*Track)
	}
	actual, _ := trackCache.LoadOrStore(ck, bakeTrack(scene, l))
	return actual.(*Track)
}

func bakeTrack(scene *ScenePattern, l *Lattice) *Track {
	frames := max(2, int(math.Round((scene.DurationMs/1000.0)*bakeFPS)))
	steps := max(1, scene.InputSteps)
	size := steps * l.Count * frames
	light := make([]uint8, size)
	var tint []uint8
	if scene.tint != nil {
		tint = make([]uint8, size)
	}
	s := sampleState{unit: l.Unit, width: l.Width, height: l.Height}
	for unit := 0; unit < steps*l.Count; unit++ {
		step, dot := unit/l.Count, unit%l.Count
		s.index, s.col = dot, int(l.Xs[dot])
		s.u, s.v = float64(l.Us[dot]), float64(l.Vs[dot])
		s.input = 0
		if steps > 1 {
			s.input = float64(step) / float64(steps-1)
		}
		base := unit * frames
		for frame := 0; frame < frames; frame++ {
			if scene.Once {
				s.t = float64(frame) / float64(frames-1)
			} else {
				s.t = float64(frame) / float64(frames)
			}
			if scene.light != nil {
				light[base+frame] = quantize(scene.light(&s))
			}
			if tint != nil {
				tint[base+frame] = quantize(scene.tint(&s))
			}
		}
	}
	return &Track{Lattice: l, Frames: frames, DurationMs: scene.DurationMs, Once: scene.Once, Steps: steps, Light: light, Tint: tint}
}

func DarkTrack(l *Lattice, durationMs float64) *Track {
	if durationMs <= 0 {
		durationMs = 1000
	}
	return &Track{Lattice: l, Frames: 2, DurationMs: durationMs, Once: true, Steps: 1, Light: make([]uint8, l.Count*2)}
}

func ValueAt(tr *Track, ch Channel, dot int, t, input float64) float64 {
	data := tr.channelData(ch)
	if len(data) == 0 {
		return channelRest(ch)
	}
	frames, steps, count := tr.Frames, tr.Steps, tr.Lattice.Count
	a, b, share := 0, 0, 0.0
	if frames > 1 {
		if tr.Once {
			at := Clamp01(t) * float64(frames-1)
			from := int(math.Floor(at))
			a, b, share = min(from, frames-1), min(from+1, frames-1), Clamp01(at-float64(from))
		} else {
			at := (t - math.Floor(t)) * float64(frames)
			from := int(math.Floor(at))
			a, b, share = from%frames, (from+1)%frames, Clamp01(at-float64(from))
		}
	}
	sample := func(step int) float64 {
		base := (step*count + dot) * frames
		from := float64(data[base+a])
		return from + (float64(data[base+b])-from)*share
	}
	if steps <= 1 {
		return sample(0) / 255.0
	}
	at := Clamp01(input) * float64(steps-1)
	low, high := int(math.Floor(at)), min(int(math.Floor(at))+1, steps-1)
	lv := sample(low)
	if low == high {
		return lv / 255.0
	}
	return (lv + (sample(high)-lv)*Clamp01(at-float64(low))) / 255.0
}

func LevelAt(tr *Track, dot int, t, input float64) float64 {
	return ValueAt(tr, ChannelLight, dot, t, input)
}
