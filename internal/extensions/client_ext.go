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

	"inferyard/internal/clientconnect"
)

// ClientManifestSchemaVersion is the only supported RPC client extension manifest schema version.
const ClientManifestSchemaVersion = 1

const (
	clientCheckTimeout  = 10 * time.Second
	clientDetectTimeout = 10 * time.Second
	clientApplyTimeout  = 15 * time.Second
)

var (
	clientEnvKeyPattern                         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	_                   clientconnect.Connector = (*ClientExtension)(nil)
)

// ClientManifest describes an external NDJSON JSON-RPC 2.0 client connector loaded from extension.json.
type ClientManifest struct {
	SchemaVersion       int               `json:"schema_version"`
	ID                  string            `json:"id"`
	Version             string            `json:"version"`
	DisplayName         string            `json:"display_name"`
	Description         string            `json:"description,omitempty"`
	WebsiteURL          string            `json:"website_url,omitempty"`
	WireAPI             string            `json:"wire_api,omitempty"`
	ProcessExcludes     []string          `json:"process_excludes,omitempty"`
	ExecutableExcludes  []string          `json:"executable_excludes,omitempty"`
	StripHeaderPrefixes []string          `json:"strip_header_prefixes,omitempty"`
	Command             string            `json:"command"`
	Args                []string          `json:"args,omitempty"`
	Env                 map[string]string `json:"env,omitempty"`
}

// ParseClientManifest strictly decodes and validates an RPC client extension manifest.
func ParseClientManifest(raw []byte) (*ClientManifest, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("client manifest: empty JSON input")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m ClientManifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("client manifest: decode JSON: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("client manifest: unexpected trailing JSON data")
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks ClientManifest invariants and applies defaults.
func (m *ClientManifest) Validate() error {
	if m == nil || m.SchemaVersion != ClientManifestSchemaVersion {
		return fmt.Errorf("client manifest: unsupported schema_version (want %d)", ClientManifestSchemaVersion)
	}
	if !clientconnect.ValidClientID(m.ID) {
		return fmt.Errorf("client manifest: invalid id %q", m.ID)
	}
	m.Version = strings.TrimSpace(m.Version)
	m.DisplayName = strings.TrimSpace(m.DisplayName)
	m.Description = strings.TrimSpace(m.Description)
	m.WebsiteURL = strings.TrimSpace(m.WebsiteURL)
	m.Command = strings.TrimSpace(m.Command)
	if m.Version == "" || m.DisplayName == "" || m.Command == "" {
		return fmt.Errorf("client manifest %q: version, display_name, and command are required", m.ID)
	}
	m.WireAPI = strings.TrimSpace(m.WireAPI)
	if m.WireAPI == "" {
		m.WireAPI = clientconnect.WireAPIChatCompletions
	}
	if !clientconnect.ValidWireAPI(m.WireAPI) {
		return fmt.Errorf("client manifest %q: invalid wire_api %q", m.ID, m.WireAPI)
	}
	for _, k := range slices.Sorted(maps.Keys(m.Env)) {
		if !clientEnvKeyPattern.MatchString(k) {
			return fmt.Errorf("client manifest %q: invalid env key %q", m.ID, k)
		}
	}
	return nil
}

func clientCloneManifest(m ClientManifest) ClientManifest {
	m.ProcessExcludes = slices.Clone(m.ProcessExcludes)
	m.ExecutableExcludes = slices.Clone(m.ExecutableExcludes)
	m.StripHeaderPrefixes = slices.Clone(m.StripHeaderPrefixes)
	m.Args = slices.Clone(m.Args)
	m.Env = maps.Clone(m.Env)
	return m
}

// ClientExtension adapts an external NDJSON JSON-RPC 2.0 client connector subprocess.
type ClientExtension struct {
	dir      string
	manifest ClientManifest
}

// NewClientExtension validates and wraps a ClientManifest for RPC execution.
func NewClientExtension(dir string, m *ClientManifest) (*ClientExtension, error) {
	if m == nil {
		return nil, errors.New("client extension: nil manifest")
	}
	cloned := clientCloneManifest(*m)
	if err := cloned.Validate(); err != nil {
		return nil, err
	}
	return &ClientExtension{dir: strings.TrimSpace(dir), manifest: cloned}, nil
}

// Dir returns the extension's working directory.
func (c *ClientExtension) Dir() string { return c.dir }

// Manifest returns a defensive copy of the validated manifest.
func (c *ClientExtension) Manifest() ClientManifest { return clientCloneManifest(c.manifest) }

// Meta returns client metadata for registry and gateway integration.
func (c *ClientExtension) Meta() clientconnect.ClientMeta {
	return clientconnect.ClientMeta{
		ID:                  c.manifest.ID,
		DisplayName:         c.manifest.DisplayName,
		Description:         c.manifest.Description,
		WebsiteURL:          c.manifest.WebsiteURL,
		WireAPI:             c.manifest.WireAPI,
		ProcessExcludes:     slices.Clone(c.manifest.ProcessExcludes),
		ExecutableExcludes:  slices.Clone(c.manifest.ExecutableExcludes),
		StripHeaderPrefixes: slices.Clone(c.manifest.StripHeaderPrefixes),
		Builtin:             false,
		External:            true,
	}
}

// Check runs a short-lived manifest RPC handshake to verify the client subprocess.
func (c *ClientExtension) Check(ctx context.Context) error {
	ctx = cmp.Or(ctx, context.Background())
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, clientCheckTimeout)
		defer cancel()
	}
	var resp map[string]any
	if err := c.callRPC(ctx, "manifest", map[string]any{}, &resp); err != nil {
		return err
	}
	if resp == nil {
		return fmt.Errorf("client %q: empty manifest handshake result", c.manifest.ID)
	}
	if id, _ := resp["id"].(string); strings.TrimSpace(id) != c.manifest.ID {
		return fmt.Errorf("client %q: manifest id mismatch %q", c.manifest.ID, strings.TrimSpace(id))
	}
	return nil
}

// Detect calls the client subprocess's "detect" RPC method.
func (c *ClientExtension) Detect(ctx context.Context, gw clientconnect.GatewayInfo) clientconnect.ClientStatus {
	ctx = cmp.Or(ctx, context.Background())
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, clientDetectTimeout)
		defer cancel()
	}
	var st clientconnect.ClientStatus
	if err := c.callRPC(ctx, "detect", map[string]any{"gateway": gw}, &st); err != nil {
		return clientconnect.ClientStatus{
			ClientID:    c.manifest.ID,
			DisplayName: c.manifest.DisplayName,
			Phase:       clientconnect.PhaseMissing,
			Summary:     fmt.Sprintf("client extension detect failed: %v", err),
		}
	}
	st.ClientID = c.manifest.ID
	if strings.TrimSpace(st.DisplayName) == "" {
		st.DisplayName = c.manifest.DisplayName
	}
	if !st.CanConfigure && st.PrimaryAction.Kind == clientconnect.ActionWriteConfig {
		st.CanConfigure = true
	}
	if !st.CanLaunch && st.PrimaryAction.Kind == clientconnect.ActionLaunch && len(st.PrimaryAction.LaunchCommand) > 0 {
		st.CanLaunch = true
	}
	return st
}

// Apply calls the client subprocess's "apply" RPC method.
func (c *ClientExtension) Apply(ctx context.Context, gw clientconnect.GatewayInfo) (clientconnect.ApplyResult, error) {
	ctx = cmp.Or(ctx, context.Background())
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, clientApplyTimeout)
		defer cancel()
	}
	var res clientconnect.ApplyResult
	if err := c.callRPC(ctx, "apply", map[string]any{"gateway": gw}, &res); err != nil {
		return clientconnect.ApplyResult{}, err
	}
	return res, nil
}

func (c *ClientExtension) callRPC(ctx context.Context, method string, params, result any) error {
	if c == nil {
		return errors.New("client extension is nil")
	}
	client, err := SpawnRPCClient(ctx, RPCSpawnOptions{
		Command: c.manifest.Command,
		Args:    slices.Clone(c.manifest.Args),
		Dir:     c.dir,
		Env:     maps.Clone(c.manifest.Env),
	})
	if err != nil {
		return fmt.Errorf("client %q spawn for %s: %w", c.manifest.ID, method, err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Call(ctx, method, params, result); err != nil {
		return fmt.Errorf("client %q rpc %s: %w", c.manifest.ID, method, err)
	}
	return nil
}

func loadClientExtensions(clientsDir string, reg *Registry) {
	entries, err := os.ReadDir(clientsDir)
	if err != nil {
		if !os.IsNotExist(err) {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "client", Path: clientsDir, Message: fmt.Sprintf("read clients dir: %v", err),
			})
		}
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			if !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
				continue
			}
			path := filepath.Join(clientsDir, entry.Name())
			raw, err := os.ReadFile(path)
			if err != nil {
				reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
					Kind: "client", Path: path, Message: fmt.Sprintf("read client spec: %v", err),
				})
				continue
			}
			spec, err := clientconnect.ParseClientSpec(raw)
			if err != nil {
				reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
					Kind: "client", Path: path, Message: err.Error(),
				})
				continue
			}
			conn, err := clientconnect.NewDeclarativeConnector(spec, true)
			if err != nil {
				reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
					Kind: "client", Path: path, ID: spec.ID, Message: err.Error(),
				})
				continue
			}
			reg.Clients = append(reg.Clients, conn)
			continue
		}

		subDir := filepath.Join(clientsDir, entry.Name())
		manifestPath := filepath.Join(subDir, "extension.json")
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "client", Path: manifestPath, Message: fmt.Sprintf("read client manifest: %v", err),
			})
			continue
		}
		m, err := ParseClientManifest(raw)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "client", Path: manifestPath, Message: err.Error(),
			})
			continue
		}
		ext, err := NewClientExtension(subDir, m)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "client", Path: manifestPath, ID: m.ID, Message: err.Error(),
			})
			continue
		}
		reg.Clients = append(reg.Clients, ext)
	}
}
