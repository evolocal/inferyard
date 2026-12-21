package pages

import (
	"cmp"
	"context"
	"strings"
	"time"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/remote"
)

func (s *viewState) tsnetCurrentStatus() remote.TSNetStatus {
	st := s.nodes.tsnetStatus
	if st.State == "" && s.service != nil {
		st = s.service.TSNetStatus()
	}
	if st.State == "" {
		st.State = remote.TSNetStateDisabled
	}
	return st
}

func (s *viewState) setTSNetEnabled(enabled bool) {
	if s.nodes.tsnetBusy {
		return
	}
	fn := s.nodes.tsnetConfigureFn
	if fn == nil && s.service != nil {
		fn = s.service.ConfigureTSNet
	}
	if fn == nil {
		return
	}
	cur := s.tsnetCurrentStatus()
	applyResult := func(st remote.TSNetStatus, apiErr *core.ApiError) {
		s.nodes.tsnetBusy = false
		if apiErr != nil {
			s.enqueueErrorToast(tr("settings.tsnet.toast.failed"))
			if st.State != "" {
				s.nodes.tsnetStatus = st
			}
			return
		}
		s.nodes.tsnetStatus = st
		if enabled {
			s.enqueueStatusToast(tr("settings.tsnet.toast.enabled"))
		} else {
			s.enqueueStatusToast(tr("settings.tsnet.toast.disabled"))
		}
	}
	if s.isHeadlessNodeView() {
		st, apiErr := fn(remote.TSNetConfig{Enabled: enabled, ControlURL: cur.ControlURL})
		applyResult(st, apiErr)
		s.notify()
		return
	}
	s.nodes.tsnetBusy = true
	if enabled {
		s.nodes.tsnetStatus = remote.TSNetStatus{Enabled: true, State: remote.TSNetStateStarting, ControlURL: cur.ControlURL}
	} else {
		s.nodes.tsnetStatus = remote.TSNetStatus{State: remote.TSNetStateDisabled, ControlURL: cur.ControlURL}
	}
	s.notify()
	go func() {
		st, apiErr := fn(remote.TSNetConfig{Enabled: enabled, ControlURL: cur.ControlURL})
		s.updateViewIfActive(func() {
			applyResult(st, apiErr)
		})
	}()
}

func (s *viewState) logoutTSNet() {
	if s.nodes.tsnetBusy {
		return
	}
	fn := s.nodes.tsnetLogoutFn
	if fn == nil && s.service != nil {
		fn = s.service.LogoutTSNet
	}
	if fn == nil {
		return
	}
	applyResult := func(st remote.TSNetStatus, apiErr *core.ApiError) {
		s.nodes.tsnetBusy = false
		if apiErr != nil {
			s.enqueueErrorToast(tr("settings.tsnet.toast.failed"))
			return
		}
		s.nodes.tsnetStatus = st
		s.enqueueStatusToast(tr("settings.tsnet.toast.logged_out"))
	}
	if s.isHeadlessNodeView() {
		st, apiErr := fn(cmp.Or[context.Context](s.ctx, context.Background()))
		applyResult(st, apiErr)
		s.notify()
		return
	}
	s.nodes.tsnetBusy = true
	s.notify()
	go func() {
		st, apiErr := fn(cmp.Or[context.Context](s.ctx, context.Background()))
		s.updateViewIfActive(func() {
			applyResult(st, apiErr)
		})
	}()
}

func (s *viewState) openTSNetAuthURL(rawURL string) {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return
	}
	done := func(err error) {
		if err != nil {
			s.enqueueErrorToast(tr("settings.tsnet.toast.open_failed"))
		}
	}
	if s.openExternalFn != nil {
		done(s.openExternalFn(u))
		return
	}
	ui.Current().OpenURLThen(u, done)
}

func tsnetStatusBadgeInfo(st remote.TSNetStatus) (string, design.StateKind, badgeStyle, bool) {
	switch st.State {
	case remote.TSNetStateConnected:
		if st.IPv4 != "" {
			return trf("settings.tsnet.badge.connected_ip", "ip", st.IPv4), design.StateSuccess, badgeDot, false
		}
		return tr("settings.tsnet.badge.connected"), design.StateSuccess, badgeDot, false
	case remote.TSNetStateNeedsLogin:
		return tr("settings.tsnet.badge.needs_login"), design.StateWarning, badgeDot, true
	case remote.TSNetStateStarting:
		return tr("settings.tsnet.badge.starting"), design.StateInfo, badgeDot, true
	case remote.TSNetStateError:
		return tr("settings.tsnet.badge.error"), design.StateDanger, badgeDot, false
	default:
		return tr("settings.tsnet.badge.disabled"), design.StateNeutral, badgeSoft, false
	}
}

func dangerNoticeStrip(gap float32, body func(accent style.Color)) {
	sc := design.StateScale(design.StateDanger)
	applyNeutralNoticeStrip(ui.Column().Style(dlFill, style.Gap(gap)), sc, false).Children(func() {
		body(semanticAccentColor(sc))
	})
}

func (s *viewState) tsnetSettingRow() {
	t := design.TokensOf()
	st := s.tsnetCurrentStatus()
	enabled := st.Enabled || st.State == remote.TSNetStateStarting || st.State == remote.TSNetStateNeedsLogin || st.State == remote.TSNetStateConnected
	badgeTxt, badgeKind, bStyle, live := tsnetStatusBadgeInfo(st)
	ti, at := t.Space.Rel.Tight, t.Space.Rel.Atomic

	vStack(ti, func() {
		hWrap(ti, func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(200), style.Gap(at)).Children(func() {
				hWrap(ti, func() {
					balancedText(tr("settings.tsnet.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
					inlineBadge(badgeTxt, badgeKind, badgeOptions{
						Size:        design.SizeSM,
						Style:       bStyle,
						Live:        live,
						LivePattern: dots.PatternRadar,
					})
				}).Style(style.MinHeight(badgeRowMinHeight()))
				capTxt(tr("settings.tsnet.description"), t.Color.FgSecondary, style.Pretty(true))
			})
			sw := bindSettingDraft(enabled, func(next bool) {
				if next != enabled {
					s.setTSNetEnabled(next)
				}
			})
			studioSwitch(sw, tr("settings.tsnet.switch_label"), design.SwitchOptions{HideLabel: true, Key: "settings-tsnet-switch"}).Disabled(s.nodes.tsnetBusy)
		}).Style(style.Align(style.Center))

		switch st.State {
		case remote.TSNetStateStarting:
			sunkenColumn(t.Space.Inset.NestedX, t.Space.Inset.NestedY, ti, func() {
				hRow(ti, func() {
					ndDot(dots.PatternRadar, 14, stateCol(dlSI))
					mutedCaption(tr("nodes.pairing.tsnet_starting")).Style(dlGrow, dlMin0)
				})
			}).Style(style.Radius(t.Radius.Control))
		case remote.TSNetStateNeedsLogin:
			if strings.TrimSpace(st.AuthURL) != "" {
				warnNoticeStrip(ti, func(acc style.Color) {
					ui.Row().Style(style.Align(style.Center), style.Gap(ti)).Children(func() {
						ndBox(func() { decorIcon(remixicon.Globe, 15, acc) }, dlNoSh)
						prettyText(tr("settings.tsnet.needs_login_hint")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), dlGrow, dlMin0)
					})
					hWrap(at, func() {
						primaryActionButton(tr("settings.tsnet.action.login"), false).Key("settings-tsnet-login").OnClick(s.withNotify(func() {
							s.openTSNetAuthURL(st.AuthURL)
						}))
						button(tr("settings.tsnet.action.copy_login")).Key("settings-tsnet-copy-login").OnClick(s.withNotify(func() {
							s.copyToClipboardKeys(st.AuthURL, "settings.tsnet.toast.login_copied", "nodes.copy_failed")
						}))
					})
				})
			}
		case remote.TSNetStateConnected:
			primaryMeta := cmp.Or(strings.TrimSpace(st.DNSName), strings.TrimSpace(st.IPv4))
			subParts := appendNonEmpty(nil, strings.TrimSpace(st.Account))
			if tn := strings.TrimSpace(st.TailnetName); tn != "" && tn != strings.TrimSpace(st.Account) {
				subParts = append(subParts, tn)
			}
			secondaryMeta := joinParts(subParts)
			cardInsetWell(ui.Row().Style(dlFM, style.Align(style.Center), style.Gap(ti), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Style(style.Radius(t.Radius.Control)).Children(func() {
				ui.Column().Style(dlGrow, dlMin0, style.Gap(at)).Children(func() {
					if primaryMeta != "" {
						el := ui.Text(primaryMeta).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), dlMin0, dlSingle).TruncateMiddle().Selectable()
						ndTip(el, primaryMeta, primaryMeta, t.Type.Caption, false)
					}
					if secondaryMeta != "" {
						capTxt(secondaryMeta, t.Color.FgSecondary, dlSingle, dlMin0)
					}
				})
				button(tr("settings.tsnet.action.logout")).Key("settings-tsnet-logout").Style(dlNoSh).Disabled(s.nodes.tsnetBusy).OnClick(s.withNotify(s.logoutTSNet))
			})
		case remote.TSNetStateError:
			dangerNoticeStrip(ti, func(acc style.Color) {
				ui.Row().Style(style.Align(style.Center), style.Gap(ti), dlFM).Children(func() {
					ndBox(func() { decorIcon(remixicon.CircleAlert, 15, acc) }, dlNoSh)
					errMsg := cmp.Or(strings.TrimSpace(st.Error), tr("settings.tsnet.toast.failed"))
					capTxt(errMsg, t.Color.FgPrimary, style.Pretty(true), style.LineHeight(1.45), dlGrow, dlMin0).Selectable()
					button(tr("settings.tsnet.action.retry")).Key("settings-tsnet-retry").Style(dlNoSh).Disabled(s.nodes.tsnetBusy).OnClick(s.withNotify(func() {
						s.setTSNetEnabled(true)
					}))
				})
			})
		}
	}).Key("settings-tsnet-row")
}

func (v *viewState) tsnetCopyCommandStrip(cmd, tipKey string) {
	c, t, nd, rem := safeCurrentContext(), design.TokensOf(), &v.nodes, v.nodes.copiedUntil.Sub(v.currentTime())
	copied, fg2 := cmd != "" && nd.copiedCommand == cmd && rem > 0, t.Color.FgSecondary
	sig, cancel, wp := ui.NewSignal(copied), ndF(nil), weak.Pointer[ui.Context]{}
	callIf(c != nil, func() { wp = weak.Make(c) })
	stop, done := func() { callIf(cancel != nil, func() { cancel(); cancel = nil }) }, func() { cancel = nil; sig.Set(false) }
	sched := func(d time.Duration) {
		stop()
		if ctx := wp.Value(); ctx != nil {
			cancel = ctx.After(d+10*time.Millisecond, done)
		}
	}
	dlDo(func() { callIf(copied, func() { sched(rem) }) }, func() { ui.OnCleanup(stop) })()
	cardInsetWell(ui.Row().Style(dlFM, style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Style(style.Radius(t.Radius.Control)).Children(func() {
		disp := pick(cmd != "", cmd, "—")
		iOk := func() { decorIcon(remixicon.Check, 14, fg2) }
		iCp := func() { decorIcon(remixicon.Copy, 14, fg2) }
		onCp := func() { v.copyNodeText(cmd); sig.Set(true); sched(1500 * time.Millisecond) }
		el := ui.Text(disp).Style(
			style.Font("monospace"),
			style.FontSize(t.Type.Caption),
			style.TextColor(pick(cmd != "", t.Color.FgPrimary, t.Color.FgTertiary)),
			dlTN,
			dlGrow,
			dlMin0,
			dlSingle,
		).Selectable()
		callIf(cmd != "", func() { ndTip(el, disp, cmd, t.Type.Caption, false) })
		cardGhostIconButton(nil, tr(tipKey)).Style(dlNoSh).Disabled(cmd == "").Children(func() { ui.Show(sig.Get, iOk, iCp) }).OnClick(onCp)
	})
}

func (v *viewState) addNodeTSNetBody(sess *remote.PairingSession, active bool) {
	t := design.TokensOf()
	st := v.tsnetCurrentStatus()
	ti, at := t.Space.Rel.Tight, t.Space.Rel.Atomic

	switch st.State {
	case remote.TSNetStateConnected:
		cmd := ""
		if active && sess != nil {
			cmd = strings.TrimSpace(sess.TSNetCommand)
		}
		mutedCaption(tr("nodes.pairing.tsnet_instructions"))
		ndBox(func() {
			v.tsnetCopyCommandStrip(cmd, "nodes.pairing.copy")
		}, dlFM, siblingPositionTransition()).Key("pairing-tsnet-command-bar")
		if meta := joinParts(appendNonEmpty(nil, st.ListenAddr, st.DNSName)); meta != "" {
			captionNum(trf("nodes.pairing.tsnet_ready_meta", "addr", meta))
		}
	case remote.TSNetStateNeedsLogin:
		warnNoticeStrip(ti, func(acc style.Color) {
			ui.Row().Style(style.Align(style.Center), style.Gap(ti)).Children(func() {
				ndBox(func() { decorIcon(remixicon.Globe, 15, acc) }, dlNoSh)
				prettyText(tr("nodes.pairing.tsnet_needs_login")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), dlGrow, dlMin0)
			})
			if strings.TrimSpace(st.AuthURL) != "" {
				hWrap(at, func() {
					primaryActionButton(tr("settings.tsnet.action.login"), false).Key("pairing-tsnet-login").OnClick(v.act(func() {
						v.openTSNetAuthURL(st.AuthURL)
					}))
					button(tr("settings.tsnet.action.copy_login")).OnClick(v.act(func() {
						v.copyToClipboardKeys(st.AuthURL, "settings.tsnet.toast.login_copied", "nodes.copy_failed")
					}))
				})
			}
		})
	case remote.TSNetStateStarting:
		sunkenColumn(t.Space.Inset.NestedX, t.Space.Inset.NestedY, ti, func() {
			hRow(ti, func() {
				ndDot(dots.PatternRadar, 14, stateCol(dlSI))
				mutedCaption(tr("nodes.pairing.tsnet_starting")).Style(dlGrow, dlMin0)
			})
		}).Style(style.Radius(t.Radius.Control))
	default:
		if st.State == remote.TSNetStateError && strings.TrimSpace(st.Error) != "" {
			dangerNoticeStrip(ti, func(acc style.Color) {
				ui.Row().Style(style.Align(style.Center), style.Gap(ti), dlFM).Children(func() {
					ndBox(func() { decorIcon(remixicon.CircleAlert, 15, acc) }, dlNoSh)
					capTxt(st.Error, t.Color.FgPrimary, style.Pretty(true), style.LineHeight(1.45), dlGrow, dlMin0).Selectable()
				})
				primaryActionButton(tr("settings.tsnet.action.retry"), v.nodes.tsnetBusy).Key("pairing-tsnet-enable").OnClick(v.act(func() {
					v.setTSNetEnabled(true)
				}))
			})
			return
		}
		sunkenColumn(t.Space.Inset.NestedX, t.Space.Inset.NestedY, ti, func() {
			prettyText(tr("nodes.pairing.tsnet_enable_prompt")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			primaryActionButton(tr("nodes.pairing.tsnet_enable_action"), v.nodes.tsnetBusy).Key("pairing-tsnet-enable").OnClick(v.act(func() {
				v.setTSNetEnabled(true)
			}))
		}).Style(style.Radius(t.Radius.Control))
	}
}
