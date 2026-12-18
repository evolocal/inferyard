package core

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/evidence"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRemoteReportCachingInvalidationAndCachedIndex(t *testing.T) {
	ctx := context.Background()
	hub := newMockRemoteHub()
	peer := newMockNodePeer("node-cache", "linux/amd64")
	hub.peers[peer.info.NodeID] = peer
	svc, workspace := newNodeTestService(t, hub)

	const repID = "rep-cache-1"
	ref := RemoteReportReference("node-cache", repID)
	setRemoteReportResponse(peer, makeRemoteReportRaw(t, "run-r1", "Qwen3-32B.gguf", 42.5))
	_, apiErr := svc.SyncNodeReport(ctx, "node-cache", repID)
	mustAPI(t, apiErr)

	// Cold AllReports primes both remote report and remote meta caches.
	all, apiErr := svc.AllReports()
	mustAPI(t, apiErr)
	if len(all) != 1 || all[0].ReportRef != ref || len(all[0].RunSummaries) != 1 || *all[0].RunSummaries[0].OutputTPS != 42.5 {
		t.Fatalf("unexpected AllReports cold result: %+v", all)
	}

	// CachedReportIndex must serve remote:// hits directly from cache.
	cachedIdx, ok := svc.CachedReportIndex(ref)
	if !ok || cachedIdx == nil || len(cachedIdx.Runs) != 1 || *cachedIdx.Runs[0].Dashboard.Throughput.OutputTokensPerSecond != 42.5 {
		t.Fatalf("expected CachedReportIndex hit for %s, got ok=%v idx=%+v", ref, ok, cachedIdx)
	}
	// Mutating the returned copy must not pollute the cached entry.
	*cachedIdx.Runs[0].Dashboard.Throughput.OutputTokensPerSecond = 9999.0
	cachedIdx2, ok := svc.CachedReportIndex(ref)
	if !ok || *cachedIdx2.Runs[0].Dashboard.Throughput.OutputTokensPerSecond != 42.5 {
		t.Fatalf("cached remote report was mutated: %+v", cachedIdx2)
	}

	// Invalid/traversal remote references must never hit cache.
	for _, badRef := range []string{"remote://node-cache/../escape", "remote://node-cache/a/b", "remote://../rep"} {
		if idx, hit := svc.CachedReportIndex(badRef); hit || idx != nil {
			t.Fatalf("expected miss for bad remote ref %q, got hit=%v", badRef, hit)
		}
	}

	// Re-syncing updated remote report updates studio.db and refreshes CachedReportIndex.
	updatedRaw := makeRemoteReportRaw(t, "run-r1", "Qwen3-32B.gguf", 88.25)
	setRemoteReportResponse(peer, updatedRaw)
	_, apiErr = svc.SyncNodeReport(ctx, "node-cache", repID)
	mustAPI(t, apiErr)

	all2, apiErr := svc.AllReports()
	mustAPI(t, apiErr)
	if len(all2) != 1 || *all2[0].RunSummaries[0].OutputTPS != 88.25 {
		t.Fatalf("expected refreshed TPS=88.25, got %+v", all2)
	}
	if idx3, hit := svc.CachedReportIndex(ref); !hit || *idx3.Runs[0].Dashboard.Throughput.OutputTokensPerSecond != 88.25 {
		t.Fatalf("expected repopulated CachedReportIndex with 88.25, got hit=%v idx=%+v", hit, idx3)
	}

	// Clearing remote report cache evicts studio.db and CachedReportIndex.
	_, apiErr = svc.CleanRemoteReportCache("node-cache")
	mustAPI(t, apiErr)
	if _, hit := svc.CachedReportIndex(ref); hit {
		t.Fatal("expected CachedReportIndex miss after deletion")
	}
	if _, err := svc.RemoteReportIndex("node-cache", repID); err == nil || err.Code != "not_found" {
		t.Fatalf("expected not_found after deletion, got %+v", err)
	}
	all3, apiErr := svc.AllReports()
	mustAPI(t, apiErr)
	if len(all3) != 0 {
		t.Fatalf("expected 0 reports after deleting remote report, got %d", len(all3))
	}

	// Legacy on-disk studio.json fallback still invalidates on modification and deletion.
	legacyStudioPath := filepath.Join(workspace, "remote_reports", "node-cache", "rep-legacy", "studio.json")
	legacyMetaPath := filepath.Join(workspace, "remote_reports", "node-cache", "rep-legacy", "import_meta.json")
	legacyRef := RemoteReportReference("node-cache", "rep-legacy")
	mustWriteFile(t, legacyStudioPath, makeRemoteReportRaw(t, "run-leg", "Qwen3-32B.gguf", 33.0), 0o600)
	mustWriteJSON(t, legacyMetaPath, RemoteReportImportMeta{
		NodeID: "node-cache", NodeName: "node-cache", Platform: "linux/amd64", RemoteReportID: "rep-legacy",
		RemoteRunIDs: []string{"run-leg"}, RemoteRunPaths: []string{"/runs/run-leg"}, VerifiedFromRaw: true, ImportedAt: time.Now().UTC(),
	}, 0o600)
	if _, err := svc.AllReports(); err != nil {
		t.Fatal(err)
	}
	if idxLeg, hit := svc.CachedReportIndex(legacyRef); !hit || *idxLeg.Runs[0].Dashboard.Throughput.OutputTokensPerSecond != 33.0 {
		t.Fatalf("expected legacy CachedReportIndex hit 33.0, got hit=%v idx=%+v", hit, idxLeg)
	}
	mustWriteFile(t, legacyStudioPath, makeRemoteReportRaw(t, "run-leg", "Qwen3-32B.gguf", 66.0), 0o600)
	future := time.Now().Add(2 * time.Second)
	must(t, os.Chtimes(legacyStudioPath, future, future))
	if _, hit := svc.CachedReportIndex(legacyRef); hit {
		t.Fatal("expected legacy CachedReportIndex miss after studio.json modification")
	}
}

func TestRemoteReportMetadataRejectsLeafSymlink(t *testing.T) {
	hub := newMockRemoteHub()
	peer := newMockNodePeer("node-symlink", "linux/amd64")
	hub.peers[peer.info.NodeID] = peer
	svc, workspace := newNodeTestService(t, hub)

	const repID = "rep-symlink-1"
	dir := filepath.Join(workspace, "remote_reports", "node-symlink", repID)
	metaPath := filepath.Join(dir, "import_meta.json")
	mustWriteFile(t, filepath.Join(dir, "studio.json"), makeRemoteReportRaw(t, "run-sym", "Qwen3-32B.gguf", 51.0), 0o600)
	mustWriteJSON(t, metaPath, RemoteReportImportMeta{
		NodeID: "node-symlink", NodeName: "node-symlink", Platform: "linux/amd64", RemoteReportID: repID,
		RemoteRunIDs: []string{"run-sym"}, RemoteRunPaths: []string{"/runs/run-sym"}, VerifiedFromRaw: true, ImportedAt: time.Now().UTC(),
	}, 0o600)

	// Warm metadata and list caches first.
	if _, err := svc.RemoteReportMetadata("node-symlink", repID); err != nil {
		t.Fatalf("expected initial RemoteReportMetadata success, got %+v", err)
	}
	if all, err := svc.AllReports(); err != nil || len(all) != 1 {
		t.Fatalf("expected 1 report before symlink replacement, got len=%d err=%+v", len(all), err)
	}

	// Replace import_meta.json with a symlink pointing outside the managed dir.
	outsidePath := filepath.Join(t.TempDir(), "outside_import_meta.json")
	raw, err := os.ReadFile(metaPath)
	must(t, err)
	mustWriteFile(t, outsidePath, raw, 0o600)
	must(t, os.Remove(metaPath))
	must(t, os.Symlink(outsidePath, metaPath))

	if _, metaErr := svc.RemoteReportMetadata("node-symlink", repID); metaErr == nil || metaErr.Code != "report_unreadable" {
		t.Fatalf("expected report_unreadable for symlinked import_meta.json, got %+v", metaErr)
	}
	if all, listErr := svc.AllReports(); listErr != nil || len(all) != 0 {
		t.Fatalf("expected 0 reports when import_meta.json is symlinked, got len=%d err=%+v", len(all), listErr)
	}
}

func writeParityRunFixture(t *testing.T, dir, runID string, sealed, compress bool, durationOnly bool) {
	t.Helper()
	inputs := map[string]any{
		"schema_version": 3, "evidence_layout_version": 2, "run_id": runID,
		"documents": map[string]any{
			"run": map[string]any{"payload": map[string]any{
				"run_id": runID, "kind": "run", "diagnostic": false, "trial_id": "t1", "relation": "initial",
			}},
			"config": map[string]any{"payload": map[string]any{
				"model":  map[string]any{"display_name": "Qwen3-14B", "local_path": "/models/qwen3.gguf"},
				"engine": map[string]any{"adapter": "prism_llama_server_v1", "family": "llama-cpp", "backend": "metal", "served_model": "qwen3"},
			}},
			"bundle": map[string]any{"payload": map[string]any{
				"bundle_id": "zh-core",
				"cases": []map[string]any{
					{"case_id": "c1", "category": "qa", "prompt": "long prompt 1", "reference_answer": "ref 1"},
					{"case_id": "c2", "category": "math", "prompt": "long prompt 2", "reference_answer": "ref 2"},
					{"case_id": "c3", "category": "svg", "prompt": "draw pelican", "reference_answer": ""},
				},
			}},
			"selection": map[string]any{"payload": map[string]any{"case_ids": []string{"c1", "c2", "c3"}}},
			"plan":      map[string]any{"payload": map[string]any{"trials": []map[string]any{{"trial_id": "t1"}, {"trial_id": "t2"}}}},
		},
	}
	mustWriteJSON(t, filepath.Join(dir, "inputs.json"), inputs, 0o600)
	if sealed {
		mustWriteJSON(t, filepath.Join(dir, "manifest.json"), map[string]any{
			"schema_version": 3, "evidence_layout_version": 2, "run_id": runID, "sealed": true,
		}, 0o600)
	}
	var b strings.Builder
	seq := 1
	emit := func(eventType, reqID, ts, data string) {
		fmt.Fprintf(&b, `{"seq":%d,"utc":%q,"phase":"formal","event_type":%q,"request_id":%s,"data":{%s}}`+"\n", seq, ts, eventType, reqID, data)
		seq++
	}
	if durationOnly {
		emit("duration_started", "null", "2026-12-01T00:00:00Z", ``)
	}
	for i, cid := range []string{"c1", "c2", "c3"} {
		req := fmt.Sprintf(`"req-%d"`, i+1)
		emit("request_started", req, fmt.Sprintf("2026-12-01T00:00:%02dZ", i+1), fmt.Sprintf(`"case_id":%q,"plan_index":%d`, cid, i))
		for k := range 8 {
			emit("content", req, fmt.Sprintf("2026-12-01T00:00:%02dZ", i+1), fmt.Sprintf(`"text":"token-%d with \"score\" word "`, k))
		}
		emit("request_finished", req, fmt.Sprintf("2026-12-01T00:00:%02dZ", i+2), `"execution_state":"completed"`)
		qs := "pass"
		if cid == "c2" {
			qs = "fail"
		} else if cid == "c3" {
			qs = "not_applicable"
		}
		emit("score", req, fmt.Sprintf("2026-12-01T00:00:%02dZ", i+2), fmt.Sprintf(`"category":"qa","quality_state":%q`, qs))
	}
	if durationOnly {
		emit("duration_closed", "null", "2026-12-01T00:01:00Z", `"reason":"user_cancelled"`)
	}
	emit("run_stopped", "null", "2026-12-01T00:02:00Z", `"reason":"plan_finished"`)

	if compress {
		var gz strings.Builder
		w := gzip.NewWriter(&gz)
		_, err := w.Write([]byte(b.String()))
		must(t, err)
		must(t, w.Close())
		mustWriteFile(t, filepath.Join(dir, "events.jsonl.gz"), []byte(gz.String()), 0o600)
	} else {
		mustWriteFile(t, filepath.Join(dir, "events.jsonl"), []byte(b.String()), 0o600)
	}
}

func TestFastHistoryScanMatchesLegacyScanPlainAndGzip(t *testing.T) {
	s := testService(t)
	root := t.TempDir()
	cases := []struct {
		name         string
		sealed       bool
		compress     bool
		durationOnly bool
	}{
		{name: "plain_sealed", sealed: true, compress: false, durationOnly: false},
		{name: "gzip_sealed", sealed: true, compress: true, durationOnly: false},
		{name: "plain_duration_resumable", sealed: false, compress: false, durationOnly: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(root, tc.name)
			writeParityRunFixture(t, dir, "run-"+tc.name, tc.sealed, tc.compress, tc.durationOnly)
			_, sigs, _, valid := s.lookupCachedRunScan(dir, "")
			if !valid {
				t.Fatalf("lookupCachedRunScan invalid for %s", tc.name)
			}
			fastEntry, okFast := s.scanRunMiss(dir, "", sigs)
			if !okFast {
				t.Fatalf("scanRunMiss failed for %s", tc.name)
			}
			s.caches.clearAll()
			r, err := evidence.ReadRun(dir, "")
			must(t, err)
			legacyEntry, okLegacy := s.scanRunLegacy(r, dir, "", sigs)
			if !okLegacy {
				t.Fatalf("scanRunLegacy failed for %s", tc.name)
			}
			if !reflect.DeepEqual(fastEntry, legacyEntry) {
				t.Fatalf("fast scan mismatch vs legacy:\nfast:   %+v\nlegacy: %+v", fastEntry, legacyEntry)
			}
		})
	}

	// Verify corrupt JSONL, non-increasing seq, bad phase type, and escaped duplicate seq are rejected.
	badCases := []struct {
		name string
		line string
	}{
		{"bad_seq", `{"seq":2,"utc":"2026-12-01T00:00:02Z","phase":"run","event_type":"content","request_id":"r1","data":{"text":"dup"}}`},
		{"bad_phase_type", `{"seq":3,"phase":3,"event_type":"content"}`},
		{"escaped_duplicate_seq", `{"seq":3,"s\u0065q":1,"event_type":"content"}`},
	}
	for _, bc := range badCases {
		t.Run(bc.name, func(t *testing.T) {
			badDir := filepath.Join(root, bc.name)
			writeParityRunFixture(t, badDir, "run-"+bc.name, true, false, false)
			mustWriteFile(t, filepath.Join(badDir, "events.jsonl"), []byte(
				`{"seq":2,"utc":"2026-12-01T00:00:01Z","phase":"run","event_type":"request_started","request_id":"r1","data":{"case_id":"c1"}}`+"\n"+
					bc.line+"\n",
			), 0o600)
			if _, ok := s.scanRunCached(badDir, ""); ok {
				t.Fatalf("expected %s event line to be rejected", bc.name)
			}
		})
	}
}

func TestSweepCacheInvalidationAndLiveActiveTransition(t *testing.T) {
	env := newSweepStoreEnv(t, "", 1, 0)
	s := env.s
	rec := sweepFixture("sw_live", "2026-12-01T10:00:00Z")
	rec.State = SweepStateRunning
	mustAPI(t, s.saveSweep(&rec))

	// Inactive -> cached on-disk "running" must surface live as "interrupted".
	list1, skipped, apiErr := s.ListSweepsStatus()
	mustAPI(t, apiErr)
	if skipped != 0 || len(list1) != 1 || list1[0].State != SweepStateInterrupted {
		t.Fatalf("inactive running sweep must report interrupted, got %+v", list1)
	}

	// Activate sweep in memory -> same cached file must now report "running" live!
	s.mu.Lock()
	s.activeSweep, s.activeSweepNode = rec.ID, LocalNodeID
	s.mu.Unlock()
	list2, _, apiErr := s.ListSweepsStatus()
	mustAPI(t, apiErr)
	if len(list2) != 1 || list2[0].State != SweepStateRunning {
		t.Fatalf("active running sweep must report running from cached record, got %+v", list2)
	}

	// Deactivate and save completed -> saveSweep must invalidate cache immediately.
	s.mu.Lock()
	s.activeSweep, s.activeSweepNode = "", ""
	s.mu.Unlock()
	rec.State = SweepStateCompleted
	mustAPI(t, s.saveSweep(&rec))

	list3, _, apiErr := s.ListSweepsStatus()
	mustAPI(t, apiErr)
	if len(list3) != 1 || list3[0].State != SweepStateCompleted {
		t.Fatalf("saved completed sweep must invalidate cache, got %+v", list3)
	}
}

func TestExclusivityCacheInvalidationOnRecord(t *testing.T) {
	ws := t.TempDir()
	svc := newCleanupSvc(t, t.TempDir(), ws)
	reportsRoot := filepath.Join(ws, "reports")
	writeStudioReportFixture(t, reportsRoot, "rep-excl", time.Now().UTC(), []map[string]any{
		makeReportRunFixture("run-excl-1", "Qwen3.gguf", "/opt/llama-server", "llama.cpp", ptr(55.0)),
	})

	// Prime cache with initial state (empty).
	if got := svc.ReportExclusivity("rep-excl"); got != ExclusivityUnknown {
		t.Fatalf("initial exclusivity = %q, want unknown", got)
	}

	// Record run exclusivity -> cache must invalidate.
	svc.recordRunExclusivity("run-excl-1", ExclusivityExclusive)
	if got := svc.ReportExclusivity("rep-excl"); got != ExclusivityExclusive {
		t.Fatalf("after recordRunExclusivity = %q, want exclusive", got)
	}

	// Record report exclusivity with external -> cache must invalidate immediately.
	svc.recordRunExclusivity("run-excl-1", ExclusivityExternal)
	svc.recordReportExclusivity("rep-excl", []string{"run-excl-1"})
	if got := svc.ReportExclusivity("rep-excl"); got != ExclusivityExternal {
		t.Fatalf("after recordReportExclusivity = %q, want external", got)
	}
	res := svc.ReportExclusivities([]ReportSummary{{ReportId: "rep-excl", RunIds: []string{"run-excl-1"}}})
	if res["rep-excl"] != ExclusivityExternal {
		t.Fatalf("ReportExclusivities = %+v, want external", res)
	}
}

var _ = json.Valid
