package core

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"

	"pgregory.net/rapid"
)

func TestPropPolystrataBenchSampleClassifier(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		prefix := rapid.SampledFrom(append(slices.Clone(polystrataBenchSamplePrefixes), "other/dir/", "")).Draw(rt, "prefix")
		fname := rapid.SampledFrom([]string{"manifest.json", "events.jsonl", "studio.json", "run-result.json", "events.jsonl.gz"}).Draw(rt, "fname")
		hasSHA := rapid.Bool().Draw(rt, "hasSHA")
		isSym := rapid.Bool().Draw(rt, "isSym")

		relPath := prefix + fname
		fullPath := filepath.Join(root, filepath.FromSlash(relPath))
		propDAMkdir(t, filepath.Dir(fullPath))
		cleanPayload := []byte(`{"tps":50}` + "\n")
		if isSym {
			realFile := filepath.Join(root, "real-sample.json")
			mustWriteFile(t, realFile, cleanPayload, 0o600)
			if err := os.Symlink(realFile, fullPath); err != nil {
				rt.Fatalf("symlink sample: %v", err)
			}
		} else {
			mustWriteFile(t, fullPath, cleanPayload, 0o600)
		}

		inAllowedPrefix := slices.Contains(polystrataBenchSamplePrefixes, prefix)
		allowedName := fname == "manifest.json" || fname == "events.jsonl"
		wantAllowed := hasSHA && !isSym && inAllowedPrefix && allowedName
		err := verifyAssetTreeSafeOpts(root, true, nil, true, hasSHA)
		if gotAllowed := err == nil; gotAllowed != wantAllowed {
			rt.Fatalf("verifyAssetTreeSafeOpts(sha=%v, sym=%v, prefix=%q, fname=%q) allowed=%v, want %v (err=%v)",
				hasSHA, isSym, prefix, fname, gotAllowed, wantAllowed, err)
		}
	})
}

func TestPropDownloadRateSanitizationAndTerminalClear(t *testing.T) {
	specialFloats := []float64{math.NaN(), math.Inf(1), math.Inf(-1), -100.5, -0.0001, 0, 0.5, 50, 100, 150.5, 1e12}

	rapid.Check(t, func(rt *rapid.T) {
		rawVal := rapid.OneOf(
			rapid.SampledFrom(specialFloats),
			rapid.Float64Range(-1000, 1000),
		).Draw(rt, "rawVal")

		s := &Service{Bus: NewEventBus()}
		d := &downloadEntry{Task: DownloadTask{TaskId: "t1", Kind: "model", State: "downloading", Stage: "downloading"}}
		cb := s.newTransferProgressCallback(d, nil)
		cb(provisioning.TransferProgress{
			Event:          "transfer.progress",
			Stage:          "downloading",
			BytesPerSecond: &rawVal,
			Percent:        &rawVal,
		})

		gotRate := d.Task.BytesPerSecond
		if math.IsNaN(rawVal) || math.IsInf(rawVal, 0) || rawVal < 0 {
			if gotRate != nil {
				rt.Fatalf("rate for %v = %v, want nil", rawVal, *gotRate)
			}
		} else if gotRate == nil || *gotRate != rawVal {
			rt.Fatalf("rate for %v = %v, want %v", rawVal, gotRate, rawVal)
		}

		gotPct := d.Task.Percent
		if math.IsNaN(rawVal) || math.IsInf(rawVal, 0) {
			if gotPct != nil {
				rt.Fatalf("percent for %v = %v, want nil", rawVal, *gotPct)
			}
		} else if gotPct == nil || math.IsNaN(*gotPct) || *gotPct < 0 || *gotPct > 100 {
			rt.Fatalf("percent for %v = %v outside [0, 100]", rawVal, gotPct)
		}

		outcome := rapid.SampledFrom([]string{"done", "failed", "cancelled"}).Draw(rt, "outcome")
		var apiErr *ApiError
		if outcome == "failed" {
			apiErr = Err("internal_error")
		}
		d.Task.BytesPerSecond = ptr(999.0)
		s.mu.Lock()
		s.finishDownloadTaskLocked(d, outcome, apiErr)
		s.mu.Unlock()

		if d.Task.BytesPerSecond != nil {
			rt.Fatalf("finishDownloadTaskLocked(%s) left BytesPerSecond=%v, want nil", outcome, *d.Task.BytesPerSecond)
		}
		if d.Task.FinishedAt == nil || *d.Task.FinishedAt == "" {
			rt.Fatalf("finishDownloadTaskLocked(%s) left FinishedAt empty", outcome)
		}
	})
}

func TestPropDownloadOutputResolutionCollisions(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		canonRoot, err := canonical(root)
		if err != nil {
			rt.Fatalf("canonical root: %v", err)
		}
		base := "model-" + rapid.StringMatching(`[a-z0-9]{2,5}`).Draw(rt, "base")

		diskOccupied := map[string]bool{}
		activeOccupied := map[string]bool{}
		s := &Service{Bus: NewEventBus()}

		maxSlot := rapid.IntRange(1, 6).Draw(rt, "maxSlot")
		for n := 1; n <= maxSlot; n++ {
			cand := base
			if n > 1 {
				cand = fmt.Sprintf("%s-%d", base, n)
			}
			full := filepath.Join(canonRoot, cand)
			if rapid.Bool().Draw(rt, fmt.Sprintf("disk_%d", n)) {
				propDAMkdir(t, full)
				diskOccupied[cand] = true
			}
			st := rapid.SampledFrom([]string{"none", "downloading", "done", "failed", "cancelled"}).Draw(rt, fmt.Sprintf("dl_%d", n))
			if st != "none" {
				s.downloads = append(s.downloads, &downloadEntry{
					Task: DownloadTask{TaskId: fmt.Sprintf("dl-%d", n), State: st, OutDir: full},
				})
				if st == "downloading" {
					activeOccupied[cand] = true
				}
			}
		}

		wantAuto := ""
		for n := 1; n <= 1000; n++ {
			cand := base
			if n > 1 {
				cand = fmt.Sprintf("%s-%d", base, n)
			}
			if !diskOccupied[cand] && !activeOccupied[cand] {
				wantAuto = cand
				break
			}
		}
		gotName, gotDir, apiErr := s.downloadOutputLocked(root, "", base)
		if apiErr != nil || gotName != wantAuto || !sameFileOrPath(gotDir, filepath.Join(canonRoot, wantAuto)) {
			rt.Fatalf("auto downloadOutputLocked = (%q, %q, %+v), want (%q, nil)", gotName, gotDir, apiErr, wantAuto)
		}

		expName, _, expErr := s.downloadOutputLocked(root, base, "ignored")
		baseBusy := diskOccupied[base] || activeOccupied[base]
		if baseBusy {
			if expErr == nil || expErr.Code != "conflict" || expErr.Details["reason"] != "output_exists" {
				rt.Fatalf("explicit busy downloadOutputLocked = (%q, %+v), want conflict/output_exists", expName, expErr)
			}
		} else if expErr != nil || expName != base {
			rt.Fatalf("explicit free downloadOutputLocked = (%q, %+v), want (%q, nil)", expName, expErr, base)
		}
	})
}

func TestPropRemoteDownloadGatingAndSyncStateMachine(t *testing.T) {
	validAssetsJSON := json.RawMessage(`{"definition":"asset-scan.v1","roots":[],"models":[],"engines":[],"model_requests_sent":0}`)

	newIsolatedNM := func(t *testing.T, nodeID string, failPersist bool) (*NodeManager, *RemoteNodeRuntime, *fakeNodePeer) {
		t.Helper()
		base := t.TempDir()
		settingsPath := filepath.Join(base, "cfg", "settings.json")
		if failPersist {
			blocker := filepath.Join(base, "blocker")
			mustWriteFile(t, blocker, []byte("not-a-dir"), 0o600)
			settingsPath = filepath.Join(blocker, "settings.json")
		}
		peer := &fakeNodePeer{
			id:        nodeID,
			connected: true,
			info:      remote.NodePeerInfo{NodeID: nodeID, Platform: "linux/amd64"},
			handlers: map[string]func(any) (any, error){
				remote.MethodNodeAssetsScan: func(any) (any, error) {
					return map[string]any{"snapshot": validAssetsJSON}, nil
				},
				remote.MethodNodeDeviceCheck: func(any) (any, error) {
					return map[string]any{"snapshot": json.RawMessage(`{"hardware":{"memory_total_bytes":1024}}`)}, nil
				},
			},
		}
		hub := newFakeRemoteHub()
		hub.peers[nodeID] = peer
		svc := &Service{
			ctx:          context.Background(),
			Bus:          NewEventBus(),
			settingsPath: settingsPath,
		}
		rtNode := &RemoteNodeRuntime{NodeID: nodeID, Online: true}
		nm := &NodeManager{
			service:  svc,
			hub:      hub,
			records:  map[string]NodeRecord{nodeID: {NodeID: nodeID, Hostname: "h1", Transport: NodeTransportMTLS}},
			runtimes: map[string]*RemoteNodeRuntime{nodeID: rtNode},
			done:     make(chan struct{}),
		}
		t.Cleanup(func() {
			nm.close()
			svc.dbs.studio.close(true)
		})
		return nm, rtNode, peer
	}

	t.Run("upsert_non_regression_and_sync_prune", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			nm, nodeRT, peer := newIsolatedNM(t, "node-a", false)

			termState := rapid.SampledFrom([]string{"done", "failed", "cancelled"}).Draw(rt, "termState")
			freshID := "fresh-" + rapid.StringMatching(`[a-z0-9]{3,6}`).Draw(rt, "freshID")
			viaList := rapid.Bool().Draw(rt, "viaList")

			nodeRT.mu.Lock()
			upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: "stale-dl", State: "downloading"})
			upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: "term-dl", State: termState})
			upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: "active-dl", State: "downloading"})

			if updated, _ := upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: "term-dl", State: "downloading"}); updated {
				rt.Fatalf("upsertNodeDownload regressed terminal state %q to downloading", termState)
			}
			if updated, _ := upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: "active-dl", State: "queued"}); updated {
				rt.Fatalf("upsertNodeDownload regressed downloading task to queued")
			}
			nodeRT.mu.Unlock()

			listPayload := []RemoteDownloadTask{{TaskID: "active-dl", State: "downloading"}}
			if viaList {
				listPayload = append(listPayload, RemoteDownloadTask{TaskID: freshID, State: "done"})
			} else {
				nm.ingestRemoteDownload("node-a", RemoteDownloadTask{TaskID: freshID, State: "done"})
				nm.bg.Wait()
			}
			peer.mu.Lock()
			peer.handlers[remote.MethodNodeDownloadList] = func(any) (any, error) {
				return map[string]any{"downloads": listPayload}, nil
			}
			peer.mu.Unlock()

			nm.syncNodeDownloads(context.Background(), "node-a")

			nodeRT.mu.Lock()
			present := map[string]RemoteDownloadTask{}
			for _, d := range nodeRT.Downloads {
				present[d.TaskID] = d
			}
			nodeRT.mu.Unlock()

			if _, ok := present["stale-dl"]; ok {
				rt.Fatalf("stale unseen non-terminal download was not pruned by syncNodeDownloads")
			}
			for _, mustKeep := range []string{"term-dl", "active-dl", freshID} {
				if _, ok := present[mustKeep]; !ok {
					rt.Fatalf("download %q was erroneously pruned", mustKeep)
				}
			}
			if present["term-dl"].State != termState {
				rt.Fatalf("terminal task state changed from %q to %q", termState, present["term-dl"].State)
			}
			if !viaList {
				nodeRT.mu.Lock()
				applied := nodeRT.appliedAssetsSeq
				nodeRT.mu.Unlock()
				if applied == 0 {
					rt.Fatalf("completed ingestRemoteDownload did not trigger background asset refresh")
				}
			}
		})
	})

	t.Run("monotonic_scan_seq_and_persist_rollback", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			failPersist := rapid.Bool().Draw(rt, "failPersist")
			nm, nodeRT, peer := newIsolatedNM(t, "node-b", failPersist)

			nm.mu.RLock()
			origRec := nm.records["node-b"]
			nm.mu.RUnlock()

			for step := 1; step <= 3; step++ {
				snapJSON := json.RawMessage(fmt.Sprintf(`{"definition":"asset-scan.v1","roots":[],"models":[],"engines":[],"model_requests_sent":0,"total_model_bytes":%d}`, step*100))
				peer.mu.Lock()
				peer.handlers[remote.MethodNodeAssetsScan] = func(any) (any, error) {
					return map[string]any{"snapshot": snapJSON}, nil
				}
				peer.mu.Unlock()

				_, apiErr := nm.refreshNodeAssets(context.Background(), "node-b", false)
				if failPersist {
					if apiErr == nil {
						rt.Fatalf("expected persist error when persistLocked fails")
					}
					nodeRT.mu.Lock()
					applied := nodeRT.appliedAssetsSeq
					nodeRT.mu.Unlock()
					nm.mu.RLock()
					recAfter := nm.records["node-b"]
					nm.mu.RUnlock()
					if applied != 0 || !reflect.DeepEqual(recAfter, origRec) {
						rt.Fatalf("persist failure did not rollback cleanly: applied=%d", applied)
					}
					return
				}
				if apiErr != nil {
					rt.Fatalf("refreshNodeAssets step %d failed: %+v", step, apiErr)
				}
				nodeRT.mu.Lock()
				gotApplied := nodeRT.appliedAssetsSeq
				nodeRT.mu.Unlock()
				if gotApplied != uint64(step) {
					rt.Fatalf("appliedAssetsSeq = %d, want %d", gotApplied, step)
				}
			}

			nodeRT.mu.Lock()
			latestSnap := append(json.RawMessage(nil), nodeRT.AssetsSnapshot.Snapshot...)
			savedScanSeq := nodeRT.assetsScanSeq
			nodeRT.assetsScanSeq = 0
			nodeRT.mu.Unlock()

			peer.mu.Lock()
			peer.handlers[remote.MethodNodeAssetsScan] = func(any) (any, error) {
				return map[string]any{
					"snapshot": json.RawMessage(`{"definition":"asset-scan.v1","roots":[],"models":[],"engines":[],"model_requests_sent":0,"total_model_bytes":999999}`),
				}, nil
			}
			peer.mu.Unlock()
			_, _ = nm.refreshNodeAssets(context.Background(), "node-b", false)

			nodeRT.mu.Lock()
			afterStaleSnap := append(json.RawMessage(nil), nodeRT.AssetsSnapshot.Snapshot...)
			nodeRT.assetsScanSeq = savedScanSeq
			nodeRT.mu.Unlock()
			if string(afterStaleSnap) != string(latestSnap) {
				rt.Fatalf("stale scan with lower scanSeq overwrote AssetsSnapshot: %s -> %s", latestSnap, afterStaleSnap)
			}
		})
	})

	_ = time.Second
}
