package remotenode

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"inferyard/internal/cleanup"
	"inferyard/internal/engine"
	"inferyard/internal/logging"
	"inferyard/internal/provisioning"
	"inferyard/internal/store"
	"inferyard/studio/internal/remote"
)

var (
	sealedEvidenceMarkers       = map[string]struct{}{"manifest.json": {}, "events.jsonl": {}, "events.jsonl.gz": {}, "studio.json": {}, "run-result.json": {}}
	remoteWorkspaceArtifactDirs = []string{"candidates", "bound", "results", "reports", "agent-bench-operations", "sweeps"}
)

func walkSafeDeleteTree(root, symErr, evErr string, checkEv bool, allowSym func(string) bool, allowEv func(string, string) bool) *remote.RPCError {
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return rpcErrFailed(err.Error())
	}
	var guardErr *remote.RPCError
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		fi, sErr := d.Info()
		if sErr != nil {
			return sErr
		}
		if isLinkOrReparse(fi) && (p == root || allowSym == nil || !allowSym(p)) {
			guardErr = rpcErrInvalid(symErr)
			return fs.SkipAll
		}
		if _, m := sealedEvidenceMarkers[d.Name()]; checkEv && m && (p == root || allowEv == nil || !allowEv(p, d.Name())) {
			guardErr = rpcErrInvalid(evErr)
			return fs.SkipAll
		}
		return nil
	})
	return cmp.Or(guardErr, pick[*remote.RPCError](err != nil, rpcErrFailed(fmt.Sprint(err)), nil))
}

func hasActiveJobsInDB(ref *agentDBRef, stateDir string) bool {
	ok, err := queryDBExists(ref, stateDir, `SELECT 1 FROM remote_jobs WHERE state IN ('running', 'starting', 'queued') LIMIT 1;`)
	if err != nil {
		logging.Component("remotenode").Warn("remotenode_db_active_jobs_query_failed", "error", err)
		return true
	}
	return ok
}

func activeWorkspaceOwnerLogs(ws string, receipts *ReceiptStore) (map[string]struct{}, *remote.RPCError) {
	active := map[string]struct{}{}
	inspectJSON := func(raw []byte) {
		var doc struct {
			PID        int64  `json:"pid"`
			StartTicks int64  `json:"start_ticks"`
			LogFile    string `json:"log_file"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			return
		}
		logFile := strings.TrimSpace(doc.LogFile)
		if logFile == "" || filepath.Base(logFile) != logFile {
			return
		}
		if doc.PID <= 0 || doc.StartTicks <= 0 || receipts == nil || receipts.isLiveIdentity(doc.PID, doc.StartTicks) {
			active[logFile] = struct{}{}
		}
	}
	dbPath := filepath.Join(ws, store.WorkspaceDBFileName)
	info, statErr := os.Lstat(dbPath)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, rpcErrFailed(statErr.Error())
	}
	if statErr == nil {
		if isLinkOrReparse(info) {
			return nil, rpcErrInvalid("workspace_cleanup_symlink_refused")
		}
		if !info.Mode().IsRegular() {
			return nil, rpcErrFailed("workspace_db_not_regular")
		}
		wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws, AllowDeleteFallback: true})
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, rpcErrFailed(err.Error())
			}
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			rows, lErr := wdb.ListServiceOwners(ctx)
			cancel()
			_ = wdb.Close()
			if lErr != nil {
				return nil, rpcErrFailed(lErr.Error())
			}
			for _, row := range rows {
				inspectJSON([]byte(row.OwnerJSON))
			}
		}
	}
	inspectFile := func(ownerFile string) {
		if !isPlainRegularFile(ownerFile) {
			return
		}
		if raw, err := os.ReadFile(ownerFile); err == nil {
			inspectJSON(raw)
		}
	}
	inspectFile(filepath.Join(ws, "logs", "engine-owner.json"))
	if entries, err := os.ReadDir(filepath.Join(ws, "engine-owners")); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".json") {
				inspectFile(filepath.Join(ws, "engine-owners", ent.Name()))
			}
		}
	}
	return active, nil
}

func readManagedEngineFamily(unitDir string) string {
	docs := append([]map[string]any{provisioning.ReadManagedEngineReceipt(unitDir)}, mapSlice([]string{"installation.json", "runtime-receipt.json", "engine-prepare.json"}, func(name string) map[string]any {
		p := filepath.Join(unitDir, name)
		doc, err := readExistingJSONMap(p)
		if err != nil {
			logging.Component("remotenode").Debug("remotenode_engine_receipt_read_failed", "path", p, "error", err)
		}
		return doc
	})...)
	for i, doc := range docs {
		if fam := trimField(doc, "family"); fam != "" {
			return fam
		}
		if raw := firstTrimmed(doc["engine"], doc["engine_binary"]); i > 0 && raw != "" {
			if fam, ok := engine.InferFamilyFromBinary(raw); ok {
				return fam
			}
		}
	}
	for _, sub := range []string{"", "engine", "bin"} {
		for _, id := range engine.IDs() {
			det, ok := engine.DetectionOf(id)
			if !ok {
				continue
			}
			for _, bin := range det.ServeBinaryNames {
				if isPlainRegularFile(filepath.Join(unitDir, sub, bin)) {
					return id
				}
			}
		}
	}
	return ""
}

func isEngineDirInUse(targetDir string, receipts *ReceiptStore) bool {
	resolvedDir, err := filepath.EvalSymlinks(targetDir)
	if receipts == nil || err != nil {
		return false
	}
	rawDir, targetFamily := filepath.Clean(targetDir), readManagedEngineFamily(resolvedDir)
	for _, rec := range receipts.ListServices() {
		if !isActiveServiceStatus(rec.Status) {
			continue
		}
		hasEngPath := false
		for i, raw := range []string{rec.EnginePath, rec.Engine, rec.Model} {
			if v, ok := validAbsolutePath(raw); ok {
				hasEngPath = hasEngPath || i < 2
				if pathWithin(v, rawDir) || isPathWithinRoots(v, []string{resolvedDir}) {
					return true
				}
			}
		}
		if !hasEngPath && targetFamily != "" && cmp.Or(strings.TrimSpace(rec.Family), strings.TrimSpace(rec.Engine)) == targetFamily {
			return true
		}
	}
	return false
}

func deleteManagedEngineDir(target, workspace string) (string, bool, *remote.RPCError) {
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil || filepath.Dir(resolved) != resolvePathLikePython(filepath.Join(workspace, "engines")) || !isExistingDir(resolved) {
		return "", false, nil
	}
	venvRoot := filepath.Join(resolved, "venv")
	isVenv := isPlainRegularFile(filepath.Join(resolved, "installation.json")) && isExistingDir(venvRoot) && !isSymlinkPath(venvRoot)
	isPrep := isPlainRegularFile(filepath.Join(resolved, "engine-prepare.json")) || isPlainRegularFile(filepath.Join(resolved, "runtime-receipt.json")) || provisioning.ReadManagedEngineReceipt(resolved) != nil
	if !isVenv && !isPrep {
		return "", false, nil
	}
	inVenv := func(p string) bool { return isVenv && pathWithin(filepath.Dir(p), venvRoot) }
	allowSym := func(p string) bool {
		if inVenv(p) {
			return true
		}
		if dest, lErr := os.Readlink(p); isPrep && lErr == nil {
			if !filepath.IsAbs(dest) {
				dest = filepath.Join(filepath.Dir(p), dest)
			}
			return pathWithin(resolvePathLikePython(dest), resolved)
		}
		return false
	}
	allowEv := func(p, name string) bool {
		rel, rErr := filepath.Rel(venvRoot, filepath.Dir(p))
		s := "/" + filepath.ToSlash(rel) + "/"
		return name == "manifest.json" && inVenv(p) && rErr == nil && (strings.Contains(s, "/site-packages/") || strings.Contains(s, "/dist-packages/"))
	}
	if err := walkSafeDeleteTree(resolved, "asset_delete_symlink_refused", "asset_delete_protected_evidence", true, allowSym, allowEv); err != nil {
		return "", true, err
	}
	if err := os.RemoveAll(resolved); err != nil {
		return "", true, rpcErrFailed(err.Error())
	}
	return resolved, true, nil
}

func (a *Agent) handleAssetOrWorkspaceClean(rawParams json.RawMessage, isDelete bool) (any, *remote.RPCError) {
	return catchRPC(func() any {
		checkRPC(a.rejectIfUpgrading())
		params := mustRPC(decodeRPCParamsObject(rawParams))
		a.assetOpMu.Lock()
		defer a.assetOpMu.Unlock()
		assertRPC(!a.hasActiveJobs(), "run_active", "benchmark run is active on this node")
		if !isDelete {
			return a.cleanManagedStateAndWorkspacesLocked()
		}
		if rawKind, ok := params["kind"]; ok {
			k, okStr := rawKind.(string)
			assertRPC(okStr && (k == "model" || k == "engine"), "", "kind must be model or engine")
		}
		rawTarget := stringField(params, "target")
		assertRPC(strings.TrimSpace(rawTarget) != "" && !strings.ContainsRune(rawTarget, 0), "", "asset_delete_not_found")
		assertRPC(filepath.IsAbs(rawTarget) && !hasParentTraversalSegment(rawTarget), "", "asset_delete_outside_allowed_roots")
		cleanTarget := filepath.Clean(rawTarget)
		owner := owningWorkspace(cleanTarget, allWorkspaces(a.dbRef, a.creds.StateDir))
		assertRPC(owner != "", "", "asset_delete_outside_allowed_roots")
		checkRPC(checkNoSymlinkAncestors(rawTarget, owner, "asset_delete_symlink_refused"))
		unit := managedDeleteUnit(cleanTarget, owner)
		for _, cand := range dedupe([]string{cleanTarget, unit}) {
			assertRPC(isSymlinkPath(cand) || !isEngineDirInUse(cand, a.receipts), "service_active", "asset is in use by an active service")
		}
		if removed, handled, err := deleteManagedEngineDir(unit, owner); handled {
			checkRPC(err)
			return map[string]any{"deleted": true, "removed": removed}
		}
		info, lErr := os.Lstat(unit)
		assertRPC(lErr == nil, "", "asset_delete_not_found")
		assertRPC(!isLinkOrReparse(info), "", "asset_delete_symlink_refused")
		resolved, eErr := filepath.EvalSymlinks(unit)
		assertRPC(eErr == nil, "", "asset_delete_not_found")
		assertRPC(slices.ContainsFunc([]string{"engines", "models"}, func(sub string) bool {
			rr, rErr := filepath.EvalSymlinks(filepath.Join(owner, sub))
			return rErr == nil && isExistingDir(rr) && isPathStrictlyWithin(resolved, rr)
		}), "", "asset_delete_outside_allowed_roots")
		for _, sub := range []string{jobsDirName, servicesDirName} {
			assertRPC(!pathsOverlap(resolved, resolvePathLikePython(filepath.Join(a.creds.StateDir, sub))), "", "asset_delete_protected_evidence")
		}
		checkRPC(walkSafeDeleteTree(resolved, "asset_delete_symlink_refused", "asset_delete_protected_evidence", true, nil, nil))
		check(os.RemoveAll(resolved))
		return map[string]any{"deleted": true, "removed": resolved}
	})
}

func (a *Agent) cleanManagedStateAndWorkspacesLocked() any {
	stateDir, workspaces := a.creds.StateDir, allWorkspaces(a.dbRef, a.creds.StateDir)
	_, extraRoots, _ := reqModelRoots(a.dbRef, stateDir)
	jobsDir, reportsDir, servicesRoot := filepath.Join(stateDir, jobsDirName), filepath.Join(stateDir, "reports"), filepath.Join(stateDir, servicesDirName)
	removed, seen := []string{}, map[string]struct{}{}
	rm := func(t, root string) {
		t, root = filepath.Clean(t), filepath.Clean(root)
		if _, dup := seen[t]; dup {
			return
		}
		seen[t] = struct{}{}
		checkRPC(checkNoSymlinkAncestors(t, root, "workspace_cleanup_symlink_refused"))
		checkRPC(walkSafeDeleteTree(t, "workspace_cleanup_symlink_refused", "", false, nil, nil))
		if _, err := os.Lstat(t); err == nil {
			check(os.RemoveAll(t))
			removed = append(removed, t)
		}
	}
	rmEntries := func(dir, root string, match func(string) bool) {
		ents, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				a.logger().Debug("remotenode_cleanup_readdir_failed", "dir", dir, "error", err)
			}
			return
		}
		for _, e := range ents {
			if match == nil || match(e.Name()) {
				rm(filepath.Join(dir, e.Name()), root)
			}
		}
	}
	checkRealDir := func(p string) bool {
		fi, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		check(err)
		assertRPC(!isLinkOrReparse(fi), "", "workspace_cleanup_symlink_refused")
		assertRPC(fi.IsDir(), "", "workspace_cleanup_invalid_root")
		return true
	}
	checkRPC(walkSafeDeleteTree(reportsDir, "workspace_cleanup_symlink_refused", "", false, nil, nil))
	assertRPC(!isSymlinkPath(servicesRoot), "", "workspace_cleanup_symlink_refused")
	assertRPC(!isSymlinkPath(jobsDir), "", "workspace_cleanup_symlink_refused")
	activeLogs, stoppedSvcs := map[string]struct{}{}, [][2]string{}
	for _, rec := range a.receipts.ListServices() {
		if lp := strings.TrimSpace(rec.LogPath); isActiveServiceStatus(rec.Status) && lp != "" {
			activeLogs[resolvePathLikePython(lp)] = struct{}{}
		} else if isTerminalServiceStatus(rec.Status) && validServiceID(rec.ServiceID) && !a.receipts.isLiveIdentity(rec.PID, rec.StartTicks) {
			stoppedSvcs = append(stoppedSvcs, [2]string{rec.ServiceID, filepath.Join(servicesRoot, rec.ServiceID)})
		}
	}
	seenWS, validWS, protSubdirs := map[string]struct{}{}, []string{}, append(slices.Clone(remoteWorkspaceArtifactDirs), filepath.Join("logs", "agent-bench-tasks"))
	for _, ws := range workspaces {
		rws := resolvePathLikePython(ws)
		if _, dup := seenWS[rws]; dup || !checkRealDir(ws) {
			continue
		}
		seenWS[rws] = struct{}{}
		for _, r := range extraRoots {
			if rp := resolvePathLikePython(r); strings.TrimSpace(r) != "" {
				for _, name := range protSubdirs {
					assertRPC(!pathsOverlap(resolvePathLikePython(filepath.Join(ws, name)), rp), "", "workspace_cleanup_protected_root")
				}
			}
		}
		validWS = append(validWS, ws)
	}
	jobRows, jErr := readDB(a.dbRef, stateDir, func(ctx context.Context, db *agentDB) ([]remoteJobRow, error) {
		return db.queryJobs(ctx, `ORDER BY job_id ASC`)
	})
	check(jErr)
	for _, r := range jobRows {
		if !isActiveJobState(r.State) && validServiceID(r.JobID) {
			for _, t := range []string{filepath.Join(jobsDir, r.JobID, "results"), filepath.Join(jobsDir, r.JobID, "ops"), filepath.Join(reportsDir, "report-"+r.JobID)} {
				rm(t, stateDir)
			}
		}
	}
	rmEntries(reportsDir, stateDir, func(name string) bool { return strings.HasPrefix(name, "export-") })
	for _, ws := range validWS {
		if isPlainRegularFile(filepath.Join(ws, "preparation.json")) {
			if res, cErr := cleanup.Run(cleanup.Options{Workspace: ws, Scope: cleanup.ScopeAll, Yes: true}); cErr == nil {
				removed = append(removed, res.Removed...)
				continue
			} else if be, ok := cleanup.IsBlocked(cErr); ok {
				if be.Code == "symlink_refused" {
					checkRPC(rpcErrInvalid("workspace_cleanup_symlink_refused"))
				}
				checkRPC(&remote.RPCError{Code: be.Code, Message: be.Message})
			} else {
				checkRPC(rpcErrFailed(cErr.Error()))
			}
		}
		wsOwnerLogs := mustRPC(activeWorkspaceOwnerLogs(ws, a.receipts))
		for _, name := range remoteWorkspaceArtifactDirs {
			if root := filepath.Join(ws, name); checkRealDir(root) {
				rmEntries(root, ws, nil)
			}
		}
		if logsDir := filepath.Join(ws, "logs"); isExistingDir(logsDir) {
			assertRPC(!isSymlinkPath(logsDir), "", "workspace_cleanup_symlink_refused")
			if ab := filepath.Join(logsDir, "agent-bench-tasks"); isExistingDir(ab) {
				rm(ab, ws)
			}
			rmEntries(logsDir, ws, func(name string) bool {
				_, active := activeLogs[resolvePathLikePython(filepath.Join(logsDir, name))]
				_, wsActive := wsOwnerLogs[name]
				return !active && !wsActive && strings.HasPrefix(name, "engine-") && strings.HasSuffix(name, ".log")
			})
		}
	}
	for _, s := range stoppedSvcs {
		checkRPC(checkNoSymlinkAncestors(s[1], stateDir, "workspace_cleanup_symlink_refused"))
		checkRPC(walkSafeDeleteTree(s[1], "workspace_cleanup_symlink_refused", "", false, nil, nil))
		if err := a.services.RemoveStopped(s[0]); err == nil {
			removed = append(removed, s[1])
		} else if err.Error() != "service_still_active" && err.Error() != "service_still_running" && err.Error() != "service_exit_pending" {
			check(err)
		}
	}
	return map[string]any{"removed": removed}
}
