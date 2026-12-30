package remotenode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
	"pgregory.net/rapid"
)

func newPropLiveRunTailer(runDir string) *liveRunTailer {
	return &liveRunTailer{
		runDir:       runDir,
		runID:        filepath.Base(runDir),
		maxGapNS:     2_000_000_000,
		casePrompts:  map[string]string{},
		caseRefs:     map[string]string{},
		caseByID:     map[string]map[string]any{},
		requests:     map[string]string{},
		scoreTargets: map[string]string{},
		partials:     map[string]*strings.Builder{},
		cpuPrevious:  map[liveSourceKey]map[string]any{},
		progress:     map[string]any{"phase": nil, "done": 0, "total": nil, "current_case_id": nil, "last_seq": 0, "cases": []map[string]any{}},
	}
}

func TestPropLiveTailBoundsMonotonicSeqSelectionMergeAndTruncation(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()
	seq := 0

	rapid.Check(t, func(r *rapid.T) {
		seq++
		runDir := filepath.Join(baseDir, fmt.Sprintf("run-%d", seq))
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			r.Fatalf("mkdir runDir: %v", err)
		}
		tailer := newPropLiveRunTailer(runDir)

		numSources := rapid.IntRange(65, 110).Draw(r, "numSources")
		for i := range numSources {
			tailer.parseResources([]map[string]any{{
				"metric_name":      "service_cpu_ticks",
				"capture":          "periodic",
				"collector":        "prop",
				"source":           fmt.Sprintf("src-%d", i),
				"clock_id":         "mono",
				"unit":             "ticks",
				"semantics":        "counter",
				"read_started_ns":  int64(1000 + i*10),
				"read_finished_ns": int64(1005 + i*10),
				"value":            int64(i * 5),
			}})
			if len(tailer.cpuPrevious) > maxLiveSources {
				r.Fatalf("cpuPrevious exceeded cap at i=%d: %d > %d", i, len(tailer.cpuPrevious), maxLiveSources)
			}
		}

		extraPts := rapid.IntRange(1, 30).Draw(r, "extraPts")
		pts := make([]map[string]any, 0, numSources+liveResourceWindow+extraPts)
		for i := range numSources {
			pts = append(pts, map[string]any{
				"source": map[string]any{
					"metric": "service_rss", "collector": "prop", "name": fmt.Sprintf("rss-%d", i),
					"clock_id": "mono", "unit": "bytes", "semantics": "instant",
				},
			})
		}
		for i := range liveResourceWindow + extraPts {
			pts = append(pts, map[string]any{
				"source": map[string]any{
					"metric": "service_rss", "collector": "prop", "name": "hot-src",
					"clock_id": "mono", "unit": "bytes", "semantics": "instant",
				},
				"seq": i,
			})
		}
		rolled := appendRollingResources(nil, pts)
		perSrc := make(map[liveSourceKey]int)
		for _, pt := range rolled {
			src, _ := pt["source"].(map[string]any)
			perSrc[sourceKeyFromMap(src, "metric", "name")]++
		}
		if len(perSrc) > maxLiveSources {
			r.Fatalf("appendRollingResources distinct sources = %d > %d", len(perSrc), maxLiveSources)
		}
		for k, cnt := range perSrc {
			if cnt > liveResourceWindow {
				r.Fatalf("appendRollingResources source %v count = %d > %d", k, cnt, liveResourceWindow)
			}
		}

		numScoreTargets := rapid.IntRange(65, 110).Draw(r, "numScoreTargets")
		scoreTailer := newPropLiveRunTailer(runDir)
		for i := range numScoreTargets {
			reqID := fmt.Sprintf("sreq-%d", i)
			scoreTailer.applyEvents([]map[string]any{
				{"seq": int64(2*i + 1), "phase": "formal", "request_id": reqID, "event_type": "request_started", "data": map[string]any{"case_id": fmt.Sprintf("sc-%d", i)}},
				{"seq": int64(2*i + 2), "phase": "formal", "request_id": reqID, "event_type": "request_finished", "data": map[string]any{"execution_state": "completed"}},
			})
			if len(scoreTailer.scoreTargets) > maxLivePendingScoreTargets {
				r.Fatalf("scoreTargets exceeded cap: %d > %d", len(scoreTailer.scoreTargets), maxLivePendingScoreTargets)
			}
		}

		if seq <= 12 {
			trackerState := filepath.Join(baseDir, fmt.Sprintf("trk-%d", seq))
			_ = os.MkdirAll(trackerState, 0o700)
			ref := &agentDBRef{stateDir: trackerState}
			jm := &JobManager{stateDir: trackerState, dbRef: ref, active: map[string]*activeJobEntry{}}
			var recMu sync.Mutex
			record := map[string]any{"job_id": fmt.Sprintf("j-q-%d", seq), "state": "running"}
			var rolling []map[string]any
			emitter, stop := jm.startJobLiveTracker(fmt.Sprintf("j-q-%d", seq), record, &recMu, &rolling)

			emitter.Emit("run_created", map[string]any{"run_path": runDir})
			numEvents := rapid.IntRange(10, 30).Draw(r, "numEvents")
			evSeq := 0
			for i := range numEvents {
				evSeq++
				emitter.Emit("trial_event", map[string]any{"row": map[string]any{
					"seq": evSeq, "phase": "formal", "event_type": "request_started",
					"request_id": fmt.Sprintf("qreq-%d", i), "data": map[string]any{"case_id": fmt.Sprintf("qc-%d", i)},
				}})
			}
			numMem := rapid.IntRange(maxLiveCoalesceQueue, maxLiveCoalesceQueue+128).Draw(r, "numMem")
			for i := range numMem {
				emitter.Emit("memory_sample", map[string]any{"row": map[string]any{
					"seq": i + 1, "metric_name": "service_rss", "collector": "prop", "source": "rss",
					"clock_id": "mono", "unit": "bytes", "semantics": "instant",
					"read_started_ns": int64(1000 + i), "read_finished_ns": int64(1001 + i), "value": int64(100),
				}})
			}
			extraEv := rapid.IntRange(5, 20).Draw(r, "extraEv")
			for i := range extraEv {
				evSeq++
				emitter.Emit("trial_event", map[string]any{"row": map[string]any{
					"seq": evSeq, "phase": "formal", "event_type": "request_started",
					"request_id": fmt.Sprintf("xreq-%d", i), "data": map[string]any{"case_id": fmt.Sprintf("xc-%d", i)},
				}})
			}
			stop()
			_ = ref.Close()

			if record["run_path"] != runDir {
				r.Fatalf("run_created was evicted from coalesce queue: run_path=%v want %q", record["run_path"], runDir)
			}
			prog, _ := record["progress"].(map[string]any)
			casesGot, _ := prog["cases"].([]map[string]any)
			if len(casesGot) != numEvents+extraEv {
				r.Fatalf("trial_event was evicted while memory_sample was available: got %d cases, want %d", len(casesGot), numEvents+extraEv)
			}
			if gotLastSeq, _ := prog["last_seq"].(int); gotLastSeq != evSeq {
				r.Fatalf("coalesced last_seq = %d, want %d", gotLastSeq, evSeq)
			}
		}

		seqTailer := newPropLiveRunTailer(runDir)
		seqs := rapid.SliceOfN(rapid.IntRange(-5, 200), 1, 20).Draw(r, "seqs")
		maxSeen := 0
		for _, s := range seqs {
			seqTailer.applyEvents([]map[string]any{{"seq": int64(s), "phase": "formal"}})
			if s > maxSeen {
				maxSeen = s
			}
			gotSeq, _ := seqTailer.progress["last_seq"].(int)
			if gotSeq != maxSeen {
				r.Fatalf("last_seq = %d, want monotonic max %d (seqs=%v)", gotSeq, maxSeen, seqs)
			}
		}

		mergeTailer := newPropLiveRunTailer(runDir)
		mergeTailer.applyEvents([]map[string]any{
			{
				"seq": int64(1), "phase": "formal", "request_id": "req-fin",
				"utc": "2026-12-20T00:00:00Z", "event_type": "request_started",
				"data": map[string]any{"case_id": "c-mid"},
			},
			{
				"seq": int64(2), "phase": "formal", "request_id": "req-fin",
				"utc": "2026-12-20T00:00:01Z", "event_type": "request_finished",
				"data": map[string]any{"execution_state": "completed", "content": "ok"},
			},
			{
				"seq": int64(3), "phase": "formal", "request_id": "req-active",
				"utc": "2026-12-20T00:00:02Z", "event_type": "request_started",
				"data": map[string]any{"case_id": "c-extra"},
			},
		})
		selIDs := rapid.SliceOfN(rapid.SampledFrom([]string{"c-a", "c-b", "c-mid", "c-z", ""}), 2, 10).Draw(r, "selIDs")
		anySel := make([]any, len(selIDs))
		uniqSel := map[string]bool{}
		for i, id := range selIDs {
			anySel[i] = id
			if id != "" {
				uniqSel[id] = true
			}
		}
		inputsDoc := map[string]any{
			"documents": map[string]any{
				"selection": map[string]any{"payload": map[string]any{"case_ids": anySel}},
			},
		}
		if err := writeAtomicPrivateJSON(filepath.Join(runDir, "inputs.json"), inputsDoc); err != nil {
			r.Fatalf("write inputs.json: %v", err)
		}
		mergeTailer.tryLoadInputs()
		if gotTotal, _ := mergeTailer.progress["total"].(int); gotTotal != len(uniqSel) {
			r.Fatalf("tryLoadInputs total = %d, want unique selection len %d", gotTotal, len(uniqSel))
		}
		cases := mergeTailer.progress["cases"].([]map[string]any)
		seenCase := map[string]bool{}
		for _, c := range cases {
			cid := stringField(c, "case_id")
			if seenCase[cid] {
				r.Fatalf("duplicate case_id %q after tryLoadInputs", cid)
			}
			seenCase[cid] = true
		}
		if !seenCase["c-mid"] || !seenCase["c-extra"] {
			r.Fatalf("early rows lost after late tryLoadInputs: cases=%v", seenCase)
		}
		if mergeTailer.requests["req-active"] != "c-extra" || mergeTailer.caseByID["c-extra"] == nil {
			r.Fatalf("t.requests[req-active] = %q, want c-extra", mergeTailer.requests["req-active"])
		}
		if mergeTailer.scoreTargets["req-fin"] != "c-mid" || mergeTailer.caseByID["c-mid"] == nil {
			r.Fatalf("t.scoreTargets[req-fin] = %q, want c-mid", mergeTailer.scoreTargets["req-fin"])
		}
		mergeTailer.applyEvents([]map[string]any{{
			"seq": int64(4), "phase": "formal", "request_id": "req-fin",
			"event_type": "score", "data": map[string]any{"category": "qa", "quality_state": "pass"},
		}})
		if stringField(mergeTailer.caseByID["c-mid"], "quality_state") != "pass" {
			r.Fatalf("score event for req-fin did not update c-mid after tryLoadInputs")
		}
	})
}

func TestPropUpgradeAndDownloadMutualExclusion(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(r *rapid.T) {
		stateDir := t.TempDir()
		dm := &DownloadManager{stateDir: stateDir, downloads: map[string]*downloadTask{}}
		jm := &JobManager{stateDir: stateDir, active: make(map[string]*activeJobEntry)}
		agent := &Agent{
			creds:     &Credentials{StateDir: stateDir},
			downloads: dm,
			jobs:      jm,
		}

		dlPreparing := 0
		jobPreparing := 0
		upgrading := false
		activeDownloads := map[string]bool{}
		activeJobs := map[string]bool{}

		hasAnyActive := func() bool {
			return dlPreparing > 0 || jobPreparing > 0 || len(activeDownloads) > 0 || len(activeJobs) > 0
		}

		steps := rapid.IntRange(6, 30).Draw(r, "steps")
		for step := range steps {
			act := rapid.IntRange(0, 7).Draw(r, fmt.Sprintf("act_%d", step))
			switch act {
			case 0:
				var insideCount int
				_, rpcErr := catchRPC(func() any {
					return agent.reqPrepGuard(&agent.downloadsPreparing, func() any {
						agent.upgradeMu.Lock()
						insideCount = agent.downloadsPreparing
						agent.upgradeMu.Unlock()
						return true
					})
				})
				if upgrading {
					if rpcErr == nil || rpcErr.Code != "upgrade_in_progress" {
						r.Fatalf("step %d: reqPrepGuard(dl) during upgrade = %+v, want upgrade_in_progress", step, rpcErr)
					}
				} else {
					if rpcErr != nil || insideCount != dlPreparing+1 {
						r.Fatalf("step %d: reqPrepGuard(dl) err=%+v inside=%d want %d", step, rpcErr, insideCount, dlPreparing+1)
					}
				}

			case 1:
				if rapid.Bool().Draw(r, fmt.Sprintf("incDL_%d", step)) {
					if !upgrading {
						agent.upgradeMu.Lock()
						agent.downloadsPreparing++
						agent.upgradeMu.Unlock()
						dlPreparing++
					}
				} else if dlPreparing > 0 {
					agent.upgradeMu.Lock()
					agent.downloadsPreparing--
					agent.upgradeMu.Unlock()
					dlPreparing--
				}

			case 2:
				id := fmt.Sprintf("dl-%d", step)
				st := rapid.SampledFrom([]string{"queued", "downloading", "preparing"}).Draw(r, fmt.Sprintf("dlSt_%d", step))
				dm.mu.Lock()
				dm.downloads[id] = &downloadTask{record: DownloadRecord{TaskID: id, State: st, FinishedAt: nil}}
				dm.mu.Unlock()
				activeDownloads[id] = true

			case 3:
				for id := range activeDownloads {
					now := time.Now().UTC().Format(time.RFC3339)
					doneState := rapid.SampledFrom([]string{"done", "failed", "cancelled"}).Draw(r, fmt.Sprintf("dlDone_%d", step))
					dm.mu.Lock()
					if tk := dm.downloads[id]; tk != nil {
						tk.mu.Lock()
						tk.record.State = doneState
						tk.record.FinishedAt = &now
						tk.mu.Unlock()
					}
					dm.mu.Unlock()
					delete(activeDownloads, id)
					break
				}

			case 4:
				if rapid.Bool().Draw(r, fmt.Sprintf("jobBegin_%d", step)) {
					if !upgrading {
						agent.upgradeMu.Lock()
						agent.jobsPreparing++
						agent.upgradeMu.Unlock()
						jobPreparing++
					} else {
						_, rpcErr := agent.invokeRPC(context.Background(), remote.MethodJobStart, json.RawMessage(`{}`))
						if rpcErr == nil || rpcErr.Code != "upgrade_in_progress" {
							r.Fatalf("step %d: job.start during upgrade = %+v, want upgrade_in_progress", step, rpcErr)
						}
					}
				} else if jobPreparing > 0 {
					agent.upgradeMu.Lock()
					agent.jobsPreparing--
					agent.upgradeMu.Unlock()
					jobPreparing--
				}

			case 5:
				if len(activeJobs) == 0 || rapid.Bool().Draw(r, fmt.Sprintf("addJob_%d", step)) {
					id := fmt.Sprintf("j-%d", step)
					jm.mu.Lock()
					jm.active[id] = &activeJobEntry{jobID: id}
					jm.mu.Unlock()
					activeJobs[id] = true
				} else {
					for id := range activeJobs {
						jm.mu.Lock()
						delete(jm.active, id)
						jm.mu.Unlock()
						delete(activeJobs, id)
						break
					}
				}

			case 6:
				agent.opts.UpgradeFetcher = func(context.Context, string, string) ([]byte, error) {
					return nil, context.Canceled
				}
				_, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), json.RawMessage(`{"version":"1.2.3"}`))
				switch {
				case hasAnyActive():
					if rpcErr == nil || rpcErr.Code != "run_active" {
						r.Fatalf("step %d: upgrade while active (dlPrep=%d activeDL=%d jobPrep=%d activeJobs=%d) = %+v, want run_active",
							step, dlPreparing, len(activeDownloads), jobPreparing, len(activeJobs), rpcErr)
					}
				case upgrading:
					if rpcErr == nil || rpcErr.Code != "upgrade_in_progress" {
						r.Fatalf("step %d: upgrade while upgrading = %+v, want upgrade_in_progress", step, rpcErr)
					}
				default:
					if rpcErr == nil || rpcErr.Code == "run_active" || rpcErr.Code == "upgrade_in_progress" {
						r.Fatalf("step %d: idle upgrade blocked unexpectedly: %+v", step, rpcErr)
					}
					agent.upgradeMu.Lock()
					agent.upgrading = true
					agent.upgradeMu.Unlock()
					upgrading = true
				}

			default:
				if upgrading && rapid.Bool().Draw(r, fmt.Sprintf("dlRPC_%d", step)) {
					_, rpcErr := agent.invokeRPC(context.Background(), remote.MethodNodeDownloadStart, json.RawMessage(`{}`))
					if rpcErr == nil || rpcErr.Code != "upgrade_in_progress" {
						r.Fatalf("step %d: download.start during upgrade = %+v, want upgrade_in_progress", step, rpcErr)
					}
				} else {
					agent.upgradeMu.Lock()
					agent.upgrading = false
					agent.upgradeMu.Unlock()
					upgrading = false
				}
			}

			agent.upgradeMu.Lock()
			gotDLPrep := agent.downloadsPreparing
			gotJobPrep := agent.jobsPreparing
			gotUpgrading := agent.upgrading
			agent.upgradeMu.Unlock()
			if gotDLPrep < 0 || gotDLPrep != dlPreparing {
				r.Fatalf("step %d: downloadsPreparing=%d, want %d", step, gotDLPrep, dlPreparing)
			}
			if gotJobPrep < 0 || gotJobPrep != jobPreparing {
				r.Fatalf("step %d: jobsPreparing=%d, want %d", step, gotJobPrep, jobPreparing)
			}
			if gotUpgrading != upgrading {
				r.Fatalf("step %d: upgrading=%v, want %v", step, gotUpgrading, upgrading)
			}
		}
	})
}
