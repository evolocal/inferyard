package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/cleanup"
	"inferyard/internal/hostlock"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var workspaceArtifactDirs = []string{
	"candidates",
	"bound",
	"results",
	"reports",
	"context-speed-operations",
	"sweeps",
}

type WorkspaceCleanupResult struct {
	Removed []string `json:"removed"`
}

type cleanupTarget struct {
	path         string
	contentsOnly bool
}

type wsTargetRule struct {
	requireDir        bool
	requireReg        bool
	checkProtected    bool
	allowContentsOnly bool
	dedup             bool
}

type cleanupTargetCollector struct {
	canonWS          string
	wsPresent        bool
	protectedRoots   []string
	activeEngineLogs []string
	seen             []string
	targets          []cleanupTarget
}

func isEngineLogFilename(name string) bool {
	return strings.HasPrefix(name, "engine-") && strings.HasSuffix(name, ".log") && len(name) > len("engine-.log")
}

func (c *cleanupTargetCollector) isActiveEngineLog(canonPath string) bool {
	return slices.ContainsFunc(c.activeEngineLogs, func(active string) bool {
		return sameFileOrPath(canonPath, active)
	})
}

func validCleanupEntryMode(st os.FileInfo, rule wsTargetRule) bool {
	if st.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if rule.requireDir && !st.IsDir() {
		return false
	}
	return !rule.requireReg || st.Mode().IsRegular()
}

func (c *cleanupTargetCollector) addWSTarget(target string, rule wsTargetRule) *ApiError {
	st, err := os.Lstat(target)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !validCleanupEntryMode(st, rule) {
		return Err("io_error")
	}
	canonTarget, cErr := canonical(target)
	if cErr != nil || sameFileOrPath(canonTarget, c.canonWS) || !pathWithinDirSameFS(c.canonWS, canonTarget) {
		return Err("io_error")
	}
	if rule.checkProtected && overlapsAnyRoot(canonTarget, c.protectedRoots) {
		return Err("io_error")
	}
	if !rule.dedup || appendUniqueSamePath(&c.seen, canonTarget) {
		c.targets = append(c.targets, cleanupTarget{path: target, contentsOnly: rule.allowContentsOnly && st.IsDir()})
	}
	return nil
}

func (c *cleanupTargetCollector) collectWorkspace(wsPath string) *ApiError {
	if isSymlinkPath(wsPath) {
		return Err("io_error")
	}
	info, err := os.Lstat(wsPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !info.IsDir() {
		return Err("io_error")
	}
	if !isInitializedWorkspace(wsPath) {
		return Err("settings_incomplete")
	}
	canonWS, cErr := canonical(wsPath)
	if cErr != nil || !filepath.IsAbs(canonWS) {
		return Err("io_error")
	}
	c.canonWS, c.wsPresent = canonWS, true
	dirRule := wsTargetRule{checkProtected: true, allowContentsOnly: true, dedup: true}
	for _, name := range workspaceArtifactDirs {
		if apiErr := c.addWSTarget(filepath.Join(wsPath, name), dirRule); apiErr != nil {
			return apiErr
		}
	}
	if apiErr := c.collectWorkspaceLogs(wsPath); apiErr != nil {
		return apiErr
	}
	return c.addWSTarget(filepath.Join(wsPath, exclusivitySidecarName), wsTargetRule{requireReg: true})
}

func (c *cleanupTargetCollector) collectWorkspaceLogs(wsPath string) *ApiError {
	logsDir := filepath.Join(wsPath, "logs")
	st, err := os.Lstat(logsDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return Err("io_error")
	}
	canonLogs, cErr := canonical(logsDir)
	if cErr != nil || sameFileOrPath(canonLogs, c.canonWS) || !pathWithinDirSameFS(c.canonWS, canonLogs) {
		return Err("io_error")
	}
	if apiErr := c.addWSTarget(filepath.Join(logsDir, "context-speed-tasks"), wsTargetRule{requireDir: true, checkProtected: true, dedup: true}); apiErr != nil {
		return apiErr
	}
	entries, readErr := os.ReadDir(logsDir)
	if readErr != nil {
		return Err("io_error")
	}
	for _, entry := range entries {
		name := entry.Name()
		if !isEngineLogFilename(name) {
			continue
		}
		full := filepath.Join(logsDir, name)
		info, lErr := os.Lstat(full)
		if os.IsNotExist(lErr) {
			continue
		}
		if lErr != nil || info.Mode()&os.ModeSymlink != 0 {
			return Err("io_error")
		}
		if !info.Mode().IsRegular() {
			continue
		}
		canonLog, canonErr := canonical(full)
		if canonErr != nil || !pathWithinDirSameFS(canonLogs, canonLog) {
			return Err("io_error")
		}
		if c.isActiveEngineLog(canonLog) {
			continue
		}
		if apiErr := c.addWSTarget(full, wsTargetRule{requireReg: true, checkProtected: true, dedup: true}); apiErr != nil {
			return apiErr
		}
	}
	return nil
}

func (c *cleanupTargetCollector) collectExternalArtifactDir(dirPath string) *ApiError {
	if isSymlinkPath(dirPath) {
		return Err("io_error")
	}
	st, err := os.Lstat(dirPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return Err("io_error")
	}
	if !st.IsDir() {
		return nil
	}
	canonDir, cErr := canonical(dirPath)
	if cErr != nil || !filepath.IsAbs(canonDir) {
		return Err("io_error")
	}
	if (c.wsPresent && sameFileOrPath(canonDir, c.canonWS)) || !appendUniqueSamePath(&c.seen, canonDir) {
		return nil
	}
	if overlapsAnyRoot(canonDir, c.protectedRoots) {
		return Err("io_error")
	}
	c.targets = append(c.targets, cleanupTarget{path: dirPath, contentsOnly: true})
	return nil
}

func removeCleanupTargets(targets []cleanupTarget) ([]string, *ApiError) {
	removed := []string{}
	for _, t := range targets {
		if !t.contentsOnly {
			if os.RemoveAll(t.path) != nil {
				return nil, Err("io_error")
			}
			removed = append(removed, t.path)
			continue
		}
		entries, readErr := os.ReadDir(t.path)
		if readErr != nil {
			return nil, Err("io_error")
		}
		for _, entry := range entries {
			child := filepath.Join(t.path, entry.Name())
			if isSymlinkPath(child) || os.RemoveAll(child) != nil {
				return nil, Err("io_error")
			}
			removed = append(removed, child)
		}
	}
	return removed, nil
}

func (s *Service) acquireCleanupLock() *ApiError {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return Err("service_closing")
	}
	if s.orphan != nil || len(s.orphanedServices) > 0 || len(s.preparingServices) > 0 || s.deletingAssets > 0 || s.activeSweep != "" || s.runsActiveLocked() {
		return Err("run_active")
	}
	s.deletingAssets++
	return nil
}

type resolvedCleanupPaths struct {
	workspace string
	results   string
	reports   string
}

func (s *Service) resolveCleanupPaths(u UserSettings, paths *BoundPaths) (resolvedCleanupPaths, bool) {
	var out resolvedCleanupPaths
	ws := workspaceRoot(u)
	if paths != nil && strings.TrimSpace(paths.Workspace) != "" {
		ws = ptr(paths.Workspace)
	}
	if ws != nil {
		out.workspace = strings.TrimSpace(*ws)
	}
	if extResults := s.resultsRoot(u); extResults != nil {
		out.results = strings.TrimSpace(*extResults)
	}
	if extReports := s.reportsRoot(u); extReports != nil {
		out.reports = strings.TrimSpace(*extReports)
	}
	return out, out.workspace != "" || out.results != "" || out.reports != ""
}

func (s *Service) activeEngineLogPaths(wsPath string) []string {
	var active []string
	addPath := func(lp string) {
		lp = strings.TrimSpace(lp)
		if lp == "" {
			return
		}
		if c, err := canonical(lp); err == nil && filepath.IsAbs(c) {
			appendUniqueSamePath(&active, c)
			return
		}
		appendUniqueSamePath(&active, filepath.Clean(lp))
	}

	s.mu.Lock()
	addEntry := func(e *engineEntry) {
		if e == nil || !isActiveServiceState(e.state.State) {
			return
		}
		addPath(e.state.LogPath)
	}
	for _, e := range s.services {
		addEntry(e)
	}
	s.mu.Unlock()

	ws := strings.TrimSpace(wsPath)
	if ws == "" {
		return active
	}
	inspectOwnerJSON := func(raw []byte) {
		var owner engineOwner
		if json.Unmarshal(raw, &owner) != nil {
			return
		}
		logFile := strings.TrimSpace(owner.LogFile)
		if logFile == "" || filepath.Base(logFile) != logFile {
			return
		}
		if s.ownerLogProcessPossiblyAlive(owner) {
			addPath(filepath.Join(ws, "logs", logFile))
		}
	}
	if wdb, _, err := s.workspaceDBFor(ws, false); err == nil && wdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		rows, lErr := wdb.ListServiceOwners(ctx)
		cancel()
		if lErr == nil {
			for _, row := range rows {
				inspectOwnerJSON([]byte(row.OwnerJSON))
			}
		}
	}
	inspectLegacy := func(ownerFile string) {
		info, err := os.Lstat(ownerFile)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return
		}
		if raw, err := os.ReadFile(ownerFile); err == nil {
			inspectOwnerJSON(raw)
		}
	}
	inspectLegacy(ownerPath(ws))
	if entries, err := os.ReadDir(serviceOwnersDir(ws)); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".json") {
				inspectLegacy(filepath.Join(serviceOwnersDir(ws), ent.Name()))
			}
		}
	}
	return active
}

func (s *Service) ownerLogProcessPossiblyAlive(owner engineOwner) bool {
	if owner.PID <= 0 || owner.StartTicks <= 0 {
		return true
	}
	ticks, err := s.processTicks(owner.PID)
	if err != nil {
		return !os.IsNotExist(err)
	}
	return ticks == owner.StartTicks
}

func (s *Service) clearTerminalRunsAndNotify() {
	s.caches.clearAll()
	s.mu.Lock()
	s.history = RunHistoryResponse{}
	beforeRuns := len(s.runs)
	s.runs = slices.DeleteFunc(s.runs, func(r *runEntry) bool { return r == nil || terminal(r.Task.State) })
	removedRuns := beforeRuns - len(s.runs)
	s.mu.Unlock()
	if removedRuns > 0 && s.Bus != nil {
		_ = s.Bus.Publish("run.cleaned", map[string]any{"removed": removedRuns})
	}
}

func (s *Service) resolveHostLockPath() string {
	if strings.TrimSpace(s.hostStatePath) != "" {
		return filepath.Join(filepath.Dir(s.hostStatePath), hostlock.LockFileName)
	}
	return ""
}

func (s *Service) CleanWorkspaceArtifacts() (WorkspaceCleanupResult, *ApiError) {
	if apiErr := s.acquireCleanupLock(); apiErr != nil {
		return WorkspaceCleanupResult{}, apiErr
	}
	defer func() {
		s.mu.Lock()
		s.deletingAssets--
		s.mu.Unlock()
	}()
	if err := cleanup.CheckHostLockIdle(s.resolveHostLockPath()); err != nil {
		return WorkspaceCleanupResult{}, Err("run_active")
	}

	u, paths := s.userSettings(), s.BoundPaths()
	resolved, ok := s.resolveCleanupPaths(u, paths)
	if !ok {
		return WorkspaceCleanupResult{}, Err("settings_incomplete")
	}
	collector := cleanupTargetCollector{
		protectedRoots:   canonicalProtectedRoots(u, paths),
		activeEngineLogs: s.activeEngineLogPaths(resolved.workspace),
		targets:          make([]cleanupTarget, 0, len(workspaceArtifactDirs)+4),
	}
	if resolved.workspace != "" {
		if apiErr := collector.collectWorkspace(filepath.Clean(resolved.workspace)); apiErr != nil {
			return WorkspaceCleanupResult{}, apiErr
		}
	}
	if resolved.results != "" {
		if apiErr := collector.collectExternalArtifactDir(filepath.Clean(resolved.results)); apiErr != nil {
			return WorkspaceCleanupResult{}, apiErr
		}
	}
	if resolved.reports != "" {
		if apiErr := collector.collectExternalArtifactDir(filepath.Clean(resolved.reports)); apiErr != nil {
			return WorkspaceCleanupResult{}, apiErr
		}
	}
	s.sweepIOMu.Lock()
	removed, apiErr := removeCleanupTargets(collector.targets)
	var dbCleanErr error
	if apiErr == nil && resolved.workspace != "" {
		dbCleanErr = s.clearWorkspaceDBArtifacts(filepath.Clean(resolved.workspace))
	}
	s.sweepIOMu.Unlock()
	if apiErr != nil {
		return WorkspaceCleanupResult{}, apiErr
	}
	if dbCleanErr != nil {
		return WorkspaceCleanupResult{}, Err("io_error")
	}
	s.clearTerminalRunsAndNotify()
	return WorkspaceCleanupResult{Removed: removed}, nil
}

func (s *Service) CleanRemoteReportCache(nodeIDs ...string) (WorkspaceCleanupResult, *ApiError) {
	if len(nodeIDs) > 1 {
		return WorkspaceCleanupResult{}, Err("invalid_request")
	}
	nodeID := ""
	if len(nodeIDs) == 1 {
		nodeID = nodeIDs[0]
		if nodeID != "" && !validNodeID(nodeID) {
			return WorkspaceCleanupResult{}, Err("invalid_request")
		}
	}
	if apiErr := s.acquireCleanupLock(); apiErr != nil {
		return WorkspaceCleanupResult{}, apiErr
	}
	defer func() {
		s.mu.Lock()
		s.deletingAssets--
		s.mu.Unlock()
	}()
	root, apiErr := s.remoteReportsRoot()
	if apiErr != nil {
		return WorkspaceCleanupResult{}, apiErr
	}
	target := root
	if nodeID != "" {
		target = filepath.Join(root, nodeID)
	}
	info, err := os.Lstat(target)
	targetExists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return WorkspaceCleanupResult{}, Err("io_error")
	}
	if targetExists && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0 || (nodeID != "" && !isNonSymlinkDir(root))) {
		return WorkspaceCleanupResult{}, Err("io_error")
	}
	if nodeID != "" && !targetExists && !isNonSymlinkDir(root) {
		if _, rootErr := os.Lstat(root); rootErr == nil {
			return WorkspaceCleanupResult{}, Err("io_error")
		} else if !os.IsNotExist(rootErr) {
			return WorkspaceCleanupResult{}, Err("io_error")
		}
	}
	scopeKey := s.remoteReportsScopeKey()
	removed := []string{}
	if sdb, dbErr := s.studioDB(false); dbErr == nil && sdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		deleted, delErr := sdb.deleteRemoteReports(ctx, scopeKey, nodeID)
		cancel()
		if delErr != nil {
			return WorkspaceCleanupResult{}, Err("io_error")
		}
		s.evictRemoteDBReportCaches(scopeKey, nodeID)
		if deleted > 0 {
			removed = append(removed, target)
		}
	}
	if !targetExists {
		return WorkspaceCleanupResult{Removed: removed}, nil
	}
	info, err = os.Lstat(target)
	if os.IsNotExist(err) {
		return WorkspaceCleanupResult{Removed: removed}, nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || (nodeID != "" && !isNonSymlinkDir(root)) {
		return WorkspaceCleanupResult{}, Err("io_error")
	}
	if os.RemoveAll(target) != nil {
		return WorkspaceCleanupResult{}, Err("io_error")
	}
	s.evictRemoteCachesUnder(target)
	if !slices.Contains(removed, target) {
		removed = append(removed, target)
	}
	return WorkspaceCleanupResult{Removed: removed}, nil
}

func canonicalProtectedRoots(u UserSettings, paths *BoundPaths) []string {
	wsEngines := workspaceEnginesRoot(u, paths)
	raw := activeModelRoots(u, paths)
	if wsEngines != "" {
		raw = append(raw, wsEngines)
	}
	raw = append(raw, readOnlyEngineRoots(paths)...)
	raw = append(raw, registeredInstallationProtectedPaths(u, paths, wsEngines)...)
	roots := make([]string, 0, len(raw))
	for _, r := range raw {
		if strings.TrimSpace(r) == "" {
			continue
		}
		resolved := filepath.Clean(r)
		if c, err := canonical(r); err == nil && filepath.IsAbs(c) {
			resolved = c
		}
		if filepath.IsAbs(resolved) {
			appendUniqueSamePath(&roots, resolved)
		}
	}
	return roots
}

func overlapsAnyRoot(canonTarget string, roots []string) bool {
	return slices.ContainsFunc(roots, func(root string) bool {
		return sameFileOrPath(canonTarget, root) || pathWithinDirSameFS(root, canonTarget) || pathWithinDirSameFS(canonTarget, root)
	})
}
