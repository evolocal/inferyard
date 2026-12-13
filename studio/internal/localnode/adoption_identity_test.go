package localnode

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
)

func TestRestartReadoptSamePIDAndStop(t *testing.T) {
	dir := shortTempDir(t)
	d1, err := Start(Config{StateDir: dir})
	if err != nil {
		t.Fatalf("start daemon #1: %v", err)
	}

	ctx := context.Background()
	c1 := mustDial(t, d1.SocketPath())
	if _, err := c1.RegisterClient(ctx, "studio-1", ClientKindStudio); err != nil {
		t.Fatalf("register studio: %v", err)
	}
	svc, err := c1.StartService(ctx, helperStartParams(t, "svc-keep", RetentionKeepOnExit, false))
	if err != nil {
		t.Fatalf("start keep service: %v", err)
	}
	cleanupProcess(t, svc.PID, svc.StartTicks)

	if _, err := c1.ClientDisconnect(ctx, "studio-1", false); err != nil {
		t.Fatalf("studio keep-on-quit disconnect: %v", err)
	}
	_ = c1.Close()

	if err := d1.Close(); err != nil {
		t.Fatalf("close daemon #1: %v", err)
	}
	assertProcessAlive(t, svc.PID, svc.StartTicks)

	d2, err := Start(Config{StateDir: dir})
	if err != nil {
		t.Fatalf("start daemon #2: %v", err)
	}
	defer func() { _ = d2.Close() }()

	c2 := mustDial(t, d2.SocketPath())
	services, err := c2.ListServices(ctx)
	if err != nil || len(services) != 1 {
		t.Fatalf("expected 1 persisted service after restart, got %+v err=%v", services, err)
	}
	got := services[0]
	if got.PID != svc.PID || got.StartTicks != svc.StartTicks || got.State != ServiceStateRunning || !got.Adopted {
		t.Fatalf("adoption mismatch: want pid=%d ticks=%d running adopted=true, got %+v", svc.PID, svc.StartTicks, got)
	}

	stopped, err := c2.StopService(ctx, "svc-keep")
	if err != nil || stopped.State != ServiceStateStopped {
		t.Fatalf("stop re-adopted service failed: rec=%+v err=%v", stopped, err)
	}
	waitProcessGone(t, svc.PID, svc.StartTicks, 3*time.Second)
}

func TestIdentityMismatchAndUnreadableRefusesSignal(t *testing.T) {
	baseDir := shortTempDir(t)
	cases := []struct {
		name         string
		sub          string
		readOverride func(realTicks int64) (int64, error)
	}{
		{
			name: "StartTicksMismatch",
			sub:  "a",
			readOverride: func(realTicks int64) (int64, error) {
				return realTicks + 123456, nil
			},
		},
		{
			name: "IdentityUnreadable",
			sub:  "b",
			readOverride: func(int64) (int64, error) {
				return 0, os.ErrPermission
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var corruptReads atomic.Bool
			var signalCalls atomic.Int32

			ops := ProcessOps{
				ReadTicks: func(pid int64) (int64, error) {
					realTicks, err := proctree.StartTicks(pid)
					if err != nil || !corruptReads.Load() {
						return realTicks, err
					}
					return tc.readOverride(realTicks)
				},
				Signal: func(pid int64, sig os.Signal) error {
					signalCalls.Add(1)
					return proctree.SignalPID(pid, sig)
				},
			}

			dir := filepath.Join(baseDir, tc.sub)
			d, err := Start(Config{StateDir: dir, ProcessOps: ops})
			if err != nil {
				t.Fatalf("start daemon: %v", err)
			}
			defer func() { _ = d.Close() }()

			ctx := context.Background()
			c := mustDial(t, d.SocketPath())
			if _, err := c.RegisterClient(ctx, "studio-1", ClientKindStudio); err != nil {
				t.Fatalf("register: %v", err)
			}
			svc, err := c.StartService(ctx, helperStartParams(t, "svc-id", RetentionKeepOnExit, false))
			if err != nil {
				t.Fatalf("start service: %v", err)
			}
			cleanupProcess(t, svc.PID, svc.StartTicks)

			corruptReads.Store(true)
			_, err = c.StopService(ctx, "svc-id")
			if err == nil || !strings.Contains(err.Error(), ErrIdentityUnverified.Error()) {
				t.Fatalf("expected ErrIdentityUnverified, got %v", err)
			}
			if got := signalCalls.Load(); got != 0 {
				t.Fatalf("daemon MUST refuse to signal unverified process, signalCalls=%d", got)
			}
			assertProcessAlive(t, svc.PID, svc.StartTicks)

			services, err := c.ListServices(ctx)
			if err != nil || len(services) != 1 || services[0].State != ServiceStateIdentityUnverified {
				t.Fatalf("expected SQLite state=identity_unverified, got %+v err=%v", services, err)
			}
		})
	}
}
