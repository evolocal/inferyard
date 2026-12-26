package clientconnect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	WireAPIChatCompletions = "chat_completions"
	WireAPIResponses       = "responses"
)

const (
	ClientKindDesktop = "desktop"
	ClientKindCLI     = "cli"
)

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

type ActionKind string

const (
	ActionNone        ActionKind = ""
	ActionOpenURL     ActionKind = "open_url"
	ActionLaunch      ActionKind = "launch"
	ActionWriteConfig ActionKind = "write_config"
	ActionCopySnippet ActionKind = "copy_snippet"
	ActionStartModel  ActionKind = "start_model"
)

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

type GatewayRoute struct {
	ModelID       string `json:"model_id"`
	UpstreamModel string `json:"upstream_model"`
	DisplayName   string `json:"display_name,omitempty"`
	Scope         string `json:"scope,omitempty"`
	NodeID        string `json:"node_id,omitempty"`
	NodeName      string `json:"node_name,omitempty"`
	ContextWindow int64  `json:"context_window,omitempty"`
	AgentReady    *bool  `json:"agent_ready,omitempty"`
	AgentReason   string `json:"agent_reason,omitempty"`
	IsCurrent     bool   `json:"is_current,omitempty"`
}

type GatewayInfo struct {
	BaseURL            string         `json:"base_url"`
	Running            bool           `json:"running"`
	Error              string         `json:"error,omitempty"`
	CurrentModel       string         `json:"current_model,omitempty"`
	ContextWindow      int64          `json:"context_window,omitempty"`
	AgentReady         *bool          `json:"agent_ready,omitempty"`
	AgentReason        string         `json:"agent_reason,omitempty"`
	Routes             []GatewayRoute `json:"routes,omitempty"`
	IsInferYardGateway bool           `json:"-"`
}

type ConnectAction struct {
	Kind          ActionKind `json:"kind"`
	LabelKey      string     `json:"label_key,omitempty"`
	Label         string     `json:"label,omitempty"`
	URL           string     `json:"url,omitempty"`
	LaunchCommand []string   `json:"launch_command,omitempty"`
	ConfigPath    string     `json:"config_path,omitempty"`
	Snippet       string     `json:"snippet,omitempty"`
}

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

type ApplyResult struct {
	ConfigPath string `json:"config_path,omitempty"`
	Message    string `json:"message,omitempty"`
}

type LaunchOptions struct {
	Model     string   `json:"model,omitempty"`
	WorkDir   string   `json:"work_dir,omitempty"`
	ExtraArgs []string `json:"extra_args,omitempty"`
	Terminal  string   `json:"terminal,omitempty"`
}

type LaunchPlan struct {
	ClientID    string            `json:"client_id"`
	DisplayName string            `json:"display_name,omitempty"`
	Binary      string            `json:"binary"`
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	UnsetEnv    []string          `json:"unset_env,omitempty"`
	WorkDir     string            `json:"work_dir,omitempty"`
	Interactive bool              `json:"interactive,omitempty"`
	Terminal    string            `json:"terminal,omitempty"`
	ConfigPath  string            `json:"config_path,omitempty"`
	Model       string            `json:"model,omitempty"`
	GatewayURL  string            `json:"gateway_url,omitempty"`
}

type RestoreResult struct {
	ConfigPath string `json:"config_path,omitempty"`
	Removed    bool   `json:"removed"`
	Message    string `json:"message,omitempty"`
}

type Connector interface {
	Meta() ClientMeta
	Detect(ctx context.Context, gw GatewayInfo) ClientStatus
	Apply(ctx context.Context, gw GatewayInfo) (ApplyResult, error)
}

type Restorer interface {
	Restore(ctx context.Context, gw GatewayInfo) (RestoreResult, error)
}

type Launcher interface {
	PrepareLaunch(ctx context.Context, gw GatewayInfo, opts LaunchOptions) (LaunchPlan, error)
}

func WithModel(gw GatewayInfo, model string) GatewayInfo {
	out := gw
	if gw.Routes != nil {
		out.Routes = slices.Clone(gw.Routes)
	}
	if trimmed := strings.TrimSpace(model); trimmed != "" {
		out.CurrentModel = trimmed
		for _, r := range out.Routes {
			if r.ContextWindow > 0 && (strings.TrimSpace(r.ModelID) == trimmed || strings.TrimSpace(r.UpstreamModel) == trimmed) {
				out.ContextWindow = r.ContextWindow
				break
			}
		}
	}
	return out
}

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
