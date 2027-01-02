package pages

import (
	"net"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/remote"
)

const pairingTroubleshootingThreshold = 15 * time.Second

var pairingClock = time.Now

func pairingWaitExceedsTroubleshootingThreshold(sess *remote.PairingSession, now time.Time) bool {
	if sess == nil || sess.CreatedAt.IsZero() {
		return false
	}
	return now.Sub(sess.CreatedAt) > pairingTroubleshootingThreshold
}

func (v *viewState) renderPairingStatusStrip(sess *remote.PairingSession, active bool, stripH float32) {
	t, nd := design.TokensOf(), &v.nodes
	ti, nx, cap, fg1, fg2 := t.Space.Rel.Tight, t.Space.Inset.NestedX, t.Type.Caption, t.Color.FgPrimary, t.Color.FgSecondary
	design.ApplyMaterial(ui.Row().Key("pairing-status-strip").Style(dlFill, s.MinHeight(stripH), s.Align(s.Center), s.Gap(ti), s.Padding(t.Space.Inset.ControlY, nx), s.Radius(t.Radius.Control), siblingPositionTransition()), design.MaterialSunken).Children(func() {
		ndIf(active || nd.pairingLoading, func() {
			centerBox(16, 16, func() { ndDot(dots.PatternRadar, 16, stateCol(dlSA)) })
			ndIf(active && sess != nil, func() {
				truncText(trf("nodes.pairing.waiting", "code", sess.FormattedCode), cap, 400, fg1, true).Style(dlGrow)
				callIf(!sess.ExpiresAt.IsZero(), func() {
					c, exp, sec := ui.Current(), sess.ExpiresAt, time.Second
					tu := func(t time.Time) time.Duration { return t.Sub(pairingClock()) }
					fmtCD := func() string { r := max(0, int(tu(exp).Round(sec).Seconds())); return dlFmt("%02d:%02d", r/60, r%60) }
					cd := ui.NewSignal(fmtCD())
					callIf(c != nil, func() {
						cancel, tick, stopped, notifiedHelp, expD, ms10 := ndF(nil), ndF(nil), false, pairingWaitExceedsTroubleshootingThreshold(sess, pairingClock()), func() { cd.Set(""); v.notifyAsync() }, 10*time.Millisecond
						onTick := func() {
							cancel = nil
							callIf(!stopped, func() {
								cd.Set(fmtCD())
								callIf(!notifiedHelp && pairingWaitExceedsTroubleshootingThreshold(sess, pairingClock()), func() { notifiedHelp = true; v.notifyAsync() })
								tick()
							})
						}
						tick = func() {
							rem := tu(exp)
							sc := func() { cancel = c.After(min(rem+ms10, pick(rem%sec <= 0, sec, rem%sec)), onTick) }
							callIf(!stopped, func() { ndIf(rem <= 0, expD, sc) })
						}
						tick()
						ui.OnCleanup(func() { stopped = true; callIf(cancel != nil, func() { cancel(); cancel = nil }) })
					})
					ui.Textf("%s", cd).Style(s.FontSize(cap), s.TextColor(fg2), dlTN, dlNoSh)
				})
			}, func() { truncText(tr("common.dots.loading"), cap, 400, fg2, false).Style(dlGrow) })
		}, dlDo(func() { centerBox(16, 16, func() { decorIcon(remixicon.Clock, 15, stateCol(dlSW)) }) }, func() { mutedCaption(tr("nodes.pairing.expired")).Style(dlGrow, dlMin0) }))
		ndOIB(remixicon.RefreshCw, tr("nodes.pairing.refresh"), nd.pairingLoading, v.act(v.refreshNodePairing))
	})
}

func pairingSessionPort(sess *remote.PairingSession) string {
	if sess != nil {
		for _, addr := range sess.CandidateAddrs {
			if _, port, err := net.SplitHostPort(strings.TrimSpace(addr)); err == nil && port != "" {
				return port
			}
		}
	}
	return strconv.Itoa(remote.DefaultHubPort)
}

func (v *viewState) renderPairingTroubleshootingStrip(sess *remote.PairingSession, active bool) {
	show := active && pairingWaitExceedsTroubleshootingThreshold(sess, pairingClock())
	t := design.TokensOf()
	collapseReveal("pairing-troubleshoot-strip", show, t.Space.Rel.Atomic, func() {
		warnNoticeStrip(t.Space.Rel.Tight, func(acc s.Color) {
			ui.Row().Style(dlFM, s.Align(s.Start), s.Gap(t.Space.Rel.Tight)).Children(func() {
				ndBox(func() { decorIcon(remixicon.TriangleAlert, 15, acc) }, dlNoSh)
				vGrow(t.Space.Rel.Atomic, func() {
					ui.Text(tr("nodes.pairing.troubleshoot_title")).Style(s.FontSize(t.Type.Caption), s.FontWeight(600), s.TextColor(t.Color.FgPrimary))
					prettyText(trf("nodes.pairing.troubleshoot_body", "port", pairingSessionPort(sess))).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
					callIf(v.nodes.pairMode != 2, func() {
						inlineButton(design.ButtonSecondary, tr("nodes.pairing.troubleshoot_switch_tsnet")).
							Key("pairing-troubleshoot-tsnet-btn").
							Style(s.AlignSelf(s.Start)).
							OnClick(v.act(func() { v.nodes.pairMode = 2 }))
					})
				})
			})
		})
	})
}
