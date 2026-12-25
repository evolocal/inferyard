//go:build !windows

package extensions

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestRPCClientCloseTerminatesGroupAfterLeaderExits(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH")
	}
	const script = `import json, subprocess, sys
req = json.loads(sys.stdin.readline())
child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": req["id"], "result": {"child_pid": child.pid}}) + "\n")
sys.stdout.flush()
sys.exit(0)
`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := SpawnRPCClient(ctx, RPCSpawnOptions{
		Command: "python3",
		Args:    []string{"-u", "-c", script},
	})
	if err != nil {
		t.Fatalf("SpawnRPCClient: %v", err)
	}
	var res struct {
		ChildPID int `json:"child_pid"`
	}
	if err := client.Call(ctx, "spawn_child", nil, &res); err != nil {
		_ = client.Close()
		t.Fatalf("Call: %v", err)
	}
	if res.ChildPID <= 0 {
		_ = client.Close()
		t.Fatalf("expected positive grandchild pid, got %d", res.ChildPID)
	}
	// Wait until the leader process has exited BEFORE calling Close().
	select {
	case <-client.waitDone:
	case <-time.After(3 * time.Second):
		_ = client.Close()
		t.Fatal("leader did not exit in time")
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Grandchild in the same process group must be terminated by Close().
	if err := syscall.Kill(res.ChildPID, 0); !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(res.ChildPID, syscall.SIGKILL)
		t.Fatalf("grandchild pid %d still alive after Close(): kill(0) err=%v", res.ChildPID, err)
	}
}
