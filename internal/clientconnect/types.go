// Package clientconnect defines the pure-stdlib contract, dynamic registry, and
// declarative configuration engine for connecting local AI clients and CLIs to
// InferYard's local gateway.
package clientconnect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// WireAPI values declare which OpenAI-compatible HTTP endpoint a client speaks.
const (
	WireAPIChatCompletions = "chat_completions"
	WireAPIResponses       = "responses"
)

// ClientKind values distinguish desktop applications from CLI coding agents.
const (
	ClientKindDesktop = "desktop"
	ClientKindCLI     = "cli"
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
	Kind                string   `json:"kind,omitempty"`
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
	Kind           string         `json:"kind,omitempty"`
	Installed      bool           `json:"installed"`
	Running        bool           `json:"running"`
	Configured     bool           `json:"configured"`
	Ready          bool           `json:"ready"`
	UsesGateway    bool           `json:"uses_gateway"`
	CanConfigure   bool           `json:"can_configure,omitempty"`
	CanLaunch      bool           `json:"can_launch,omitempty"`
	CanRestore     bool           `json:"can_restore,omitempty"`
	Version        string         `json:"version,omitempty"`
	Phase          ConnectPhase   `json:"phase"`
	ConfigPath     string         `json:"config_path,omitempty"`
	Summary        string         `json:"summary,omitempty"`
	PrimaryAction  ConnectAction  `json:"primary_action"`
	CommandSnippet string         `json:"command_snippet,omitempty"`
	LaunchSnippet  string         `json:"launch_snippet,omitempty"`
	ConfigSnippet  string         `json:"config_snippet,omitempty"`
	Extra          map[string]any `json:"extra,omitempty"`
}

// ApplyResult summarizes the outcome of writing or updating a client configuration.
type ApplyResult struct {
	ConfigPath string `json:"config_path,omitempty"`
	Message    string `json:"message,omitempty"`
}

// LaunchOptions overrides model, working directory, or extra arguments when preparing a launch.
type LaunchOptions struct {
	Model     string   `json:"model,omitempty"`
	WorkDir   string   `json:"work_dir,omitempty"`
	ExtraArgs []string `json:"extra_args,omitempty"`
}

// LaunchPlan holds the fully resolved command, environment, and metadata to launch a client.
type LaunchPlan struct {
	ClientID    string            `json:"client_id"`
	DisplayName string            `json:"display_name,omitempty"`
	Binary      string            `json:"binary"`
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	WorkDir     string            `json:"work_dir,omitempty"`
	Interactive bool              `json:"interactive,omitempty"`
	ConfigPath  string            `json:"config_path,omitempty"`
	Model       string            `json:"model,omitempty"`
	GatewayURL  string            `json:"gateway_url,omitempty"`
}

// RestoreResult summarizes the outcome of disconnecting and restoring a client configuration.
type RestoreResult struct {
	ConfigPath string `json:"config_path,omitempty"`
	Removed    bool   `json:"removed"`
	Message    string `json:"message,omitempty"`
}

// Connector abstracts detecting and configuring one external client against the local gateway.
type Connector interface {
	Meta() ClientMeta
	Detect(ctx context.Context, gw GatewayInfo) ClientStatus
	Apply(ctx context.Context, gw GatewayInfo) (ApplyResult, error)
}

// Restorer is an optional capability interface for connectors that can cleanly remove InferYard config.
type Restorer interface {
	Restore(ctx context.Context, gw GatewayInfo) (RestoreResult, error)
}

// Launcher is an optional capability interface for connectors that can build a direct launch plan.
type Launcher interface {
	PrepareLaunch(ctx context.Context, gw GatewayInfo, opts LaunchOptions) (LaunchPlan, error)
}

// WithModel returns a copy of gw with CurrentModel overridden when trimmed model is non-empty,
// preserving Routes via a defensive clone.
func WithModel(gw GatewayInfo, model string) GatewayInfo {
	out := gw
	if gw.Routes != nil {
		out.Routes = slices.Clone(gw.Routes)
	}
	if trimmed := strings.TrimSpace(model); trimmed != "" {
		out.CurrentModel = trimmed
	}
	return out
}

// FormatLaunchSnippet formats an Ollama-style CLI launch command for clientID and optional model.
func FormatLaunchSnippet(clientID, model string) string {
	id := NormalizeID(clientID)
	if id == "" {
		return ""
	}
	m := strings.TrimSpace(model)
	if m == "" || m == DefaultCurrentModel {
		return "inferyard launch " + id
	}
	return fmt.Sprintf("inferyard launch %s --model %s", id, ShellQuote(m))
}

// SupportsRestore reports whether c supports clean configuration restore/disconnect.
func SupportsRestore(c Connector) bool {
	if c == nil {
		return false
	}
	if dc, ok := c.(*DeclarativeConnector); ok {
		return dc != nil && dc.spec.ConfigWrite.Mode != ""
	}
	_, ok := c.(Restorer)
	return ok
}

// SupportsLaunch reports whether c supports preparing a direct launch plan.
func SupportsLaunch(c Connector) bool {
	if c == nil {
		return false
	}
	if dc, ok := c.(*DeclarativeConnector); ok {
		return dc != nil && dc.spec.Launch != nil
	}
	_, ok := c.(Launcher)
	return ok
}

// Restore cleanly removes InferYard's configuration from c if supported.
func Restore(ctx context.Context, c Connector, gw GatewayInfo) (RestoreResult, error) {
	if c == nil {
		return RestoreResult{}, errors.New("clientconnect: nil connector")
	}
	r, ok := c.(Restorer)
	if !ok {
		return RestoreResult{}, fmt.Errorf("clientconnect: %s does not support config restore", c.Meta().ID)
	}
	return r.Restore(ctx, gw)
}

// PrepareLaunch constructs a LaunchPlan for c if supported.
func PrepareLaunch(ctx context.Context, c Connector, gw GatewayInfo, opts LaunchOptions) (LaunchPlan, error) {
	if c == nil {
		return LaunchPlan{}, errors.New("clientconnect: nil connector")
	}
	l, ok := c.(Launcher)
	if !ok {
		return LaunchPlan{}, fmt.Errorf("clientconnect: %s does not support direct launch", c.Meta().ID)
	}
	return l.PrepareLaunch(ctx, gw, opts)
}
