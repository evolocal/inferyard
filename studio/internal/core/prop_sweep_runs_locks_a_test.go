package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"inferyard/internal/engines"
	"inferyard/internal/platforms"

	"pgregory.net/rapid"
)

func propSRLMkdir(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func propSRLWriteJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, path, raw, 0o600)
}

func propSRLMakeValidSweepRecord(id, state string, numItems int) SweepRecord {
	base := StandaloneStartRequest{Model: "qwen3-8b.gguf", Engine: "llama.cpp", ContextSize: 4096}
	items := make([]SweepItem, numItems)
	for i := 0; i < numItems; i++ {
		req := base
		req.ContextSize = int64(4096 * (i + 1))
		items[i] = SweepItem{
			SweepPlanItem: SweepPlanItem{Index: i, Request: req, Status: SweepItemPending},
			Round:         sweepParamRound,
		}
	}
	return SweepRecord{
		SchemaVersion: sweepSchemaVersion,
		ID:            id,
		NodeID:        LocalNodeID,
		State:         state,
		CreatedAt:     "2026-12-06T00:00:00Z",
		UpdatedAt:     "2026-12-06T00:00:01Z",
		Family:        "llama-cpp",
		Base:          base,
		Bundle:        SweepBundle,
		SpeedFloorTPS: SweepDefaultSpeedFloorTPS,
		Hardware: SweepHardware{
			Hardware:   json.RawMessage(`{"platform":"Linux"}`),
			CapturedAt: "2026-12-06T00:00:00Z",
			OS:         "linux",
			Arch:       "amd64",
		},
		Items: items,
	}
}

type propSRLSweepTarget struct {
	online bool
	runErr map[int64]*ApiError
	onStop func()
}

func newPropSRLSweepTarget() *propSRLSweepTarget {
	return &propSRLSweepTarget{online: true, runErr: map[int64]*ApiError{}}
}

func (f *propSRLSweepTarget) Online() bool                                   { return f.online }
func (f *propSRLSweepTarget) PreflightItem(StandaloneStartRequest) *ApiError { return nil }
func (f *propSRLSweepTarget) PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError) {
	return BuildSweepItems("llama-cpp", base, axes, nil)
}
func (f *propSRLSweepTarget) StartService(_ context.Context, _ string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	return EngineState{ServiceID: "svc-sweep", State: "running", ModelName: req.Model, EngineName: req.Engine, Endpoint: "http://127.0.0.1:18080"}, []string{"llama-server"}, nil
}
func (f *propSRLSweepTarget) WaitReady(_ context.Context, serviceID string) (EngineState, *ApiError) {
	return EngineState{ServiceID: serviceID, State: "running", Endpoint: "http://127.0.0.1:18080"}, nil
}
func (f *propSRLSweepTarget) LogTail(string) []string { return []string{"ready"} }
func (f *propSRLSweepTarget) StartRun(_ context.Context, _ string, _ EngineState, req StandaloneStartRequest, bundle, _ string) (string, *ApiError) {
	if err := f.runErr[req.ContextSize]; err != nil {
		return "", err
	}
	return fmt.Sprintf("task-%s-%d", bundle, req.ContextSize), nil
}
func (f *propSRLSweepTarget) RunTask(taskID string) (RunTask, bool) {
	runPath := "/fake/results/" + taskID
	return RunTask{TaskId: taskID, State: "done", RunId: ptr("run-" + taskID), RunPath: &runPath, Exit: &RunExit{ExitCode: 0, Completeness: ptr("complete")}}, true
}
func (f *propSRLSweepTarget) CancelRun(string)                     {}
func (f *propSRLSweepTarget) RunComplete(string) (bool, *ApiError) { return true, nil }
func (f *propSRLSweepTarget) StopService(_ context.Context, _, _ string) *ApiError {
	if f.onStop != nil {
		f.onStop()
	}
	return nil
}
func (f *propSRLSweepTarget) Report(_ context.Context, runPath string) (sweepReport, *ApiError) {
	m := ReportCompareMetrics{
		Rate: ptr(0.9), Passed: ptr(int64(90)), Valid: ptr(int64(100)),
		DecodeTokensPerSecond: ptr(50.0), OutputTokensPerSecond: ptr(50.0),
	}
	return sweepReport{ReportPath: runPath + "/studio.json", Metrics: m, Exclusivity: ExclusivityExclusive}, nil
}

func TestPropShutdownDrainsExecEngineChecksAndVenvUpgrades(t *testing.T) {
	t.Run("begin_exec_drained_and_closed_by_shutdown", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			nWorkers := rapid.IntRange(2, 10).Draw(rt, "nWorkers")
			root := t.TempDir()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s, err := New(ctx, Options{
				SettingsPath:  filepath.Join(root, "settings.json"),
				HostStatePath: filepath.Join(root, "host.json"),
			})
			if err != nil {
				rt.Fatalf("New: %v", err)
			}

			var inFlight atomic.Int32
			enteredCh := make(chan struct{}, nWorkers)
			gate := make(chan struct{})
			var wg sync.WaitGroup
			for i := 0; i < nWorkers; i++ {
				wg.Go(func() {
					if !s.beginExec() {
						return
					}
					inFlight.Add(1)
					enteredCh <- struct{}{}
					defer func() {
						inFlight.Add(-1)
						s.execWG.Done()
					}()
					<-gate
				})
			}

			<-enteredCh
			shutDone := make(chan error, 1)
			go func() {
				shutDone <- s.Shutdown(context.Background())
			}()

			close(gate)
			if err := <-shutDone; err != nil {
				rt.Fatalf("Shutdown error: %v", err)
			}
			if rem := inFlight.Load(); rem != 0 {
				rt.Fatalf("Shutdown returned with %d beginExec workers still active", rem)
			}
			wg.Wait()

			if s.beginExec() {
				s.execWG.Done()
				rt.Fatalf("beginExec succeeded after Shutdown")
			}
		})
	})

	t.Run("verify_engines_and_venv_upgrade_drained_by_shutdown", func(t *testing.T) {
		var inFlightChecks atomic.Int32
		var inFlightUpgrades atomic.Int32
		var checkGate atomic.Pointer[chan struct{}]

		restoreCheck := SetTestCheckEngine(func(ctx context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
			inFlightChecks.Add(1)
			defer inFlightChecks.Add(-1)
			if g := checkGate.Load(); g != nil {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-*g:
				}
			}
			return &engines.CheckExecution{ExitCode: 0}, nil
		})
		defer restoreCheck()

		rapid.Check(t, func(rt *rapid.T) {
			nVerify := rapid.IntRange(1, 3).Draw(rt, "nVerify")
			withUpgrade := rapid.Bool().Draw(rt, "withUpgrade")
			root := t.TempDir()
			ws := filepath.Join(root, "ws")
			engDir := filepath.Join(ws, "engines", "llama-prop")
			venvBin := filepath.Join(ws, "engines", "mlx-venv", "bin")
			propSRLMkdir(t, engDir, venvBin)
			engBin := filepath.Join(engDir, "llama-server")
			pyBin := filepath.Join(venvBin, "python3")
			mustWriteFile(t, engBin, []byte("#!/bin/sh\n"), 0o755)
			mustWriteFile(t, pyBin, []byte("#!/bin/sh\n"), 0o755)

			gate := make(chan struct{})
			checkGate.Store(&gate)
			upgradeEntered := make(chan struct{}, 1)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s, err := New(ctx, Options{
				SettingsPath:  filepath.Join(root, "settings.json"),
				HostStatePath: filepath.Join(root, "host.json"),
				EngineUpdate: EngineUpdateOptions{
					DisableBackgroundCheck: true,
					ExecUpgrade: func(uCtx context.Context, _ string, _ ...string) (CommandOutput, error) {
						inFlightUpgrades.Add(1)
						defer inFlightUpgrades.Add(-1)
						select {
						case upgradeEntered <- struct{}{}:
						default:
						}
						select {
						case <-uCtx.Done():
							return CommandOutput{}, uCtx.Err()
						case <-gate:
							return CommandOutput{ExitCode: 0}, nil
						}
					},
				},
			})
			if err != nil {
				rt.Fatalf("New: %v", err)
			}
			s.mu.Lock()
			s.settings.WorkspaceRoot = ptr(ws)
			s.mu.Unlock()

			if withUpgrade {
				entry := registryEntry{path: pyBin, family: "mlx-lm", engine: EngineAsset{Name: "mlx-test", Family: "mlx-lm", Path: pyBin}}
				info := EngineUpdateInfo{Engine: "mlx-test", Family: "mlx-lm", LatestVersion: "0.99.0"}
				_, _ = s.startVenvEngineUpgrade("mlx-test", entry, info, pyBin, "mlx-lm", "mlx-lm")
			}

			var verifyWG sync.WaitGroup
			for i := 0; i < nVerify; i++ {
				verifyWG.Go(func() { s.VerifyEngines() })
			}
			if withUpgrade {
				<-upgradeEntered
			}
			shutDone := make(chan error, 1)
			go func() {
				shutDone <- s.Shutdown(context.Background())
			}()
			close(gate)
			if err := <-shutDone; err != nil {
				rt.Fatalf("Shutdown failed: %v", err)
			}
			if c := inFlightChecks.Load(); c != 0 {
				rt.Fatalf("Shutdown returned with %d active runEngineCheck goroutines", c)
			}
			if u := inFlightUpgrades.Load(); u != 0 {
				rt.Fatalf("Shutdown returned with %d active runVenvEngineUpgrade goroutines", u)
			}
			verifyWG.Wait()
			s.VerifyEngines()
			s.checkMu.Lock()
			leaked := len(s.checkInflight)
			s.checkMu.Unlock()
			if leaked != 0 {
				rt.Fatalf("s.checkInflight leaked %d entries after Shutdown", leaked)
			}
		})
	})
}

func TestPropLsofExclusivityMatchingAndUnescape(t *testing.T) {
	origList := listProcessTreeTCPSocketsFunc
	origFind := findLoopbackTCPClientOwnersFunc
	origDesc := descendantPIDsFunc
	t.Cleanup(func() {
		listProcessTreeTCPSocketsFunc = origList
		findLoopbackTCPClientOwnersFunc = origFind
		descendantPIDsFunc = origDesc
	})
	descendantPIDsFunc = func(int) []int { return nil }

	rapid.Check(t, func(rt *rapid.T) {
		serverPort := rapid.IntRange(8000, 9000).Draw(rt, "serverPort")
		otherPort := serverPort + rapid.IntRange(1, 100).Draw(rt, "portDelta")
		serverIP := netip.MustParseAddr(rapid.SampledFrom([]string{"127.0.0.1", "::1"}).Draw(rt, "serverHost"))
		lanIP := netip.MustParseAddr(rapid.SampledFrom([]string{"192.168.1.50", "10.0.0.42"}).Draw(rt, "lanPeer"))
		hasLANPeer := rapid.Bool().Draw(rt, "hasLANPeer")
		numExternal := rapid.IntRange(0, 40).Draw(rt, "numExternal")

		selfPID := os.Getpid()
		serverPID := 100
		if serverPID == selfPID {
			serverPID = 101
		}

		serverSocks := []platforms.TCPSocket{
			{PID: serverPID, State: platforms.TCPSocketListen, LocalIP: serverIP, LocalPort: serverPort},
			{PID: serverPID, State: platforms.TCPSocketEstablished, LocalIP: serverIP, LocalPort: serverPort, RemoteIP: serverIP, RemotePort: 50001},
			{PID: serverPID, State: platforms.TCPSocketEstablished, LocalIP: serverIP, LocalPort: serverPort, RemoteIP: netip.MustParseAddr("0.0.0.0"), RemotePort: 50004},
			{PID: serverPID, State: platforms.TCPSocketEstablished, LocalIP: serverIP, LocalPort: otherPort, RemoteIP: lanIP, RemotePort: 51000},
		}
		if hasLANPeer {
			serverSocks = append(serverSocks, platforms.TCPSocket{
				PID: serverPID, State: platforms.TCPSocketEstablished,
				LocalIP: serverIP, LocalPort: serverPort, RemoteIP: lanIP, RemotePort: 55000,
			})
		}

		ownersByPort := map[int]platforms.LoopbackClientOwner{}
		for i := 0; i < numExternal; i++ {
			clientPort := 40000 + i
			pid := 300 + i
			if pid == selfPID || pid == serverPID {
				pid += 1000
			}
			serverSocks = append(serverSocks, platforms.TCPSocket{
				PID: serverPID, State: platforms.TCPSocketEstablished,
				LocalIP: serverIP, LocalPort: serverPort, RemoteIP: serverIP, RemotePort: clientPort,
			})
			ownersByPort[clientPort] = platforms.LoopbackClientOwner{
				PID: pid, Command: fmt.Sprintf("client %d", i),
				LocalIP: serverIP, LocalPort: clientPort, RemoteIP: serverIP, RemotePort: serverPort,
			}
		}

		selfSocks := []platforms.TCPSocket{
			{PID: selfPID, State: platforms.TCPSocketEstablished, LocalIP: serverIP, LocalPort: 50001, RemoteIP: serverIP, RemotePort: serverPort},
		}

		listProcessTreeTCPSocketsFunc = func(pids []int) ([]platforms.TCPSocket, error) {
			var out []platforms.TCPSocket
			for _, pid := range pids {
				if pid == serverPID {
					out = append(out, serverSocks...)
				}
				if pid == selfPID {
					out = append(out, selfSocks...)
				}
			}
			return out, nil
		}
		findLoopbackTCPClientOwnersFunc = func(targetPort int, localPorts map[int]bool, exclude map[int]bool) ([]platforms.LoopbackClientOwner, bool) {
			if targetPort != serverPort {
				return nil, true
			}
			var out []platforms.LoopbackClientOwner
			for lp := range localPorts {
				if o, ok := ownersByPort[lp]; ok && !exclude[o.PID] {
					out = append(out, o)
				}
			}
			return out, true
		}

		probe, resolved, _ := probeServerPortNative(serverPort, []int{serverPID})
		if !resolved {
			rt.Fatalf("probeServerPortNative returned resolved=false")
		}
		wantExt := hasLANPeer || numExternal > 0
		if wantExt {
			if probe.Status != ExclusivityExternal {
				rt.Fatalf("probe.Status = %q, want external (hasLAN=%v numExt=%d)", probe.Status, hasLANPeer, numExternal)
			}
		} else if probe.Status != ExclusivityExclusive {
			rt.Fatalf("probe.Status = %q, want exclusive", probe.Status)
		}
		if len(probe.Connections) > maxExclusivityDetailConns {
			rt.Fatalf("details len %d > %d", len(probe.Connections), maxExclusivityDetailConns)
		}
		seenClient := map[string]bool{}
		for _, c := range probe.Clients {
			if seenClient[c] {
				rt.Fatalf("duplicate client entry %q", c)
			}
			seenClient[c] = true
			if !hasLANPeer && strings.HasPrefix(c, "LAN (") {
				rt.Fatalf("loopback/unspecified peer produced false-positive LAN entry %q", c)
			}
		}
		seenExcluded := false
		for _, d := range probe.Connections {
			if d.Excluded {
				seenExcluded = true
			} else if seenExcluded {
				rt.Fatalf("excluded LAN detail preceded unexcluded client detail in %+v", probe.Connections)
			}
		}
	})
}

func TestPropNodeManagerCloseDrainsAndRejectsBackground(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 12).Draw(rt, "n")
		hub := newFakeRemoteHub()
		nm := &NodeManager{
			service:  &Service{Bus: NewEventBus()},
			hub:      hub,
			records:  map[string]NodeRecord{},
			runtimes: map[string]*RemoteNodeRuntime{},
			done:     make(chan struct{}),
		}

		var inFlight atomic.Int32
		enteredCh := make(chan struct{}, n)
		gate := make(chan struct{})
		var spawnWG sync.WaitGroup
		for i := 0; i < n; i++ {
			spawnWG.Go(func() {
				nm.goBackground(func() {
					inFlight.Add(1)
					enteredCh <- struct{}{}
					defer inFlight.Add(-1)
					<-gate
				})
			})
		}

		<-enteredCh
		closeDone := make(chan struct{})
		go func() {
			defer close(closeDone)
			var cwg sync.WaitGroup
			for i := 0; i < 3; i++ {
				cwg.Go(func() { nm.close() })
			}
			cwg.Wait()
		}()

		close(gate)
		<-closeDone
		if rem := inFlight.Load(); rem != 0 {
			rt.Fatalf("NodeManager.close returned with %d background goroutines still running", rem)
		}
		spawnWG.Wait()

		var postCloseRan atomic.Bool
		nm.goBackground(func() { postCloseRan.Store(true) })
		nm.bg.Wait()
		if postCloseRan.Load() {
			rt.Fatalf("goBackground executed callback after NodeManager.close()")
		}
	})
}
