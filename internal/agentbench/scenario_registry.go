package agentbench

import (
	"context"
	"fmt"
	"os"
)

type MaterializeRequest struct {
	WorkspaceDir    string
	Tier            TierSpec
	Calibration     CalibrationResult
	DriverBaseBytes int
}

type VerifyRequest struct {
	WorkspaceDir string
}

type Scenario interface {
	ID() string
	Version() string
	Materialize(req MaterializeRequest) (MaterializedScenario, error)
	Verify(ctx context.Context, req VerifyRequest) (VerificationResult, string, error)
}

var registeredScenarios = map[string]Scenario{
	ScenarioIDRadixKVv2: v2Scenario{},
}

func LookupScenario(scenarioID string) (Scenario, error) {
	def, err := LoadScenarioDefinition(scenarioID)
	if err != nil {
		return nil, err
	}
	sc, ok := registeredScenarios[def.ID]
	if !ok {
		return nil, fmt.Errorf("unregistered agent scenario %q", def.ID)
	}
	return sc, nil
}

func VerifyWorkspaceForScenario(ctx context.Context, scenarioID, workspaceDir string) (VerificationResult, string, error) {
	sc, err := LookupScenario(scenarioID)
	if err != nil {
		return VerificationResult{}, "", err
	}
	return sc.Verify(ctx, VerifyRequest{WorkspaceDir: workspaceDir})
}

func currentExecutablePath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return exe
}
