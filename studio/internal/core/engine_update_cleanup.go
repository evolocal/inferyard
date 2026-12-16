package core

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type replacedEngineTarget struct {
	name    string
	dir     string
	exePath string
	entry   registryEntry
}

func pathSameOrWithin(dir, p string) bool {
	return sameFileOrPath(p, dir) || withinCanonicalDir(dir, p)
}

func entryRawOrPath(entry registryEntry) string {
	return cmp.Or(strings.TrimSpace(entry.rawPath), entry.path)
}

func parsePreparedEngineDetailsMap(rawDetails map[string]any, outDir, sourceURL string) (string, int64, string, bool) {
	if rawDetails == nil {
		return "", 0, "", false
	}
	encoded, err := json.Marshal(rawDetails)
	if err != nil {
		return "", 0, "", false
	}
	var details struct {
		Engine string `json:"engine"`
		Bytes  int64  `json:"bytes"`
		Sha256 string `json:"sha256"`
	}
	if err := json.Unmarshal(encoded, &details); err != nil || details.Engine == "" || details.Bytes < 0 || len(details.Sha256) != 64 {
		return "", 0, "", false
	}
	if writeManagedEngineReceipt(outDir, managedBinaryReceipt(sourceURL)) != nil {
		return "", 0, "", false
	}
	return details.Engine, details.Bytes, details.Sha256, true
}

func hasSymlinkBetween(canonBase, rawDescendant string) bool {
	if canonBase == "" || strings.TrimSpace(rawDescendant) == "" {
		return true
	}
	rel, err := filepath.Rel(canonBase, filepath.Clean(rawDescendant))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	cur := canonBase
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		if isSymlinkPath(cur) {
			return true
		}
	}
	return false
}

func (s *Service) validateManagedEngineDir(targetDir string, u UserSettings) (string, string, bool) {
	wsEngines := workspaceEnginesRoot(u, s.paths)
	if wsEngines == "" || isSymlinkPath(wsEngines) {
		return "", "", false
	}
	canonWS, err := canonical(wsEngines)
	if err != nil || !filepath.IsAbs(canonWS) {
		return "", "", false
	}
	info, err := os.Lstat(targetDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", "", false
	}
	canonDir, err := canonical(targetDir)
	if err != nil {
		return "", "", false
	}
	if _, ok := strictlyInsideAnyRoot(canonDir, []string{canonWS}); !ok {
		return "", "", false
	}
	if overlapsResultsRoot(canonDir, derivedResultsRoot(u, s.paths)) {
		return "", "", false
	}
	return canonWS, canonDir, true
}

func (s *Service) resolveReplacedManagedBinaryTarget(name string, entry registryEntry, allEngines []registryEntry) *replacedEngineTarget {
	if entry.installation != "" || strings.TrimSpace(entry.path) == "" {
		return nil
	}
	u := s.userSettings()
	wsEngines := workspaceEnginesRoot(u, s.paths)
	if wsEngines == "" || isSymlinkPath(wsEngines) || isSymlinkPath(entry.rawPath) || isSymlinkPath(entry.path) {
		return nil
	}
	canonWS, err := canonical(wsEngines)
	if err != nil || !filepath.IsAbs(canonWS) {
		return nil
	}
	canonAsset, err := canonical(entry.path)
	if err != nil {
		return nil
	}
	if _, ok := strictlyInsideAnyRoot(canonAsset, []string{canonWS}); !ok {
		return nil
	}
	rawCheck := entryRawOrPath(entry)
	if hasSymlinkBetween(canonWS, rawCheck) && hasSymlinkBetween(filepath.Clean(wsEngines), rawCheck) {
		return nil
	}
	assets := make([]EngineAsset, 0, len(allEngines))
	for _, item := range allEngines {
		assets = append(assets, EngineAsset{Name: item.engine.Name, Path: item.path})
	}
	targetDir := resolveEngineDeleteTarget(canonAsset, canonWS, name, assets)
	if targetDir == "" || sameFileOrPath(targetDir, canonAsset) || sameFileOrPath(targetDir, canonWS) {
		return nil
	}
	_, canonDir, ok := s.validateManagedEngineDir(targetDir, u)
	if !ok {
		return nil
	}
	for _, other := range allEngines {
		if other.path == "" || sameFileOrPath(other.path, canonAsset) {
			continue
		}
		if otherCanon, err := canonical(other.path); err == nil && pathSameOrWithin(canonDir, otherCanon) {
			return nil
		}
	}
	return &replacedEngineTarget{name: name, dir: canonDir, exePath: resolveEngineExecutablePath(entry), entry: entry}
}

func (s *Service) isEngineDirInUseLocked(canonDir string) bool {
	inDir := func(raw string) bool {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			return false
		}
		cand := filepath.Clean(trimmed)
		if pathSameOrWithin(canonDir, cand) {
			return true
		}
		c, err := canonical(cand)
		return err == nil && pathSameOrWithin(canonDir, c)
	}
	checkSvc := func(e *engineEntry) bool {
		return e != nil && isActiveServiceState(e.state.State) && (inDir(e.state.Executable) || (e.cmd != nil && inDir(e.cmd.Path)))
	}
	if checkSvc(s.engine) {
		return true
	}
	for _, svc := range s.services {
		if checkSvc(svc) {
			return true
		}
	}
	for _, r := range s.runs {
		if r != nil && !terminal(r.Task.State) && r.Task.CandidatePath != nil && inDir(*r.Task.CandidatePath) {
			return true
		}
	}
	for _, d := range s.downloads {
		if d != nil && d.Task.State == "downloading" && ((d.Task.InstallationPath != nil && inDir(*d.Task.InstallationPath)) || (d.Task.OutDir != "" && inDir(d.Task.OutDir))) {
			return true
		}
	}
	return false
}

func (s *Service) canCleanupReplacedManagedBinary(replaced *replacedEngineTarget, newOutDir string) (string, bool) {
	if replaced == nil || strings.TrimSpace(replaced.dir) == "" || isSymlinkPath(replaced.dir) {
		return "", false
	}
	_, canonOld, ok := s.validateManagedEngineDir(replaced.dir, s.userSettings())
	if !ok {
		return "", false
	}
	canonNew, err := canonical(newOutDir)
	if err != nil || pathSameOrWithin(canonOld, canonNew) || withinCanonicalDir(canonNew, canonOld) {
		return "", false
	}
	if verifyAssetTreeSafe(canonOld, true) != nil {
		return "", false
	}
	return canonOld, true
}

func (s *Service) clearReplacedEngineCheckCache(canonOld, exePath string) {
	if s.engineUpdater != nil && exePath != "" {
		s.engineUpdater.clearBinaryVersion(exePath)
	}
	s.checkMu.Lock()
	for path := range s.checks {
		if pathSameOrWithin(canonOld, path) {
			delete(s.checks, path)
			s.checkMutSeq.Add(1)
		}
	}
	for path := range s.checkInflight {
		if pathSameOrWithin(canonOld, path) {
			delete(s.checkInflight, path)
		}
	}
	s.checkNames = slices.DeleteFunc(s.checkNames, func(t engineCheckTarget) bool { return pathSameOrWithin(canonOld, t.path) })
	s.checkMu.Unlock()
}

func (s *Service) cleanupReplacedManagedBinaryEngine(replaced *replacedEngineTarget, newOutDir string) {
	canonOld, ok := s.canCleanupReplacedManagedBinary(replaced, newOutDir)
	if !ok {
		return
	}

	s.mu.Lock()
	if s.isEngineActiveLocked(replaced.name, replaced.entry) || s.isEngineDirInUseLocked(canonOld) {
		s.mu.Unlock()
		return
	}
	s.deletingAssets++
	s.mu.Unlock()

	removeErr := os.RemoveAll(canonOld)
	if removeErr == nil {
		_ = removeEngineManifestEntry(canonOld)
	}

	s.mu.Lock()
	if removeErr == nil {
		s.pruneAssetSnapshotLocked("engine", canonOld)
	}
	s.deletingAssets--
	s.mu.Unlock()

	if removeErr != nil {
		return
	}
	s.pruneDefaultEnginePath(canonOld)
	s.clearReplacedEngineCheckCache(canonOld, replaced.exePath)
}

func (s *Service) resolveReplacedManagedInstallTarget(name string, entry registryEntry, resolveDir func(rawPath, canonPath, wsEngines string, resultsRoot *string) (string, bool)) *replacedEngineTarget {
	if entry.installation == "" || strings.TrimSpace(entry.path) == "" {
		return nil
	}
	u := s.userSettings()
	installDir, ok := resolveDir(entryRawOrPath(entry), entry.path, workspaceEnginesRoot(u, s.paths), derivedResultsRoot(u, s.paths))
	if !ok {
		return nil
	}
	return &replacedEngineTarget{name: name, dir: installDir, exePath: resolveEngineExecutablePath(entry), entry: entry}
}

func (s *Service) cleanupReplacedManagedInstallEngine(replaced *replacedEngineTarget, newInstPath string, deleteFn func(*replacedEngineTarget)) {
	if replaced == nil || strings.TrimSpace(replaced.dir) == "" || strings.TrimSpace(newInstPath) == "" {
		return
	}
	canonNewInst, err := canonical(newInstPath)
	if err != nil {
		return
	}
	newInstallDir := filepath.Dir(canonNewInst)
	if pathSameOrWithin(replaced.dir, newInstallDir) || withinCanonicalDir(newInstallDir, replaced.dir) {
		return
	}
	deleteFn(replaced)
	if s.engineUpdater != nil && replaced.exePath != "" {
		s.engineUpdater.clearBinaryVersion(replaced.exePath)
	}
}

func (s *Service) resolveReplacedManagedPolystrataTarget(name string, entry registryEntry) *replacedEngineTarget {
	return s.resolveReplacedManagedInstallTarget(name, entry, managedPolystrataInstallDir)
}

func (s *Service) cleanupReplacedManagedPolystrataEngine(replaced *replacedEngineTarget, newInstPath string) {
	s.cleanupReplacedManagedInstallEngine(replaced, newInstPath, func(r *replacedEngineTarget) {
		_, _ = s.deleteManagedPolystrataInstall(r.name, r.entry.path, entryRawOrPath(r.entry), "", "", r)
	})
}

func (s *Service) resolveReplacedManagedStrataTarget(name string, entry registryEntry) *replacedEngineTarget {
	return s.resolveReplacedManagedInstallTarget(name, entry, managedStrataInstallDir)
}

func (s *Service) cleanupReplacedManagedStrataEngine(replaced *replacedEngineTarget, newInstPath string) {
	s.cleanupReplacedManagedInstallEngine(replaced, newInstPath, func(r *replacedEngineTarget) {
		if !managedVenvHasExternalDependents(r.dir, r.entry.path, s.registry().engines) {
			_ = s.runDeleteManagedDirEngine(r.entry.publicEngine(), "", "", managedStrataScope, managedStrataInstallDirResolver, r)
		}
	})
}
