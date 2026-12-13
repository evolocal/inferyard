package core

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type polystrataModelDeletePlan struct {
	configPath        string
	dataDirs          []string
	protectedPaths    []string
	files             []string
	dirs              []string
	reclaimableBytes  int64
	preservedShared   bool
	preservedExternal bool
}

type protectedPolystrataRefs struct {
	fileInfos  []os.FileInfo
	files      []string
	dirs       []string
	cfgs       []string
	unreadable bool
}

func sameDirectoryEntry(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	dirA, dirB := filepath.Dir(ca), filepath.Dir(cb)
	if !sameFileOrPath(ca, cb) || !sameFileOrPath(dirA, dirB) {
		return false
	}
	baseA, baseB := filepath.Base(ca), filepath.Base(cb)
	if baseA == baseB {
		return true
	}
	if !strings.EqualFold(baseA, baseB) {
		return false
	}
	entries, err := os.ReadDir(dirA)
	if err != nil {
		return false
	}
	distinct := 0
	for _, entry := range entries {
		if entry.Name() == baseA || entry.Name() == baseB {
			distinct++
		}
	}
	return distinct < 2
}

func containsSameDirEntry(list []string, target string) bool {
	return slices.ContainsFunc(list, func(prev string) bool { return sameDirectoryEntry(prev, target) })
}

func appendUniqueAssetFile(files *[]assetFileSize, candidate assetFileSize) {
	if !slices.ContainsFunc(*files, func(existing assetFileSize) bool { return sameDirectoryEntry(existing.path, candidate.path) }) {
		*files = append(*files, candidate)
	}
}

func findOwningPolystrataDecl(u UserSettings, paths *BoundPaths, wsEnginesRoot, canonCfgPath string) (workDir, dataDir string) {
	cfgDir := filepath.Dir(canonCfgPath)
	walkPolystrataSearchDirs(allKnownEngineInstallations(u, wsEnginesRoot), defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot), false,
		func(dir, wd, dd string) bool {
			if canonDir, cerr := canonical(dir); cerr == nil && sameFileOrPath(canonDir, cfgDir) {
				workDir, dataDir = wd, dd
				return false
			}
			return true
		})
	return workDir, dataDir
}

func collectOtherPolystrataProtectedRefs(u UserSettings, paths *BoundPaths, wsEnginesRoot, targetCanonCfg string) protectedPolystrataRefs {
	prot := protectedPolystrataRefs{}
	seenDirs, seenFiles := map[string]bool{}, map[string]bool{}
	recordFile := func(p string) {
		if seenFiles[p] {
			return
		}
		seenFiles[p] = true
		prot.files = append(prot.files, p)
		if info, err := os.Lstat(p); err == nil {
			prot.fileInfos = append(prot.fileInfos, info)
		}
	}
	walkPolystrataConfigFiles(
		allKnownEngineInstallations(u, wsEnginesRoot),
		defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot),
		func(p string) bool { return targetCanonCfg != "" && sameDirectoryEntry(p, targetCanonCfg) },
		func() bool { prot.unreadable = true; return true },
		func(full, resolved, workDir, dataDir string) bool {
			for _, cfgEntry := range []string{resolved, filepath.Clean(full)} {
				if !containsSameDirEntry(prot.cfgs, cfgEntry) {
					prot.cfgs = append(prot.cfgs, cfgEntry)
				}
				recordFile(cfgEntry)
			}
			files, dirs, ok := resolvePolystrataConfigRefsProtected(resolved, workDir, dataDir)
			if !ok {
				prot.unreadable = true
				return true
			}
			for _, f := range files {
				recordFile(f.path)
			}
			for _, d := range dirs {
				if !seenDirs[d] {
					seenDirs[d] = true
					prot.dirs = append(prot.dirs, d)
				}
				for _, f := range collectNonSymlinkDirFiles(d, 6) {
					recordFile(f.path)
				}
			}
			return true
		},
	)
	return prot
}

func (p protectedPolystrataRefs) touchesFile(path string) bool {
	if p.unreadable || slices.ContainsFunc(p.files, func(pf string) bool { return sameFileOrPath(pf, path) }) {
		return true
	}
	if info, err := os.Lstat(path); err == nil &&
		slices.ContainsFunc(p.fileInfos, func(pfInfo os.FileInfo) bool { return os.SameFile(info, pfInfo) }) {
		return true
	}
	return slices.ContainsFunc(p.dirs, func(pd string) bool { return pathWithinDirSameFS(pd, path) })
}

func (p protectedPolystrataRefs) touchesDir(dir string) bool {
	return p.unreadable ||
		slices.ContainsFunc(p.cfgs, func(c string) bool { return pathWithinDirSameFS(dir, c) }) ||
		slices.ContainsFunc(p.dirs, func(pd string) bool { return touchesSameOrWithin(dir, pd) || pathWithinDirSameFS(pd, dir) }) ||
		slices.ContainsFunc(p.files, func(pf string) bool { return pathWithinDirSameFS(dir, pf) })
}

func isProtectedPolystrataContainer(canonDir string, managedDataDirs []string) bool {
	return slices.ContainsFunc(managedDataDirs, func(dd string) bool {
		return sameFileOrPath(canonDir, dd) || sameFileOrPath(canonDir, filepath.Join(dd, "models")) || sameFileOrPath(canonDir, filepath.Join(dd, "packs"))
	})
}

type polystrataModelDeleteInput struct {
	rawCfgPath   string
	canonCfgPath string
	models       []ModelAsset
}

type polystrataDeleteGuardCtx struct {
	scope            polystrataManagedScope
	prot             protectedPolystrataRefs
	protectedPaths   []string
	symlinkRefs      []modelSymlinkRef
	resultsRoot      *string
	canonCfgPath     string
	inManagedInstall bool
}

func isPolystrataSharedTargetDir(d string, ctx polystrataDeleteGuardCtx) bool {
	return ctx.prot.touchesDir(d) ||
		slices.ContainsFunc(ctx.protectedPaths, func(p string) bool { return touchesSameOrWithin(d, p) }) ||
		isTargetReferencedByOtherModelSymlink(d, d, true, ctx.symlinkRefs)
}

func isPolystrataSharedTargetFile(path string, ctx polystrataDeleteGuardCtx) bool {
	return ctx.prot.touchesFile(path) ||
		slices.ContainsFunc(ctx.protectedPaths, func(p string) bool { return sameFileOrPath(path, p) }) ||
		isTargetReferencedByOtherModelSymlink(path, path, false, ctx.symlinkRefs)
}

func isPolystrataManagedInstallFallbackDir(d string, targetDirs []string, targetFiles []assetFileSize, ctx polystrataDeleteGuardCtx) bool {
	return len(targetFiles) == 0 && len(targetDirs) == 1 && sameFileOrPath(d, filepath.Dir(ctx.canonCfgPath)) && ctx.inManagedInstall
}

func planPolystrataTargetDirs(plan *polystrataModelDeletePlan, targetDirs []string, targetFiles []assetFileSize, ctx polystrataDeleteGuardCtx) *ApiError {
	for _, d := range targetDirs {
		if slices.ContainsFunc(plan.dirs, func(prev string) bool { return pathWithinDirSameFS(prev, d) }) {
			continue
		}
		if !pathStrictlyInsideAnySameFS(d, ctx.scope.dataDirs) {
			if !isPolystrataManagedInstallFallbackDir(d, targetDirs, targetFiles, ctx) {
				plan.preservedExternal = true
			}
			continue
		}
		if isProtectedPolystrataContainer(d, ctx.scope.dataDirs) {
			continue
		}
		if isPolystrataSharedTargetDir(d, ctx) {
			plan.preservedShared = true
			continue
		}
		if isSymlinkPath(d) || overlapsResultsRoot(d, ctx.resultsRoot) || verifyAssetTreeSafe(d, true) != nil {
			return errAssetNotDeletable()
		}
		plan.dirs = append(plan.dirs, d)
	}
	return nil
}

func appendPolystrataDoneMarker(plan *polystrataModelDeletePlan, filePath string, ctx polystrataDeleteGuardCtx) {
	doneMarker := filePath + ".done"
	if isRegularNonSymlink(doneMarker) && !ctx.prot.touchesFile(doneMarker) && !overlapsResultsRoot(doneMarker, ctx.resultsRoot) {
		plan.files = append(plan.files, doneMarker)
	}
}

func planPolystrataTargetFiles(plan *polystrataModelDeletePlan, targetFiles []assetFileSize, ctx polystrataDeleteGuardCtx) *ApiError {
	for _, f := range targetFiles {
		if slices.ContainsFunc(plan.dirs, func(d string) bool { return pathWithinDirSameFS(d, f.path) }) {
			continue
		}
		if !pathStrictlyInsideAnySameFS(f.path, ctx.scope.dataDirs) {
			plan.preservedExternal = true
			continue
		}
		if isPolystrataSharedTargetFile(f.path, ctx) {
			plan.preservedShared = true
			continue
		}
		if isSymlinkPath(f.path) || overlapsResultsRoot(f.path, ctx.resultsRoot) || isSealedEvidenceMarker(filepath.Base(f.path)) {
			return errAssetNotDeletable()
		}
		plan.files = append(plan.files, f.path)
		appendPolystrataDoneMarker(plan, f.path, ctx)
	}
	return nil
}

func validatePolystrataDeleteConfig(rawCfgPath, canonCfgPath string, scope polystrataManagedScope, resultsRoot *string) *ApiError {
	if !isManagedPolystrataModelDeletable(rawCfgPath, canonCfgPath, scope, resultsRoot) {
		return errAssetNotDeletable()
	}
	cfgInfo, err := os.Lstat(canonCfgPath)
	if err != nil {
		if os.IsNotExist(err) {
			return Err("not_found")
		}
		return errAssetNotDeletable()
	}
	if !cfgInfo.Mode().IsRegular() || isSealedEvidenceMarker(filepath.Base(canonCfgPath)) {
		return errAssetNotDeletable()
	}
	return nil
}

func planPolystrataModelDelete(u UserSettings, paths *BoundPaths, wsEnginesRoot string, input polystrataModelDeleteInput) (polystrataModelDeletePlan, *ApiError) {
	resultsRoot := derivedResultsRoot(u, paths)
	scope := polystrataManagedScopeFor(u, paths, wsEnginesRoot)
	if err := validatePolystrataDeleteConfig(input.rawCfgPath, input.canonCfgPath, scope, resultsRoot); err != nil {
		return polystrataModelDeletePlan{}, err
	}
	workDir, dataDir := findOwningPolystrataDecl(u, paths, wsEnginesRoot, input.canonCfgPath)
	targetFiles, targetDirs := resolvePolystrataConfigRefsLenient(input.canonCfgPath, workDir, dataDir)
	modelRoots := activeModelRoots(u, paths)
	prot := collectOtherPolystrataProtectedRefs(u, paths, wsEnginesRoot, input.canonCfgPath)
	addNonStrataProtectedRefs(&prot, input.models, modelRoots, scope.dataDirs)
	protectedPaths := registeredInstallationProtectedPaths(u, paths, wsEnginesRoot)
	symlinkRoots := uniqueCleanPaths(append(slices.Clone(modelRoots), scope.dataDirs...))

	plan := polystrataModelDeletePlan{
		configPath:     input.canonCfgPath,
		dataDirs:       scope.dataDirs,
		protectedPaths: append(slices.Clone(protectedPaths), prot.dirs...),
	}
	ctx := polystrataDeleteGuardCtx{
		scope:            scope,
		prot:             prot,
		protectedPaths:   protectedPaths,
		symlinkRefs:      collectModelSymlinkRefs(symlinkRoots),
		resultsRoot:      resultsRoot,
		canonCfgPath:     input.canonCfgPath,
		inManagedInstall: pathStrictlyInsideAnySameFS(input.canonCfgPath, scope.installDirs),
	}
	if err := planPolystrataTargetDirs(&plan, targetDirs, targetFiles, ctx); err != nil {
		return polystrataModelDeletePlan{}, err
	}
	if err := planPolystrataTargetFiles(&plan, targetFiles, ctx); err != nil {
		return polystrataModelDeletePlan{}, err
	}
	reclaimFiles := append([]string(nil), plan.files...)
	if !slices.ContainsFunc(plan.dirs, func(d string) bool { return pathWithinDirSameFS(d, input.canonCfgPath) }) {
		reclaimFiles = append(reclaimFiles, plan.configPath)
	}
	plan.reclaimableBytes = reclaimableDiskBytes(plan.dirs, reclaimFiles)
	return plan, nil
}

func pruneEmptyPolystrataDataDirs(startDirs, managedDataDirs, protectedPaths []string, resultsRoot *string) {
	for _, start := range startDirs {
		for cur := filepath.Clean(start); pathStrictlyInsideAnySameFS(cur, managedDataDirs) && !isProtectedPolystrataContainer(cur, managedDataDirs); cur = filepath.Dir(cur) {
			if isSymlinkPath(cur) || overlapsResultsRoot(cur, resultsRoot) ||
				slices.ContainsFunc(protectedPaths, func(p string) bool { return touchesSameOrWithin(cur, p) }) {
				break
			}
			if entries, err := os.ReadDir(cur); err != nil || len(entries) != 0 || os.Remove(cur) != nil {
				break
			}
		}
	}
}

type stagedDeleteTarget struct {
	orig, staged string
	isDir        bool
}

func stagePolystrataDeleteTargets(targets []stagedDeleteTarget) ([]stagedDeleteTarget, error) {
	staged := make([]stagedDeleteTarget, 0, len(targets))
	rollback := func() {
		for i := len(staged) - 1; i >= 0; i-- {
			_ = os.Rename(staged[i].staged, staged[i].orig)
		}
	}
	for _, t := range targets {
		stagedPath := filepath.Join(filepath.Dir(t.orig), ".inferyard-del-"+uuid()+"-"+filepath.Base(t.orig))
		if err := os.Rename(t.orig, stagedPath); err != nil {
			rollback()
			return nil, err
		}
		staged = append(staged, stagedDeleteTarget{t.orig, stagedPath, t.isDir})
		if t.isDir {
			if err := checkDirTreeWritable(stagedPath); err != nil {
				rollback()
				return nil, err
			}
		}
	}
	return staged, nil
}

func buildPolystrataStagedTargets(plan polystrataModelDeletePlan) []stagedDeleteTarget {
	var targets []stagedDeleteTarget
	if !slices.ContainsFunc(plan.dirs, func(d string) bool { return pathWithinDirSameFS(d, plan.configPath) }) {
		targets = append(targets, stagedDeleteTarget{orig: plan.configPath})
	}
	for _, dir := range plan.dirs {
		targets = append(targets, stagedDeleteTarget{orig: dir, isDir: true})
	}
	for _, file := range plan.files {
		targets = append(targets, stagedDeleteTarget{orig: file})
	}
	return targets
}

func removeStagedPolystrataTargets(staged []stagedDeleteTarget, plan polystrataModelDeletePlan) ([]string, []string, error) {
	var removeErr error
	var pruneDirs, removedOrigs []string
	for _, entry := range staged {
		rmErr := os.Remove(entry.staged)
		if entry.isDir {
			rmErr = os.RemoveAll(entry.staged)
		}
		if rmErr != nil && !os.IsNotExist(rmErr) {
			if removeErr == nil {
				removeErr = rmErr
			}
			continue
		}
		removedOrigs = append(removedOrigs, entry.orig)
		if !entry.isDir && sameFileOrPath(entry.orig, plan.configPath) {
			if pathStrictlyInsideAnySameFS(plan.configPath, plan.dataDirs) {
				pruneDirs = append(pruneDirs, filepath.Dir(plan.configPath))
			}
		} else {
			pruneDirs = append(pruneDirs, filepath.Dir(entry.orig))
		}
	}
	return pruneDirs, removedOrigs, removeErr
}

func (s *Service) deleteManagedPolystrataModel(input polystrataModelDeleteInput, expectedTarget, expectedFP string) *ApiError {
	mutated, err := s.runDeleteManagedPolystrataModel(input, expectedTarget, expectedFP)
	if mutated || err == nil {
		_ = s.RefreshAssets()
	}
	return err
}

func (s *Service) runDeleteManagedPolystrataModel(input polystrataModelDeleteInput, expectedTarget, expectedFP string) (bool, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()

	u, paths, done, busyErr := s.beginAssetDelete(nil)
	if busyErr != nil {
		return false, busyErr
	}
	defer done()

	plan, err := planPolystrataModelDelete(u, paths, workspaceEnginesRoot(u, paths), input)
	if err != nil {
		return false, err
	}
	if expectedTarget != "" && (!sameFileOrPath(plan.configPath, expectedTarget) || (expectedFP != "" && polystrataModelDeleteFingerprint(plan) != expectedFP)) {
		return false, deleteTargetChangedError()
	}
	staged, stageErr := stagePolystrataDeleteTargets(buildPolystrataStagedTargets(plan))
	if stageErr != nil {
		if os.IsNotExist(stageErr) {
			return false, Err("not_found")
		}
		return false, Err("internal_error")
	}
	pruneDirs, removedOrigs, removeErr := removeStagedPolystrataTargets(staged, plan)
	pruneEmptyPolystrataDataDirs(pruneDirs, plan.dataDirs, plan.protectedPaths, derivedResultsRoot(u, paths))

	s.mu.Lock()
	for _, orig := range removedOrigs {
		s.pruneAssetSnapshotLocked("model", orig)
	}
	s.pruneAssetSnapshotLocked("model", plan.configPath)
	s.mu.Unlock()
	if removeErr != nil {
		return true, Err("internal_error")
	}
	return true, nil
}
