package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"inferyard/studio/internal/localnode"
)

func TestInferyarddServeHandshakeShutdownAndIdleUpgradeHandoff(t *testing.T) {
	binDir := t.TempDir()
	binName := "inferyardd"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(binDir, binName)
	buildCmd := exec.CommandContext(t.Context(), "go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build inferyardd failed: %v\n%s", err, string(out))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, err := os.MkdirTemp("", "iyd-handoff-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	sockPath := filepath.Join(stateDir, localnode.DefaultSocketName)

	oldDaemon, err := localnode.Start(localnode.Config{
		StateDir:          stateDir,
		SocketPath:        sockPath,
		Version:           "0.0.1-old",
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("start old daemon: %v", err)
	}
	defer func() { _ = oldDaemon.Close() }()

	wantVer := effectiveVersion()
	client, err := localnode.EnsureDaemon(ctx, localnode.DialConfig{
		StateDir:           stateDir,
		SocketPath:         sockPath,
		DaemonBinary:       binPath,
		ExpectedVersion:    wantVer,
		MinProtocolVersion: localnode.CurrentProtocolVersion,
		IdleTimeout:        5 * time.Second,
		StartTimeout:       10 * time.Second,
	})
	if err != nil {
		t.Fatalf("EnsureDaemon idle upgrade handoff failed: %v", err)
	}
	defer func() { _ = client.Close() }()

	select {
	case <-oldDaemon.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("old daemon did not shut down during idle upgrade handoff")
	}

	var statusOut, statusErr bytes.Buffer
	if rc := runWithIO([]string{"status", "--state-dir", stateDir, "--socket", sockPath}, nil, &statusOut, &statusErr); rc != 0 {
		t.Fatalf("inferyardd status rc=%d stderr=%s", rc, statusErr.String())
	}
	var st localnode.StatusResult
	if err := json.Unmarshal(statusOut.Bytes(), &st); err != nil {
		t.Fatalf("decode status json: %v (raw=%s)", err, statusOut.String())
	}
	if st.ProtocolVersion != localnode.CurrentProtocolVersion || st.DaemonVersion != wantVer || st.DBIntegrity != "ok" {
		t.Fatalf("unexpected upgraded daemon status: %+v (want version=%s)", st, wantVer)
	}

	var shutOut, shutErr bytes.Buffer
	if rc := runWithIO([]string{"node", "shutdown", "--state-dir", stateDir, "--socket", sockPath}, nil, &shutOut, &shutErr); rc != 0 {
		t.Fatalf("inferyardd node shutdown rc=%d stderr=%s", rc, shutErr.String())
	}
	var sr localnode.ShutdownResult
	if err := json.Unmarshal(shutOut.Bytes(), &sr); err != nil || !sr.Accepted {
		t.Fatalf("unexpected shutdown output: %s (err=%v)", shutOut.String(), err)
	}
}
