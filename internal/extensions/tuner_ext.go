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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/tuning"
)

// TunerManifestSchemaVersion is the only supported tuner extension manifest schema version.
const TunerManifestSchemaVersion = 1

var (
	tunerEnvKeyPattern                               = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	tunerSanitizeTimeout                             = 10 * time.Second
	_                    tuning.ExternalTuneStrategy = (*TunerExtension)(nil)
	_                    tuning.AdaptiveTuneStrategy = (*tunerAdaptiveStrategy)(nil)
)

// TunerManifest describes an external auto-tune extension loaded from extension.json.
type TunerManifest struct {
	SchemaVersion int               `json:"schema_version"`
	ID            string            `json:"id"`
	SourceID      string            `json:"source_id"`
	Version       string            `json:"version"`
	DisplayName   string            `json:"display_name"`
	Description   string            `json:"description,omitempty"`
	Engines       []string          `json:"engines"`
	Command       string            `json:"command"`
	Args          []string          `json:"args,omitempty"`
	Adaptive      bool              `json:"adaptive,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
}

// ParseTunerManifest strictly decodes a tuner manifest JSON payload, rejecting unknown fields and trailing data.
func ParseTunerManifest(raw []byte) (*TunerManifest, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m TunerManifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("tuner manifest: decode JSON: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("tuner manifest: unexpected trailing JSON data")
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks all tuner manifest constraints and normalizes/deduplicates Engines.
func (m *TunerManifest) Validate() error {
	if m == nil || m.SchemaVersion != TunerManifestSchemaVersion || !engine.IsValidCanonicalID(m.ID) {
		return fmt.Errorf("tuner manifest: invalid schema_version (want %d) or canonical id", TunerManifestSchemaVersion)
	}
	m.SourceID, m.Version, m.Command = strings.TrimSpace(m.SourceID), strings.TrimSpace(m.Version), strings.TrimSpace(m.Command)
	m.DisplayName, m.Description = strings.TrimSpace(m.DisplayName), strings.TrimSpace(m.Description)
	if m.SourceID == "" || m.Version == "" || m.DisplayName == "" || m.Command == "" || len(m.Engines) == 0 {
		return fmt.Errorf("tuner manifest %q: source_id, version, display_name, command, and engines are required", m.ID)
	}
	normalized := make([]string, 0, len(m.Engines))
	for _, raw := range m.Engines {
		fam := engine.CanonicalID(raw)
		if !engine.IsValidCanonicalID(fam) {
			return fmt.Errorf("tuner manifest %q: invalid engine id %q", m.ID, raw)
		}
		if !slices.Contains(normalized, fam) {
			normalized = append(normalized, fam)
		}
	}
	m.Engines = normalized
	for _, k := range slices.Sorted(maps.Keys(m.Env)) {
		if !tunerEnvKeyPattern.MatchString(k) {
			return fmt.Errorf("tuner manifest %q: invalid env key %q", m.ID, k)
		}
	}
	return nil
}

func tunerCloneManifest(m TunerManifest) TunerManifest {
	m.Engines, m.Args, m.Env = slices.Clone(m.Engines), slices.Clone(m.Args), maps.Clone(m.Env)
	return m
}

// TunerExtension adapts an external on-demand JSON-RPC tuner subprocess to tuning.ExternalTuneStrategy.
type TunerExtension struct {
	dir      string
	manifest TunerManifest
}
type tunerAdaptiveStrategy struct{ *TunerExtension }
type tunerWireArm struct {
	Plan tuning.AutoTunePlanArm `json:"plan"`
	Args map[string]any         `json:"args,omitempty"`
}

// NewTunerExtension validates and wraps a TunerManifest for on-demand RPC execution.
func NewTunerExtension(dir string, m *TunerManifest) (*TunerExtension, error) {
	if m == nil {
		return nil, errors.New("tuner extension: manifest is nil")
	}
	cloned := tunerCloneManifest(*m)
	if err := cloned.Validate(); err != nil {
		return nil, err
	}
	return &TunerExtension{dir: strings.TrimSpace(dir), manifest: cloned}, nil
}

// Manifest, Dir, SourceID, and Engines expose immutable metadata for the tuner extension.
func (t *TunerExtension) Manifest() TunerManifest { return tunerCloneManifest(t.manifest) }
func (t *TunerExtension) Dir() string             { return t.dir }
func (t *TunerExtension) SourceID() string        { return t.manifest.SourceID }
func (t *TunerExtension) Engines() []string       { return slices.Clone(t.manifest.Engines) }

// Strategy returns the ExternalTuneStrategy adapter matching manifest.Adaptive capability.
func (t *TunerExtension) Strategy() tuning.ExternalTuneStrategy {
	if t == nil {
		return nil
	}
	if t.manifest.Adaptive {
		return &tunerAdaptiveStrategy{t}
	}
	return t
}

// Check runs a short-lived manifest RPC handshake to verify the tuner executable responds cleanly.
func (t *TunerExtension) Check(ctx context.Context) error {
	ctx = cmp.Or(ctx, context.Background())
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, tunerSanitizeTimeout)
		defer cancel()
	}
	var resp map[string]any
	if err := t.tunerCall(ctx, "manifest", nil, &resp); err != nil {
		return err
	}
	if resp == nil {
		return fmt.Errorf("tuner %q: empty manifest handshake result", t.manifest.ID)
	}
	if id, _ := resp["id"].(string); strings.TrimSpace(id) != t.manifest.ID {
		return fmt.Errorf("tuner %q: manifest check id mismatch %q", t.manifest.ID, strings.TrimSpace(id))
	}
	return nil
}

// Plan calls the external tuner's short-lived "plan" RPC and fills missing plan provenance defaults.
func (t *TunerExtension) Plan(ctx context.Context, req tuning.CLITuneRequest) (tuning.AutoTunePlan, []tuning.ExternalTuneArm, error) {
	fam, payload := t.tunerBuildRequest(req)
	var resp struct {
		Plan tuning.AutoTunePlan `json:"plan"`
		Arms []tunerWireArm      `json:"arms"`
	}
	if err := t.tunerCall(ctx, "plan", payload, &resp); err != nil {
		return tuning.AutoTunePlan{}, nil, err
	}
	plan, fillTry := resp.Plan, len(resp.Plan.Try) == 0
	arms := make([]tuning.ExternalTuneArm, len(resp.Arms))
	for i, w := range resp.Arms {
		arms[i] = tuning.ExternalTuneArm{Plan: w.Plan, Args: maps.Clone(w.Args)}
		if fillTry {
			w.Plan.Name = cmp.Or(strings.TrimSpace(w.Plan.Name), fmt.Sprintf("arm_%d", i+1))
			plan.Try = append(plan.Try, w.Plan)
		}
	}
	if plan.Model = cmp.Or(strings.TrimSpace(plan.Model), strings.TrimSpace(req.ServedModel)); plan.Model == "" && strings.TrimSpace(req.ModelPath) != "" {
		plan.Model = filepath.Base(strings.TrimSpace(req.ModelPath))
	}
	plan.Mode, plan.Goal, plan.Use = cmp.Or(strings.TrimSpace(plan.Mode), strings.TrimSpace(req.Options.Mode)), cmp.Or(strings.TrimSpace(plan.Goal), strings.TrimSpace(req.Options.Goal)), cmp.Or(strings.TrimSpace(plan.Use), strings.TrimSpace(req.Options.Use))
	if plan.RawPlan == nil {
		plan.RawPlan = make(map[string]any, 3)
	}
	for k, v := range map[string]any{"family": fam, "source": t.manifest.SourceID, "engine_source": t.manifest.SourceID} {
		if _, ok := plan.RawPlan[k]; !ok {
			plan.RawPlan[k] = v
		}
	}
	return plan, arms, nil
}

// SanitizeOverlay calls the external tuner's short-lived "sanitize_overlay" RPC with a 10s default timeout.
func (t *TunerExtension) SanitizeOverlay(ov tuning.AutoTuneOverlay) (tuning.AutoTuneOverlay, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tunerSanitizeTimeout)
	defer cancel()
	var resp struct {
		Overlay tuning.AutoTuneOverlay `json:"overlay"`
	}
	if err := t.tunerCall(ctx, "sanitize_overlay", map[string]any{"overlay": ov}, &resp); err != nil {
		return tuning.AutoTuneOverlay{}, err
	}
	resp.Overlay.Source = cmp.Or(strings.TrimSpace(resp.Overlay.Source), t.manifest.SourceID)
	return resp.Overlay, nil
}

// SuggestNextArm implements tuning.AdaptiveTuneStrategy via a short-lived "suggest_next_arm" RPC.
func (a *tunerAdaptiveStrategy) SuggestNextArm(ctx context.Context, req tuning.CLITuneRequest, history []tuning.ExternalTuneObservation) (*tuning.ExternalTuneArm, bool, error) {
	_, payload := a.tunerBuildRequest(req)
	if history == nil {
		history = []tuning.ExternalTuneObservation{}
	}
	payload["history"] = history
	var resp struct {
		Done bool          `json:"done"`
		Arm  *tunerWireArm `json:"arm"`
	}
	if err := a.tunerCall(ctx, "suggest_next_arm", payload, &resp); err != nil {
		return nil, false, err
	}
	if resp.Done || resp.Arm == nil {
		return nil, false, nil
	}
	return &tuning.ExternalTuneArm{Plan: resp.Arm.Plan, Args: maps.Clone(resp.Arm.Args)}, true, nil
}

func (t *TunerExtension) tunerBuildRequest(req tuning.CLITuneRequest) (string, map[string]any) {
	fam := engine.CanonicalID(req.Family)
	if fam == "" && t != nil && len(t.manifest.Engines) > 0 {
		fam = t.manifest.Engines[0]
	}
	return fam, map[string]any{
		"family": fam, "model_path": strings.TrimSpace(req.ModelPath), "served_model": strings.TrimSpace(req.ServedModel),
		"context_size": req.ContextSize, "backend": strings.TrimSpace(req.Backend), "system": strings.TrimSpace(req.System),
		"goal": strings.TrimSpace(req.Options.Goal), "mode": strings.TrimSpace(req.Options.Mode), "use": strings.TrimSpace(req.Options.Use),
	}
}

func (t *TunerExtension) tunerCall(ctx context.Context, method string, params, result any) error {
	if t == nil {
		return errors.New("tuner extension is nil")
	}
	client, err := SpawnRPCClient(ctx, RPCSpawnOptions{Command: t.manifest.Command, Args: slices.Clone(t.manifest.Args), Dir: t.dir, Env: maps.Clone(t.manifest.Env)})
	if err != nil {
		return fmt.Errorf("tuner %q spawn for %s: %w", t.manifest.ID, method, err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Call(ctx, method, params, result); err != nil {
		return fmt.Errorf("tuner %q rpc %s: %w", t.manifest.ID, method, err)
	}
	return nil
}
