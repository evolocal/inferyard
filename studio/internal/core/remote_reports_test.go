package core

import (
	"context"
	"encoding/json"
	"inferyard/studio/internal/remote"
	"path/filepath"
	"testing"
	"time"
)

func makeRemoteReportRaw(t *testing.T, runID, model string, tps float64) json.RawMessage {
	t.Helper()
	run := makeReportRunFixture(runID, model, `C:\Engines\llama-server.exe`, "llama.cpp", &tps)
	run["source"] = map[string]any{"run_id": runID, "path": `C:\Runs\` + runID}
	raw, err := json.Marshal(map[string]any{"schema_version": 3, "kind": "studio-report.v1", "runs": []any{run}})
	must(t, err)
	return raw
}

func setRemoteReportResponse(peer *mockNodePeer, raw json.RawMessage) {
	peer.setResponse(remote.MethodReportExport, map[string]any{"report": raw, "verified_from_raw": true})
}

func setRemoteReportMemory(t *testing.T, raw json.RawMessage, value any) json.RawMessage {
	t.Helper()
	var doc map[string]any
	must(t, json.Unmarshal(raw, &doc))
	dashboard := doc["runs"].([]any)[0].(map[string]any)["dashboard"].(map[string]any)
	dashboard["sampled_peak_rss_bytes"] = value
	if value == nil {
		dashboard["sampled_peak_rss_reason"] = "no_samples"
	}
	updated, err := json.Marshal(doc)
	must(t, err)
	return updated
}

func TestRemoteReportsIsolationComparisonAndOfflineRouting(t *testing.T) {
	ctx := context.Background()
	hub := newMockRemoteHub()
	peerA, peerB := newMockNodePeer("node-a", "windows/amd64"), newMockNodePeer("node-b", "windows/amd64")
	hub.peers[peerA.info.NodeID], hub.peers[peerB.info.NodeID] = peerA, peerB
	svc, workspace := newNodeTestService(t, hub)
	model := `C:\Models\Qwen3.gguf`
	setRemoteReportResponse(peerA, makeRemoteReportRaw(t, "run-a", model, 40))
	setRemoteReportResponse(peerB, makeRemoteReportRaw(t, "run-b", model, 80))
	_, apiErr := svc.SyncNodeReport(ctx, "node-a", "report-shared")
	mustAPI(t, apiErr)
	_, apiErr = svc.SyncNodeReport(ctx, "node-b", "report-shared")
	mustAPI(t, apiErr)

	rawA := setRemoteReportMemory(t, makeRemoteReportRaw(t, "run-a", model, 60), nil)
	setRemoteReportResponse(peerA, rawA)
	summaryA, apiErr := svc.SyncNodeReport(ctx, "node-a", "report-shared")
	if apiErr != nil || !summaryA.VerifiedFromRaw || !summaryA.SourceOnline || summaryA.CanResume || !summaryA.CanRerun {
		t.Fatalf("single-run imported summary must allow rerun only: %+v err=%v", summaryA, apiErr)
	}
	if _, err := svc.ResumeRemoteReport(ctx, "node-a", "report-shared"); err == nil || err.Details["reason"] != "not_resumable" {
		t.Fatalf("single-run report must reject resume: %+v", err)
	}
	peerA.setResponse(remote.MethodReportExport, map[string]any{
		"report": rawA, "verified_from_raw": true,
		"resumable_run_paths": []string{`C:\Runs\batch\runs\run-a`}, "rerunnable_run_paths": []string{`C:\Runs\run-a`},
	})
	summaryA, apiErr = svc.SyncNodeReport(ctx, "node-a", "report-shared")
	if apiErr != nil || !summaryA.CanResume || !summaryA.CanRerun {
		t.Fatalf("batch imported summary should allow resume: %+v err=%v", summaryA, apiErr)
	}
	mustExist(t, filepath.Join(filepath.Dir(svc.settingsPath), StudioDBFileName))
	for _, nodeID := range []string{"node-a", "node-b"} {
		if idx, idxErr := svc.RemoteReportIndex(nodeID, "report-shared"); idxErr != nil || idx == nil || len(idx.Runs) != 1 {
			t.Fatalf("sync missing or corrupt for %s: idx=%+v err=%v", nodeID, idx, idxErr)
		}
	}
	if listA, listErr := svc.remoteReportSummaries("node-a"); listErr != nil || len(listA) != 1 {
		t.Fatalf("sync is not idempotent for node-a: list=%+v err=%v", listA, listErr)
	}
	if meta, err := svc.RemoteReportMetadata("node-a", "report-shared"); err != nil || len(meta.RemoteRunPaths) != 1 || meta.RemoteRunPaths[0] != `C:\Runs\run-a` {
		t.Fatalf("opaque report path changed: %+v err=%v", meta, err)
	}
	if _, err := svc.SyncNodeReport(ctx, "node-a", "../escape"); err == nil || err.Code != "invalid_request" {
		t.Fatalf("path traversal accepted: %v", err)
	}
	if _, err := svc.RemoteReportIndex("node-a", "../report-shared"); err == nil || err.Code != "invalid_request" {
		t.Fatalf("index path traversal accepted: %v", err)
	}

	writeStudioReportFixture(t, filepath.Join(workspace, "reports"), "local-report", time.Now(), []map[string]any{
		makeReportRunFixture("run-local", "Qwen3.gguf", "/opt/llama-server", "llama.cpp", ptr(999.0)),
	})
	if all, err := svc.AllReports(); err != nil || len(all) != 3 {
		t.Fatalf("unified reports mismatch: reports=%+v err=%v", all, err)
	}
	if best, ok := svc.BestSpeedFor("Qwen3.gguf", "llama.cpp"); !ok || best.TokensPerSecond != 999 {
		t.Fatalf("local evidence polluted by imported remote reports: best=%+v ok=%v", best, ok)
	}

	cmp, apiErr := svc.CompareReports(summaryA.ReportRef, RemoteReportReference("node-b", "report-shared"))
	if apiErr != nil || len(cmp.Runs) != 1 || len(cmp.Cases) != 1 {
		t.Fatalf("comparison failed: %+v err=%v", cmp, apiErr)
	}
	pair := cmp.Runs[0]
	if pair.SpeedupRatio == nil || *pair.SpeedupRatio < 1.333 || *pair.SpeedupRatio > 1.334 || pair.Left.PeakMemoryBytes != nil ||
		pair.Right.PeakMemoryBytes == nil || cmp.Cases[0].Left == nil || cmp.Cases[0].Right == nil || cmp.Cases[0].CaseID != "c1" {
		t.Fatalf("comparison mismatch: pair=%+v case0=%+v", pair, cmp.Cases[0])
	}

	peerA.setResponse(remote.MethodJobStart, map[string]any{"job": map[string]any{"task_id": "job-a", "state": "starting"}})
	_, apiErr = svc.ResumeRemoteReport(ctx, "node-a", "report-shared")
	mustAPI(t, apiErr)
	if p := nodeRPCParams[map[string]any](t, peerA, remote.MethodJobStart); p["action"] != "resume" || p["from_run"] != `C:\Runs\batch\runs\run-a` {
		t.Fatalf("unexpected resume RPC params: %+v", p)
	}
	_, apiErr = svc.RerunRemoteReport(ctx, "node-a", "report-shared")
	mustAPI(t, apiErr)
	if p := nodeRPCParams[map[string]any](t, peerA, remote.MethodJobStart); p["action"] != "rerun" || p["remote_run_paths"].([]any)[0] != `C:\Runs\run-a` {
		t.Fatalf("unexpected rerun RPC params: %+v", p)
	}

	peerA.setConnected(false)
	svc.nodes.peerDisconnected("node-a")
	all, apiErr := svc.AllReports()
	mustAPI(t, apiErr)
	for _, sum := range all {
		if sum.NodeID == "node-a" && (sum.SourceOnline || sum.CanResume || sum.CanRerun) {
			t.Fatalf("offline report remains runnable: %+v", sum)
		}
	}
	if _, err := svc.ResumeRemoteReport(ctx, "node-a", "report-shared"); err == nil || err.Code != "node_offline" {
		t.Fatalf("offline resume accepted: %v", err)
	}
	if _, err := svc.RerunRemoteReport(ctx, "node-a", "report-shared"); err == nil || err.Code != "node_offline" {
		t.Fatalf("offline rerun accepted: %v", err)
	}
}

func TestRemoteAndLocalCleanupAreIndependent(t *testing.T) {
	ctx := context.Background()
	hub := newMockRemoteHub()
	peerA, peerB := newMockNodePeer("node-a", "linux/amd64"), newMockNodePeer("node-b", "linux/amd64")
	hub.peers[peerA.info.NodeID], hub.peers[peerB.info.NodeID] = peerA, peerB
	svc, workspace := newNodeTestService(t, hub)
	initTestWorkspaceMarker(t, workspace)
	for _, peer := range []*mockNodePeer{peerA, peerB} {
		setRemoteReportResponse(peer, makeRemoteReportRaw(t, "run-"+peer.info.NodeID, "Qwen3.gguf", 50))
		_, apiErr := svc.SyncNodeReport(ctx, peer.info.NodeID, "shared")
		mustAPI(t, apiErr)
	}
	writeStudioReportFixture(t, filepath.Join(workspace, "reports"), "local", time.Now(), []map[string]any{
		makeReportRunFixture("run-local", "Qwen3.gguf", "/opt/llama-server", "llama.cpp", ptr(25.0)),
	})
	_, apiErr := svc.CleanWorkspaceArtifacts()
	mustAPI(t, apiErr)
	mustNotExist(t, filepath.Join(workspace, "reports", "local"))
	for _, nodeID := range []string{"node-a", "node-b"} {
		if _, idxErr := svc.RemoteReportIndex(nodeID, "shared"); idxErr != nil {
			t.Fatalf("expected remote report %s preserved across local cleanup: %v", nodeID, idxErr)
		}
	}
	_, apiErr = svc.CleanRemoteReportCache("node-a")
	mustAPI(t, apiErr)
	if _, idxErr := svc.RemoteReportIndex("node-a", "shared"); idxErr == nil || idxErr.Code != "not_found" {
		t.Fatalf("expected node-a remote report removed, got %v", idxErr)
	}
	if _, idxErr := svc.RemoteReportIndex("node-b", "shared"); idxErr != nil {
		t.Fatalf("expected node-b remote report preserved, got %v", idxErr)
	}
	_, apiErr = svc.CleanRemoteReportCache()
	mustAPI(t, apiErr)
	if _, idxErr := svc.RemoteReportIndex("node-b", "shared"); idxErr == nil || idxErr.Code != "not_found" {
		t.Fatalf("expected all remote reports removed, got %v", idxErr)
	}
}
