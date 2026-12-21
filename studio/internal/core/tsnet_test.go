package core

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

type fakeTSNetHub struct {
	*fakeRemoteHub
	tsMu         sync.Mutex
	status       remote.TSNetStatus
	configureLog []remote.TSNetConfig
	configureErr error
	logoutCalls  int
	logoutErr    error
}

func newFakeTSNetHub() *fakeTSNetHub {
	return &fakeTSNetHub{
		fakeRemoteHub: newFakeRemoteHub(),
		status:        remote.TSNetStatus{State: remote.TSNetStateDisabled},
	}
}

func (h *fakeTSNetHub) ConfigureTSNet(cfg remote.TSNetConfig) error {
	h.tsMu.Lock()
	h.configureLog = append(h.configureLog, cfg)
	err := h.configureErr
	if err != nil {
		h.status = remote.TSNetStatus{Enabled: cfg.Enabled, State: remote.TSNetStateError, ControlURL: cfg.ControlURL, Error: err.Error()}
		h.tsMu.Unlock()
		return err
	}
	if !cfg.Enabled {
		h.status = remote.TSNetStatus{State: remote.TSNetStateDisabled, ControlURL: cfg.ControlURL}
	} else {
		h.status = remote.TSNetStatus{
			Enabled:    true,
			State:      remote.TSNetStateNeedsLogin,
			AuthURL:    "https://login.tailscale.com/a/core-test",
			ControlURL: cfg.ControlURL,
		}
	}
	h.tsMu.Unlock()
	return nil
}

func (h *fakeTSNetHub) TSNetStatus() remote.TSNetStatus {
	h.tsMu.Lock()
	defer h.tsMu.Unlock()
	return h.status
}

func (h *fakeTSNetHub) LogoutTSNet(context.Context) error {
	h.tsMu.Lock()
	h.logoutCalls++
	err := h.logoutErr
	if err == nil {
		h.status = remote.TSNetStatus{State: remote.TSNetStateDisabled}
	}
	h.tsMu.Unlock()
	return err
}

func TestServiceTSNetConfigurePersistEventsAndLogout(t *testing.T) {
	hub := newFakeTSNetHub()
	svc, err := New(context.Background(), Options{
		SettingsPath: t.TempDir() + "/settings.json",
		RemoteHub:    hub,
	})
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Shutdown(context.Background()) })

	// Invalid control URL must fail without mutating settings or invoking hub.
	if _, apiErr := svc.ConfigureTSNet(remote.TSNetConfig{Enabled: true, ControlURL: "ftp://bad.example"}); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("expected invalid_request for bad control URL, got %+v", apiErr)
	}
	if len(hub.configureLog) != 0 {
		t.Fatalf("hub ConfigureTSNet should not be called on invalid URL: %+v", hub.configureLog)
	}

	// Backend failure must not persist tsnet_enabled=true.
	hub.configureErr = errors.New("start failed")
	if st, apiErr := svc.ConfigureTSNet(remote.TSNetConfig{Enabled: true}); apiErr == nil || st.State != remote.TSNetStateError {
		t.Fatalf("expected error on backend failure, got st=%+v err=%+v", st, apiErr)
	}
	if svc.Settings().Settings.TSNetEnabled {
		t.Fatalf("failed ConfigureTSNet must not persist tsnet_enabled=true")
	}

	// Successful enable invokes hub exactly once and persists normalized settings.
	hub.configureErr = nil
	hub.configureLog = nil
	st, apiErr := svc.ConfigureTSNet(remote.TSNetConfig{Enabled: true, ControlURL: "https://hs.example.com/"})
	if apiErr != nil {
		t.Fatalf("ConfigureTSNet enable: %+v", apiErr)
	}
	if st.State != remote.TSNetStateNeedsLogin || st.ControlURL != "https://hs.example.com" {
		t.Fatalf("unexpected TSNetStatus: %+v", st)
	}
	if len(hub.configureLog) != 1 {
		t.Fatalf("ConfigureTSNet invoked hub %d times, want 1", len(hub.configureLog))
	}
	saved := svc.Settings()
	if !saved.Settings.TSNetEnabled || str(saved.Effective.TSNetControlURL) != "https://hs.example.com" {
		t.Fatalf("settings did not persist tsnet config: %+v", saved)
	}

	// HubEventTSNetUpdated must forward on Service.Bus as node.tsnet.updated.
	wakeCh, unsub, seq := svc.Bus.Subscribe()
	t.Cleanup(unsub)
	connSt := remote.TSNetStatus{Enabled: true, State: remote.TSNetStateConnected, IPv4: "100.64.2.5"}
	hub.emit(remote.HubEvent{Type: remote.HubEventTSNetUpdated, TSNet: &connSt})
	deadline := time.After(2 * time.Second)
	found := false
	for !found {
		select {
		case <-wakeCh:
			evs, _, nextSeq := svc.Bus.After(seq)
			seq = nextSeq
			for _, ev := range evs {
				if ev.Type == "node.tsnet.updated" {
					found = true
					break
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for node.tsnet.updated bus event")
		}
	}

	// Logout clears backend and persists tsnet_enabled=false without double-configuring hub.
	st, apiErr = svc.LogoutTSNet(context.Background())
	if apiErr != nil || st.State != remote.TSNetStateDisabled {
		t.Fatalf("LogoutTSNet: st=%+v err=%+v", st, apiErr)
	}
	if hub.logoutCalls != 1 || len(hub.configureLog) != 1 {
		t.Fatalf("unexpected logout=%d configure=%d", hub.logoutCalls, len(hub.configureLog))
	}
	if svc.Settings().Settings.TSNetEnabled {
		t.Fatalf("LogoutTSNet must reset tsnet_enabled=false")
	}
}
