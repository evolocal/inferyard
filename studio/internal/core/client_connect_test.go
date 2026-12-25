package core

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/clientconnect"
	"inferyard/internal/extensions"
	"inferyard/internal/platforms"
)

type stubClientConnector struct {
	meta     clientconnect.ClientMeta
	detectFn func(ctx context.Context, gw clientconnect.GatewayInfo) clientconnect.ClientStatus
	applyFn  func(ctx context.Context, gw clientconnect.GatewayInfo) (clientconnect.ApplyResult, error)
}

func (c stubClientConnector) Meta() clientconnect.ClientMeta { return c.meta }

func (c stubClientConnector) Detect(ctx context.Context, gw clientconnect.GatewayInfo) clientconnect.ClientStatus {
	if c.detectFn != nil {
		return c.detectFn(ctx, gw)
	}
	return clientconnect.ClientStatus{ClientID: c.meta.ID, DisplayName: c.meta.DisplayName, Phase: clientconnect.PhaseReady, Ready: true}
}

func (c stubClientConnector) Apply(ctx context.Context, gw clientconnect.GatewayInfo) (clientconnect.ApplyResult, error) {
	if c.applyFn != nil {
		return c.applyFn(ctx, gw)
	}
	return clientconnect.ApplyResult{ConfigPath: "/tmp/" + c.meta.ID + ".json", Message: "configured"}, nil
}

func TestMagpieConnectorRegistrationAndOrder(t *testing.T) {
	t.Cleanup(func() { clientconnect.SetExternalConnectors(nil) })

	conn, ok := clientconnect.Lookup("magpie")
	if !ok {
		t.Fatal("magpie built-in connector not registered")
	}
	meta := conn.Meta()
	if meta.ID != "magpie" || meta.DisplayName != "Magpie" || meta.WebsiteURL != MagpieWebsiteURL ||
		meta.Kind != clientconnect.ClientKindDesktop ||
		meta.WireAPI != clientconnect.WireAPIChatCompletions || meta.Priority != 10 || !meta.Builtin ||
		!slices.Equal(meta.ProcessExcludes, []string{"magpie"}) ||
		!slices.Equal(meta.ExecutableExcludes, []string{"magpie.app"}) ||
		!slices.Equal(meta.StripHeaderPrefixes, []string{"x-magpie-"}) {
		t.Fatalf("unexpected magpie meta: %+v", meta)
	}

	if errs := clientconnect.SetExternalConnectors([]clientconnect.Connector{
		stubClientConnector{meta: clientconnect.ClientMeta{ID: "zeta-cli", DisplayName: "Zeta", WireAPI: clientconnect.WireAPIChatCompletions, External: true}},
		stubClientConnector{meta: clientconnect.ClientMeta{ID: "alpha-cli", DisplayName: "Alpha", WireAPI: clientconnect.WireAPIResponses, External: true}},
	}); len(errs) != 0 {
		t.Fatalf("SetExternalConnectors errors: %v", errs)
	}

	var svc *Service
	metas := svc.ListClientConnectors()
	ids := make([]string, 0, len(metas))
	for _, m := range metas {
		ids = append(ids, m.ID)
	}
	wantOrder := []string{"magpie", "dima", "codex", "pi", "dsh", "alpha-cli", "zeta-cli"}
	if !slices.Equal(ids, wantOrder) {
		t.Fatalf("connector order = %v, want %v", ids, wantOrder)
	}

	if _, err := conn.Apply(t.Context(), clientconnect.GatewayInfo{}); err == nil || !strings.Contains(err.Error(), "deep link") {
		t.Fatalf("expected descriptive magpie Apply error, got %v", err)
	}
}

func TestMagpieConnectorAllTwelveConditionsAndRoundTrip(t *testing.T) {
	const gwURL = "http://127.0.0.1:11435/v1"
	imported := func() MagpieStatus {
		return MagpieStatus{
			Installed:              true,
			Running:                true,
			Version:                "0.9.4",
			Port:                   3425,
			LaunchCommand:          []string{"open", "/Applications/Magpie.app"},
			ProviderConfigured:     true,
			ProviderEnabled:        true,
			ProviderChatURL:        gwURL,
			ProviderURLMatches:     true,
			ProviderCurrentExposed: true,
			GatewayBaseURL:         gwURL,
			GatewayRunning:         true,
			ImportDeepLink:         MagpieImportDeepLink(gwURL),
		}
	}
	with := func(fn func(*MagpieStatus)) MagpieStatus {
		st := imported()
		fn(&st)
		return st
	}
	pluginBase := MagpieStatus{
		Installed:          true,
		Running:            true,
		Port:               3425,
		LaunchCommand:      []string{"open", "/Applications/Magpie.app"},
		ViaPlugin:          true,
		PluginSignedIn:     true,
		ShownModels:        []string{"qwen3-8b"},
		ProviderConfigured: true,
		ProviderEnabled:    true,
		GatewayBaseURL:     gwURL,
		GatewayRunning:     true,
	}
	routes := []GatewayRoute{{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", Scope: "local", IsCurrent: true}}

	cases := []struct {
		name            string
		status          MagpieStatus
		routes          []GatewayRoute
		wantPhase       clientconnect.ConnectPhase
		wantMagpiePhase string
		wantReady       bool
		wantUsesGW      bool
		wantAction      clientconnect.ActionKind
		wantURL         string
	}{
		{"missing", MagpieStatus{Port: 3425, GatewayBaseURL: gwURL}, routes, clientconnect.PhaseMissing, "missing", false, false, clientconnect.ActionOpenURL, MagpieWebsiteURL},
		{"plugin disabled", func() MagpieStatus { p := pluginBase; p.PluginOff, p.ProviderEnabled = true, false; return p }(), routes, clientconnect.PhaseDisabled, "plugin_disabled", false, false, clientconnect.ActionOpenURL, MagpiePluginLink},
		{"plugin needs sign in", func() MagpieStatus { p := pluginBase; p.PluginSignedIn = false; return p }(), routes, clientconnect.PhaseNeedsSignIn, "plugin_sign_in", false, false, clientconnect.ActionOpenURL, MagpiePluginLink},
		{"gateway down", with(func(s *MagpieStatus) { s.GatewayError = "port in use"; s.GatewayRunning = false; s.ImportDeepLink = "" }), routes, clientconnect.PhaseGatewayDown, "gateway_down", false, true, clientconnect.ActionNone, ""},
		{"needs connect", with(func(s *MagpieStatus) { s.ProviderConfigured, s.ProviderEnabled = false, false }), routes, clientconnect.PhaseNeedsConnect, "connect", false, false, clientconnect.ActionOpenURL, MagpieImportDeepLink(gwURL)},
		{"disabled imported", with(func(s *MagpieStatus) { s.ProviderEnabled = false }), routes, clientconnect.PhaseDisabled, "disabled", false, false, clientconnect.ActionLaunch, ""},
		{"disabled plugin removed", func() MagpieStatus { p := pluginBase; p.ProviderEnabled = false; return p }(), routes, clientconnect.PhaseDisabled, "disabled", false, false, clientconnect.ActionLaunch, ""},
		{"needs update url", with(func(s *MagpieStatus) { s.ProviderURLMatches = false }), routes, clientconnect.PhaseNeedsUpdate, "update", false, true, clientconnect.ActionOpenURL, MagpieImportDeepLink(gwURL)},
		{"needs update current hidden", with(func(s *MagpieStatus) { s.ProviderCurrentExposed = false }), routes, clientconnect.PhaseNeedsUpdate, "update", false, true, clientconnect.ActionOpenURL, MagpieImportDeepLink(gwURL)},
		{"not running", with(func(s *MagpieStatus) { s.Running = false }), routes, clientconnect.PhaseNotRunning, "not_running", false, true, clientconnect.ActionLaunch, ""},
		{"no model imported", imported(), nil, clientconnect.PhaseNoModel, "no_model", true, true, clientconnect.ActionStartModel, ""},
		{"no model plugin", pluginBase, nil, clientconnect.PhaseNoModel, "no_model", true, false, clientconnect.ActionStartModel, ""},
		{"ready imported", imported(), routes, clientconnect.PhaseReady, "ready", true, true, clientconnect.ActionLaunch, ""},
		{"plugin models outdated", func() MagpieStatus { p := pluginBase; p.ShownModels = []string{"old-model"}; return p }(), routes, clientconnect.PhaseModelsOutdated, "plugin_stale", false, false, clientconnect.ActionLaunch, ""},
		{"plugin ready", pluginBase, routes, clientconnect.PhaseReady, "plugin_ready", true, false, clientconnect.ActionLaunch, ""},
		{"plugin ignores gateway error", func() MagpieStatus { p := pluginBase; p.GatewayError = "port busy"; return p }(), routes, clientconnect.PhaseReady, "plugin_ready", true, false, clientconnect.ActionLaunch, ""},
		{"plugin current uses gateway", func() MagpieStatus {
			p := pluginBase
			p.ShownModels = []string{"current", "old-model"}
			p.ProviderCurrentExposed = true
			return p
		}(), routes, clientconnect.PhaseReady, "ready", true, true, clientconnect.ActionLaunch, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := magpieStatusToClientStatus(tc.status, tc.routes)
			if cs.Kind != clientconnect.ClientKindDesktop || cs.CanConfigure || cs.CanRestore || cs.CanLaunch != (len(tc.status.LaunchCommand) > 0) {
				t.Fatalf("capability mismatch: kind=%q canCfg=%v canRestore=%v canLaunch=%v", cs.Kind, cs.CanConfigure, cs.CanRestore, cs.CanLaunch)
			}
			if cs.Phase != tc.wantPhase || cs.Ready != tc.wantReady || cs.UsesGateway != tc.wantUsesGW {
				t.Fatalf("status mismatch: phase=%q(want %q) ready=%v(want %v) usesGW=%v(want %v)",
					cs.Phase, tc.wantPhase, cs.Ready, tc.wantReady, cs.UsesGateway, tc.wantUsesGW)
			}
			if cs.Extra["magpie_phase"] != tc.wantMagpiePhase {
				t.Fatalf("magpie_phase=%v, want %q", cs.Extra["magpie_phase"], tc.wantMagpiePhase)
			}
			if cs.PrimaryAction.Kind != tc.wantAction || (tc.wantURL != "" && cs.PrimaryAction.URL != tc.wantURL) {
				t.Fatalf("primary_action=%+v, want kind=%q url=%q", cs.PrimaryAction, tc.wantAction, tc.wantURL)
			}
			if tc.wantAction == clientconnect.ActionLaunch && !slices.Equal(cs.PrimaryAction.LaunchCommand, tc.status.LaunchCommand) {
				t.Fatalf("launch command=%v, want %v", cs.PrimaryAction.LaunchCommand, tc.status.LaunchCommand)
			}
		})
	}

	// Verify model lists in Extra and lossless MagpieStatusFromClientStatus (direct + JSON round-trip).
	stale := pluginBase
	stale.ShownModels = []string{"qwen3-8b", "old-model"}
	cs := magpieStatusToClientStatus(stale, []GatewayRoute{
		{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", Scope: "local", IsCurrent: true},
		{ModelID: "gemma-27b", UpstreamModel: "gemma-27b", Scope: "local"},
	})
	if !slices.Equal(extraStringSlice(cs.Extra, "usable_models"), []string{"qwen3-8b"}) ||
		!slices.Equal(extraStringSlice(cs.Extra, "missing_models"), []string{"gemma-27b"}) ||
		!slices.Equal(extraStringSlice(cs.Extra, "stopped_models"), []string{"old-model"}) {
		t.Fatalf("unexpected model lists in Extra: %+v", cs.Extra)
	}

	raw, err := json.Marshal(cs)
	must(t, err)
	var decoded ClientStatus
	must(t, json.Unmarshal(raw, &decoded))
	rt, ok := MagpieStatusFromClientStatus(decoded)
	if !ok || !rt.ViaPlugin || !rt.PluginSignedIn || rt.Port != 3425 || !slices.Equal(rt.ShownModels, stale.ShownModels) || !slices.Equal(rt.LaunchCommand, stale.LaunchCommand) {
		t.Fatalf("MagpieStatusFromClientStatus JSON round-trip mismatch: ok=%v got=%+v", ok, rt)
	}
	if _, ok := MagpieStatusFromClientStatus(ClientStatus{ClientID: "codex"}); ok {
		t.Fatal("MagpieStatusFromClientStatus should return false for non-magpie status")
	}
}

func TestServiceClientConnectAPIsConcurrencyAndTimeout(t *testing.T) {
	t.Cleanup(func() { clientconnect.SetExternalConnectors(nil) })
	prevTimeout := clientDetectTimeout
	clientDetectTimeout = 150 * time.Millisecond
	t.Cleanup(func() { clientDetectTimeout = prevTimeout })

	svc := newTestService(t, initTestWorkspace(t))
	svcID := ServiceIDFor("qwen.gguf", "llama-cpp")
	svc.mu.Lock()
	svc.services[svcID] = &engineEntry{
		state: EngineState{
			ServiceID: svcID, State: "running", Endpoint: "http://127.0.0.1:18080",
			ModelName: "qwen.gguf", ServedModel: "qwen3-8b", EngineName: "llama-cpp", StartedAt: now(),
		},
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	close(svc.services[svcID].done)
	svc.mu.Unlock()

	gw, err := StartLocalGateway(svc, LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	must(t, err)
	defer func() { _ = gw.Close(t.Context()) }()

	info := svc.ClientGatewayInfo()
	if !info.Running || info.BaseURL != gw.BaseURL() || info.CurrentModel != LocalGatewayCurrentModel || len(info.Routes) != 1 || info.Routes[0].UpstreamModel != "qwen3-8b" {
		t.Fatalf("unexpected ClientGatewayInfo: %+v", info)
	}

	if errs := clientconnect.SetExternalConnectors([]clientconnect.Connector{
		stubClientConnector{
			meta: clientconnect.ClientMeta{ID: "ext-fast", DisplayName: "Fast Ext", WireAPI: clientconnect.WireAPIChatCompletions, External: true},
			detectFn: func(_ context.Context, g clientconnect.GatewayInfo) clientconnect.ClientStatus {
				return clientconnect.ClientStatus{Installed: true, Configured: true, Ready: g.Running, Phase: clientconnect.PhaseReady}
			},
			applyFn: func(_ context.Context, g clientconnect.GatewayInfo) (clientconnect.ApplyResult, error) {
				return clientconnect.ApplyResult{ConfigPath: "/tmp/ext-fast.json", Message: "connected to " + g.BaseURL}, nil
			},
		},
		stubClientConnector{
			meta: clientconnect.ClientMeta{ID: "ext-slow", DisplayName: "Slow Ext", WireAPI: clientconnect.WireAPIResponses, External: true},
			detectFn: func(ctx context.Context, _ clientconnect.GatewayInfo) clientconnect.ClientStatus {
				<-ctx.Done()
				return clientconnect.ClientStatus{Phase: clientconnect.PhaseMissing, Summary: "timed out"}
			},
			applyFn: func(context.Context, clientconnect.GatewayInfo) (clientconnect.ApplyResult, error) {
				return clientconnect.ApplyResult{}, errors.New("write denied")
			},
		},
	}); len(errs) != 0 {
		t.Fatalf("SetExternalConnectors: %v", errs)
	}

	start := time.Now()
	statuses := svc.DetectClients(t.Context())
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("DetectClients took too long (%v); per-client timeout should bound slow clients", elapsed)
	}
	metas := svc.ListClientConnectors()
	if len(statuses) != len(metas) {
		t.Fatalf("DetectClients len=%d, want %d", len(statuses), len(metas))
	}
	for i, m := range metas {
		if statuses[i].ClientID != m.ID || statuses[i].DisplayName != m.DisplayName {
			t.Fatalf("DetectClients[%d] = (%q,%q), want (%q,%q)", i, statuses[i].ClientID, statuses[i].DisplayName, m.ID, m.DisplayName)
		}
	}
	if slow := statuses[len(statuses)-1]; slow.ClientID != "ext-slow" || slow.Summary != "timed out" {
		t.Fatalf("expected slow client bounded by timeout, got %+v", slow)
	}

	// DetectClient lookups.
	if st, apiErr := svc.DetectClient(t.Context(), "EXT-FAST"); apiErr != nil || !st.Ready || st.ClientID != "ext-fast" {
		t.Fatalf("DetectClient(EXT-FAST) = %+v, err=%+v", st, apiErr)
	}
	if _, apiErr := svc.DetectClient(t.Context(), "   "); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("expected invalid_request for empty id, got %+v", apiErr)
	}
	if _, apiErr := svc.DetectClient(t.Context(), "missing-client"); apiErr == nil || apiErr.Code != "not_found" {
		t.Fatalf("expected not_found for unknown id, got %+v", apiErr)
	}

	// ApplyClientConnect success + error paths.
	if res, apiErr := svc.ApplyClientConnect(t.Context(), "ext-fast"); apiErr != nil || res.ConfigPath != "/tmp/ext-fast.json" || !strings.Contains(res.Message, gw.BaseURL()) {
		t.Fatalf("ApplyClientConnect(ext-fast) = %+v, err=%+v", res, apiErr)
	}
	if _, apiErr := svc.ApplyClientConnect(t.Context(), "magpie"); apiErr == nil || apiErr.Code != "client_connect_failed" || !strings.Contains(apiErr.Message, "deep link") {
		t.Fatalf("expected client_connect_failed for magpie, got %+v", apiErr)
	}
	if _, apiErr := svc.ApplyClientConnect(t.Context(), ""); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("expected invalid_request for empty apply id, got %+v", apiErr)
	}
	if _, apiErr := svc.ApplyClientConnect(t.Context(), "missing-client"); apiErr == nil || apiErr.Code != "not_found" {
		t.Fatalf("expected not_found for missing apply id, got %+v", apiErr)
	}
}

func TestServiceDiscoverExcludesDynamicClientConnectors(t *testing.T) {
	prevDiscover := discoverServices
	discoverServices = func(context.Context) (*platforms.ServiceDiscoveryExecution, error) {
		return &platforms.ServiceDiscoveryExecution{
			ExitCode: 0, Status: "discovered", Completeness: "complete", Limitations: []string{},
			Result: &platforms.ServiceDiscovery{
				Status: "discovered",
				Services: []platforms.DiscoveredService{
					{PID: 101, ProcessName: "magpie-helper", Endpoints: []platforms.DiscoveredEndpoint{{URL: "http://127.0.0.1:3425"}}},
					{PID: 102, ProcessName: "ext-client-daemon", Endpoints: []platforms.DiscoveredEndpoint{{URL: "http://127.0.0.1:3426"}}},
					{PID: 103, ProcessName: "llama-server", Endpoints: []platforms.DiscoveredEndpoint{{URL: "http://127.0.0.1:8080"}}},
				},
			},
		}, nil
	}
	t.Cleanup(func() { discoverServices = prevDiscover })

	svc := newTestService(t, initTestWorkspace(t))
	t.Cleanup(func() { clientconnect.SetExternalConnectors(nil) })
	if errs := clientconnect.SetExternalConnectors([]clientconnect.Connector{
		stubClientConnector{meta: clientconnect.ClientMeta{
			ID: "ext-client", DisplayName: "Ext Client", WireAPI: clientconnect.WireAPIChatCompletions,
			ProcessExcludes: []string{"ext-client"}, External: true,
		}},
	}); len(errs) != 0 {
		t.Fatalf("SetExternalConnectors: %v", errs)
	}
	disc, apiErr := svc.Discover(t.Context())
	if apiErr != nil {
		t.Fatalf("Discover failed: %+v", apiErr)
	}
	if len(disc.Services) != 1 || disc.Services[0].ProcessName != "llama-server" {
		t.Fatalf("expected only llama-server after dynamic client exclusion, got %+v", disc.Services)
	}
}

func TestStudioStartupLoadsAgentAndClientExtensions(t *testing.T) {
	t.Cleanup(func() { extensions.ApplyToCore(nil) })

	extDir := t.TempDir()
	agentManifest := `{
		"schema_version": 1,
		"id": "demo-agent",
		"version": "1.0.0",
		"display_name": "Demo Agent",
		"protocol_mode": "native_chat",
		"command": "python3",
		"args": ["agent.py"]
	}`
	clientSpec := `{
		"schema_version": 1,
		"id": "demo-client",
		"display_name": "Demo Client",
		"wire_api": "responses",
		"process_excludes": ["demo-client"],
		"strip_header_prefixes": ["x-demo-client-"],
		"detect": {
			"binary": "demo-client",
			"config_path": "~/.demo-client/config.json"
		},
		"config_write": {
			"mode": "file_template",
			"path": "~/.demo-client/config.json",
			"template": "{\"baseUrl\":\"{{gateway_base_url}}\"}"
		}
	}`
	mustWriteFile(t, filepath.Join(extDir, "agents", "demo_agent", "extension.json"), []byte(agentManifest), 0o644)
	mustWriteFile(t, filepath.Join(extDir, "clients", "demo-client.client.json"), []byte(clientSpec), 0o644)
	t.Setenv(extensions.EnvExtDir, extDir)

	svc := newTestService(t, t.TempDir())
	if _, err := agentbench.LookupDriver("demo-agent"); err != nil {
		t.Fatalf("Service.New did not load external agent extension demo-agent: %v", err)
	}
	if conn, ok := clientconnect.Lookup("demo-client"); !ok || !conn.Meta().External || conn.Meta().WireAPI != clientconnect.WireAPIResponses {
		t.Fatalf("Service.New did not load external client extension demo-client: ok=%v", ok)
	}
	if !slices.ContainsFunc(svc.ListClientConnectors(), func(m ClientMeta) bool { return m.ID == "demo-client" }) {
		t.Fatal("ListClientConnectors missing loaded external client demo-client")
	}
	if !slices.Contains(clientconnect.AllStripHeaderPrefixes(), "x-demo-client-") {
		t.Fatalf("AllStripHeaderPrefixes missing x-demo-client-: %v", clientconnect.AllStripHeaderPrefixes())
	}
	if !clientconnect.IsExcludedProcess("demo-client-helper", "") {
		t.Fatal("IsExcludedProcess did not exclude loaded external client process")
	}
}

func TestNormalizeAgentBenchRequestRemoteScopeAllowsExternalDriver(t *testing.T) {
	t.Cleanup(func() { extensions.ApplyToCore(nil) })
	extensions.ApplyToCore(nil)

	req := StartAgentBenchRequest{Model: "m1", Engine: "llama-cpp", AgentID: "pi"}
	if _, err := normalizeAgentBenchRequest(req); err == nil || err.Code != "agent_driver_unsupported" {
		t.Fatalf("local scope must reject unregistered driver pi, got %+v", err)
	}
	norm, err := normalizeAgentBenchRequestWithScope(req, false)
	if err != nil || norm.AgentID != "pi" {
		t.Fatalf("remote scope must accept valid remote driver id pi, got norm=%+v err=%+v", norm, err)
	}
	bad := StartAgentBenchRequest{Model: "m1", Engine: "llama-cpp", AgentID: "bad driver!"}
	if _, err := normalizeAgentBenchRequestWithScope(bad, false); err == nil || err.Code != "agent_driver_unsupported" {
		t.Fatalf("remote scope must reject invalid driver id format, got %+v", err)
	}
}

type fullStubClientConnector struct {
	stubClientConnector
	restoreFn func(ctx context.Context, gw clientconnect.GatewayInfo) (clientconnect.RestoreResult, error)
	launchFn  func(ctx context.Context, gw clientconnect.GatewayInfo, opts clientconnect.LaunchOptions) (clientconnect.LaunchPlan, error)
}

func (c fullStubClientConnector) Restore(ctx context.Context, gw clientconnect.GatewayInfo) (clientconnect.RestoreResult, error) {
	if c.restoreFn != nil {
		return c.restoreFn(ctx, gw)
	}
	return clientconnect.RestoreResult{ConfigPath: "/tmp/" + c.meta.ID + ".json", Removed: true, Message: "restored"}, nil
}

func (c fullStubClientConnector) PrepareLaunch(ctx context.Context, gw clientconnect.GatewayInfo, opts clientconnect.LaunchOptions) (clientconnect.LaunchPlan, error) {
	if c.launchFn != nil {
		return c.launchFn(ctx, gw, opts)
	}
	return clientconnect.LaunchPlan{
		ClientID: c.meta.ID, DisplayName: c.meta.DisplayName, Binary: "/usr/local/bin/" + c.meta.ID,
		Args: []string{"--model", gw.CurrentModel}, Interactive: true, Model: gw.CurrentModel, GatewayURL: gw.BaseURL,
	}, nil
}

func TestServiceApplyWithModelRestoreAndLaunchClient(t *testing.T) {
	t.Cleanup(func() { clientconnect.SetExternalConnectors(nil) })

	prevLaunch := launchClientPlan
	prevMagpieDetect := detectMagpieForLaunch
	t.Cleanup(func() {
		launchClientPlan = prevLaunch
		detectMagpieForLaunch = prevMagpieDetect
	})

	svc := newTestService(t, initTestWorkspace(t))
	gw, err := StartLocalGateway(svc, LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	must(t, err)
	defer func() { _ = gw.Close(t.Context()) }()

	var (
		applyModels   []string
		applyOrder    []string
		restoreCalls  int
		restoreErr    error
		applyFail     error
		launchHookErr error
		launchedPlans []clientconnect.LaunchPlan
	)
	launchClientPlan = func(plan clientconnect.LaunchPlan) error {
		launchedPlans = append(launchedPlans, plan)
		return launchHookErr
	}

	if errs := clientconnect.SetExternalConnectors([]clientconnect.Connector{
		fullStubClientConnector{
			stubClientConnector: stubClientConnector{
				meta: clientconnect.ClientMeta{ID: "ext-launchable", DisplayName: "Launchable CLI", Kind: clientconnect.ClientKindCLI, WireAPI: clientconnect.WireAPIResponses, External: true},
				applyFn: func(_ context.Context, g clientconnect.GatewayInfo) (clientconnect.ApplyResult, error) {
					applyModels = append(applyModels, g.CurrentModel)
					applyOrder = append(applyOrder, "apply:"+g.CurrentModel)
					if applyFail != nil {
						return clientconnect.ApplyResult{}, applyFail
					}
					return clientconnect.ApplyResult{ConfigPath: "/tmp/ext-launchable.toml", Message: "applied " + g.CurrentModel}, nil
				},
			},
			restoreFn: func(_ context.Context, _ clientconnect.GatewayInfo) (clientconnect.RestoreResult, error) {
				restoreCalls++
				if restoreErr != nil {
					return clientconnect.RestoreResult{}, restoreErr
				}
				return clientconnect.RestoreResult{ConfigPath: "/tmp/ext-launchable.toml", Removed: true, Message: "removed"}, nil
			},
			launchFn: func(_ context.Context, g clientconnect.GatewayInfo, opts clientconnect.LaunchOptions) (clientconnect.LaunchPlan, error) {
				applyOrder = append(applyOrder, "prepare:"+g.CurrentModel)
				return clientconnect.LaunchPlan{
					ClientID: "ext-launchable", DisplayName: "Launchable CLI", Binary: "/usr/local/bin/ext-launchable",
					Args: []string{"--model", g.CurrentModel}, Interactive: true, Model: g.CurrentModel, GatewayURL: g.BaseURL,
					WorkDir: opts.WorkDir,
				}, nil
			},
		},
		stubClientConnector{
			meta: clientconnect.ClientMeta{ID: "ext-no-launch", DisplayName: "No Launch", WireAPI: clientconnect.WireAPIChatCompletions, External: true},
			applyFn: func(_ context.Context, _ clientconnect.GatewayInfo) (clientconnect.ApplyResult, error) {
				t.Errorf("Apply must not be called when connector does not support launch")
				return clientconnect.ApplyResult{}, nil
			},
		},
	}); len(errs) != 0 {
		t.Fatalf("SetExternalConnectors: %v", errs)
	}

	// ApplyClientConnectWithModel passes explicit model override; empty model falls back to "current".
	res, apiErr := svc.ApplyClientConnectWithModel(t.Context(), "ext-launchable", "qwen3-8b")
	if apiErr != nil || res.Message != "applied qwen3-8b" {
		t.Fatalf("ApplyClientConnectWithModel explicit = %+v, err=%+v", res, apiErr)
	}
	res, apiErr = svc.ApplyClientConnect(t.Context(), "ext-launchable")
	if apiErr != nil || res.Message != "applied "+LocalGatewayCurrentModel {
		t.Fatalf("ApplyClientConnect default = %+v, err=%+v", res, apiErr)
	}
	if !slices.Equal(applyModels, []string{"qwen3-8b", LocalGatewayCurrentModel}) {
		t.Fatalf("applyModels = %v", applyModels)
	}

	// RestoreClientConnect success, runtime error, unsupported (magpie), and validation errors.
	rRes, apiErr := svc.RestoreClientConnect(t.Context(), "ext-launchable")
	if apiErr != nil || !rRes.Removed || rRes.ConfigPath != "/tmp/ext-launchable.toml" || restoreCalls != 1 {
		t.Fatalf("RestoreClientConnect = %+v, err=%+v, calls=%d", rRes, apiErr, restoreCalls)
	}
	restoreErr = errors.New("disk read-only")
	if _, apiErr := svc.RestoreClientConnect(t.Context(), "ext-launchable"); apiErr == nil || apiErr.Code != "client_restore_failed" {
		t.Fatalf("expected client_restore_failed, got %+v", apiErr)
	}
	restoreErr = nil
	if _, apiErr := svc.RestoreClientConnect(t.Context(), "magpie"); apiErr == nil || apiErr.Code != "client_restore_failed" {
		t.Fatalf("expected magpie restore unsupported error, got %+v", apiErr)
	}
	if _, apiErr := svc.RestoreClientConnect(t.Context(), ""); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("expected invalid_request, got %+v", apiErr)
	}
	if _, apiErr := svc.RestoreClientConnect(t.Context(), "unknown-id"); apiErr == nil || apiErr.Code != "not_found" {
		t.Fatalf("expected not_found, got %+v", apiErr)
	}

	// LaunchClient auto-applies config first, then prepares plan and invokes launchClientPlan hook.
	applyOrder = nil
	plan, apiErr := svc.LaunchClient(t.Context(), "ext-launchable", clientconnect.LaunchOptions{Model: "gemma-27b", WorkDir: "/tmp"})
	if apiErr != nil {
		t.Fatalf("LaunchClient failed: %+v", apiErr)
	}
	if !slices.Equal(applyOrder, []string{"apply:gemma-27b", "prepare:gemma-27b"}) {
		t.Fatalf("LaunchClient order = %v, want auto-apply before prepare", applyOrder)
	}
	if plan.Model != "gemma-27b" || !plan.Interactive || plan.WorkDir != "/tmp" || len(launchedPlans) != 1 {
		t.Fatalf("unexpected LaunchPlan: %+v (launched=%d)", plan, len(launchedPlans))
	}

	// Auto-apply failure aborts before invoking terminal launcher.
	applyFail = errors.New("permission denied")
	if _, apiErr := svc.LaunchClient(t.Context(), "ext-launchable", clientconnect.LaunchOptions{Model: "gemma-27b"}); apiErr == nil || apiErr.Code != "client_launch_failed" || !strings.Contains(apiErr.Message, "permission denied") {
		t.Fatalf("expected apply error on LaunchClient, got %+v", apiErr)
	}
	if len(launchedPlans) != 1 {
		t.Fatalf("launcher should not run when auto-apply fails, launched=%d", len(launchedPlans))
	}
	applyFail = nil

	// Terminal launcher error surfaces as client_launch_failed.
	launchHookErr = errors.New("no terminal emulator")
	if _, apiErr := svc.LaunchClient(t.Context(), "ext-launchable", clientconnect.LaunchOptions{}); apiErr == nil || apiErr.Code != "client_launch_failed" {
		t.Fatalf("expected client_launch_failed on hook error, got %+v", apiErr)
	}
	launchHookErr = nil

	// Connector without Launch capability fails early without calling Apply.
	if _, apiErr := svc.LaunchClient(t.Context(), "ext-no-launch", clientconnect.LaunchOptions{}); apiErr == nil || apiErr.Code != "client_launch_failed" {
		t.Fatalf("expected client_launch_failed for non-launchable connector, got %+v", apiErr)
	}
	if _, apiErr := svc.LaunchClient(t.Context(), "", clientconnect.LaunchOptions{}); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("expected invalid_request, got %+v", apiErr)
	}
	if _, apiErr := svc.LaunchClient(t.Context(), "missing-id", clientconnect.LaunchOptions{}); apiErr == nil || apiErr.Code != "not_found" {
		t.Fatalf("expected not_found, got %+v", apiErr)
	}

	// Magpie launch: installed runs non-interactive LaunchPlan; missing returns actionable error.
	detectMagpieForLaunch = func(context.Context, *Service) MagpieStatus {
		return MagpieStatus{Installed: true, LaunchCommand: []string{"open", "/Applications/Magpie.app"}}
	}
	mPlan, apiErr := svc.LaunchClient(t.Context(), "magpie", clientconnect.LaunchOptions{})
	if apiErr != nil || mPlan.Binary != "open" || !slices.Equal(mPlan.Args, []string{"/Applications/Magpie.app"}) || mPlan.Interactive {
		t.Fatalf("Magpie LaunchClient = %+v, err=%+v", mPlan, apiErr)
	}
	detectMagpieForLaunch = func(context.Context, *Service) MagpieStatus { return MagpieStatus{} }
	if _, apiErr := svc.LaunchClient(t.Context(), "magpie", clientconnect.LaunchOptions{}); apiErr == nil || apiErr.Code != "client_launch_failed" || !strings.Contains(apiErr.Message, "Magpie") {
		t.Fatalf("expected actionable Magpie not installed error, got %+v", apiErr)
	}

	// Legacy v1 RPC/custom connectors omitting CanConfigure derive it from PrimaryAction.Kind.
	legacy := normalizeClientStatus(stubClientConnector{
		meta: clientconnect.ClientMeta{ID: "legacy-rpc", DisplayName: "Legacy RPC", WireAPI: clientconnect.WireAPIChatCompletions},
	}, clientconnect.ClientStatus{
		Installed:     true,
		Phase:         clientconnect.PhaseNeedsConnect,
		PrimaryAction: clientconnect.ConnectAction{Kind: clientconnect.ActionWriteConfig},
	})
	if !legacy.CanConfigure {
		t.Fatalf("expected CanConfigure=true derived from ActionWriteConfig, got %+v", legacy)
	}
}
