package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/engines"
	iyruntime "inferyard/internal/runtime"
	"inferyard/internal/supervisor"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/localnode"

	"pgregory.net/rapid"
)

func makeValidSweepRecord(id, state string, numItems int) SweepRecord {
	base := StandaloneStartRequest{
		Model:       "qwen3-8b.gguf",
		Engine:      "llama.cpp",
		ContextSize: 4096,
	}
	items := make([]SweepItem, numItems)
	for i := 0; i < numItems; i++ {
		req := base
		req.ContextSize = int64(4096 * (i + 1))
		items[i] = SweepItem{
			SweepPlanItem: SweepPlanItem{
				Index:   i,
				Request: req,
				Status:  SweepItemPending,
			},
			Round: sweepParamRound,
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

// TestPropContextSpeedExecutionPhasePreservation covers INF-696-studio-core-05.
func TestPropContextSpeedExecutionPhasePreservation(t *testing.T) {
	execPhases := []string{"preparing", "binding", "planning", "measuring", "reading"}
	nonExecStages := []string{"queued", "idle", "", "done", "failed", "cancelled"}

	t.Run("is_speed_execution_phase", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			stage := rapid.SampledFrom(append(slices.Clone(execPhases), nonExecStages...)).Draw(rt, "stage")
			want := slices.Contains(execPhases, stage)
			if got := isSpeedExecutionPhase(stage); got != want {
				rt.Fatalf("isSpeedExecutionPhase(%q) = %v, want %v", stage, got, want)
			}
		})
	})

	t.Run("execute_context_speed_stage_transition", func(t *testing.T) {
		s, ws, results := newNoCLISpeedService(t)
		stageBatch := filepath.Join(t.TempDir(), "stage-batch")
		planSHA, trialIDs := writeSyntheticSpeedBatch(t, stageBatch, 2)
		planRaw, err := os.ReadFile(filepath.Join(stageBatch, "frozen-plan", "plan.json"))
		must(t, err)

		outcomes := []string{"done", "failed_measuring", "cancelled_measuring", "failed_reading"}
		rapid.Check(t, func(rt *rapid.T) {
			outcome := rapid.SampledFrom(outcomes).Draw(rt, "outcome")
			initStage := rapid.SampledFrom(append(slices.Clone(execPhases), nonExecStages...)).Draw(rt, "initStage")
			taskID := "cs-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "tid")
			opsDir := filepath.Join(ws, "context-speed-operations", taskID)
			batchDir := filepath.Join(results, "context-speed-"+taskID)
			recordRoot := filepath.Join(ws, "logs", "context-speed-tasks")
			planPath := filepath.Join(opsDir, "plans", "selected", "plan.json")
			mustWriteFile(t, planPath, planRaw, 0o600)
			mustMkdir(t, filepath.Join(opsDir, "candidates", "selected"), filepath.Join(opsDir, "bound", "selected"))

			restore := SetTestExecuteBatchRun(func(_ context.Context, opts iyruntime.BatchRunOptions) iyruntime.RunResult {
				switch outcome {
				case "done":
					return iyruntime.RunResult{ExitCode: 0, Status: "finished", Completeness: "complete"}
				case "cancelled_measuring":
					return iyruntime.RunResult{ExitCode: inferyard.ExitCancelled, Status: "cancelled"}
				case "failed_reading":
					mustWriteFile(t, filepath.Join(opts.OutputRoot, "batch.json"), []byte("{corrupt"), 0o600)
					return iyruntime.RunResult{ExitCode: 0, Status: "finished", Completeness: "complete"}
				default:
					return iyruntime.RunResult{ExitCode: 4, Status: "error", Completeness: "incomplete"}
				}
			})
			defer restore()

			entry := &runEntry{
				Task: RunTask{
					TaskId: taskID, Kind: "context_speed", State: "starting", CreatedAt: now(),
					ContextSpeed: &ContextSpeedTask{
						Model: "m", Engine: "e", Context: 65536, Stage: initStage,
						Operations: opsDir,
						Plan:       &SpeedPlanRef{Path: planPath, SHA256: planSHA, TrialIDs: trialIDs, MaxWallSeconds: 60},
						Batch:      &SpeedBatchRef{Path: batchDir},
					},
				},
				root: batchDir, recordRoot: recordRoot,
			}
			s.mu.Lock()
			s.runs = append(s.runs, entry)
			s.mu.Unlock()

			s.executeContextSpeed(entry)

			switch outcome {
			case "done":
				if entry.Task.State != "done" || entry.Task.ContextSpeed.Stage != "done" {
					rt.Fatalf("done outcome: state=%q stage=%q", entry.Task.State, entry.Task.ContextSpeed.Stage)
				}
			case "failed_measuring":
				if entry.Task.State != "failed" || entry.Task.ContextSpeed.Stage != "measuring" {
					rt.Fatalf("failed_measuring: state=%q stage=%q, want failed/measuring", entry.Task.State, entry.Task.ContextSpeed.Stage)
				}
			case "cancelled_measuring":
				if entry.Task.State != "cancelled" || entry.Task.ContextSpeed.Stage != "measuring" {
					rt.Fatalf("cancelled_measuring: state=%q stage=%q, want cancelled/measuring", entry.Task.State, entry.Task.ContextSpeed.Stage)
				}
			case "failed_reading":
				if entry.Task.State != "failed" || entry.Task.ContextSpeed.Stage != "reading" {
					rt.Fatalf("failed_reading: state=%q stage=%q, want failed/reading", entry.Task.State, entry.Task.ContextSpeed.Stage)
				}
			}
		})
	})
}

// TestPropMergeLocalOwnedServicesFallback covers INF-696-studio-core-12.
func TestPropMergeLocalOwnedServicesFallback(t *testing.T) {
	states := []string{
		localnode.ServiceStateRunning,
		localnode.ServiceStateStarting,
		localnode.ServiceStateStopped,
		localnode.ServiceStateExited,
	}

	rapid.Check(t, func(rt *rapid.T) {
		nExist := rapid.IntRange(0, 6).Draw(rt, "nExist")
		nOwned := rapid.IntRange(0, 6).Draw(rt, "nOwned")

		existByID := map[string]EngineState{}
		existing := make([]EngineState, 0, nExist)
		for i := 0; i < nExist; i++ {
			id := fmt.Sprintf("svc-%d", i)
			es := EngineState{
				ServiceID:   id,
				State:       "running",
				Endpoint:    rapid.SampledFrom([]string{"", fmt.Sprintf("http://127.0.0.1:%d", 8000+i)}).Draw(rt, fmt.Sprintf("ep_%d", i)),
				Port:        rapid.SampledFrom([]int{0, 8000 + i}).Draw(rt, fmt.Sprintf("port_%d", i)),
				Model:       rapid.SampledFrom([]string{"", fmt.Sprintf("/models/m%d.gguf", i)}).Draw(rt, fmt.Sprintf("mod_%d", i)),
				ServedModel: rapid.SampledFrom([]string{"", fmt.Sprintf("served-%d", i)}).Draw(rt, fmt.Sprintf("served_%d", i)),
			}
			existing = append(existing, es)
			existByID[id] = es
		}

		owned := make([]localnode.ServiceRecord, 0, nOwned)
		usedOwnedID := map[string]bool{}
		for i := 0; i < nOwned; i++ {
			id := fmt.Sprintf("svc-%d", rapid.IntRange(0, 7).Draw(rt, fmt.Sprintf("oid_%d", i)))
			if usedOwnedID[id] {
				continue
			}
			usedOwnedID[id] = true
			owned = append(owned, localnode.ServiceRecord{
				ServiceID: id,
				State:     rapid.SampledFrom(states).Draw(rt, fmt.Sprintf("ost_%d", i)),
				PID:       int64(1000 + i),
				Cmd:       "/usr/bin/llama-server",
			})
		}

		merged := mergeLocalOwnedServices(existing, owned)

		// Verify no duplicate ServiceIDs.
		seen := map[string]bool{}
		mergedByID := map[string]EngineState{}
		for _, svc := range merged {
			if seen[svc.ServiceID] {
				rt.Fatalf("duplicate ServiceID %q in merged services", svc.ServiceID)
			}
			seen[svc.ServiceID] = true
			mergedByID[svc.ServiceID] = svc
		}

		// Every active owned service matching an existing entry preserves rich metadata fallback.
		for _, rec := range owned {
			isActive := rec.State == localnode.ServiceStateRunning || rec.State == localnode.ServiceStateStarting
			got, ok := mergedByID[rec.ServiceID]
			if !isActive {
				// Inactive owned record must NOT clobber existing or inject new entry.
				if prev, hadPrev := existByID[rec.ServiceID]; hadPrev && (!ok || !reflect.DeepEqual(got, prev)) {
					rt.Fatalf("inactive owned record %q disturbed existing service", rec.ServiceID)
				}
				continue
			}
			if !ok {
				rt.Fatalf("active owned service %q missing from merged result", rec.ServiceID)
			}
			if prev, hadPrev := existByID[rec.ServiceID]; hadPrev {
				if got.Endpoint != prev.Endpoint || got.Port != prev.Port || got.Model != prev.Model || got.ServedModel != prev.ServedModel {
					rt.Fatalf("active owned service %q dropped metadata fallback: got=%+v prev=%+v", rec.ServiceID, got, prev)
				}
			}
		}

		// All non-overlapping existing services are preserved verbatim.
		for id, prev := range existByID {
			if _, ok := mergedByID[id]; !ok {
				rt.Fatalf("existing service %q dropped during merge", id)
			}
			_ = prev
		}
	})
}

// TestPropShutdownDrainsExecEngineChecksAndVenvUpgrades covers INF-SBE-6874bf0d-01 and INF-SBE-352c8531-01.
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

			// Wait until at least one worker is inside beginExec, then start Shutdown concurrently.
			<-enteredCh
			shutDone := make(chan error, 1)
			go func() {
				shutDone <- s.Shutdown(context.Background())
			}()

			// Release workers cleanly so execWG.Wait() drains them deterministically (no wall-clock sleep).
			close(gate)
			if err := <-shutDone; err != nil {
				rt.Fatalf("Shutdown error: %v", err)
			}
			// Upon Shutdown return, EVERY accepted beginExec MUST have completed!
			if rem := inFlight.Load(); rem != 0 {
				rt.Fatalf("Shutdown returned with %d beginExec workers still active", rem)
			}
			wg.Wait()

			// Post-Shutdown beginExec MUST return false.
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

		origFindUV := managedEngineFindUV
		managedEngineFindUV = func(context.Context, string) (string, bool) { return "/bin/uv", false }
		defer func() { managedEngineFindUV = origFindUV }()

		rapid.Check(t, func(rt *rapid.T) {
			nVerify := rapid.IntRange(1, 3).Draw(rt, "nVerify")
			withUpgrade := rapid.Bool().Draw(rt, "withUpgrade")
			root := t.TempDir()
			ws := filepath.Join(root, "ws")
			engDir := filepath.Join(ws, "engines", "llama-prop")
			venvBin := filepath.Join(ws, "engines", "mlx-venv", "bin")
			mustMkdir(t, engDir, venvBin)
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
			s.execMu.Lock()
			s.registryRootsFn = func(w string) []string { return []string{filepath.Join(w, "engines")} }
			s.execMu.Unlock()

			if withUpgrade {
				entry := registryEntry{path: pyBin, family: "mlx-lm", engine: EngineAsset{Name: "mlx-test", Family: "mlx-lm", Path: pyBin}}
				info := EngineUpdateInfo{Engine: "mlx-test", Family: "mlx-lm", LatestVersion: "0.99.0"}
				_, _ = s.startVenvEngineUpgradeWithDisplayName("mlx-test", entry, info, pyBin, "mlx-lm", "mlx-lm")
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
			// Calling VerifyEngines after Shutdown MUST neither panic nor leak s.checkInflight.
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

// TestPropLsofExclusivityMatchingAndUnescape covers INF-SBE-79110433-01.
func TestPropLsofExclusivityMatchingAndUnescape(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		serverPort := rapid.IntRange(8000, 9000).Draw(rt, "serverPort")
		otherPort := serverPort + rapid.IntRange(1, 100).Draw(rt, "portDelta")
		serverHost := rapid.SampledFrom([]string{"127.0.0.1", "::1", "192.168.1.10"}).Draw(rt, "serverHost")
		lanPeer := rapid.SampledFrom([]string{"192.168.1.50", "10.0.0.42"}).Draw(rt, "lanPeer")
		hasLANPeer := rapid.Bool().Draw(rt, "hasLANPeer")
		numExternal := rapid.IntRange(0, 40).Draw(rt, "numExternal")

		formatHP := func(h string, p int) string {
			if strings.Contains(h, ":") {
				return fmt.Sprintf("[%s]:%d", h, p)
			}
			return fmt.Sprintf("%s:%d", h, p)
		}

		var buf strings.Builder
		// Excluded server PID 100 listening/established on serverHost:serverPort.
		fmt.Fprintf(&buf, "p100\ncllama-server\n")
		// Loopback/unspecified remote peer on server socket -> MUST NOT trigger LAN (...).
		safePeer := rapid.SampledFrom([]string{"127.0.0.1:50001", "[::1]:50002", "localhost:50003", "0.0.0.0:50004", "*:50005"}).Draw(rt, "safePeer")
		fmt.Fprintf(&buf, "n%s->%s\n", formatHP(serverHost, serverPort), safePeer)
		if hasLANPeer {
			fmt.Fprintf(&buf, "n%s->%s\n", formatHP(serverHost, serverPort), formatHP(lanPeer, 55000))
		}

		// Non-excluded socket where localPort == serverPort but remotePort != serverPort -> MUST NOT trigger!
		fmt.Fprintf(&buf, "p200\ncunrelated-local\nn%s->%s\n", formatHP(serverHost, serverPort), formatHP("10.0.0.99", otherPort))
		// Non-excluded socket connecting to wrong host on serverPort -> MUST NOT trigger!
		fmt.Fprintf(&buf, "p201\ncunrelated-host\nn10.0.0.5:41000->10.0.0.88:%d\n", serverPort)

		// Genuine external clients connecting to serverHost:serverPort.
		for i := 0; i < numExternal; i++ {
			pid := 300 + i
			fmt.Fprintf(&buf, "p%d\ncclient\\x20%d\nn%s->%s\n", pid, i, formatHP(serverHost, 40000+i), formatHP(serverHost, serverPort))
		}

		sockets := parseLsofEstablishedSockets([]byte(buf.String()))
		exclude := map[int]bool{100: true}
		serverPIDs := map[int]bool{100: true}
		clients, details, hasUnexcluded := classifyLsofEstablished(sockets, serverPort, exclude, serverPIDs)

		if len(details) > maxExclusivityDetailConns {
			rt.Fatalf("details len %d > %d", len(details), maxExclusivityDetailConns)
		}
		if hasUnexcluded != (numExternal > 0) {
			rt.Fatalf("hasUnexcluded = %v, want %v", hasUnexcluded, numExternal > 0)
		}
		// Unrelated PIDs 200 and 201 MUST NEVER appear in clients or details.
		for _, c := range clients {
			if strings.Contains(c, "200") || strings.Contains(c, "201") {
				rt.Fatalf("unrelated socket produced false-positive client %q", c)
			}
			if !hasLANPeer && strings.HasPrefix(c, "LAN (") {
				rt.Fatalf("loopback/unspecified peer produced false-positive LAN entry %q", c)
			}
		}
		// Verify trigger details precede context details (once an excluded non-LAN context entry appears, no unexcluded entry follows).
		seenContext := false
		for _, d := range details {
			isTrigger := !d.Excluded
			if d.Excluded {
				_, isLAN := nonLoopbackRemoteHost(d.Address)
				isTrigger = isLAN
			}
			if !isTrigger {
				seenContext = true
			} else if seenContext {
				rt.Fatalf("context detail preceded trigger detail in %+v", details)
			}
		}
		// Client names are unique.
		seenClient := map[string]bool{}
		for _, c := range clients {
			if seenClient[c] {
				rt.Fatalf("duplicate client entry %q", c)
			}
			seenClient[c] = true
		}

		// nonLoopbackRemoteHost rejects loopback/unspecified hosts.
		for _, benign := range []string{"127.0.0.1:80->127.0.0.1:90", "127.0.0.1:80->[::1]:90", "127.0.0.1:80->localhost:90", "127.0.0.1:80->0.0.0.0:90", "127.0.0.1:80->*:90"} {
			if h, ok := nonLoopbackRemoteHost(benign); ok {
				rt.Fatalf("nonLoopbackRemoteHost(%q) = (%q, true), want false", benign, h)
			}
		}

		// unescapeLsofField decodes valid \xHH and never panics on truncated/malformed escapes.
		malformed := rapid.SampledFrom([]string{`\x`, `\x2`, `\xZZ`, `abc\x20def`, `a\x0`, `foo\x41\x42bar`, `\x` + "g1"}).Draw(rt, "esc")
		out := unescapeLsofField(malformed)
		if malformed == `abc\x20def` && out != "abc def" {
			rt.Fatalf("unescapeLsofField(%q) = %q, want %q", malformed, out, "abc def")
		}
		if malformed == `foo\x41\x42bar` && out != "fooABbar" {
			rt.Fatalf("unescapeLsofField(%q) = %q, want %q", malformed, out, "fooABbar")
		}
	})
}

// TestPropExclusivityEvidencePortBindingAndStoreRoundtrip covers INF-SBE-79110433-02.
func TestPropExclusivityEvidencePortBindingAndStoreRoundtrip(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	mustMkdir(t, ws)
	s := newRestartableTestService(t, filepath.Join(base, "settings.json"), filepath.Join(base, "host.json"), ws)

	rapid.Check(t, func(rt *rapid.T) {
		inPort := rapid.SampledFrom([]int{0, 8080, 9090}).Draw(rt, "inPort")
		fbPort := rapid.SampledFrom([]int{0, 8080, 9999}).Draw(rt, "fbPort")
		fbPIDs := rapid.SliceOfN(rapid.IntRange(-5, 500), 0, 8).Draw(rt, "fbPIDs")

		in := &ExclusivityEvidence{
			Source:  "probe",
			Port:    inPort,
			Clients: []string{"curl (PID 42)"},
		}
		got := buildInitialExclusivityEvidence(in, fbPort, fbPIDs)
		if got.Source != "initial" {
			rt.Fatalf("Source = %q, want initial", got.Source)
		}
		portMismatch := inPort > 0 && fbPort > 0 && inPort != fbPort
		if portMismatch {
			if len(got.Clients) != 0 {
				rt.Fatalf("port mismatch (%d vs %d) failed to discard stale Clients: %v", inPort, fbPort, got.Clients)
			}
			if got.Port != fbPort {
				rt.Fatalf("port mismatch got.Port = %d, want %d", got.Port, fbPort)
			}
		}
		// ExcludePIDs is sorted, deduplicated, strictly positive, and includes SelfPID.
		if !slices.Contains(got.ExcludePIDs, got.SelfPID) {
			rt.Fatalf("ExcludePIDs %v missing SelfPID %d", got.ExcludePIDs, got.SelfPID)
		}
		for i, pid := range got.ExcludePIDs {
			if pid <= 0 {
				rt.Fatalf("non-positive PID %d in ExcludePIDs", pid)
			}
			if i > 0 && got.ExcludePIDs[i-1] >= pid {
				rt.Fatalf("ExcludePIDs not strictly sorted/unique: %v", got.ExcludePIDs)
			}
		}

		// Store roundtrip & erasure on overwrite.
		runID := "run-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "runID")
		ev := &ExclusivityEvidence{
			DetectedAt:  "2026-12-13T00:00:00Z",
			Source:      "probe",
			Port:        8080,
			SelfPID:     123,
			ExcludePIDs: []int{123, 456},
			Clients:     []string{"browser (PID 999)"},
			Connections: []ExternalConnDetail{{PID: 999, Command: "browser", Address: "127.0.0.1:50000->127.0.0.1:8080"}},
		}
		s.recordRunExclusivityWithEvidence(runID, ExclusivityExternal, ev)
		st1 := s.loadExclusivityStore()
		if st1.Runs[runID] != ExclusivityExternal {
			rt.Fatalf("stored status = %q, want external", st1.Runs[runID])
		}
		gotEv, hasEv := st1.Details[runID]
		if !hasEv || !reflect.DeepEqual(gotEv, *ev) {
			rt.Fatalf("roundtrip Details mismatch:\ngot=%+v\nwant=%+v", gotEv, *ev)
		}

		// Overwriting with Exclusive or Unknown MUST clear stale Details!
		nextStatus := rapid.SampledFrom([]string{ExclusivityExclusive, ExclusivityUnknown}).Draw(rt, "nextStatus")
		s.recordRunExclusivityWithEvidence(runID, nextStatus, ev)
		st2 := s.loadExclusivityStore()
		if st2.Runs[runID] != nextStatus {
			rt.Fatalf("updated status = %q, want %q", st2.Runs[runID], nextStatus)
		}
		if _, stillHas := st2.Details[runID]; stillHas {
			rt.Fatalf("stale Details not cleared when overwritten with %q", nextStatus)
		}
	})
}

// TestPropServiceDiscoveryExcludesMagpieVariants covers INF-SBE-f68fc4aa-01.
func TestPropServiceDiscoveryExcludesMagpieVariants(t *testing.T) {
	excludedNames := []string{
		"magpie", "Magpie", "MAGPIE", "  magpie  ", "magpie.exe", "Magpie.EXE",
		"magpie-bun", "MAGPIE-helper.exe", "magpie_worker", "Magpie Helper", " magpie helper.exe ",
	}
	keptNames := []string{
		"magpieserver", "magpie2", "mymagpie", "llama-server", "llama-server.exe", "ollama", "vllm", "",
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 15).Draw(rt, "n")
		allExcluded := rapid.Bool().Draw(rt, "allExcluded")
		input := make([]inferyard.DiscoveredService, n)
		var wantKept []inferyard.DiscoveredService

		for i := 0; i < n; i++ {
			var procName string
			isExcl := allExcluded || rapid.Bool().Draw(rt, fmt.Sprintf("excl_%d", i))
			if isExcl {
				procName = rapid.SampledFrom(excludedNames).Draw(rt, fmt.Sprintf("ename_%d", i))
			} else {
				procName = rapid.SampledFrom(keptNames).Draw(rt, fmt.Sprintf("kname_%d", i))
			}
			if isExcludedLocalServiceName(procName) != isExcl {
				rt.Fatalf("isExcludedLocalServiceName(%q) = %v, want %v", procName, isExcludedLocalServiceName(procName), isExcl)
			}
			svc := inferyard.DiscoveredService{PID: int64(100 + i), ProcessName: procName}
			input[i] = svc
			if !isExcl {
				wantKept = append(wantKept, svc)
			}
		}

		once := filterExcludedDiscoveredServices(input)
		twice := filterExcludedDiscoveredServices(once)
		if !reflect.DeepEqual(once, twice) {
			rt.Fatalf("filterExcludedDiscoveredServices is not idempotent")
		}
		if allExcluded {
			if once == nil || len(once) != 0 {
				rt.Fatalf("all-excluded non-empty input returned %#v, want non-nil empty slice", once)
			}
			return
		}
		if len(once) != len(wantKept) {
			rt.Fatalf("kept len = %d, want %d", len(once), len(wantKept))
		}
		for i := range wantKept {
			if !reflect.DeepEqual(once[i], wantKept[i]) {
				rt.Fatalf("order/entry mismatch at %d: got %+v want %+v", i, once[i], wantKept[i])
			}
		}
	})
}

// TestPropSweepFileIOAtomicityAndLoadInterleaved covers INF-SBE-adf27e8c-01 and INF-SBE-a1dad1b1-01.
func TestPropSweepFileIOAtomicityAndLoadInterleaved(t *testing.T) {
	t.Parallel()
	t.Run("concurrent_write_read_atomicity", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			ws := t.TempDir()
			s := &Service{Bus: NewEventBus(), settings: UserSettings{WorkspaceRoot: ptr(ws)}}
			defer s.closeWorkspaceDB()
			sweepID := "sweep-io-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "sid")
			dir := filepath.Join(ws, "sweeps", sweepID)
			path := filepath.Join(dir, "sweep.json")
			nWrites := rapid.IntRange(2, 5).Draw(rt, "nWrites")

			var stopReaders atomic.Bool
			errCh := make(chan string, 16)
			var readerWG sync.WaitGroup
			for r := 0; r < 2; r++ {
				readerWG.Go(func() {
					for !stopReaders.Load() {
						rec, apiErr := s.readSweepRecord(path, sweepID)
						if apiErr != nil {
							if apiErr.Code == "not_found" {
								continue
							}
							errCh <- fmt.Sprintf("concurrent readSweepRecord failed: %+v", apiErr)
							return
						}
						if rec.ID != sweepID || len(rec.Items) == 0 {
							errCh <- fmt.Sprintf("torn sweep record read: %+v", rec)
							return
						}
					}
				})
			}

			var finalRec SweepRecord
			for w := 1; w <= nWrites; w++ {
				rec := makeValidSweepRecord(sweepID, SweepStateRunning, w)
				raw, err := json.Marshal(rec)
				if err != nil {
					rt.Fatalf("marshal sweep: %v", err)
				}
				if apiErr := s.writeSweepFile(dir, path, raw); apiErr != nil {
					rt.Fatalf("writeSweepFile %d: %+v", w, apiErr)
				}
				finalRec = rec
			}
			stopReaders.Store(true)
			readerWG.Wait()
			close(errCh)
			for msg := range errCh {
				rt.Fatal(msg)
			}

			gotFinal, apiErr := s.readSweepRecord(path, sweepID)
			if apiErr != nil || len(gotFinal.Items) != len(finalRec.Items) {
				rt.Fatalf("final readSweepRecord = (%d items, %+v), want %d items", len(gotFinal.Items), apiErr, len(finalRec.Items))
			}
		})
	})

	t.Run("load_sweep_interleaved_never_downgrades_just_completed", func(t *testing.T) {
		terminals := []string{SweepStateCompleted, SweepStateCancelled, SweepStateInterrupted}
		rapid.Check(t, func(rt *rapid.T) {
			ws := t.TempDir()
			s := &Service{Bus: NewEventBus(), settings: UserSettings{WorkspaceRoot: ptr(ws)}}
			defer s.closeWorkspaceDB()
			sweepID := "sweep-race-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "sid")
			dir := filepath.Join(ws, "sweeps", sweepID)
			path := filepath.Join(dir, "sweep.json")
			mustMkdir(t, dir)

			wasActive := rapid.Bool().Draw(rt, "wasActive")
			termState := rapid.SampledFrom(terminals).Draw(rt, "termState")
			useAtPath := rapid.Bool().Draw(rt, "useAtPath")

			// Initial on-disk state is SweepStateRunning.
			runningRec := makeValidSweepRecord(sweepID, SweepStateRunning, 2)
			rawRunning, _ := json.Marshal(runningRec)
			if apiErr := s.writeSweepFile(dir, path, rawRunning); apiErr != nil {
				rt.Fatalf("write initial running sweep: %+v", apiErr)
			}
			if wasActive {
				s.mu.Lock()
				s.activeSweep = sweepID
				s.mu.Unlock()
			}

			interleave := func() {
				if wasActive {
					// Simulate runner persisting terminal state and releasing lock mid-load!
					doneRec := makeValidSweepRecord(sweepID, termState, 2)
					rawDone, _ := json.Marshal(doneRec)
					_ = s.writeSweepFile(dir, path, rawDone)
					s.mu.Lock()
					s.activeSweep = ""
					s.mu.Unlock()
				}
			}

			var got SweepRecord
			var apiErr *ApiError
			if useAtPath {
				got, apiErr = s.loadSweepAtPath(path, sweepID, false, interleave)
			} else {
				got, apiErr = s.loadSweepInterleaved(sweepID, false, interleave)
			}
			if apiErr != nil {
				rt.Fatalf("loadSweep failed: %+v", apiErr)
			}
			if wasActive {
				if got.State != termState {
					rt.Fatalf("wasActive=true downgraded terminal %q to %q", termState, got.State)
				}
			} else if got.State != SweepStateInterrupted {
				rt.Fatalf("wasActive=false running sweep on disk got state=%q, want interrupted", got.State)
			}
		})
	})
}

// TestPropRemoteDeviceSnapshotMonotonicSequence covers INF-SBE-a068a165-01.
func TestPropRemoteDeviceSnapshotMonotonicSequence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 8).Draw(rt, "n")
		nodeID := "node-dev"
		nodeRT := &RemoteNodeRuntime{NodeID: nodeID, Online: true}
		nm := &NodeManager{
			service:  &Service{Bus: NewEventBus()},
			records:  map[string]NodeRecord{nodeID: {NodeID: nodeID, Hostname: "h", Transport: NodeTransportMTLS}},
			runtimes: map[string]*RemoteNodeRuntime{nodeID: nodeRT},
		}

		// Build sequences 1..N plus push event seq=0, all sharing identical coarse timestamp.
		seqs := make([]uint64, n)
		for i := 0; i < n; i++ {
			seqs[i] = uint64(i + 1)
		}
		perm := rapid.Permutation(seqs).Draw(rt, "completionOrder")
		coarseTS := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

		var highWater uint64
		var expectedSnap string
		for _, seq := range perm {
			snapStr := fmt.Sprintf(`{"seq":%d}`, seq)
			if err := nm.cacheNodeDevice(nodeID, json.RawMessage(snapStr), coarseTS, seq); err != nil {
				rt.Fatalf("cacheNodeDevice seq=%d: %+v", seq, err)
			}
			if seq > highWater {
				highWater = seq
				expectedSnap = snapStr
			}
			nodeRT.mu.Lock()
			gotSeq := nodeRT.appliedDeviceSeq
			gotSnap := string(nodeRT.DeviceSnapshot.Snapshot)
			nodeRT.mu.Unlock()
			if gotSeq != highWater {
				rt.Fatalf("appliedDeviceSeq = %d, want monotonic highWater %d", gotSeq, highWater)
			}
			if gotSnap != expectedSnap {
				rt.Fatalf("stale seq=%d overwrote snapshot: got %s want %s", seq, gotSnap, expectedSnap)
			}
		}

		// Push event with seq=0 and equal timestamp updates snapshot without lowering appliedDeviceSeq.
		pushSnap := `{"seq":0,"push":true}`
		if err := nm.cacheNodeDevice(nodeID, json.RawMessage(pushSnap), coarseTS, 0); err != nil {
			rt.Fatalf("cacheNodeDevice push: %+v", err)
		}
		nodeRT.mu.Lock()
		afterPushSeq := nodeRT.appliedDeviceSeq
		nodeRT.mu.Unlock()
		if afterPushSeq != highWater {
			rt.Fatalf("push event regressed appliedDeviceSeq from %d to %d", highWater, afterPushSeq)
		}
	})
}

// TestPropContinueSweepRejectionGuards covers INF-SBE-915ba42d-04.
func TestPropContinueSweepRejectionGuards(t *testing.T) {
	t.Parallel()
	states := []string{SweepStateInterrupted, SweepStateRunning, SweepStateCompleted, SweepStateCancelled}

	rapid.Check(t, func(rt *rapid.T) {
		ws := t.TempDir()
		s := &Service{
			ctx:         context.Background(),
			Bus:         NewEventBus(),
			settings:    UserSettings{WorkspaceRoot: ptr(ws)},
			sweepTarget: newFakeSweepTarget(),
		}
		defer s.closeWorkspaceDB()
		sweepID := "sweep-cont-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "sid")
		state := rapid.SampledFrom(states).Draw(rt, "state")
		ctxCancelled := rapid.Bool().Draw(rt, "ctxCancelled")
		closing := rapid.Bool().Draw(rt, "closing")
		otherActive := rapid.Bool().Draw(rt, "otherActive")

		// Ensure at least one guard condition triggers so ContinueSweep always rejects cleanly.
		// Note: an abandoned on-disk "running" sweep with no active lock is auto-classified as
		// "interrupted" by LoadSweep, so treat it identically to SweepStateInterrupted here.
		if (state == SweepStateInterrupted || state == SweepStateRunning) && !ctxCancelled && !closing && !otherActive {
			closing = true
		}

		dir := filepath.Join(ws, "sweeps", sweepID)
		path := filepath.Join(dir, "sweep.json")
		rec := makeValidSweepRecord(sweepID, state, 2)
		rawBefore, _ := json.Marshal(rec)
		if apiErr := s.writeSweepFile(dir, path, rawBefore); apiErr != nil {
			rt.Fatalf("writeSweepFile: %+v", apiErr)
		}
		s.mu.Lock()
		s.closing = closing
		if otherActive {
			s.activeSweep = "other-sweep"
			s.activeSweepNode = LocalNodeID
		}
		s.mu.Unlock()

		ctx, cancel := context.WithCancel(context.Background())
		if ctxCancelled {
			cancel()
		} else {
			defer cancel()
		}

		_, apiErr := s.ContinueSweep(ctx, sweepID, false)
		if apiErr == nil {
			rt.Fatalf("ContinueSweep unexpectedly succeeded (state=%s cancel=%v closing=%v otherActive=%v)",
				state, ctxCancelled, closing, otherActive)
		}

		// Verify exact rejection code according to guard precedence.
		switch {
		case ctxCancelled:
			if apiErr.Code != "cancelled" {
				rt.Fatalf("cancelled ctx returned %+v, want cancelled", apiErr)
			}
		case state == SweepStateCompleted || state == SweepStateCancelled:
			if apiErr.Code != "conflict" || apiErr.Details["reason"] != "sweep_not_interrupted" {
				rt.Fatalf("terminal state %s returned %+v, want conflict/sweep_not_interrupted", state, apiErr)
			}
		case closing:
			if apiErr.Code != "service_closing" {
				rt.Fatalf("closing service returned %+v, want service_closing", apiErr)
			}
		case otherActive:
			if apiErr.Code != "conflict" || apiErr.Details["reason"] != "sweep_active" {
				rt.Fatalf("other active sweep returned %+v, want conflict/sweep_active", apiErr)
			}
		}

		// On-disk sweep.json MUST NOT be mutated and sweepID MUST NOT be held as activeSweep!
		rawAfter, err := os.ReadFile(path)
		if err != nil || string(rawAfter) != string(rawBefore) {
			rt.Fatalf("rejected ContinueSweep mutated on-disk sweep.json")
		}
		if s.ActiveSweepID() == sweepID {
			rt.Fatalf("rejected ContinueSweep left activeSweep held as %q", sweepID)
		}
	})
}

// TestPropProcessTreeZeroGroupAndExitedRootIsolation covers INF-SBE-5331c3f0-04 and INF-SBE-2bcdc481-04.
func TestPropProcessTreeZeroGroupAndExitedRootIsolation(t *testing.T) {
	origTable, origParent, origGroup := engineProcessTableFunc, engineProcessParentReader, engineProcessGroupReader
	t.Cleanup(func() {
		engineProcessTableFunc, engineProcessParentReader, engineProcessGroupReader = origTable, origParent, origGroup
		proctree.InvalidateTableCache()
	})

	t.Run("zero_process_group_never_adopts_unrelated_processes", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			proctree.InvalidateTableCache()
			rootPID := int64(1000)
			rootTicks := int64(500)
			nDesc := rapid.IntRange(0, 4).Draw(rt, "nDesc")
			nUnrelated := rapid.IntRange(1, 6).Draw(rt, "nUnrelated")

			rows := []proctree.Row{{PID: rootPID, Parent: 1, Group: 0}}
			ticksByPID := map[int64]int64{rootPID: rootTicks}
			parentByPID := map[int64]int64{rootPID: 1}
			groupByPID := map[int64]int64{rootPID: 0}
			wantDesc := map[int64]bool{}

			prevParent := rootPID
			for i := 0; i < nDesc; i++ {
				pid := int64(2000 + i)
				ticks := rootTicks + int64(10+i)
				rows = append(rows, proctree.Row{PID: pid, Parent: prevParent, Group: 0})
				ticksByPID[pid] = ticks
				parentByPID[pid] = prevParent
				groupByPID[pid] = 0
				wantDesc[pid] = true
				if rapid.Bool().Draw(rt, fmt.Sprintf("chain_%d", i)) {
					prevParent = pid // grandchild chain
				}
			}
			unrelatedSet := map[int64]bool{}
			for i := 0; i < nUnrelated; i++ {
				pid := int64(5000 + i)
				rows = append(rows, proctree.Row{PID: pid, Parent: 1, Group: 0})
				ticksByPID[pid] = rootTicks + int64(100+i)
				parentByPID[pid] = 1
				groupByPID[pid] = 0
				unrelatedSet[pid] = true
			}

			engineProcessTableFunc = func() ([]proctree.Row, error) { return rows, nil }
			engineProcessParentReader = func(pid int64) (int64, error) {
				if p, ok := parentByPID[pid]; ok {
					return p, nil
				}
				return 0, os.ErrNotExist
			}
			engineProcessGroupReader = func(pid int64) (int64, error) {
				if g, ok := groupByPID[pid]; ok {
					return g, nil
				}
				return 0, os.ErrNotExist
			}
			s := &Service{
				identityReader: func(pid int64) (int64, error) {
					if tk, ok := ticksByPID[pid]; ok {
						return tk, nil
					}
					return 0, os.ErrNotExist
				},
			}
			owner := engineOwner{Local: true, PID: rootPID, StartTicks: rootTicks, ProcessGroup: 0}
			if err := s.refreshEngineTreeMode(&owner, engineOwnerRef{}, true); err != nil {
				rt.Fatalf("refreshEngineTreeMode failed: %v", err)
			}
			gotSet := map[int64]bool{}
			for _, w := range owner.Workers {
				if unrelatedSet[w.PID] {
					rt.Fatalf("ProcessGroup==0 adopted unrelated process PID %d!", w.PID)
				}
				gotSet[w.PID] = true
			}
			if !reflect.DeepEqual(gotSet, wantDesc) {
				rt.Fatalf("discovered workers %v != want descendants %v", gotSet, wantDesc)
			}
		})
	})

	t.Run("exited_root_process_group_tracking_respects_flag", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			proctree.InvalidateTableCache()
			rootPID := int64(1000)
			rootTicks := int64(500)
			pgid := int64(1000)
			nLiveWorkers := rapid.IntRange(0, 4).Draw(rt, "nLiveWorkers")
			allowExited := rapid.Bool().Draw(rt, "allowExited")
			injectOlderCollision := rapid.Bool().Draw(rt, "injectOlderCollision")

			var rows []proctree.Row
			ticksByPID := map[int64]int64{} // rootPID intentionally absent (exited)
			parentByPID := map[int64]int64{}
			groupByPID := map[int64]int64{}
			wantLive := map[int64]bool{}

			for i := 0; i < nLiveWorkers; i++ {
				pid := int64(3000 + i)
				tk := rootTicks + int64(i)
				rows = append(rows, proctree.Row{PID: pid, Parent: 1, Group: pgid})
				ticksByPID[pid], parentByPID[pid], groupByPID[pid] = tk, 1, pgid
				wantLive[pid] = true
			}
			// An older same-group PID (ticks < rootTicks) must NEVER be adopted (DiscoverWorkers fails closed).
			olderPID := int64(3999)
			if injectOlderCollision {
				rows = append(rows, proctree.Row{PID: olderPID, Parent: 1, Group: pgid})
				ticksByPID[olderPID], parentByPID[olderPID], groupByPID[olderPID] = rootTicks-10, 1, pgid
			}
			// Different-group PID MUST NEVER be adopted.
			otherGrpPID := int64(4999)
			rows = append(rows, proctree.Row{PID: otherGrpPID, Parent: 1, Group: pgid + 99})
			ticksByPID[otherGrpPID], parentByPID[otherGrpPID], groupByPID[otherGrpPID] = rootTicks+50, 1, pgid+99

			engineProcessTableFunc = func() ([]proctree.Row, error) { return rows, nil }
			engineProcessParentReader = func(pid int64) (int64, error) {
				if p, ok := parentByPID[pid]; ok {
					return p, nil
				}
				return 0, os.ErrNotExist
			}
			engineProcessGroupReader = func(pid int64) (int64, error) {
				if g, ok := groupByPID[pid]; ok {
					return g, nil
				}
				return 0, os.ErrNotExist
			}
			s := &Service{
				identityReader: func(pid int64) (int64, error) {
					if tk, ok := ticksByPID[pid]; ok {
						return tk, nil
					}
					return 0, os.ErrNotExist
				},
			}

			owner := engineOwner{Local: true, PID: rootPID, StartTicks: rootTicks, ProcessGroup: pgid}
			alive, err := s.ownedTreeAliveMode(&owner, engineOwnerRef{}, allowExited)
			hasAnySameGroup := nLiveWorkers > 0 || injectOlderCollision
			if injectOlderCollision || (!allowExited && hasAnySameGroup) {
				// Fail-closed: older same-group collision or unanchored same-group PIDs must error and never adopt.
				if err == nil || len(owner.Workers) != 0 {
					rt.Fatalf("expected fail-closed error without adoption (allowExited=%v older=%v live=%d), got alive=%v err=%v workers=%+v",
						allowExited, injectOlderCollision, nLiveWorkers, alive, err, owner.Workers)
				}
				return
			}
			if err != nil {
				rt.Fatalf("ownedTreeAliveMode(allowExited=%v live=%d) unexpected err: %v", allowExited, nLiveWorkers, err)
			}
			gotSet := map[int64]bool{}
			for _, w := range owner.Workers {
				if w.PID == olderPID || w.PID == otherGrpPID {
					rt.Fatalf("adopted forbidden PID %d", w.PID)
				}
				gotSet[w.PID] = true
			}
			if !reflect.DeepEqual(gotSet, wantLive) {
				rt.Fatalf("discovered %v != want %v", gotSet, wantLive)
			}
			if alive != (nLiveWorkers > 0) {
				rt.Fatalf("alive=%v, want %v", alive, nLiveWorkers > 0)
			}
		})
	})
}

// TestPropSweepDirtyHostLockPausesAndCancelWins covers INF-SBE-2cf36b47-01.
func TestPropSweepDirtyHostLockPausesAndCancelWins(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		ws := t.TempDir()
		nItems := rapid.IntRange(2, 6).Draw(rt, "nItems")
		dirtyIdx := rapid.IntRange(0, nItems-1).Draw(rt, "dirtyIdx")
		cancelOnDirty := rapid.Bool().Draw(rt, "cancelOnDirty")

		fake := newFakeSweepTarget()
		rec := makeValidSweepRecord("sweep-dirty", SweepStateRunning, nItems)
		dirtyKey := rec.Items[dirtyIdx].Request.ContextSize
		fake.runErr[dirtyKey] = Err("dirty_service_requires_bound_recovery")

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		s := &Service{
			ctx:         ctx,
			Bus:         NewEventBus(),
			settings:    UserSettings{WorkspaceRoot: ptr(ws)},
			sweepTarget: fake,
		}
		defer s.closeWorkspaceDB()
		if cancelOnDirty {
			fake.onStop = func() {
				s.mu.Lock()
				s.sweepUserCancelled = true
				s.mu.Unlock()
				cancel()
			}
		}

		s.runSweep(ctx, &rec)

		if cancelOnDirty {
			if rec.State != SweepStateCancelled {
				rt.Fatalf("cancelOnDirty=true: State = %q, want cancelled", rec.State)
			}
			return
		}
		if rec.State != SweepStateInterrupted {
			rt.Fatalf("dirty lock pause: State = %q, want interrupted", rec.State)
		}
		// Items 0..dirtyIdx-1 succeeded, item dirtyIdx reset to Pending with Error==nil,
		// items dirtyIdx+1..N-1 never ran and remain Pending.
		for i := 0; i < nItems; i++ {
			it := rec.Items[i]
			switch {
			case i < dirtyIdx:
				if it.Status != SweepItemDone {
					rt.Fatalf("prior item %d status = %q, want done", i, it.Status)
				}
			case i == dirtyIdx:
				if it.Status != SweepItemPending || it.Error != nil {
					rt.Fatalf("dirty item %d = (status=%q, err=%+v), want pending/nil", i, it.Status, it.Error)
				}
			default:
				if it.Status != SweepItemPending || it.TaskID != "" {
					rt.Fatalf("subsequent item %d was executed despite dirty pause: %+v", i, it)
				}
			}
		}
	})
}

// TestPropRemoteSweepBudgetHostRAMAndLastNGLPrecedence covers INF-SBE-bb933785-01.
func TestPropRemoteSweepBudgetHostRAMAndLastNGLPrecedence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. pinsGPULayers honors ONLY the LAST valid -ngl/--n-gpu-layers span (skipping dangling/invalid spans without a value).
		nglTokens := []string{"auto", "AUTO", "all", "0", "32", "99"}
		nFlags := rapid.IntRange(0, 6).Draw(rt, "nFlags")
		var extraArgs []string
		lastValidVal := ""
		for i := 0; i < nFlags; i++ {
			flag := rapid.SampledFrom([]string{"-ngl", "--n-gpu-layers", "--other"}).Draw(rt, fmt.Sprintf("f_%d", i))
			dangling := (flag == "-ngl" || flag == "--n-gpu-layers") && rapid.Bool().Draw(rt, fmt.Sprintf("dang_%d", i))
			if dangling {
				// A dangling -ngl followed by another --flag (or end of args) produces a span with valid==false.
				extraArgs = append(extraArgs, flag)
				if rapid.Bool().Draw(rt, fmt.Sprintf("afterDang_%d", i)) {
					extraArgs = append(extraArgs, "--metrics")
				}
				continue
			}
			val := rapid.SampledFrom(nglTokens).Draw(rt, fmt.Sprintf("v_%d", i))
			if rapid.Bool().Draw(rt, fmt.Sprintf("eq_%d", i)) {
				extraArgs = append(extraArgs, flag+"="+val)
			} else {
				extraArgs = append(extraArgs, flag, val)
			}
			if flag == "-ngl" || flag == "--n-gpu-layers" {
				lastValidVal = val
			}
		}
		wantPins := lastValidVal != "" && !strings.EqualFold(lastValidVal, "auto")
		if gotPins := pinsGPULayers(extraArgs); gotPins != wantPins {
			rt.Fatalf("pinsGPULayers(%v) = %v, want %v (lastValid=%q)", extraArgs, gotPins, wantPins, lastValidVal)
		}

		// 2. nodeSweepBudget on discrete-GPU node: CPU backend -> host RAM;
		//    llama-cpp GPU with GPULayers==nil && !pins -> VRAM + host RAM;
		//    pinned GPULayers > 0 or pinsGPULayers -> strictly VRAM.
		vramGiB := rapid.IntRange(8, 24).Draw(rt, "vramGiB")
		hostGiB := rapid.IntRange(32, 128).Draw(rt, "hostGiB")
		deviceJSON, _ := json.Marshal(map[string]any{
			"hardware": map[string]any{
				"platform":               "Linux",
				"memory_total_bytes":     int64(hostGiB) << 30,
				"memory_available_bytes": int64(hostGiB) << 30,
				"gpu": map[string]any{
					"status": "observed",
					"devices": []map[string]any{{
						"vendor":             "nvidia",
						"name":               "RTX",
						"memory_total_bytes": int64(vramGiB) << 30,
					}},
				},
			},
		})
		family := rapid.SampledFrom([]string{"llama-cpp", "vllm"}).Draw(rt, "family")
		backend := rapid.SampledFrom([]string{"cpu", "cuda", "rocm"}).Draw(rt, "backend")
		glMode := rapid.SampledFrom([]string{"nil", "zero", "pos"}).Draw(rt, "glMode")
		var gpuLayers *int
		switch glMode {
		case "zero":
			gpuLayers = ptr(0)
		case "pos":
			gpuLayers = ptr(32)
		}

		src := sweepPlanSource{
			engines: []EngineAsset{{Name: "eng", Family: family, Backend: backend}},
			models:  []ModelAsset{{Name: "mod", SizeBytes: ptr(int64(4) << 30)}},
		}
		req := StandaloneStartRequest{
			Engine: "eng", Model: "mod", ContextSize: 4096,
			GPULayers: gpuLayers, ExtraArgs: extraArgs,
		}
		budget := nodeSweepBudget(deviceJSON, nil, src, req)
		hostPool := parseHardwareMemoryBudget(deviceJSON, true)
		vramPool := parseHardwareMemoryBudget(deviceJSON, false)

		switch {
		case backend == "cpu" || glMode == "zero":
			if budget.AvailableGB != hostPool.AvailableGB {
				rt.Fatalf("CPU budget AvailableGB=%v, want host %v", budget.AvailableGB, hostPool.AvailableGB)
			}
		case family == "llama-cpp" && glMode == "nil" && !wantPins:
			wantCombined := roundMemoryGB(vramPool.AvailableGB + hostPool.AvailableGB)
			if budget.AvailableGB != wantCombined {
				rt.Fatalf("llama-cpp unpinned GPU budget AvailableGB=%v, want VRAM+host %v", budget.AvailableGB, wantCombined)
			}
		default:
			if budget.AvailableGB > vramPool.AvailableGB+1e-6 {
				rt.Fatalf("pinned/non-llama GPU budget AvailableGB=%v exceeded VRAM %v", budget.AvailableGB, vramPool.AvailableGB)
			}
		}
	})
}

// TestPropNodeManagerCloseDrainsAndRejectsBackground covers INF-SBE-2c9b176f-01.
func TestPropNodeManagerCloseDrainsAndRejectsBackground(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 12).Draw(rt, "n")
		hub := newMockRemoteHub()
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

		// Wait for at least one callback to enter, then race multiple close() calls against spawns.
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

		// After close(), goBackground MUST reject all new callbacks.
		var postCloseRan atomic.Bool
		nm.goBackground(func() { postCloseRan.Store(true) })
		nm.bg.Wait()
		if postCloseRan.Load() {
			rt.Fatalf("goBackground executed callback after NodeManager.close()")
		}
	})
}

// TestPropLocalNonLANVLLMEnvDefaultsLoopback covers INF-SBE-2c9b176f-02.
func TestPropLocalNonLANVLLMEnvDefaultsLoopback(t *testing.T) {
	families := []string{"vllm", "llama-cpp", "mlx-lm", "omlx"}

	rapid.Check(t, func(rt *rapid.T) {
		family := rapid.SampledFrom(families).Draw(rt, "family")
		lanAccess := rapid.Bool().Draw(rt, "lanAccess")
		overrideMode := rapid.SampledFrom([]string{"none", "empty", "explicit"}).Draw(rt, "overrideMode")
		overrides := map[string]string{"SAFE_VAR": "1"}
		switch overrideMode {
		case "empty":
			overrides["VLLM_HOST_IP"] = "   "
		case "explicit":
			overrides["VLLM_HOST_IP"] = "10.1.2.3"
		}

		cmd := exec.Command("true")
		startup := Startup{
			Local:       true,
			Family:      family,
			LANAccess:   lanAccess,
			Environment: overrides,
		}
		if err := configureEngineProcess(cmd, startup); err != nil {
			rt.Fatalf("configureEngineProcess failed: %v", err)
		}

		// Compare with SanitizeProcessEnv directly as well.
		sanitized := supervisor.SanitizeProcessEnv(supervisor.EnvOptions{
			Overrides: overrides, Family: family, LANAccess: lanAccess, ApplyFastStart: true,
		})
		lookup := func(env []string, key string) (string, bool) {
			for i := len(env) - 1; i >= 0; i-- {
				if k, v, ok := strings.Cut(env[i], "="); ok && k == key {
					return v, true
				}
			}
			return "", false
		}
		gotIP, hasIP := lookup(cmd.Env, "VLLM_HOST_IP")
		sanIP, sanHas := lookup(sanitized, "VLLM_HOST_IP")
		if gotIP != sanIP || hasIP != sanHas {
			rt.Fatalf("configureEngineProcess env (%q,%v) != SanitizeProcessEnv (%q,%v)", gotIP, hasIP, sanIP, sanHas)
		}

		switch {
		case overrideMode == "explicit":
			if !hasIP || gotIP != "10.1.2.3" {
				rt.Fatalf("explicit VLLM_HOST_IP override clobbered: got (%q, %v)", gotIP, hasIP)
			}
		case family == "vllm" && !lanAccess:
			if !hasIP || gotIP != "127.0.0.1" {
				rt.Fatalf("local non-LAN vLLM missing 127.0.0.1 VLLM_HOST_IP default: got (%q, %v)", gotIP, hasIP)
			}
		default:
			if hasIP && gotIP == "127.0.0.1" && os.Getenv("VLLM_HOST_IP") != "127.0.0.1" {
				rt.Fatalf("non-vLLM or LAN launch unexpectedly injected VLLM_HOST_IP=127.0.0.1 (family=%s lan=%v)", family, lanAccess)
			}
		}
	})
}

// TestPropCanonicalBundleNameAndReadConfigWithEndpoint covers INF-SBE-880bc7ce-01.
func TestPropCanonicalBundleNameAndReadConfigWithEndpoint(t *testing.T) {
	aliases := map[string]string{
		"zh-core-v3":        inferyard.DefaultBundleCore,
		"zh-svg-pelican-v1": inferyard.DefaultBundlePelican,
		"zh-os-ops-v1":      inferyard.DefaultBundleOSOps,
	}

	rapid.Check(t, func(rt *rapid.T) {
		rawID := rapid.SampledFrom([]string{
			"zh-core-v3", "zh-svg-pelican-v1", "zh-os-ops-v1",
			inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps,
			"custom-" + rapid.StringMatching(`[a-z0-9-]{2,8}`).Draw(rt, "custom"),
		}).Draw(rt, "rawID")

		c1 := inferyard.CanonicalBundleName(rawID)
		c2 := inferyard.CanonicalBundleName(c1)
		if c1 != c2 {
			rt.Fatalf("CanonicalBundleName not idempotent: %q -> %q -> %q", rawID, c1, c2)
		}
		if want, isAlias := aliases[rawID]; isAlias && c1 != want {
			rt.Fatalf("CanonicalBundleName(%q) = %q, want %q", rawID, c1, want)
		}

		// Relative config path MUST be rejected.
		if _, _, _, _, _, err := readConfigWithEndpoint("relative/config.toml"); err == nil {
			rt.Fatalf("readConfigWithEndpoint accepted relative path")
		}

		root := t.TempDir()
		cfgDir := filepath.Join(root, "bound")
		mustMkdir(t, cfgDir)

		pid := rapid.SampledFrom([]int64{-1, 0, 1234}).Draw(rt, "pid")
		ticks := rapid.SampledFrom([]int64{-5, 0, 56789}).Draw(rt, "ticks")
		emptyBundleID := rapid.Bool().Draw(rt, "emptyBundleID")
		noJSONSuffix := rapid.Bool().Draw(rt, "noJSONSuffix")
		relPaths := rapid.Bool().Draw(rt, "relPaths")

		bundleFile := "frozen-bundle.json"
		if noJSONSuffix {
			bundleFile = "frozenbundle"
		}
		bundlePath := filepath.Join(cfgDir, bundleFile)
		bid := rawID
		if emptyBundleID {
			bid = ""
		}
		mustWriteJSON(t, bundlePath, map[string]any{"bundle_id": bid}, 0o600)

		outField := filepath.Join(root, "results")
		bundleField := bundlePath
		if relPaths {
			outField = "../results"
			bundleField = bundleFile
		}
		cfgPath := filepath.Join(cfgDir, "config.toml")
		tomlContent := fmt.Sprintf("[output]\nroot = %q\n[bundle]\npath = %q\n[endpoint]\nserver_pid = %d\nprocess_start_ticks = %d\n",
			outField, bundleField, pid, ticks)
		mustWriteFile(t, cfgPath, []byte(tomlContent), 0o600)

		_, gotRoot, gotBundle, gotPID, gotTicks, err := readConfigWithEndpoint(cfgPath)
		wantOK := pid > 0 && ticks > 0 && !emptyBundleID
		if !wantOK {
			if err == nil {
				rt.Fatalf("readConfigWithEndpoint unexpectedly succeeded for pid=%d ticks=%d emptyBid=%v", pid, ticks, emptyBundleID)
			}
			return
		}
		if err != nil {
			rt.Fatalf("readConfigWithEndpoint valid fixture failed: %v", err)
		}
		if gotPID != pid || gotTicks != ticks || !filepath.IsAbs(gotRoot) {
			rt.Fatalf("unexpected parsed config values: root=%q pid=%d ticks=%d", gotRoot, gotPID, gotTicks)
		}
		if noJSONSuffix && gotBundle != c1 {
			rt.Fatalf("no-.json bundle fallback = %q, want CanonicalBundleName(%q)=%q", gotBundle, rawID, c1)
		}
	})
}

// TestPropRunAdmissionRejectsOrphanOrPrimaryStopping covers INF-SBE-8f7f10fe-03.
func TestPropRunAdmissionRejectsOrphanOrPrimaryStopping(t *testing.T) {
	engStates := []string{"stopping", "running", "stopped", "failed"}

	rapid.Check(t, func(rt *rapid.T) {
		closing := rapid.Bool().Draw(rt, "closing")
		updateApplying := rapid.Bool().Draw(rt, "updateApplying")
		deletingAssets := rapid.IntRange(0, 2).Draw(rt, "deletingAssets")
		sweepActive := rapid.Bool().Draw(rt, "sweepActive")
		venvUpgrading := rapid.Bool().Draw(rt, "venvUpgrading")
		csActive := rapid.Bool().Draw(rt, "csActive")
		hasPrimary := rapid.Bool().Draw(rt, "hasPrimary")
		primaryState := rapid.SampledFrom(engStates).Draw(rt, "primaryState")
		hasOrphan := rapid.Bool().Draw(rt, "hasOrphan")
		orphanState := rapid.SampledFrom(engStates).Draw(rt, "orphanState")

		s := &Service{
			closing:        closing,
			updateApplying: updateApplying,
			deletingAssets: deletingAssets,
			services:       map[string]*engineEntry{},
		}
		if sweepActive {
			s.activeSweep = "sw-1"
			s.activeSweepNode = LocalNodeID
		}
		if venvUpgrading {
			s.downloads = append(s.downloads, &downloadEntry{
				Task: DownloadTask{Kind: "engine_update", State: "downloading"},
			})
		}
		if csActive {
			s.runs = append(s.runs, &runEntry{
				Task: RunTask{State: "running", ContextSpeed: &ContextSpeedTask{}},
			})
		}
		if hasPrimary {
			s.services[primaryEngineServiceKey] = &engineEntry{state: EngineState{State: primaryState}}
		}
		if hasOrphan {
			s.orphan = &orphanEngine{state: EngineState{State: orphanState}}
		}

		apiErr := s.admitRunLocked()
		higherBlocker := sweepActive || closing || updateApplying || deletingAssets > 0 || venvUpgrading || csActive
		stopping := (hasPrimary && primaryState == "stopping") || (hasOrphan && orphanState == "stopping")

		switch {
		case higherBlocker:
			if apiErr == nil {
				rt.Fatalf("expected higher-priority blocker to reject admitRunLocked")
			}
		case stopping:
			if apiErr == nil || apiErr.Code != "engine_stopping" {
				rt.Fatalf("stopping engine (primary=%v/%s orphan=%v/%s) returned %+v, want engine_stopping",
					hasPrimary, primaryState, hasOrphan, orphanState, apiErr)
			}
		default:
			if apiErr != nil {
				rt.Fatalf("clear state unexpectedly rejected admitRunLocked: %+v", apiErr)
			}
		}

		// Matching sweepID bypasses sweep_active in admitRunForLocked.
		if sweepActive && !closing && !updateApplying && deletingAssets == 0 && !venvUpgrading && !csActive && !stopping {
			if err2 := s.admitRunForLocked("sw-1"); err2 != nil {
				rt.Fatalf("admitRunForLocked with owning sweepID rejected: %+v", err2)
			}
		}
	})
}

// TestPropEngineOwnerCASPreventsStaleClobber covers INF-SBE-8f7f10fe-04.
func TestPropEngineOwnerCASPreventsStaleClobber(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	mustMkdir(t, ws)
	s := newRestartableTestService(t, filepath.Join(base, "settings.json"), filepath.Join(base, "host.json"), ws)

	rapid.Check(t, func(rt *rapid.T) {
		svcID := "svc-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "svcID")
		ref := serviceOwnerRef(ws, svcID)

		o1 := engineOwner{
			ServiceID: svcID, PID: int64(rapid.IntRange(100, 999).Draw(rt, "p1")),
			StartTicks: int64(rapid.IntRange(1, 999).Draw(rt, "t1")), Endpoint: "http://127.0.0.1:8001",
		}
		o2 := engineOwner{
			ServiceID: svcID, PID: o1.PID + 1, StartTicks: o1.StartTicks + 1, Endpoint: "http://127.0.0.1:8002",
			Workers: []engineProcessIdentity{{PID: o1.PID + 10, StartTicks: o1.StartTicks + 5}},
		}
		o3 := engineOwner{
			ServiceID: svcID, PID: o2.PID + 1, StartTicks: o2.StartTicks + 1, Endpoint: "http://127.0.0.1:8003",
		}

		// Write o1, then overwrite with o2 (simulating a fresher Studio instance).
		if err := s.writeEngineOwnerRef(ref, o1); err != nil {
			rt.Fatalf("write o1: %v", err)
		}
		if err := s.writeEngineOwnerRef(ref, o2); err != nil {
			rt.Fatalf("write o2: %v", err)
		}

		// Stale expected=o1 replace and remove MUST NOT clobber o2!
		if err := s.replaceEngineOwnerRef(ref, o1, o3); err == nil {
			rt.Fatalf("stale replaceEngineOwnerRef(expected=o1) unexpectedly succeeded")
		}
		_ = s.removeEngineOwnerRef(ref, o1)

		readCurrent := func() (engineOwner, bool) {
			wdb, _, err := s.workspaceDBFor(ws, false)
			if err != nil || wdb == nil {
				return engineOwner{}, false
			}
			rows, err := wdb.ListServiceOwners(context.Background())
			if err != nil {
				return engineOwner{}, false
			}
			for _, row := range rows {
				if row.ServiceID == svcID {
					var cur engineOwner
					if json.Unmarshal([]byte(row.OwnerJSON), &cur) != nil {
						rt.Fatalf("corrupted owner JSON in workspace.db: %s", row.OwnerJSON)
					}
					return cur, true
				}
			}
			return engineOwner{}, false
		}

		cur, found := readCurrent()
		if !found || !reflect.DeepEqual(cur, o2) {
			rt.Fatalf("stale CAS clobbered o2: found=%v cur=%+v want=%+v", found, cur, o2)
		}

		// Concurrent CAS race: two goroutines race replace(o2 -> o3) vs replace(o2 -> o1); exactly one wins.
		var wins atomic.Int32
		var wg sync.WaitGroup
		wg.Go(func() {
			if s.replaceEngineOwnerRef(ref, o2, o3) == nil {
				wins.Add(1)
			}
		})
		wg.Go(func() {
			if s.replaceEngineOwnerRef(ref, o2, o1) == nil {
				wins.Add(1)
			}
		})
		wg.Wait()
		if w := wins.Load(); w != 1 {
			rt.Fatalf("concurrent CAS winners = %d, want exactly 1", w)
		}
		winner, found := readCurrent()
		if !found || (!reflect.DeepEqual(winner, o3) && !reflect.DeepEqual(winner, o1)) {
			rt.Fatalf("unexpected post-CAS owner: found=%v winner=%+v", found, winner)
		}

		// Exact-match remove succeeds and deletes the row.
		if err := s.removeEngineOwnerRef(ref, winner); err != nil {
			rt.Fatalf("exact removeEngineOwnerRef failed: %v", err)
		}
		if _, stillFound := readCurrent(); stillFound {
			rt.Fatalf("exact removeEngineOwnerRef did not delete owner row")
		}
	})
}

// TestPropStartupSecurityArgsShutdownGateAndBindingAlive covers INF-SUI2-c4cfe0ed-94.
func TestPropStartupSecurityArgsShutdownGateAndBindingAlive(t *testing.T) {
	credFlags := []string{"--api-key", "--API-KEY", "--api-key-file", "--password", "--token", "-hft", "--hf-token"}
	nonLoopbackHosts := []string{"0.0.0.0", "::", "192.168.1.5", "10.0.0.1", "example.com"}
	loopbackHosts := []string{"127.0.0.1", "::1", "localhost"}

	rapid.Check(t, func(rt *rapid.T) {
		// 1. validateEngineArgsCredentials rejects any forbidden credential flag, sk- token, or URL userinfo regardless of position.
		prefixArgs := rapid.SliceOfN(rapid.SampledFrom([]string{"--ctx-size", "4096", "--port", "8080", "--threads", "4"}), 0, 4).Draw(rt, "prefixArgs")
		suffixArgs := rapid.SliceOfN(rapid.SampledFrom([]string{"--no-webui", "--metrics"}), 0, 3).Draw(rt, "suffixArgs")
		credKind := rapid.SampledFrom([]string{"clean", "flag_eq", "flag_sep", "sk_token", "url_userinfo"}).Draw(rt, "credKind")

		args := append([]string(nil), prefixArgs...)
		switch credKind {
		case "flag_eq":
			args = append(args, rapid.SampledFrom(credFlags).Draw(rt, "cf")+"=secret123")
		case "flag_sep":
			args = append(args, rapid.SampledFrom(credFlags).Draw(rt, "cf"), "secret123")
		case "sk_token":
			args = append(args, "sk-proj1234567890")
		case "url_userinfo":
			args = append(args, "https://user:pass@example.com/model.gguf")
		}
		args = append(args, suffixArgs...)

		credErr := validateEngineArgsCredentials(args)
		if credKind == "clean" {
			if credErr != nil {
				rt.Fatalf("clean args %v rejected: %+v", args, credErr)
			}
		} else if credErr == nil || credErr.Code != "engine_credentials_forbidden" {
			rt.Fatalf("credential args %v (%s) returned %+v, want engine_credentials_forbidden", args, credKind, credErr)
		}

		// 2. validateStartupHostFlags & isAllowedBindHost:
		//    when lanAccess==false, ANY non-loopback --host fails even if overridden later by --host 127.0.0.1!
		lanAccess := rapid.Bool().Draw(rt, "lanAccess")
		firstHost := rapid.SampledFrom(append(slices.Clone(nonLoopbackHosts), loopbackHosts...)).Draw(rt, "firstHost")
		overrideLoopback := rapid.Bool().Draw(rt, "overrideLoopback")
		hostArgs := []string{"--host", firstHost}
		if overrideLoopback {
			hostArgs = append(hostArgs, "--host", "127.0.0.1")
		}
		hostArgs = append(hostArgs, "--port", "8080")

		hostErr := validateStartupHostFlags(hostArgs, lanAccess)
		wantAllowed := isAllowedBindHost(firstHost, lanAccess)
		if wantAllowed {
			if hostErr != nil {
				rt.Fatalf("allowed host %q (lan=%v) rejected: %+v", firstHost, lanAccess, hostErr)
			}
		} else if hostErr == nil || hostErr.Code != "engine_host_not_loopback" {
			rt.Fatalf("disallowed host %q (lan=%v, override=%v) returned %+v, want engine_host_not_loopback",
				firstHost, lanAccess, overrideLoopback, hostErr)
		}

		// validateStartup also enforces both credential & host flag rules end-to-end.
		if credKind != "clean" {
			if _, _, err := validateStartup(Startup{Args: args, Path: "/bin/sh"}); err == nil || err.Code != "engine_credentials_forbidden" {
				rt.Fatalf("validateStartup missed forbidden credentials: %+v", err)
			}
		}
		if !wantAllowed {
			if _, _, err := validateStartup(Startup{Args: hostArgs, LANAccess: lanAccess, Path: "/bin/sh"}); err == nil || err.Code != "engine_host_not_loopback" {
				rt.Fatalf("validateStartup missed disallowed host flag: %+v", err)
			}
		}
	})

	// 3. beginShutdown closes admission immediately (Closing()==true, admitRunLocked()=="service_closing"),
	//    and BindingAlive validates workspace confinement + process identity.
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	boundDir := filepath.Join(ws, "bound", "b1")
	mustMkdir(t, boundDir)
	s := newRestartableTestService(t, filepath.Join(root, "settings.json"), filepath.Join(root, "host.json"), ws)

	// Escape path MUST be rejected by BindingAlive.
	if alive, apiErr := s.BindingAlive("../outside"); alive || apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("BindingAlive escape path = (%v, %+v), want (false, invalid_request)", alive, apiErr)
	}
	// Non-positive pid/ticks MUST return cli_error.
	badCfg := filepath.Join(boundDir, "bad.toml")
	mustWriteFile(t, badCfg, []byte("[endpoint]\nserver_pid = 0\nprocess_start_ticks = -1\n"), 0o600)
	if alive, apiErr := s.BindingAlive(badCfg); alive || apiErr == nil || apiErr.Code != "cli_error" {
		t.Fatalf("BindingAlive non-positive pid/ticks = (%v, %+v), want (false, cli_error)", alive, apiErr)
	}
	// Own live process with matching vs mismatched StartTicks.
	selfPID := int64(os.Getpid())
	if selfTicks, err := proctree.StartTicks(selfPID); err == nil && selfTicks > 0 {
		goodCfg := filepath.Join(boundDir, "config.toml")
		mustWriteFile(t, goodCfg, []byte(fmt.Sprintf("[endpoint]\nserver_pid = %d\nprocess_start_ticks = %d\n", selfPID, selfTicks)), 0o600)
		if alive, apiErr := s.BindingAlive(boundDir); !alive || apiErr != nil {
			t.Fatalf("BindingAlive self matching ticks = (%v, %+v), want (true, nil)", alive, apiErr)
		}
		wrongCfg := filepath.Join(boundDir, "wrong.toml")
		mustWriteFile(t, wrongCfg, []byte(fmt.Sprintf("[endpoint]\nserver_pid = %d\nprocess_start_ticks = %d\n", selfPID, selfTicks+1)), 0o600)
		if alive, apiErr := s.BindingAlive(wrongCfg); alive || apiErr != nil {
			t.Fatalf("BindingAlive self mismatched ticks = (%v, %+v), want (false, nil)", alive, apiErr)
		}
	}

	s.beginShutdown()
	if !s.Closing() {
		t.Fatal("Closing() = false after beginShutdown()")
	}
	s.mu.Lock()
	admitErr := s.admitRunLocked()
	s.mu.Unlock()
	if admitErr == nil || admitErr.Code != "service_closing" {
		t.Fatalf("admitRunLocked after beginShutdown() = %+v, want service_closing", admitErr)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
}
