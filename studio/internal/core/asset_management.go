package core

import (
	"errors"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type SuggestedModelDir struct {
	Label string
	Path  string
}

func activeModelRoots(u UserSettings, paths *BoundPaths) []string {
	roots, seen := []string{}, map[string]bool{}
	add := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.ContainsRune(trimmed, 0) {
			return
		}
		clean := filepath.Clean(trimmed)
		if key := cleanOrCanonical(clean); !seen[key] {
			seen[key] = true
			roots = append(roots, clean)
		}
	}
	if m := derivedModelsRoot(u, paths); m != nil {
		add(*m)
	}
	for _, extra := range u.ExtraModelsRoots {
		add(extra)
	}
	for _, ro := range readOnlyModelRoots(paths) {
		add(ro)
	}
	return roots
}

func workspaceEnginesRoot(u UserSettings, paths *BoundPaths) string {
	if paths != nil && strings.TrimSpace(paths.Engines) != "" {
		return filepath.Clean(paths.Engines)
	}
	if u.WorkspaceRoot != nil && strings.TrimSpace(*u.WorkspaceRoot) != "" {
		return filepath.Join(filepath.Clean(*u.WorkspaceRoot), "engines")
	}
	return ""
}

func isSymlinkPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func strictlyInsideAnyRoot(canonPath string, roots []string) (string, bool) {
	if canonPath == "" || !filepath.IsAbs(canonPath) {
		return "", false
	}
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		if canonRoot, err := canonical(root); err == nil && filepath.IsAbs(canonRoot) && canonPath != canonRoot && withinCanonicalDir(canonRoot, canonPath) {
			return canonRoot, true
		}
	}
	return "", false
}

func overlapsResultsRoot(canonTarget string, resultsRoot *string) bool {
	if resultsRoot == nil || strings.TrimSpace(*resultsRoot) == "" {
		return false
	}
	canonResults, err := canonical(*resultsRoot)
	if err != nil {
		return true
	}
	return canonTarget == canonResults || withinCanonicalDir(canonResults, canonTarget) || withinCanonicalDir(canonTarget, canonResults)
}

func isPathDeletableUnderRoots(rawPath, canonPath string, roots []string, resultsRoot *string) bool {
	if isSymlinkPath(rawPath) || isSymlinkPath(canonPath) {
		return false
	}
	_, ok := strictlyInsideAnyRoot(canonPath, roots)
	return ok && !overlapsResultsRoot(canonPath, resultsRoot)
}

func isModelDeletable(rawPath, canonPath string, modelRoots []string, resultsRoot *string) bool {
	return isPathDeletableUnderRoots(rawPath, canonPath, modelRoots, resultsRoot)
}

func isEngineDeletable(rawPath, canonPath, kind, wsEnginesRoot string, resultsRoot *string) bool {
	return kind != "local_installation" && strings.TrimSpace(wsEnginesRoot) != "" &&
		isPathDeletableUnderRoots(rawPath, canonPath, []string{wsEnginesRoot}, resultsRoot)
}

func SuggestLocalModelDirs(existing []string) []SuggestedModelDir {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return nil
	}
	seen := map[string]bool{}
	for _, raw := range existing {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			seen[filepath.Clean(trimmed)] = true
			if c, err := canonical(trimmed); err == nil {
				seen[c] = true
			}
		}
	}
	candidates := []SuggestedModelDir{
		{Label: "oMLX", Path: filepath.Join(home, ".omlx", "models")},
		{Label: "Hugging Face", Path: filepath.Join(home, ".cache", "huggingface", "hub")},
		{Label: "Ollama", Path: filepath.Join(home, ".ollama", "models")},
		{Label: "~/models", Path: filepath.Join(home, "models")},
	}
	out := []SuggestedModelDir{}
	for _, cand := range candidates {
		canon, ok := canonicalNonSymlinkDir(cand.Path)
		if !ok || seen[canon] {
			continue
		}
		if info, err := os.Stat(canon); err != nil || !info.IsDir() {
			continue
		}
		seen[canon] = true
		out = append(out, SuggestedModelDir{Label: cand.Label, Path: canon})
	}
	return out
}

func (s *Service) RevealAsset(kind, name string) *ApiError {
	if (kind != "model" && kind != "engine") || strings.TrimSpace(name) == "" {
		return Err("invalid_request")
	}
	assetPath, _ := s.lookupAsset(kind, name)
	if assetPath == "" {
		return Err("not_found")
	}
	info, err := os.Stat(assetPath)
	if err != nil {
		if os.IsNotExist(err) {
			return Err("not_found")
		}
		return Err("internal_error")
	}
	target := assetPath
	if !info.IsDir() {
		target = filepath.Dir(assetPath)
	}
	if OpenPathInOS(target) != nil {
		return Err("internal_error")
	}
	return nil
}

func (s *Service) lookupAsset(kind, name string) (string, bool) {
	reg := s.Registry()
	if kind == "model" {
		for _, m := range reg.Models {
			if m.Name == name {
				return m.Path, m.Deletable
			}
		}
		return "", false
	}
	for _, e := range reg.Engines {
		if e.Name == name {
			return e.Path, e.Deletable
		}
	}
	return "", false
}

func errAssetNotDeletable() *ApiError {
	return &ApiError{Code: "asset_not_deletable", Message: l10n.TR("core.asset.err.not_deletable"), Limitations: []string{}}
}

func (s *Service) assetWorkspaceBusyLocked() bool {
	if s.orphan != nil || len(s.orphanedServices) > 0 || len(s.preparingServices) > 0 ||
		s.deletingAssets > 0 || s.activeSweep != "" || s.runsActiveLocked() || s.hasActiveServicesLocked() {
		return true
	}
	for _, d := range s.downloads {
		if d.Task.State == "downloading" {
			return true
		}
	}
	return false
}

func isSealedEvidenceMarker(name string) bool {
	return name == "manifest.json" || name == "events.jsonl" || name == "events.jsonl.gz" || name == "studio.json" || name == "run-result.json"
}

func canRemoveSingleGGUFDir(parent, matchedRoot, ggufName string) bool {
	if parent == matchedRoot || filepath.Dir(parent) != matchedRoot || isSymlinkPath(parent) {
		return false
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type()&os.ModeSymlink != 0 || entry.IsDir() ||
			(name != ggufName && name != "source.json" && !strings.HasSuffix(name, ".part")) {
			return false
		}
	}
	return true
}

func resolveEngineDeleteTarget(canonAsset, wsEnginesCanon, name string, engines []EngineAsset) string {
	rel, err := filepath.Rel(wsEnginesCanon, canonAsset)
	if err != nil {
		return canonAsset
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) < 2 {
		return canonAsset
	}
	topChild := filepath.Join(wsEnginesCanon, parts[0])
	if len(parts) == 2 || (len(parts) == 3 && parts[1] == "bin") {
		return topChild
	}
	shared := slices.ContainsFunc(engines, func(other EngineAsset) bool {
		if other.Name == name || other.Path == "" {
			return false
		}
		otherCanon, err := canonical(other.Path)
		return err == nil && withinCanonicalDir(topChild, otherCanon)
	})
	if !shared {
		return topChild
	}
	parent := filepath.Dir(canonAsset)
	if filepath.Base(parent) == "bin" && filepath.Dir(parent) != wsEnginesCanon {
		return filepath.Dir(parent)
	}
	if parent != wsEnginesCanon {
		return parent
	}
	return canonAsset
}

var errUnsafeAssetTree = errors.New("unsafe asset tree")

func verifyAssetTreeSafe(target string, isDir bool) error {
	if !isDir {
		if isSealedEvidenceMarker(filepath.Base(target)) {
			return errUnsafeAssetTree
		}
		return nil
	}
	canonTarget, err := canonical(target)
	if err != nil {
		return errUnsafeAssetTree
	}
	return filepath.WalkDir(canonTarget, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && isSealedEvidenceMarker(d.Name()) {
			return errUnsafeAssetTree
		}
		if d.Type()&os.ModeSymlink != 0 {
			resolved, linkErr := filepath.EvalSymlinks(path)
			if linkErr != nil || !withinCanonicalDir(canonTarget, resolved) || isSealedEvidenceMarker(filepath.Base(resolved)) {
				return errUnsafeAssetTree
			}
		}
		return nil
	})
}

func statNonSymlinkCanonical(path string) (os.FileInfo, string, *ApiError) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", Err("not_found")
		}
		return nil, "", errAssetNotDeletable()
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, "", errAssetNotDeletable()
	}
	canon, err := canonical(path)
	if err != nil {
		return nil, "", errAssetNotDeletable()
	}
	return info, canon, nil
}

func (s *Service) DeleteManagedAsset(kind, name string) *ApiError {
	return s.deleteManagedAssetInternal(kind, name, "", "")
}

func (s *Service) DeleteManagedAssetVerified(kind, name, expectedTargetPath, expectedFingerprint string) *ApiError {
	return s.deleteManagedAssetInternal(kind, name, expectedTargetPath, expectedFingerprint)
}

func (s *Service) classifyDeletableAsset(reg Registry, kind, name, expectedTargetPath, expectedFingerprint string) (string, func() *ApiError, *ApiError) {
	if kind == "engine" {
		for _, eng := range reg.Engines {
			if eng.Name != name {
				continue
			}
			if !eng.Deletable {
				return "", nil, errAssetNotDeletable()
			}
			if eng.Kind == "local_installation" {
				e := eng
				return "", func() *ApiError {
					return s.deleteManagedLocalInstallationEngine(name, e, expectedTargetPath, expectedFingerprint)
				}, nil
			}
			return eng.Path, nil, nil
		}
		return "", nil, Err("not_found")
	}
	for _, mod := range reg.Models {
		if mod.Name != name {
			continue
		}
		if !mod.Deletable {
			return "", nil, errAssetNotDeletable()
		}
		if mod.Format == "strata_pack" {
			input := polystrataModelDeleteInput{
				rawCfgPath: s.findAssetRawPath("model", name, mod.Path), canonCfgPath: mod.Path, models: reg.Models,
			}
			return "", func() *ApiError {
				return s.deleteManagedPolystrataModel(input, expectedTargetPath, expectedFingerprint)
			}, nil
		}
		return mod.Path, nil, nil
	}
	return "", nil, Err("not_found")
}

func resolveVerifiedStandardDeleteTarget(
	u UserSettings, paths *BoundPaths, reg Registry, kind, name, assetPath string,
) (os.FileInfo, string, *ApiError) {
	assetInfo, canonAsset, statErr := statNonSymlinkCanonical(assetPath)
	if statErr != nil {
		return nil, "", statErr
	}
	allowedRoots, protectedDataDirs, prot, roErr := resolveStandardDeleteScope(u, paths, kind, assetPath, canonAsset)
	if roErr != nil {
		return nil, "", roErr
	}
	matchedRoot, ok := strictlyInsideAnyRoot(canonAsset, allowedRoots)
	if !ok {
		return nil, "", errAssetNotDeletable()
	}
	deleteTarget := resolveEngineDeleteTarget(canonAsset, matchedRoot, name, reg.Engines)
	if kind == "model" {
		deleteTarget = resolveStandardModelDeleteTarget(canonAsset, matchedRoot, assetInfo.IsDir(), protectedDataDirs)
	}
	targetInfo, canonDelete, statErr := statNonSymlinkCanonical(deleteTarget)
	if statErr != nil {
		return nil, "", statErr
	}
	if _, ok := strictlyInsideAnyRoot(canonDelete, allowedRoots); !ok ||
		overlapsResultsRoot(canonDelete, derivedResultsRoot(u, paths)) ||
		verifyAssetTreeSafe(canonDelete, targetInfo.IsDir()) != nil ||
		(kind == "model" && (isStandardModelProtectedByPolystrata(canonAsset, canonDelete, targetInfo.IsDir(), protectedDataDirs, prot) ||
			isTargetReferencedByOtherModelSymlink(canonAsset, canonDelete, targetInfo.IsDir(), collectModelSymlinkRefs(activeModelRoots(u, paths))))) {
		return nil, "", errAssetNotDeletable()
	}
	return targetInfo, canonDelete, nil
}

func resolveStandardDeleteScope(
	u UserSettings, paths *BoundPaths, kind, assetPath, canonAsset string,
) ([]string, []string, protectedPolystrataRefs, *ApiError) {
	wsEngines := workspaceEnginesRoot(u, paths)
	if kind == "model" {
		if isReadOnlyModelPath(assetPath, canonAsset, paths) {
			return nil, nil, protectedPolystrataRefs{}, errAssetNotDeletable()
		}
		return deletableModelRoots(u, paths),
			protectedPolystrataDataDirs(u, paths, wsEngines),
			collectOtherPolystrataProtectedRefs(u, paths, wsEngines, ""),
			nil
	}
	if isReadOnlyEnginePath(assetPath, canonAsset, paths) {
		return nil, nil, protectedPolystrataRefs{}, errAssetNotDeletable()
	}
	if wsEngines == "" {
		return nil, nil, protectedPolystrataRefs{}, nil
	}
	return []string{wsEngines}, nil, protectedPolystrataRefs{}, nil
}

func (s *Service) deleteManagedAssetInternal(kind, name, expectedTargetPath, expectedFingerprint string) *ApiError {
	if (kind != "model" && kind != "engine") || strings.TrimSpace(name) == "" {
		return Err("invalid_request")
	}
	s.settingsMu.Lock()
	u, paths, done, busyErr := s.beginAssetDelete(nil)
	if busyErr != nil {
		s.settingsMu.Unlock()
		return busyErr
	}
	reg := s.Registry()
	assetPath, delegate, apiErr := s.classifyDeletableAsset(reg, kind, name, expectedTargetPath, expectedFingerprint)
	if delegate != nil {
		done()
		s.settingsMu.Unlock()
		return delegate()
	}
	if apiErr != nil {
		done()
		s.settingsMu.Unlock()
		return apiErr
	}
	targetInfo, canonDelete, apiErr := resolveVerifiedStandardDeleteTarget(u, paths, reg, kind, name, assetPath)
	if apiErr != nil {
		done()
		s.settingsMu.Unlock()
		return apiErr
	}
	pruneDefault, refresh, delErr := s.verifyAndExecuteStandardDeleteHeld(u, paths, kind, canonDelete, targetInfo.IsDir(), deleteVerifyTarget{
		expectedTargetPath:  expectedTargetPath,
		expectedFingerprint: expectedFingerprint,
	})
	done()
	s.settingsMu.Unlock()
	if pruneDefault {
		s.pruneDefaultEnginePath(canonDelete)
	}
	if refresh {
		_ = s.RefreshAssets()
	}
	return delErr
}

func (s *Service) executeVerifiedAssetDeleteHeld(kind, canonDelete string, isDir bool) (pruneDefault, refresh bool, apiErr *ApiError) {
	err := os.Remove(canonDelete)
	if isDir {
		err = os.RemoveAll(canonDelete)
	}
	if err == nil {
		s.mu.Lock()
		s.pruneAssetSnapshotLocked(kind, canonDelete)
		s.mu.Unlock()
		return kind == "engine", true, nil
	}
	if os.IsNotExist(err) {
		return false, false, Err("not_found")
	}
	return false, false, Err("internal_error")
}

func (s *Service) pruneAssetSnapshotLocked(kind, canonDelete string) {
	if s.assets.Parsed == nil {
		if parsed, err := s.assets.AssetScan(); err == nil && parsed != nil {
			s.assets.Parsed = parsed
		}
	}
	if s.assets.Parsed == nil {
		return
	}
	matchesDeleted := func(raw string) bool {
		c := cleanOrCanonical(raw)
		return c == canonDelete || withinCanonicalDir(canonDelete, c)
	}
	if kind == "model" {
		s.assets.Parsed.Models = slices.DeleteFunc(s.assets.Parsed.Models, func(m inferyard.ScannedModel) bool { return matchesDeleted(m.Path) })
		if s.assets.Parsed.TotalModelBytes != nil {
			var total int64
			for _, m := range s.assets.Parsed.Models {
				if m.SizeBytes != nil && *m.SizeBytes > 0 {
					total += *m.SizeBytes
				}
			}
			s.assets.Parsed.TotalModelBytes = &total
		}
	} else {
		s.assets.Parsed.Engines = slices.DeleteFunc(s.assets.Parsed.Engines, func(e inferyard.ScannedEngine) bool { return matchesDeleted(e.Path) })
	}
	s.assets.Snapshot = nil
}
