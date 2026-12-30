package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/localnode"

	"pgregory.net/rapid"
)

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

		seen := map[string]bool{}
		mergedByID := map[string]EngineState{}
		for _, svc := range merged {
			if seen[svc.ServiceID] {
				rt.Fatalf("duplicate ServiceID %q in merged services", svc.ServiceID)
			}
			seen[svc.ServiceID] = true
			mergedByID[svc.ServiceID] = svc
		}

		for _, rec := range owned {
			isActive := rec.State == localnode.ServiceStateRunning || rec.State == localnode.ServiceStateStarting
			got, ok := mergedByID[rec.ServiceID]
			if !isActive {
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

		for id := range existByID {
			if _, ok := mergedByID[id]; !ok {
				rt.Fatalf("existing service %q dropped during merge", id)
			}
		}
	})
}

func TestPropContinueSweepRejectionGuards(t *testing.T) {
	t.Parallel()
	states := []string{SweepStateInterrupted, SweepStateRunning, SweepStateCompleted, SweepStateCancelled}

	rapid.Check(t, func(rt *rapid.T) {
		ws := t.TempDir()
		s := &Service{
			ctx:         context.Background(),
			Bus:         NewEventBus(),
			settings:    UserSettings{WorkspaceRoot: ptr(ws)},
			sweepTarget: newPropSRLSweepTarget(),
		}
		defer s.closeWorkspaceDBMode(true)
		sweepID := "sweep-cont-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "sid")
		state := rapid.SampledFrom(states).Draw(rt, "state")
		ctxCancelled := rapid.Bool().Draw(rt, "ctxCancelled")
		closing := rapid.Bool().Draw(rt, "closing")
		otherActive := rapid.Bool().Draw(rt, "otherActive")

		if (state == SweepStateInterrupted || state == SweepStateRunning) && !ctxCancelled && !closing && !otherActive {
			closing = true
		}

		rec := propSRLMakeValidSweepRecord(sweepID, state, 2)
		if apiErr := s.saveSweep(&rec); apiErr != nil {
			rt.Fatalf("saveSweep: %+v", apiErr)
		}
		beforeRec, apiErr := s.readSweepByID(sweepID)
		if apiErr != nil {
			rt.Fatalf("readSweepByID before: %+v", apiErr)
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

		_, apiErr = s.ContinueSweep(ctx, sweepID, false)
		if apiErr == nil {
			rt.Fatalf("ContinueSweep unexpectedly succeeded (state=%s cancel=%v closing=%v otherActive=%v)",
				state, ctxCancelled, closing, otherActive)
		}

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

		afterRec, readErr := s.readSweepByID(sweepID)
		if readErr != nil || !reflect.DeepEqual(afterRec, beforeRec) {
			rt.Fatalf("rejected ContinueSweep mutated persisted sweep record")
		}
		if s.ActiveSweepID() == sweepID {
			rt.Fatalf("rejected ContinueSweep left activeSweep held as %q", sweepID)
		}
	})
}

func TestPropProcessTreeZeroGroupAndExitedRootIsolation(t *testing.T) {
	t.Run("zero_process_group_never_adopts_unrelated_processes", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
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
					prevParent = pid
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

			ops := proctree.Ops{
				Table: func() ([]proctree.Row, error) { return rows, nil },
				ReadParent: func(pid int64) (int64, error) {
					if p, ok := parentByPID[pid]; ok {
						return p, nil
					}
					return 0, os.ErrNotExist
				},
				ReadGroup: func(pid int64) (int64, error) {
					if g, ok := groupByPID[pid]; ok {
						return g, nil
					}
					return 0, os.ErrNotExist
				},
				ReadTicks: func(pid int64) (int64, error) {
					if tk, ok := ticksByPID[pid]; ok {
						return tk, nil
					}
					return 0, os.ErrNotExist
				},
			}
			workers, err := ops.DiscoverWorkers(proctree.Identity{PID: rootPID, StartTicks: rootTicks}, 0, nil, true)
			if err != nil {
				rt.Fatalf("DiscoverWorkers failed: %v", err)
			}
			gotSet := map[int64]bool{}
			for _, w := range workers {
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
			rootPID := int64(1000)
			rootTicks := int64(500)
			pgid := int64(1000)
			nLiveWorkers := rapid.IntRange(0, 4).Draw(rt, "nLiveWorkers")
			allowExited := rapid.Bool().Draw(rt, "allowExited")
			injectOlderCollision := rapid.Bool().Draw(rt, "injectOlderCollision")

			var rows []proctree.Row
			ticksByPID := map[int64]int64{}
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
			olderPID := int64(3999)
			if injectOlderCollision {
				rows = append(rows, proctree.Row{PID: olderPID, Parent: 1, Group: pgid})
				ticksByPID[olderPID], parentByPID[olderPID], groupByPID[olderPID] = rootTicks-10, 1, pgid
			}
			otherGrpPID := int64(4999)
			rows = append(rows, proctree.Row{PID: otherGrpPID, Parent: 1, Group: pgid + 99})
			ticksByPID[otherGrpPID], parentByPID[otherGrpPID], groupByPID[otherGrpPID] = rootTicks+50, 1, pgid+99

			ops := proctree.Ops{
				Table: func() ([]proctree.Row, error) { return rows, nil },
				ReadParent: func(pid int64) (int64, error) {
					if p, ok := parentByPID[pid]; ok {
						return p, nil
					}
					return 0, os.ErrNotExist
				},
				ReadGroup: func(pid int64) (int64, error) {
					if g, ok := groupByPID[pid]; ok {
						return g, nil
					}
					return 0, os.ErrNotExist
				},
				ReadTicks: func(pid int64) (int64, error) {
					if tk, ok := ticksByPID[pid]; ok {
						return tk, nil
					}
					return 0, os.ErrNotExist
				},
			}

			workers, err := ops.DiscoverWorkers(proctree.Identity{PID: rootPID, StartTicks: rootTicks}, pgid, nil, allowExited)
			hasAnySameGroup := nLiveWorkers > 0 || injectOlderCollision
			if injectOlderCollision || (!allowExited && hasAnySameGroup) {
				if err == nil || len(workers) != 0 {
					rt.Fatalf("expected fail-closed error without adoption (allowExited=%v older=%v live=%d), got err=%v workers=%+v",
						allowExited, injectOlderCollision, nLiveWorkers, err, workers)
				}
				return
			}
			if err != nil {
				rt.Fatalf("DiscoverWorkers(allowExited=%v live=%d) unexpected err: %v", allowExited, nLiveWorkers, err)
			}
			gotSet := map[int64]bool{}
			for _, w := range workers {
				if w.PID == olderPID || w.PID == otherGrpPID {
					rt.Fatalf("adopted forbidden PID %d", w.PID)
				}
				gotSet[w.PID] = true
			}
			if !reflect.DeepEqual(gotSet, wantLive) {
				rt.Fatalf("discovered %v != want %v", gotSet, wantLive)
			}
		})
	})
}

func TestPropRemoteSweepBudgetHostRAMAndLastNGLPrecedence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nglTokens := []string{"auto", "AUTO", "all", "0", "32", "99"}
		nFlags := rapid.IntRange(0, 6).Draw(rt, "nFlags")
		var extraArgs []string
		lastValidVal := ""
		for i := 0; i < nFlags; i++ {
			flag := rapid.SampledFrom([]string{"-ngl", "--n-gpu-layers", "--other"}).Draw(rt, fmt.Sprintf("f_%d", i))
			dangling := (flag == "-ngl" || flag == "--n-gpu-layers") && rapid.Bool().Draw(rt, fmt.Sprintf("dang_%d", i))
			if dangling {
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

		nodeID := "node-budget"
		assetsRaw, _ := json.Marshal(inferyard.AssetScan{
			Definition: inferyard.AssetScanDefinition,
			Roots:      []inferyard.ScannedRoot{},
			Models:     []inferyard.ScannedModel{{Name: "mod", Path: "/models/mod.gguf", Format: "gguf", SizeBytes: ptr(int64(4) << 30), Available: true}},
			Engines:    []inferyard.ScannedEngine{{Path: "/engines/" + family, Family: family, Backend: backend}},
		})
		rtNode := &RemoteNodeRuntime{
			NodeID:         nodeID,
			Online:         true,
			DeviceSnapshot: DeviceResponse{Snapshot: deviceJSON},
			AssetsSnapshot: AssetsState{Snapshot: assetsRaw},
		}
		nm := &NodeManager{
			records:  map[string]NodeRecord{nodeID: {NodeID: nodeID, Platform: "linux/amd64", Transport: NodeTransportMTLS}},
			runtimes: map[string]*RemoteNodeRuntime{nodeID: rtNode},
		}
		s := &Service{Bus: NewEventBus(), nodes: nm}
		src, apiErr := s.sweepPlanSourceFor(nodeID)
		if apiErr != nil {
			rt.Fatalf("sweepPlanSourceFor failed: %+v", apiErr)
		}
		req := StandaloneStartRequest{
			Engine: family, Model: "mod", ContextSize: 4096,
			GPULayers: gpuLayers, ExtraArgs: extraArgs,
		}
		budget := src.budget(req)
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
				rt.Fatalf("llama-cpp unpinned GPU budget AvailableGB=%v, want VRAM+host %v (extraArgs=%v)", budget.AvailableGB, wantCombined, extraArgs)
			}
		default:
			if budget.AvailableGB > vramPool.AvailableGB+1e-6 {
				rt.Fatalf("pinned/non-llama GPU budget AvailableGB=%v exceeded VRAM %v (extraArgs=%v)", budget.AvailableGB, vramPool.AvailableGB, extraArgs)
			}
		}
	})
}
