package core

import (
	"context"
	"strings"

	"inferyard/studio/internal/remote"
)

func (s *Service) applyHubTSNetConfig(cfg remote.TSNetConfig) {
	if s == nil || s.nodes == nil || s.nodes.hub == nil {
		return
	}
	if ctrl, ok := s.nodes.hub.(remote.HubTSNetController); ok {
		_ = ctrl.ConfigureTSNet(cfg)
	}
}

func (s *Service) saveTSNetSettings(enabled bool, controlURL *string) *ApiError {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := withMu(&s.mu, func() UserSettings { return s.settings })
	u.TSNetEnabled = enabled
	if controlURL != nil {
		if trimmed := strings.TrimSpace(*controlURL); trimmed != "" {
			u.TSNetControlURL = ptr(trimmed)
		} else {
			u.TSNetControlURL = nil
		}
	}
	_, apiErr := s.saveSettings(u)
	return apiErr
}

func (s *Service) TSNetStatus() remote.TSNetStatus {
	if s == nil || s.nodes == nil || s.nodes.hub == nil {
		return remote.TSNetStatus{State: remote.TSNetStateDisabled}
	}
	if ctrl, ok := s.nodes.hub.(remote.HubTSNetController); ok {
		return ctrl.TSNetStatus()
	}
	return remote.TSNetStatus{State: remote.TSNetStateDisabled}
}

func (s *Service) ConfigureTSNet(cfg remote.TSNetConfig) (remote.TSNetStatus, *ApiError) {
	if s == nil || s.nodes == nil || s.nodes.hub == nil {
		return remote.TSNetStatus{State: remote.TSNetStateDisabled}, Err("not_found")
	}
	ctrlURL, err := remote.NormalizeTSNetControlURL(cfg.ControlURL)
	if err != nil {
		return s.TSNetStatus(), apiErrorWithDetail("invalid_request", err.Error())
	}
	ctrl, ok := s.nodes.hub.(remote.HubTSNetController)
	if !ok {
		return remote.TSNetStatus{State: remote.TSNetStateDisabled}, Err("unsupported")
	}
	if err := ctrl.ConfigureTSNet(remote.TSNetConfig{
		Enabled:    cfg.Enabled,
		Hostname:   cfg.Hostname,
		ControlURL: ctrlURL,
	}); err != nil {
		if !cfg.Enabled {
			_ = s.saveTSNetSettings(false, &ctrlURL)
		}
		return ctrl.TSNetStatus(), apiErrorWithDetail("remote_rpc_failed", err.Error())
	}
	if apiErr := s.saveTSNetSettings(cfg.Enabled, &ctrlURL); apiErr != nil {
		return ctrl.TSNetStatus(), apiErr
	}
	return ctrl.TSNetStatus(), nil
}

func (s *Service) LogoutTSNet(ctx context.Context) (remote.TSNetStatus, *ApiError) {
	if s == nil || s.nodes == nil || s.nodes.hub == nil {
		return remote.TSNetStatus{State: remote.TSNetStateDisabled}, Err("not_found")
	}
	var logoutErr error
	if ctrl, ok := s.nodes.hub.(remote.HubTSNetController); ok {
		logoutErr = ctrl.LogoutTSNet(ctx)
	}
	apiErr := s.saveTSNetSettings(false, nil)
	if logoutErr != nil {
		return s.TSNetStatus(), apiErrorWithDetail("remote_rpc_failed", logoutErr.Error())
	}
	return s.TSNetStatus(), apiErr
}
