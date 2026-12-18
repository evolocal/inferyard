package core

import (
	"hash/fnv"
	"inferyard/studio/internal/l10n"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

type enginesCacheKey struct {
	locale        string
	settingsHash  uint64
	rootsHash     uint64
	downloadsHash uint64
	checksMutSeq  uint64
	manifestGen   uint64
}

type cachedEnginesSnapshot struct {
	key          enginesCacheKey
	watched      []registryWatchedPath
	builtAt      time.Time
	engines      []registryEntry
	installations []string
	watchedPaths []string
}

func cloneUserSettingsLight(u UserSettings) UserSettings {
	if u.WorkspaceRoot != nil {
		u.WorkspaceRoot = ptr(*u.WorkspaceRoot)
	}
	if u.DownloadProxy != nil {
		u.DownloadProxy = ptr(*u.DownloadProxy)
	}
	if u.KeepServicesOnQuit != nil {
		u.KeepServicesOnQuit = ptr(*u.KeepServicesOnQuit)
	}
	if u.ExtraModelsRoots != nil {
		u.ExtraModelsRoots = slices.Clone(u.ExtraModelsRoots)
	}
	if u.EngineInstallations != nil {
		u.EngineInstallations = slices.Clone(u.EngineInstallations)
	}
	if u.DefaultEngines != nil {
		cp := make(map[string]string, len(u.DefaultEngines))
		for k, v := range u.DefaultEngines {
			cp[k] = v
		}
		u.DefaultEngines = cp
	}
	return u
}

func cloneDownloadTaskLight(t DownloadTask) DownloadTask {
	if t.FinishedAt != nil {
		t.FinishedAt = ptr(*t.FinishedAt)
	}
	if t.EnginePath != nil {
		t.EnginePath = ptr(*t.EnginePath)
	}
	return t
}

func cloneRegistryEntry(e registryEntry) registryEntry {
	if e.assetFiles != nil {
		e.assetFiles = slices.Clone(e.assetFiles)
	}
	e.model.SizeBytes = cloneInt64Ptr(e.model.SizeBytes)
	e.model.ResidentBytes = cloneInt64Ptr(e.model.ResidentBytes)
	e.model.ContextLength = cloneInt64Ptr(e.model.ContextLength)
	e.model.FileType = cloneInt64Ptr(e.model.FileType)
	if e.model.CoveredPaths != nil {
		e.model.CoveredPaths = slices.Clone(e.model.CoveredPaths)
	}
	return e
}

func cloneRegistryEntries(in []registryEntry) []registryEntry {
	if in == nil {
		return nil
	}
	out := make([]registryEntry, len(in))
	for i, e := range in {
		out[i] = cloneRegistryEntry(e)
	}
	return out
}

func (s *Service) snapshotEnginesInputs() (UserSettings, []DownloadTask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := cloneUserSettingsLight(s.settings)
	tasks := make([]DownloadTask, len(s.downloads))
	for i, d := range s.downloads {
		tasks[i] = cloneDownloadTaskLight(d.Task)
	}
	return u, tasks
}

func hashEngineDownloads(tasks []DownloadTask) uint64 {
	h := fnv.New64a()
	for _, t := range tasks {
		if t.Kind != "engine" {
			continue
		}
		fnvWriteStr(h, t.TaskId)
		fnvWriteStr(h, t.State)
		fnvWriteStr(h, t.OutDir)
		fnvWriteStr(h, t.OutName)
		fnvWriteOptStr(h, t.EnginePath)
		fnvWriteStr(h, t.SourceUrl)
		fnvWriteOptStr(h, t.FinishedAt)
	}
	return h.Sum64()
}

func hashEngineRoots(roots []string) uint64 {
	h := fnv.New64a()
	fnvWriteU64(h, uint64(len(roots)))
	for _, r := range roots {
		fnvWriteStr(h, r)
	}
	return h.Sum64()
}

func (s *Service) makeEnginesCacheKey(u UserSettings, tasks []DownloadTask, roots []string) enginesCacheKey {
	settingsHash := hashRegistrySettings(u)
	if s.paths != nil && len(s.paths.ReadOnlyEngines) > 0 {
		h := fnv.New64a()
		fnvWriteU64(h, settingsHash)
		for _, r := range s.paths.ReadOnlyEngines {
			fnvWriteStr(h, r)
		}
		settingsHash = h.Sum64()
	}
	return enginesCacheKey{
		locale:        l10n.CurrentLocale(),
		settingsHash:  settingsHash,
		rootsHash:     hashEngineRoots(roots),
		downloadsHash: hashEngineDownloads(tasks),
		checksMutSeq:  s.checkMutSeq.Load(),
		manifestGen:   manifestCacheGen.Load(),
	}
}

func collectEngineOnlyWatched(engineRoots, visitedDirs []string, wsEngines string, paths *BoundPaths, installations []string, entries []registryEntry) []registryWatchedPath {
	seen := make(map[string]struct{}, 48)
	watched := make([]registryWatchedPath, 0, 48)
	add := func(p string) {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			return
		}
		clean := filepath.Clean(trimmed)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		watched = append(watched, statWatchedPath(clean))
	}
	for _, d := range visitedDirs {
		add(d)
	}
	for _, r := range engineRoots {
		add(r)
		add(filepath.Join(r, enginesManifestFilename))
	}
	if wsEngines != "" {
		add(wsEngines)
		add(filepath.Join(wsEngines, enginesManifestFilename))
	}
	for _, r := range readOnlyEngineRoots(paths) {
		add(r)
		add(filepath.Join(r, enginesManifestFilename))
	}
	for _, inst := range installations {
		add(inst)
		add(filepath.Dir(inst))
	}
	for _, e := range entries {
		add(e.path)
		add(e.rawPath)
		add(e.receipt)
		dir := filepath.Dir(e.path)
		for _, root := range uniqueCleanPaths([]string{dir, filepath.Dir(dir)}) {
			add(root)
			add(filepath.Join(root, "engine-prepare.json"))
			add(filepath.Join(root, "runtime-receipt.json"))
			add(filepath.Join(root, ".inferyard-runtime.json"))
			add(filepath.Join(root, managedEngineReceiptName))
		}
		if venvRoot := venvRootFromEntry(e); venvRoot != "" {
			add(filepath.Join(venvRoot, "lib"))
			add(filepath.Join(venvRoot, "lib64"))
			for _, siteDir := range venvSitePackagesDirsCached(venvRoot) {
				add(siteDir)
			}
		}
	}
	return watched
}

func (s *Service) lookupEnginesSnapCache(key enginesCacheKey) ([]registryEntry, []string, []string, bool) {
	s.caches.mu.Lock()
	snap := s.caches.enginesSnap
	s.caches.mu.Unlock()
	if snap == nil || snap.key != key || time.Since(snap.builtAt) >= registryCacheTTL || !watchedPathsUnchanged(snap.watched) {
		return nil, nil, nil, false
	}
	return cloneRegistryEntries(snap.engines), append([]string(nil), snap.installations...), append([]string(nil), snap.watchedPaths...), true
}

func (s *Service) storeEnginesSnapCache(key enginesCacheKey, watched []registryWatchedPath, engines []registryEntry, installations, watchedPaths []string) {
	entry := &cachedEnginesSnapshot{
		key:           key,
		watched:       watched,
		builtAt:       time.Now(),
		engines:       cloneRegistryEntries(engines),
		installations: append([]string(nil), installations...),
		watchedPaths:  append([]string(nil), watchedPaths...),
	}
	s.caches.mu.Lock()
	s.caches.enginesSnap = entry
	s.caches.mu.Unlock()
}

func (s *Service) scanRegistryEnginesUncached(u UserSettings, tasks []DownloadTask, roots []string, wsEngines string) ([]registryEntry, []string, []string) {
	entries, visitedDirs := scanEngineBinariesWithDirs(roots...)
	engineIdx := indexScannedEngines(entries, roots, u)
	tmp := registryData{engines: entries}
	s.mergeCompletedEngineDownloads(tasks, u, engineIdx, &tmp)
	entries = tmp.engines

	installations := allKnownEngineInstallations(u, wsEngines, readOnlyEngineRoots(s.paths)...)
	entries = dropInstalledBareBinaries(append(entries, installationEntries(installations)...), installations)
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if !a.downloaded.Equal(b.downloaded) {
			return a.downloaded.After(b.downloaded)
		}
		return a.modified.After(b.modified)
	})
	nameEntries(entries, true)
	applyManagedEngineMetadataWithDB(entries, wsEngines, s.workspaceDBForEngineCache())
	s.applyVerifiedEngineChecks(entries)
	if len(entries) > 0 && !entries[0].downloaded.IsZero() {
		entries[0].engine.LatestDownload = true
	}
	return entries, installations, visitedDirs
}

func (s *Service) mergeCompletedEngineDownloads(tasks []DownloadTask, u UserSettings, engines map[string]int, data *registryData) {
	engRoot := filepath.Join(str(workspaceRoot(u)), "engines")
	if s.paths != nil {
		engRoot = s.paths.Engines
	}
	for _, task := range tasks {
		if task.State != "done" || task.Kind != "engine" {
			continue
		}
		if entry, path, ok := downloadedEngineEntry(task, engRoot); ok {
			if i, found := engines[path]; found {
				data.engines[i] = entry
			} else {
				engines[path] = len(data.engines)
				data.engines = append(data.engines, entry)
			}
		}
	}
}

// registryEngines returns only the discovered engine entries without scanning
// models, PolyStrata model configs, source receipts, or disk free metrics.
func (s *Service) registryEngines() []registryEntry {
	u, tasks := s.snapshotEnginesInputs()
	rootsFor := s.getRegistryRoots()
	if rootsFor == nil {
		rootsFor = EngineRoots
	}
	roots := rootsFor(str(u.WorkspaceRoot))
	key := s.makeEnginesCacheKey(u, tasks, roots)
	if engines, _, _, ok := s.lookupEnginesSnapCache(key); ok {
		return engines
	}
	wsEngines := workspaceEnginesRoot(u, s.paths)
	entries, installations, visitedDirs := s.scanRegistryEnginesUncached(u, tasks, roots, wsEngines)
	watched := collectEngineOnlyWatched(roots, visitedDirs, wsEngines, s.paths, installations, entries)
	s.storeEnginesSnapCache(key, watched, entries, installations, visitedDirs)
	return entries
}
