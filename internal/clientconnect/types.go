// Package clientconnect defines the pure-stdlib contract, dynamic registry, and
// declarative configuration engine for connecting local AI clients and CLIs to
// InferYard's local gateway.
package clientconnect

import "context"

// WireAPI values declare which OpenAI-compatible HTTP endpoint a client speaks.
const (
	WireAPIChatCompletions = "chat_completions"
	WireAPIResponses       = "responses"
)

// ConnectPhase describes the detected connection lifecycle state of a client.
type ConnectPhase string

const (
	PhaseMissing        ConnectPhase = "missing"
	PhaseGatewayDown    ConnectPhase = "gateway_down"
	PhaseNeedsConnect   ConnectPhase = "needs_connect"
	PhaseNeedsUpdate    ConnectPhase = "needs_update"
	PhaseDisabled       ConnectPhase = "disabled"
	PhaseNeedsSignIn    ConnectPhase = "needs_sign_in"
	PhaseNotRunning     ConnectPhase = "not_running"
	PhaseNoModel        ConnectPhase = "no_model"
	PhaseModelsOutdated ConnectPhase = "models_outdated"
	PhaseReady          ConnectPhase = "ready"
)

// ActionKind classifies the primary user action offered for a client's current phase.
type ActionKind string

const (
	ActionNone        ActionKind = ""
	ActionOpenURL     ActionKind = "open_url"
	ActionLaunch      ActionKind = "launch"
	ActionWriteConfig ActionKind = "write_config"
	ActionCopySnippet ActionKind = "copy_snippet"
	ActionStartModel  ActionKind = "start_model"
)

// ClientMeta holds static metadata and integration policies for one client connector.
type ClientMeta struct {
	ID                  string   `json:"id"`
	DisplayName         string   `json:"display_name"`
	Description         string   `json:"description,omitempty"`
	WebsiteURL          string   `json:"website_url,omitempty"`
	WireAPI             string   `json:"wire_api"`
	Priority            int      `json:"priority,omitempty"`
	ProcessExcludes     []string `json:"process_excludes,omitempty"`
	ExecutableExcludes  []string `json:"executable_excludes,omitempty"`
	StripHeaderPrefixes []string `json:"strip_header_prefixes,omitempty"`
	Builtin             bool     `json:"builtin,omitempty"`
	External            bool     `json:"external,omitempty"`
}

// GatewayRoute describes one active model route served by the local gateway.
type GatewayRoute struct {
	ModelID       string `json:"model_id"`
	UpstreamModel string `json:"upstream_model"`
	DisplayName   string `json:"display_name,omitempty"`
	Scope         string `json:"scope,omitempty"`
	NodeID        string `json:"node_id,omitempty"`
	NodeName      string `json:"node_name,omitempty"`
	IsCurrent     bool   `json:"is_current,omitempty"`
}

// GatewayInfo conveys the current state of InferYard's local gateway to connectors.
type GatewayInfo struct {
	BaseURL      string         `json:"base_url"`
	Running      bool           `json:"running"`
	Error        string         `json:"error,omitempty"`
	CurrentModel string         `json:"current_model,omitempty"`
	Routes       []GatewayRoute `json:"routes,omitempty"`
}

// ConnectAction describes the recommended UI/CLI action for the client's current state.
type ConnectAction struct {
	Kind          ActionKind `json:"kind"`
	LabelKey      string     `json:"label_key,omitempty"`
	Label         string     `json:"label,omitempty"`
	URL           string     `json:"url,omitempty"`
	LaunchCommand []string   `json:"launch_command,omitempty"`
	ConfigPath    string     `json:"config_path,omitempty"`
	Snippet       string     `json:"snippet,omitempty"`
}

// ClientStatus reports detection results and ready-to-use snippets for a client.
type ClientStatus struct {
	ClientID       string         `json:"client_id"`
	DisplayName    string         `json:"display_name"`
	Installed      bool           `json:"installed"`
	Running        bool           `json:"running"`
	Configured     bool           `json:"configured"`
	Ready          bool           `json:"ready"`
	UsesGateway    bool           `json:"uses_gateway"`
	Version        string         `json:"version,omitempty"`
	Phase          ConnectPhase   `json:"phase"`
	ConfigPath     string         `json:"config_path,omitempty"`
	Summary        string         `json:"summary,omitempty"`
	PrimaryAction  ConnectAction  `json:"primary_action"`
	CommandSnippet string         `json:"command_snippet,omitempty"`
	ConfigSnippet  string         `json:"config_snippet,omitempty"`
	Extra          map[string]any `json:"extra,omitempty"`
}

// ApplyResult summarizes the outcome of writing or updating a client configuration.
type ApplyResult struct {
	ConfigPath string `json:"config_path,omitempty"`
	Message    string `json:"message,omitempty"`
}

// Connector abstracts detecting and configuring one external client against the local gateway.
type Connector interface {
	Meta() ClientMeta
	Detect(ctx context.Context, gw GatewayInfo) ClientStatus
	Apply(ctx context.Context, gw GatewayInfo) (ApplyResult, error)
}
