package remotenode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
)

func TestTerminateVerifiedProcessWithExitImmediateWakeAndReadGroupHook(t *testing.T) {
	exited := make(chan struct{})
	var readGroupCalled atomic.Bool
	var sigs []os.Signal
	var mu sync.Mutex

	store := NewReceiptStore(ReceiptStoreOptions{
		StateDir: t.TempDir(),
		Ops: proctree.Ops{
			ReadTicks: func(pid int64) (int64, error) {
				if pid == 4242 {
					return 9999, nil
				}
				return 0, os.ErrNotExist
			},
			ReadGroup: func(pid int64) (int64, error) {
				readGroupCalled.Store(true)
				return pid, nil
			},
			Table: func() ([]proctree.Row, error) { return nil, nil },
		},
		SignalPID: func(pid int64, sig os.Signal) error {
			mu.Lock()
			sigs = append(sigs, sig)
			mu.Unlock()
			if pid == 4242 && sig == syscall.SIGTERM {
				go func() {
					time.Sleep(10 * time.Millisecond)
					close(exited)
				}()
			}
			return nil
		},
	})

	start := time.Now()
	if err := store.terminateVerifiedProcessWithExit(context.Background(), 4242, 9999, 3*time.Second, exited); err != nil {
		t.Fatalf("terminateVerifiedProcessWithExit: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 300*time.Millisecond {
		t.Fatalf("expected immediate wake on exited channel, took %v", elapsed)
	}
	if !readGroupCalled.Load() {
		t.Fatal("expected s.ops.ReadGroup to be called by verifiedProcessGroup")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sigs) != 1 || sigs[0] != syscall.SIGTERM {
		t.Fatalf("expected only SIGTERM before immediate exit wake, got %v", sigs)
	}
}

func TestTerminateVerifiedDescendantsParallelAndFailClosed(t *testing.T) {
	const rootPID int64 = 100
	const rootTicks int64 = 1000
	workers := []proctree.Identity{
		{PID: 201, StartTicks: 1001},
		{PID: 202, StartTicks: 1002},
		{PID: 203, StartTicks: 1003},
		{PID: 204, StartTicks: 1004},
	}

	var mu sync.Mutex
	ticksByPID := map[int64]int64{
		201: 1001,
		202: 1002,
		203: 1003,
		204: 1004,
	}
	termSent := make(map[int64]int)
	killTimes := make(map[int64]time.Time)

	store := NewReceiptStore(ReceiptStoreOptions{
		StateDir: t.TempDir(),
		Ops: proctree.Ops{
			ReadTicks: func(pid int64) (int64, error) {
				mu.Lock()
				defer mu.Unlock()
				ticks, ok := ticksByPID[pid]
				if !ok {
					return 0, os.ErrNotExist
				}
				return ticks, nil
			},
			ReadGroup: func(pid int64) (int64, error) {
				return rootPID, nil
			},
			Table: func() ([]proctree.Row, error) { return nil, nil },
		},
		SignalPID: func(pid int64, sig os.Signal) error {
			mu.Lock()
			defer mu.Unlock()
			if sig == syscall.SIGTERM {
				termSent[pid]++
				if pid == 204 {
					// Simulate PID recycling right after SIGTERM; must never receive SIGKILL.
					ticksByPID[pid] = 999999
				}
				return nil
			}
			if sig == os.Kill {
				killTimes[pid] = time.Now()
				delete(ticksByPID, pid)
			}
			return nil
		},
	})

	start := time.Now()
	store.terminateVerifiedDescendants(
		context.Background(),
		proctree.Identity{PID: rootPID, StartTicks: rootTicks},
		rootPID,
		workers,
		false,
	)
	elapsed := time.Since(start)

	mu.Lock()
	defer mu.Unlock()
	for _, w := range workers {
		if termSent[w.PID] != 1 {
			t.Fatalf("expected 1 SIGTERM for pid %d, got %d", w.PID, termSent[w.PID])
		}
	}
	if _, killedRecycled := killTimes[204]; killedRecycled {
		t.Fatal("fail-closed violation: recycled PID 204 must never receive SIGKILL")
	}
	var times []time.Time
	for _, pid := range []int64{201, 202, 203} {
		ts, ok := killTimes[pid]
		if !ok {
			t.Fatalf("expected stubborn survivor pid %d to escalate to SIGKILL", pid)
		}
		times = append(times, ts)
	}
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	if spread := times[len(times)-1].Sub(times[0]); spread > 250*time.Millisecond {
		t.Fatalf("expected parallel SIGKILL escalation across survivors, spread was %v", spread)
	}
	if elapsed > 2300*time.Millisecond {
		t.Fatalf("expected parallel shared-deadline descendant stop (<2.3s), took %v", elapsed)
	}
}

func TestStopManagedServiceStrataUnloadOrderAndGuardrails(t *testing.T) {
	t.Run("polystrata running sends POST /unload before SIGTERM", func(t *testing.T) {
		var mu sync.Mutex
		var order []string
		var gotMethod string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/unload" {
				mu.Lock()
				gotMethod = r.Method
				order = append(order, "unload")
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"status":"unloaded"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		stateDir := t.TempDir()
		svcDir := filepath.Join(stateDir, servicesDirName, "svc-strata")
		if err := os.MkdirAll(svcDir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		var alive atomic.Bool
		alive.Store(true)
		exited := make(chan struct{})
		store := NewReceiptStore(ReceiptStoreOptions{
			StateDir: stateDir,
			Ops: proctree.Ops{
				ReadTicks: func(pid int64) (int64, error) {
					if pid == 5151 && alive.Load() {
						return 7777, nil
					}
					return 0, os.ErrNotExist
				},
				ReadGroup: func(pid int64) (int64, error) { return pid, nil },
				Table:     func() ([]proctree.Row, error) { return nil, nil },
			},
			SignalPID: func(pid int64, sig os.Signal) error {
				if pid == 5151 && sig == syscall.SIGTERM {
					mu.Lock()
					order = append(order, "sigterm")
					mu.Unlock()
					alive.Store(false)
					close(exited)
				}
				return nil
			},
		})
		mgr := newServiceManager(stateDir, store, nil)
		ms := &managedService{
			record: ServiceRecord{
				ServiceID:  "svc-strata",
				Status:     "running",
				State:      "running",
				PID:        5151,
				StartTicks: 7777,
				Port:       testServerPort(t, srv.URL),
				Family:     "polystrata",
			},
			receiptPath: filepath.Join(svcDir, receiptFileName),
			exited:      exited,
			settled:     make(chan struct{}),
		}
		rec, err := mgr.stopManagedService(context.Background(), ms, 2*time.Second)
		if err != nil {
			t.Fatalf("stopManagedService: %v", err)
		}
		if rec.Status != "stopped" {
			t.Fatalf("expected stopped status, got %q", rec.Status)
		}
		mu.Lock()
		defer mu.Unlock()
		if gotMethod != http.MethodPost {
			t.Fatalf("expected POST /unload, got %q", gotMethod)
		}
		if !slices.Equal(order, []string{"unload", "sigterm"}) {
			t.Fatalf("expected [unload sigterm], got %v", order)
		}
	})

	t.Run("unload does not follow redirects and skips non-strata or starting", func(t *testing.T) {
		var redirectFollowed atomic.Bool
		var unloadHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/unload":
				unloadHits.Add(1)
				http.Redirect(w, r, "/redirected", http.StatusFound)
			case "/redirected":
				redirectFollowed.Store(true)
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		port := testServerPort(t, srv.URL)
		if unloadStrataService(context.Background(), port) {
			t.Fatal("expected 302 redirect response to return false without following")
		}
		if redirectFollowed.Load() {
			t.Fatal("unloadStrataService must not follow HTTP redirects")
		}
		unloadHits.Store(0)

		for _, tc := range []struct {
			name   string
			family string
			status string
		}{
			{name: "llama-cpp running", family: "llama-cpp", status: "running"},
			{name: "strata starting", family: "strata", status: "starting"},
		} {
			stateDir := t.TempDir()
			svcDir := filepath.Join(stateDir, servicesDirName, "svc-skip")
			if err := os.MkdirAll(svcDir, 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			var alive atomic.Bool
			alive.Store(true)
			exited := make(chan struct{})
			store := NewReceiptStore(ReceiptStoreOptions{
				StateDir: stateDir,
				Ops: proctree.Ops{
					ReadTicks: func(pid int64) (int64, error) {
						if pid == 6161 && alive.Load() {
							return 8888, nil
						}
						return 0, os.ErrNotExist
					},
					ReadGroup: func(pid int64) (int64, error) { return pid, nil },
					Table:     func() ([]proctree.Row, error) { return nil, nil },
				},
				SignalPID: func(pid int64, sig os.Signal) error {
					alive.Store(false)
					close(exited)
					return nil
				},
			})
			mgr := newServiceManager(stateDir, store, nil)
			ms := &managedService{
				record: ServiceRecord{
					ServiceID:  "svc-skip",
					Status:     tc.status,
					State:      tc.status,
					PID:        6161,
					StartTicks: 8888,
					Port:       port,
					Family:     tc.family,
				},
				receiptPath: filepath.Join(svcDir, receiptFileName),
				exited:      exited,
				settled:     make(chan struct{}),
			}
			if _, err := mgr.stopManagedService(context.Background(), ms, time.Second); err != nil {
				t.Fatalf("%s: stopManagedService: %v", tc.name, err)
			}
			if unloadHits.Load() != 0 {
				t.Fatalf("%s: expected 0 /unload requests, got %d", tc.name, unloadHits.Load())
			}
		}
	})
}
