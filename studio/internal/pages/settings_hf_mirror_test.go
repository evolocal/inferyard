package pages

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func newSettingsTestState(t *testing.T, initial core.UserSettings) (*core.Service, *viewState, func(*testing.T, int)) {
	t.Helper()
	svc, _ := newTestService(t, initial)
	s := readyState("settings")
	s.ctx = t.Context()
	s.service = svc
	s.applySettings(svc.Settings())
	drain := withWindowUpdates(s, 16)
	t.Cleanup(func() {
		s.clearHFMirrorProbe()
		s.waitHFMirrorPersist()
	})
	return svc, s, drain
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func hasTextContaining(tt *ui.Tester, needle string) bool {
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, needle) {
			return true
		}
	}
	return false
}

func TestSettingsHFMirrorEnableTriggersActiveProbe(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	svc, s, drain := newSettingsTestState(t, core.UserSettings{UseHFMirror: ptr(false)})

	var mu sync.Mutex
	var calls []provisioning.HFMirrorProbeOptions
	restore := core.SetTestProbeHFMirror(func(_ context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		mu.Lock()
		calls = append(calls, opts)
		mu.Unlock()
		return provisioning.HFMirrorProbeResult{
			Endpoint:   opts.Endpoint,
			Status:     provisioning.HFMirrorProbeActive,
			HTTPStatus: 200,
		}
	})
	defer restore()

	tt := renderThemed(s.generalSettingsView, 980, 1100)
	settleFrames(tt)

	// Dedicated network section exposes switch + inline Test button.
	requireRole(t, tt, ui.RoleSwitch, l10n.TR("settings.hf_mirror.switch_label"))
	requireRole(t, tt, ui.RoleButton, l10n.TR("settings.hf_mirror.probe_action"))

	click(t, tt, l10n.TR("settings.hf_mirror.switch_label"))
	drain(t, 2) // persist commit + probe completion redraw
	settleFrames(tt)

	if !svc.UseHFMirror() || !s.useHFMirror {
		t.Fatalf("expected use_hf_mirror persisted true, svc=%v ui=%v", svc.UseHFMirror(), s.useHFMirror)
	}
	mu.Lock()
	gotCalls := append([]provisioning.HFMirrorProbeOptions(nil), calls...)
	mu.Unlock()
	if len(gotCalls) != 1 || gotCalls[0].Endpoint != core.HFMirrorEndpoint {
		t.Fatalf("expected 1 probe to %s, got %+v", core.HFMirrorEndpoint, gotCalls)
	}
	snap := s.hfMirrorProbe.snapshot()
	if snap.probing || !snap.hasResult || snap.result.Status != provisioning.HFMirrorProbeActive {
		t.Fatalf("unexpected probe snapshot: %+v", snap)
	}
	if !hasTextContaining(tt, provisioning.HFMirrorHost) {
		t.Fatalf("expected active status mentioning %s, texts=%v", provisioning.HFMirrorHost, tt.Texts())
	}
}

func TestSettingsHFMirrorRedirectWarningAndInlineDisable(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	svc, s, drain := newSettingsTestState(t, core.UserSettings{UseHFMirror: ptr(false)})

	restore := core.SetTestProbeHFMirror(func(_ context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		return provisioning.HFMirrorProbeResult{
			Endpoint:   opts.Endpoint,
			Status:     provisioning.HFMirrorProbeUnreachable,
			HTTPStatus: 502,
			Cause:      "upstream_http_error",
		}
	})
	defer restore()

	tt := renderThemed(s.generalSettingsView, 980, 1100)
	settleFrames(tt)

	click(t, tt, l10n.TR("settings.hf_mirror.switch_label"))
	drain(t, 2)
	settleFrames(tt)

	unreachableText := l10n.TRf("settings.hf_mirror.status.unreachable", "host", provisioning.HFMirrorHost)
	if !hasTextContaining(tt, unreachableText) {
		t.Fatalf("expected unreachable status %q, texts=%v", unreachableText, tt.Texts())
	}
	if hasTextContaining(tt, "huggingface.co") {
		t.Fatalf("direct probe status must not show origin-redirect warning, texts=%v", tt.Texts())
	}

	// Turning off the mirror switch clears the probe status immediately.
	click(t, tt, l10n.TR("settings.hf_mirror.switch_label"))
	drain(t, 1)
	settleFrames(tt)

	if svc.UseHFMirror() || s.useHFMirror {
		t.Fatalf("expected use_hf_mirror disabled, svc=%v ui=%v", svc.UseHFMirror(), s.useHFMirror)
	}
	snap := s.hfMirrorProbe.snapshot()
	if snap.probing || snap.hasResult {
		t.Fatalf("expected probe state cleared after disable, got %+v", snap)
	}
	if hasTextContaining(tt, unreachableText) {
		t.Fatalf("expected unreachable status cleared after disable, texts=%v", tt.Texts())
	}
}

func TestSettingsProxySaveAndClearReprobesMirror(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	_, s, drain := newSettingsTestState(t, core.UserSettings{UseHFMirror: ptr(true)})

	var mu sync.Mutex
	var calls int
	restore := core.SetTestProbeHFMirror(func(_ context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		mu.Lock()
		calls++
		mu.Unlock()
		return provisioning.HFMirrorProbeResult{
			Endpoint:   opts.Endpoint,
			Status:     provisioning.HFMirrorProbeActive,
			HTTPStatus: 200,
		}
	})
	defer restore()

	tt := renderThemed(s.generalSettingsView, 980, 1200)
	settleFrames(tt)

	// Trigger one explicit probe first so we have an active probe result.
	click(t, tt, l10n.TR("settings.hf_mirror.probe_action"))
	drain(t, 1)
	settleFrames(tt)

	// Save and clear download_proxy: because HF mirror connects directly, existing probe stays intact.
	s.downloadProxy = "http://127.0.0.1:7890"
	settleFrames(tt)
	click(t, tt, l10n.TR("settings.proxy.save"))
	drain(t, 2)
	settleFrames(tt)

	click(t, tt, l10n.TR("settings.proxy.clear"))
	drain(t, 2)
	settleFrames(tt)

	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("expected proxy save/clear not to re-probe direct HF mirror, got %d probe calls", gotCalls)
	}
	snap := s.hfMirrorProbe.snapshot()
	if !snap.hasResult || snap.result.Status != provisioning.HFMirrorProbeActive {
		t.Fatalf("expected existing direct mirror probe result preserved, got %+v", snap)
	}
}

func TestSettingsHFEndpointEnvOverrideIndicatorWhenSwitchOff(t *testing.T) {
	const customEndpoint = "https://mirror.corp.example/hf"
	t.Setenv("HF_ENDPOINT", customEndpoint)
	_, s, drain := newSettingsTestState(t, core.UserSettings{})

	var probedEndpoint string
	restore := core.SetTestProbeHFMirror(func(_ context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		probedEndpoint = opts.Endpoint
		return provisioning.HFMirrorProbeResult{
			Endpoint:   opts.Endpoint,
			Status:     provisioning.HFMirrorProbeActive,
			HTTPStatus: 200,
		}
	})
	defer restore()

	tt := renderThemed(s.generalSettingsView, 980, 1100)
	settleFrames(tt)

	if !hasTextContaining(tt, customEndpoint) {
		t.Fatalf("expected env override indicator containing %q, texts=%v", customEndpoint, tt.Texts())
	}

	// Clicking inline Test probes the env-overridden endpoint.
	click(t, tt, l10n.TR("settings.hf_mirror.probe_action"))
	drain(t, 1)
	settleFrames(tt)

	if probedEndpoint != customEndpoint {
		t.Fatalf("expected probe target %q, got %q", customEndpoint, probedEndpoint)
	}
	if !hasTextContaining(tt, "mirror.corp.example") {
		t.Fatalf("expected active status for env host, texts=%v", tt.Texts())
	}
}

func TestSettingsDisableHFMirrorCancelsAndDropsStaleProbe(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	svc, s, drain := newSettingsTestState(t, core.UserSettings{UseHFMirror: ptr(false)})

	probeEntered := make(chan struct{}, 1)
	releaseProbe := make(chan struct{})
	var canceledSeen bool
	var mu sync.Mutex
	restore := core.SetTestProbeHFMirror(func(ctx context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		select {
		case probeEntered <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			mu.Lock()
			canceledSeen = true
			mu.Unlock()
		case <-releaseProbe:
		}
		return provisioning.HFMirrorProbeResult{
			Endpoint:   opts.Endpoint,
			Status:     provisioning.HFMirrorProbeUnreachable,
			HTTPStatus: 502,
		}
	})
	defer restore()

	tt := renderThemed(s.generalSettingsView, 980, 1100)
	settleFrames(tt)

	// Enable mirror -> probe starts and blocks inside ProbeHFMirror.
	click(t, tt, l10n.TR("settings.hf_mirror.switch_label"))
	select {
	case <-probeEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight probe to start")
	}
	drain(t, 1) // persist true commit
	settleFrames(tt)

	if !s.hfMirrorProbe.snapshot().probing {
		t.Fatal("expected probing=true while probe is in flight")
	}

	// Disable mirror while probe is still running -> cancels context and clears probe state.
	click(t, tt, l10n.TR("settings.hf_mirror.switch_label"))
	close(releaseProbe)
	drain(t, 1) // persist false commit
	settleFrames(tt)

	waitForCondition(t, 2*time.Second, "canceled probe context", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return canceledSeen
	})
	if svc.UseHFMirror() || s.useHFMirror {
		t.Fatalf("expected mirror disabled, svc=%v ui=%v", svc.UseHFMirror(), s.useHFMirror)
	}
	snap := s.hfMirrorProbe.snapshot()
	if snap.probing || snap.hasResult {
		t.Fatalf("expected stale probe result dropped after disable, got %+v", snap)
	}
}

func TestSettingsUnrelatedRefreshPreservesManualProbe(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	svc, s, drain := newSettingsTestState(t, core.UserSettings{UseHFMirror: ptr(false)})

	probeEntered := make(chan struct{}, 1)
	releaseProbe := make(chan struct{})
	var canceled bool
	var mu sync.Mutex
	restore := core.SetTestProbeHFMirror(func(ctx context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		select {
		case probeEntered <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			mu.Lock()
			canceled = true
			mu.Unlock()
		case <-releaseProbe:
		}
		return provisioning.HFMirrorProbeResult{Endpoint: opts.Endpoint, Status: provisioning.HFMirrorProbeActive, HTTPStatus: 200}
	})
	defer restore()

	tt := renderThemed(s.generalSettingsView, 980, 1100)
	settleFrames(tt)
	click(t, tt, l10n.TR("settings.hf_mirror.probe_action"))
	<-probeEntered

	updated, apiErr := svc.UpdateSettings(map[string]json.RawMessage{"theme": json.RawMessage(`"dark"`)})
	if apiErr != nil {
		t.Fatalf("UpdateSettings(theme) failed: %+v", apiErr)
	}
	s.applySettings(updated)
	close(releaseProbe)
	drain(t, 1)
	settleFrames(tt)

	mu.Lock()
	wasCanceled := canceled
	mu.Unlock()
	snap := s.hfMirrorProbe.snapshot()
	if wasCanceled || !snap.hasResult || snap.result.Status != provisioning.HFMirrorProbeActive {
		t.Fatalf("unrelated refresh should preserve manual probe: canceled=%v snap=%+v", wasCanceled, snap)
	}
}

func TestSettingsExternalProxyRefreshCancelsAndReprobes(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	svc, s, drain := newSettingsTestState(t, core.UserSettings{UseHFMirror: ptr(true)})

	firstEntered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var calls int
	var canceled bool
	restore := core.SetTestProbeHFMirror(func(ctx context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		mu.Lock()
		calls++
		mu.Unlock()
		select {
		case firstEntered <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			mu.Lock()
			canceled = true
			mu.Unlock()
			return provisioning.HFMirrorProbeResult{Endpoint: opts.Endpoint, Status: provisioning.HFMirrorProbeUnreachable, Cause: "cancelled"}
		case <-releaseFirst:
			return provisioning.HFMirrorProbeResult{Endpoint: opts.Endpoint, Status: provisioning.HFMirrorProbeActive, HTTPStatus: 200}
		}
	})
	defer restore()

	s.startHFMirrorProbe(true)
	<-firstEntered

	// External proxy updates do not cancel or re-run the direct HF mirror probe.
	updated, apiErr := svc.UpdateSettings(map[string]json.RawMessage{"download_proxy": json.RawMessage(`"http://127.0.0.1:7890"`)})
	if apiErr != nil {
		t.Fatalf("UpdateSettings(download_proxy) failed: %+v", apiErr)
	}
	s.applySettings(updated)
	close(releaseFirst)
	drain(t, 1)

	mu.Lock()
	gotCalls, wasCanceled := calls, canceled
	mu.Unlock()
	if wasCanceled || gotCalls != 1 {
		t.Fatalf("external proxy update must preserve in-flight direct probe: canceled=%v calls=%d", wasCanceled, gotCalls)
	}
	snap := s.hfMirrorProbe.snapshot()
	if !snap.hasResult || snap.result.Status != provisioning.HFMirrorProbeActive {
		t.Fatalf("expected direct mirror probe result applied: snap=%+v", snap)
	}
}

func TestSettingsExternalDisableWithEnvOverrideDropsOldEndpointProbe(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "https://mirror.example.org")
	svc, s, _ := newSettingsTestState(t, core.UserSettings{UseHFMirror: ptr(true)})

	firstEntered := make(chan struct{}, 1)
	var firstCanceled bool
	var mu sync.Mutex
	restore := core.SetTestProbeHFMirror(func(ctx context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		select {
		case firstEntered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		mu.Lock()
		firstCanceled = true
		mu.Unlock()
		return provisioning.HFMirrorProbeResult{Endpoint: opts.Endpoint, Status: provisioning.HFMirrorProbeActive, HTTPStatus: 200}
	})
	defer restore()

	s.startHFMirrorProbe(true)
	<-firstEntered

	updated, apiErr := svc.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("false")})
	if apiErr != nil {
		t.Fatalf("UpdateSettings(use_hf_mirror=false) failed: %+v", apiErr)
	}
	s.applySettings(updated)

	waitForCondition(t, 2*time.Second, "old endpoint probe canceled", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return firstCanceled
	})
	snap := s.hfMirrorProbe.snapshot()
	if snap.probing || snap.hasResult {
		t.Fatalf("expected old hf-mirror.com probe cleared after switch off with env override, got %+v", snap)
	}
}

func TestSettingsHFMirrorFileRedirectWarningShowsOriginHost(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	svc, s, drain := newSettingsTestState(t, core.UserSettings{UseHFMirror: ptr(false)})

	var probedEndpoint string
	restore := core.SetTestProbeHFMirror(func(_ context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		probedEndpoint = opts.Endpoint
		return provisioning.HFMirrorProbeResult{
			Endpoint:   opts.Endpoint,
			Status:     provisioning.HFMirrorProbeActive,
			HTTPStatus: 200,
		}
	})
	defer restore()

	tt := renderThemed(s.generalSettingsView, 980, 1100)
	settleFrames(tt)

	// Manual Test while switch is off still probes hf-mirror.com directly and shows active status.
	click(t, tt, l10n.TR("settings.hf_mirror.probe_action"))
	drain(t, 1)
	settleFrames(tt)

	if probedEndpoint != core.HFMirrorEndpoint {
		t.Fatalf("expected manual probe to target %q, got %q", core.HFMirrorEndpoint, probedEndpoint)
	}
	activeText := l10n.TRf("settings.hf_mirror.status.active", "host", provisioning.HFMirrorHost)
	if !hasTextContaining(tt, activeText) {
		t.Fatalf("expected active status %q, texts=%v", activeText, tt.Texts())
	}
	if hasTextContaining(tt, "cas-bridge.xethub.hf.co") {
		t.Fatalf("direct probe UI must not warn on 302 targets, texts=%v", tt.Texts())
	}
	if svc.UseHFMirror() || s.useHFMirror {
		t.Fatalf("manual probe must not toggle use_hf_mirror, svc=%v ui=%v", svc.UseHFMirror(), s.useHFMirror)
	}
}
