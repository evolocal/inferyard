package remotenode

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"inferyard/studio/internal/remote"
)

var sealedEvidenceMarkers = map[string]struct{}{
	"manifest.json":   {},
	"events.jsonl":    {},
	"events.jsonl.gz": {},
	"studio.json":     {},
	"run-result.json": {},
}

func isSymlinkPath(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && isLinkOrReparse(info)
}

func hasParentTraversalSegment(raw string) bool {
	for _, seg := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == filepath.Separator || r == '/'
	}) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func checkNoSymlinkAncestors(target, root, errMsg string) *remote.RPCError {
	if isSymlinkPath(root) {
		return &remote.RPCError{Code: "invalid_params", Message: errMsg}
	}
	cleanTarget := filepath.Clean(target)
	cleanRoot := filepath.Clean(root)
	if isSymlinkPath(cleanTarget) {
		return &remote.RPCError{Code: "invalid_params", Message: errMsg}
	}
	for cur := filepath.Dir(cleanTarget); cur != cleanRoot && isPathStrictlyWithin(cur, cleanRoot); {
		if isSymlinkPath(cur) {
			return &remote.RPCError{Code: "invalid_params", Message: errMsg}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

func checkCleanupTree(path string) *remote.RPCError {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	if isLinkOrReparse(info) {
		return &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_symlink_refused"}
	}
	if !info.IsDir() {
		return nil
	}
	var walkErr *remote.RPCError
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 || isSymlinkPath(p) {
			walkErr = &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_symlink_refused"}
			return fs.SkipAll
		}
		return nil
	})
	if walkErr != nil {
		return walkErr
	}
	if err != nil {
		return &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	return nil
}

func hasActiveJobsOnDisk(stateDir string) bool {
	return hasActiveJobsOnDiskWithRef(nil, stateDir)
}

func hasActiveJobsOnDiskWithRef(ref *agentDBRef, stateDir string) bool {
	active := false
	queriedDB := false
	_ = withAgentDB(ref, stateDir, false, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		ensureLegacyJobsMigrated(ctx, db, stateDir)
		ok, err := db.HasActiveRemoteJobs(ctx)
		if err == nil {
			active = ok
			queriedDB = true
		}
		return nil
	})
	if queriedDB {
		if active {
			return true
		}
		// Safety check: if a legacy job.json was written directly to disk after migration
		// (e.g. external fixture), inspect disk only when jobs/ dir has unindexed active job.json.
		return hasUnindexedActiveLegacyJob(ref, stateDir)
	}
	legacy := scanLegacyDiskJobs(stateDir)
	if len(legacy) == 0 {
		return false
	}
	_ = withAgentDB(ref, stateDir, true, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return db.ImportRemoteJobsIfAbsent(ctx, legacy, kvKeyMigratedJobs)
	})
	for _, r := range legacy {
		if isActiveJobState(r.State) {
			return true
		}
	}
	return false
}

func hasUnindexedActiveLegacyJob(ref *agentDBRef, stateDir string) bool {
	jobsDir := filepath.Join(stateDir, jobsDirName)
	entries, err := os.ReadDir(jobsDir)
	if err != nil {
		return false
	}
	for _, ent := range entries {
		if !ent.IsDir() || !validServiceID(ent.Name()) {
			continue
		}
		jobPath := filepath.Join(jobsDir, ent.Name(), jobFileName)
		if !isPlainRegularFile(jobPath) {
			continue
		}
		// Only inspect legacy files not already tracked in remote_jobs.
		inDB := false
		_ = withAgentDB(ref, stateDir, false, func(db *agentDB) error {
			if db == nil {
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
			defer cancel()
			ok, qErr := db.HasRemoteJob(ctx, ent.Name())
			if qErr == nil && ok {
				inDB = true
			}
			return nil
		})
		if inDB {
			continue
		}
		if row, ok := readLegacyDiskJobRow(stateDir, ent.Name()); ok && isActiveJobState(row.State) {
			return true
		}
	}
	return false
}

func listFinishedJobIDsWithRef(ref *agentDBRef, stateDir string) ([]string, *remote.RPCError) {
	var rows []remoteJobRow
	queriedDB := false
	_ = withAgentDB(ref, stateDir, false, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		ensureLegacyJobsMigrated(ctx, db, stateDir)
		list, err := db.ListRemoteJobs(ctx)
		if err == nil {
			rows = list
			queriedDB = true
		}
		return nil
	})
	if !queriedDB {
		rows = scanLegacyDiskJobs(stateDir)
		if len(rows) > 0 {
			_ = withAgentDB(ref, stateDir, true, func(db *agentDB) error {
				if db == nil {
					return nil
				}
				ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
				defer cancel()
				return db.ImportRemoteJobsIfAbsent(ctx, rows, kvKeyMigratedJobs)
			})
		}
	}
	seen := make(map[string]struct{}, len(rows))
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		seen[r.JobID] = struct{}{}
		if isActiveJobState(r.State) {
			continue
		}
		if !validServiceID(r.JobID) {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "invalid job_id"}
		}
		ids = append(ids, r.JobID)
	}
	// Also inspect any legacy job.json not yet in DB.
	jobsDir := filepath.Join(stateDir, jobsDirName)
	if isSymlinkPath(jobsDir) {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "workspace_cleanup_symlink_refused"}
	}
	if entries, err := os.ReadDir(jobsDir); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			if _, ok := seen[ent.Name()]; ok {
				continue
			}
			if row, ok := readLegacyDiskJobRow(stateDir, ent.Name()); ok && !isActiveJobState(row.State) {
				if !validServiceID(row.JobID) {
					return nil, &remote.RPCError{Code: "invalid_params", Message: "invalid job_id"}
				}
				ids = append(ids, row.JobID)
			}
		}
	}
	return ids, nil
}

func listFinishedJobResultDirs(stateDir string) ([]string, *remote.RPCError) {
	ids, rpcErr := listFinishedJobIDsWithRef(nil, stateDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	jobsDir := filepath.Join(stateDir, jobsDirName)
	targets := make([]string, 0, len(ids))
	for _, id := range ids {
		targets = append(targets, filepath.Join(jobsDir, id, "results"))
	}
	return targets, nil
}

func listFinishedJobCleanupTargets(stateDir string) ([]string, *remote.RPCError) {
	return listFinishedJobCleanupTargetsWithRef(nil, stateDir)
}

func listFinishedJobCleanupTargetsWithRef(ref *agentDBRef, stateDir string) ([]string, *remote.RPCError) {
	ids, rpcErr := listFinishedJobIDsWithRef(ref, stateDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	jobsDir := filepath.Join(stateDir, jobsDirName)
	reportsDir := filepath.Join(stateDir, "reports")
	targets := make([]string, 0, len(ids)*3)
	for _, jobID := range ids {
		targets = append(targets,
			filepath.Join(jobsDir, jobID, "results"),
			filepath.Join(jobsDir, jobID, "ops"),
			filepath.Join(reportsDir, "report-"+jobID),
		)
	}
	return targets, nil
}

func inferFamilyFromBinaryRef(raw any) string {
	s, ok := raw.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return ""
	}
	trimmed := strings.TrimSpace(s)
	idx := strings.LastIndexAny(trimmed, `/\`)
	name := strings.ToLower(trimmed[idx+1:])
	if strings.HasPrefix(name, "llama-server") {
		return "llama-cpp"
	}
	if strings.HasPrefix(name, "ninfer-") {
		return "ninfer"
	}
	return ""
}

func readManagedEngineFamily(unitDir string) string {
	specs := []struct {
		name     string
		inferBin bool
	}{
		{"installation.json", false},
		{managedEngineReceipt, false},
		{"runtime-receipt.json", true},
		{"engine-prepare.json", true},
	}
	for _, spec := range specs {
		p := filepath.Join(unitDir, spec.name)
		if !isPlainRegularFile(p) {
			continue
		}
		doc, err := readExistingJSONMap(p)
		if err != nil || doc == nil {
			continue
		}
		if fam, _ := doc["family"].(string); strings.TrimSpace(fam) != "" {
			return strings.TrimSpace(fam)
		}
		if spec.inferBin {
			if fam := inferFamilyFromBinaryRef(doc["engine"]); fam != "" {
				return fam
			}
			if fam := inferFamilyFromBinaryRef(doc["engine_binary"]); fam != "" {
				return fam
			}
		}
	}
	for _, sub := range []string{"", "engine", "bin"} {
		for _, exe := range []string{"llama-server", "llama-server.exe"} {
			cand := filepath.Join(unitDir, sub, exe)
			if isPlainRegularFile(cand) {
				return "llama-cpp"
			}
		}
	}
	return ""
}

func appendServePlanPaths(logPath string, paths []string) ([]string, bool) {
	if strings.TrimSpace(logPath) == "" {
		return paths, false
	}
	doc, err := readExistingJSONMap(filepath.Join(filepath.Dir(logPath), "serve-plan.json"))
	if err != nil || doc == nil {
		return paths, false
	}
	added := false
	if argv, ok := doc["argv"].([]any); ok && len(argv) > 0 {
		if exe, okStr := argv[0].(string); okStr {
			if valid, okAbs := validAbsolutePath(exe); okAbs {
				paths = append(paths, valid)
				added = true
			}
		}
	}
	if wd, ok := doc["working_directory"].(string); ok {
		if valid, okAbs := validAbsolutePath(wd); okAbs {
			paths = append(paths, valid)
			added = true
		}
	}
	return paths, added
}

func serviceCandidatePaths(rec ServiceRecord) ([]string, bool) {
	paths := make([]string, 0, 6)
	hasEnginePath := false
	for _, raw := range []string{rec.EnginePath, rec.Engine} {
		if valid, ok := validAbsolutePath(raw); ok {
			paths = append(paths, valid)
			hasEnginePath = true
		}
	}
	if valid, ok := validAbsolutePath(rec.Model); ok {
		paths = append(paths, valid)
	}
	var addedPlan bool
	paths, addedPlan = appendServePlanPaths(rec.LogPath, paths)
	return paths, hasEnginePath || addedPlan
}

func serviceRecordUsesDir(rec ServiceRecord, rawDir, resolvedDir, targetFamily string) bool {
	if rec.Status != "starting" && rec.Status != "running" && rec.Status != "stopping" {
		return false
	}
	paths, hasEnginePath := serviceCandidatePaths(rec)
	for _, p := range paths {
		if p == rawDir || isPathStrictlyWithin(p, rawDir) || isPathWithinRoots(p, []string{resolvedDir}) {
			return true
		}
	}
	if hasEnginePath || targetFamily == "" {
		return false
	}
	recFam := strings.TrimSpace(rec.Family)
	if recFam == "" {
		recFam = strings.TrimSpace(rec.Engine)
	}
	return recFam == targetFamily
}

func isEngineDirInUse(targetDir string, receipts *ReceiptStore) bool {
	if receipts == nil {
		return false
	}
	resolvedDir, err := filepath.EvalSymlinks(targetDir)
	if err != nil {
		return false
	}
	rawDir := filepath.Clean(targetDir)
	targetFamily := readManagedEngineFamily(resolvedDir)
	for _, rec := range receipts.Refresh() {
		if serviceRecordUsesDir(rec, rawDir, resolvedDir, targetFamily) {
			return true
		}
	}
	return false
}

func isVenvSitePackagesPath(rel string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "site-packages" || seg == "dist-packages" {
			return true
		}
	}
	return false
}

func deleteManagedEngineDir(target, workspace string) (string, bool, *remote.RPCError) {
	enginesRoot := resolvePathLikePython(filepath.Join(workspace, "engines"))
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil || filepath.Dir(resolved) != enginesRoot || !isExistingDir(resolved) {
		return "", false, nil
	}
	venvRoot := filepath.Join(resolved, "venv")
	isVenv := isPlainRegularFile(filepath.Join(resolved, "installation.json")) && isExistingDir(venvRoot) && !isSymlinkPath(venvRoot)
	isPrepared := isPlainRegularFile(filepath.Join(resolved, "engine-prepare.json")) ||
		isPlainRegularFile(filepath.Join(resolved, "runtime-receipt.json")) ||
		hasValidManagedEngineReceipt(resolved)
	if !isVenv && !isPrepared {
		return "", false, nil
	}
	if rpcErr := validateManagedEngineTree(resolved, venvRoot, isVenv, isPrepared); rpcErr != nil {
		return "", true, rpcErr
	}
	if err := os.RemoveAll(resolved); err != nil {
		return "", true, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	return resolved, true, nil
}

type managedTreeSpec struct {
	resolved   string
	venvRoot   string
	isVenv     bool
	isPrepared bool
}

func (s managedTreeSpec) isIntraDirSymlink(path, parent string) bool {
	if !s.isPrepared {
		return false
	}
	dest, err := os.Readlink(path)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(dest) {
		dest = filepath.Join(parent, dest)
	}
	resolvedDest := resolvePathLikePython(dest)
	return resolvedDest == s.resolved || isPathStrictlyWithin(resolvedDest, s.resolved)
}

func (s managedTreeSpec) checkEntry(p string, d fs.DirEntry) *remote.RPCError {
	parent := filepath.Dir(p)
	inVenv := s.isVenv && (parent == s.venvRoot || isPathStrictlyWithin(parent, s.venvRoot))
	inVenvPkgs := false
	if inVenv {
		if rel, err := filepath.Rel(s.venvRoot, parent); err == nil {
			inVenvPkgs = isVenvSitePackagesPath(rel)
		}
	}
	name := d.Name()
	if _, marker := sealedEvidenceMarkers[name]; marker && !(name == "manifest.json" && inVenvPkgs) {
		return &remote.RPCError{Code: "invalid_params", Message: "asset_delete_protected_evidence"}
	}
	if !isSymlinkPath(p) || inVenv || s.isIntraDirSymlink(p, parent) {
		return nil
	}
	return &remote.RPCError{Code: "invalid_params", Message: "asset_delete_symlink_refused"}
}

func validateManagedEngineTree(resolved, venvRoot string, isVenv, isPrepared bool) *remote.RPCError {
	spec := managedTreeSpec{resolved: resolved, venvRoot: venvRoot, isVenv: isVenv, isPrepared: isPrepared}
	var guardErr *remote.RPCError
	err := filepath.WalkDir(resolved, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil || p == resolved {
			return wErr
		}
		if rpcErr := spec.checkEntry(p, d); rpcErr != nil {
			guardErr = rpcErr
			return fs.SkipAll
		}
		return nil
	})
	if guardErr != nil {
		return guardErr
	}
	if err != nil {
		return &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	return nil
}
