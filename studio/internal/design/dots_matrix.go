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

const (
	defaultDotMatrixSize = float32(20)
	defaultDotMatrixGlow = 0.72
	reducedMotionLoopPos = 0.25
	maxDotMatrixStates   = 128
)

type dotMatrixStateCache struct {
	seq     uint64
	entries map[string]*dotMatrixCacheEntry
}

type dotMatrixCacheEntry struct {
	state    dotMatrixState
	lastUsed uint64
}

func lookupDotMatrixState(key string) *dotMatrixState {
	cache := windowState("design.dots_matrix_states", func() dotMatrixStateCache {
		return dotMatrixStateCache{entries: map[string]*dotMatrixCacheEntry{}}
	})
	if cache == nil {
		return nil
	}
	if cache.entries == nil {
		cache.entries = map[string]*dotMatrixCacheEntry{}
	}
	cache.seq++
	if ent, ok := cache.entries[key]; ok {
		ent.lastUsed = cache.seq
		return &ent.state
	}
	if len(cache.entries) >= maxDotMatrixStates {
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
	ent := &dotMatrixCacheEntry{lastUsed: cache.seq}
	cache.entries[key] = ent
	return &ent.state
}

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
	Glow        *float64
	Floor       *float64
	Speed       float64
	Value       float64
	Paused      bool
	Active      *bool
	Enter       bool
	Morph       dots.MorphName
	Label       string
	Decorative  bool
}

type dotMatrixState struct {
	initialized bool
	patternKey  string
	latticeKey  string
	active      bool
	color       s.Color
	lookSig     string
	outcome     dots.Outcome

	target     *dots.Track
	display    *dots.Track
	morphing   bool
	morphEndMs float64
	fromColor  s.Color

	hasStart bool
	startMs  float64
	pausedAt float64
	wasPause bool
	lastIn   float64
}

func DotLoaderGrid(size float32) int {
	switch {
	case size >= 26:
		return 7
	case size >= 15:
		return 5
	default:
		return 3
	}
}

func DotStatusGrid(size float32) int {
	if size >= 24 {
		return 7
	}
	return 5
}

func DotLoader(pattern dots.PatternName, size float32, color s.Color, label string) ui.Element {
	return DotMatrix(DotMatrixOptions{
		Pattern:    pattern,
		Lattice:    dots.LatticeCircle,
		Size:       size,
		Grid:       DotLoaderGrid(size),
		Color:      color,
		Label:      label,
		Decorative: label == "",
	})
}

func DotStatusMorph(key string, pattern dots.PatternName, size float32, color s.Color, label string) ui.Element {
	return DotProgressMorph(key, pattern, 0, size, color, label)
}

func DotProgressMorph(key string, pattern dots.PatternName, value float64, size float32, color s.Color, label string) ui.Element {
	return DotMatrix(DotMatrixOptions{
		Key:        key,
		Pattern:    pattern,
		Lattice:    dots.LatticeCircle,
		Size:       size,
		Grid:       DotStatusGrid(size),
		Color:      color,
		Value:      value,
		Morph:      dots.MorphFly,
		Label:      label,
		Decorative: label == "",
	})
}

func DotProgressRing(key string, value float64, size float32, color s.Color, label string) ui.Element {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return DotProgressMorph(key, dots.PatternOrbit, 0, size, color, label)
	}
	return DotProgressMorph(key, dots.PatternProgressRing, dots.Clamp01(value), size, color, label)
}

func resolveDotScene(opts DotMatrixOptions) (string, *dots.ScenePattern) {
	if opts.CustomScene != nil {
		key := opts.CustomScene.Key
		if key == "" {
			key = fmt.Sprintf("custom-%p", opts.CustomScene)
		}
		return key, opts.CustomScene
	}
	name := opts.Pattern
	if name == "" {
		name = dots.PatternOrbit
	}
	scene := dots.PatternOf(name)
	return scene.Key, scene
}

func resolveDotLattice(opts DotMatrixOptions, scene *dots.ScenePattern, size float32) *dots.Lattice {
	if opts.CustomGrid != nil {
		return dots.LatticeOf(*opts.CustomGrid)
	}
	layout := opts.Lattice
	if layout == "" {
		layout = dots.LatticeSquare
	}
	density := opts.Grid
	if density <= 0 {
		most := scene.Most
		if most <= 0 {
			most = 9
		}
		density = dots.DensityFor(float64(size), most)
	}
	return dots.LatticeFor(layout, density)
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

func dotTimeMs(tm time.Time) float64 {
	return float64(tm.UnixMicro()) / 1000.0
}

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
	c := ui.Current()
	t := TokensOf()
	prefs := ui.Untrack(c.Preferences)
	reduced := prefs.ReduceMotion
	highContrast := prefs.HighContrast
	dark := ui.Untrack(c.Theme).Dark

	size := opts.Size
	if size < 8 {
		size = defaultDotMatrixSize
	}
	patternKey, scene := resolveDotScene(opts)
	lattice := resolveDotLattice(opts, scene, size)
	box := dots.BoxOf(lattice, float64(size))
	pitch := dots.PitchOf(lattice, float64(size))

	shape, dotSpec := dots.LookupDot(opts.Dot)
	glow := defaultDotMatrixGlow
	if opts.Glow != nil {
		glow = dots.Clamp01(*opts.Glow)
	}
	floorScale := 1.0
	if opts.Floor != nil {
		floorScale = dots.Clamp01(*opts.Floor)
	}
	speed := opts.Speed
	if speed <= 0 {
		speed = 1.0
	}
	active := true
	if opts.Active != nil {
		active = *opts.Active
	}
	input := dots.Clamp01(opts.Value)
	morphKind := opts.Morph
	if morphKind == "" {
		morphKind = dots.MorphWave
	}

	color := opts.Color
	if color.A == 0 {
		if len(opts.Palette) > 0 && opts.Palette[0].A > 0 {
			color = opts.Palette[0]
		} else {
			color = t.Color.FgPrimary
		}
	}
	var palette []s.Color
	if len(opts.Palette) > 1 {
		limit := min(8, len(opts.Palette))
		palette = append([]s.Color(nil), opts.Palette[:limit]...)
	}

	el := ui.Box().Style(s.Width(float32(box.Width)), s.Height(float32(box.Height)), s.NoShrink(true))
	if opts.Key != "" {
		el.Key(opts.Key)
	}
	if opts.Decorative {
		el.Role(ui.RoleNone)
	} else {
		label := opts.Label
		if label == "" {
			label = dotDefaultLabel(scene.Outcome)
		}
		if scene.Outcome != dots.OutcomeNone {
			el.Role(ui.RoleStatus).Label(label)
		} else {
			progressVal := -1.0
			if scene.InputSteps > 1 {
				progressVal = input
			}
			el.Role(ui.RoleProgress).Range(0, 1, progressVal).Label(label)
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

	updateDotMatrixState(st, dotStateUpdate{
		patternKey: patternKey,
		latticeKey: lattice.Key,
		active:     active,
		enter:      opts.Enter,
		paused:     opts.Paused,
		reduced:    reduced,
		decorative: opts.Decorative,
		color:      color,
		lookSig:    lookSig,
		outcome:    scene.Outcome,
		target:     target,
		morphKind:  morphKind,
		nowMs:      nowMs,
		speed:      speed,
		input:      input,
		durationMs: scene.DurationMs,
	})

	paintCfg := dotPaintConfig{
		state:        st,
		dotSpec:      dotSpec,
		shape:        shape,
		pitch:        pitch,
		box:          box,
		color:        color,
		palette:      palette,
		glow:         glow,
		floorScale:   floorScale,
		speed:        speed,
		input:        input,
		paused:       opts.Paused,
		reduced:      reduced,
		highContrast: highContrast,
		dark:         dark,
	}
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		paintDotMatrix(p, r, paintCfg)
	})
	return el
}

type dotStateUpdate struct {
	patternKey string
	latticeKey string
	active     bool
	enter      bool
	paused     bool
	reduced    bool
	decorative bool
	color      s.Color
	lookSig    string
	outcome    dots.Outcome
	target     *dots.Track
	morphKind  dots.MorphName
	nowMs      float64
	speed      float64
	input      float64
	durationMs float64
}

func updateDotMatrixState(st *dotMatrixState, u dotStateUpdate) {
	c := ui.Current()
	if !st.initialized {
		st.initialized = true
		st.patternKey = u.patternKey
		st.latticeKey = u.latticeKey
		st.active = u.active
		st.color = u.color
		st.lookSig = u.lookSig
		st.outcome = u.outcome
		st.target = u.target
		st.lastIn = u.input
		if u.enter && u.active && !u.reduced && u.morphKind != dots.MorphNone {
			darkStart := dots.DarkTrack(u.target.Lattice, u.durationMs)
			morphed := dots.MorphTrack(
				dots.Showing{Track: darkStart, HasStart: true, StartMs: u.nowMs, Input: u.input},
				u.target,
				dots.MorphOptions{NowMs: u.nowMs, Speed: u.speed, Kind: u.morphKind, DurationMs: dots.DefaultMorphDurationMs, Input: u.input},
			)
			st.display = morphed
			st.morphing = true
			st.hasStart = true
			st.startMs = u.nowMs
			st.morphEndMs = u.nowMs + morphed.DurationMs/u.speed
		} else {
			st.display = u.target
			st.morphing = false
			st.hasStart = u.target.Once
			st.startMs = u.nowMs
		}
	} else {
		if st.morphing && u.nowMs >= st.morphEndMs && !st.target.Once {
			st.display = st.target
			st.morphing = false
			st.hasStart = false
			st.fromColor = s.Color{}
		}
		contentChanged := st.patternKey != u.patternKey || st.latticeKey != u.latticeKey || st.active != u.active
		colorChanged := st.color != u.color
		lookChanged := st.lookSig != u.lookSig
		if contentChanged || colorChanged || lookChanged {
			if !u.decorative && st.patternKey != u.patternKey && u.outcome != dots.OutcomeNone && c != nil {
				c.Announce(dotDefaultLabel(u.outcome))
			}
			canMorph := !u.reduced && !u.paused && u.morphKind != dots.MorphNone && !lookChanged && st.display != nil
			if canMorph {
				prevShowing := dots.Showing{
					Track:    st.display,
					HasStart: st.hasStart,
					StartMs:  st.startMs,
					Input:    st.lastIn,
				}
				fromCol := s.Color{}
				if colorChanged {
					fromCol = st.color
				}
				morphed := dots.MorphTrack(prevShowing, u.target, dots.MorphOptions{
					NowMs:      u.nowMs,
					Speed:      u.speed,
					Kind:       u.morphKind,
					DurationMs: dots.DefaultMorphDurationMs,
					Input:      u.input,
				})
				st.display = morphed
				st.morphing = true
				st.hasStart = true
				st.startMs = u.nowMs
				st.morphEndMs = u.nowMs + morphed.DurationMs/u.speed
				st.fromColor = fromCol
			} else {
				st.display = u.target
				st.morphing = false
				st.hasStart = u.target.Once
				st.startMs = u.nowMs
				st.fromColor = s.Color{}
			}
			st.patternKey = u.patternKey
			st.latticeKey = u.latticeKey
			st.active = u.active
			st.color = u.color
			st.lookSig = u.lookSig
			st.outcome = u.outcome
			st.target = u.target
		}
		st.lastIn = u.input
	}

	if u.paused && !st.wasPause {
		st.pausedAt = dotTrackProgress(st.display, st.hasStart, st.startMs, u.nowMs, u.speed)
	}
	st.wasPause = u.paused
}
