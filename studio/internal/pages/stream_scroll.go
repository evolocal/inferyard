package pages

import (
	"math"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type streamFollowState struct {
	scroll      ui.ScrollState
	autoFollow  bool
	initialized bool
	lastY       float32
	lastMaxY    float32
}

func (f *streamFollowState) sync(active bool) {
	if !f.initialized {
		f.initialized = true
		f.autoFollow = true
	}
	curY, curMaxY := f.scroll.Y, f.scroll.MaxY
	if curY < f.lastY-1 && curY < curMaxY-1 {
		f.autoFollow = false
	} else if curY > f.lastY+1 && curMaxY-curY <= 4 {
		f.autoFollow = true
	}
	f.lastY, f.lastMaxY = curY, curMaxY
	if active && f.autoFollow {
		f.scroll.ScrollTo(0, math.MaxFloat32, ui.Animation{})
	}
}

func (f *streamFollowState) jumpToLatest() {
	f.autoFollow = true
	f.scroll.ScrollTo(0, math.MaxFloat32, ui.Animation{})
}

func (f *streamFollowState) showJumpButton() bool {
	return !f.autoFollow && f.scroll.MaxY > 48 && (f.scroll.MaxY-f.scroll.Y) > 48
}

func renderJumpToLatestPill(c *ui.Context, key string, onClick func()) {
	t := tokens(c)
	jumpLabel := tr(c, "chat.action.scroll_bottom")
	ui.Row(c).Absolute().Left(0).Right(0).Bottom(10).Justify(ui.Center).PassThrough().Children(func() {
		btn := ui.ButtonBase(c.Key(key)).MinHeight(28).Padding(0, t.Space.Inset.ControlX, 0, t.Space.Inset.ControlCompact).
			AlignItems(ui.Center).Justify(ui.Center).
			Radius(t.Radius.Full).Background(t.Color.Elevated).Border(1, t.Color.BorderDefault).
			Label(jumpLabel)
		applyShadow(btn, t.Elevation.XS)
		if btn.Hovered() {
			btn.Background(t.Color.SurfaceHover).Border(1, t.Color.BorderStrong)
		}
		if btn.Clicked() && onClick != nil {
			onClick()
		}
		btn.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
				components.Icon(c, remixicon.ChevronDown).Size(13, 13).TextColor(t.Color.FgPrimary).Role(ui.RoleNone)
				ui.Text(c, jumpLabel).FontSize(t.Type.Caption).FontWeight(500).TextColor(t.Color.FgPrimary).SingleLine()
			})
		})
	})
}

func (s *viewState) syncCaseResponseBuffer(c *ui.Context, item caseDetailItem) *design.StreamBuffer {
	if item.IsReport {
		return nil
	}
	buf := s.streams.Sync(c, "case-resp-"+item.Key, design.StreamConfig{
		Effect: design.StreamEffectDecode,
		Unit:   design.StreamUnitLetter,
	}, item.Response, item.IsLiveStreaming)
	if item.StateKind != stateDanger && buf.ConsumeCompletionAnnouncement() {
		c.Announce(tr(c, "chat.status.response_ready"))
	}
	return buf
}

func renderStreamedScrollWrap(c *ui.Context, scrollKey string, buf *design.StreamBuffer, content func()) {
	wrap := ui.Box(c.Key("wrap-" + scrollKey)).FillWidth().Grow(1).MinHeight(0)
	follow := ui.Local(wrap, "follow", func() streamFollowState { return streamFollowState{} })
	follow.sync(buf.Streaming() || !buf.Settled())
	wrap.Children(func() {
		ui.Scroll(c.Key(scrollKey)).Fill().TrackScroll(&follow.scroll).Children(content)
		if follow.showJumpButton() {
			renderJumpToLatestPill(c, "jump-"+scrollKey, follow.jumpToLatest)
		}
	})
}

func renderStreamedBodyWithWait(
	c *ui.Context,
	key string,
	buf *design.StreamBuffer,
	font ui.Font,
	color ui.Color,
	waitLabel string,
) {
	t := tokens(c)
	reduced := !motionAnimated(c)
	visible := buf.VisibleText()
	hasVisible := strings.TrimSpace(visible) != ""
	showWait := buf.WaitActive(c.Now())
	ui.Box(c).FillWidth().MinWidth(0).Children(func() {
		if hasVisible {
			design.StreamText(c, visible, design.StreamTextOptions{
				Key:        key,
				Font:       font,
				Color:      color,
				Dark:       c.Theme().Dark,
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
				Dark:      c.Theme().Dark,
				Reduced:   reduced,
				Buffer:    buf,
				Overlayed: hasVisible,
			}
			if hasVisible {
				ui.Box(c).Absolute().Top(0).Left(0).PassThrough().Children(func() {
					design.StreamWaitIndicator(c, waitOpts)
				})
			} else {
				design.StreamWaitIndicator(c, waitOpts)
			}
		}
	})
}
