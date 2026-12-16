package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	iyconfig "inferyard/internal/config"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type AssetDeleteInfo struct {
	Kind              string
	Name              string
	TargetPath        string
	Fingerprint       string
	ReclaimableBytes  *int64
	Scope             string
	PreservedShared   bool
	PreservedExternal bool
	KeepsModelData    bool
}

func deleteTargetChangedError() *ApiError {
	err := Conflict("delete_target_changed")
	err.Message = l10n.TR("core.asset.err.delete_target_changed")
	return err
}

func dirDiskUsageNoSymlinks(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.Type()&os.ModeSymlink != 0 {
			if d != nil && d.Type()&os.ModeSymlink != 0 && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func reclaimableDiskBytes(dirs, files []string) int64 {
	var uniqueDirs []string
	for _, d := range dirs {
		if strings.TrimSpace(d) == "" || slices.ContainsFunc(uniqueDirs, func(prev string) bool { return touchesSameOrWithin(prev, d) }) {
			continue
		}
		uniqueDirs = append(slices.DeleteFunc(uniqueDirs, func(prev string) bool { return pathWithinDirSameFS(d, prev) }), d)
	}
	counter := newInodeByteCounter()
	for _, d := range uniqueDirs {
		_ = filepath.WalkDir(d, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || entry == nil || entry.Type()&os.ModeSymlink != 0 {
				if entry != nil && entry.Type()&os.ModeSymlink != 0 && entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.Type().IsRegular() {
				if info, err := entry.Info(); err == nil {
					counter.add(path, info)
				}
			}
			return nil
		})
	}
	var seenFiles []string
	for _, f := range files {
		if strings.TrimSpace(f) == "" || slices.ContainsFunc(uniqueDirs, func(d string) bool { return pathWithinDirSameFS(d, f) }) || containsSameDirEntry(seenFiles, f) {
			continue
		}
		seenFiles = append(seenFiles, f)
		if info, err := os.Lstat(f); err == nil {
			counter.add(f, info)
		}
	}
	return counter.total()
}

func fileStatToken(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%t|%d|%d", info.Mode()&os.ModeSymlink != 0, info.Size(), info.ModTime().UnixNano())
}

func dirTreeManifestHash(root string) string { _, h, _ := inspectDirTree(root); return h }

func sha256HexString(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func standardAssetDeleteSummary(kind, canonTarget string) (string, *int64) {
	info, err := os.Lstat(canonTarget)
	if err != nil {
		return "", nil
	}
	var contentSig string
	var sizePtr *int64
	if info.IsDir() {
		reclaimable, manifestHash, _ := inspectDirTree(canonTarget)
		contentSig, sizePtr = fmt.Sprintf("%d|%s", reclaimable, manifestHash), ptr(reclaimable)
	} else {
		reclaimable := reclaimableDiskBytes(nil, []string{canonTarget})
		contentSig = fmt.Sprintf("%d|%d|%d", reclaimable, info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			sizePtr = ptr(reclaimable)
		}
	}
	return sha256HexString(fmt.Sprintf("%s|%s|%t|%s", kind, canonTarget, info.IsDir(), contentSig)), sizePtr
}

func standardAssetDeleteFingerprint(kind, canonTarget string) string {
	fp, _ := standardAssetDeleteSummary(kind, canonTarget)
	return fp
}

func polystrataEngineDeleteSummary(installDir, canonInstPath string) (string, int64) {
	reclaimable, manifestHash, _ := inspectDirTree(installDir)
	info, err := os.Lstat(canonInstPath)
	if err != nil {
		return "", reclaimable
	}
	return sha256HexString(fmt.Sprintf("%s|%s|%d|%d|%s", installDir, canonInstPath, reclaimable, info.ModTime().UnixNano(), manifestHash)), reclaimable
}

func polystrataEngineDeleteFingerprint(installDir, canonInstPath string) string {
	fp, _ := polystrataEngineDeleteSummary(installDir, canonInstPath)
	return fp
}

func polystrataModelDeleteFingerprint(plan polystrataModelDeletePlan) string {
	dirEntries, fileEntries := slices.Clone(plan.dirs), slices.Clone(plan.files)
	slices.Sort(dirEntries)
	for i, d := range dirEntries {
		dirEntries[i] = d + ":" + dirTreeManifestHash(d)
	}
	slices.Sort(fileEntries)
	for i, f := range fileEntries {
		fileEntries[i] = f + ":" + fileStatToken(f)
	}
	raw := fmt.Sprintf("%s:%s|%d|%s|%s|%t|%t",
		plan.configPath, fileStatToken(plan.configPath), plan.reclaimableBytes,
		strings.Join(dirEntries, ","), strings.Join(fileEntries, ","), plan.preservedShared, plan.preservedExternal)
	return sha256HexString(raw)
}

func polystrataInstallKeepsExternalData(u UserSettings, paths *BoundPaths, wsEnginesRoot, canonInstPath, installDir string) bool {
	dd := ""
	if decl, ok := readInstallationDecl(canonInstPath); ok {
		dd = strings.TrimSpace(decl.DataDir)
	}
	if dd == "" {
		dd = existingPolystrataDataDir(installDir)
	}
	if dd == "" {
		return false
	}
	canonDD, err := canonical(dd)
	if err != nil || pathWithinDirSameFS(installDir, canonDD) {
		return false
	}
	return slices.ContainsFunc(defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot), func(managedDD string) bool {
		return sameFileOrPath(canonDD, managedDD) && dirDiskUsageNoSymlinks(canonDD) > 0
	})
}

func protectedPolystrataDataDirs(u UserSettings, paths *BoundPaths, wsEnginesRoot string) []string {
	out := defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot)
	for _, rawInst := range u.EngineInstallations {
		if decl, ok := readInstallationDecl(rawInst); ok && decl.Family == "polystrata" {
			if canonDir, ok := canonicalNonSymlinkDir(decl.DataDir); ok {
				appendUniqueSamePath(&out, canonDir)
			}
		}
	}
	return out
}

func resolveStandardModelDeleteTarget(canonAsset, matchedRoot string, assetIsDir bool, protectedDataDirs []string) string {
	if assetIsDir || !strings.HasSuffix(strings.ToLower(canonAsset), ".gguf") {
		return canonAsset
	}
	parent := filepath.Dir(canonAsset)
	if !canRemoveSingleGGUFDir(parent, matchedRoot, filepath.Base(canonAsset)) ||
		isProtectedPolystrataContainer(parent, protectedDataDirs) ||
		slices.ContainsFunc(protectedDataDirs, func(dd string) bool { return touchesSameOrWithin(parent, dd) }) {
		return canonAsset
	}
	return parent
}

func isStandardModelProtectedByPolystrata(canonAsset, canonTarget string, targetIsDir bool, protectedDataDirs []string, prot protectedPolystrataRefs) bool {
	if isProtectedPolystrataContainer(canonAsset, protectedDataDirs) || isProtectedPolystrataContainer(canonTarget, protectedDataDirs) {
		return true
	}
	if slices.ContainsFunc(protectedDataDirs, func(dd string) bool {
		return sameFileOrPath(canonAsset, dd) || sameFileOrPath(canonTarget, dd) || (targetIsDir && pathWithinDirSameFS(canonTarget, dd))
	}) {
		return true
	}
	return prot.touchesFile(canonAsset) || prot.touchesFile(canonTarget) || (targetIsDir && prot.touchesDir(canonTarget))
}

func resolveModelDeleteTargetProtected(
	modelPath, format string, modelRoots, protectedDataDirs []string, prot protectedPolystrataRefs, symlinkRefs []modelSymlinkRef,
) (string, bool) {
	target, targetIsDir, targetExists := modelPath, format == "directory", false
	if info, err := os.Lstat(modelPath); err == nil {
		targetIsDir, targetExists = info.IsDir(), true
		if matchedRoot, ok := strictlyInsideAnyRoot(modelPath, modelRoots); ok {
			target = resolveStandardModelDeleteTarget(modelPath, matchedRoot, targetIsDir, protectedDataDirs)
		}
		if tInfo, tErr := os.Lstat(target); tErr == nil {
			targetIsDir, targetExists = tInfo.IsDir(), true
		}
	}
	protected := isStandardModelProtectedByPolystrata(modelPath, target, targetIsDir, protectedDataDirs, prot) ||
		isTargetReferencedByOtherModelSymlink(modelPath, target, targetIsDir, symlinkRefs) ||
		(targetExists && verifyAssetTreeSafe(target, targetIsDir) != nil)
	return target, protected
}

func addStandardRegistryModelBytes(entry registryEntry, countedFiles map[string]bool, modelRoots []string) int64 {
	if entry.path != "" && entry.model.Format == "gguf" {
		if shards := expandSplitGGUFShardsFollowSymlinks(entry.path, modelRoots); len(shards) > 0 {
			var sum int64
			for _, sh := range shards {
				if !countedFiles[sh.path] {
					countedFiles[sh.path] = true
					sum += sh.size
				}
			}
			return sum
		}
		if comp := iyconfig.ResolveModelCompanions(entry.path); len(comp.PresentPaths) > 0 {
			var sum int64
			paths := append([]string{cleanOrCanonical(entry.path)}, comp.PresentPaths...)
			for _, p := range paths {
				key := cleanOrCanonical(p)
				if countedFiles[key] {
					continue
				}
				countedFiles[key] = true
				if info, err := os.Stat(key); err == nil && info.Mode().IsRegular() {
					sum += info.Size()
				}
			}
			return sum
		}
	}
	if entry.path != "" {
		canonPath := cleanOrCanonical(entry.path)
		if countedFiles[canonPath] {
			return 0
		}
		countedFiles[canonPath] = true
	}
	if entry.model.SizeBytes != nil && *entry.model.SizeBytes > 0 {
		return *entry.model.SizeBytes
	}
	return 0
}

func addStrataPackRegistryModelBytes(entry registryEntry, countedFiles map[string]bool) int64 {
	if len(entry.assetFiles) == 0 {
		if entry.model.SizeBytes != nil && *entry.model.SizeBytes > 0 {
			return *entry.model.SizeBytes
		}
		return 0
	}
	var sum int64
	for _, f := range entry.assetFiles {
		if f.size > 0 && !countedFiles[f.path] {
			countedFiles[f.path] = true
			sum += f.size
		}
	}
	return sum
}

func sumRegistryModelBytes(models []registryEntry, modelRoots []string) int64 {
	var total int64
	countedFiles := map[string]bool{}
	for _, entry := range models {
		if entry.model.Format != "strata_pack" {
			total += addStandardRegistryModelBytes(entry, countedFiles, modelRoots)
		}
	}
	for _, entry := range models {
		if entry.model.Format == "strata_pack" {
			total += addStrataPackRegistryModelBytes(entry, countedFiles)
		}
	}
	return total
}

func scannedModelsDiskFreeBytes(scanned *inferyard.AssetScan, primaryModels *string) *int64 {
	if scanned == nil {
		return nil
	}
	primaryCanon := ""
	if primaryModels != nil && strings.TrimSpace(*primaryModels) != "" {
		if c, err := canonical(*primaryModels); err == nil {
			primaryCanon = c
		}
	}
	var fallback *int64
	for _, r := range scanned.Roots {
		if r.Kind != "models" || r.DiskFreeBytes == nil {
			continue
		}
		v := *r.DiskFreeBytes
		if primaryCanon != "" {
			if c, err := canonical(r.Path); err == nil && c == primaryCanon {
				return &v
			}
		}
		if fallback == nil {
			fallback = &v
		}
	}
	return fallback
}

func registryStorageMetrics(u UserSettings, paths *BoundPaths, modelRoots []string, models []registryEntry, scanned *inferyard.AssetScan) (int64, *int64) {
	total := sumRegistryModelBytes(models, modelRoots)
	if total == 0 && scanned != nil && scanned.TotalModelBytes != nil {
		total = *scanned.TotalModelBytes
	}
	primaryModels := derivedModelsRoot(u, paths)
	diskCandidates := make([]string, 0, len(modelRoots)+1)
	if primaryModels != nil && strings.TrimSpace(*primaryModels) != "" {
		diskCandidates = append(diskCandidates, *primaryModels)
	}
	for _, root := range append(diskCandidates, modelRoots...) {
		if free := DiskFreeBytesForPath(root); free != nil {
			return total, free
		}
	}
	return total, scannedModelsDiskFreeBytes(scanned, primaryModels)
}

func (s *Service) InspectDeleteAsset(kind, name string) (AssetDeleteInfo, *ApiError) {
	if (kind != "model" && kind != "engine") || strings.TrimSpace(name) == "" {
		return AssetDeleteInfo{}, Err("invalid_request")
	}
	s.mu.Lock()
	u, paths := clone(s.settings), s.paths
	s.mu.Unlock()
	if kind == "engine" {
		return s.inspectDeleteEngineAsset(u, paths, s.Registry(), name)
	}
	return s.inspectDeleteModelAsset(u, paths, s.Registry(), name)
}

func (s *Service) inspectDeleteEngineAsset(u UserSettings, paths *BoundPaths, reg Registry, name string) (AssetDeleteInfo, *ApiError) {
	for _, eng := range reg.Engines {
		if eng.Name != name {
			continue
		}
		if !eng.Deletable {
			return AssetDeleteInfo{}, errAssetNotDeletable()
		}
		if eng.Kind == "local_installation" {
			switch {
			case eng.InstallMode == ManagedStrataInstallMode:
				return s.inspectManagedDirEngineDelete(u, paths, eng, managedStrataScope, managedStrataInstallDirResolver)
			case eng.InstallMode == managedEngineVenvInstallMode || (eng.InstallMode == "binary" && eng.Family == "ninfer"):
				return s.inspectManagedVenvEngineDelete(u, paths, eng)
			case eng.Family == "polystrata":
				installDir, verifyErr := s.verifyPolystrataEngineDeleteTarget(u, paths, s.findAssetRawPath("engine", name, eng.Path), eng.Path)
				if verifyErr != nil {
					return AssetDeleteInfo{}, verifyErr
				}
				fp, reclaimable := polystrataEngineDeleteSummary(installDir, eng.Path)
				return AssetDeleteInfo{
					Kind: "engine", Name: name, TargetPath: installDir, Fingerprint: fp,
					ReclaimableBytes: ptr(reclaimable), Scope: "polystrata_engine",
					KeepsModelData: polystrataInstallKeepsExternalData(u, paths, workspaceEnginesRoot(u, paths), eng.Path, installDir),
				}, nil
			}
		}
		target := eng.Path
		if wsEngines := workspaceEnginesRoot(u, paths); wsEngines != "" {
			if canonWS, err := canonical(wsEngines); err == nil {
				target = resolveEngineDeleteTarget(eng.Path, canonWS, name, reg.Engines)
			}
		}
		fp, sizePtr := standardAssetDeleteSummary("engine", target)
		return AssetDeleteInfo{Kind: "engine", Name: name, TargetPath: target, Fingerprint: fp, ReclaimableBytes: sizePtr, Scope: "standard"}, nil
	}
	return AssetDeleteInfo{}, Err("not_found")
}

func (s *Service) inspectDeleteModelAsset(u UserSettings, paths *BoundPaths, reg Registry, name string) (AssetDeleteInfo, *ApiError) {
	for _, m := range reg.Models {
		if m.Name != name {
			continue
		}
		if !m.Deletable {
			return AssetDeleteInfo{}, errAssetNotDeletable()
		}
		if m.Format == "strata_pack" {
			plan, err := planPolystrataModelDelete(u, paths, workspaceEnginesRoot(u, paths), polystrataModelDeleteInput{
				rawCfgPath: s.findAssetRawPath("model", name, m.Path), canonCfgPath: m.Path, models: reg.Models,
			})
			if err != nil {
				return AssetDeleteInfo{}, err
			}
			scope := "polystrata_model_config_only"
			if len(plan.files) > 0 || len(plan.dirs) > 0 {
				scope = "polystrata_model"
			}
			return AssetDeleteInfo{
				Kind: "model", Name: name, TargetPath: plan.configPath,
				Fingerprint: polystrataModelDeleteFingerprint(plan), ReclaimableBytes: ptr(plan.reclaimableBytes),
				Scope: scope, PreservedShared: plan.preservedShared, PreservedExternal: plan.preservedExternal,
			}, nil
		}
		wsEngines := workspaceEnginesRoot(u, paths)
		target, protected := resolveModelDeleteTargetProtected(m.Path, m.Format, deletableModelRoots(u, paths),
			protectedPolystrataDataDirs(u, paths, wsEngines), collectOtherPolystrataProtectedRefs(u, paths, wsEngines, ""),
			collectModelSymlinkRefs(activeModelRoots(u, paths)))
		if protected {
			return AssetDeleteInfo{}, errAssetNotDeletable()
		}
		if splitInfo, ok := inspectSplitGGUFModelDelete(u, paths, name, target); ok {
			return splitInfo, nil
		}
		fp, computedSize := standardAssetDeleteSummary("model", target)
		sizePtr := clone(m.SizeBytes)
		if computedSize != nil {
			sizePtr = computedSize
		}
		return AssetDeleteInfo{Kind: "model", Name: name, TargetPath: target, Fingerprint: fp, ReclaimableBytes: sizePtr, Scope: "standard"}, nil
	}
	return AssetDeleteInfo{}, Err("not_found")
}
