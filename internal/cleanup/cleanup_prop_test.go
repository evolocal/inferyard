package cleanup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/store"

	"pgregory.net/rapid"
)

// TestPropCollectMatrixStoppedServicesFailsClosed covers INF-696-cleanup-03.
func TestPropCollectMatrixStoppedServicesFailsClosed(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "mxsvc-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		servicesDir := filepath.Join(dir, "services")
		if err := os.MkdirAll(servicesDir, 0o755); err != nil {
			rt.Fatal(err)
		}

		n := rapid.IntRange(1, 6).Draw(rt, "n_services")
		type svcSpec struct {
			dir        string
			status     string
			pid        int64
			startTicks int64
			outcome    int // 0=same ticks, 1=diff ticks, 2=ErrNotExist, 3=service_process_unavailable, 4=ErrPermission
		}
		specs := make([]svcSpec, n)
		pidOutcomes := make(map[int]func() (int64, error), n)
		usedPIDs := make(map[int64]bool)

		for i := 0; i < n; i++ {
			name := fmt.Sprintf("svc-%d", i)
			svcDir := filepath.Join(servicesDir, name)
			if err := os.MkdirAll(svcDir, 0o755); err != nil {
				rt.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(svcDir, "engine.log"), []byte("log-data"), 0o600); err != nil {
				rt.Fatal(err)
			}

			status := rapid.SampledFrom([]string{"stopped", "exited", "running", "starting", ""}).Draw(rt, fmt.Sprintf("status_%d", i))
			useStateField := rapid.Bool().Draw(rt, fmt.Sprintf("use_state_%d", i))
			pidKind := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("pid_kind_%d", i))
			var pid int64
			switch pidKind {
			case 0:
				pid = -1
			case 1:
				pid = 0
			default:
				pid = int64(10000 + i*10 + rapid.IntRange(1, 9).Draw(rt, fmt.Sprintf("pid_off_%d", i)))
				for usedPIDs[pid] {
					pid++
				}
				usedPIDs[pid] = true
			}
			ticksKind := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("ticks_kind_%d", i))
			var ticks int64
			switch ticksKind {
			case 0:
				ticks = -1
			case 1:
				ticks = 0
			default:
				ticks = rapid.Int64Range(1, 1_000_000).Draw(rt, fmt.Sprintf("ticks_%d", i))
			}
			outcome := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("outcome_%d", i))

			rec := map[string]any{
				"pid":         pid,
				"start_ticks": ticks,
			}
			if useStateField {
				rec["state"] = status
			} else {
				rec["status"] = status
			}
			raw, err := json.Marshal(rec)
			if err != nil {
				rt.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(svcDir, "receipt.json"), raw, 0o600); err != nil {
				rt.Fatal(err)
			}

			specs[i] = svcSpec{dir: svcDir, status: status, pid: pid, startTicks: ticks, outcome: outcome}
			if pid > 0 {
				tVal := ticks
				oVal := outcome
				pidOutcomes[int(pid)] = func() (int64, error) {
					switch oVal {
					case 0:
						return tVal, nil
					case 1:
						return tVal + 777, nil
					case 2:
						return 0, os.ErrNotExist
					case 3:
						return 0, &evidence.PreflightError{Code: "service_process_unavailable"}
					default:
						return 0, os.ErrPermission
					}
				}
			}
		}

		ticksFn := func(pid int) (int64, error) {
			if fn, ok := pidOutcomes[pid]; ok {
				return fn()
			}
			return 0, os.ErrNotExist
		}

		gotTargets, err := collectMatrixStoppedServices(servicesDir, ticksFn)
		if err != nil {
			rt.Fatalf("collectMatrixStoppedServices failed: %v", err)
		}
		gotSet := make(map[string]bool, len(gotTargets))
		for _, item := range gotTargets {
			gotSet[item.path] = true
		}

		for _, sp := range specs {
			isStopped := sp.status == "stopped" || sp.status == "exited"
			// Fail-closed invariant: non-positive PID or StartTicks ALWAYS keeps service protected.
			possiblyAlive := isProcessPossiblyAlive(sp.pid, sp.startTicks, ticksFn)
			if (sp.pid <= 0 || sp.startTicks <= 0) && !possiblyAlive {
				rt.Fatalf("isProcessPossiblyAlive(%d, %d) returned false; must fail closed", sp.pid, sp.startTicks)
			}
			wantIncluded := isStopped && !possiblyAlive
			if gotSet[sp.dir] != wantIncluded {
				rt.Fatalf("svc=%+v: included=%v, want %v (possiblyAlive=%v)", sp, gotSet[sp.dir], wantIncluded, possiblyAlive)
			}
		}
	})
}

// TestPropCleanWorkspaceHostLockAndDirtyAdmission covers INF-696-cleanup-04.
func TestPropCleanWorkspaceHostLockAndDirtyAdmission(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "wsadm-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		ws := filepath.Join(dir, "ws")
		if err := os.MkdirAll(filepath.Join(ws, "candidates", "c1"), 0o755); err != nil {
			rt.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(ws, "logs"), 0o755); err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1"}`), 0o600); err != nil {
			rt.Fatal(err)
		}
		candFile := filepath.Join(ws, "candidates", "c1", "artifact.json")
		if err := os.WriteFile(candFile, []byte(`{"ok":true}`), 0o600); err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, "logs", "engine-old.log"), []byte("old"), 0o600); err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, "logs", "engine-owner.json"), []byte(`{"pid":99991,"start_ticks":123,"log_file":"engine-old.log"}`), 0o600); err != nil {
			rt.Fatal(err)
		}

		lockDir := filepath.Join(dir, "lockdir")
		if err := os.MkdirAll(lockDir, 0o700); err != nil {
			rt.Fatal(err)
		}
		lockPath := filepath.Join(lockDir, hostlock.LockFileName)
		statePath := filepath.Join(lockDir, hostlock.StateFileName)

		// Verify resolveHostLockPaths pairs explicit lockPath with sibling StateFileName.
		gotLock, gotState, err := resolveHostLockPaths(lockPath)
		if err != nil || gotLock != lockPath || gotState != statePath {
			rt.Fatalf("resolveHostLockPaths(%q) = (%q, %q, %v), want (%q, %q, nil)", lockPath, gotLock, gotState, err, lockPath, statePath)
		}

		dryRun := rapid.Bool().Draw(rt, "dry_run")
		scope := rapid.SampledFrom([]string{ScopeIntermediates, ScopeAll}).Draw(rt, "scope")
		// hostState: 0=idle+clean, 1=idle+dirty, 2=held+clean, 3=held+dirty
		hostState := rapid.IntRange(0, 3).Draw(rt, "host_state")

		var holder *hostlock.Lock
		if hostState != 0 {
			lk, err := hostlock.Acquire(lockPath, statePath)
			if err != nil {
				rt.Fatalf("Acquire setup lock: %v", err)
			}
			if hostState == 1 || hostState == 3 {
				if _, err := lk.MarkDirty("run-dirty", "http://127.0.0.1:8080", 7001, 8001, "req-1", "run"); err != nil {
					_ = lk.Release()
					rt.Fatalf("MarkDirty: %v", err)
				}
			}
			if hostState == 1 {
				if err := lk.Release(); err != nil {
					rt.Fatalf("Release dirty lock: %v", err)
				}
			} else {
				holder = lk
				rt.Cleanup(func() { _ = holder.Release() })
			}
		}

		var sawLockedDuringClean bool
		ticksFn := func(pid int) (int64, error) {
			held, pErr := hostlock.ProbeLock(lockPath)
			if pErr == nil && held {
				sawLockedDuringClean = true
			}
			return 0, os.ErrNotExist
		}

		res, runErr := cleanWorkspace(Options{
			Workspace:         ws,
			Scope:             scope,
			DryRun:            dryRun,
			Yes:               true,
			HostLockPath:      lockPath,
			ProcessStartTicks: ticksFn,
		})

		switch hostState {
		case 0: // idle + clean
			if runErr != nil {
				rt.Fatalf("idle+clean dryRun=%v scope=%s failed: %v", dryRun, scope, runErr)
			}
			if dryRun {
				if res.RemovedCount != 0 {
					rt.Fatalf("dry-run removed %d items, want 0", res.RemovedCount)
				}
				if _, err := os.Stat(candFile); err != nil {
					rt.Fatalf("dry-run deleted candidate file: %v", err)
				}
			} else {
				if !sawLockedDuringClean {
					rt.Fatalf("non-dry-run cleanWorkspace did not hold exclusive hostlock during execution")
				}
				if held, pErr := hostlock.ProbeLock(lockPath); pErr != nil || held {
					rt.Fatalf("hostlock not released after cleanWorkspace: held=%v err=%v", held, pErr)
				}
				if _, err := os.Stat(candFile); !errors.Is(err, os.ErrNotExist) {
					rt.Fatalf("expected candidate file deleted, stat err=%v", err)
				}
			}
		case 1: // idle + dirty
			if be, ok := IsBlocked(runErr); !ok || be.Code != "host_state_dirty" {
				rt.Fatalf("idle+dirty dryRun=%v got err=%v, want BlockedError(host_state_dirty)", dryRun, runErr)
			}
			if admErr := checkWorkspaceAdmission(lockPath, statePath); admErr == nil {
				rt.Fatalf("checkWorkspaceAdmission allowed dirty state")
			}
			if _, err := os.Stat(candFile); err != nil {
				rt.Fatalf("dirty state must delete zero files, candFile err=%v", err)
			}
		case 2, 3: // held by another holder
			if be, ok := IsBlocked(runErr); !ok || be.Code != "run_active" {
				rt.Fatalf("held state=%d dryRun=%v got err=%v, want BlockedError(run_active)", hostState, dryRun, runErr)
			}
			if _, err := os.Stat(candFile); err != nil {
				rt.Fatalf("held lock must delete zero files, candFile err=%v", err)
			}
		}
	})
}

// TestPropWorkspaceOwnerLogsReadOnlyResolutionAndFailClosed covers INF-696-cleanup-06.
func TestPropWorkspaceOwnerLogsReadOnlyResolutionAndFailClosed(t *testing.T) {
	base := t.TempDir()

	t.Run("resolveOwnerLogName_and_readOnlySQLiteURI", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			wsDir := filepath.Join(base, "ws-"+rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "ws_id"))
			logName := "engine-" + rapid.StringMatching(`[a-z0-9_-]{1,12}`).Draw(rt, "log_slug") + ".log"

			// Accepted forms resolving directly inside wsDir/logs:
			validForms := []string{
				logName,
				"  " + logName + "  ",
				filepath.Join("logs", logName),
				"." + string(filepath.Separator) + filepath.Join("logs", logName),
				"." + string(filepath.Separator) + logName,
				filepath.Join(wsDir, "logs", logName),
			}
			for _, form := range validForms {
				got, ok := resolveOwnerLogName(wsDir, form)
				if !ok || got != logName {
					rt.Fatalf("resolveOwnerLogName(%q, %q) = (%q, %v), want (%q, true)", wsDir, form, got, ok, logName)
				}
			}

			// Rejected forms: empty, dots, escaping paths, nested subdirs, outside abs paths.
			invalidForms := []string{
				"",
				"   ",
				".",
				"..",
				filepath.Join("..", logName),
				filepath.Join("logs", "..", "..", logName),
				filepath.Join("logs", "sub", logName),
				filepath.Join(filepath.Dir(wsDir), "other", "logs", logName),
			}
			for _, form := range invalidForms {
				if got, ok := resolveOwnerLogName(wsDir, form); ok {
					rt.Fatalf("resolveOwnerLogName(%q, %q) unexpectedly accepted (%q, true)", wsDir, form, got)
				}
			}

			// readOnlySQLiteURI must escape #, ?, %, space and always enforce mode=ro + _query_only=on.
			specialDir := rapid.SampledFrom([]string{"dir#hash", "dir?query", "dir%pct", "dir with spaces", "a#b?c%d e"}).Draw(rt, "uri_seg")
			absDB := filepath.Join("/tmp", specialDir, store.WorkspaceDBFileName)
			uri := readOnlySQLiteURI(absDB)
			pathPart, queryPart, hasQuery := strings.Cut(uri, "?")
			if !hasQuery {
				rt.Fatalf("readOnlySQLiteURI(%q) missing query: %q", absDB, uri)
			}
			if !strings.Contains(queryPart, "mode=ro") || !strings.Contains(queryPart, "_query_only=on") {
				rt.Fatalf("readOnlySQLiteURI(%q) missing read-only params: %q", absDB, uri)
			}
			if strings.ContainsAny(pathPart, "#? ") {
				rt.Fatalf("readOnlySQLiteURI(%q) left unescaped reserved chars in path %q", absDB, pathPart)
			}
			if strings.Contains(specialDir, "%") && !strings.Contains(pathPart, "%25") {
				rt.Fatalf("readOnlySQLiteURI(%q) did not escape '%%': %q", absDB, pathPart)
			}
		})
	})

	t.Run("readWorkspaceDBOwners_readonly_and_fail_closed_owners", func(t *testing.T) {
		ctx := context.Background()
		rapid.Check(t, func(rt *rapid.T) {
			dir, err := os.MkdirTemp(base, "owners-*")
			if err != nil {
				rt.Fatal(err)
			}
			rt.Cleanup(func() { _ = os.RemoveAll(dir) })

			ws := filepath.Join(dir, "ws")
			if err := os.MkdirAll(filepath.Join(ws, "logs"), 0o755); err != nil {
				rt.Fatal(err)
			}

			// Create an unmigrated SQLite DB without service_owners; readWorkspaceDBOwners must not mutate bytes or mtime.
			dbPath := filepath.Join(ws, store.WorkspaceDBFileName)
			rawDB, err := sql.Open("sqlite", dbPath)
			if err != nil {
				rt.Fatal(err)
			}
			if _, err := rawDB.ExecContext(ctx, `CREATE TABLE stub (id INTEGER PRIMARY KEY);`); err != nil {
				_ = rawDB.Close()
				rt.Fatal(err)
			}
			if err := rawDB.Close(); err != nil {
				rt.Fatal(err)
			}
			beforeBytes, err := os.ReadFile(dbPath)
			if err != nil {
				rt.Fatal(err)
			}
			beforeInfo, err := os.Stat(dbPath)
			if err != nil {
				rt.Fatal(err)
			}

			if err := readWorkspaceDBOwners(ws, func([]byte, string) error { return nil }); err != nil {
				rt.Fatalf("readWorkspaceDBOwners on unmigrated db failed: %v", err)
			}
			afterBytes, err := os.ReadFile(dbPath)
			if err != nil {
				rt.Fatal(err)
			}
			afterInfo, err := os.Stat(dbPath)
			if err != nil {
				rt.Fatal(err)
			}
			if !bytes.Equal(beforeBytes, afterBytes) || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
				rt.Fatalf("readWorkspaceDBOwners mutated workspace.db")
			}
			for _, sc := range []string{dbPath + "-wal", dbPath + "-shm"} {
				if _, statErr := os.Lstat(sc); !errors.Is(statErr, os.ErrNotExist) {
					rt.Fatalf("readWorkspaceDBOwners created sidecar %s (err=%v)", sc, statErr)
				}
			}

			// Fail-closed checks on corrupt JSON or non-regular owner files/dirs.
			fault := rapid.IntRange(0, 4).Draw(rt, "owner_fault")
			switch fault {
			case 0: // corrupt logs/engine-owner.json
				if err := os.WriteFile(filepath.Join(ws, "logs", "engine-owner.json"), []byte("{corrupt"), 0o600); err != nil {
					rt.Fatal(err)
				}
			case 1: // directory where logs/engine-owner.json expected
				if err := os.Mkdir(filepath.Join(ws, "logs", "engine-owner.json"), 0o755); err != nil {
					rt.Fatal(err)
				}
			case 2: // regular file where engine-owners dir expected
				if err := os.WriteFile(filepath.Join(ws, "engine-owners"), []byte("not-a-dir"), 0o600); err != nil {
					rt.Fatal(err)
				}
			case 3: // corrupt JSON inside engine-owners/*.json
				if err := os.MkdirAll(filepath.Join(ws, "engine-owners"), 0o755); err != nil {
					rt.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(ws, "engine-owners", "svc.json"), []byte("[not-an-object"), 0o600); err != nil {
					rt.Fatal(err)
				}
			default: // corrupt workspace.db bytes
				if err := os.WriteFile(dbPath, []byte("not-a-sqlite-file"), 0o600); err != nil {
					rt.Fatal(err)
				}
			}

			if _, err := activeWorkspaceEngineLogs(ws, func(int) (int64, error) { return 0, os.ErrNotExist }); err == nil {
				rt.Fatalf("fault=%d: activeWorkspaceEngineLogs succeeded instead of failing closed", fault)
			}
		})
	})
}
