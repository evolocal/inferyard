package pages

import (
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type streamFollowState struct {
	scroll        *ui.ScrollState
	autoFollow    bool
	autoFollowSig *ui.Signal[bool]
	initialized   bool
	lastY         float32
	lastMaxY      float32
}

func newStreamFollowState() streamFollowState {
	return streamFollowState{
		scroll:        ui.NewScrollState(),
		autoFollow:    true,
		autoFollowSig: ui.NewSignal(true).OwnedWrite(),
		initialized:   true,
	}
}

func (f *streamFollowState) scrollState() *ui.ScrollState {
	if f.scroll == nil {
		f.scroll = ui.NewScrollState()
	}
	return f.scroll
}

func (f *streamFollowState) followSignal() *ui.Signal[bool] {
	if f.autoFollowSig == nil {
		initVal := f.autoFollow
		if !f.initialized {
			initVal = true
		}
		f.autoFollowSig = ui.NewSignal(initVal).OwnedWrite()
	}
	return f.autoFollowSig
}

func (f *streamFollowState) setAutoFollow(on bool) {
	f.autoFollow = on
	sig := f.followSignal()
	if sig.Peek() != on {
		sig.Set(on)
	}
}

func (f *streamFollowState) sync(active bool) {
	sc := f.scrollState()
	if !f.initialized {
		f.initialized = true
		f.setAutoFollow(true)
	}
	curY, curMaxY := ui.Untrack(sc.Y), ui.Untrack(sc.MaxY)
	if curY < f.lastY-1 && curY < curMaxY-1 {
		f.setAutoFollow(false)
	} else if curY > f.lastY+1 && curMaxY-curY <= 4 {
		f.setAutoFollow(true)
	}
	f.lastY, f.lastMaxY = curY, curMaxY
	if active && f.autoFollow {
		sc.ScrollTo(0, math.MaxFloat32)
	}
}

func (f *streamFollowState) watchScroll(active func() bool) {
	sc := f.scrollState()
	ui.Watch(func() [2]float32 { return [2]float32{sc.Y(), sc.MaxY()} }, func(cur, _ [2]float32) {
		curY, curMaxY := cur[0], cur[1]
		if curY < f.lastY-1 && curY < curMaxY-1 {
			f.setAutoFollow(false)
		} else if curY > f.lastY+1 && curMaxY-curY <= 4 {
			f.setAutoFollow(true)
		}
		f.lastY, f.lastMaxY = curY, curMaxY
		if active != nil && active() && f.autoFollow && curMaxY > curY+1 {
			sc.ScrollTo(0, math.MaxFloat32)
		}
	})
}

func (f *streamFollowState) jumpToLatest() {
	f.setAutoFollow(true)
	f.scrollState().ScrollTo(0, math.MaxFloat32)
}

func (f *streamFollowState) showJumpButton() bool {
	sc := f.scrollState()
	af := f.followSignal()
	maxY, y := sc.MaxY(), sc.Y()
	return !af.Get() && maxY > 48 && (maxY-y) > 48
}

func renderJumpToLatestPill(key string, onClick func()) {
	t := tokens()
	jumpLabel := tr("chat.action.scroll_bottom")
	ui.Row().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(10), style.Justify(style.Center)).PassThrough(true).Children(func() {
		btn := ui.ButtonBase().Key(key).Style(
			style.MinHeight(28),
			style.Padding(0, t.Space.Inset.ControlX, 0, t.Space.Inset.ControlCompact),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Radius(t.Radius.Full),
			style.Background(t.Color.Elevated),
			style.BorderWidth(1),
			style.BorderColor(t.Color.BorderDefault),
			style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong)),
		).Label(jumpLabel)
		applyShadow(btn, t.Elevation.XS)
		if onClick != nil {
			btn.OnClick(onClick)
		}
		btn.Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				design.Icon(remixicon.ChevronDown).Style(style.Width(13), style.Height(13), style.TextColor(t.Color.FgPrimary)).Role(ui.RoleNone)
				ui.Text(jumpLabel).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
			})
		})
	})
}

func (s *viewState) syncCaseResponseBuffer(item caseDetailItem) *design.StreamBuffer {
	c := ui.Current()
	if item.IsReport {
		return nil
	}
	buf := s.streams.Sync("case-resp-"+item.Key, design.StreamConfig{
		Effect: design.StreamEffectDecode,
		Unit:   design.StreamUnitLetter,
	}, item.Response, item.IsLiveStreaming)
	if item.StateKind != stateDanger && buf.ConsumeCompletionAnnouncement() {
		c.Announce(tr("chat.status.response_ready"))
	}
	return buf
}

type streamFollowKey struct {
	key string
}

func renderStreamedScrollWrap(scrollKey string, buf *design.StreamBuffer, content func()) {
	wrap := ui.Box().Key("wrap-"+scrollKey).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0))
	follow := pageWindowState(streamFollowKey{key: scrollKey}, newStreamFollowState)
	if follow == nil {
		st := newStreamFollowState()
		follow = &st
	}
	activeFn := func() bool { return buf != nil && (buf.Streaming() || !buf.Settled()) }
	follow.sync(activeFn())
	follow.watchScroll(activeFn)
	wrap.Children(func() {
		ui.ScrollView().Key(scrollKey).Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(follow.scrollState()).Children(content)
		ui.Show(follow.showJumpButton, func() {
			renderJumpToLatestPill("jump-"+scrollKey, follow.jumpToLatest)
		})
	})
}

func renderStreamedBodyWithWait(
	key string,
	buf *design.StreamBuffer,
	font ui.Font,
	color style.Color,
	waitLabel string,
) {
	c := ui.Current()
	t := tokens()
	dark := c != nil && ui.Untrack(c.Theme).Dark
	reduced := !motionAnimated()
	visible := buf.VisibleText()
	hasVisible := strings.TrimSpace(visible) != ""
	showWait := buf.WaitActive(c.Now())
	ui.Box().Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
		if hasVisible {
			design.StreamText(visible, design.StreamTextOptions{
				Key:        key,
				Font:       font,
				Color:      color,
				Dark:       dark,
				Reduced:    reduced,
				Selectable: true,
				Buffer:     buf,
			})
		}
		if showWait {
			waitOpts := design.StreamWaitOptions{
				Key:       key,
				Label:     waitLabel,
				Font:      ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 500},
				Ink:       t.Color.FgPrimary,
				Dark:      dark,
				Reduced:   reduced,
				Buffer:    buf,
				Overlayed: hasVisible,
			}
			if hasVisible {
				ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0)).PassThrough(true).Children(func() {
					design.StreamWaitIndicator(waitOpts)
				})
			} else {
				design.StreamWaitIndicator(waitOpts)
			}
		}
	})
}
