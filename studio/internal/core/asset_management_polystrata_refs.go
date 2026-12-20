package core

import (
	"encoding/json"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const maxStrataConfigBytes = 16 << 20

type installationDecl struct {
	Family           string   `json:"family"`
	Version          string   `json:"version"`
	Executable       string   `json:"executable"`
	WorkingDirectory string   `json:"working_directory"`
	DataDir          string   `json:"data_dir"`
	RuntimeRoots     []string `json:"runtime_roots"`
}

type polystrataCfgContext struct {
	cfg, workDir, dataDir string
}

func readInstallationDecl(path string) (installationDecl, bool) {
	return readInstallationDeclCached(path)
}

func (d installationDecl) referencedPaths() []string {
	return append([]string{d.Executable, d.WorkingDirectory, d.DataDir}, d.RuntimeRoots...)
}

func readInstallationDirs(canonInstPath string) (workDir, dataDir string) {
	if decl, ok := readInstallationDecl(canonInstPath); ok {
		return strings.TrimSpace(decl.WorkingDirectory), strings.TrimSpace(decl.DataDir)
	}
	return "", ""
}

func readPolystrataInstallDirs(canonInstPath string) (workDir, dataDir string) {
	return readInstallationDirs(canonInstPath)
}

func registeredInstallationProtectedPaths(u UserSettings, paths *BoundPaths, wsEnginesRoot string) []string {
	out := protectedPolystrataDataDirs(u, paths, wsEnginesRoot)
	addPath := func(raw string) {
		if trimmed := strings.TrimSpace(raw); trimmed != "" && !strings.ContainsRune(trimmed, 0) {
			if resolved := cleanOrCanonical(trimmed); !containsSameDirEntry(out, resolved) {
				out = append(out, resolved)
			}
		}
	}
	for _, rawInst := range u.EngineInstallations {
		addPath(rawInst)
		if decl, ok := readInstallationDecl(rawInst); ok {
			for _, p := range decl.referencedPaths() {
				addPath(p)
			}
		}
	}
	return out
}

func walkPolystrataSearchDirs(installs, extraDataDirs []string, strataFamily bool, fn func(dir, workDir, dataDir string) bool) {
	for _, rawInst := range installs {
		decl, ok := readInstallationDecl(rawInst)
		if !ok || (strataFamily && !inferyard.SupportsRuntimeConfig(decl.Family)) || (!strataFamily && decl.Family != "polystrata") {
			continue
		}
		for _, dir := range polystrataConfigSearchDirs(decl.WorkingDirectory, decl.DataDir) {
			if !fn(dir, decl.WorkingDirectory, decl.DataDir) {
				return
			}
		}
	}
	for _, dd := range extraDataDirs {
		for _, dir := range polystrataConfigSearchDirs("", dd) {
			if !fn(dir, "", dd) {
				return
			}
		}
	}
}

func seenCfgInContext(list []polystrataCfgContext, cfg, workDir, dataDir string) bool {
	nw, nd := filepath.Clean(strings.TrimSpace(workDir)), filepath.Clean(strings.TrimSpace(dataDir))
	return slices.ContainsFunc(list, func(item polystrataCfgContext) bool {
		return item.workDir == nw && item.dataDir == nd && sameDirectoryEntry(item.cfg, cfg)
	})
}

func walkPolystrataConfigFiles(
	installs, extraDataDirs []string,
	skip func(path string) bool,
	onUnreadable func() bool,
	onConfig func(full, resolved, workDir, dataDir string) bool,
) {
	var seen []polystrataCfgContext
	walkPolystrataSearchDirs(installs, extraDataDirs, false, func(dir, workDir, dataDir string) bool {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return true
		}
		for _, item := range entries {
			name := item.Name()
			if item.IsDir() || !strings.HasPrefix(name, "strata-") || !strings.HasSuffix(name, ".json") {
				continue
			}
			full := filepath.Join(dir, name)
			if skip != nil && skip(full) {
				continue
			}
			linfo, lerr := os.Lstat(full)
			info, err := os.Stat(full)
			if err != nil {
				if lerr == nil && linfo.Mode().IsRegular() && !onUnreadable() {
					return false
				}
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if info.Size() > maxStrataConfigBytes {
				if !onUnreadable() {
					return false
				}
				continue
			}
			resolved, err := canonical(full)
			if err != nil {
				if !onUnreadable() {
					return false
				}
				continue
			}
			if (skip != nil && skip(resolved)) || seenCfgInContext(seen, resolved, workDir, dataDir) {
				continue
			}
			seen = append(seen, polystrataCfgContext{resolved, filepath.Clean(strings.TrimSpace(workDir)), filepath.Clean(strings.TrimSpace(dataDir))})
			if !onConfig(full, resolved, workDir, dataDir) {
				return false
			}
		}
		return true
	})
}

func parsePolystrataConfig(cfgPath string) (args []string, cwd string, rawMap map[string]any, readOK, jsonOK bool) {
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil, "", nil, false, false
	}
	var cfg struct {
		Args []string `json:"args"`
		Cwd  string   `json:"cwd"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return nil, "", nil, true, false
	}
	_ = json.Unmarshal(raw, &rawMap)
	return cfg.Args, cfg.Cwd, rawMap, true, true
}

func parseAndResolvePolystrataRefs(cfgPath, declWorkDir, declDataDir string, includeNonRelCwd bool) ([]assetFileSize, []string, bool) {
	args, cwd, rawMap, readOK, jsonOK := parsePolystrataConfig(cfgPath)
	if !readOK || !jsonOK {
		return nil, nil, readOK
	}
	cfgDir := filepath.Dir(cfgPath)
	files, dirs := resolvePolystrataConfigRefsWithBases(args, rawMap, cfgDir, polystrataConfigBases(cwd, declWorkDir, cfgDir, declDataDir))
	if includeNonRelCwd {
		if trimmedCwd := strings.TrimSpace(cwd); trimmedCwd != "" && !filepath.IsAbs(trimmedCwd) {
			cliFiles, cliDirs := resolvePolystrataConfigRefsWithBases(args, rawMap, cfgDir, polystrataConfigBases("", declWorkDir, cfgDir, declDataDir))
			for _, f := range cliFiles {
				appendUniqueAssetFile(&files, f)
			}
			for _, d := range cliDirs {
				appendUniqueSamePath(&dirs, d)
			}
		}
	}
	return files, dirs, true
}

func resolvePolystrataConfigRefsProtected(cfgPath, declWorkDir, declDataDir string) ([]assetFileSize, []string, bool) {
	return parseAndResolvePolystrataRefs(cfgPath, declWorkDir, declDataDir, true)
}

func resolvePolystrataConfigRefsLenient(cfgPath, declWorkDir, declDataDir string) ([]assetFileSize, []string) {
	files, dirs, _ := parseAndResolvePolystrataRefs(cfgPath, declWorkDir, declDataDir, false)
	return files, dirs
}

func resolvePolystrataConfigRefsWithBases(args []string, rawMap map[string]any, cfgDir string, bases []string) ([]assetFileSize, []string) {
	refs := extractPolystrataAssetRefs(args, rawMap)
	if len(refs) == 0 {
		if hasPackFallbackMarker(cfgDir) {
			if canonDir, cerr := canonical(cfgDir); cerr == nil {
				return nil, []string{canonDir}
			}
		}
		return nil, nil
	}
	var files []assetFileSize
	var dirs []string
	for _, ref := range refs {
		canonPath, isDir, ok := resolvePolystrataAssetRef(ref.raw, bases)
		if !ok {
			if ref.expandShards {
				appendUniqueAssetFiles(&files, collectBrokenSplitGGUFShards(ref.raw, bases))
			}
			continue
		}
		if isDir {
			if ref.allowDir {
				appendUniqueSamePath(&dirs, expandPolystrataAssetDir(canonPath))
			}
			continue
		}
		if refFiles, ok := expandPolystrataRefFiles(ref, canonPath, false); ok {
			appendUniqueAssetFiles(&files, refFiles)
		}
	}
	slices.SortFunc(files, func(a, b assetFileSize) int { return strings.Compare(a.path, b.path) })
	slices.Sort(dirs)
	return files, dirs
}

func rawPathTraversesDir(rawRef string, bases []string, targetDir string) bool {
	trimmed := strings.TrimSpace(rawRef)
	if trimmed == "" || !slices.Contains(strings.Split(filepath.ToSlash(trimmed), "/"), "..") {
		return false
	}
	var candidates []string
	if filepath.IsAbs(trimmed) {
		candidates = []string{trimmed}
	} else {
		for _, base := range bases {
			if strings.TrimSpace(base) != "" {
				candidates = append(candidates, strings.TrimRight(base, "/\\")+"/"+trimmed)
			}
		}
	}
	for _, cand := range candidates {
		slash := filepath.ToSlash(cand)
		hasLeadingSlash := strings.HasPrefix(slash, "/")
		var stack []string
		for _, seg := range strings.Split(slash, "/") {
			if seg == "" || seg == "." {
				continue
			}
			if seg == ".." {
				cur := strings.Join(stack, "/")
				if hasLeadingSlash {
					cur = "/" + cur
				}
				if cur != "" {
					curNative := filepath.FromSlash(cur)
					if pathWithinDirSameFS(targetDir, curNative) || pathWithinDirSameFS(targetDir, cleanOrCanonical(curNative)) {
						return true
					}
				}
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
				continue
			}
			stack = append(stack, seg)
		}
	}
	return false
}

func survivingPolystrataConfigDependsOnInstallDir(cfgPath, declWorkDir, declDataDir, installDir string) bool {
	args, cwd, rawMap, readOK, jsonOK := parsePolystrataConfig(cfgPath)
	if !readOK || !jsonOK {
		return false
	}
	cfgDir := filepath.Dir(cfgPath)
	origBases := polystrataConfigBases(cwd, declWorkDir, cfgDir, declDataDir)
	refs := extractPolystrataAssetRefs(args, rawMap)
	if polystrataRefsTraverseInstall(cwd, declWorkDir, cfgDir, installDir, refs, origBases) {
		return true
	}
	files, dirs := resolvePolystrataConfigRefsWithBases(args, rawMap, cfgDir, origBases)
	if polystrataAssetsTouchInstallDir(files, dirs, installDir) {
		return true
	}
	postBases := polystrataPostInstallBases(cwd, declWorkDir, cfgDir, declDataDir, installDir)
	if slices.Equal(origBases, postBases) {
		return false
	}
	if origValidFiles, origValidDirs, origOK := validatePolystrataAssets(refs, cfgDir, origBases); origOK {
		postFiles, postDirs, postOK := validatePolystrataAssets(refs, cfgDir, postBases)
		if !postOK || !sameAssetFileSets(origValidFiles, postFiles) || !samePathSets(origValidDirs, postDirs) {
			return true
		}
	}
	postLenFiles, postLenDirs := resolvePolystrataConfigRefsWithBases(args, rawMap, cfgDir, postBases)
	return !sameAssetFileSets(files, postLenFiles) || !samePathSets(dirs, postLenDirs)
}

func winningRefBase(ref polystrataAssetRef, bases []string) []string {
	if filepath.IsAbs(strings.TrimSpace(ref.raw)) {
		return nil
	}
	for _, b := range bases {
		if _, isDir, ok := resolvePolystrataAssetRef(ref.raw, []string{b}); ok && (!isDir || ref.allowDir) {
			return []string{b}
		}
	}
	if ref.expandShards {
		for _, b := range bases {
			if len(collectBrokenSplitGGUFShards(ref.raw, []string{b})) > 0 {
				return []string{b}
			}
		}
	}
	return bases
}

func pythonVenvExecIdentity(exe string) string {
	binDir := filepath.Dir(exe)
	if base := strings.ToLower(filepath.Base(binDir)); base == "bin" || base == "scripts" {
		venvRoot := filepath.Dir(binDir)
		if resolved, err := canonical(venvRoot); err == nil {
			return resolved
		}
		return filepath.Clean(venvRoot)
	}
	if resolvedDir, err := canonical(binDir); err == nil {
		return filepath.Join(resolvedDir, filepath.Base(exe))
	}
	return filepath.Clean(exe)
}

func installationExecKey(instPath string) string {
	decl, ok := readInstallationDecl(instPath)
	if !ok || strings.TrimSpace(decl.Family) == "" || strings.TrimSpace(decl.Executable) == "" {
		return ""
	}
	family := strings.ToLower(strings.TrimSpace(decl.Family))
	exe := strings.TrimSpace(decl.Executable)
	if !filepath.IsAbs(exe) {
		exe = filepath.Join(filepath.Dir(instPath), exe)
	}
	if family == "vllm" || family == "mlx-lm" || family == "omlx" {
		return family + "|" + pythonVenvExecIdentity(exe)
	}
	if resolved, err := canonical(exe); err == nil {
		exe = resolved
	} else {
		exe = filepath.Clean(exe)
	}
	return family + "|" + exe
}

func allKnownEngineInstallations(u UserSettings, wsEnginesRoot string, extraEngineRoots ...string) []string {
	out := make([]string, 0, len(u.EngineInstallations)+4)
	seenExec := map[string]bool{}
	appendInst := func(rawInst string, dedupeExec bool) {
		trimmed := strings.TrimSpace(rawInst)
		if trimmed == "" || containsSameDirEntry(out, trimmed) {
			return
		}
		execKey := installationExecKey(trimmed)
		if dedupeExec && execKey != "" && seenExec[execKey] {
			return
		}
		out = append(out, trimmed)
		if execKey != "" {
			seenExec[execKey] = true
		}
	}
	for _, rawInst := range u.EngineInstallations {
		appendInst(rawInst, false)
	}
	for _, rawInst := range discoverManagedEngineInstallations(wsEnginesRoot) {
		appendInst(rawInst, true)
	}
	for _, extraRoot := range extraEngineRoots {
		for _, rawInst := range discoverManagedEngineInstallations(extraRoot) {
			appendInst(rawInst, true)
		}
	}
	return out
}

func polystrataInstallHasExternalDependents(u UserSettings, paths *BoundPaths, wsEnginesRoot, canonInstPath, installDir string, engines []registryEntry) bool {
	if otherEngineSharesInstallDir(installDir, canonInstPath, engines) {
		return true
	}
	knownInstalls := allKnownEngineInstallations(u, wsEnginesRoot)
	for _, rawInst := range knownInstalls {
		canonOther, err := canonical(rawInst)
		if err != nil || sameDirectoryEntry(canonOther, canonInstPath) {
			continue
		}
		if pathWithinDirSameFS(installDir, canonOther) {
			return true
		}
		if decl, ok := readInstallationDecl(canonOther); ok {
			for _, rawRef := range decl.referencedPaths() {
				if resolved := cleanOrCanonical(rawRef); resolved != "" && pathWithinDirSameFS(installDir, resolved) {
					return true
				}
			}
		}
	}

	managedDataDirs := defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot)
	hasDependent := false
	walkPolystrataConfigFiles(knownInstalls, managedDataDirs,
		func(p string) bool { return pathWithinDirSameFS(installDir, p) },
		func() bool { hasDependent = true; return false },
		func(_, resolved, workDir, dataDir string) bool {
			if survivingPolystrataConfigDependsOnInstallDir(resolved, workDir, dataDir, installDir) {
				hasDependent = true
				return false
			}
			return true
		},
	)
	if hasDependent {
		return true
	}

	beforeModels, _ := scanPolystrataModelConfigs(knownInstalls, managedDataDirs)
	afterInstalls := make([]string, 0, len(knownInstalls))
	for _, rawInst := range knownInstalls {
		if c, err := canonical(rawInst); err == nil && (sameDirectoryEntry(c, canonInstPath) || pathWithinDirSameFS(installDir, c)) {
			continue
		}
		afterInstalls = append(afterInstalls, rawInst)
	}
	afterModels, _ := scanPolystrataModelConfigs(afterInstalls, managedDataDirs)
	for _, mb := range beforeModels {
		if pathWithinDirSameFS(installDir, mb.path) {
			continue
		}
		for _, ma := range afterModels {
			if sameDirectoryEntry(ma.path, mb.path) {
				if mb.model.Available != ma.model.Available || !sameAssetFileSets(mb.assetFiles, ma.assetFiles) {
					return true
				}
				break
			}
		}
	}
	return false
}

func sameAssetFileSets(a, b []assetFileSize) bool {
	if len(a) != len(b) {
		return false
	}
	return !slices.ContainsFunc(a, func(af assetFileSize) bool {
		return !slices.ContainsFunc(b, func(bf assetFileSize) bool { return af.size == bf.size && sameFileOrPath(af.path, bf.path) })
	})
}

func samePathSets(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	return !slices.ContainsFunc(a, func(ap string) bool {
		return !slices.ContainsFunc(b, func(bp string) bool { return sameFileOrPath(ap, bp) })
	})
}
