package pages

import (
	"cmp"
	"context"
	"net/url"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type hfMirrorProbeConfig struct {
	endpoint string
	proxy    string
}

type hfMirrorProbeSnapshot struct {
	probing   bool
	hasResult bool
	result    core.HFMirrorProbeResponse
}

type hfMirrorProbeState struct {
	mu           sync.Mutex
	seq          uint64
	probing      bool
	hasResult    bool
	result       core.HFMirrorProbeResponse
	config       hfMirrorProbeConfig
	lastNet      hfMirrorProbeConfig
	lastNetKnown bool
	cancel       context.CancelFunc
}

func hfMirrorProbeTarget(useMirror bool, eff core.EffectiveSettings) hfMirrorProbeConfig {
	endpoint := core.HFMirrorEndpoint
	if !useMirror && eff.HFEndpointSource == core.HFEndpointSourceEnv && strings.TrimSpace(eff.EffectiveHFEndpoint) != "" {
		endpoint = strings.TrimSpace(eff.EffectiveHFEndpoint)
	}
	return hfMirrorProbeConfig{
		endpoint: endpoint,
		proxy:    strings.TrimSpace(emptyText(eff.DownloadProxy)),
	}
}

func (p *hfMirrorProbeState) snapshot() hfMirrorProbeSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return hfMirrorProbeSnapshot{
		probing:   p.probing,
		hasResult: p.hasResult,
		result:    p.result,
	}
}

func (p *hfMirrorProbeState) setLastNet(cfg hfMirrorProbeConfig) {
	p.mu.Lock()
	p.lastNet = cfg
	p.lastNetKnown = true
	p.mu.Unlock()
}

func (s *viewState) clearHFMirrorProbe() {
	s.hfMirrorProbe.mu.Lock()
	if s.hfMirrorProbe.cancel != nil {
		s.hfMirrorProbe.cancel()
		s.hfMirrorProbe.cancel = nil
	}
	s.hfMirrorProbe.seq++
	s.hfMirrorProbe.probing = false
	s.hfMirrorProbe.hasResult = false
	s.hfMirrorProbe.result = core.HFMirrorProbeResponse{}
	s.hfMirrorProbe.config = hfMirrorProbeConfig{}
	s.hfMirrorProbe.mu.Unlock()
}

func (s *viewState) waitHFMirrorPersist() {
	s.hfMirrorPersist.wait()
}

func (s *viewState) startHFMirrorProbe(requireMirrorOn bool) {
	target := hfMirrorProbeTarget(s.useHFMirror, s.settings.Effective)
	s.hfMirrorProbe.mu.Lock()
	if s.hfMirrorProbe.cancel != nil {
		s.hfMirrorProbe.cancel()
		s.hfMirrorProbe.cancel = nil
	}
	s.hfMirrorProbe.seq++
	if s.service == nil {
		s.hfMirrorProbe.probing = false
		s.hfMirrorProbe.hasResult = false
		s.hfMirrorProbe.result = core.HFMirrorProbeResponse{}
		s.hfMirrorProbe.config = hfMirrorProbeConfig{}
		s.hfMirrorProbe.mu.Unlock()
		return
	}
	parent := cmp.Or[context.Context](s.ctx, context.Background())
	reqCtx, cancel := context.WithCancel(parent)
	seq := s.hfMirrorProbe.seq
	svc := s.service
	s.hfMirrorProbe.cancel = cancel
	s.hfMirrorProbe.probing = true
	s.hfMirrorProbe.hasResult = false
	s.hfMirrorProbe.result = core.HFMirrorProbeResponse{}
	s.hfMirrorProbe.config = target
	s.hfMirrorProbe.lastNet = target
	s.hfMirrorProbe.lastNetKnown = true
	s.hfMirrorProbe.mu.Unlock()

	go func() {
		defer cancel()
		s.hfMirrorPersist.wait()
		if reqCtx.Err() != nil {
			return
		}
		if requireMirrorOn && !svc.UseHFMirror() {
			s.hfMirrorProbe.mu.Lock()
			if s.hfMirrorProbe.seq == seq {
				s.hfMirrorProbe.probing = false
			}
			s.hfMirrorProbe.mu.Unlock()
			return
		}
		res, apiErr := svc.ProbeHFMirror(reqCtx)
		if reqCtx.Err() != nil {
			return
		}
		stale := false
		s.hfMirrorProbe.mu.Lock()
		if s.hfMirrorProbe.seq != seq {
			stale = true
		} else {
			s.hfMirrorProbe.probing = false
			if apiErr == nil {
				s.hfMirrorProbe.hasResult = true
				s.hfMirrorProbe.result = res
			}
		}
		s.hfMirrorProbe.mu.Unlock()
		if !stale && reqCtx.Err() == nil {
			s.updateViewIfActive(func() {})
		}
	}()
}

func (s *viewState) syncHFMirrorNetworkConfig(v core.SettingsResponse) {
	prevUseMirror := s.useHFMirror
	nextUseMirror := v.Effective.UseHFMirror || v.Settings.UseHFMirror
	nextNet := hfMirrorProbeTarget(nextUseMirror, v.Effective)
	if !s.hfMirrorPersist.saving {
		s.useHFMirror = nextUseMirror
	}

	s.hfMirrorProbe.mu.Lock()
	prevNetKnown := s.hfMirrorProbe.lastNetKnown
	prevNet := s.hfMirrorProbe.lastNet
	probeActiveOrDone := s.hfMirrorProbe.probing || s.hfMirrorProbe.hasResult
	probeMismatch := probeActiveOrDone && s.hfMirrorProbe.config != nextNet
	s.hfMirrorProbe.lastNet = nextNet
	s.hfMirrorProbe.lastNetKnown = true
	s.hfMirrorProbe.mu.Unlock()

	netChanged := prevNetKnown && prevNet != nextNet
	if !netChanged && !probeMismatch {
		if !s.hfMirrorPersist.saving && prevUseMirror && !nextUseMirror {
			s.clearHFMirrorProbe()
		} else if !s.hfMirrorPersist.saving && prevNetKnown && !prevUseMirror && nextUseMirror {
			s.startHFMirrorProbe(true)
		}
		return
	}

	s.clearHFMirrorProbe()
	shouldReprobe := nextUseMirror || (v.Effective.HFEndpointSource == core.HFEndpointSourceEnv && prevNetKnown && prevNet.proxy != nextNet.proxy)
	if shouldReprobe {
		s.startHFMirrorProbe(nextUseMirror)
	}
}

func (s *viewState) loadHFMirrorSettings(v core.SettingsResponse) {
	s.syncHFMirrorNetworkConfig(v)
}

func (s *viewState) changeHFMirror(enabled bool) {
	if enabled == s.useHFMirror {
		return
	}
	s.useHFMirror = enabled
	if !enabled {
		s.clearHFMirrorProbe()
		s.hfMirrorProbe.setLastNet(hfMirrorProbeTarget(false, s.settings.Effective))
	}
	s.hfMirrorPersist.persist(s, settingPersistSpec[bool]{
		key: "use_hf_mirror", value: enabled, flushOnCancel: true, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.UseHFMirror = saved.Settings.UseHFMirror
			s.settings.Effective.UseHFMirror = saved.Effective.UseHFMirror
			s.settings.Effective.EffectiveHFEndpoint = saved.Effective.EffectiveHFEndpoint
			s.settings.Effective.HFEndpointSource = saved.Effective.HFEndpointSource
			s.settings.Effective.DownloadProxy = saved.Effective.DownloadProxy
		},
		apply: func(resp core.SettingsResponse) {
			s.syncHFMirrorNetworkConfig(resp)
		},
		rollback: func(*core.SettingsResponse, bool) {
			s.useHFMirror = s.settings.Effective.UseHFMirror
			s.hfMirrorProbe.setLastNet(hfMirrorProbeTarget(s.useHFMirror, s.settings.Effective))
			if !s.useHFMirror {
				s.clearHFMirrorProbe()
			}
		},
	})
	if enabled {
		s.startHFMirrorProbe(true)
	}
}

func hfMirrorDisplayHost(endpoint string) string {
	if u, err := url.Parse(strings.TrimSpace(endpoint)); err == nil && u.Host != "" {
		return strings.ToLower(u.Host)
	}
	return provisioning.HFMirrorHost
}

func hfMirrorRedirectTargetHost(target string) string {
	if u, err := url.Parse(strings.TrimSpace(target)); err == nil && u.Host != "" {
		return strings.ToLower(u.Host)
	}
	return "huggingface.co"
}

func (s *viewState) hfMirrorSettingRow(c *ui.Context) {
	t := tokens(c)
	enabled := s.useHFMirror
	snap := s.hfMirrorProbe.snapshot()
	envOverride := !enabled && s.settings.Effective.HFEndpointSource == core.HFEndpointSourceEnv &&
		strings.TrimSpace(s.settings.Effective.EffectiveHFEndpoint) != ""

	vStack(c, t.Space.Rel.Atomic, func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Section).Children(func() {
			labelCol := ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic)
			if labelCol.Clicked() {
				enabled = !enabled
			}
			labelCol.Children(func() {
				ui.Text(c, tr(c, "settings.hf_mirror.label")).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Pretty()
				prettyText(c, tr(c, "settings.hf_mirror.description")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
			})
			ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				sizedButton(c, components.ButtonOutline, sizeSM, tr(c, "settings.hf_mirror.probe_action")).
					Disabled(snap.probing || s.service == nil).
					OnClick(func() { s.startHFMirrorProbe(false) })
				components.Switch(c, &enabled, tr(c, "settings.hf_mirror.switch_label"), components.SwitchOptions{HideLabel: true})
			})
		})

		if envOverride {
			ui.Text(c, trf(c, "settings.hf_mirror.env_override", "endpoint", s.settings.Effective.EffectiveHFEndpoint)).
				FontSize(t.Type.Caption).TextColor(t.Color.FgTertiary).Pretty()
		}

		if snap.probing || snap.hasResult {
			s.hfMirrorProbeStatusRow(c, snap)
		}
	})

	if enabled != s.useHFMirror {
		s.changeHFMirror(enabled)
	}
}

func (s *viewState) hfMirrorProbeStatusRow(c *ui.Context, snap hfMirrorProbeSnapshot) {
	t := tokens(c)
	if snap.probing {
		hCenter(c, t.Space.Rel.Atomic, func() {
			dotLoader(c, dots.PatternOrbit, 12, t.Color.Active.Solid, "")
			ui.Text(c, tr(c, "settings.hf_mirror.status.probing")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		})
		return
	}
	host := hfMirrorDisplayHost(snap.result.Endpoint)
	switch snap.result.Status {
	case provisioning.HFMirrorProbeActive:
		sc := stateScale(c, stateSuccess)
		hCenter(c, t.Space.Rel.Atomic, func() {
			components.Icon(c, remixicon.CircleCheck).Size(14, 14).Shrink(0).TextColor(sc.Fg).Role(ui.RoleNone)
			ui.Text(c, trf(c, "settings.hf_mirror.status.active", "host", host)).
				FontSize(t.Type.Caption).TextColor(sc.Fg).Pretty()
		})
	case provisioning.HFMirrorProbeRedirectedToOrigin:
		sc := stateScale(c, stateWarning)
		target := hfMirrorRedirectTargetHost(snap.result.RedirectTarget)
		msgKey := "settings.hf_mirror.status.redirected"
		if snap.result.Cause == provisioning.HFMirrorCauseFileRedirected {
			msgKey = "settings.hf_mirror.status.file_redirected"
		}
		hWrap(c, t.Space.Rel.Tight, func() {
			ui.Row(c).Grow(1).MinWidth(180).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
				components.Icon(c, remixicon.TriangleAlert).Size(14, 14).Shrink(0).TextColor(sc.Fg).Role(ui.RoleNone)
				ui.Text(c, trf(c, msgKey, "host", host, "target", target)).
					FontSize(t.Type.Caption).TextColor(sc.Fg).Grow(1).MinWidth(0).Pretty()
			})
			if s.useHFMirror {
				sizedButton(c, components.ButtonOutline, sizeSM, tr(c, "settings.hf_mirror.action.disable")).
					OnClick(func() { s.changeHFMirror(false) })
			}
		}).AlignItems(ui.Center)
	default:
		sc := stateScale(c, stateDanger)
		hCenter(c, t.Space.Rel.Atomic, func() {
			components.Icon(c, remixicon.CircleAlert).Size(14, 14).Shrink(0).TextColor(sc.Fg).Role(ui.RoleNone)
			ui.Text(c, trf(c, "settings.hf_mirror.status.unreachable", "host", host)).
				FontSize(t.Type.Caption).TextColor(sc.Fg).Pretty()
		})
	}
}
