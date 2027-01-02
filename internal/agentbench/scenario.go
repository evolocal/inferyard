package agentbench

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"strings"

	embeddedbenchmarks "inferyard/internal/embedded/benchmarks"
)

var scenarioFS fs.FS = embeddedbenchmarks.FS()

type ScenarioCatalog struct {
	SchemaVersion int                    `json:"schema_version"`
	Scenarios     []ScenarioCatalogEntry `json:"scenarios"`
}

type ScenarioCatalogEntry struct {
	ID                    string            `json:"id"`
	File                  string            `json:"file"`
	Version               string            `json:"version"`
	Default               bool              `json:"default"`
	DisplayName           map[string]string `json:"display_name"`
	Description           map[string]string `json:"description"`
	PredictsWorkload      map[string]string `json:"predicts_workload"`
	DefaultContextTier    int64             `json:"default_context_tier"`
	SupportedContextTiers []int64           `json:"supported_context_tiers"`
}

type ScenarioWorkspaceFile struct {
	Path           string `json:"path"`
	Role           string `json:"role"`
	DefectID       string `json:"defect_id,omitempty"`
	RequiredIntact bool   `json:"required_intact,omitempty"`
}

type ScenarioAssertion struct {
	ID          string `json:"id"`
	Layer       string `json:"layer,omitempty"`
	Target      string `json:"target"`
	Description string `json:"description"`
}

type ScenarioDefinition struct {
	SchemaVersion         int                     `json:"schema_version"`
	ID                    string                  `json:"id"`
	Version               string                  `json:"version"`
	Seed                  int64                   `json:"seed"`
	DefaultContextTier    int64                   `json:"default_context_tier"`
	SupportedContextTiers []int64                 `json:"supported_context_tiers"`
	DisplayName           map[string]string       `json:"display_name"`
	Description           map[string]string       `json:"description"`
	PredictsWorkload      map[string]string       `json:"predicts_workload"`
	WorkspaceFiles        []ScenarioWorkspaceFile `json:"workspace_files"`
	Assertions            []ScenarioAssertion     `json:"assertions"`
}

type MaterializedScenario struct {
	ScenarioID, ScenarioVersion, WorkspaceDir, InitialPrompt string
	ArchiveFiles                                             []string
	GitInitialCommit                                         bool
}

func readScenarioJSONFile(fsys fs.FS, rel string) ([]byte, error) {
	clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(rel, `\`, "/"), "/"))
	for _, cand := range []string{path.Join("benchmarks", clean), clean} {
		if raw, err := fs.ReadFile(fsys, cand); err == nil {
			return raw, nil
		}
	}
	return nil, fmt.Errorf("read agent scenario file %q: not found", clean)
}

func LoadScenarioCatalogFromFS(fsys fs.FS) (ScenarioCatalog, error) {
	if fsys == nil {
		return ScenarioCatalog{}, fmt.Errorf("agent scenario filesystem is nil")
	}
	raw, err := readScenarioJSONFile(fsys, "agent-scenarios/catalog.json")
	if err != nil {
		return ScenarioCatalog{}, err
	}
	var cat ScenarioCatalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return ScenarioCatalog{}, fmt.Errorf("parse agent scenario catalog: %w", err)
	}
	if cat.SchemaVersion != 1 || len(cat.Scenarios) == 0 {
		return ScenarioCatalog{}, fmt.Errorf("invalid agent scenario catalog: schema_version=%d scenarios=%d", cat.SchemaVersion, len(cat.Scenarios))
	}
	seen := make(map[string]bool, len(cat.Scenarios))
	for _, entry := range cat.Scenarios {
		id := strings.TrimSpace(entry.ID)
		if id == "" || strings.TrimSpace(entry.File) == "" || strings.TrimSpace(entry.Version) == "" {
			return ScenarioCatalog{}, fmt.Errorf("invalid agent scenario catalog entry %q", entry.ID)
		}
		if strings.TrimSpace(entry.PredictsWorkload["en"]) == "" || strings.TrimSpace(entry.PredictsWorkload["zh-Hans"]) == "" {
			return ScenarioCatalog{}, fmt.Errorf("agent scenario %q requires bilingual predicts_workload", id)
		}
		if seen[id] {
			return ScenarioCatalog{}, fmt.Errorf("duplicate agent scenario id %q", id)
		}
		seen[id] = true
	}
	return cat, nil
}

func LoadScenarioDefinitionFromFS(fsys fs.FS, scenarioID string) (ScenarioDefinition, error) {
	cat, err := LoadScenarioCatalogFromFS(fsys)
	if err != nil {
		return ScenarioDefinition{}, err
	}
	wantID := strings.TrimSpace(scenarioID)
	var chosen *ScenarioCatalogEntry
	for i := range cat.Scenarios {
		e := &cat.Scenarios[i]
		if wantID == "" && e.Default {
			chosen = e
			break
		}
		if wantID != "" && e.ID == wantID {
			chosen = e
			break
		}
	}
	if chosen == nil && wantID == "" {
		chosen = &cat.Scenarios[0]
	}
	if chosen == nil {
		return ScenarioDefinition{}, fmt.Errorf("unsupported agent scenario %q", scenarioID)
	}
	raw, err := readScenarioJSONFile(fsys, chosen.File)
	if err != nil {
		return ScenarioDefinition{}, err
	}
	var def ScenarioDefinition
	if err := json.Unmarshal(raw, &def); err != nil {
		return ScenarioDefinition{}, fmt.Errorf("parse agent scenario %q: %w", chosen.ID, err)
	}
	if err := validateScenarioDefinition(def, *chosen); err != nil {
		return ScenarioDefinition{}, err
	}
	return def, nil
}

func validateScenarioDefinition(def ScenarioDefinition, entry ScenarioCatalogEntry) error {
	if def.SchemaVersion != 1 {
		return fmt.Errorf("scenario %q unsupported schema_version %d", entry.ID, def.SchemaVersion)
	}
	if def.ID != entry.ID {
		return fmt.Errorf("scenario %q definition id mismatch: got %q", entry.ID, def.ID)
	}
	if strings.TrimSpace(def.Version) == "" || def.Version != entry.Version {
		return fmt.Errorf("scenario %q version mismatch: def=%q catalog=%q", entry.ID, def.Version, entry.Version)
	}
	if strings.TrimSpace(def.PredictsWorkload["en"]) == "" || strings.TrimSpace(def.PredictsWorkload["zh-Hans"]) == "" {
		return fmt.Errorf("scenario %q requires bilingual predicts_workload", entry.ID)
	}
	if def.Seed == 0 || len(def.WorkspaceFiles) == 0 || len(def.Assertions) == 0 {
		return fmt.Errorf("scenario %q definition incomplete", entry.ID)
	}
	if def.ID == ScenarioIDRadixKVv2 && len(def.Assertions) != len(v2AssertionSpecs) {
		return fmt.Errorf("scenario %q expects %d assertions, got %d", entry.ID, len(v2AssertionSpecs), len(def.Assertions))
	}
	return nil
}

func LoadScenarioDefinition(scenarioID string) (ScenarioDefinition, error) {
	return LoadScenarioDefinitionFromFS(scenarioFS, scenarioID)
}

func ValidateScenarioID(scenarioID string) (string, error) {
	sc, err := LookupScenario(scenarioID)
	if err != nil {
		return "", err
	}
	return sc.ID(), nil
}

func MaterializeScenario(workspaceDir, scenarioID string, tier TierSpec, cal CalibrationResult, driverBaseBytes int) (MaterializedScenario, error) {
	sc, err := LookupScenario(scenarioID)
	if err != nil {
		return MaterializedScenario{}, err
	}
	return sc.Materialize(MaterializeRequest{
		WorkspaceDir:    workspaceDir,
		Tier:            tier,
		Calibration:     cal,
		DriverBaseBytes: driverBaseBytes,
	})
}

func initSeedGitRepo(workspaceDir string) bool {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return false
	}
	gitEnv := append(sanitizedEnv([]string{"GIT_"}, nil),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=InferYard Seed", "GIT_AUTHOR_EMAIL=seed@inferyard.local",
		"GIT_COMMITTER_NAME=InferYard Seed", "GIT_COMMITTER_EMAIL=seed@inferyard.local",
	)
	runGit := func(args ...string) bool {
		cmd := exec.Command(gitBin, args...)
		cmd.Dir, cmd.Env = workspaceDir, gitEnv
		return cmd.Run() == nil
	}
	return runGit("init", "-q") && runGit("add", ".") && runGit("-c", "commit.gpgsign=false", "commit", "-q", "-m", "seed")
}

func captureWorkspaceGitDiff(workspaceDir string) string {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	gitEnv := append(
		sanitizedEnv([]string{"GIT_"}, nil),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
	)
	cmd := exec.Command(gitBin, "diff", "--no-color", "HEAD")
	cmd.Dir = workspaceDir
	cmd.Env = gitEnv
	var out bytes.Buffer
	cmd.Stdout = &out
	_ = cmd.Run()
	return out.String()
}
