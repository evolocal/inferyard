package extensions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"

	"inferyard/internal/bundles"
)

const EvalManifestSchemaVersion = 1

var (
	evalIDPattern     = regexp.MustCompile(`^ext:[a-z0-9][a-z0-9._-]{0,39}$`)
	evalEnvKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

type EvalManifest struct {
	SchemaVersion    int               `json:"schema_version"`
	ID               string            `json:"id"`
	Version          string            `json:"version"`
	DisplayName      string            `json:"display_name"`
	Description      string            `json:"description,omitempty"`
	PredictsWorkload string            `json:"predicts_workload"`
	Tags             []string          `json:"tags,omitempty"`
	ScorerVersion    string            `json:"scorer_version,omitempty"`
	Command          string            `json:"command"`
	Args             []string          `json:"args,omitempty"`
	NeedsJudge       bool              `json:"needs_judge,omitempty"`
	Env              map[string]string `json:"env,omitempty"`
}

func ParseEvalManifest(raw []byte) (*EvalManifest, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("eval manifest: empty JSON input")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m EvalManifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("eval manifest: decode JSON: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("eval manifest: unexpected trailing JSON data")
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

func (m *EvalManifest) Validate() error {
	if m == nil || m.SchemaVersion != EvalManifestSchemaVersion {
		return fmt.Errorf("eval manifest: nil manifest or unsupported schema_version (want %d)", EvalManifestSchemaVersion)
	}
	if !evalIDPattern.MatchString(m.ID) {
		return fmt.Errorf("eval manifest: invalid id %q (must match %s)", m.ID, evalIDPattern.String())
	}
	m.Version, m.DisplayName, m.PredictsWorkload, m.Command = strings.TrimSpace(m.Version), strings.TrimSpace(m.DisplayName), strings.TrimSpace(m.PredictsWorkload), strings.TrimSpace(m.Command)
	if m.Version == "" || m.DisplayName == "" || m.PredictsWorkload == "" || m.Command == "" {
		return errors.New("eval manifest: version, display_name, predicts_workload, and command are required")
	}
	m.ScorerVersion = strings.TrimSpace(m.ScorerVersion)
	if m.ScorerVersion == "" {
		m.ScorerVersion = m.ID + "@" + m.Version
	} else if !bundles.IsExternalName(m.ScorerVersion) || strings.TrimSpace(strings.TrimPrefix(m.ScorerVersion, bundles.ExternalPrefix)) == "" {
		return fmt.Errorf("eval manifest: scorer_version %q must start with %q", m.ScorerVersion, bundles.ExternalPrefix)
	}
	for _, k := range slices.Sorted(maps.Keys(m.Env)) {
		if !evalEnvKeyPattern.MatchString(k) {
			return fmt.Errorf("eval manifest: invalid env key %q", k)
		}
	}
	return nil
}

type EvalJudgeInfo struct {
	BaseURL string `json:"base_url"`
	Token   string `json:"token"`
	Model   string `json:"model,omitempty"`
}

type EvalScoreRequest struct {
	CaseID       string         `json:"case_id"`
	Prompt       string         `json:"prompt"`
	Answer       string         `json:"answer"`
	FinishReason string         `json:"finish_reason,omitempty"`
	Judge        *EvalJudgeInfo `json:"judge,omitempty"`
}

type EvalScoreResult struct {
	Passed   bool           `json:"passed"`
	Score    float64        `json:"score"`
	Category string         `json:"category,omitempty"`
	Reason   string         `json:"reason,omitempty"`
	Metrics  map[string]any `json:"metrics,omitempty"`
}

type EvalExtension struct {
	dir      string
	manifest EvalManifest
}

func NewEvalExtension(dir string, m *EvalManifest) (*EvalExtension, error) {
	if m == nil {
		return nil, errors.New("eval extension: nil manifest")
	}
	cloned := evalCloneManifest(*m)
	if err := cloned.Validate(); err != nil {
		return nil, err
	}
	return &EvalExtension{dir: strings.TrimSpace(dir), manifest: cloned}, nil
}

func (e *EvalExtension) Manifest() EvalManifest { return evalCloneManifest(e.manifest) }

func (e *EvalExtension) Dir() string { return e.dir }

func (e *EvalExtension) ScorerVersion() string { return e.manifest.ScorerVersion }

func (e *EvalExtension) Suite() bundles.ExternalSuite {
	return bundles.ExternalSuite{
		Name: e.manifest.ID, Version: e.manifest.Version, DisplayName: e.manifest.DisplayName,
		Description: e.manifest.Description, PredictsWorkload: e.manifest.PredictsWorkload,
		Tags: slices.Clone(e.manifest.Tags),
		ScorerVersion: e.manifest.ScorerVersion, NeedsJudge: e.manifest.NeedsJudge,
		LoadCases: func(ctx context.Context) ([]map[string]any, error) {
			client, err := e.evalSpawnRPC(ctx)
			if err != nil {
				return nil, err
			}
			defer func() { _ = client.Close() }()
			return evalListCasesRPC(ctx, client)
		},
	}
}

type EvalSession struct {
	client     *RPCClient
	judge      *JudgeProxy
	judgeModel string
	closeOnce  sync.Once
	closeErr   error
}

func (e *EvalExtension) OpenSession(ctx context.Context, judgeCfg *JudgeProxyConfig) (*EvalSession, error) {
	if e == nil {
		return nil, errors.New("eval extension is nil")
	}
	var judge *JudgeProxy
	var judgeModel string
	if e.manifest.NeedsJudge {
		if judgeCfg == nil {
			return nil, errors.New("eval extension requires judge configuration")
		}
		var err error
		if judge, err = StartJudgeProxy(ctx, *judgeCfg); err != nil {
			return nil, fmt.Errorf("eval start judge proxy: %w", err)
		}
		judgeModel = strings.TrimSpace(judgeCfg.Model)
	}
	client, err := e.evalSpawnRPC(ctx)
	if err != nil {
		_ = judge.Close()
		return nil, err
	}
	return &EvalSession{client: client, judge: judge, judgeModel: judgeModel}, nil
}

func (s *EvalSession) ManifestRPC(ctx context.Context) (map[string]any, error) {
	if s == nil || s.client == nil {
		return nil, errors.New("eval session is nil")
	}
	var res map[string]any
	if err := s.client.Call(ctx, "manifest", nil, &res); err != nil {
		return nil, err
	}
	if res == nil {
		return nil, errors.New("eval manifest rpc: empty result")
	}
	return res, nil
}

func (s *EvalSession) ListCases(ctx context.Context) ([]map[string]any, error) {
	if s == nil || s.client == nil {
		return nil, errors.New("eval session is nil")
	}
	return evalListCasesRPC(ctx, s.client)
}

func (s *EvalSession) ScoreCase(ctx context.Context, req EvalScoreRequest) (EvalScoreResult, error) {
	if s == nil || s.client == nil {
		return EvalScoreResult{}, errors.New("eval session is nil")
	}
	if strings.TrimSpace(req.CaseID) == "" {
		return EvalScoreResult{}, errors.New("eval score_case: case_id is required")
	}
	if s.judge != nil {
		req.Judge = &EvalJudgeInfo{BaseURL: s.judge.BaseURL(), Token: s.judge.Token(), Model: s.judgeModel}
	}
	var res *EvalScoreResult
	if err := s.client.Call(ctx, "score_case", req, &res); err != nil {
		return EvalScoreResult{}, err
	}
	if res == nil {
		return EvalScoreResult{}, fmt.Errorf("eval score_case %q: empty result", req.CaseID)
	}
	if math.IsNaN(res.Score) || math.IsInf(res.Score, 0) || res.Score < 0 || res.Score > 1 {
		return EvalScoreResult{}, fmt.Errorf("eval score_case %q: invalid score %v (must be finite in [0, 1])", req.CaseID, res.Score)
	}
	return *res, nil
}

func (s *EvalSession) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() { s.closeErr = errors.Join(s.client.Close(), s.judge.Close()) })
	return s.closeErr
}

func (e *EvalExtension) evalSpawnRPC(ctx context.Context) (*RPCClient, error) {
	return SpawnRPCClient(ctx, RPCSpawnOptions{
		Command: e.manifest.Command, Args: slices.Clone(e.manifest.Args),
		Dir: e.dir, Env: maps.Clone(e.manifest.Env),
	})
}

func evalListCasesRPC(ctx context.Context, client *RPCClient) ([]map[string]any, error) {
	var payload struct {
		Cases []map[string]any `json:"cases"`
	}
	if err := client.Call(ctx, "list_cases", nil, &payload); err != nil {
		return nil, err
	}
	if payload.Cases == nil {
		return nil, errors.New("eval list_cases: missing cases array")
	}
	for i, c := range payload.Cases {
		if id, ok := c["case_id"].(string); !ok || strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("eval list_cases: case[%d] missing non-empty string case_id", i)
		}
	}
	return payload.Cases, nil
}

func evalCloneManifest(m EvalManifest) EvalManifest {
	m.Tags, m.Args, m.Env = slices.Clone(m.Tags), slices.Clone(m.Args), maps.Clone(m.Env)
	return m
}
