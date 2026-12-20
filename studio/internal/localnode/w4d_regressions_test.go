package localnode

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestW4D_D513TerminalServiceNotRevertedToIdentityUnverified(t *testing.T) {
	dir := shortTempDir(t)
	s, err := OpenStore(dir + "/node.db")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	now := nowRFC3339()
	for _, term := range []string{ServiceStateExited, ServiceStateStopped, "failed"} {
		id := "svc-" + term
		if err := s.UpsertService(ctx, ServiceRecord{
			ServiceID: id, OwnerClientID: "c", OwnerKind: ClientKindCLI,
			Cmd: "echo", PID: 100, StartTicks: 200, Retention: RetentionKeepOnExit,
			State: term, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		updated, err := s.UpdateServiceStateIfMatch(ctx, id, 100, 200, ServiceStateIdentityUnverified, nowRFC3339())
		if err != nil || updated {
			t.Fatalf("terminal %s must not transition to identity_unverified: updated=%v err=%v", term, updated, err)
		}
		rec, found, err := s.GetService(ctx, id)
		if err != nil || !found || rec.State != term {
			t.Fatalf("expected state=%s preserved, got found=%v rec=%+v err=%v", term, found, rec, err)
		}
	}

	// Simulate concurrent reap winning before executeStop writes identity_unverified.
	dDir := shortTempDir(t)
	d, err := Start(Config{
		StateDir: dDir,
		ProcessOps: ProcessOps{
			ReadTicks: func(int64) (int64, error) { return 0, os.ErrPermission },
		},
	})
	if err != nil {
		t.Fatalf("Start daemon: %v", err)
	}
	defer func() { _ = d.Close() }()

	recTime := nowRFC3339()
	if err := d.store.UpsertService(ctx, ServiceRecord{
		ServiceID: "svc-race-exit", OwnerClientID: "c", OwnerKind: ClientKindCLI,
		Cmd: "echo", PID: 4242, StartTicks: 9001, Retention: RetentionKeepOnExit,
		State: ServiceStateExited, CreatedAt: recTime, UpdatedAt: recTime,
	}); err != nil {
		t.Fatal(err)
	}
	got, execErr := d.executeStop(stopTarget{serviceID: "svc-race-exit", pid: 4242, startTicks: 9001})
	if execErr != nil {
		t.Fatalf("executeStop on already-exited row returned err: %v", execErr)
	}
	if got.State != ServiceStateExited {
		t.Fatalf("expected exited state preserved, got %+v", got)
	}
	d.mu.Lock()
	_, reinserted := d.services["svc-race-exit"]
	d.mu.Unlock()
	if reinserted {
		t.Fatal("already-exited service must not be re-inserted into d.services")
	}
}

func TestW4D_D514EnqueueJobRejectsSpoofedOwnerClientID(t *testing.T) {
	dir := shortTempDir(t)
	d, err := Start(Config{StateDir: dir})
	if err != nil {
		t.Fatalf("Start daemon: %v", err)
	}
	defer func() { _ = d.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := mustDial(t, d.SocketPath())
	if _, err := c.RegisterClient(ctx, "studio-owner", ClientKindStudio); err != nil {
		t.Fatalf("RegisterClient: %v", err)
	}
	if _, err := c.EnqueueJob(ctx, "job-spoof", "other-client"); err == nil || !strings.Contains(err.Error(), "owner_client_id mismatch") {
		t.Fatalf("expected owner_client_id mismatch, got %v", err)
	}
	if _, err := c.EnqueueJob(ctx, "job-ok-default", ""); err != nil {
		t.Fatalf("EnqueueJob with empty owner failed: %v", err)
	}
	if _, err := c.EnqueueJob(ctx, "job-ok-self", "studio-owner"); err != nil {
		t.Fatalf("EnqueueJob with matching owner failed: %v", err)
	}
}
