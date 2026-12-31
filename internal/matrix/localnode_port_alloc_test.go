package matrix

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/localnode"
)

func TestSupervisorPortAllocationAvoidsStudioLocalNodeUnboundPort(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	daemonDir, err := os.MkdirTemp("", "iy-mx-port-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(daemonDir) })

	d, err := localnode.Start(localnode.Config{
		StateDir:          daemonDir,
		Version:           "1.2.3",
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("localnode.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	t.Setenv("INFERYARD_LOCAL_NODE", "")
	t.Setenv("INFERYARD_NODE_STATE_DIR", daemonDir)
	t.Setenv("INFERYARD_NODE_SOCKET", d.SocketPath())

	studioCli, err := localnode.Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatalf("Dial studio client: %v", err)
	}
	t.Cleanup(func() { _ = studioCli.Close() })
	if _, err := studioCli.RegisterClient(ctx, "studio-port-holder", localnode.ClientKindStudio); err != nil {
		t.Fatalf("RegisterClient studio: %v", err)
	}

	studioPort, err := allocateFreeLoopbackPort()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := studioCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-studio-unbound",
		Family:    "llama-cpp",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestMatrixSupervisorFailureHelperProcess$"},
		Env:       []string{"INFERYARD_TEST_SUPERVISOR_FAIL_MODE=hang"},
		Retention: localnode.RetentionKeepOnExit,
		Endpoint:  fmt.Sprintf("http://127.0.0.1:%d", studioPort),
		Port:      studioPort,
		Engine:    "llama-cpp",
		Origin:    "standalone",
	}); err != nil {
		t.Fatalf("studio StartService: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = studioCli.StopService(cleanCtx, "svc-studio-unbound")
	})

	if !isLoopbackPortAvailable(studioPort) {
		t.Fatalf("expected studioPort %d to remain unbound on TCP for this test", studioPort)
	}

	sup, err := NewServiceSupervisor(t.TempDir(), 10*time.Second)
	if err != nil {
		t.Fatalf("NewServiceSupervisor: %v", err)
	}
	sup.ConfigureLocalNode("1.2.3", "")
	defer func() { _ = sup.Close() }()

	picked, err := sup.pickAvailablePort(ctx)
	if err != nil {
		t.Fatalf("pickAvailablePort: %v", err)
	}
	if picked == studioPort {
		t.Fatalf("pickAvailablePort collided with Studio localnode port %d", studioPort)
	}

	resolvedPort, _, _, err := resolveEndpointTarget(ctx, sup, nil)
	if err != nil {
		t.Fatalf("resolveEndpointTarget: %v", err)
	}
	if resolvedPort == studioPort {
		t.Fatalf("resolveEndpointTarget collided with Studio localnode port %d", studioPort)
	}

	ep, err := sup.StartAndWait(ctx, map[string]any{
		"plan": map[string]any{
			"argv": []string{os.Args[0], "-test.run=^TestMatrixSupervisorHelperServerProcess$"},
			"environment": map[string]any{
				"INFERYARD_TEST_SUPERVISOR_SERVER": "1",
				"INFERYARD_TEST_SUPERVISOR_PORT":   strconv.Itoa(picked),
			},
			"family": "llama-cpp",
		},
		"port": picked,
	})
	if err != nil {
		t.Fatalf("StartAndWait on picked port %d: %v", picked, err)
	}
	if strings.HasSuffix(ep.URL, fmt.Sprintf(":%d", studioPort)) {
		t.Fatalf("expected CLI endpoint off studioPort %d, got %s", studioPort, ep.URL)
	}
}
