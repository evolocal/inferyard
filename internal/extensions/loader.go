package extensions

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"inferyard/internal/agentbench"
	"inferyard/internal/bundles"
	"inferyard/internal/clientconnect"
	"inferyard/internal/engine"
	"inferyard/internal/tuning"
)

// EnvExtDir overrides the default user extensions directory when set.
const EnvExtDir = "INFERYARD_EXT_DIR"

// Diagnostic records one non-fatal load, registration, or check finding.
type Diagnostic struct {
	Kind    string `json:"kind"`
	Path    string `json:"path,omitempty"`
	ID      string `json:"id,omitempty"`
	Message string `json:"message"`
}

// Registry holds an immutable snapshot of extensions discovered from disk.
type Registry struct {
	Dir         string
	Engines     []*DeclarativeDriver
	Evals       []*EvalExtension
	Tuners      []*TunerExtension
	Agents      []*AgentExtension
	Clients     []clientconnect.Connector
	Diagnostics []Diagnostic
}

var activeRegistry atomic.Pointer[Registry]

// DefaultDir returns the standard per-user extensions directory using only the Go stdlib.
func DefaultDir() string {
	cfgDir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(cfgDir) == "" {
		return ""
	}
	return filepath.Join(cfgDir, "inferyard", "extensions")
}

// ResolveDir resolves the effective extensions directory: explicit override > INFERYARD_EXT_DIR > DefaultDir.
func ResolveDir(override string) string {
	if v := strings.TrimSpace(override); v != "" {
		return filepath.Clean(v)
	}
	if v := strings.TrimSpace(os.Getenv(EnvExtDir)); v != "" {
		return filepath.Clean(v)
	}
	return DefaultDir()
}

// LoadAll scans dir/{engines,evals,tuners,agents,clients} without mutating global core registries.
// Missing root or subdirectories are treated cleanly as empty.
func LoadAll(dir string) (*Registry, error) {
	reg := &Registry{Dir: strings.TrimSpace(dir)}
	if reg.Dir == "" {
		return reg, nil
	}
	info, err := os.Stat(reg.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return reg, nil
		}
		return nil, fmt.Errorf("stat extensions dir %q: %w", reg.Dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("extensions path %q is not a directory", reg.Dir)
	}

	loadEngineSpecs(filepath.Join(reg.Dir, "engines"), reg)
	loadEvalExtensions(filepath.Join(reg.Dir, "evals"), reg)
	loadTunerExtensions(filepath.Join(reg.Dir, "tuners"), reg)
	loadAgentExtensions(filepath.Join(reg.Dir, "agents"), reg)
	loadClientExtensions(filepath.Join(reg.Dir, "clients"), reg)

	slices.SortFunc(reg.Engines, func(a, b *DeclarativeDriver) int { return cmp.Compare(a.ID(), b.ID()) })
	slices.SortFunc(reg.Evals, func(a, b *EvalExtension) int { return cmp.Compare(a.Manifest().ID, b.Manifest().ID) })
	slices.SortFunc(reg.Tuners, func(a, b *TunerExtension) int { return cmp.Compare(a.Manifest().ID, b.Manifest().ID) })
	slices.SortFunc(reg.Agents, func(a, b *AgentExtension) int { return cmp.Compare(a.ID(), b.ID()) })
	slices.SortFunc(reg.Clients, func(a, b clientconnect.Connector) int { return cmp.Compare(a.Meta().ID, b.Meta().ID) })
	return reg, nil
}

func loadEngineSpecs(enginesDir string, reg *Registry) {
	entries, err := os.ReadDir(enginesDir)
	if err != nil {
		if !os.IsNotExist(err) {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "engine", Path: enginesDir, Message: fmt.Sprintf("read engines dir: %v", err),
			})
		}
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		path := filepath.Join(enginesDir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "engine", Path: path, Message: fmt.Sprintf("read engine spec: %v", err),
			})
			continue
		}
		spec, err := ParseEngineSpec(raw)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "engine", Path: path, Message: err.Error(),
			})
			continue
		}
		drv, err := NewDeclarativeDriver(spec)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "engine", Path: path, ID: spec.ID, Message: err.Error(),
			})
			continue
		}
		reg.Engines = append(reg.Engines, drv)
	}
}

func loadEvalExtensions(evalsDir string, reg *Registry) {
	entries, err := os.ReadDir(evalsDir)
	if err != nil {
		if !os.IsNotExist(err) {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "eval", Path: evalsDir, Message: fmt.Sprintf("read evals dir: %v", err),
			})
		}
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		subDir := filepath.Join(evalsDir, entry.Name())
		manifestPath := filepath.Join(subDir, "extension.json")
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "eval", Path: manifestPath, Message: fmt.Sprintf("read eval manifest: %v", err),
			})
			continue
		}
		m, err := ParseEvalManifest(raw)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "eval", Path: manifestPath, Message: err.Error(),
			})
			continue
		}
		ext, err := NewEvalExtension(subDir, m)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "eval", Path: manifestPath, ID: m.ID, Message: err.Error(),
			})
			continue
		}
		reg.Evals = append(reg.Evals, ext)
	}
}

func loadTunerExtensions(tunersDir string, reg *Registry) {
	entries, err := os.ReadDir(tunersDir)
	if err != nil {
		if !os.IsNotExist(err) {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "tuner", Path: tunersDir, Message: fmt.Sprintf("read tuners dir: %v", err),
			})
		}
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		subDir := filepath.Join(tunersDir, entry.Name())
		manifestPath := filepath.Join(subDir, "extension.json")
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "tuner", Path: manifestPath, Message: fmt.Sprintf("read tuner manifest: %v", err),
			})
			continue
		}
		m, err := ParseTunerManifest(raw)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "tuner", Path: manifestPath, Message: err.Error(),
			})
			continue
		}
		ext, err := NewTunerExtension(subDir, m)
		if err != nil {
			reg.Diagnostics = append(reg.Diagnostics, Diagnostic{
				Kind: "tuner", Path: manifestPath, ID: m.ID, Message: err.Error(),
			})
			continue
		}
		reg.Tuners = append(reg.Tuners, ext)
	}
}

// ApplyToCore atomically registers reg's discovered extensions into engine, bundles,
// and tuning without ever overriding built-in entries.
func ApplyToCore(reg *Registry) []Diagnostic {
	if reg == nil {
		reg = &Registry{}
	}
	var diags []Diagnostic

	drivers := make([]engine.Driver, 0, len(reg.Engines))
	for _, d := range reg.Engines {
		drivers = append(drivers, d)
	}
	for _, err := range engine.SetExternalDrivers(drivers) {
		diags = append(diags, Diagnostic{Kind: "engine", Message: err.Error()})
	}

	suites := make([]bundles.ExternalSuite, 0, len(reg.Evals))
	for _, e := range reg.Evals {
		suites = append(suites, e.Suite())
	}
	for _, err := range bundles.SetExternalSuites(suites) {
		diags = append(diags, Diagnostic{Kind: "eval", Message: err.Error()})
	}

	strategies := make([]tuning.ExternalTuneStrategy, 0, len(reg.Tuners))
	for _, t := range reg.Tuners {
		strategies = append(strategies, t.Strategy())
	}
	for _, err := range tuning.SetExternalTuneStrategies(strategies) {
		diags = append(diags, Diagnostic{Kind: "tuner", Message: err.Error()})
	}

	agentDrivers := make([]agentbench.Driver, 0, len(reg.Agents))
	for _, a := range reg.Agents {
		agentDrivers = append(agentDrivers, a)
	}
	for _, err := range agentbench.SetExternalDrivers(agentDrivers) {
		diags = append(diags, Diagnostic{Kind: "agent", Message: err.Error()})
	}

	for _, err := range clientconnect.SetExternalConnectors(reg.Clients) {
		diags = append(diags, Diagnostic{Kind: "client", Message: err.Error()})
	}

	snap := &Registry{
		Dir:         reg.Dir,
		Engines:     slices.Clone(reg.Engines),
		Evals:       slices.Clone(reg.Evals),
		Tuners:      slices.Clone(reg.Tuners),
		Agents:      slices.Clone(reg.Agents),
		Clients:     slices.Clone(reg.Clients),
		Diagnostics: append(slices.Clone(reg.Diagnostics), diags...),
	}
	activeRegistry.Store(snap)
	return diags
}

// Reload scans ResolveDir(overrideDir), applies valid extensions to core registries,
// and returns the active snapshot (with combined load + registration diagnostics).
func Reload(overrideDir string) (*Registry, error) {
	reg, err := LoadAll(ResolveDir(overrideDir))
	if err != nil {
		return nil, err
	}
	ApplyToCore(reg)
	return ActiveRegistry(), nil
}

// ActiveRegistry returns the most recently applied snapshot, or an empty Registry.
func ActiveRegistry() *Registry {
	if reg := activeRegistry.Load(); reg != nil {
		return reg
	}
	return &Registry{}
}

// LookupEval returns the loaded EvalExtension matching ext:<id>.
func LookupEval(id string) (*EvalExtension, bool) {
	norm := strings.ToLower(strings.TrimSpace(id))
	for _, ext := range ActiveRegistry().Evals {
		if ext.Manifest().ID == norm {
			return ext, true
		}
	}
	return nil, false
}

// LookupTuner returns the loaded TunerExtension matching canonical id.
func LookupTuner(id string) (*TunerExtension, bool) {
	norm := engine.NormalizeID(id)
	for _, ext := range ActiveRegistry().Tuners {
		if ext.Manifest().ID == norm {
			return ext, true
		}
	}
	return nil, false
}

// LookupAgent returns the loaded AgentExtension matching canonical id.
func LookupAgent(id string) (*AgentExtension, bool) {
	norm := strings.ToLower(strings.TrimSpace(id))
	for _, ext := range ActiveRegistry().Agents {
		if ext.ID() == norm {
			return ext, true
		}
	}
	return nil, false
}

// LookupClient returns the loaded external client Connector matching canonical id.
func LookupClient(id string) (clientconnect.Connector, bool) {
	norm := clientconnect.NormalizeID(id)
	for _, c := range ActiveRegistry().Clients {
		if c.Meta().ID == norm {
			return c, true
		}
	}
	return nil, false
}

// CheckAll verifies every discovered extension, including live short-lived RPC
// manifest handshakes for eval, tuner, agent, and RPC client extensions.
func CheckAll(ctx context.Context, reg *Registry) []Diagnostic {
	if reg == nil {
		return nil
	}
	diags := slices.Clone(reg.Diagnostics)
	for _, drv := range reg.Engines {
		if err := engine.ValidateDriver(drv); err != nil {
			diags = append(diags, Diagnostic{Kind: "engine", ID: drv.ID(), Message: err.Error()})
		}
	}
	for _, ext := range reg.Evals {
		m := ext.Manifest()
		if err := checkEvalHandshake(ctx, ext); err != nil {
			diags = append(diags, Diagnostic{Kind: "eval", Path: ext.Dir(), ID: m.ID, Message: err.Error()})
		}
	}
	for _, ext := range reg.Tuners {
		m := ext.Manifest()
		if err := ext.Check(ctx); err != nil {
			diags = append(diags, Diagnostic{Kind: "tuner", Path: ext.Dir(), ID: m.ID, Message: err.Error()})
		}
	}
	for _, ext := range reg.Agents {
		m := ext.Manifest()
		if err := ext.Check(ctx); err != nil {
			diags = append(diags, Diagnostic{Kind: "agent", Path: ext.Dir(), ID: m.ID, Message: err.Error()})
		}
	}
	for _, c := range reg.Clients {
		meta := c.Meta()
		if rpcExt, ok := c.(*ClientExtension); ok {
			if err := rpcExt.Check(ctx); err != nil {
				diags = append(diags, Diagnostic{Kind: "client", Path: rpcExt.Dir(), ID: meta.ID, Message: err.Error()})
			}
			continue
		}
		if !clientconnect.ValidClientID(meta.ID) || strings.TrimSpace(meta.DisplayName) == "" || !clientconnect.ValidWireAPI(meta.WireAPI) {
			diags = append(diags, Diagnostic{Kind: "client", ID: meta.ID, Message: "invalid declarative client metadata"})
		}
	}
	return diags
}

func checkEvalHandshake(ctx context.Context, ext *EvalExtension) error {
	m := ext.Manifest()
	client, err := SpawnRPCClient(ctx, RPCSpawnOptions{
		Command: m.Command,
		Args:    m.Args,
		Dir:     ext.Dir(),
		Env:     m.Env,
	})
	if err != nil {
		return fmt.Errorf("spawn eval %q: %w", m.ID, err)
	}
	defer func() { _ = client.Close() }()

	var resp map[string]any
	if err := client.Call(ctx, "manifest", map[string]any{}, &resp); err != nil {
		return fmt.Errorf("eval %q manifest handshake: %w", m.ID, err)
	}
	if resp == nil {
		return fmt.Errorf("eval %q manifest handshake: empty result", m.ID)
	}
	if respID, _ := resp["id"].(string); strings.TrimSpace(respID) != m.ID {
		return fmt.Errorf("eval %q manifest id mismatch: got %q", m.ID, respID)
	}
	return nil
}
