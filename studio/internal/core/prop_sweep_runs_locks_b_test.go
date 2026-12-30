package core

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/clientconnect"
	"inferyard/internal/platforms"
	"inferyard/internal/store"
	"inferyard/studio/internal/inferyard"

	"pgregory.net/rapid"
)

func TestPropExclusivityEvidencePortBindingAndStoreRoundtrip(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	propSRLMkdir(t, ws)
	s := newTestService(t, ws)

	rapid.Check(t, func(rt *rapid.T) {
		inPort := rapid.SampledFrom([]int{0, 8080, 9090}).Draw(rt, "inPort")
		fbPort := rapid.SampledFrom([]int{0, 8080, 9999}).Draw(rt, "fbPort")
		fbPIDs := rapid.SliceOfN(rapid.IntRange(-5, 500), 0, 8).Draw(rt, "fbPIDs")

		s.mu.Lock()
		s.services = map[string]*engineEntry{}
		for i, pid := range fbPIDs {
			s.services[fmt.Sprintf("svc-%d", i)] = &engineEntry{
				state: EngineState{ServiceID: fmt.Sprintf("svc-%d", i), State: "running", Port: fbPort, Pid: int64(pid)},
			}
		}
		s.mu.Unlock()

		in := &ExclusivityEvidence{
			Source:  "probe",
			Port:    inPort,
			Clients: []string{"curl (PID 42)"},
		}
		entry := &runEntry{
			initialExclusivity: ExclusivityExternal,
			initialEvidence:    in,
		}
		if fbPort > 0 {
			entry.probeEndpoint = fmt.Sprintf("http://127.0.0.1:%d", fbPort)
		}
		tr := s.startRunExclusivity(context.Background(), entry)
		s.mu.Lock()
		s.services = map[string]*engineEntry{}
		s.mu.Unlock()
		got := tr.evidence
		if got == nil || got.Source != "initial" {
			rt.Fatalf("evidence = %+v, want Source=initial", got)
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

		if InitialExclusivityEvidenceFromProbe(ExternalConnProbe{Status: ExclusivityExclusive, Port: 8080}) != nil {
			rt.Fatalf("InitialExclusivityEvidenceFromProbe returned non-nil for exclusive probe")
		}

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
		readDetails := func() (string, bool) {
			var found bool
			var raw string
			_, _ = s.withWorkspaceDB("", false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
				recs, err := wdb.ListExclusivity(ctx, store.Budget{MaxRows: 100000})
				for _, r := range recs {
					if r.Kind == "run" && r.TargetID == runID {
						found, raw = true, r.DetailsJSON
						break
					}
				}
				return err
			})
			return raw, found
		}
		raw1, ok1 := readDetails()
		var gotEv ExclusivityEvidence
		if !ok1 || json.Unmarshal([]byte(raw1), &gotEv) != nil || !reflect.DeepEqual(gotEv, *ev) {
			rt.Fatalf("roundtrip Details mismatch: ok=%v raw=%q want=%+v", ok1, raw1, *ev)
		}

		nextStatus := rapid.SampledFrom([]string{ExclusivityExclusive, ExclusivityUnknown}).Draw(rt, "nextStatus")
		s.recordRunExclusivityWithEvidence(runID, nextStatus, ev)
		st2 := s.loadExclusivityStore()
		if st2.Runs[runID] != nextStatus {
			rt.Fatalf("updated status = %q, want %q", st2.Runs[runID], nextStatus)
		}
		if raw2, _ := readDetails(); raw2 != "" {
			rt.Fatalf("stale Details not cleared when overwritten with %q: %q", nextStatus, raw2)
		}
	})
}

func TestPropServiceDiscoveryExcludesMagpieVariants(t *testing.T) {
	excludedNames := []string{
		"magpie", "Magpie", "MAGPIE", "  magpie  ", "magpie.exe", "Magpie.EXE",
		"magpie-bun", "MAGPIE-helper.exe", "magpie_worker", "Magpie Helper", " magpie helper.exe ",
	}
	keptNames := []string{
		"magpieserver", "magpie2", "mymagpie", "llama-server", "llama-server.exe", "ollama", "vllm", "",
	}

	s := &Service{Bus: NewEventBus()}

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
			if clientconnect.IsExcludedProcess(procName, "") != isExcl {
				rt.Fatalf("IsExcludedProcess(%q) = %v, want %v", procName, clientconnect.IsExcludedProcess(procName, ""), isExcl)
			}
			svc := inferyard.DiscoveredService{PID: int64(100 + i), ProcessName: procName}
			input[i] = svc
			if !isExcl {
				wantKept = append(wantKept, svc)
			}
		}

		runDiscover := func(svcs []inferyard.DiscoveredService) []inferyard.DiscoveredService {
			restore := swapHook(&discoverServices, func(context.Context) (*platforms.ServiceDiscoveryExecution, error) {
				return &platforms.ServiceDiscoveryExecution{
					ExitCode:     0,
					Status:       "discovered",
					Completeness: "complete",
					Result: &platforms.ServiceDiscovery{
						Services: slices.Clone(svcs),
						Status:   "discovered",
					},
				}, nil
			})
			defer restore()
			res, apiErr := s.Discover(context.Background())
			if apiErr != nil {
				rt.Fatalf("Discover failed: %+v", apiErr)
			}
			return res.Services
		}

		once := runDiscover(input)
		twice := runDiscover(once)
		if !reflect.DeepEqual(once, twice) {
			rt.Fatalf("Discover exclusion filtering is not idempotent")
		}
		if allExcluded {
			if len(once) != 0 {
				rt.Fatalf("all-excluded non-empty input returned %#v, want empty slice", once)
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

func TestPropSweepFileIOAtomicityAndLoadInterleaved(t *testing.T) {
	t.Parallel()
	t.Run("concurrent_write_read_atomicity", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			ws := t.TempDir()
			s := &Service{Bus: NewEventBus(), settings: UserSettings{WorkspaceRoot: ptr(ws)}}
			defer s.closeWorkspaceDBMode(true)
			sweepID := "sweep-io-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "sid")
			nWrites := rapid.IntRange(2, 5).Draw(rt, "nWrites")

			var stopReaders atomic.Bool
			errCh := make(chan string, 16)
			var readerWG sync.WaitGroup
			for r := 0; r < 2; r++ {
				readerWG.Go(func() {
					for !stopReaders.Load() {
						rec, apiErr := s.readSweepByID(sweepID)
						if apiErr != nil {
							if apiErr.Code == "not_found" {
								continue
							}
							errCh <- fmt.Sprintf("concurrent readSweepByID failed: %+v", apiErr)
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
				rec := propSRLMakeValidSweepRecord(sweepID, SweepStateRunning, w)
				if apiErr := s.saveSweep(&rec); apiErr != nil {
					rt.Fatalf("saveSweep %d: %+v", w, apiErr)
				}
				finalRec = rec
			}
			stopReaders.Store(true)
			readerWG.Wait()
			close(errCh)
			for msg := range errCh {
				rt.Fatal(msg)
			}

			gotFinal, apiErr := s.readSweepByID(sweepID)
			if apiErr != nil || len(gotFinal.Items) != len(finalRec.Items) {
				rt.Fatalf("final readSweepByID = (%d items, %+v), want %d items", len(gotFinal.Items), apiErr, len(finalRec.Items))
			}
		})
	})

	t.Run("load_sweep_interleaved_never_downgrades_just_completed", func(t *testing.T) {
		terminals := []string{SweepStateCompleted, SweepStateCancelled, SweepStateInterrupted}
		rapid.Check(t, func(rt *rapid.T) {
			ws := t.TempDir()
			s := &Service{Bus: NewEventBus(), settings: UserSettings{WorkspaceRoot: ptr(ws)}}
			defer s.closeWorkspaceDBMode(true)
			sweepID := "sweep-race-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "sid")

			wasActive := rapid.Bool().Draw(rt, "wasActive")
			termState := rapid.SampledFrom(terminals).Draw(rt, "termState")

			runningRec := propSRLMakeValidSweepRecord(sweepID, SweepStateRunning, 2)
			if apiErr := s.saveSweep(&runningRec); apiErr != nil {
				rt.Fatalf("save initial running sweep: %+v", apiErr)
			}
			if !wasActive {
				got, apiErr := s.LoadSweep(sweepID)
				if apiErr != nil {
					rt.Fatalf("LoadSweep failed: %+v", apiErr)
				}
				if got.State != SweepStateInterrupted {
					rt.Fatalf("wasActive=false running sweep got state=%q, want interrupted", got.State)
				}
				return
			}

			s.mu.Lock()
			s.activeSweep = sweepID
			s.mu.Unlock()

			done := make(chan struct{})
			go func() {
				defer close(done)
				doneRec := propSRLMakeValidSweepRecord(sweepID, termState, 2)
				_ = s.saveSweep(&doneRec)
				s.mu.Lock()
				s.activeSweep = ""
				s.mu.Unlock()
			}()

			for i := 0; i < 4; i++ {
				got, apiErr := s.LoadSweep(sweepID)
				if apiErr != nil {
					rt.Fatalf("LoadSweep failed during finish transition: %+v", apiErr)
				}
				if termState != SweepStateInterrupted && got.State == SweepStateInterrupted {
					rt.Fatalf("wasActive=true downgraded terminal %q to %q", termState, got.State)
				}
				if got.State != SweepStateRunning && got.State != termState {
					rt.Fatalf("unexpected LoadSweep state %q (want running or %q)", got.State, termState)
				}
			}
			<-done
			finalRec, apiErr := s.LoadSweep(sweepID)
			if apiErr != nil || finalRec.State != termState {
				rt.Fatalf("post-transition LoadSweep = (%q, %+v), want %q", finalRec.State, apiErr, termState)
			}
		})
	})
}

func TestPropRemoteDeviceSnapshotMonotonicSequence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 8).Draw(rt, "n")
		nodeID := "node-dev"
		nodeRT := &RemoteNodeRuntime{NodeID: nodeID, Online: true}
		svc := &Service{
			Bus:          NewEventBus(),
			settingsPath: filepath.Join(t.TempDir(), "settings.json"),
		}
		defer svc.dbs.studio.close(true)
		nm := &NodeManager{
			service:  svc,
			records:  map[string]NodeRecord{nodeID: {NodeID: nodeID, Hostname: "h", Transport: NodeTransportMTLS}},
			runtimes: map[string]*RemoteNodeRuntime{nodeID: nodeRT},
		}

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

func TestPropSweepDirtyHostLockPausesAndCancelWins(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		ws := t.TempDir()
		nItems := rapid.IntRange(2, 6).Draw(rt, "nItems")
		dirtyIdx := rapid.IntRange(0, nItems-1).Draw(rt, "dirtyIdx")
		cancelOnDirty := rapid.Bool().Draw(rt, "cancelOnDirty")

		fake := newPropSRLSweepTarget()
		rec := propSRLMakeValidSweepRecord("sweep-dirty", SweepStateRunning, nItems)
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
		defer s.closeWorkspaceDBMode(true)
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
