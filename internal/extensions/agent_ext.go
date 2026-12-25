package extensions

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"inferyard/internal/agentbench"
)

// AgentManifestSchemaVersion is the only supported agent extension manifest schema version.
const AgentManifestSchemaVersion = 1

const (
	agentCheckTimeout  = 10 * time.Second
	agentDetectTimeout = 10 * time.Second
	agentRunGrace      = 15 * time.Second
)

var (
	agentEnvKeyPattern                   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	_                  agentbench.Driver = (*AgentExtension)(nil)
)

// AgentManifest describes an external Agent Bench driver loaded from extension.json.
type AgentManifest struct {
	SchemaVersion     int               `json:"schema_version"`
	ID                string            `json:"id"`
	Version           string            `json:"version"`
	DisplayName       string            `json:"display_name"`
	Description       string            `json:"description,omitempty"`
	ProtocolMode      string            `json:"protocol_mode,omitempty"`
	BaseOverheadBytes int               `json:"base_overhead_bytes,omitempty"`
	Command           string            `json:"command"`
	Args              []string          `json:"args,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
}

// ParseAgentManifest strictly decodes and validates an agent extension manifest.
func ParseAgentManifest(raw []byte) (*AgentManifest, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("agent manifest: empty JSON input")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m AgentManifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("agent manifest: decode JSON: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("agent manifest: unexpected trailing JSON data")
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks AgentManifest invariants and applies defaults.
func (m *AgentManifest) Validate() error {
	if m == nil || m.SchemaVersion != AgentManifestSchemaVersion {
		return fmt.Errorf("agent manifest: unsupported schema_version (want %d)", AgentManifestSchemaVersion)
	}
	if !agentbench.ValidDriverID(m.ID) {
		return fmt.Errorf("agent manifest: invalid id %q", m.ID)
	}
	m.Version = strings.TrimSpace(m.Version)
	m.DisplayName = strings.TrimSpace(m.DisplayName)
	m.Description = strings.TrimSpace(m.Description)
	m.Command = strings.TrimSpace(m.Command)
	if m.Version == "" || m.DisplayName == "" || m.Command == "" {
		return fmt.Errorf("agent manifest %q: version, display_name, and command are required", m.ID)
	}
	m.ProtocolMode = strings.TrimSpace(m.ProtocolMode)
	if m.ProtocolMode == "" {
		m.ProtocolMode = string(agentbench.ProtocolModeNativeChat)
	}
	switch m.ProtocolMode {
	case string(agentbench.ProtocolModeNativeChat), string(agentbench.ProtocolModeNativeResponses):
	default:
		return fmt.Errorf("agent manifest %q: unsupported protocol_mode %q", m.ID, m.ProtocolMode)
	}
	if m.BaseOverheadBytes < 0 {
		return fmt.Errorf("agent manifest %q: base_overhead_bytes must be non-negative", m.ID)
	}
	for _, k := range slices.Sorted(maps.Keys(m.Env)) {
		if !agentEnvKeyPattern.MatchString(k) {
			return fmt.Errorf("agent manifest %q: invalid env key %q", m.ID, k)
		}
	}
	return nil
}

func agentCloneManifest(m AgentManifest) AgentManifest {
	m.Args = slices.Clone(m.Args)
	m.Env = maps.Clone(m.Env)
	return m
}

// AgentExtension adapts an external NDJSON JSON-RPC 2.0 subprocess to agentbench.Driver.
type AgentExtension struct {
	dir      string
	manifest AgentManifest
}

// NewAgentExtension validates and wraps an AgentManifest for RPC execution.
func NewAgentExtension(dir string, m *AgentManifest) (*AgentExtension, error) {
	if m == nil {
		return nil, errors.New("agent extension: nil manifest")
	}
	cloned := agentCloneManifest(*m)
	if err := cloned.Validate(); err != nil {
		return nil, err
	}
	return &AgentExtension{dir: strings.TrimSpace(dir), manifest: cloned}, nil
}

func (a *AgentExtension) ID() string             { return a.manifest.ID }
func (a *AgentExtension) DisplayName() string    { return a.manifest.DisplayName }
func (a *AgentExtension) BaseOverheadBytes() int { return a.manifest.BaseOverheadBytes }
func (a *AgentExtension) Dir() string            { return a.dir }
func (a *AgentExtension) Manifest() AgentManifest {
	return agentCloneManifest(a.manifest)
}

func (a *AgentExtension) DefaultProtocolMode(_ map[string]string) agentbench.ProtocolMode {
	if a.manifest.ProtocolMode == string(agentbench.ProtocolModeNativeResponses) {
		return agentbench.ProtocolModeNativeResponses
	}
	return agentbench.ProtocolModeNativeChat
}

// Check executes a short-lived manifest RPC handshake to verify the agent subprocess.
func (a *AgentExtension) Check(ctx context.Context) error {
	ctx = cmp.Or(ctx, context.Background())
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, agentCheckTimeout)
		defer cancel()
	}
	var resp map[string]any
	if err := a.callRPC(ctx, "manifest", map[string]any{}, &resp); err != nil {
		return err
	}
	if resp == nil {
		return fmt.Errorf("agent %q: empty manifest handshake result", a.manifest.ID)
	}
	if id, _ := resp["id"].(string); strings.TrimSpace(id) != a.manifest.ID {
		return fmt.Errorf("agent %q: manifest id mismatch %q", a.manifest.ID, strings.TrimSpace(id))
	}
	return nil
}

// Detect invokes the agent subprocess's "detect" RPC method and enforces manifest identity.
func (a *AgentExtension) Detect(ctx context.Context, binaryOverride string) agentbench.DriverInfo {
	ctx = cmp.Or(ctx, context.Background())
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, agentDetectTimeout)
		defer cancel()
	}
	fallback := agentbench.DriverInfo{
		ID:                a.manifest.ID,
		DisplayName:       a.manifest.DisplayName,
		BaseOverheadBytes: a.manifest.BaseOverheadBytes,
		External:          true,
	}
	var info agentbench.DriverInfo
	err := a.callRPC(ctx, "detect", map[string]any{
		"binary_override": strings.TrimSpace(binaryOverride),
	}, &info)
	if err != nil {
		fallback.DetectError = err.Error()
		return fallback
	}
	info.ID = a.manifest.ID
	info.DisplayName = a.manifest.DisplayName
	info.External = true
	if info.BaseOverheadBytes <= 0 {
		info.BaseOverheadBytes = a.manifest.BaseOverheadBytes
	}
	return info
}

type agentRunOutcomeWire struct {
	ExitCode          int    `json:"exit_code"`
	TimedOut          bool   `json:"timed_out"`
	Cancelled         bool   `json:"cancelled"`
	SessionID         string `json:"session_id"`
	EventsFile        string `json:"events_file"`
	SessionExportFile string `json:"session_export_file"`
	LastMessageFile   string `json:"last_message_file"`
	StderrFile        string `json:"stderr_file"`
	ErrorMessage      string `json:"error_message"`
}

// Run executes the agent subprocess's "run" RPC method against the observing proxy.
func (a *AgentExtension) Run(ctx context.Context, req agentbench.DriverRunRequest) (agentbench.DriverRunOutcome, error) {
	ctx = cmp.Or(ctx, context.Background())
	rpcCtx := ctx
	var cancel context.CancelFunc
	if req.Timeout > 0 {
		rpcCtx, cancel = context.WithTimeout(ctx, req.Timeout+agentRunGrace)
		defer cancel()
	}

	opts := maps.Clone(req.DriverOptions)
	if opts == nil {
		opts = map[string]string{}
	}
	params := map[string]any{
		"workspace_dir":    req.WorkspaceDir,
		"run_dir":          req.RunDir,
		"proxy_base_url":   req.ProxyBaseURL,
		"proxy_auth_token": req.ProxyAuthToken,
		"served_model":     req.ServedModel,
		"context_tier":     req.ContextTier,
		"compact_limit":    req.CompactLimit,
		"driver_options":   opts,
		"initial_prompt":   req.InitialPrompt,
		"binary_path":      req.BinaryPath,
		"timeout_ms":       req.Timeout.Milliseconds(),
	}

	var wire agentRunOutcomeWire
	if err := a.callRPC(rpcCtx, "run", params, &wire); err != nil {
		outcome := agentbench.DriverRunOutcome{
			ExitCode:     -1,
			Cancelled:    errors.Is(ctx.Err(), context.Canceled),
			TimedOut:     errors.Is(rpcCtx.Err(), context.DeadlineExceeded),
			ErrorMessage: err.Error(),
		}
		return outcome, err
	}

	return agentbench.DriverRunOutcome{
		ExitCode:          wire.ExitCode,
		TimedOut:          wire.TimedOut,
		Cancelled:         wire.Cancelled,
		SessionID:         strings.TrimSpace(wire.SessionID),
		EventsFile:        sanitizeAgentArtifactRelPath(wire.EventsFile),
		SessionExportFile: sanitizeAgentArtifactRelPath(wire.SessionExportFile),
		LastMessageFile:   sanitizeAgentArtifactRelPath(wire.LastMessageFile),
		StderrFile:        sanitizeAgentArtifactRelPath(wire.StderrFile),
		ErrorMessage:      strings.TrimSpace(wire.ErrorMessage),
	}, nil
}

func sanitizeAgentArtifactRelPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || filepath.IsAbs(trimmed) || strings.Contains(trimmed, "..") {
		return ""
	}
	cleaned := filepath.ToSlash(filepath.Clean(trimmed))
	if cleaned == "." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return ""
	}
	return cleaned
}

func (a *AgentExtension) callRPC(ctx context.Context, method string, params, result any) error {
	if a == nil {
		return errors.New("agent extension is nil")
	}
	client, err := SpawnRPCClient(ctx, RPCSpawnOptions{
		Command: a.manifest.Command,
		Args:    slices.Clone(a.manifest.Args),
		Dir:     a.dir,
		Env:     maps.Clone(a.manifest.Env),
	})
	if err != nil {
		return fmt.Errorf("agent %q spawn for %s: %w", a.manifest.ID, method, err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Call(ctx, method, params, result); err != nil {
		return fmt.Errorf("agent %q rpc %s: %w", a.manifest.ID, method, err)
	}
	return nil
}

func loadAgentExtensions(agentsDir string, reg *Registry) {
	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		if !os.IsNotExist(err) {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "agent", Path: agentsDir, Message: fmt.Sprintf("read agents dir: %v", err),
			})
		}
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		subDir := filepath.Join(agentsDir, entry.Name())
		manifestPath := filepath.Join(subDir, "extension.json")
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "agent", Path: manifestPath, Message: fmt.Sprintf("read agent manifest: %v", err),
			})
			continue
		}
		m, err := ParseAgentManifest(raw)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "agent", Path: manifestPath, Message: err.Error(),
			})
			continue
		}
		ext, err := NewAgentExtension(subDir, m)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "agent", Path: manifestPath, ID: m.ID, Message: err.Error(),
			})
			continue
		}
		reg.Agents = append(reg.Agents, ext)
	}
}
