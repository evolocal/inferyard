package core

import (
	"cmp"
	"encoding/json"
	"inferyard/studio/internal/l10n"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const polystrataRuntimeDefinition = "polystrata-runtime.v1"

var (
	polystrataVenvPythonName   = regexp.MustCompile(`(?i)^python(3(\.\d+)?)?(\.exe)?$`)
	polystrataPythonTargetName = regexp.MustCompile(`(?i)^python(\d+(\.\d+)*)?(\.exe)?$`)
)

type polystrataManagedScope struct {
	installDirs []string
	dataDirs    []string
}

func isNonSymlinkDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

func canonicalNonSymlinkDir(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !isNonSymlinkDir(trimmed) {
		return "", false
	}
	canon, err := canonical(trimmed)
	if err != nil || !filepath.IsAbs(canon) {
		return "", false
	}
	return canon, true
}

func cleanOrCanonical(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if c, err := canonical(trimmed); err == nil {
		return c
	}
	return filepath.Clean(trimmed)
}

func sameFileOrPath(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	ia, errA := os.Lstat(ca)
	ib, errB := os.Lstat(cb)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

func appendUniqueSamePath(list *[]string, cand string) bool {
	if slices.ContainsFunc(*list, func(prev string) bool { return sameFileOrPath(prev, cand) }) {
		return false
	}
	*list = append(*list, cand)
	return true
}

func pathWithinDirSameFS(dir, target string) bool {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(target) == "" {
		return false
	}
	if withinCanonicalDir(dir, target) {
		return true
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() {
		return false
	}
	for cur := filepath.Clean(target); ; {
		if info, lerr := os.Lstat(cur); lerr == nil && os.SameFile(dirInfo, info) {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

func touchesSameOrWithin(dir, target string) bool {
	return sameFileOrPath(dir, target) || pathWithinDirSameFS(dir, target)
}

func pathStrictlyInsideDirSameFS(path, dir string) bool {
	return !sameFileOrPath(path, dir) && pathWithinDirSameFS(dir, path)
}

func pathStrictlyInsideAnySameFS(path string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(dir string) bool { return pathStrictlyInsideDirSameFS(path, dir) })
}

func readPolystrataRuntimeReceiptSHA256(dir string) (string, bool) {
	receiptPath := filepath.Join(dir, ".inferyard-runtime.json")
	info, err := os.Lstat(receiptPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxInstallationBytes {
		return "", false
	}
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		return "", false
	}
	var receipt struct {
		Definition    string `json:"definition"`
		ArchiveSHA256 string `json:"archive_sha256"`
	}
	if json.Unmarshal(raw, &receipt) != nil || receipt.Definition != polystrataRuntimeDefinition {
		return "", false
	}
	return strings.TrimSpace(receipt.ArchiveSHA256), true
}

func hasPolystrataRuntimeReceipt(dir string) bool {
	_, ok := readPolystrataRuntimeReceiptSHA256(dir)
	return ok
}

func managedPolystrataInstallDir(rawInstPath, canonInstPath, wsEnginesRoot string, resultsRoot *string) (string, bool) {
	if !hasPolystrataRuntimeReceipt(filepath.Dir(strings.TrimSpace(canonInstPath))) {
		return "", false
	}
	return managedEngineInstallDir(rawInstPath, canonInstPath, wsEnginesRoot, resultsRoot)
}

func managedEngineInstallDir(rawInstPath, canonInstPath, wsEnginesRoot string, resultsRoot *string) (string, bool) {
	if strings.TrimSpace(wsEnginesRoot) == "" || canonInstPath == "" || !filepath.IsAbs(canonInstPath) ||
		isSymlinkPath(rawInstPath) || isSymlinkPath(canonInstPath) {
		return "", false
	}
	if strings.TrimSpace(rawInstPath) != "" && isSymlinkPath(filepath.Dir(strings.TrimSpace(rawInstPath))) {
		return "", false
	}
	canonWS, err := canonical(wsEnginesRoot)
	if err != nil || !filepath.IsAbs(canonWS) {
		return "", false
	}
	installDir := filepath.Dir(canonInstPath)
	if sameFileOrPath(installDir, canonWS) || !sameFileOrPath(filepath.Dir(installDir), canonWS) ||
		!isNonSymlinkDir(installDir) || overlapsResultsRoot(installDir, resultsRoot) || overlapsResultsRoot(canonInstPath, resultsRoot) {
		return "", false
	}
	return installDir, true
}

func defaultManagedPolystrataDataDirs(u UserSettings, paths *BoundPaths, wsEnginesRoot string) []string {
	var out []string
	resultsRoot := derivedResultsRoot(u, paths)
	tryAdd := func(parent, name string) {
		if strings.TrimSpace(parent) == "" {
			return
		}
		canonParent, err := canonical(parent)
		if err != nil || !filepath.IsAbs(canonParent) {
			return
		}
		if canonCand, ok := canonicalNonSymlinkDir(filepath.Join(canonParent, name)); ok &&
			pathStrictlyInsideDirSameFS(canonCand, canonParent) && !overlapsResultsRoot(canonCand, resultsRoot) {
			appendUniqueSamePath(&out, canonCand)
		}
	}
	if models := derivedModelsRoot(u, paths); models != nil {
		tryAdd(*models, "polystrata-data")
	}
	tryAdd(wsEnginesRoot, "PolyStrata-data")
	tryAdd(wsEnginesRoot, "polystrata-data")
	return out
}

func polystrataManagedScopeFor(u UserSettings, paths *BoundPaths, wsEnginesRoot string) polystrataManagedScope {
	resultsRoot := derivedResultsRoot(u, paths)
	scope := polystrataManagedScope{dataDirs: defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot)}
	for _, rawInst := range u.EngineInstallations {
		if !filepath.IsAbs(rawInst) || strings.ContainsRune(rawInst, 0) {
			continue
		}
		decl, ok := readInstallationDecl(rawInst)
		if !ok || decl.Family != "polystrata" {
			continue
		}
		canonInst, err := canonical(rawInst)
		if err != nil {
			continue
		}
		installDir, ok := managedPolystrataInstallDir(rawInst, canonInst, wsEnginesRoot, resultsRoot)
		if !ok {
			continue
		}
		appendUniqueSamePath(&scope.installDirs, installDir)
		if canonDD, ok := canonicalNonSymlinkDir(decl.DataDir); ok && !overlapsResultsRoot(canonDD, resultsRoot) && pathStrictlyInsideDirSameFS(canonDD, installDir) {
			appendUniqueSamePath(&scope.dataDirs, canonDD)
		}
	}
	return scope
}

func isManagedPolystrataModelDeletable(rawPath, canonPath string, scope polystrataManagedScope, resultsRoot *string) bool {
	if isSymlinkPath(rawPath) || isSymlinkPath(canonPath) || overlapsResultsRoot(canonPath, resultsRoot) {
		return false
	}
	return pathStrictlyInsideAnySameFS(canonPath, scope.installDirs) || pathStrictlyInsideAnySameFS(canonPath, scope.dataDirs)
}

func otherEngineSharesInstallDir(installDir, selfCanonPath string, engines []registryEntry) bool {
	return slices.ContainsFunc(engines, func(other registryEntry) bool {
		if other.path == "" || sameDirectoryEntry(other.path, selfCanonPath) {
			return false
		}
		otherCanon, err := canonical(other.path)
		return err == nil && pathWithinDirSameFS(installDir, otherCanon)
	})
}

func (s *Service) findAssetRawPath(kind, name, canonPath string) string {
	data := s.registry()
	entries := data.models
	if kind == "engine" {
		entries = data.engines
	}
	for _, e := range entries {
		if (kind == "engine" && e.engine.Name == name) || (kind == "model" && e.model.Name == name) {
			return cmp.Or(e.rawPath, e.path)
		}
	}
	return canonPath
}

func workspaceBusyError() *ApiError {
	err := Conflict("workspace_busy")
	err.Message = l10n.TR("core.asset.err.workspace_busy")
	return err
}

func (s *Service) verifyPolystrataEngineDeleteTarget(u UserSettings, paths *BoundPaths, rawPath, engPath string) (string, *ApiError) {
	wsEngines, resultsRoot := workspaceEnginesRoot(u, paths), derivedResultsRoot(u, paths)
	installDir, ok := managedPolystrataInstallDir(rawPath, engPath, wsEngines, resultsRoot)
	if !ok || polystrataInstallHasExternalDependents(u, paths, wsEngines, engPath, installDir, s.registry().engines) ||
		verifyPolystrataRuntimeTreeSafe(installDir, resultsRoot) != nil {
		return "", errAssetNotDeletable()
	}
	return installDir, nil
}

func (s *Service) deleteManagedPolystrataEngine(name string, eng EngineAsset, expectedTarget, expectedFP string) *ApiError {
	unregistered, err := s.deleteManagedPolystrataInstall(name, eng.Path, "", expectedTarget, expectedFP, nil)
	if unregistered || err == nil {
		s.notifyEngineDeleted(false)
	}
	return err
}

func (s *Service) deleteManagedPolystrataInstall(name, engPath, rawFallback, expectedTarget, expectedFP string, replaced *replacedEngineTarget) (bool, *ApiError) {
	s.settingsMu.Lock()

	var busyFn func() bool
	if replaced != nil {
		busyFn = func() bool {
			return s.orphan != nil || len(s.orphanedServices) > 0 || len(s.preparingServices) > 0 ||
				s.deletingAssets > 0 || s.isEngineActiveLocked(replaced.name, replaced.entry) || s.isEngineDirInUseLocked(replaced.dir)
		}
	}
	u, paths, done, busyErr := s.beginAssetDelete(busyFn)
	if busyErr != nil {
		s.settingsMu.Unlock()
		return false, busyErr
	}
	defer done()

	rawPath := ""
	for _, rawInst := range u.EngineInstallations {
		if canonInst, err := canonical(rawInst); err == nil && sameDirectoryEntry(canonInst, engPath) {
			rawPath = rawInst
			break
		}
	}
	rawPath = cmp.Or(rawPath, rawFallback, s.findAssetRawPath("engine", name, engPath))
	if rawPath == "" {
		s.settingsMu.Unlock()
		return false, Err("not_found")
	}

	installDir, verifyErr := s.verifyPolystrataEngineDeleteTarget(u, paths, rawPath, engPath)
	if verifyErr != nil {
		s.settingsMu.Unlock()
		return false, verifyErr
	}
	if expectedTarget != "" && (!sameFileOrPath(installDir, expectedTarget) || (expectedFP != "" && polystrataEngineDeleteFingerprint(installDir, engPath) != expectedFP)) {
		s.settingsMu.Unlock()
		return false, deleteTargetChangedError()
	}

	removeRaw := map[string]bool{}
	for _, rawInst := range u.EngineInstallations {
		if canonInst, err := canonical(rawInst); err == nil {
			if sameDirectoryEntry(canonInst, engPath) || pathWithinDirSameFS(installDir, canonInst) {
				removeRaw[rawInst] = true
			}
		} else if sameDirectoryEntry(rawInst, rawPath) || sameDirectoryEntry(rawInst, engPath) {
			removeRaw[rawInst] = true
		}
	}
	stagedDir, stageErr := s.stageUninstallManagedDirLocked(u, installDir, removeRaw, true)
	s.settingsMu.Unlock()
	if stageErr != nil {
		return false, stageErr
	}
	return s.finishUninstallManagedDir(stagedDir, installDir, engPath, true)
}
