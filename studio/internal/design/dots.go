package design

import (
	"fmt"
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/dots"
	"inferyard/studio/internal/l10n"
)

type DotMatrixOptions struct {
	Key         string
	Pattern     dots.PatternName
	CustomScene *dots.ScenePattern
	Lattice     dots.LatticeName
	CustomGrid  *dots.LatticeSpec
	Size        float32
	Grid        int
	Dot         dots.DotShape
	Color       s.Color
	Palette     []s.Color
	Glow, Floor *float64
	Speed       float64
	Value       float64
	Paused      bool
	Active      *bool
	Enter       bool
	Morph       dots.MorphName
	FPS         float32
	Label       string
	Decorative  bool
}

type dotMatrixState struct {
	initialized, active, morphing, hasStart, wasPause bool
	patternKey, latticeKey, lookSig                   string
	color, fromColor                                  s.Color
	outcome                                           dots.Outcome
	staticT                                           float64
	target, display                                   *dots.Track
	morphEndMs, startMs, pausedAt, lastIn             float64
}

type dotMatrixCache struct {
	seq     uint64
	entries map[string]*struct {
		state    dotMatrixState
		lastUsed uint64
	}
}

func lookupDotMatrixState(key string) *dotMatrixState {
	cache := windowState("design.dots_matrix_states", func() dotMatrixCache {
		return dotMatrixCache{entries: map[string]*struct {
			state    dotMatrixState
			lastUsed uint64
		}{}}
	})
	if cache == nil {
		return nil
	}
	cache.seq++
	if ent, ok := cache.entries[key]; ok {
		ent.lastUsed = cache.seq
		return &ent.state
	}
	if len(cache.entries) >= 128 {
		var oldestKey string
		var oldestSeq uint64
		first := true
		for k, v := range cache.entries {
			if first || v.lastUsed < oldestSeq {
				oldestKey, oldestSeq, first = k, v.lastUsed, false
			}
		}
		if !first {
			delete(cache.entries, oldestKey)
		}
	}
	ent := &struct {
		state    dotMatrixState
		lastUsed uint64
	}{lastUsed: cache.seq}
	cache.entries[key] = ent
	return &ent.state
}

func DotLoaderGrid(size float32) int {
	if size >= 26 {
		return 7
	}
	return pick(size >= 14, 5, 3)
}

func DotStatusGrid(size float32) int { return pick(size >= 24, 7, 5) }

func DotLoader(pattern dots.PatternName, size float32, color s.Color, label string) ui.Element {
	if pattern == dots.PatternTyping {
		return DotTyping(size, color, label)
	}
	if pattern == dots.PatternEqualizer {
		return DotEqualizer("", size, color, label)
	}
	return DotMatrix(DotMatrixOptions{Pattern: pattern, Lattice: dots.LatticeCircle, Size: size, Grid: DotLoaderGrid(size), Color: color, Label: label, Decorative: label == ""})
}

func DotTyping(size float32, color s.Color, label string) ui.Element {
	floor := 0.25
	return DotMatrix(DotMatrixOptions{Pattern: dots.PatternTyping, Lattice: dots.LatticeCapsule, Size: max(size, 10), Grid: 3, Color: color, Floor: &floor, Label: label, Decorative: label == ""})
}

func DotEqualizer(key string, size float32, color s.Color, label string) ui.Element {
	return DotMatrix(DotMatrixOptions{Key: key, Pattern: dots.PatternEqualizer, Lattice: dots.LatticeRounded, Size: max(size, 15), Grid: 5, Color: color, Label: label, Decorative: label == ""})
}

func DotStatusMorph(key string, pattern dots.PatternName, size float32, color s.Color, label string) ui.Element {
	return DotProgressMorph(key, pattern, 0, size, color, label)
}

func DotProgressMorph(key string, pattern dots.PatternName, value float64, size float32, color s.Color, label string) ui.Element {
	return DotMatrix(DotMatrixOptions{Key: key, Pattern: pattern, Lattice: dots.LatticeCircle, Size: size, Grid: DotStatusGrid(size), Color: color, Value: value, Morph: dots.MorphFly, Label: label, Decorative: label == ""})
}

func DotProgressRing(key string, value float64, size float32, color s.Color, label string) ui.Element {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return DotProgressMorph(key, dots.PatternOrbit, 0, size, color, label)
	}
	return DotProgressMorph(key, dots.PatternProgressRing, dots.Clamp01(value), size, color, label)
}

func dotDefaultLabel(outcome dots.Outcome) string {
	loc := ContextLocale()
	switch outcome {
	case dots.OutcomeSuccess:
		return l10n.T(loc, "common.dots.success")
	case dots.OutcomeFailure:
		return l10n.T(loc, "common.dots.failure")
	default:
		return l10n.T(loc, "common.dots.loading")
	}
}

func dotTimeMs(tm time.Time) float64 { return float64(tm.UnixMicro()) / 1000.0 }

func dotTrackProgress(tr *dots.Track, hasStart bool, startMs, nowMs, speed float64) float64 {
	if tr == nil || tr.DurationMs <= 0 {
		return 0
	}
	if !hasStart {
		at := (nowMs * speed) / tr.DurationMs
		return at - math.Floor(at)
	}
	return dots.Clamp01(((nowMs - startMs) * speed) / tr.DurationMs)
}

func DotMatrix(opts DotMatrixOptions) ui.Element {
	c, t := ui.Current(), TokensOf()
	prefs, dark := ui.Untrack(c.Preferences), ui.Untrack(c.Theme).Dark
	reduced, highContrast := prefs.ReduceMotion, prefs.HighContrast
	size := pick(opts.Size >= 8, opts.Size, float32(20))

	scene := opts.CustomScene
	var patternKey string
	if scene != nil {
		patternKey = pick(scene.Key != "", scene.Key, fmt.Sprintf("custom-%p", scene))
	} else {
		scene = dots.PatternOf(pick(opts.Pattern != "", opts.Pattern, dots.PatternOrbit))
		patternKey = scene.Key
	}
	var lattice *dots.Lattice
	if opts.CustomGrid != nil {
		lattice = dots.LatticeOf(*opts.CustomGrid)
	} else {
		density := opts.Grid
		if density <= 0 {
			density = dots.DensityFor(float64(size), pick(scene.Most > 0, scene.Most, 9))
		}
		lattice = dots.LatticeFor(pick(opts.Lattice != "", opts.Lattice, dots.LatticeSquare), density)
	}
	box, pitch := dots.BoxOf(lattice, float64(size)), dots.PitchOf(lattice, float64(size))
	shape, dotSpec := dots.LookupDot(opts.Dot)
	glow, floorScale, speed, active, input := 0.0, 1.0, pick(opts.Speed > 0, opts.Speed, 1.0), true, dots.Clamp01(opts.Value)
	if opts.Glow != nil {
		glow = dots.Clamp01(*opts.Glow)
	}
	if opts.Floor != nil {
		floorScale = dots.Clamp01(*opts.Floor)
	}
	if opts.Active != nil {
		active = *opts.Active
	}
	morphKind := pick(opts.Morph != "", opts.Morph, dots.MorphWave)
	color := opts.Color
	if color.A == 0 {
		color = pick(len(opts.Palette) > 0 && opts.Palette[0].A > 0, func() s.Color {
			if len(opts.Palette) > 0 {
				return opts.Palette[0]
			}
			return t.Color.FgPrimary
		}(), t.Color.FgPrimary)
	}
	var palette []s.Color
	if len(opts.Palette) > 1 {
		palette = append([]s.Color(nil), opts.Palette[:min(8, len(opts.Palette))]...)
	}

	el := ui.Box().Style(s.Width(float32(box.Width)), s.Height(float32(box.Height)), s.NoShrink(true))
	if opts.Key != "" {
		el.Key(opts.Key)
	}
	if opts.Decorative {
		el.Role(ui.RoleNone)
	} else {
		lbl := pick(opts.Label != "", opts.Label, dotDefaultLabel(scene.Outcome))
		if scene.Outcome != dots.OutcomeNone {
			el.Role(ui.RoleStatus).Label(lbl)
		} else {
			el.Role(ui.RoleProgress).Range(0, 1, pick(scene.InputSteps > 1, input, -1.0)).Label(lbl)
		}
	}

	var st *dotMatrixState
	if opts.Key != "" {
		st = lookupDotMatrixState(opts.Key)
	}
	if st == nil {
		st = &dotMatrixState{}
	}
	nowMs := dotTimeMs(c.Now())
	lookSig := fmt.Sprintf("%.2f:%s:%.2f:%.2f", size, shape, glow, floorScale)
	var target *dots.Track
	if active {
		target = dots.BakeTrack(scene, lattice)
	} else {
		target = dots.DarkTrack(lattice, scene.DurationMs)
	}

	startMorph := func(from dots.Showing, fromCol s.Color) {
		morphed := dots.MorphTrack(from, target, dots.MorphOptions{NowMs: nowMs, Speed: speed, Kind: morphKind, DurationMs: dots.DefaultMorphDurationMs, Input: input})
		st.display, st.morphing, st.hasStart, st.startMs, st.morphEndMs, st.fromColor = morphed, true, true, nowMs, nowMs+morphed.DurationMs/speed, fromCol
	}
	if !st.initialized {
		*st = dotMatrixState{initialized: true, patternKey: patternKey, latticeKey: lattice.Key, active: active, color: color, lookSig: lookSig, outcome: scene.Outcome, staticT: scene.StaticPhase(), target: target, lastIn: input}
		if opts.Enter && active && !reduced && morphKind != dots.MorphNone {
			startMorph(dots.Showing{Track: dots.DarkTrack(lattice, scene.DurationMs), HasStart: true, StartMs: nowMs, Input: input}, s.Color{})
		} else {
			st.display, st.hasStart, st.startMs = target, target.Once, nowMs
		}
	} else {
		if st.morphing && nowMs >= st.morphEndMs && !st.target.Once {
			st.display, st.morphing, st.hasStart, st.fromColor = st.target, false, false, s.Color{}
		}
		contentChanged := st.patternKey != patternKey || st.latticeKey != lattice.Key || st.active != active
		colorChanged, lookChanged := st.color != color, st.lookSig != lookSig
		if contentChanged || colorChanged || lookChanged {
			if !opts.Decorative && st.patternKey != patternKey && scene.Outcome != dots.OutcomeNone && c != nil {
				c.Announce(dotDefaultLabel(scene.Outcome))
			}
			if !reduced && !opts.Paused && morphKind != dots.MorphNone && !lookChanged && st.display != nil {
				startMorph(dots.Showing{Track: st.display, HasStart: st.hasStart, StartMs: st.startMs, Input: st.lastIn}, pick(colorChanged, st.color, s.Color{}))
			} else {
				st.display, st.morphing, st.hasStart, st.startMs, st.fromColor = target, false, target.Once, nowMs, s.Color{}
			}
			st.patternKey, st.latticeKey, st.active, st.color, st.lookSig, st.outcome, st.staticT, st.target = patternKey, lattice.Key, active, color, lookSig, scene.Outcome, scene.StaticPhase(), target
		}
		st.lastIn = input
	}
	if opts.Paused && !st.wasPause {
		st.pausedAt = dotTrackProgress(st.display, st.hasStart, st.startMs, nowMs, speed)
	}
	st.wasPause = opts.Paused

	el.Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 || st.display == nil {
			return
		}
		drawNowMs := dotTimeMs(p.Now())
		if st.morphing && drawNowMs >= st.morphEndMs && !st.target.Once {
			st.display, st.morphing, st.hasStart, st.fromColor = st.target, false, false, s.Color{}
		}
		tr := st.display
		var prog float64
		switch {
		case reduced:
			prog = pick(tr.Once, 1.0, st.staticT)
		case opts.Paused:
			prog = st.pausedAt
		default:
			prog = dotTrackProgress(tr, st.hasStart, st.startMs, drawNowMs, speed)
			if !tr.Once || prog < 1.0 {
				fps := opts.FPS
				if fps <= 0 {
					fps = pick(st.morphing || tr.Once, float32(30), float32(20))
				}
				p.AnimationFrameRate(fps)
			}
		}
		floorAlpha := float32(dots.FloorOf(pitch, dark) * floorScale)
		if highContrast && floorScale > 0 {
			floorAlpha = max(floorAlpha, 0.20)
		}
		baseSide := float32(pitch * dotSpec.Fill)
		paintDot := func(cx, cy, side float32, col s.Color) {
			if side > 0 && col.A > 0 {
				p.Fill(ui.Rect{X: cx - side/2, Y: cy - side/2, W: side, H: side}, col, side*float32(dotSpec.Form.Corner))
			}
		}
		for dot := range tr.Lattice.Count {
			px, py := dots.PlaceOf(tr.Lattice, dot)
			cx, cy := r.X+float32(px)*r.W, r.Y+float32(py)*r.H
			if floorAlpha > 0.004 {
				paintDot(cx, cy, baseSide, color.Alpha(floorAlpha))
			}
			light := dots.LevelAt(tr, dot, prog, input)
			if light <= 0.005 {
				continue
			}
			grow := 1.0
			if tr.Scale != nil {
				if grow = dots.ValueAt(tr, dots.ChannelScale, dot, prog, input) * dots.ScaleMax; grow <= 0.01 {
					continue
				}
			}
			side := baseSide * float32(grow)
			turn := float32(0)
			if tr.Angle != nil {
				turn = float32(dots.ValueAt(tr, dots.ChannelAngle, dot, prog, input) * 360)
			}
			dotCol := color
			if tr.Tint != nil && len(palette) > 1 {
				pos := dots.Clamp01(dots.ValueAt(tr, dots.ChannelTint, dot, prog, input)) * float64(len(palette)-1)
				lo := int(math.Floor(pos))
				hi := min(lo+1, len(palette)-1)
				dotCol = pick(lo == hi, palette[lo], palette[lo].MixOklab(palette[hi], float32(pos-float64(lo))))
			}
			if tr.Hue != nil && st.fromColor.A > 0 {
				dotCol = st.fromColor.MixOklab(dotCol, float32(dots.ValueAt(tr, dots.ChannelHue, dot, prog, input)))
			}
			drawLit := func() {
				if glow > 0 && !highContrast && light > 0.08 {
					ta := float32(min(1.0, pick(dark, dots.HaloTightDark, dots.HaloTightLight)*glow*light))
					wa := float32(min(1.0, pick(dark, dots.HaloWideDark, dots.HaloWideLight)*glow*light))
					rect, corner := ui.Rect{X: cx - side/2, Y: cy - side/2, W: side, H: side}, side*float32(dotSpec.Form.Corner)
					if wb := float32(pitch * dots.HaloWideReach * glow); wb > 0.25 && wa > 0.01 {
						p.Shadow(rect, corner, 0, 0, wb, 0, dotCol.Alpha(wa*0.55))
					}
					if tb := float32(pitch * dots.HaloTightReach * glow); tb > 0.2 && ta > 0.01 {
						p.Shadow(rect, corner, 0, 0, tb, 0, dotCol.Alpha(ta*0.75))
					}
				}
				paintDot(cx, cy, side, dotCol.Alpha(float32(light)))
				if core := dots.CoreOf(light); core > 0.01 {
					coreCol := pick(dark, dotCol.MixOklab(s.RGB(255, 255, 255), float32(1-dots.CoreColorDark)), dotCol.MixOklab(s.RGB(0, 0, 0), float32(1-dots.CoreColorLight)))
					paintDot(cx, cy, side, coreCol.Alpha(float32(core)))
				}
			}
			if turn != 0 {
				p.Transform(ui.Rotation(turn).Around(cx, cy), drawLit)
			} else {
				drawLit()
			}
		}
	})
	return el
}
