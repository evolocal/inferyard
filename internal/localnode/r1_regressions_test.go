package localnode

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalNodeR1EnvHelper(_ *testing.T) {
	if os.Getenv("INFERYARD_LN_R1_ENV_HELPER") != "1" {
		return
	}
	outPath := os.Getenv("INFERYARD_LN_R1_ENV_OUT")
	if outPath != "" {
		content := fmt.Sprintf("CUDA=%s\nSECRET=%s\n", os.Getenv("CUDA_VISIBLE_DEVICES"), os.Getenv("OPENAI_API_KEY"))
		_ = os.WriteFile(outPath, []byte(content), 0o600)
	}
	os.Exit(0)
}

func TestStartServiceReplaceEnvOverridesAndClearsDaemonEnv(t *testing.T) {
	t.Setenv("CUDA_VISIBLE_DEVICES", "0")
	stateDir := t.TempDir()
	d, err := Start(Config{StateDir: stateDir})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = d.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.RegisterClient(ctx, "cli-r1-env", ClientKindCLI); err != nil {
		t.Fatalf("RegisterClient: %v", err)
	}

	out1 := filepath.Join(t.TempDir(), "env1.txt")
	if _, err := c.StartService(ctx, StartServiceParams{
		ServiceID:  "svc-env-1",
		Cmd:        os.Args[0],
		Args:       []string{"-test.run=^TestLocalNodeR1EnvHelper$"},
		Env:        []string{"INFERYARD_LN_R1_ENV_HELPER=1", "INFERYARD_LN_R1_ENV_OUT=" + out1, "CUDA_VISIBLE_DEVICES=1", "OPENAI_API_KEY=sk-secret1234567890"},
		ReplaceEnv: true,
		Retention:  RetentionStopWithOwner,
		Origin:     "benchmark",
	}); err != nil {
		t.Fatalf("StartService env1: %v", err)
	}
	waitFileContains(t, out1, "CUDA=1\n")
	raw1, err := os.ReadFile(out1)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw1), "sk-secret") {
		t.Fatalf("secret leaked under ReplaceEnv: %q", string(raw1))
	}

	out2 := filepath.Join(t.TempDir(), "env2.txt")
	if _, err := c.StartService(ctx, StartServiceParams{
		ServiceID:  "svc-env-2",
		Cmd:        os.Args[0],
		Args:       []string{"-test.run=^TestLocalNodeR1EnvHelper$"},
		Env:        []string{"INFERYARD_LN_R1_ENV_HELPER=1", "INFERYARD_LN_R1_ENV_OUT=" + out2},
		ReplaceEnv: true,
		Retention:  RetentionStopWithOwner,
		Origin:     "benchmark",
	}); err != nil {
		t.Fatalf("StartService env2: %v", err)
	}
	waitFileContains(t, out2, "CUDA=\n")
}

func waitFileContains(t *testing.T, p, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(p); err == nil && strings.Contains(string(raw), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	raw, _ := os.ReadFile(p)
	t.Fatalf("file %s = %q, want substring %q", p, string(raw), want)
}

func TestDaemonCloseStopsStopWithOwnerButPreservesKeepOnExit(t *testing.T) {
	stateDir := t.TempDir()
	d, err := Start(Config{StateDir: stateDir, AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := Dial(ctx, d.SocketPath())
	if err != nil {
		_ = d.Close()
		t.Fatalf("Dial: %v", err)
	}
	if _, err := c.RegisterClient(ctx, "cli-r1-close", ClientKindCLI); err != nil {
		_ = c.Close()
		_ = d.Close()
		t.Fatalf("RegisterClient: %v", err)
	}

	ownedRec, err := c.StartService(ctx, sleeperParams(t, "svc-r1-owned", RetentionStopWithOwner, true))
	if err != nil {
		_ = c.Close()
		_ = d.Close()
		t.Fatalf("StartService owned: %v", err)
	}
	keptRec, err := c.StartService(ctx, sleeperParams(t, "svc-r1-kept", RetentionKeepOnExit, false))
	if err != nil {
		_ = c.Close()
		_ = d.Close()
		t.Fatalf("StartService kept: %v", err)
	}

	if err := d.Close(); err != nil {
		t.Fatalf("d.Close: %v", err)
	}
	_ = c.Close()

	aliveOwned, err := checkIdentity(ProcessOps{}, ownedRec.PID, ownedRec.StartTicks, true)
	if err != nil || aliveOwned {
		t.Fatalf("StopWithOwner service survived Daemon.Close(): alive=%v err=%v", aliveOwned, err)
	}
	aliveKept, err := checkIdentity(ProcessOps{}, keptRec.PID, keptRec.StartTicks, false)
	if err != nil || !aliveKept {
		t.Fatalf("KeepOnExit service did not survive Daemon.Close(): alive=%v err=%v", aliveKept, err)
	}

	d2, err := Start(Config{StateDir: stateDir, AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("restart daemon: %v", err)
	}
	defer func() { _ = d2.Close() }()
	c2, err := Dial(ctx, d2.SocketPath())
	if err != nil {
		t.Fatalf("Dial restarted daemon: %v", err)
	}
	defer func() { _ = c2.Close() }()
	svcs, err := c2.ListServices(ctx)
	if err != nil {
		t.Fatalf("ListServices: %v", err)
	}
	var ownedStopped, keptAdopted bool
	for _, s := range svcs {
		switch s.ServiceID {
		case "svc-r1-owned":
			ownedStopped = s.State == ServiceStateStopped
		case "svc-r1-kept":
			keptAdopted = s.State == ServiceStateRunning && s.Adopted
		}
	}
	if !ownedStopped || !keptAdopted {
		t.Fatalf("unexpected post-close state: ownedStopped=%v keptAdopted=%v svcs=%+v", ownedStopped, keptAdopted, svcs)
	}
	if _, err := c2.StopService(ctx, "svc-r1-kept"); err != nil {
		t.Fatalf("cleanup kept service: %v", err)
	}
}

func TestStorePrunesTerminalBenchmarkHistoryAndProtectsActiveAndUnacked(t *testing.T) {
	stateDir := t.TempDir()
	dbPath := filepath.Join(stateDir, DefaultDBName)
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	tx, err := st.db.Writer.BeginTx(ctx, nil)
	if err != nil {
		_ = st.Close()
		t.Fatalf("BeginTx: %v", err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO services (`+serviceCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?);`)
	if err != nil {
		_ = tx.Rollback()
		_ = st.Close()
		t.Fatalf("PrepareContext: %v", err)
	}
	longArgs := `["--model","/very/long/path/to/benchmark/model/file-with-padding-to-exceed-one-mib-frame-when-accumulated-1600-times.gguf","--ctx-size","8192","--port","48857"]`
	for i := range 1600 {
		ts := base.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano)
		if _, err := stmt.ExecContext(ctx, fmt.Sprintf("cli-matrix-%04d", i), "cli-hist", ClientKindCLI, "/usr/bin/llama-server", longArgs, 10000+i, 90000+i, RetentionStopWithOwner, ServiceStateStopped, "http://127.0.0.1:48857", "/models/m.gguf", "m", 8192, 0, "llama-cpp", 48857, "/tmp/e.log", "", "", "benchmark", 0, "", 0, ts, ts); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			_ = st.Close()
			t.Fatalf("seed row %d: %v", i, err)
		}
	}
	tsKeep := base.Add(2000 * time.Second).Format(time.RFC3339Nano)
	if _, err := stmt.ExecContext(ctx, "svc-unacked-studio", "studio-1", ClientKindStudio, "/usr/bin/llama-server", "[]", 50001, 80001, RetentionKeepOnExit, ServiceStateExited, "http://127.0.0.1:48858", "/models/m.gguf", "m", 8192, 0, "llama-cpp", 48858, "/tmp/s.log", "", "", "standalone", 137, "signal: killed", 0, tsKeep, tsKeep); err != nil {
		_ = stmt.Close()
		_ = tx.Rollback()
		_ = st.Close()
		t.Fatalf("seed unacked: %v", err)
	}
	if _, err := stmt.ExecContext(ctx, "svc-unverified", "studio-1", ClientKindStudio, "/usr/bin/llama-server", "[]", 50002, 80002, RetentionKeepOnExit, ServiceStateIdentityUnverified, "http://127.0.0.1:48859", "/models/m.gguf", "m", 8192, 0, "llama-cpp", 48859, "/tmp/u.log", "", "", "standalone", nil, "", 0, tsKeep, tsKeep); err != nil {
		_ = stmt.Close()
		_ = tx.Rollback()
		_ = st.Close()
		t.Fatalf("seed unverified: %v", err)
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		_ = st.Close()
		t.Fatalf("Commit: %v", err)
	}

	listedBeforeRestart, err := st.ListServices(ctx)
	if err != nil {
		_ = st.Close()
		t.Fatalf("ListServices self-heal: %v", err)
	}
	if len(listedBeforeRestart) > maxTerminalEphemeralServices+10 {
		_ = st.Close()
		t.Fatalf("ListServices did not prune 1600 backlog: got %d rows", len(listedBeforeRestart))
	}
	_ = st.Close()

	d, err := Start(Config{StateDir: stateDir, ProcessOps: ProcessOps{
		ReadTicks: func(pid int64) (int64, error) {
			if pid == 50002 {
				return 99999, nil
			}
			return 0, os.ErrNotExist
		},
	}})
	if err != nil {
		t.Fatalf("Start with pruned history: %v", err)
	}
	defer func() { _ = d.Close() }()

	rpcCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := Dial(rpcCtx, d.SocketPath())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()
	svcs, err := c.ListServices(rpcCtx)
	if err != nil {
		t.Fatalf("RPC ListServices failed after 1600 backlog: %v", err)
	}
	var hasUnacked, hasUnverified, hasNewestBench bool
	for _, s := range svcs {
		switch s.ServiceID {
		case "svc-unacked-studio":
			hasUnacked = s.State == ServiceStateExited && !s.ExitAcked
		case "svc-unverified":
			hasUnverified = s.State == ServiceStateIdentityUnverified
		case "cli-matrix-1599":
			hasNewestBench = true
		}
	}
	if !hasUnacked || !hasUnverified || !hasNewestBench {
		t.Fatalf("protected records missing: unacked=%v unverified=%v newestBench=%v total=%d", hasUnacked, hasUnverified, hasNewestBench, len(svcs))
	}
}
