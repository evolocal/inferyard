package core

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"inferyard/studio/internal/l10n"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type inodeAcc struct {
	size         int64
	nlink, count uint64
}

type inodeByteCounter struct {
	inodes map[fileInodeKey]*inodeAcc
	direct int64
}

func newInodeByteCounter() *inodeByteCounter {
	return &inodeByteCounter{inodes: map[fileInodeKey]*inodeAcc{}}
}

func (c *inodeByteCounter) add(path string, info os.FileInfo) {
	if info == nil || !info.Mode().IsRegular() {
		return
	}
	if key, nlink, ok := fileInodeLinks(path, info); ok {
		acc, exists := c.inodes[key]
		if !exists {
			acc = &inodeAcc{size: info.Size(), nlink: nlink}
			c.inodes[key] = acc
		}
		acc.count++
		return
	}
	c.direct += info.Size()
}

func (c *inodeByteCounter) total() int64 {
	total := c.direct
	for _, acc := range c.inodes {
		if acc.count >= acc.nlink {
			total += acc.size
		}
	}
	return total
}

func (s *Service) beginAssetDelete(busyFn func() bool) (UserSettings, *BoundPaths, func(), *ApiError) {
	s.mu.Lock()
	busy := s.assetWorkspaceBusyLocked()
	if busyFn != nil {
		busy = busyFn()
	}
	if busy {
		s.mu.Unlock()
		return UserSettings{}, nil, nil, workspaceBusyError()
	}
	s.deletingAssets++
	u, paths := clone(s.settings), s.paths
	s.mu.Unlock()
	return u, paths, func() {
		s.mu.Lock()
		s.deletingAssets--
		s.mu.Unlock()
	}, nil
}

func (s *Service) stageUninstallManagedDirLocked(
	u UserSettings, installDir string, removeRaw map[string]bool, checkWritable bool,
) (string, *ApiError) {
	stagedDir := filepath.Join(filepath.Dir(installDir), ".inferyard-uninstall-"+filepath.Base(installDir)+"-"+uuid())
	if os.Rename(installDir, stagedDir) != nil {
		return "", Err("internal_error")
	}
	if checkWritable && checkDirTreeWritable(stagedDir) != nil {
		_ = os.Rename(stagedDir, installDir)
		return "", Err("internal_error")
	}
	nextU := clone(u)
	prunedDefault := pruneDefaultEngines(&nextU, installDir)
	if len(removeRaw) > 0 || prunedDefault {
		if len(removeRaw) > 0 {
			nextU.EngineInstallations = slices.DeleteFunc(slices.Clone(nextU.EngineInstallations), func(raw string) bool { return removeRaw[raw] })
		}
		if _, saveErr := s.saveSettings(nextU); saveErr != nil {
			_ = os.Rename(stagedDir, installDir)
			return "", saveErr
		}
	}
	return stagedDir, nil
}

func (s *Service) finishUninstallManagedDir(stagedDir, installDir, engPath string, pruneModels bool) (bool, *ApiError) {
	rmErr := removeStagedManagedEngineDir(stagedDir)
	_ = removeEngineManifestEntry(installDir)
	s.mu.Lock()
	s.pruneAssetSnapshotLocked("engine", installDir)
	if pruneModels {
		s.pruneAssetSnapshotLocked("model", installDir)
	}
	s.mu.Unlock()

	matches := func(p string) bool { return (engPath != "" && sameDirectoryEntry(p, engPath)) || pathWithinDirSameFS(installDir, p) }
	s.checkMu.Lock()
	for path := range s.checks {
		if matches(path) {
			delete(s.checks, path)
			s.checkMutSeq.Add(1)
		}
	}
	for path := range s.checkInflight {
		if matches(path) {
			delete(s.checkInflight, path)
		}
	}
	s.checkNames = slices.DeleteFunc(s.checkNames, func(t engineCheckTarget) bool { return matches(t.path) })
	s.checkMu.Unlock()

	if rmErr != nil && !os.IsNotExist(rmErr) {
		apiErr := Err("internal_error")
		apiErr.Message = l10n.TR("core.asset.err.polystrata_staged_cleanup_failed")
		return true, apiErr
	}
	return true, nil
}

func (s *Service) deleteManagedLocalInstallationEngine(name string, eng EngineAsset, expectedTarget, expectedFP string) *ApiError {
	switch {
	case eng.Family == "polystrata":
		return s.deleteManagedPolystrataEngine(name, eng, expectedTarget, expectedFP)
	case eng.Family == "strata":
		return s.deleteManagedStrataEngine(eng, expectedTarget, expectedFP)
	case eng.InstallMode == managedEngineVenvInstallMode || (eng.InstallMode == "binary" && eng.Family == "ninfer"):
		return s.deleteManagedVenvEngine(eng, expectedTarget, expectedFP)
	default:
		return errAssetNotDeletable()
	}
}

func managedVenvHasExternalDependents(installDir, selfCanonPath string, engines []registryEntry) bool {
	if otherEngineSharesInstallDir(installDir, selfCanonPath, engines) {
		return true
	}
	for _, other := range engines {
		if other.installation == "" || sameDirectoryEntry(other.path, selfCanonPath) {
			continue
		}
		decl, ok := readInstallationDecl(other.installation)
		if !ok {
			continue
		}
		for _, raw := range decl.referencedPaths() {
			if trimmed := strings.TrimSpace(raw); trimmed != "" && (pathWithinDirSameFS(installDir, trimmed) || pathWithinDirSameFS(installDir, cleanOrCanonical(trimmed))) {
				return true
			}
		}
	}
	return false
}

func managedVenvInstallDir(rawInstPath, canonInstPath, wsEnginesRoot string, resultsRoot *string) (string, managedEngineReceipt, bool) {
	if filepath.Base(canonInstPath) != "installation.json" {
		return "", managedEngineReceipt{}, false
	}
	installDir, ok := managedEngineInstallDir(rawInstPath, canonInstPath, wsEnginesRoot, resultsRoot)
	if !ok {
		return "", managedEngineReceipt{}, false
	}
	receipt, ok := readManagedEngineReceipt(installDir)
	if !ok || !(receipt.InstallMode == managedEngineVenvInstallMode || (receipt.InstallMode == "binary" && receipt.Family == "ninfer")) {
		return "", managedEngineReceipt{}, false
	}
	decl, ok := readInstallationDecl(canonInstPath)
	if !ok || decl.Family != receipt.Family {
		return "", managedEngineReceipt{}, false
	}
	return installDir, receipt, true
}

func inspectDirTree(root string) (int64, string, error) {
	counter, h := newInodeByteCounter(), sha256.New()
	var safetyErr error
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if safetyErr == nil {
				safetyErr = walkErr
			}
			_, _ = fmt.Fprintf(h, "err|%s|%v\n", path, walkErr)
			return nil
		}
		if !d.IsDir() && isSealedEvidenceMarker(d.Name()) && safetyErr == nil {
			safetyErr = errUnsafeAssetTree
		}
		if path == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			rel = path
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(path)
			_, _ = fmt.Fprintf(h, "sym|%s|%s\n", rel, target)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			_, _ = fmt.Fprintf(h, "dir|%s\n", rel)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			_, _ = fmt.Fprintf(h, "stat|%s|%v\n", rel, err)
			return nil
		}
		_, _ = fmt.Fprintf(h, "file|%s|%d|%d\n", rel, info.Size(), info.ModTime().UnixNano())
		counter.add(path, info)
		return nil
	})
	return counter.total(), hex.EncodeToString(h.Sum(nil)), safetyErr
}

func verifyManagedVenvTreeSafe(root string) error {
	_, _, err := inspectDirTree(root)
	return err
}

func (s *Service) inspectManagedVenvEngineDelete(u UserSettings, paths *BoundPaths, eng EngineAsset) (AssetDeleteInfo, *ApiError) {
	return s.inspectManagedDirEngineDelete(u, paths, eng, managedVenvScope, managedVenvInstallDirResolver)
}

func (s *Service) inspectManagedDirEngineDelete(
	u UserSettings, paths *BoundPaths, eng EngineAsset, scope string, resolve managedInstallDirResolver,
) (AssetDeleteInfo, *ApiError) {
	installDir, ok := resolve(u, paths, s.findAssetRawPath("engine", eng.Name, eng.Path), eng.Path)
	if !ok {
		return AssetDeleteInfo{}, errAssetNotDeletable()
	}
	reclaimable, manifestHash, safeErr := inspectDirTree(installDir)
	if safeErr != nil || managedVenvHasExternalDependents(installDir, eng.Path, s.registry().engines) {
		return AssetDeleteInfo{}, errAssetNotDeletable()
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|true|%d|%s", scope, installDir, reclaimable, manifestHash)))
	return AssetDeleteInfo{
		Kind: "engine", Name: eng.Name, TargetPath: installDir,
		Fingerprint: hex.EncodeToString(sum[:]), ReclaimableBytes: ptr(reclaimable), Scope: scope,
	}, nil
}

var removeStagedManagedEngineDir = os.RemoveAll

type managedInstallDirResolver func(u UserSettings, paths *BoundPaths, rawPath, canonPath string) (string, bool)

const (
	managedVenvScope   = "managed_venv_engine"
	managedStrataScope = "managed_strata_engine"
)

func managedVenvInstallDirResolver(u UserSettings, paths *BoundPaths, rawPath, canonPath string) (string, bool) {
	installDir, _, ok := managedVenvInstallDir(rawPath, canonPath, workspaceEnginesRoot(u, paths), derivedResultsRoot(u, paths))
	return installDir, ok
}

func managedStrataInstallDirResolver(u UserSettings, paths *BoundPaths, rawPath, canonPath string) (string, bool) {
	return managedStrataInstallDir(rawPath, canonPath, workspaceEnginesRoot(u, paths), derivedResultsRoot(u, paths))
}

func (s *Service) deleteManagedVenvEngine(eng EngineAsset, expectedTarget, expectedFP string) *ApiError {
	return s.finishDeleteManagedDirEngine(s.runDeleteManagedDirEngine(eng, expectedTarget, expectedFP, managedVenvScope, managedVenvInstallDirResolver, nil))
}

func (s *Service) deleteManagedStrataEngine(eng EngineAsset, expectedTarget, expectedFP string) *ApiError {
	return s.finishDeleteManagedDirEngine(s.runDeleteManagedDirEngine(eng, expectedTarget, expectedFP, managedStrataScope, managedStrataInstallDirResolver, nil))
}

func (s *Service) finishDeleteManagedDirEngine(failure *ApiError) *ApiError {
	if failure == nil {
		s.notifyEngineDeleted(true)
	}
	return failure
}

func (s *Service) replacedEngineBusyFn(replaced *replacedEngineTarget) func() bool {
	if replaced == nil {
		return nil
	}
	return func() bool {
		return s.orphan != nil || len(s.orphanedServices) > 0 || len(s.preparingServices) > 0 ||
			s.deletingAssets > 0 || s.isEngineActiveLocked(replaced.name, replaced.entry) || s.isEngineDirInUseLocked(replaced.dir)
	}
}

func collectInstallationsWithinDir(installations []string, installDir string) map[string]bool {
	removeRaw := map[string]bool{}
	for _, rawInst := range installations {
		if canon, err := canonical(rawInst); err == nil && pathWithinDirSameFS(installDir, canon) {
			removeRaw[rawInst] = true
		}
	}
	return removeRaw
}

func (s *Service) runDeleteManagedDirEngine(
	eng EngineAsset, expectedTarget, expectedFP, scope string, resolve managedInstallDirResolver, replaced *replacedEngineTarget,
) *ApiError {
	rawPath := s.findAssetRawPath("engine", eng.Name, eng.Path)
	if replaced != nil {
		rawPath = cmp.Or(entryRawOrPath(replaced.entry), rawPath)
	}
	s.settingsMu.Lock()
	u, paths, done, busyErr := s.beginAssetDelete(s.replacedEngineBusyFn(replaced))
	if busyErr != nil {
		s.settingsMu.Unlock()
		return busyErr
	}
	defer done()

	installDir, ok := resolve(u, paths, rawPath, eng.Path)
	if !ok || managedVenvHasExternalDependents(installDir, eng.Path, s.registry().engines) || verifyManagedVenvTreeSafe(installDir) != nil {
		s.settingsMu.Unlock()
		return errAssetNotDeletable()
	}
	if expectedTarget != "" && (!sameFileOrPath(installDir, expectedTarget) || (expectedFP != "" && standardAssetDeleteFingerprint(scope, installDir) != expectedFP)) {
		s.settingsMu.Unlock()
		return deleteTargetChangedError()
	}
	stagedDir, stageErr := s.stageUninstallManagedDirLocked(u, installDir, collectInstallationsWithinDir(u.EngineInstallations, installDir), false)
	s.settingsMu.Unlock()
	if stageErr != nil {
		return stageErr
	}
	_, apiErr := s.finishUninstallManagedDir(stagedDir, installDir, "", false)
	return apiErr
}
