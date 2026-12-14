package localnode

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
)

func TestIdentityUnverifiedRetainsOccupancyAndReverifiesOnStop(t *testing.T) {
	dir := shortTempDir(t)
	var corruptReads atomic.Bool
	var signalCalls atomic.Int32

	d, err := Start(Config{
		StateDir: dir,
		ProcessOps: ProcessOps{
			ReadTicks: func(pid int64) (int64, error) {
				realTicks, readErr := proctree.StartTicks(pid)
				if readErr != nil || !corruptReads.Load() {
					return realTicks, readErr
				}
				return 0, os.ErrPermission
			},
			Signal: func(pid int64, sig os.Signal) error {
				signalCalls.Add(1)
				return proctree.SignalPID(pid, sig)
			},
		},
	})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() { _ = d.Close() }()

	ctx := context.Background()
	c := mustDial(t, d.SocketPath())
	if _, err := c.RegisterClient(ctx, "studio-1", ClientKindStudio); err != nil {
		t.Fatalf("register: %v", err)
	}
	svc, err := c.StartService(ctx, helperStartParams(t, "svc-unverified", RetentionKeepOnExit, false))
	if err != nil {
		t.Fatalf("start service: %v", err)
	}
	cleanupProcess(t, svc.PID, svc.StartTicks)

	// 1. Unreadable identity -> first StopService fails closed with 0 signals.
	corruptReads.Store(true)
	if _, err := c.StopService(ctx, "svc-unverified"); err == nil || !strings.Contains(err.Error(), ErrIdentityUnverified.Error()) {
		t.Fatalf("first StopService: expected %v, got %v", ErrIdentityUnverified, err)
	}
	if signalCalls.Load() != 0 {
		t.Fatalf("expected 0 signals after first unverified stop, got %d", signalCalls.Load())
	}

	// 2. Occupancy MUST be retained: duplicate same-ID StartService MUST be rejected.
	if dup, err := c.StartService(ctx, helperStartParams(t, "svc-unverified", RetentionKeepOnExit, false)); err == nil || !strings.Contains(err.Error(), ErrIdentityUnverified.Error()) {
		if dup.PID > 0 {
			cleanupProcess(t, dup.PID, dup.StartTicks)
		}
		t.Fatalf("duplicate StartService while identity_unverified: expected %v, got rec=%+v err=%v", ErrIdentityUnverified, dup, err)
	}
	assertProcessAlive(t, svc.PID, svc.StartTicks)

	// 3. Second StopService while still unreadable MUST still fail closed (never silently return nil).
	if _, err := c.StopService(ctx, "svc-unverified"); err == nil || !strings.Contains(err.Error(), ErrIdentityUnverified.Error()) {
		t.Fatalf("second StopService while unreadable: expected %v, got %v", ErrIdentityUnverified, err)
	}
	if signalCalls.Load() != 0 {
		t.Fatalf("expected 0 signals after second unverified stop, got %d", signalCalls.Load())
	}

	// 4. Once identity becomes readable again, StopService re-verifies and stops cleanly.
	corruptReads.Store(false)
	stopped, err := c.StopService(ctx, "svc-unverified")
	if err != nil || stopped.State != ServiceStateStopped {
		t.Fatalf("third StopService after identity recovered: rec=%+v err=%v", stopped, err)
	}
	waitProcessGone(t, svc.PID, svc.StartTicks, 3*time.Second)

	// 5. After clean stop, same-ID StartService is permitted again.
	restarted, err := c.StartService(ctx, helperStartParams(t, "svc-unverified", RetentionKeepOnExit, false))
	if err != nil || restarted.PID <= 0 {
		t.Fatalf("StartService after verified stop failed: rec=%+v err=%v", restarted, err)
	}
	cleanupProcess(t, restarted.PID, restarted.StartTicks)
	_, _ = c.StopService(ctx, "svc-unverified")
	waitProcessGone(t, restarted.PID, restarted.StartTicks, 3*time.Second)
}

func TestCredentialArgumentsRejectedAndChildEnvScrubbed(t *testing.T) {
	dir := shortTempDir(t)
	d, err := Start(Config{StateDir: dir})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() { _ = d.Close() }()

	ctx := context.Background()
	c := mustDial(t, d.SocketPath())
	if _, err := c.RegisterClient(ctx, "cli-sec", ClientKindCLI); err != nil {
		t.Fatalf("register: %v", err)
	}

	// 1. Credential arguments must be rejected BEFORE spawn, SQLite persistence, or ListServices.
	forbiddenArgCases := [][]string{
		{"--api-key", "supersecret"},
		{"--api-key=supersecret"},
		{"--api-key-file", "/tmp/key"},
		{"--password=hunter2"},
		{"--token", "tok-123"},
		{"-hft", "hf_123"},
		{"--hf-token=hf_123"},
		{"sk-live-123456"},
		{"--endpoint=https://user:pass@example.com/v1"},
	}
	for i, badArgs := range forbiddenArgCases {
		params := helperStartParams(t, "svc-bad-cred", RetentionKeepOnExit, false)
		params.Args = append(params.Args, badArgs...)
		if rec, err := c.StartService(ctx, params); err == nil || !strings.Contains(err.Error(), ErrCredentialArgumentForbidden.Error()) {
			if rec.PID > 0 {
				cleanupProcess(t, rec.PID, rec.StartTicks)
			}
			t.Fatalf("case %d (%v): expected %v, got rec=%+v err=%v", i, badArgs, ErrCredentialArgumentForbidden, rec, err)
		}
	}
	services, err := c.ListServices(ctx)
	if err != nil || len(services) != 0 {
		t.Fatalf("rejected credential starts must not persist rows, got %+v err=%v", services, err)
	}

	// 2. Child process env must scrub secret/loader/URL-credential vars from parent AND params.Env.
	t.Setenv("OPENAI_API_KEY", "sk-parent-secret")
	t.Setenv("HF_TOKEN", "hf-parent-token")
	t.Setenv("INFERYARD_TEST_SAFE_PARENT", "keep-parent-val")

	dumpPath := filepath.Join(t.TempDir(), "child-env.txt")
	params := helperStartParams(t, "svc-env-scrub", RetentionKeepOnExit, false)
	params.Env = append(params.Env,
		"HELPER_ENV_DUMP_FILE="+dumpPath,
		"INFERYARD_TEST_SAFE_CHILD=keep-child-val",
		"EXTRA_API_KEY=drop-extra-key",
		"MY_APP_SECRET=drop-extra-secret",
		"PROXY_URL=https://alice:secret@proxy.local:8080",
	)
	svc, err := c.StartService(ctx, params)
	if err != nil {
		t.Fatalf("start env-scrub child: %v", err)
	}
	cleanupProcess(t, svc.PID, svc.StartTicks)

	var envDump string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if raw, readErr := os.ReadFile(dumpPath); readErr == nil && len(raw) > 0 {
			envDump = string(raw)
			break
		}
	}
	if envDump == "" {
		t.Fatalf("child did not write env dump at %s", dumpPath)
	}
	for _, forbidden := range []string{
		"OPENAI_API_KEY=",
		"HF_TOKEN=",
		"EXTRA_API_KEY=",
		"MY_APP_SECRET=",
		"PROXY_URL=",
		"sk-parent-secret",
		"hf-parent-token",
	} {
		if strings.Contains(envDump, forbidden) {
			t.Fatalf("scrubbed secret %q leaked into child env", forbidden)
		}
	}
	for _, required := range []string{
		"INFERYARD_TEST_SAFE_PARENT=keep-parent-val",
		"INFERYARD_TEST_SAFE_CHILD=keep-child-val",
	} {
		if !strings.Contains(envDump, required) {
			t.Fatalf("safe env %q missing from child env", required)
		}
	}
	_, _ = c.StopService(ctx, "svc-env-scrub")
	waitProcessGone(t, svc.PID, svc.StartTicks, 3*time.Second)
}

func TestCustomSocketSafetyAndParentDirPermissions(t *testing.T) {
	t.Run("RefusesUnlinkingRegularFile", func(t *testing.T) {
		stateDir := shortTempDir(t)
		regularPath := filepath.Join(shortTempDir(t), "do-not-delete.sock")
		const sentinel = "precious-regular-file"
		if err := os.WriteFile(regularPath, []byte(sentinel), 0o600); err != nil {
			t.Fatalf("write regular file: %v", err)
		}
		if d, err := Start(Config{StateDir: stateDir, SocketPath: regularPath}); err == nil {
			_ = d.Close()
			t.Fatal("expected Start to refuse regular file at --socket path")
		}
		got, err := os.ReadFile(regularPath)
		if err != nil || string(got) != sentinel {
			t.Fatalf("regular file at --socket path was modified or deleted: got=%q err=%v", string(got), err)
		}
	})

	t.Run("PreservesPreexistingExternalParentDirPermissions", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX directory permissions do not apply on Windows")
		}
		stateDir := shortTempDir(t)
		extDir := shortTempDir(t)
		if err := os.Chmod(extDir, 0o755); err != nil {
			t.Fatalf("chmod extDir 0755: %v", err)
		}
		customSock := filepath.Join(extDir, "custom.sock")
		d, err := Start(Config{StateDir: stateDir, SocketPath: customSock})
		if err != nil {
			t.Fatalf("start daemon with external socket dir: %v", err)
		}
		defer func() { _ = d.Close() }()

		assertModePerm(t, extDir, 0o755)
		assertModePerm(t, stateDir, 0o700)
		assertModePerm(t, customSock, 0o600)
	})

	t.Run("RefusesUnlinkingLiveSocketOutsideStateDir", func(t *testing.T) {
		extDir := shortTempDir(t)
		liveSock := filepath.Join(extDir, "live.sock")
		ln, err := net.Listen("unix", liveSock)
		if err != nil {
			t.Fatalf("listen external unix socket: %v", err)
		}
		defer func() { _ = ln.Close() }()
		go func() {
			for {
				conn, acceptErr := ln.Accept()
				if acceptErr != nil {
					return
				}
				_ = conn.Close()
			}
		}()

		stateDir := shortTempDir(t)
		d, err := Start(Config{StateDir: stateDir, SocketPath: liveSock})
		if !errors.Is(err, ErrAlreadyRunning) {
			if d != nil {
				_ = d.Close()
			}
			t.Fatalf("expected ErrAlreadyRunning for live external socket, got %v", err)
		}

		// Verify external live listener still accepts connections untouched.
		probeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		conn, dialErr := DialTransport(probeCtx, liveSock)
		cancel()
		if dialErr != nil {
			t.Fatalf("live external socket was disrupted: %v", dialErr)
		}
		_ = conn.Close()
	})
}

func TestDuplicateActiveClientIDRejected(t *testing.T) {
	dir := shortTempDir(t)
	d, err := Start(Config{StateDir: dir})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() { _ = d.Close() }()

	ctx := context.Background()
	c1 := mustDial(t, d.SocketPath())
	if _, err := c1.RegisterClient(ctx, "studio-dup", ClientKindStudio); err != nil {
		t.Fatalf("c1 register: %v", err)
	}
	svc, err := c1.StartService(ctx, helperStartParams(t, "svc-dup", RetentionStopWithOwner, true))
	if err != nil {
		t.Fatalf("c1 start service: %v", err)
	}
	cleanupProcess(t, svc.PID, svc.StartTicks)

	c2 := mustDial(t, d.SocketPath())
	if _, err := c2.RegisterClient(ctx, "studio-dup", ClientKindStudio); err == nil || !strings.Contains(err.Error(), ErrClientIDInUse.Error()) {
		t.Fatalf("expected second live RegisterClient with same ID to fail with %v, got %v", ErrClientIDInUse, err)
	}
	// Closing the rejected connection must NOT touch c1's leases or owned service.
	_ = c2.Close()
	time.Sleep(60 * time.Millisecond)
	assertProcessAlive(t, svc.PID, svc.StartTicks)

	services, err := c1.ListServices(ctx)
	if err != nil || len(services) != 1 || len(services[0].LeaseHolders) != 1 || services[0].LeaseHolders[0] != "studio-dup" {
		t.Fatalf("c1 lease disrupted by rejected duplicate client: %+v err=%v", services, err)
	}

	// Clean disconnect of c1 stops svc-dup and releases studio-dup for a future connection.
	if _, err := c1.ClientDisconnect(ctx, "studio-dup", true); err != nil {
		t.Fatalf("c1 disconnect: %v", err)
	}
	waitProcessGone(t, svc.PID, svc.StartTicks, 3*time.Second)

	c3 := mustDial(t, d.SocketPath())
	if _, err := c3.RegisterClient(ctx, "studio-dup", ClientKindStudio); err != nil {
		t.Fatalf("expected studio-dup reusable after c1 disconnected, got %v", err)
	}
}
