package remotenode

import (
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/extensions"
	"inferyard/studio/internal/remote"
)

func TestRemoteNodeAgentLoadsExternalAgentDrivers(t *testing.T) {
	t.Cleanup(func() { extensions.ApplyToCore(nil) })
	extDir, err := filepath.Abs("../../../internal/extensions/examples")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(extensions.EnvExtDir, extDir)

	hub := startTestHub(t)
	state := t.TempDir()
	pairTestNode(t, hub, state)

	agent, err := NewAgent(AgentOptions{StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()

	out, rpcErr := agent.invokeRPC(t.Context(), remote.MethodAgentBenchDrivers, []byte(`{}`))
	if rpcErr != nil {
		t.Fatalf("MethodAgentBenchDrivers failed: %+v", rpcErr)
	}
	drivers, ok := out.(map[string]any)["drivers"].([]agentbench.DriverInfo)
	if !ok {
		t.Fatalf("unexpected drivers payload: %T %+v", out, out)
	}
	var ids []string
	for _, d := range drivers {
		ids = append(ids, d.ID)
	}
	if !slices.Contains(ids, "pi") || !slices.Contains(ids, "dsh") {
		t.Fatalf("remote node drivers missing external pi/dsh: %v", ids)
	}
}
