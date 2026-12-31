package localnode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOpenCLISessionEphemeralLifecycleAndCloseWithCancelledCaller(t *testing.T) {
	ctx := context.Background()
	sess, err := OpenCLISession(ctx, CLISessionOptions{
		Version:        "0.9.1",
		ForceEphemeral: true,
	})
	if err != nil {
		t.Fatalf("OpenCLISession ephemeral: %v", err)
	}
	if sess.IsSharedDaemon() || !strings.HasPrefix(sess.ClientID(), "cli-") || sess.SocketPath() == "" {
		t.Fatalf("unexpected ephemeral session metadata: shared=%v id=%q sock=%q", sess.IsSharedDaemon(), sess.ClientID(), sess.SocketPath())
	}

	params := sleeperParams(t, "cli-ephemeral-svc", RetentionStopWithOwner, true)
	params.Port = 49123
	params.Endpoint = "http://127.0.0.1:49123"
	params.Origin = "benchmark"
	rec, err := sess.Client().StartService(ctx, params)
	if err != nil {
		_ = sess.Close()
		t.Fatalf("StartService: %v", err)
	}

	ports := sess.ActivePorts(ctx)
	if !ports[49123] {
		_ = sess.Close()
		t.Fatalf("ActivePorts missed 49123: %+v", ports)
	}

	got, found, err := sess.GetService(ctx, "cli-ephemeral-svc")
	if err != nil || !found || got.PID != rec.PID || got.Origin != "benchmark" {
		_ = sess.Close()
		t.Fatalf("GetService mismatch: found=%v rec=%+v err=%v", found, got, err)
	}

	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	stopped, err := sess.StopService(cancelledCtx, "cli-ephemeral-svc")
	if err != nil || stopped.State != ServiceStateStopped {
		_ = sess.Close()
		t.Fatalf("StopService with cancelled ctx failed: rec=%+v err=%v", stopped, err)
	}
	waitProcessGone(t, rec.PID, rec.StartTicks)

	if err := sess.Close(); err != nil {
		t.Fatalf("Close ephemeral session: %v", err)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("second Close should be idempotent: %v", err)
	}
}

func TestOpenCLISessionSharedDaemonConnectsAndBusyFallback(t *testing.T) {
	ctx := context.Background()
	stateDir := testStateDir(t)
	d, err := Start(Config{
		StateDir:          stateDir,
		Version:           "0.0.1-old",
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Start shared daemon: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	holder, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	if _, err := holder.RegisterClient(ctx, "studio-holder", ClientKindStudio); err != nil {
		t.Fatal(err)
	}
	heldRec, err := holder.StartService(ctx, sleeperParams(t, "svc-held-busy", RetentionKeepOnExit, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = holder.StopService(context.Background(), "svc-held-busy") })

	fakeBin := filepath.Join(t.TempDir(), daemonBinaryName("darwin"))
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INFERYARD_LOCAL_NODE", "")
	t.Setenv("INFERYARD_NO_DAEMON", "")
	t.Setenv("INFERYARD_NODE_STATE_DIR", stateDir)
	t.Setenv("INFERYARD_NODE_SOCKET", d.SocketPath())
	t.Setenv(EnvDaemonBinary, fakeBin)

	sess, err := OpenCLISession(ctx, CLISessionOptions{
		Version: "0.9.9-new",
	})
	if err != nil {
		t.Fatalf("OpenCLISession busy fallback failed: %v", err)
	}
	if !sess.IsSharedDaemon() {
		_ = sess.Close()
		t.Fatalf("expected shared daemon mode")
	}

	got, found, err := sess.GetService(ctx, "svc-held-busy")
	if err != nil || !found || got.PID != heldRec.PID {
		_ = sess.Close()
		t.Fatalf("shared session did not see studio service: found=%v rec=%+v err=%v", found, got, err)
	}

	cliParams := sleeperParams(t, "svc-cli-owned", RetentionStopWithOwner, true)
	cliParams.Origin = "benchmark"
	cliRec, err := sess.Client().StartService(ctx, cliParams)
	if err != nil {
		_ = sess.Close()
		t.Fatalf("StartService cli-owned: %v", err)
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close shared session: %v", err)
	}
	waitProcessGone(t, cliRec.PID, cliRec.StartTicks)

	svcs, err := holder.ListServices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stillHeld := false
	for _, s := range svcs {
		if s.ServiceID == "svc-held-busy" && s.State == ServiceStateRunning {
			stillHeld = true
		}
	}
	if !stillHeld {
		t.Fatalf("closing CLI session must not stop Studio's service: %+v", svcs)
	}
}

func TestStartServiceSkipReadinessMonitor(t *testing.T) {
	ctx := context.Background()
	d, err := Start(Config{StateDir: testStateDir(t), AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	c, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.RegisterClient(ctx, "cli-skip-mon", ClientKindCLI); err != nil {
		t.Fatal(err)
	}

	params := sleeperParams(t, "svc-skip-mon", RetentionStopWithOwner, true)
	params.InitialState = ServiceStateStarting
	params.SkipReadinessMonitor = true
	params.Endpoint = "http://127.0.0.1:1"
	params.ReadyTimeoutMs = 50
	rec, err := c.StartService(ctx, params)
	if err != nil || rec.State != ServiceStateStarting {
		t.Fatalf("StartService(SkipReadinessMonitor): rec=%+v err=%v", rec, err)
	}
	t.Cleanup(func() { _, _ = c.StopService(context.Background(), "svc-skip-mon") })

	time.Sleep(180 * time.Millisecond)
	svcs, err := c.ListServices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var cur ServiceRecord
	for _, s := range svcs {
		if s.ServiceID == "svc-skip-mon" {
			cur = s
		}
	}
	if cur.State != ServiceStateStarting {
		t.Fatalf("SkipReadinessMonitor service must stay starting until MarkServiceReady, got %+v", cur)
	}
	readyRec, err := c.MarkServiceReady(ctx, "svc-skip-mon", rec.PID, rec.StartTicks)
	if err != nil || readyRec.State != ServiceStateRunning {
		t.Fatalf("MarkServiceReady failed: rec=%+v err=%v", readyRec, err)
	}
}

func TestResolveDaemonCommandSelfServeAndEnvDisable(t *testing.T) {
	noPath := func(_ string) (string, error) { return "", errors.New("not found") }

	dir := t.TempDir()
	selfBin := filepath.Join(dir, "inferyard")
	daemonBin := filepath.Join(dir, daemonBinaryName(runtime.GOOS))
	if err := os.WriteFile(selfBin, []byte("cli"), 0o755); err != nil {
		t.Fatal(err)
	}

	bin, args := resolveDaemonCommandWith("", "", selfBin, runtime.GOOS, noPath, []string{"_internal", "localnode-serve"})
	if bin != canonicalBinaryPath(selfBin) || !slices.Equal(args, []string{"_internal", "localnode-serve"}) {
		t.Fatalf("self-serve fallback = (%q, %v), want (%q, [_internal localnode-serve])", bin, args, canonicalBinaryPath(selfBin))
	}

	if b, a := resolveDaemonCommandWith(filepath.Join(dir, "missing"), "", selfBin, runtime.GOOS, noPath, []string{"_internal", "localnode-serve"}); b != "" || a != nil {
		t.Fatalf("explicit invalid override must not fall back to self-serve: (%q, %v)", b, a)
	}
	if b, a := resolveDaemonCommandWith("", filepath.Join(dir, "missing"), selfBin, runtime.GOOS, noPath, []string{"_internal", "localnode-serve"}); b != "" || a != nil {
		t.Fatalf("env invalid override must not fall back to self-serve: (%q, %v)", b, a)
	}

	if err := os.WriteFile(daemonBin, []byte("daemon"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin2, args2 := resolveDaemonCommandWith("", "", selfBin, runtime.GOOS, noPath, []string{"_internal", "localnode-serve"})
	if bin2 != canonicalBinaryPath(daemonBin) || !slices.Equal(args2, []string{"node", "serve"}) {
		t.Fatalf("sibling inferyardd must take precedence over self-serve: (%q, %v)", bin2, args2)
	}

	t.Setenv("INFERYARD_LOCAL_NODE", "")
	t.Setenv("INFERYARD_NO_DAEMON", "")
	if LocalNodeDisabledByEnv() {
		t.Fatal("expected LocalNodeDisabledByEnv=false by default")
	}
	for _, val := range []string{"0", "false", "off", "no", "FALSE"} {
		t.Setenv("INFERYARD_LOCAL_NODE", val)
		if !LocalNodeDisabledByEnv() {
			t.Fatalf("INFERYARD_LOCAL_NODE=%q should disable localnode", val)
		}
	}
	t.Setenv("INFERYARD_LOCAL_NODE", "")
	for _, val := range []string{"1", "true", "yes", "on", "TRUE"} {
		t.Setenv("INFERYARD_NO_DAEMON", val)
		if !LocalNodeDisabledByEnv() {
			t.Fatalf("INFERYARD_NO_DAEMON=%q should disable localnode", val)
		}
	}

	prev := registeredSelfServeArgs()
	t.Cleanup(func() { RegisterSelfServeArgs(prev) })
	RegisterSelfServeArgs([]string{"_internal", "localnode-serve"})
	if got := registeredSelfServeArgs(); !slices.Equal(got, []string{"_internal", "localnode-serve"}) {
		t.Fatalf("RegisterSelfServeArgs mismatch: %v", got)
	}
	RegisterSelfServeArgs(nil)
	if got := registeredSelfServeArgs(); len(got) != 0 {
		t.Fatalf("RegisterSelfServeArgs(nil) should clear, got %v", got)
	}
}
