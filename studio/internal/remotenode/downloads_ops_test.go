package remotenode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

func TestDownloadValidationConflictsAndCancel(t *testing.T) {
	// 1. validateHFEndpoint
	for _, ok := range []any{nil, "https://hf-mirror.com", "https://mirror.example:8443/prefix"} {
		if err := validateHFEndpoint(ok); err != nil {
			t.Fatalf("expected valid hf_endpoint %v, got %+v", ok, err)
		}
	}
	for _, bad := range []any{"", "http://hf-mirror.com", "https://user@hf-mirror.com", "https://hf-mirror.com?a=1", "https://hf-mirror.com#x", "https://hf-mirror.com:99999", 123} {
		if err := validateHFEndpoint(bad); err == nil {
			t.Fatalf("expected invalid hf_endpoint for %v", bad)
		}
	}

	// 2. validateSafeOutputNameForOS (Unix + Windows reserved names)
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a:b", " leading"} {
		if err := validateSafeOutputNameForOS(bad, "linux"); err == nil {
			t.Fatalf("expected invalid output name for %q", bad)
		}
	}
	for _, badWin := range []string{"CON", "nul.gguf", "LPT1", "model.", "model "} {
		if err := validateSafeOutputNameForOS(badWin, "windows"); err == nil {
			t.Fatalf("expected invalid Windows output name for %q", badWin)
		}
	}

	// 3. planDownloadTask: model, binary engine, managed_venv + upgrade guards
	stateDir := t.TempDir()
	dbRef := &agentDBRef{stateDir: stateDir}
	defer dbRef.Close()
	receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: dbRef})
	jobsActive := false
	dm := &DownloadManager{
		stateDir: stateDir, receipts: receipts, hasActiveJobs: func() bool { return jobsActive },
		downloads: map[string]*downloadTask{},
	}
	defer dm.Close()

	// Model download with custom HF mirror
	rec, plan, rpcErr := dm.planDownloadTask(map[string]any{
		"kind": "model", "title": "Qwen", "source": "huggingface",
		"source_url":  "https://hf-mirror.com/org/repo/blob/main/qwen-q4.gguf",
		"hf_endpoint": "https://hf-mirror.com",
	})
	if rpcErr != nil || rec.Kind != "model" || filepath.Base(plan.destination) != "qwen-q4" {
		t.Fatalf("plan model failed: rec=%+v plan=%+v err=%+v", rec, plan, rpcErr)
	}
	// Model rejects upgrade/replace_path
	if _, _, err := dm.planDownloadTask(map[string]any{
		"kind": "model", "title": "Qwen", "source": "huggingface",
		"source_url": "https://huggingface.co/org/repo/blob/main/a.gguf", "upgrade": true,
	}); err == nil {
		t.Fatalf("expected model upgrade=true to be rejected")
	}
	// Managed venv rejects CLI flag injection in packages
	if _, _, err := dm.planDownloadTask(map[string]any{
		"kind": "engine", "title": "mlx", "install_mode": "managed_venv",
		"family": "mlx-lm", "release_id": "v1", "packages": []any{"--index-url=https://evil"},
	}); err == nil {
		t.Fatalf("expected flag-like package to be rejected")
	}

	// Managed venv upgrade validates installation.json + venv python + idle guards
	ws, _ := loadWorkspaces(dbRef, stateDir)
	engDir := filepath.Join(ws, "engines", "mlx-lm-v1")
	venvPy := filepath.Join(engDir, "venv", "bin", "python3")
	if runtime.GOOS == "windows" {
		venvPy = filepath.Join(engDir, "venv", "Scripts", "python.exe")
	}
	_ = os.MkdirAll(filepath.Dir(venvPy), 0o755)
	_ = os.WriteFile(venvPy, []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(filepath.Join(engDir, "installation.json"), []byte(`{"family":"mlx-lm"}`), 0o644)

	upgParams := map[string]any{
		"kind": "engine", "title": "mlx", "install_mode": "managed_venv",
		"family": "mlx-lm", "release_id": "v1", "upgrade": true, "replace_path": engDir, "packages": []any{"mlx-lm"},
	}
	jobsActive = true
	if _, _, err := dm.planDownloadTask(upgParams); err == nil || err.Code != "run_active" {
		t.Fatalf("expected run_active on engine upgrade, got %+v", err)
	}
	jobsActive = false
	_, upgPlan, rpcErr := dm.planDownloadTask(upgParams)
	if rpcErr != nil || !upgPlan.preserveDestination || !upgPlan.managed || resolvePathLikePython(upgPlan.destination) != resolvePathLikePython(engDir) {
		t.Fatalf("managed_venv upgrade plan failed: plan=%+v err=%+v", upgPlan, rpcErr)
	}

	// 4. Start + Cancel against a slow local HTTP server under -race
	startedReq := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case startedReq <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	client, err := provisioning.NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
	if err != nil {
		t.Fatalf("NewHTTPClientWithTransport: %v", err)
	}
	var evMu sync.Mutex
	var states []string
	dm.httpClient = client
	dm.onEvent = func(f remote.ControlV2Frame) {
		var p struct {
			Download DownloadRecord `json:"download"`
		}
		if json.Unmarshal(f.Data, &p) == nil {
			evMu.Lock()
			states = append(states, p.Download.State)
			evMu.Unlock()
		}
	}
	// Use a binary engine download targeting srv.URL (PrepareEngine will fail or cancel cleanly).
	dlRec, rpcErr := dm.Start(map[string]any{
		"task_id": "dl-1", "kind": "engine", "title": "llama", "source": "github",
		"source_url": srv.URL + "/llama.zip", "family": "llama-cpp", "release_id": "b1",
	})
	if rpcErr != nil || dlRec.TaskID != "dl-1" {
		t.Fatalf("DownloadManager.Start: %+v err=%+v", dlRec, rpcErr)
	}
	// Duplicate task_id rejected with conflict
	if _, err := dm.Start(map[string]any{
		"task_id": "dl-1", "kind": "engine", "title": "llama", "source": "github",
		"source_url": srv.URL + "/llama.zip", "family": "llama-cpp", "release_id": "b2",
	}); err == nil || err.Code != "conflict" {
		t.Fatalf("expected conflict on duplicate task_id, got %+v", err)
	}
	cancelled, rpcErr := dm.Cancel("dl-1")
	if rpcErr != nil || (cancelled.State != "cancelled" && cancelled.State != "failed") || cancelled.FinishedAt == nil {
		t.Fatalf("Cancel dl-1: %+v err=%+v", cancelled, rpcErr)
	}
	if len(dm.List()) != 1 {
		t.Fatalf("expected 1 download in List(), got %d", len(dm.List()))
	}
}

func TestWorkspaceCleanAssetDeleteAndReportExport(t *testing.T) {
	hub := startTestHub(t)
	stateDir := t.TempDir()
	pairTestNode(t, hub, stateDir)
	agent, err := NewAgent(AgentOptions{StateDir: stateDir, CLIVersion: "1.0.0"})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	defer agent.Close()

	ws, _ := loadWorkspaces(agent.dbRef, stateDir)
	modelsDir := filepath.Join(ws, "models")
	enginesDir := filepath.Join(ws, "engines")
	_ = os.MkdirAll(modelsDir, 0o755)
	_ = os.MkdirAll(enginesDir, 0o755)

	// 1. node.asset_delete: rejects outside roots, traversal, symlink, sealed evidence; deletes managed model & managed venv with site-packages manifest.json.
	outsideFile := filepath.Join(t.TempDir(), "outside.gguf")
	_ = os.WriteFile(outsideFile, []byte("x"), 0o644)
	if _, rpcErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{"target":`+mustJSON(outsideFile)+`}`), true); rpcErr == nil || rpcErr.Message != "asset_delete_outside_allowed_roots" {
		t.Fatalf("expected outside_allowed_roots, got %+v", rpcErr)
	}
	// Protected evidence marker refused in model directory
	evModel := filepath.Join(modelsDir, "sealed-model")
	_ = os.MkdirAll(evModel, 0o755)
	_ = os.WriteFile(filepath.Join(evModel, "manifest.json"), []byte(`{}`), 0o644)
	if _, rpcErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{"target":`+mustJSON(evModel)+`}`), true); rpcErr == nil || rpcErr.Message != "asset_delete_protected_evidence" {
		t.Fatalf("expected asset_delete_protected_evidence, got %+v", rpcErr)
	}
	_ = os.RemoveAll(evModel)

	// Symlink refused
	if runtime.GOOS != "windows" {
		symModel := filepath.Join(modelsDir, "sym-model")
		_ = os.Symlink(outsideFile, symModel)
		if _, rpcErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{"target":`+mustJSON(symModel)+`}`), true); rpcErr == nil || rpcErr.Message != "asset_delete_symlink_refused" {
			t.Fatalf("expected asset_delete_symlink_refused, got %+v", rpcErr)
		}
		_ = os.Remove(symModel)
	}

	// Managed venv engine containing site-packages/pkg/manifest.json deletes cleanly
	venvEng := filepath.Join(enginesDir, "mlx-lm-del")
	pkgManifest := filepath.Join(venvEng, "venv", "lib", "python3.12", "site-packages", "pkg", "manifest.json")
	_ = os.MkdirAll(filepath.Dir(pkgManifest), 0o755)
	_ = os.WriteFile(filepath.Join(venvEng, "installation.json"), []byte(`{"family":"mlx-lm"}`), 0o644)
	_ = os.WriteFile(pkgManifest, []byte(`{}`), 0o644)
	if res, rpcErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{"kind":"engine","target":`+mustJSON(venvEng)+`}`), true); rpcErr != nil || res.(map[string]any)["deleted"] != true || isExistingDir(venvEng) {
		t.Fatalf("expected managed venv delete to succeed: res=%+v err=%+v", res, rpcErr)
	}

	// Managed model with source.json deletes whole parent unit when deleting inner gguf
	modUnit := filepath.Join(modelsDir, "qwen-unit")
	_ = os.MkdirAll(modUnit, 0o755)
	_ = os.WriteFile(filepath.Join(modUnit, "source.json"), []byte(`{}`), 0o644)
	innerGGUF := filepath.Join(modUnit, "qwen.gguf")
	_ = os.WriteFile(innerGGUF, []byte("weights"), 0o644)
	if _, rpcErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{"kind":"model","target":`+mustJSON(innerGGUF)+`}`), true); rpcErr != nil || isExistingDir(modUnit) {
		t.Fatalf("expected managed model unit delete to remove parent dir: err=%+v", rpcErr)
	}

	// 2. workspace.clean: cleans artifacts, completed job dirs, export-* reports, inactive engine logs & stopped services; protects extra_roots overlap.
	_ = os.MkdirAll(filepath.Join(ws, "results", "run-old"), 0o755)
	_ = os.MkdirAll(filepath.Join(ws, "logs"), 0o755)
	inactiveLog := filepath.Join(ws, "logs", "engine-old.log")
	_ = os.WriteFile(inactiveLog, []byte("old"), 0o644)
	exportDir := filepath.Join(stateDir, "reports", "export-1")
	_ = os.MkdirAll(exportDir, 0o755)
	stoppedSvcDir := filepath.Join(stateDir, servicesDirName, "svc-dead")
	_ = os.MkdirAll(stoppedSvcDir, 0o700)
	_ = agent.receipts.UpsertService(ServiceRecord{ServiceID: "svc-dead", Status: "stopped"})

	// Protected extra root overlapping ws/results must block clean
	_ = withAgentDBCtx(agent.dbRef, stateDir, true, func(ctx context.Context, db *agentDB) error {
		return db.SetConfigKV(ctx, kvKeyModelRoots, mustJSON([]string{filepath.Join(ws, "results")}))
	})
	if _, rpcErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{}`), false); rpcErr == nil || rpcErr.Message != "workspace_cleanup_protected_root" {
		t.Fatalf("expected workspace_cleanup_protected_root, got %+v", rpcErr)
	}
	_ = withAgentDBCtx(agent.dbRef, stateDir, true, func(ctx context.Context, db *agentDB) error {
		return db.SetConfigKV(ctx, kvKeyModelRoots, `[]`)
	})

	cleanRes, rpcErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{}`), false)
	if rpcErr != nil {
		t.Fatalf("workspace.clean failed: %+v", rpcErr)
	}
	removed := cleanRes.(map[string]any)["removed"].([]string)
	if len(removed) < 3 || isExistingDir(exportDir) || isExistingDir(stoppedSvcDir) || isPlainRegularFile(inactiveLog) {
		t.Fatalf("workspace.clean left expected targets behind: removed=%v", removed)
	}

	// 3. report.export: reads valid studio.json + provenance.json, enforces allowed root guards
	repDir := filepath.Join(stateDir, "reports", "rep-exp")
	runDir := filepath.Join(stateDir, "jobs", "j1", "results", "run-1")
	_ = os.MkdirAll(repDir, 0o700)
	_ = os.MkdirAll(runDir, 0o700)
	_ = os.WriteFile(filepath.Join(repDir, "studio.json"), testStudioReportJSON("run-1", runDir), 0o600)
	_ = writeAtomicPrivateJSON(filepath.Join(repDir, "provenance.json"), map[string]any{"verified_from_raw": true, "exclusivity": "exclusive"})

	expRes, rpcErr := agent.handleReportExport(context.Background(), json.RawMessage(`{"remote_report_id":"rep-exp"}`))
	if rpcErr != nil {
		t.Fatalf("handleReportExport: %+v", rpcErr)
	}
	em := expRes.(map[string]any)
	if em["verified_from_raw"] != true || em["verification"] != "raw_evidence" || em["exclusivity"] != "exclusive" {
		t.Fatalf("unexpected report.export result: %+v", em)
	}
	if _, rpcErr := agent.handleReportExport(context.Background(), json.RawMessage(`{"remote_report_id":"../escape"}`)); rpcErr == nil {
		t.Fatalf("expected invalid report_id to fail")
	}
	if _, rpcErr := agent.handleReportExport(context.Background(), json.RawMessage(`{"report_path":`+mustJSON(t.TempDir())+`}`)); rpcErr == nil || !strings.Contains(rpcErr.Message, "outside_allowed_roots") {
		t.Fatalf("expected outside_allowed_roots, got %+v", rpcErr)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
