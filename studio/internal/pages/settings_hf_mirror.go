package pages

import (
	"cmp"
	"context"
	"inferyard/studio/internal/design"
	"net/url"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type hfMirrorProbeConfig struct {
	endpoint string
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

// hfMirrorProbeTarget mirrors the endpoint the service actually probes: an HF_ENDPOINT
// override is probed even while the mirror switch is on, so the cached probe key must not
// disagree with the real target.
func hfMirrorProbeTarget(eff core.EffectiveSettings) hfMirrorProbeConfig {
	endpoint := core.HFMirrorEndpoint
	if eff.HFEndpointSource == core.HFEndpointSourceEnv && strings.TrimSpace(eff.EffectiveHFEndpoint) != "" {
		endpoint = strings.TrimSpace(eff.EffectiveHFEndpoint)
	}
	return hfMirrorProbeConfig{endpoint: endpoint}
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
	target := hfMirrorProbeTarget(s.settings.Effective)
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
	nextUseMirror := v.Effective.UseHFMirror
	nextNet := hfMirrorProbeTarget(v.Effective)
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
	if nextUseMirror {
		s.startHFMirrorProbe(true)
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
		s.hfMirrorProbe.setLastNet(hfMirrorProbeTarget(s.settings.Effective))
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
			s.hfMirrorProbe.setLastNet(hfMirrorProbeTarget(s.settings.Effective))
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

func (s *viewState) hfMirrorSettingRow() {
	t := design.TokensOf()
	enabledSig := ui.NewSignal(s.useHFMirror)
	watchChanges(enabledSig.Get, func(next, _ bool) {
		s.changeHFMirror(next)
		s.notify()
	})
	snap := s.hfMirrorProbe.snapshot()
	envOverride := s.settings.Effective.HFEndpointSource == core.HFEndpointSourceEnv &&
		strings.TrimSpace(s.settings.Effective.EffectiveHFEndpoint) != ""

	vStack(t.Space.Rel.Atomic, func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Section)).Children(func() {
			labelCol := ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic))
			labelCol.OnClick(func() {
				enabledSig.Set(!enabledSig.Peek())
			})
			labelCol.Children(func() {
				ui.Text(tr("settings.hf_mirror.label")).Style(style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.Pretty(true))
				prettyText(tr("settings.hf_mirror.description")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			})
			ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				sizedButton(design.ButtonOutline, design.SizeSM, tr("settings.hf_mirror.probe_action")).
					Disabled(snap.probing || s.service == nil).
					OnClick(func() { s.startHFMirrorProbe(false); s.notify() })
				design.Switch(enabledSig, tr("settings.hf_mirror.switch_label"), design.SwitchOptions{HideLabel: true})
			})
		})

		if envOverride {
			ui.Text(trf("settings.hf_mirror.env_override", "endpoint", s.settings.Effective.EffectiveHFEndpoint)).
				Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgTertiary), style.Pretty(true))
		}

		if snap.probing || snap.hasResult {
			s.hfMirrorProbeStatusRow(snap)
		}
	})
}

func (s *viewState) hfMirrorProbeStatusRow(snap hfMirrorProbeSnapshot) {
	t := design.TokensOf()
	if snap.probing {
		hCenter(t.Space.Rel.Atomic, func() {
			design.DotLoader(dots.PatternOrbit, 12, t.Color.Active.Solid, "")
			ui.Text(tr("settings.hf_mirror.status.probing")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		})
		return
	}
	host := hfMirrorDisplayHost(snap.result.Endpoint)
	switch snap.result.Status {
	case provisioning.HFMirrorProbeActive:
		sc := design.StateScale(design.StateSuccess)
		hCenter(t.Space.Rel.Atomic, func() {
			design.Icon(remixicon.CircleCheck).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(sc.Fg)).Role(ui.RoleNone)
			ui.Text(trf("settings.hf_mirror.status.active", "host", host)).
				Style(style.FontSize(t.Type.Caption), style.TextColor(sc.Fg), style.Pretty(true))
		})
	default:
		sc := design.StateScale(design.StateDanger)
		hCenter(t.Space.Rel.Atomic, func() {
			design.Icon(remixicon.CircleAlert).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(sc.Fg)).Role(ui.RoleNone)
			ui.Text(trf("settings.hf_mirror.status.unreachable", "host", host)).
				Style(style.FontSize(t.Type.Caption), style.TextColor(sc.Fg), style.Pretty(true))
		})
	}
}
