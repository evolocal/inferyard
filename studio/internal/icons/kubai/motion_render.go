package kubai

import (
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	lineStrokeWidth = 2.0
	lineGap         = 0.5*lineStrokeWidth + 0.75
	lineOccExpand   = lineStrokeWidth/2 + lineGap
)

type iconMotionState struct {
	iconName    string
	spec        *MotionSpec
	specLoaded  bool
	wasHovered  bool
	wasDisabled bool
	playing     bool
	startedAt   time.Time
	stopAtMs    float64
}

// Icon renders a Kubai icon that plays its Line motion recipe on hover.
// When trigger is provided, hover state is read from trigger (e.g. an enclosing
// button or nav row) so hovering anywhere on the control animates the icon.
// At rest, under ReduceMotion, or for non-Kubai SVGs, it renders the static *ui.SVG
// without decoding or compiling motion specs.
func Icon(fn func() *ui.SVG, size float32, color style.Color, trigger ...ui.Element) ui.Element {
	return IconWithHover(fn, size, color, style.Color{}, trigger...)
}

// IconWithHover renders a Kubai icon that plays its Line motion recipe on hover
// and switches foreground color to hoverColor while hovered (when hoverColor is set).
func IconWithHover(fn func() *ui.SVG, size float32, color, hoverColor style.Color, trigger ...ui.Element) ui.Element {
	box := ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Role(ui.RoleNone)
	if fn == nil {
		return box
	}
	svg := fn()
	if svg == nil {
		return box
	}
	name, ok := NameOf(svg)
	if !ok {
		return renderStaticIcon(box, svg, size, color)
	}

	st := &iconMotionState{iconName: name}
	trigHovered := false
	if len(trigger) > 0 && trigger[0].Valid() {
		trigger[0].OnHover(func(in bool) {
			trigHovered = in
			box.Repaint()
		})
	}
	hasHoverColor := hoverColor.IsSet() && hoverColor.A > 0
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		disabled := p.Disabled()
		hovered := !disabled && (trigHovered || p.Hovered())
		targetColor := color
		if hovered && hasHoverColor {
			targetColor = hoverColor
		}
		drawColor := targetColor
		if !drawColor.IsSet() || drawColor.A == 0 {
			drawColor = p.Theme().Text
		} else {
			drawColor = p.Theme().Resolve(drawColor)
		}
		if p.ReduceMotion() || disabled {
			st.wasHovered = false
			st.playing = false
			st.stopAtMs = 0
			p.Icon(svg, r, drawColor)
			return
		}
		rising := hovered && !st.wasHovered
		st.wasHovered = hovered
		if !st.playing && !rising {
			p.Icon(svg, r, drawColor)
			return
		}
		if !st.specLoaded {
			st.specLoaded = true
			st.spec = SpecByName(name)
		}
		spec := st.spec
		if spec == nil || !spec.HasMotion() {
			st.playing = false
			p.Icon(svg, r, drawColor)
			return
		}
		now := p.Now()
		if rising {
			st.startPlayback(spec, now)
		}
		elapsedMs := max(0, float64(now.Sub(st.startedAt).Microseconds())/1000.0)
		if motionFinished(spec, st, hovered, elapsedMs) {
			st.playing = false
			st.stopAtMs = 0
			p.Icon(svg, r, drawColor)
			return
		}
		p.RepaintNext()
		spec.Paint(p, r, elapsedMs, drawColor)
	})
	return box
}

func (st *iconMotionState) startPlayback(spec *MotionSpec, now time.Time) {
	if st.playing && spec.Loops() {
		return
	}
	st.playing = true
	st.startedAt = now
	st.stopAtMs = 0
}

func motionFinished(spec *MotionSpec, st *iconMotionState, hovered bool, elapsedMs float64) bool {
	span := spec.DurationMs()
	if !spec.Loops() {
		return elapsedMs >= span
	}
	if hovered {
		st.stopAtMs = 0
		return false
	}
	if st.stopAtMs == 0 {
		st.stopAtMs = math.Ceil(max(elapsedMs, 1)/span) * span
	}
	return elapsedMs >= st.stopAtMs-16
}

func renderStaticIcon(box ui.Element, svg *ui.SVG, size float32, color style.Color) ui.Element {
	box.Children(func() {
		attrs := []style.Attr{style.Width(size), style.Height(size)}
		if color.IsSet() && color.A > 0 {
			attrs = append(attrs, style.TextColor(color))
		}
		ui.Icon(svg).Style(attrs...).Role(ui.RoleNone)
	})
	return box
}

// Paint draws one animated frame of the icon at elapsedMs into r using col.
func (s *MotionSpec) Paint(p *ui.Painter, r ui.Rect, elapsedMs float64, col style.Color) {
	if s == nil || r.W <= 0 || r.H <= 0 || col.A == 0 {
		return
	}
	scale := min(r.W, r.H) / 24
	if scale <= 0 {
		return
	}
	ox := r.X + (r.W-24*scale)/2
	oy := r.Y + (r.H-24*scale)/2
	poses := s.Eval(elapsedMs)

	allPose, hasAll := poses["all"]
	if !hasAll {
		allPose = identityPose()
	}

	viewTF := ui.Scaling(scale, scale).Then(ui.Translation(ox, oy))
	p.Transform(viewTF.Around(0, 0), func() {
		drawAll := func() {
			for i := range s.Layers {
				s.paintLayer(p, i, poses, allPose, col)
			}
		}
		applyPoseTransform(p, allPose, drawAll)
	})
}

func (s *MotionSpec) paintLayer(p *ui.Painter, idx int, poses map[string]Pose, allPose Pose, baseCol style.Color) {
	layer := &s.Layers[idx]
	lp, ok := poses[layer.Key]
	if !ok {
		lp = identityPose()
	}
	alpha, visible := resolveLayerAlpha(layer, lp, allPose)
	if !visible {
		return
	}
	wProgress, hasW, drawVisible := resolveLayerProgress(lp, allPose)
	if !drawVisible {
		return
	}
	col := baseCol
	if alpha < 0.999 {
		col = baseCol.Alpha(float32(alpha))
	}
	drawWithPose := func() {
		path := layerPathForPose(layer, lp, allPose, hasW, wProgress)
		applyPoseClip(p, lp, func() {
			applyPoseTransform(p, lp, func() {
				drawLayerGeometry(p, layer, path, col)
			})
		})
	}
	if len(layer.occluders) > 0 {
		p.ClipPath(s.occlusionClipPath(layer.occluders, poses), drawWithPose)
		return
	}
	drawWithPose()
}

func resolveLayerAlpha(layer *LayerSpec, lp, allPose Pose) (float64, bool) {
	alpha := 1.0
	if allPose.HasA {
		alpha *= clamp01(allPose.A)
	}
	if lp.HasA {
		alpha *= clamp01(lp.A)
	} else if layer.Ghost {
		return 0, false
	}
	return alpha, alpha > 0.001
}

func resolveLayerProgress(lp, allPose Pose) (float64, bool, bool) {
	w, hasW := 1.0, false
	if allPose.HasW {
		w, hasW = min(w, clamp01(allPose.W)), true
	}
	if lp.HasW {
		w, hasW = min(w, clamp01(lp.W)), true
	}
	return w, hasW, !hasW || w >= 0.01
}

func drawLayerGeometry(p *ui.Painter, layer *LayerSpec, path *ui.Path, col style.Color) {
	if path == nil {
		return
	}
	drawRaw := func() {
		if layer.Kind == "solid" {
			p.FillPath(path, col)
			return
		}
		sc := layer.SC
		if sc <= 0 {
			sc = 1
		}
		sw := float32(math.Round((lineStrokeWidth/sc)*1000) / 1000)
		p.StrokePath(path, sw, col)
	}
	if layer.hasBaseTF {
		p.Transform(layer.baseTF.Around(0, 0), drawRaw)
		return
	}
	drawRaw()
}

func layerPathForPose(layer *LayerSpec, lp, allPose Pose, hasW bool, wProgress float64) *ui.Path {
	gx, gy, origin, bent := resolveLayerBend(lp, allPose)
	if !bent && !hasW {
		return layer.path
	}
	d := layer.D
	if bent {
		d = scalePathData(d, gx, gy, origin[0], origin[1])
	}
	p, err := ui.ParsePath(d)
	if err != nil {
		return layer.path
	}
	if layer.Butt {
		p.Cap(ui.ButtCap).Join(ui.RoundJoin)
	} else {
		p.Cap(ui.RoundCap).Join(ui.RoundJoin)
	}
	if hasW {
		p.Trim(0, float32(clamp01(wProgress)))
	}
	return p
}

func resolveLayerBend(lp, allPose Pose) (float64, float64, [2]float64, bool) {
	src := allPose
	if lp.HasGX || lp.HasGY {
		src = lp
	}
	gx, gy := 1.0, 1.0
	if src.HasGX {
		gx = src.GX
	}
	if src.HasGY {
		gy = src.GY
	}
	origin := [2]float64{12, 12}
	if src.HasOrigin {
		origin = src.Origin
	}
	bent := math.Abs(gx-1) > 1e-6 || math.Abs(gy-1) > 1e-6
	return gx, gy, origin, bent
}

func (s *MotionSpec) occlusionClipPath(occluders []int, poses map[string]Pose) *ui.Path {
	var clip ui.Path
	clip.FillRule(ui.EvenOdd)
	clip.MoveTo(-12, -12).LineTo(36, -12).LineTo(36, 36).LineTo(-12, 36).Close()
	for _, j := range occluders {
		occ := &s.Layers[j]
		op, ok := poses[occ.Key]
		if !ok {
			op = identityPose()
		}
		dx, dy := float32(op.X), float32(op.Y)
		b := occ.bounds
		if occ.isCircle {
			cx := b.X + b.W/2 + dx
			cy := b.Y + b.H/2 + dy
			rad := max(b.W, b.H)/2 + float32(lineOccExpand)
			clip.Circle(cx, cy, rad)
			continue
		}
		x := b.X - float32(lineOccExpand) + dx
		y := b.Y - float32(lineOccExpand) + dy
		w := b.W + 2*float32(lineOccExpand)
		h := b.H + 2*float32(lineOccExpand)
		rad := min(min(w, h)/2, min(b.W, b.H)*0.28+float32(lineOccExpand))
		addRoundedRect(&clip, x, y, w, h, rad)
	}
	return &clip
}

func addRoundedRect(p *ui.Path, x, y, w, h, r float32) {
	if r < 0 {
		r = 0
	}
	r = min(r, min(w/2, h/2))
	const k = float32(0.55228475)
	c := r * k
	p.MoveTo(x+r, y)
	p.LineTo(x+w-r, y)
	p.CubeTo(x+w-r+c, y, x+w, y+r-c, x+w, y+r)
	p.LineTo(x+w, y+h-r)
	p.CubeTo(x+w, y+h-r+c, x+w-r+c, y+h, x+w-r, y+h)
	p.LineTo(x+r, y+h)
	p.CubeTo(x+r-c, y+h, x, y+h-r+c, x, y+h-r)
	p.LineTo(x, y+r)
	p.CubeTo(x, y+r-c, x+r-c, y, x+r, y)
	p.Close()
}

func applyPoseTransform(p *ui.Painter, pose Pose, fn func()) {
	sx := pose.S * pose.SX
	sy := pose.S * pose.SY
	if math.Abs(pose.X) < 1e-6 && math.Abs(pose.Y) < 1e-6 &&
		math.Abs(pose.R) < 1e-6 && math.Abs(sx-1) < 1e-6 && math.Abs(sy-1) < 1e-6 {
		fn()
		return
	}
	ox, oy := float32(12), float32(12)
	if pose.HasOrigin {
		ox, oy = float32(pose.Origin[0]), float32(pose.Origin[1])
	}
	tf := ui.Scaling(float32(sx), float32(sy)).
		Then(ui.Rotation(float32(pose.R))).
		Then(ui.Translation(float32(pose.X), float32(pose.Y)))
	p.Transform(tf.Around(ox, oy), fn)
}

func applyPoseClip(p *ui.Painter, pose Pose, fn func()) {
	if !pose.HasClipX && !pose.HasClipY {
		fn()
		return
	}
	w, h := float32(36), float32(36)
	if pose.HasClipX {
		w = float32(max(0, pose.ClipX+6))
	}
	if pose.HasClipY {
		h = float32(max(0, pose.ClipY+6))
	}
	p.Clip(ui.Rect{X: -6, Y: -6, W: w, H: h}, 0, fn)
}
