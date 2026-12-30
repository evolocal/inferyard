package remotenode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/store"
	"pgregory.net/rapid"
)

func TestPropCleanupBlocksSymlinkAncestorsAndCorruptOwnerDB(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()
	seq := 0

	rapid.Check(t, func(r *rapid.T) {
		seq++
		root := filepath.Join(baseDir, fmt.Sprintf("case-%d", seq))
		stateDir := filepath.Join(root, "state")
		wsDir := filepath.Join(root, "ws")
		outsideDir := filepath.Join(root, "outside")
		for _, d := range []string{stateDir, wsDir, outsideDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				r.Fatalf("mkdir %s: %v", d, err)
			}
		}

		subName := rapid.StringMatching(`[a-z]{3,8}`).Draw(r, "subName")
		leafName := rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(r, "leafName")
		insideState := filepath.Join(stateDir, subName, leafName)
		insideWS := filepath.Join(wsDir, subName, leafName)

		if err := checkNoSymlinkAncestors(insideState, stateDir, "workspace_cleanup_symlink_refused"); err != nil {
			r.Fatalf("clean stateDir target %q rejected: %+v", insideState, err)
		}
		if err := checkNoSymlinkAncestors(insideWS, wsDir, "workspace_cleanup_symlink_refused"); err != nil {
			r.Fatalf("clean ws target %q rejected: %+v", insideWS, err)
		}

		if runtime.GOOS != "windows" {
			symParent := filepath.Join(wsDir, "sym-"+subName)
			if err := os.Symlink(outsideDir, symParent); err != nil {
				r.Fatalf("symlink ancestor: %v", err)
			}
			symTarget := filepath.Join(symParent, leafName)
			if err := checkNoSymlinkAncestors(symTarget, wsDir, "workspace_cleanup_symlink_refused"); err == nil || err.Message != "workspace_cleanup_symlink_refused" {
				r.Fatalf("symlink ancestor target %q got err=%+v, want workspace_cleanup_symlink_refused", symTarget, err)
			}

			symState := filepath.Join(root, "sym-jobs-state")
			_ = os.MkdirAll(symState, 0o700)
			if err := os.Symlink(outsideDir, filepath.Join(symState, jobsDirName)); err != nil {
				r.Fatalf("symlink jobsDir: %v", err)
			}
			symRef := &agentDBRef{stateDir: symState}
			symAgent := &Agent{
				creds:    &Credentials{StateDir: symState},
				dbRef:    symRef,
				receipts: NewReceiptStore(ReceiptStoreOptions{StateDir: symState, DBRef: symRef}),
				jobs:     &JobManager{stateDir: symState, dbRef: symRef, active: make(map[string]*activeJobEntry)},
			}
			_, rpcErr := symAgent.handleAssetOrWorkspaceClean(json.RawMessage(`{}`), false)
			_ = symRef.Close()
			if rpcErr == nil || rpcErr.Message != "workspace_cleanup_symlink_refused" {
				r.Fatalf("handleAssetOrWorkspaceClean on symlink jobsDir = %+v, want workspace_cleanup_symlink_refused", rpcErr)
			}
		}

		dbState := rapid.IntRange(0, 4).Draw(r, "dbState")
		if dbState == 2 && runtime.GOOS == "windows" {
			dbState = 4
		}
		withPrepJSON := rapid.Bool().Draw(r, "withPrepJSON")
		dbPath := filepath.Join(wsDir, store.WorkspaceDBFileName)
		logsDir := filepath.Join(wsDir, "logs")
		resultsSub := filepath.Join(wsDir, "results", "r1")
		if err := os.MkdirAll(logsDir, 0o700); err != nil {
			r.Fatalf("mkdir logs: %v", err)
		}
		if err := os.MkdirAll(resultsSub, 0o700); err != nil {
			r.Fatalf("mkdir results: %v", err)
		}
		activeLogName := fmt.Sprintf("engine-%d.log", seq)
		activeLogPath := filepath.Join(logsDir, activeLogName)
		if err := os.WriteFile(activeLogPath, []byte("live engine log"), 0o600); err != nil {
			r.Fatalf("write active log: %v", err)
		}
		if withPrepJSON {
			if err := os.WriteFile(filepath.Join(wsDir, "preparation.json"), []byte(`{"kind":"community_init.v1"}`), 0o600); err != nil {
				r.Fatalf("write preparation.json: %v", err)
			}
		}

		ref := &agentDBRef{stateDir: stateDir}
		defer func() { _ = ref.Close() }()
		if err := setConfigKVJSON(ref, stateDir, kvKeyWorkspace, map[string]any{"path": wsDir, "previous": []string{}}); err != nil {
			r.Fatalf("setConfigKVJSON: %v", err)
		}
		agent := &Agent{
			creds:    &Credentials{StateDir: stateDir},
			dbRef:    ref,
			receipts: NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: ref}),
			jobs:     &JobManager{stateDir: stateDir, dbRef: ref, active: make(map[string]*activeJobEntry)},
		}

		switch dbState {
		case 0:
			logs, rpcErr := activeWorkspaceOwnerLogs(wsDir, nil)
			if rpcErr != nil || len(logs) != 0 {
				r.Fatalf("absent workspace.db got logs=%v err=%+v, want empty nil", logs, rpcErr)
			}
		case 1:
			wdb, err := store.OpenWorkspaceDB(wsDir, store.OpenOptions{RootDir: wsDir, AllowDeleteFallback: true})
			if err != nil {
				r.Fatalf("OpenWorkspaceDB: %v", err)
			}
			ownerRaw, _ := json.Marshal(map[string]any{"pid": 0, "start_ticks": 0, "log_file": activeLogName})
			if err := wdb.UpsertServiceOwner(context.Background(), store.ServiceOwnerRow{
				ServiceID: "svc-owner-1",
				IsPrimary: true,
				OwnerJSON: string(ownerRaw),
			}); err != nil {
				_ = wdb.Close()
				r.Fatalf("UpsertServiceOwner: %v", err)
			}
			_ = wdb.Close()
			logs, rpcErr := activeWorkspaceOwnerLogs(wsDir, nil)
			if rpcErr != nil {
				r.Fatalf("valid workspace.db failed: %+v", rpcErr)
			}
			if _, kept := logs[activeLogName]; !kept {
				r.Fatalf("valid workspace.db missed active log %q: %v", activeLogName, logs)
			}
			if !withPrepJSON {
				if _, cleanErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{}`), false); cleanErr != nil {
					r.Fatalf("clean on valid workspace.db failed: %+v", cleanErr)
				}
				if !isPlainRegularFile(activeLogPath) {
					r.Fatalf("clean deleted active workspace.db owner log %q", activeLogPath)
				}
			}
		case 2:
			if err := os.Symlink(filepath.Join(outsideDir, "fake.db"), dbPath); err != nil {
				r.Fatalf("symlink workspace.db: %v", err)
			}
			if _, rpcErr := activeWorkspaceOwnerLogs(wsDir, nil); rpcErr == nil || rpcErr.Message != "workspace_cleanup_symlink_refused" {
				r.Fatalf("symlink workspace.db got %+v, want workspace_cleanup_symlink_refused", rpcErr)
			}
			if _, cleanErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{}`), false); cleanErr == nil {
				r.Fatalf("clean succeeded on symlink workspace.db (withPrepJSON=%v)", withPrepJSON)
			}
			if !isPlainRegularFile(activeLogPath) || !isExistingDir(resultsSub) {
				r.Fatalf("clean deleted workspace files despite symlink workspace.db (withPrepJSON=%v)", withPrepJSON)
			}
		case 3:
			if err := os.MkdirAll(dbPath, 0o700); err != nil {
				r.Fatalf("mkdir workspace.db: %v", err)
			}
			if _, rpcErr := activeWorkspaceOwnerLogs(wsDir, nil); rpcErr == nil || rpcErr.Message != "workspace_db_not_regular" {
				r.Fatalf("directory workspace.db got %+v, want workspace_db_not_regular", rpcErr)
			}
			if _, cleanErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{}`), false); cleanErr == nil {
				r.Fatalf("clean succeeded on directory workspace.db (withPrepJSON=%v)", withPrepJSON)
			}
			if !isPlainRegularFile(activeLogPath) || !isExistingDir(resultsSub) {
				r.Fatalf("clean deleted workspace files despite directory workspace.db (withPrepJSON=%v)", withPrepJSON)
			}
		default:
			if err := os.WriteFile(dbPath, []byte("corrupt-sqlite-bytes-!@#$"), 0o600); err != nil {
				r.Fatalf("write corrupt workspace.db: %v", err)
			}
			if _, rpcErr := activeWorkspaceOwnerLogs(wsDir, nil); rpcErr == nil || rpcErr.Code != "operation_failed" {
				r.Fatalf("corrupt workspace.db got %+v, want operation_failed", rpcErr)
			}
			if _, cleanErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{}`), false); cleanErr == nil {
				r.Fatalf("clean succeeded on corrupt workspace.db (withPrepJSON=%v)", withPrepJSON)
			}
			if !isPlainRegularFile(activeLogPath) || !isExistingDir(resultsSub) {
				r.Fatalf("clean deleted workspace files despite corrupt workspace.db (withPrepJSON=%v)", withPrepJSON)
			}
		}
	})
}

func TestPropReportAndServiceLogConfinementSymlinkAndRedaction(t *testing.T) {
	t.Parallel()
	validStudioJSON := testStudioReportJSON("20261220T000020Z-seed", "/tmp/seed-run")

	baseDir := t.TempDir()
	seq := 0

	rapid.Check(t, func(r *rapid.T) {
		seq++
		root := filepath.Join(baseDir, fmt.Sprintf("rep-%d", seq))
		stateDir := filepath.Join(root, "state")
		wsDir := filepath.Join(root, "ws")
		outsideDir := filepath.Join(root, "outside")
		for _, d := range []string{
			filepath.Join(stateDir, "reports"),
			filepath.Join(stateDir, servicesDirName),
			filepath.Join(wsDir, "logs"),
			outsideDir,
		} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				r.Fatalf("mkdir %s: %v", d, err)
			}
		}

		ref := &agentDBRef{stateDir: stateDir}
		defer func() { _ = ref.Close() }()
		if err := setConfigKVJSON(ref, stateDir, kvKeyWorkspace, map[string]any{"path": wsDir, "previous": []string{}}); err != nil {
			r.Fatalf("setConfigKVJSON: %v", err)
		}
		receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: ref})
		agent := &Agent{
			creds:    &Credentials{StateDir: stateDir},
			dbRef:    ref,
			receipts: receipts,
			jobs:     &JobManager{stateDir: stateDir, dbRef: ref, active: make(map[string]*activeJobEntry)},
		}

		jobID := fmt.Sprintf("job-exp-%d", seq)
		fakeRun := filepath.Join(outsideDir, "forged-run")
		if err := os.MkdirAll(fakeRun, 0o700); err != nil {
			r.Fatalf("mkdir fakeRun: %v", err)
		}
		if err := os.WriteFile(filepath.Join(fakeRun, "inputs.json"), []byte(`{}`), 0o600); err != nil {
			r.Fatalf("write inputs.json: %v", err)
		}
		jobDoc, _ := json.Marshal(map[string]any{"job_id": jobID, "state": "done", "evidence_dir": fakeRun})
		if err := withAgentDBCtx(ref, stateDir, true, func(ctx context.Context, db *agentDB) error {
			return db.UpsertRemoteJobsBatch(ctx, []remoteJobRow{{JobID: jobID, State: "done", JobJSON: string(jobDoc)}})
		}); err != nil {
			r.Fatalf("UpsertRemoteJobsBatch: %v", err)
		}
		exportParams, _ := json.Marshal(map[string]any{"report_id": jobID})
		if _, rpcErr := agent.handleReportExport(context.Background(), exportParams); rpcErr == nil || rpcErr.Message != "run_path_outside_allowed_roots" {
			r.Fatalf("handleReportExport on forged out-of-root job evidence_dir got %+v, want run_path_outside_allowed_roots", rpcErr)
		}

		nEntries := rapid.IntRange(1, 6).Draw(r, "nEntries")
		var wantValidPaths []string
		reportsRoot := filepath.Join(stateDir, "reports")
		for i := range nEntries {
			kind := rapid.IntRange(0, 3).Draw(r, fmt.Sprintf("repKind_%d", i))
			if runtime.GOOS == "windows" && kind >= 2 {
				kind = 1
			}
			subDir := filepath.Join(reportsRoot, fmt.Sprintf("r-%02d", i))
			switch kind {
			case 0:
				if err := os.MkdirAll(subDir, 0o700); err != nil {
					r.Fatalf("mkdir valid report: %v", err)
				}
				marker := filepath.Join(subDir, "studio.json")
				if err := os.WriteFile(marker, validStudioJSON, 0o600); err != nil {
					r.Fatalf("write studio.json: %v", err)
				}
				wantValidPaths = append(wantValidPaths, marker)
			case 1:
				if err := os.MkdirAll(subDir, 0o700); err != nil {
					r.Fatalf("mkdir corrupt report: %v", err)
				}
				if err := os.WriteFile(filepath.Join(subDir, "studio.json"), []byte("{corrupt"), 0o600); err != nil {
					r.Fatalf("write corrupt studio.json: %v", err)
				}
			case 2:
				extRep := filepath.Join(outsideDir, fmt.Sprintf("ext-rep-%d", i))
				_ = os.MkdirAll(extRep, 0o700)
				_ = os.WriteFile(filepath.Join(extRep, "studio.json"), validStudioJSON, 0o600)
				if err := os.Symlink(extRep, subDir); err != nil {
					r.Fatalf("symlink report subdir: %v", err)
				}
			default:
				if err := os.MkdirAll(subDir, 0o700); err != nil {
					r.Fatalf("mkdir sym-marker report: %v", err)
				}
				extFile := filepath.Join(outsideDir, fmt.Sprintf("ext-studio-%d.json", i))
				_ = os.WriteFile(extFile, validStudioJSON, 0o600)
				if err := os.Symlink(extFile, filepath.Join(subDir, "studio.json")); err != nil {
					r.Fatalf("symlink studio.json: %v", err)
				}
			}
		}

		listAny, listErr := catchRPC(func() any { return agent.handleReportList() })
		if listErr != nil {
			r.Fatalf("handleReportList failed on mixed valid/corrupt/symlink entries: %+v", listErr)
		}
		gotEntries := listAny.(map[string]any)["reports"].([]reportListEntry)
		gotPaths := make([]string, len(gotEntries))
		for i, e := range gotEntries {
			gotPaths[i] = e.Path
		}
		if !slices.Equal(gotPaths, wantValidPaths) {
			r.Fatalf("handleReportList paths = %v, want %v", gotPaths, wantValidPaths)
		}

		if runtime.GOOS != "windows" {
			symState := filepath.Join(root, "sym-state")
			_ = os.MkdirAll(symState, 0o700)
			if err := os.Symlink(outsideDir, filepath.Join(symState, "reports")); err != nil {
				r.Fatalf("symlink reportsRoot: %v", err)
			}
			symAgent := &Agent{creds: &Credentials{StateDir: symState}}
			if _, rpcErr := catchRPC(func() any { return symAgent.handleReportList() }); rpcErr == nil {
				r.Fatal("handleReportList accepted symlinked reportsRoot")
			}
		}

		skTok := "sk-" + rapid.StringMatching(`[A-Za-z0-9]{12,20}`).Draw(r, "skTok")
		hfTok := "hf_1" + rapid.StringMatching(`[A-Za-z0-9]{11,19}`).Draw(r, "hfTok")
		bearerTok := rapid.StringMatching(`[A-Za-z0-9]{14,22}`).Draw(r, "bearerTok")

		svcID := fmt.Sprintf("svc-%d", seq)
		var allowedLogPath string
		if rapid.Bool().Draw(r, "inWSLogs") {
			allowedLogPath = filepath.Join(wsDir, "logs", "engine-live.log")
		} else {
			svcDir := filepath.Join(stateDir, servicesDirName, svcID)
			_ = os.MkdirAll(svcDir, 0o700)
			allowedLogPath = filepath.Join(svcDir, "engine.log")
		}
		logPayload := fmt.Sprintf("boot ok\nAuthorization: Bearer %s\nkey=%s token=%s\nready\n", bearerTok, skTok, hfTok)
		if err := os.WriteFile(allowedLogPath, []byte(logPayload), 0o600); err != nil {
			r.Fatalf("write allowed log: %v", err)
		}
		if err := receipts.UpsertService(ServiceRecord{ServiceID: svcID, Status: "running", LogPath: allowedLogPath}); err != nil {
			r.Fatalf("UpsertService(allowed): %v", err)
		}
		logRes, logErr := catchRPC(func() any { return agent.handleServiceLogs(map[string]any{"service_id": svcID}) })
		if logErr != nil {
			r.Fatalf("handleServiceLogs(allowed) failed: %+v", logErr)
		}
		returnedLogs := logRes.(map[string]any)["logs"].(string)
		for _, secret := range []string{skTok, hfTok, bearerTok} {
			if strings.Contains(returnedLogs, secret) {
				r.Fatalf("handleServiceLogs leaked secret %q in %q", secret, returnedLogs)
			}
		}
		if !strings.Contains(returnedLogs, "boot ok") || !strings.Contains(returnedLogs, "ready") {
			r.Fatalf("handleServiceLogs dropped non-secret log content: %q", returnedLogs)
		}

		outFile := filepath.Join(outsideDir, "secret.log")
		_ = os.WriteFile(outFile, []byte("TOP_SECRET"), 0o600)
		outSvc := fmt.Sprintf("svc-out-%d", seq)
		_ = receipts.UpsertService(ServiceRecord{ServiceID: outSvc, Status: "running", LogPath: outFile})
		if _, rpcErr := catchRPC(func() any { return agent.handleServiceLogs(map[string]any{"service_id": outSvc}) }); rpcErr == nil || rpcErr.Message != "log_path_outside_allowed_roots" {
			r.Fatalf("out-of-root LogPath got %+v, want log_path_outside_allowed_roots", rpcErr)
		}

		dirLogPath := filepath.Join(wsDir, "logs", "dir-not-file")
		_ = os.MkdirAll(dirLogPath, 0o700)
		if _, err := readLogTail(dirLogPath, 1024); err == nil {
			r.Fatal("readLogTail accepted directory path")
		}
		dirSvc := fmt.Sprintf("svc-dir-%d", seq)
		_ = receipts.UpsertService(ServiceRecord{ServiceID: dirSvc, Status: "running", LogPath: dirLogPath})
		if _, rpcErr := catchRPC(func() any { return agent.handleServiceLogs(map[string]any{"service_id": dirSvc}) }); rpcErr == nil {
			r.Fatal("handleServiceLogs accepted directory LogPath")
		}

		if runtime.GOOS != "windows" {
			symLogPath := filepath.Join(wsDir, "logs", "sym-engine.log")
			if err := os.Symlink(outFile, symLogPath); err != nil {
				r.Fatalf("symlink log: %v", err)
			}
			if _, err := readLogTail(symLogPath, 1024); err == nil {
				r.Fatal("readLogTail accepted symlink path")
			}
			symSvc := fmt.Sprintf("svc-sym-%d", seq)
			_ = receipts.UpsertService(ServiceRecord{ServiceID: symSvc, Status: "running", LogPath: symLogPath})
			if _, rpcErr := catchRPC(func() any { return agent.handleServiceLogs(map[string]any{"service_id": symSvc}) }); rpcErr == nil {
				r.Fatal("handleServiceLogs accepted symlink LogPath")
			}
		}
	})
}
