package core

import (
	"context"
	"encoding/json"
	"errors"
	"inferyard/internal/store"
	"inferyard/studio/internal/core/proctree"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func assertServiceOwnerPresentInDB(t *testing.T, ws, serviceID string) engineOwner {
	t.Helper()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB(%s): %v", ws, err)
	}
	defer func() { _ = wdb.Close() }()
	row, found, err := wdb.GetServiceOwner(context.Background(), serviceID)
	if err != nil || !found {
		t.Fatalf("expected service_owners row for %s in workspace.db: found=%v err=%v", serviceID, found, err)
	}
	var owner engineOwner
	if err := json.Unmarshal([]byte(row.OwnerJSON), &owner); err != nil {
		t.Fatalf("unmarshal service_owners row for %s: %v", serviceID, err)
	}
	if _, err := os.Stat(serviceOwnerPath(ws, serviceID)); !os.IsNotExist(err) {
		t.Fatalf("expected no legacy disk owner json for %s, stat err=%v", serviceID, err)
	}
	if _, err := os.Stat(serviceOwnerPath(ws, serviceID) + ".lock"); !os.IsNotExist(err) {
		t.Fatalf("expected no legacy .lock sidecar for %s, stat err=%v", serviceID, err)
	}
	return owner
}

func assertServiceOwnerGoneInDB(t *testing.T, ws, serviceID string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(ws, store.WorkspaceDBFileName)); err == nil {
		wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws, AllowDeleteFallback: true})
		if err != nil {
			t.Fatalf("OpenWorkspaceDB(%s): %v", ws, err)
		}
		defer func() { _ = wdb.Close() }()
		if _, found, err := wdb.GetServiceOwner(context.Background(), serviceID); err != nil || found {
			t.Fatalf("expected service_owners row for %s removed from workspace.db: found=%v err=%v", serviceID, found, err)
		}
	}
	assertOwnerGone(t, serviceOwnerPath(ws, serviceID))
	assertOwnerGone(t, serviceOwnerPath(ws, serviceID)+".lock")
}

func TestMultiServiceParallelStartIndependentOwnersAndStop(t *testing.T) {
	s, workspace, engine := setupMultiServiceTestEnv(t, map[string]int64{
		"model-a.gguf": 4,
		"model-b.gguf": 4,
	}, nil)

	_, unsub, cursor := s.Bus.Subscribe()
	defer unsub()

	stA, apiErr := s.StartStandalone(context.Background(), StandaloneStartRequest{
		Model: "model-a.gguf", Engine: engine, ContextSize: 4096,
	})
	if apiErr != nil {
		t.Fatalf("start model-a failed: %+v", apiErr)
	}
	stA = waitManagedServiceState(t, s, stA.ServiceID, "running")

	stB, apiErr := s.StartStandalone(context.Background(), StandaloneStartRequest{
		Model: "model-b.gguf", Engine: engine, ContextSize: 4096,
	})
	if apiErr != nil {
		t.Fatalf("start model-b failed: %+v", apiErr)
	}
	stB = waitManagedServiceState(t, s, stB.ServiceID, "running")

	if stA.ServiceID == "" || stB.ServiceID == "" || stA.ServiceID == stB.ServiceID {
		t.Fatalf("expected distinct non-empty ServiceIDs, got %q and %q", stA.ServiceID, stB.ServiceID)
	}
	if stA.Port == stB.Port {
		t.Fatalf("expected distinct auto-allocated ports, both got %d", stA.Port)
	}
	ownerA := assertServiceOwnerPresentInDB(t, workspace, stA.ServiceID)
	if ownerA.PID != stA.Pid || ownerA.Port != stA.Port {
		t.Fatalf("unexpected persisted owner for A: %+v want pid=%d port=%d", ownerA, stA.Pid, stA.Port)
	}
	ownerB := assertServiceOwnerPresentInDB(t, workspace, stB.ServiceID)
	if ownerB.PID != stB.Pid || ownerB.Port != stB.Port {
		t.Fatalf("unexpected persisted owner for B: %+v want pid=%d port=%d", ownerB, stB.Pid, stB.Port)
	}
	if list := s.ManagedServices(); len(list) != 2 {
		t.Fatalf("expected 2 managed services, got %d: %+v", len(list), list)
	}

	replayed, _, _ := s.Bus.Since(cursor)
	sawServicesEvent := false
	for _, ev := range replayed {
		if ev.Type == "services.state" {
			sawServicesEvent = true
			break
		}
	}
	if !sawServicesEvent {
		t.Fatalf("expected services.state event on EventBus, got %+v", replayed)
	}

	if _, logErr := s.ServiceLogTail(stA.ServiceID, 10); logErr != nil {
		t.Fatalf("ServiceLogTail(A) failed: %+v", logErr)
	}

	if _, stopErr := s.StopManagedService(stA.ServiceID); stopErr != nil {
		t.Fatalf("StopManagedService(A) failed: %+v", stopErr)
	}
	waitManagedServiceState(t, s, stA.ServiceID, "stopped")
	assertServiceOwnerGoneInDB(t, workspace, stA.ServiceID)

	if curB, ok := s.ManagedService(stB.ServiceID); !ok || curB.State != "running" {
		t.Fatalf("expected service B still running, got %+v ok=%v", curB, ok)
	}
	ownerBAfterStopA := assertServiceOwnerPresentInDB(t, workspace, stB.ServiceID)
	if ownerBAfterStopA.PID != stB.Pid {
		t.Fatalf("expected persisted owner for B pid=%d after stopping A, got %+v", stB.Pid, ownerBAfterStopA)
	}

	mustAPI(t, s.StopActiveServicesAndWait(context.Background()))
	if curB, ok := s.ManagedService(stB.ServiceID); !ok || curB.State != "stopped" {
		t.Fatalf("expected service B stopped after StopActiveServicesAndWait, got %+v", curB)
	}
	assertServiceOwnerGoneInDB(t, workspace, stB.ServiceID)
}

func TestMultiServiceShutdownKeepAndReopenMixedAdoptAndExitedWhileAway(t *testing.T) {
	s1, workspace, engine := setupMultiServiceTestEnv(t, map[string]int64{
		"model-alive.gguf": 4,
		"model-away.gguf":  4,
	}, nil)

	stAlive, err := s1.StartStandalone(context.Background(), StandaloneStartRequest{
		Model: "model-alive.gguf", Engine: engine, ContextSize: 4096, LANAccess: true,
	})
	if err != nil {
		t.Fatalf("start model-alive failed: %+v", err)
	}
	stAlive = waitManagedServiceState(t, s1, stAlive.ServiceID, "running")

	stAway, err := s1.StartStandalone(context.Background(), StandaloneStartRequest{
		Model: "model-away.gguf", Engine: engine, ContextSize: 4096,
	})
	if err != nil {
		t.Fatalf("start model-away failed: %+v", err)
	}
	stAway = waitManagedServiceState(t, s1, stAway.ServiceID, "running")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if shutErr := s1.Shutdown(ctx); shutErr != nil {
		t.Fatalf("s1.Shutdown failed: %v", shutErr)
	}
	ownerAlive := assertServiceOwnerPresentInDB(t, workspace, stAlive.ServiceID)
	if ownerAlive.PID != stAlive.Pid {
		t.Fatalf("expected alive owner persisted with pid=%d, got %+v", stAlive.Pid, ownerAlive)
	}
	ownerAway := assertServiceOwnerPresentInDB(t, workspace, stAway.ServiceID)
	if ownerAway.PID != stAway.Pid {
		t.Fatalf("expected away owner persisted with pid=%d, got %+v", stAway.Pid, ownerAway)
	}

	_ = os.WriteFile(stAway.LogPath, []byte("fatal: out of memory\n"), 0o600)
	if proc, findErr := os.FindProcess(int(stAway.Pid)); findErr == nil {
		_ = proc.Kill()
		wait(t, func() bool {
			_, tickErr := proctree.StartTicks(stAway.Pid)
			return errors.Is(tickErr, os.ErrNotExist)
		})
	}

	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	mustWriteJSON(t, settingsPath, UserSettings{WorkspaceRoot: &workspace}, 0o600)
	s2, newErr := New(context.Background(), Options{SettingsPath: settingsPath})
	must(t, newErr)
	t.Cleanup(func() {
		c, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel2()
		_ = s2.ShutdownWithOptions(c, true)
	})

	adopted, ok := s2.ManagedService(stAlive.ServiceID)
	if !ok || !adopted.Adopted || adopted.State != "running" || !adopted.LANAccess || adopted.Pid != stAlive.Pid {
		t.Fatalf("expected adopted running LAN service, got %+v ok=%v", adopted, ok)
	}
	assertServiceOwnerGoneInDB(t, workspace, stAway.ServiceID)
	notices := s2.ExitedServiceNotices()
	if len(notices) != 1 || !notices[0].WhileAway || notices[0].DetectedAt == "" || notices[0].ExitedAt != "" || notices[0].Hint != ExitHintOOM {
		t.Fatalf("unexpected exit notices: %+v", notices)
	}
	if dismissErr := s2.DismissExitedServiceNoticeByID(notices[0].ID); dismissErr != nil {
		t.Fatalf("DismissExitedServiceNoticeByID failed: %v", dismissErr)
	}
	if len(s2.ExitedServiceNotices()) != 0 {
		t.Fatalf("expected 0 exit notices after dismiss, got %+v", s2.ExitedServiceNotices())
	}

	c2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	if shutErr := s2.ShutdownWithOptions(c2, true); shutErr != nil {
		t.Fatalf("s2.ShutdownWithOptions(stopServices=true) failed: %v", shutErr)
	}
	assertServiceOwnerGoneInDB(t, workspace, stAlive.ServiceID)
}
