package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"inferyard/internal/clientconnect"
)

// Convenient aliases for Studio callers that consume clientconnect types via core.
type (
	ClientMeta          = clientconnect.ClientMeta
	ClientStatus        = clientconnect.ClientStatus
	ClientApplyResult   = clientconnect.ApplyResult
	ClientRestoreResult = clientconnect.RestoreResult
	ClientLaunchOptions = clientconnect.LaunchOptions
	ClientLaunchPlan    = clientconnect.LaunchPlan
	ClientConnectPhase  = clientconnect.ConnectPhase
	ClientConnectAction = clientconnect.ConnectAction
	ClientActionKind    = clientconnect.ActionKind
	ClientGatewayInfo   = clientconnect.GatewayInfo
)

var (
	clientDetectTimeout   = 5 * time.Second
	clientApplyTimeout    = 10 * time.Second
	launchClientPlan      = clientconnect.LaunchInTerminal
	detectMagpieForLaunch = func(ctx context.Context, s *Service) MagpieStatus {
		return s.DetectMagpie(ctx)
	}
)

func init() {
	if err := clientconnect.SetBuiltin(magpieConnector{}); err != nil {
		panic(fmt.Sprintf("core: register built-in magpie connector: %v", err))
	}
}

type magpieConnector struct{}

var _ clientconnect.Connector = magpieConnector{}

func (magpieConnector) Meta() clientconnect.ClientMeta {
	return clientconnect.ClientMeta{
		ID:                  "magpie",
		DisplayName:         "Magpie",
		Description:         "Use local InferYard models directly inside the Magpie desktop app.",
		WebsiteURL:          MagpieWebsiteURL,
		Kind:                clientconnect.ClientKindDesktop,
		WireAPI:             clientconnect.WireAPIChatCompletions,
		Priority:            10,
		ProcessExcludes:     []string{"magpie"},
		ExecutableExcludes:  []string{"magpie.app"},
		StripHeaderPrefixes: []string{"x-magpie-"},
		Builtin:             true,
	}
}

func (magpieConnector) Detect(ctx context.Context, gw clientconnect.GatewayInfo) clientconnect.ClientStatus {
	deps := magpieProbeDeps{
		goos: runtime.GOOS, gatewayBaseURL: gw.BaseURL, gatewayRunning: gw.Running, gatewayError: strings.TrimSpace(gw.Error),
		getenv: os.Getenv, userHomeDir: os.UserHomeDir, readFile: os.ReadFile, stat: os.Stat, lookPath: exec.LookPath,
		httpClient: magpieProbeHTTPClient, helloURL: magpieHelloURL,
	}
	return magpieStatusToClientStatus(detectMagpieWithDeps(ctx, deps), gatewayRoutesFromClientInfo(gw.Routes))
}

func (magpieConnector) Apply(_ context.Context, _ clientconnect.GatewayInfo) (clientconnect.ApplyResult, error) {
	return clientconnect.ApplyResult{}, errors.New("magpie uses deep link or app launch rather than direct config write")
}

func gatewayRoutesFromClientInfo(in []clientconnect.GatewayRoute) []GatewayRoute {
	out := make([]GatewayRoute, 0, len(in))
	for _, r := range in {
		out = append(out, GatewayRoute{
			ModelID: r.ModelID, UpstreamModel: r.UpstreamModel, DisplayName: r.DisplayName,
			Scope: r.Scope, NodeID: r.NodeID, NodeName: r.NodeName, IsCurrent: r.IsCurrent,
		})
	}
	return out
}

func openURLAction(labelKey, label, rawURL string) clientconnect.ConnectAction {
	return clientconnect.ConnectAction{Kind: clientconnect.ActionOpenURL, LabelKey: labelKey, Label: label, URL: rawURL}
}

func magpieStatusToClientStatus(st MagpieStatus, routes []GatewayRoute) clientconnect.ClientStatus {
	models := st.PluginModels(routes)
	usesGateway := st.ProviderConfigured && st.ProviderEnabled && (!st.ViaPlugin || st.ProviderCurrentExposed)
	importLink := cmp.Or(strings.TrimSpace(st.ImportDeepLink), MagpieImportDeepLink(st.GatewayBaseURL))
	launchAction := func() clientconnect.ConnectAction {
		if len(st.LaunchCommand) == 0 {
			return clientconnect.ConnectAction{}
		}
		return clientconnect.ConnectAction{
			Kind: clientconnect.ActionLaunch, LabelKey: "services.magpie.action.open",
			Label: "Open Magpie", LaunchCommand: slices.Clone(st.LaunchCommand),
		}
	}

	var (
		phase       clientconnect.ConnectPhase
		magpiePhase string
		summary     string
		action      clientconnect.ConnectAction
	)
	switch {
	case !st.Installed && !st.Running:
		phase, magpiePhase, summary = clientconnect.PhaseMissing, "missing", "Magpie is not installed"
		action = openURLAction("services.magpie.action.download", "Download Magpie", MagpieWebsiteURL)
	case st.PluginOff:
		phase, magpiePhase, summary = clientconnect.PhaseDisabled, "plugin_disabled", "InferYard plugin is disabled in Magpie"
		action = openURLAction("services.magpie.action.open_plugin", "Open plugin in Magpie", MagpiePluginLink)
	case st.ViaPlugin && !st.PluginSignedIn:
		phase, magpiePhase, summary = clientconnect.PhaseNeedsSignIn, "plugin_sign_in", "InferYard plugin in Magpie needs sign-in"
		action = openURLAction("services.magpie.action.open_plugin", "Open plugin in Magpie", MagpiePluginLink)
	case !st.ViaPlugin && strings.TrimSpace(st.GatewayError) != "":
		phase, magpiePhase = clientconnect.PhaseGatewayDown, "gateway_down"
		summary = cmp.Or(strings.TrimSpace(st.GatewayError), "InferYard local gateway is unavailable")
	case !st.ProviderConfigured:
		phase, magpiePhase, summary = clientconnect.PhaseNeedsConnect, "connect", "Magpie is not yet connected to InferYard"
		action = openURLAction("services.magpie.action.connect", "Connect in Magpie", importLink)
	case !st.ProviderEnabled:
		phase, magpiePhase, summary = clientconnect.PhaseDisabled, "disabled", "InferYard provider is disabled in Magpie"
		action = launchAction()
	case !st.ViaPlugin && (!st.ProviderURLMatches || !st.ProviderCurrentExposed):
		phase, magpiePhase, summary = clientconnect.PhaseNeedsUpdate, "update", "Magpie provider configuration needs updating"
		action = openURLAction("services.magpie.action.update", "Update in Magpie", importLink)
	case !st.Running:
		phase, magpiePhase, summary = clientconnect.PhaseNotRunning, "not_running", "Magpie is configured but not currently running"
		action = launchAction()
	case len(routes) == 0:
		phase, magpiePhase, summary = clientconnect.PhaseNoModel, "no_model", "Magpie is connected; start a model in InferYard to route requests"
		action = clientconnect.ConnectAction{Kind: clientconnect.ActionStartModel, LabelKey: "common.action.start_model", Label: "Start a model"}
	case st.ProviderCurrentExposed:
		phase, magpiePhase, summary = clientconnect.PhaseReady, "ready", "Magpie is connected to InferYard"
		action = launchAction()
	case len(models.Missing) > 0:
		phase, magpiePhase, summary = clientconnect.PhaseModelsOutdated, "plugin_stale", "Magpie plugin model list is outdated"
		action = launchAction()
	default:
		phase, magpiePhase, summary = clientconnect.PhaseReady, "plugin_ready", "Magpie plugin is connected to InferYard"
		action = launchAction()
	}

	extra := map[string]any{
		"magpie_phase":             magpiePhase,
		"port":                     st.Port,
		"via_plugin":               st.ViaPlugin,
		"plugin_off":               st.PluginOff,
		"plugin_signed_in":         st.PluginSignedIn,
		"provider_enabled":         st.ProviderEnabled,
		"provider_url_matches":     st.ProviderURLMatches,
		"provider_current_exposed": st.ProviderCurrentExposed,
		"gateway_running":          st.GatewayRunning,
	}
	for k, v := range map[string]string{
		"provider_chat_url": st.ProviderChatURL,
		"gateway_base_url":  st.GatewayBaseURL,
		"gateway_error":     st.GatewayError,
		"import_deep_link":  st.ImportDeepLink,
	} {
		if v != "" {
			extra[k] = v
		}
	}
	for k, v := range map[string][]string{
		"launch_command": st.LaunchCommand,
		"shown_models":   st.ShownModels,
		"usable_models":  models.Usable,
		"missing_models": models.Missing,
		"stopped_models": models.Stopped,
	} {
		if len(v) > 0 {
			extra[k] = slices.Clone(v)
		}
	}

	return clientconnect.ClientStatus{
		ClientID: "magpie", DisplayName: "Magpie", Kind: clientconnect.ClientKindDesktop,
		Installed: st.Installed, Running: st.Running, Configured: st.ProviderConfigured,
		Ready: phase == clientconnect.PhaseReady || phase == clientconnect.PhaseNoModel, UsesGateway: usesGateway,
		CanConfigure: false, CanLaunch: len(st.LaunchCommand) > 0, CanRestore: false,
		Version: st.Version, Phase: phase, Summary: summary, PrimaryAction: action, Extra: extra,
	}
}

// MagpieStatusFromClientStatus reconstructs a MagpieStatus from a Magpie ClientStatus.
func MagpieStatusFromClientStatus(cs ClientStatus) (MagpieStatus, bool) {
	if clientconnect.NormalizeID(cs.ClientID) != "magpie" {
		return MagpieStatus{}, false
	}
	launchCmd := extraStringSlice(cs.Extra, "launch_command")
	if len(launchCmd) == 0 && len(cs.PrimaryAction.LaunchCommand) > 0 {
		launchCmd = slices.Clone(cs.PrimaryAction.LaunchCommand)
	}
	return MagpieStatus{
		Installed: cs.Installed, LaunchCommand: launchCmd, Running: cs.Running, Version: cs.Version,
		Port: extraInt(cs.Extra, "port"), ViaPlugin: extraBool(cs.Extra, "via_plugin"),
		PluginOff: extraBool(cs.Extra, "plugin_off"), PluginSignedIn: extraBool(cs.Extra, "plugin_signed_in"),
		ShownModels: extraStringSlice(cs.Extra, "shown_models"), ProviderConfigured: cs.Configured,
		ProviderEnabled: extraBool(cs.Extra, "provider_enabled"), ProviderChatURL: extraString(cs.Extra, "provider_chat_url"),
		ProviderURLMatches: extraBool(cs.Extra, "provider_url_matches"), ProviderCurrentExposed: extraBool(cs.Extra, "provider_current_exposed"),
		GatewayBaseURL: extraString(cs.Extra, "gateway_base_url"), GatewayRunning: extraBool(cs.Extra, "gateway_running"),
		GatewayError: extraString(cs.Extra, "gateway_error"), ImportDeepLink: extraString(cs.Extra, "import_deep_link"),
	}, true
}

func extraBool(m map[string]any, key string) bool     { v, _ := m[key].(bool); return v }
func extraString(m map[string]any, key string) string { v, _ := m[key].(string); return v }
func extraInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func extraStringSlice(m map[string]any, key string) []string {
	switch v := m[key].(type) {
	case []string:
		return slices.Clone(v)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return pick(len(out) == 0, ([]string)(nil), out)
	default:
		return nil
	}
}

func normalizeClientStatus(c clientconnect.Connector, st clientconnect.ClientStatus) clientconnect.ClientStatus {
	meta := c.Meta()
	st.ClientID = cmp.Or(strings.TrimSpace(st.ClientID), meta.ID)
	st.DisplayName = cmp.Or(strings.TrimSpace(st.DisplayName), meta.DisplayName)
	st.Kind = cmp.Or(strings.TrimSpace(st.Kind), meta.Kind)
	if !st.CanConfigure && st.PrimaryAction.Kind == clientconnect.ActionWriteConfig {
		st.CanConfigure = true
	}
	if !st.CanLaunch && st.PrimaryAction.Kind == clientconnect.ActionLaunch && len(st.PrimaryAction.LaunchCommand) > 0 {
		st.CanLaunch = true
	}
	return st
}

// ClientGatewayInfo converts Studio's GatewayStatus into clientconnect.GatewayInfo.
func (s *Service) ClientGatewayInfo() clientconnect.GatewayInfo {
	gw := s.GatewayStatus()
	routes := make([]clientconnect.GatewayRoute, 0, len(gw.Routes))
	for _, r := range gw.Routes {
		routes = append(routes, clientconnect.GatewayRoute{
			ModelID: r.ModelID, UpstreamModel: r.UpstreamModel, DisplayName: r.DisplayName,
			Scope: r.Scope, NodeID: r.NodeID, NodeName: r.NodeName, IsCurrent: r.IsCurrent,
		})
	}
	return clientconnect.GatewayInfo{
		BaseURL: gw.BaseURL, Running: gw.Running, Error: strings.TrimSpace(gw.Error),
		CurrentModel: cmp.Or(strings.TrimSpace(gw.CurrentModel), LocalGatewayCurrentModel), Routes: routes,
	}
}

// ListClientConnectors returns metadata for all registered client connectors in deterministic order.
func (s *Service) ListClientConnectors() []clientconnect.ClientMeta {
	conns := clientconnect.List()
	out := make([]clientconnect.ClientMeta, 0, len(conns))
	for _, c := range conns {
		out = append(out, c.Meta())
	}
	return out
}

// DetectClients runs detection concurrently across all registered client connectors,
// preserving registry order and bounding each connector's timeout independently.
func (s *Service) DetectClients(ctx context.Context) []clientconnect.ClientStatus {
	ctx = normalizeProgressCtx(ctx)
	conns := clientconnect.List()
	if len(conns) == 0 {
		return []clientconnect.ClientStatus{}
	}
	gw, timeout := s.ClientGatewayInfo(), clientDetectTimeout
	results := make([]clientconnect.ClientStatus, len(conns))
	var wg sync.WaitGroup
	for i, conn := range conns {
		wg.Add(1)
		go func(idx int, c clientconnect.Connector) {
			defer wg.Done()
			detectCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			results[idx] = normalizeClientStatus(c, c.Detect(detectCtx, gw))
		}(i, conn)
	}
	wg.Wait()
	return results
}

// DetectClient runs detection for one registered client connector by ID.
func (s *Service) DetectClient(ctx context.Context, clientID string) (clientconnect.ClientStatus, *ApiError) {
	id := clientconnect.NormalizeID(clientID)
	if id == "" {
		return clientconnect.ClientStatus{}, Err("invalid_request")
	}
	conn, ok := clientconnect.Lookup(id)
	if !ok {
		return clientconnect.ClientStatus{}, Err("not_found")
	}
	detectCtx, cancel := context.WithTimeout(normalizeProgressCtx(ctx), clientDetectTimeout)
	defer cancel()
	return normalizeClientStatus(conn, conn.Detect(detectCtx, s.ClientGatewayInfo())), nil
}

// ApplyClientConnect writes or updates the target client's local configuration for InferYard's gateway.
func (s *Service) ApplyClientConnect(ctx context.Context, clientID string) (clientconnect.ApplyResult, *ApiError) {
	return s.ApplyClientConnectWithModel(ctx, clientID, "")
}

// ApplyClientConnectWithModel writes or updates the target client's local configuration
// targeting an explicit model (or the gateway's current model when model is empty).
func (s *Service) ApplyClientConnectWithModel(ctx context.Context, clientID, model string) (clientconnect.ApplyResult, *ApiError) {
	id := clientconnect.NormalizeID(clientID)
	if id == "" {
		return clientconnect.ApplyResult{}, Err("invalid_request")
	}
	conn, ok := clientconnect.Lookup(id)
	if !ok {
		return clientconnect.ApplyResult{}, Err("not_found")
	}
	applyCtx, cancel := context.WithTimeout(normalizeProgressCtx(ctx), clientApplyTimeout)
	defer cancel()
	gw := clientconnect.WithModel(s.ClientGatewayInfo(), model)
	res, err := conn.Apply(applyCtx, gw)
	if err != nil {
		return clientconnect.ApplyResult{}, &ApiError{Code: "client_connect_failed", Message: err.Error(), Limitations: []string{}}
	}
	return res, nil
}

// RestoreClientConnect cleanly removes InferYard's configuration from the target client.
func (s *Service) RestoreClientConnect(ctx context.Context, clientID string) (clientconnect.RestoreResult, *ApiError) {
	id := clientconnect.NormalizeID(clientID)
	if id == "" {
		return clientconnect.RestoreResult{}, Err("invalid_request")
	}
	conn, ok := clientconnect.Lookup(id)
	if !ok {
		return clientconnect.RestoreResult{}, Err("not_found")
	}
	if !clientconnect.SupportsRestore(conn) {
		name := cmp.Or(strings.TrimSpace(conn.Meta().DisplayName), id)
		return clientconnect.RestoreResult{}, &ApiError{
			Code:        "client_restore_failed",
			Message:     fmt.Sprintf("%s does not support automatic config restore", name),
			Limitations: []string{},
		}
	}
	restoreCtx, cancel := context.WithTimeout(normalizeProgressCtx(ctx), clientApplyTimeout)
	defer cancel()
	res, err := clientconnect.Restore(restoreCtx, conn, s.ClientGatewayInfo())
	if err != nil {
		return clientconnect.RestoreResult{}, &ApiError{Code: "client_restore_failed", Message: err.Error(), Limitations: []string{}}
	}
	return res, nil
}

func connectorSupportsAutoApply(ctx context.Context, conn clientconnect.Connector, gw clientconnect.GatewayInfo) bool {
	if clientconnect.SupportsRestore(conn) {
		return true
	}
	if _, isDecl := conn.(*clientconnect.DeclarativeConnector); isDecl {
		return false
	}
	detectCtx, cancel := context.WithTimeout(ctx, clientDetectTimeout)
	defer cancel()
	return conn.Detect(detectCtx, gw).CanConfigure
}

// LaunchClient auto-configures (when supported) and launches a desktop app or interactive CLI client.
func (s *Service) LaunchClient(ctx context.Context, clientID string, opts clientconnect.LaunchOptions) (clientconnect.LaunchPlan, *ApiError) {
	id := clientconnect.NormalizeID(clientID)
	if id == "" {
		return clientconnect.LaunchPlan{}, Err("invalid_request")
	}
	conn, ok := clientconnect.Lookup(id)
	if !ok {
		return clientconnect.LaunchPlan{}, Err("not_found")
	}
	baseCtx := normalizeProgressCtx(ctx)
	launcher := launchClientPlan
	if launcher == nil {
		launcher = clientconnect.LaunchInTerminal
	}

	if id == "magpie" {
		detectCtx, cancel := context.WithTimeout(baseCtx, clientDetectTimeout)
		defer cancel()
		st := detectMagpieForLaunch(detectCtx, s)
		if len(st.LaunchCommand) == 0 {
			return clientconnect.LaunchPlan{}, &ApiError{
				Code:        "client_launch_failed",
				Message:     "Magpie is not installed or its launch command is unavailable",
				Limitations: []string{},
			}
		}
		gw := s.ClientGatewayInfo()
		plan := clientconnect.LaunchPlan{
			ClientID:    "magpie",
			DisplayName: "Magpie",
			Binary:      st.LaunchCommand[0],
			Args:        slices.Clone(st.LaunchCommand[1:]),
			Interactive: false,
			GatewayURL:  gw.BaseURL,
		}
		if err := launcher(plan); err != nil {
			return clientconnect.LaunchPlan{}, &ApiError{Code: "client_launch_failed", Message: err.Error(), Limitations: []string{}}
		}
		return plan, nil
	}

	if !clientconnect.SupportsLaunch(conn) {
		name := cmp.Or(strings.TrimSpace(conn.Meta().DisplayName), id)
		return clientconnect.LaunchPlan{}, &ApiError{
			Code:        "client_launch_failed",
			Message:     fmt.Sprintf("%s does not support direct launch", name),
			Limitations: []string{},
		}
	}

	gw := clientconnect.WithModel(s.ClientGatewayInfo(), opts.Model)
	if connectorSupportsAutoApply(baseCtx, conn, gw) {
		applyCtx, cancel := context.WithTimeout(baseCtx, clientApplyTimeout)
		_, err := conn.Apply(applyCtx, gw)
		cancel()
		if err != nil {
			return clientconnect.LaunchPlan{}, &ApiError{Code: "client_launch_failed", Message: err.Error(), Limitations: []string{}}
		}
	}

	launchCtx, cancel := context.WithTimeout(baseCtx, clientApplyTimeout)
	defer cancel()
	plan, err := clientconnect.PrepareLaunch(launchCtx, conn, gw, opts)
	if err != nil {
		return clientconnect.LaunchPlan{}, &ApiError{Code: "client_launch_failed", Message: err.Error(), Limitations: []string{}}
	}
	if err := launcher(plan); err != nil {
		return clientconnect.LaunchPlan{}, &ApiError{Code: "client_launch_failed", Message: err.Error(), Limitations: []string{}}
	}
	return plan, nil
}
