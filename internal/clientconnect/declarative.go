package clientconnect

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"inferyard/internal/toml"
)

// ClientSpecSchemaVersion is the only supported declarative ClientSpec schema version.
const ClientSpecSchemaVersion = 1

const versionProbeTimeout = 3 * time.Second

// ClientSpec defines a declarative client connector loaded from JSON or built-in specs.
type ClientSpec struct {
	SchemaVersion       int              `json:"schema_version"`
	ID                  string           `json:"id"`
	DisplayName         string           `json:"display_name"`
	Description         string            `json:"description,omitempty"`
	WebsiteURL          string            `json:"website_url,omitempty"`
	Kind                string            `json:"kind,omitempty"`
	WireAPI             string            `json:"wire_api"`
	Priority            int               `json:"priority,omitempty"`
	ProcessExcludes     []string          `json:"process_excludes,omitempty"`
	ExecutableExcludes  []string          `json:"executable_excludes,omitempty"`
	StripHeaderPrefixes []string          `json:"strip_header_prefixes,omitempty"`
	Detect              ClientDetectSpec  `json:"detect"`
	ConfigWrite         ClientWriteSpec   `json:"config_write,omitempty"`
	CommandTemplate     string            `json:"command_template,omitempty"`
	Launch              *ClientLaunchSpec `json:"launch,omitempty"`
}

// ClientDetectSpec declares binary detection and configuration inspection rules.
type ClientDetectSpec struct {
	Binary               string   `json:"binary"`
	VersionArgs          []string `json:"version_args,omitempty"`
	ConfigPath           string   `json:"config_path,omitempty"`
	ConfiguredSubstrings []string `json:"configured_substrings,omitempty"`
	URLTemplate          string   `json:"url_template,omitempty"`
}

// ClientWriteSpec declares how InferYard writes or merges client configuration files.
type ClientWriteSpec struct {
	Mode                  string   `json:"mode,omitempty"`
	Path                  string   `json:"path,omitempty"`
	ProviderID            string   `json:"provider_id,omitempty"`
	JSONPath              []string `json:"json_path,omitempty"`
	TOMLSection           string   `json:"toml_section,omitempty"`
	YAMLSectionPath       []string `json:"yaml_section_path,omitempty"`
	Template              string   `json:"template,omitempty"`
	ConfigSnippetTemplate string   `json:"config_snippet_template,omitempty"`
}

// ParseClientSpec strictly decodes and validates a declarative ClientSpec JSON document.
func ParseClientSpec(raw []byte) (*ClientSpec, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("client spec: empty JSON input")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var spec ClientSpec
	if err := dec.Decode(&spec); err != nil {
		return nil, fmt.Errorf("client spec: decode JSON: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("client spec: unexpected trailing JSON data")
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	return &spec, nil
}

// Validate checks structural invariants on ClientSpec and normalizes defaults.
func (s *ClientSpec) Validate() error {
	if s == nil || s.SchemaVersion != ClientSpecSchemaVersion {
		return fmt.Errorf("client spec: unsupported schema_version (want %d)", ClientSpecSchemaVersion)
	}
	if !ValidClientID(s.ID) {
		return fmt.Errorf("client spec: invalid id %q (must match %s)", s.ID, clientIDPattern.String())
	}
	s.DisplayName = strings.TrimSpace(s.DisplayName)
	if s.DisplayName == "" {
		return fmt.Errorf("client spec %q: display_name is required", s.ID)
	}
	s.Kind = strings.ToLower(strings.TrimSpace(s.Kind))
	if s.Kind == "" {
		s.Kind = ClientKindCLI
	}
	if s.Kind != ClientKindCLI && s.Kind != ClientKindDesktop {
		return fmt.Errorf("client spec %q: invalid kind %q (want %q or %q)", s.ID, s.Kind, ClientKindCLI, ClientKindDesktop)
	}
	if err := validateLaunchSpec(s.ID, s.Launch); err != nil {
		return err
	}
	s.WireAPI = strings.TrimSpace(s.WireAPI)
	if s.WireAPI == "" {
		s.WireAPI = WireAPIChatCompletions
	}
	if !ValidWireAPI(s.WireAPI) {
		return fmt.Errorf("client spec %q: invalid wire_api %q", s.ID, s.WireAPI)
	}
	s.Detect.Binary = strings.TrimSpace(s.Detect.Binary)
	if s.Detect.Binary == "" {
		return fmt.Errorf("client spec %q: detect.binary is required", s.ID)
	}
	s.ConfigWrite.Mode = strings.TrimSpace(s.ConfigWrite.Mode)
	switch s.ConfigWrite.Mode {
	case "":
	case "json_merge":
		if len(s.ConfigWrite.JSONPath) == 0 {
			return fmt.Errorf("client spec %q: config_write.json_path is required for json_merge", s.ID)
		}
	case "toml_section":
		if strings.TrimSpace(s.ConfigWrite.TOMLSection) == "" {
			return fmt.Errorf("client spec %q: config_write.toml_section is required for toml_section", s.ID)
		}
	case "yaml_provider_block":
		if len(s.ConfigWrite.YAMLSectionPath) != 0 && len(s.ConfigWrite.YAMLSectionPath) != 2 {
			return fmt.Errorf("client spec %q: config_write.yaml_section_path must have 2 elements when set", s.ID)
		}
	case "yaml_delimited_block":
	case "file_template":
	default:
		return fmt.Errorf("client spec %q: unsupported config_write.mode %q", s.ID, s.ConfigWrite.Mode)
	}
	if s.ConfigWrite.Mode != "" {
		if strings.TrimSpace(s.ConfigWrite.Path) == "" && strings.TrimSpace(s.Detect.ConfigPath) == "" {
			return fmt.Errorf("client spec %q: config_write.path or detect.config_path is required for mode %q", s.ID, s.ConfigWrite.Mode)
		}
		if strings.TrimSpace(s.ConfigWrite.Template) == "" {
			return fmt.Errorf("client spec %q: config_write.template is required for mode %q", s.ID, s.ConfigWrite.Mode)
		}
	}
	return nil
}

func cloneClientSpec(s ClientSpec) ClientSpec {
	s.ProcessExcludes = slices.Clone(s.ProcessExcludes)
	s.ExecutableExcludes = slices.Clone(s.ExecutableExcludes)
	s.StripHeaderPrefixes = slices.Clone(s.StripHeaderPrefixes)
	s.Detect.VersionArgs = slices.Clone(s.Detect.VersionArgs)
	s.Detect.ConfiguredSubstrings = slices.Clone(s.Detect.ConfiguredSubstrings)
	s.ConfigWrite.JSONPath = slices.Clone(s.ConfigWrite.JSONPath)
	s.ConfigWrite.YAMLSectionPath = slices.Clone(s.ConfigWrite.YAMLSectionPath)
	s.Launch = cloneLaunchSpec(s.Launch)
	return s
}

type declarativeDeps struct {
	lookPath     func(string) (string, error)
	userHomeDir  func() (string, error)
	getenv       func(string) string
	readFile     func(string) ([]byte, error)
	writeFile    func(string, []byte, os.FileMode) error
	removeFile   func(string) error
	probeVersion func(context.Context, string, []string) string
}

func defaultDeclarativeDeps() declarativeDeps {
	return declarativeDeps{
		lookPath:     exec.LookPath,
		userHomeDir:  os.UserHomeDir,
		getenv:       os.Getenv,
		readFile:     os.ReadFile,
		writeFile:    atomicWriteFile,
		removeFile:   os.Remove,
		probeVersion: defaultProbeVersion,
	}
}

func defaultProbeVersion(ctx context.Context, binPath string, args []string) string {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(args) == 0 {
		args = []string{"--version"}
	}
	probeCtx, cancel := context.WithTimeout(ctx, versionProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	_ = cmd.Run()
	raw := strings.TrimSpace(stdout.String())
	if raw == "" {
		raw = strings.TrimSpace(stderr.String())
	}
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			if len(trimmed) > 64 {
				return trimmed[:64]
			}
			return trimmed
		}
	}
	return ""
}

// DeclarativeConnector implements Connector from a validated ClientSpec.
type DeclarativeConnector struct {
	spec     ClientSpec
	external bool
	deps     declarativeDeps
}

var _ Connector = (*DeclarativeConnector)(nil)

// NewDeclarativeConnector constructs a validated DeclarativeConnector.
func NewDeclarativeConnector(spec *ClientSpec, external bool) (*DeclarativeConnector, error) {
	return newDeclarativeConnectorWithDeps(spec, external, defaultDeclarativeDeps())
}

func newDeclarativeConnectorWithDeps(spec *ClientSpec, external bool, deps declarativeDeps) (*DeclarativeConnector, error) {
	if spec == nil {
		return nil, errors.New("clientconnect: nil client spec")
	}
	cloned := cloneClientSpec(*spec)
	if err := cloned.Validate(); err != nil {
		return nil, err
	}
	return &DeclarativeConnector{spec: cloned, external: external, deps: deps}, nil
}

// Meta returns static metadata for this declarative client connector.
func (c *DeclarativeConnector) Meta() ClientMeta {
	return ClientMeta{
		ID:                  c.spec.ID,
		DisplayName:         c.spec.DisplayName,
		Description:         c.spec.Description,
		WebsiteURL:          c.spec.WebsiteURL,
		Kind:                c.spec.Kind,
		WireAPI:             c.spec.WireAPI,
		Priority:            c.spec.Priority,
		ProcessExcludes:     slices.Clone(c.spec.ProcessExcludes),
		ExecutableExcludes:  slices.Clone(c.spec.ExecutableExcludes),
		StripHeaderPrefixes: slices.Clone(c.spec.StripHeaderPrefixes),
		Builtin:             !c.external,
		External:            c.external,
	}
}

func (c *DeclarativeConnector) resolvedConfigPath() string {
	raw := cmp.Or(strings.TrimSpace(c.spec.ConfigWrite.Path), strings.TrimSpace(c.spec.Detect.ConfigPath))
	return expandConfigPath(raw, c.deps.userHomeDir, c.deps.getenv)
}

// Detect inspects local binary presence and configuration file alignment against gw.
func (c *DeclarativeConnector) Detect(ctx context.Context, gw GatewayInfo) ClientStatus {
	cfgPath := c.resolvedConfigPath()
	vars := buildTemplateVars(gw, cfgPath)
	cmdSnippet := strings.TrimSpace(renderTemplate(c.spec.CommandTemplate, vars, false))
	cfgSnippet := buildConfigSnippet(&c.spec, vars)

	canWrite := c.spec.ConfigWrite.Mode != ""
	var launchSnippet string
	if c.spec.Launch != nil {
		launchSnippet = FormatLaunchSnippet(c.spec.ID, gw.CurrentModel)
	}

	st := ClientStatus{
		ClientID:       c.spec.ID,
		DisplayName:    c.spec.DisplayName,
		Kind:           c.spec.Kind,
		CanConfigure:   canWrite,
		ConfigPath:     cfgPath,
		CommandSnippet: cmdSnippet,
		LaunchSnippet:  launchSnippet,
		ConfigSnippet:  cfgSnippet,
	}

	binPath, err := c.deps.lookPath(c.spec.Detect.Binary)
	if err != nil || strings.TrimSpace(binPath) == "" {
		st.Phase = PhaseMissing
		st.Summary = fmt.Sprintf("%s CLI (%s) not found on PATH", c.spec.DisplayName, c.spec.Detect.Binary)
		if strings.TrimSpace(c.spec.WebsiteURL) != "" {
			st.PrimaryAction = ConnectAction{
				Kind:     ActionOpenURL,
				LabelKey: "client.action.download",
				Label:    "Install " + c.spec.DisplayName,
				URL:      c.spec.WebsiteURL,
			}
		}
		return st
	}

	st.Installed = true
	st.CanLaunch = c.spec.Launch != nil
	if c.deps.probeVersion != nil {
		st.Version = c.deps.probeVersion(ctx, binPath, c.spec.Detect.VersionArgs)
	}

	configured, urlMatches := c.inspectConfig(cfgPath, vars)
	st.Configured = configured
	st.CanRestore = configured && canWrite

	switch {
	case !gw.Running:
		st.Phase = PhaseGatewayDown
		st.UsesGateway = configured && urlMatches
		st.Summary = cmp.Or(strings.TrimSpace(gw.Error), "InferYard local gateway is not running")
	case !configured:
		st.Phase = PhaseNeedsConnect
		st.Summary = fmt.Sprintf("%s is not yet configured for InferYard", c.spec.DisplayName)
		if canWrite {
			st.PrimaryAction = ConnectAction{
				Kind:       ActionWriteConfig,
				LabelKey:   "client.action.connect",
				Label:      "Configure " + c.spec.DisplayName,
				ConfigPath: cfgPath,
			}
		} else if cfgSnippet != "" {
			st.PrimaryAction = ConnectAction{
				Kind:     ActionCopySnippet,
				LabelKey: "client.action.copy_config",
				Label:    "Copy configuration",
				Snippet:  cfgSnippet,
			}
		}
	case !urlMatches:
		st.Phase = PhaseNeedsUpdate
		st.Summary = fmt.Sprintf("%s config points to a different gateway URL", c.spec.DisplayName)
		if canWrite {
			st.PrimaryAction = ConnectAction{
				Kind:       ActionWriteConfig,
				LabelKey:   "client.action.update",
				Label:      "Update " + c.spec.DisplayName + " config",
				ConfigPath: cfgPath,
			}
		} else if cfgSnippet != "" {
			st.PrimaryAction = ConnectAction{
				Kind:     ActionCopySnippet,
				LabelKey: "client.action.copy_config",
				Label:    "Copy configuration",
				Snippet:  cfgSnippet,
			}
		}
	case len(gw.Routes) == 0:
		st.UsesGateway = true
		st.Phase = PhaseNoModel
		st.Summary = "Start a local model in InferYard to route requests"
		st.PrimaryAction = ConnectAction{
			Kind:     ActionStartModel,
			LabelKey: "client.action.start_model",
			Label:    "Start a model",
		}
	default:
		st.UsesGateway = true
		st.Ready = true
		st.Phase = PhaseReady
		st.Summary = fmt.Sprintf("%s is configured for InferYard", c.spec.DisplayName)
		if c.spec.Launch != nil {
			st.PrimaryAction = ConnectAction{
				Kind:     ActionLaunch,
				LabelKey: "client.action.launch",
				Label:    "Launch " + c.spec.DisplayName,
			}
		} else if cmdSnippet != "" {
			st.PrimaryAction = ConnectAction{
				Kind:     ActionCopySnippet,
				LabelKey: "client.action.copy_command",
				Label:    "Copy launch command",
				Snippet:  cmdSnippet,
			}
		}
	}
	return st
}

func (c *DeclarativeConnector) inspectConfig(cfgPath string, vars templateVars) (configured bool, urlMatches bool) {
	if cfgPath == "" || c.deps.readFile == nil {
		return false, false
	}
	raw, err := c.deps.readFile(cfgPath)
	if err != nil {
		return false, false
	}
	text := string(raw)

	var tomlSec map[string]any
	var tomlPath []string
	if c.spec.ConfigWrite.Mode == "toml_section" {
		var doc map[string]any
		if _, err := toml.Decode(text, &doc); err != nil {
			return false, false
		}
		if p, ok := parseTOMLTablePath(c.spec.ConfigWrite.TOMLSection); ok {
			tomlPath = p
			tomlSec, _ = lookupTOMLTable(doc, p)
		}
	}

	subs := c.spec.Detect.ConfiguredSubstrings
	if len(subs) == 0 {
		subs = []string{cmp.Or(strings.TrimSpace(c.spec.ConfigWrite.ProviderID), "inferyard")}
	}
	for _, sub := range subs {
		needle := renderTemplate(sub, vars, false)
		if needle == "" {
			continue
		}
		if len(tomlPath) > 0 && isTOMLSectionHeader(needle, tomlPath) {
			if tomlSec == nil {
				return false, false
			}
			continue
		}
		if !strings.Contains(text, needle) {
			return false, false
		}
	}
	expectedURL := vars.GatewayBaseURL
	if strings.TrimSpace(c.spec.Detect.URLTemplate) != "" {
		expectedURL = strings.TrimSpace(renderTemplate(c.spec.Detect.URLTemplate, vars, false))
	}
	if expectedURL == "" {
		return true, true
	}
	if tomlSec != nil {
		return true, mapContainsString(tomlSec, expectedURL)
	}
	return true, strings.Contains(text, expectedURL)
}

// Apply writes or merges the declarative configuration file atomically, preserving
// unrelated user settings in JSON, TOML, or YAML files.
func (c *DeclarativeConnector) Apply(_ context.Context, gw GatewayInfo) (ApplyResult, error) {
	mode := c.spec.ConfigWrite.Mode
	if mode == "" {
		return ApplyResult{}, fmt.Errorf("clientconnect: %s does not support automatic config writing", c.spec.ID)
	}
	cfgPath := c.resolvedConfigPath()
	if cfgPath == "" {
		return ApplyResult{}, fmt.Errorf("clientconnect: %s resolved empty config path", c.spec.ID)
	}
	vars := buildTemplateVars(gw, cfgPath)

	var existing []byte
	if mode != "file_template" {
		raw, err := c.deps.readFile(cfgPath)
		if err != nil && !os.IsNotExist(err) {
			return ApplyResult{}, fmt.Errorf("clientconnect: read %s config %q: %w", c.spec.ID, cfgPath, err)
		}
		existing = raw
	}

	var out []byte
	var err error
	switch mode {
	case "file_template":
		rendered := renderTemplate(c.spec.ConfigWrite.Template, vars, true)
		if !strings.HasSuffix(rendered, "\n") {
			rendered += "\n"
		}
		out = []byte(rendered)
	case "json_merge":
		rendered := renderTemplate(c.spec.ConfigWrite.Template, vars, true)
		out, err = applyJSONMerge(existing, c.spec.ConfigWrite.JSONPath, rendered)
	case "toml_section":
		rendered := renderTemplate(c.spec.ConfigWrite.Template, vars, true)
		out, err = applyTOMLSection(existing, c.spec.ConfigWrite.TOMLSection, rendered)
	case "yaml_provider_block":
		rendered := renderTemplate(c.spec.ConfigWrite.Template, vars, true)
		out, err = applyYAMLProviderBlock(existing, c.spec.ConfigWrite.YAMLSectionPath, c.spec.ConfigWrite.ProviderID, rendered)
	case "yaml_delimited_block":
		rendered := renderTemplate(c.spec.ConfigWrite.Template, vars, true)
		out, err = applyYAMLDelimitedBlock(existing, c.spec.ConfigWrite.ProviderID, rendered)
	default:
		return ApplyResult{}, fmt.Errorf("clientconnect: unsupported config_write mode %q", mode)
	}
	if err != nil {
		return ApplyResult{}, err
	}
	if err := c.deps.writeFile(cfgPath, out, 0o600); err != nil {
		return ApplyResult{}, fmt.Errorf("clientconnect: write %s config %q: %w", c.spec.ID, cfgPath, err)
	}
	return ApplyResult{
		ConfigPath: cfgPath,
		Message:    fmt.Sprintf("Updated %s configuration at %s", c.spec.DisplayName, cfgPath),
	}, nil
}
