package pages

import (
	"inferyard/studio/internal/design"
	"strings"
	"time"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

// liveElapsedSignal parses startedAt (RFC3339Nano) and returns a local signal
// updated once per second via c.After with ui.OnCleanup cancellation, plus its
// initial formatted value. It never calls s.notify(), s.notifyAsync(), or
// notifyActiveView(), keeping live timers completely local to the text element.
func liveElapsedSignal(c *ui.Context, startedAt string, format func(time.Duration) string, nowFn func() time.Time) (*ui.Signal[string], string) {
	raw := strings.TrimSpace(startedAt)
	if raw == "" || format == nil {
		return nil, ""
	}
	started, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, ""
	}
	var wp weak.Pointer[ui.Context]
	if c != nil {
		wp = weak.Make(c)
	}
	readNow := func() time.Time {
		if nowFn != nil {
			if now := nowFn(); !now.IsZero() {
				return now
			}
		}
		if ctx := wp.Value(); ctx != nil {
			if now := ctx.Now(); !now.IsZero() {
				return now
			}
		}
		return time.Now()
	}
	elapsedAt := func(now time.Time) time.Duration {
		return max(time.Duration(0), now.Sub(started))
	}
	initial := format(elapsedAt(readNow()))
	if c == nil {
		return nil, initial
	}
	sig := ui.NewSignal(initial)
	var cancel func()
	stopped := false
	var schedule func()
	schedule = func() {
		if stopped {
			return
		}
		ctx := wp.Value()
		if ctx == nil {
			return
		}
		elapsed := elapsedAt(readNow())
		wait := max(time.Millisecond, time.Second-(elapsed%time.Second))
		cancel = ctx.After(wait, func() {
			cancel = nil
			if stopped {
				return
			}
			sig.Set(format(elapsedAt(readNow())))
			schedule()
		})
	}
	schedule()
	ui.OnCleanup(func() {
		stopped = true
		if cancel != nil {
			cancel()
			cancel = nil
		}
	})
	return sig, initial
}

// renderLiveElapsedText renders a single text element backed by liveElapsedSignal.
// When startedAt cannot be parsed or format is nil, it returns an invalid element.
func renderLiveElapsedText(startedAt string, format func(time.Duration) string, nowFn func() time.Time, attrs ...style.Attr) ui.Element {
	sig, initial := liveElapsedSignal(safeCurrentContext(), startedAt, format, nowFn)
	if sig != nil {
		return ui.Textf("%s", sig).Style(attrs...)
	}
	if initial != "" {
		return ui.Text(initial).Style(attrs...)
	}
	return ui.Element{}
}

func captionNumSignal(sig *ui.Signal[string]) ui.Element {
	t := design.TokensOf()
	return ui.Textf("%s", sig).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.FontFeatures("tnum"))
}

func (s *viewState) taskElapsedSignal(startedAt, prefix string) (*ui.Signal[string], string) {
	loc := design.ContextLocale()
	return liveElapsedSignal(safeCurrentContext(), startedAt, func(elapsed time.Duration) string {
		text := l10n.Tf(loc, "common.elapsed.running", "duration", formatElapsedDurationFor(loc, elapsed))
		if prefix != "" {
			return prefix + text
		}
		return text
	}, nil)
}
