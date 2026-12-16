package core

import (
	"fmt"
	iyconfig "inferyard/internal/config"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type splitGGUFDeleteScope struct {
	matchedRoot       string
	protectedDataDirs []string
	prot              protectedPolystrataRefs
	symlinkRefs       []modelSymlinkRef
	resultsRoot       *string
}

type splitGGUFDeletePlan struct {
	primaryPath      string
	regularFiles     []string
	symlinkShards    []string
	cleanupFiles     []string
	removeParentDir  string
	reclaimableBytes int64
}

func splitGGUFDeleteScopeFor(u UserSettings, paths *BoundPaths, canonTarget string) splitGGUFDeleteScope {
	wsEngines := workspaceEnginesRoot(u, paths)
	matchedRoot, _ := strictlyInsideAnyRoot(canonTarget, deletableModelRoots(u, paths))
	return splitGGUFDeleteScope{
		matchedRoot:       matchedRoot,
		protectedDataDirs: protectedPolystrataDataDirs(u, paths, wsEngines),
		prot:              collectOtherPolystrataProtectedRefs(u, paths, wsEngines, ""),
		symlinkRefs:       collectModelSymlinkRefs(activeModelRoots(u, paths)),
		resultsRoot:       derivedResultsRoot(u, paths),
	}
}

func isSplitSiblingProtected(canonSib string, scope splitGGUFDeleteScope) bool {
	return isSealedEvidenceMarker(filepath.Base(canonSib)) ||
		overlapsResultsRoot(canonSib, scope.resultsRoot) ||
		isStandardModelProtectedByPolystrata(canonSib, canonSib, false, scope.protectedDataDirs, scope.prot) ||
		isTargetReferencedByOtherModelSymlink(canonSib, canonSib, false, scope.symlinkRefs)
}

func collectSplitGGUFSiblings(plan *splitGGUFDeletePlan, parent string, m []string, total int, scope splitGGUFDeleteScope) {
	for i := 1; i <= total; i++ {
		sib := filepath.Join(parent, fmt.Sprintf("%s-%05d-of-%05d%s", m[1], i, total, m[4]))
		if sameDirectoryEntry(sib, plan.primaryPath) {
			continue
		}
		info, err := os.Lstat(sib)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if !overlapsResultsRoot(sib, scope.resultsRoot) {
				plan.symlinkShards = append(plan.symlinkShards, filepath.Clean(sib))
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		canonSib := cleanOrCanonical(sib)
		if !isSplitSiblingProtected(canonSib, scope) {
			plan.regularFiles = append(plan.regularFiles, canonSib)
		}
	}
}

func canCleanSplitGGUFParent(parent string, scope splitGGUFDeleteScope) bool {
	if scope.matchedRoot == "" || parent == scope.matchedRoot || filepath.Dir(parent) != scope.matchedRoot || isSymlinkPath(parent) {
		return false
	}
	if overlapsResultsRoot(parent, scope.resultsRoot) ||
		isProtectedPolystrataContainer(parent, scope.protectedDataDirs) ||
		slices.ContainsFunc(scope.protectedDataDirs, func(dd string) bool { return touchesSameOrWithin(parent, dd) }) {
		return false
	}
	return !scope.prot.touchesDir(parent) && !isTargetReferencedByOtherModelSymlink(parent, parent, true, scope.symlinkRefs)
}

func isSplitParentMetadataFile(name string) bool {
	return name == "source.json" || name == "model-assets.json" || strings.HasSuffix(name, ".part")
}

func planSplitGGUFParentCleanup(plan *splitGGUFDeletePlan, parent string, scope splitGGUFDeleteScope) {
	if !canCleanSplitGGUFParent(parent, scope) {
		return
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	var cleanup []string
	for _, entry := range entries {
		entryPath := filepath.Join(parent, entry.Name())
		if containsSameDirEntry(plan.regularFiles, entryPath) || containsSameDirEntry(plan.symlinkShards, entryPath) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || entry.IsDir() || !isSplitParentMetadataFile(entry.Name()) {
			return
		}
		cleanup = append(cleanup, cleanOrCanonical(entryPath))
	}
	plan.cleanupFiles = cleanup
	plan.removeParentDir = parent
}

func collectDeclaredCompanionSiblings(plan *splitGGUFDeletePlan, parent string, comps []iyconfig.ModelCompanionRecord, scope splitGGUFDeleteScope) {
	for _, comp := range comps {
		rel := strings.TrimSpace(comp.Path)
		if rel == "" || rel == "." || rel == ".." || strings.ContainsAny(rel, `/\:`+"\x00") {
			continue
		}
		sib := filepath.Join(parent, rel)
		if sameDirectoryEntry(sib, plan.primaryPath) ||
			containsSameDirEntry(plan.regularFiles, sib) ||
			containsSameDirEntry(plan.symlinkShards, sib) {
			continue
		}
		info, err := os.Lstat(sib)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if !overlapsResultsRoot(sib, scope.resultsRoot) {
				plan.symlinkShards = append(plan.symlinkShards, filepath.Clean(sib))
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		canonSib := cleanOrCanonical(sib)
		if !isSplitSiblingProtected(canonSib, scope) {
			plan.regularFiles = append(plan.regularFiles, canonSib)
		}
	}
}

func planSplitGGUFDelete(u UserSettings, paths *BoundPaths, target string) (splitGGUFDeletePlan, bool) {
	info, err := os.Lstat(target)
	if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return splitGGUFDeletePlan{}, false
	}
	canonTarget := cleanOrCanonical(target)
	m := splitGGUFPattern.FindStringSubmatch(filepath.Base(canonTarget))
	if m == nil {
		comp := iyconfig.ResolveModelCompanions(canonTarget)
		if len(comp.Declared) == 0 {
			return splitGGUFDeletePlan{}, false
		}
		scope := splitGGUFDeleteScopeFor(u, paths, canonTarget)
		plan := splitGGUFDeletePlan{
			primaryPath:  canonTarget,
			regularFiles: []string{canonTarget},
		}
		parent := filepath.Dir(canonTarget)
		collectDeclaredCompanionSiblings(&plan, parent, comp.Declared, scope)
		planSplitGGUFParentCleanup(&plan, parent, scope)
		reclaimFiles := append(slices.Clone(plan.regularFiles), plan.cleanupFiles...)
		plan.reclaimableBytes = reclaimableDiskBytes(nil, reclaimFiles)
		return plan, true
	}
	index, err1 := strconv.Atoi(m[2])
	total, err2 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || total < 2 || total > 256 || index < 1 || index > total {
		return splitGGUFDeletePlan{}, false
	}
	scope := splitGGUFDeleteScopeFor(u, paths, canonTarget)
	plan := splitGGUFDeletePlan{
		primaryPath:  canonTarget,
		regularFiles: []string{canonTarget},
	}
	parent := filepath.Dir(canonTarget)
	collectSplitGGUFSiblings(&plan, parent, m, total, scope)
	collectDeclaredCompanionSiblings(&plan, parent, iyconfig.ResolveModelCompanions(canonTarget).Declared, scope)
	planSplitGGUFParentCleanup(&plan, parent, scope)
	reclaimFiles := append(slices.Clone(plan.regularFiles), plan.cleanupFiles...)
	plan.reclaimableBytes = reclaimableDiskBytes(nil, reclaimFiles)
	return plan, true
}

func statTokenList(paths []string) string {
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	for i, p := range sorted {
		sorted[i] = p + ":" + fileStatToken(p)
	}
	return strings.Join(sorted, ",")
}

func splitGGUFDeleteFingerprint(plan splitGGUFDeletePlan) string {
	raw := fmt.Sprintf("model|%s|%d|%s|%s|%s|%s",
		plan.primaryPath,
		plan.reclaimableBytes,
		statTokenList(plan.regularFiles),
		statTokenList(plan.symlinkShards),
		statTokenList(plan.cleanupFiles),
		plan.removeParentDir,
	)
	return sha256HexString(raw)
}

func inspectSplitGGUFModelDelete(u UserSettings, paths *BoundPaths, name, target string) (AssetDeleteInfo, bool) {
	plan, ok := planSplitGGUFDelete(u, paths, target)
	if !ok {
		return AssetDeleteInfo{}, false
	}
	return AssetDeleteInfo{
		Kind:             "model",
		Name:             name,
		TargetPath:       plan.primaryPath,
		Fingerprint:      splitGGUFDeleteFingerprint(plan),
		ReclaimableBytes: ptr(plan.reclaimableBytes),
		Scope:            "standard",
	}, true
}

func removeSplitPlanFiles(plan splitGGUFDeletePlan) ([]string, error) {
	if err := os.Remove(plan.primaryPath); err != nil {
		return nil, err
	}
	removed := []string{plan.primaryPath}
	var firstErr error
	removeList := func(items []string) {
		for _, p := range items {
			if sameDirectoryEntry(p, plan.primaryPath) {
				continue
			}
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			removed = append(removed, p)
		}
	}
	removeList(plan.regularFiles)
	removeList(plan.symlinkShards)
	removeList(plan.cleanupFiles)
	if plan.removeParentDir != "" {
		if err := os.Remove(plan.removeParentDir); err == nil {
			removed = append(removed, plan.removeParentDir)
		}
	}
	return removed, firstErr
}

func (s *Service) executeSplitGGUFDelete(plan splitGGUFDeletePlan) *ApiError {
	s.mu.Lock()
	if s.assetWorkspaceBusyLocked() {
		s.mu.Unlock()
		return workspaceBusyError()
	}
	s.deletingAssets++
	s.mu.Unlock()

	removed, err := removeSplitPlanFiles(plan)

	s.mu.Lock()
	for _, p := range removed {
		s.pruneAssetSnapshotLocked("model", p)
	}
	s.deletingAssets--
	s.mu.Unlock()

	if err != nil {
		if os.IsNotExist(err) {
			return Err("not_found")
		}
		if len(removed) > 0 {
			_ = s.RefreshAssets()
		}
		return Err("internal_error")
	}
	_ = s.RefreshAssets()
	return nil
}

type deleteVerifyTarget struct {
	expectedTargetPath  string
	expectedFingerprint string
}

func (s *Service) verifyAndExecuteStandardDelete(
	u UserSettings, paths *BoundPaths, kind, canonDelete string, isDir bool, expect deleteVerifyTarget,
) *ApiError {
	if kind == "model" && !isDir {
		if plan, ok := planSplitGGUFDelete(u, paths, canonDelete); ok {
			if expect.expectedTargetPath != "" && (!sameFileOrPath(canonDelete, expect.expectedTargetPath) ||
				(expect.expectedFingerprint != "" && splitGGUFDeleteFingerprint(plan) != expect.expectedFingerprint)) {
				return deleteTargetChangedError()
			}
			return s.executeSplitGGUFDelete(plan)
		}
	}
	if expect.expectedTargetPath != "" && (!sameFileOrPath(canonDelete, expect.expectedTargetPath) ||
		(expect.expectedFingerprint != "" && standardAssetDeleteFingerprint(kind, canonDelete) != expect.expectedFingerprint)) {
		return deleteTargetChangedError()
	}
	return s.executeVerifiedAssetDelete(kind, canonDelete, isDir)
}
