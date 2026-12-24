package engines

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const maxBuildJSONBytes = 64 * 1024

var (
	polystrataBuildJSONNames = []string{"BUILD.json", "BUILD-poly.json", "BUILD-q36.json"}
	strataReleaseDirRe       = regexp.MustCompile(`(?i)^strata-v(\d+(?:\.\d+)+)$`)
	polystrataEngineRelDirs  = [][]string{
		{"terminal", "engine-poly"},
		{"terminal", "engine"},
		{"terminal", "engine-cuda12"},
		{"engine", "build-metal"},
		{"engine-poly"},
		{"build-metal"},
	}
)

type strataTarget struct {
	root      string
	preferred string
}

// strataFlavor captures the layout, validation, and discovery differences
// between official Strata Terminal ("strata") and PolyStrata ("polystrata")
// so both share one traversal, Python lookup, and config-scanning pipeline.
type strataFlavor struct {
	family         string
	envVar         string
	markerFiles    []string
	scanLocalShare bool
	homeSubdirs    []string
	extraParentDir string
	isRoot         func(string) bool
	validateLayout func(root, pythonExec, system string) (map[string]string, error)
	runtimeRoots   func(root, executable, system string) []string
	versionOf      func(root, system string) string
	pythonEnvDirs  func(resolved string) []string
}

var (
	strataFlavorOfficial = strataFlavor{
		family:         "strata",
		envVar:         "STRATA_ROOT",
		markerFiles:    []string{"setup.py", "strata.py"},
		scanLocalShare: true,
		isRoot:         isStrataRoot,
		validateLayout: config.ValidateStrataLayout,
		runtimeRoots:   strataRuntimeRoots,
		versionOf:      func(root, _ string) string { return strataReleaseFromDir(root) },
		pythonEnvDirs: func(resolved string) []string {
			var dirs []string
			if term := config.VersionedTerminal(resolved); term != "" {
				dirs = append(dirs, filepath.Join(term, "python"), filepath.Join(term, ".venv"))
			}
			return append(dirs,
				filepath.Join(resolved, ".venv"),
				filepath.Join(resolved, "venv"),
				filepath.Join(resolved, "terminal", ".venv"),
				filepath.Join(resolved, "terminal", "venv"),
			)
		},
	}

	strataFlavorPoly = strataFlavor{
		family:         "polystrata",
		envVar:         "POLYSTRATA_ROOT",
		markerFiles:    []string{"setup.py", "polystrata.py", "build.json"},
		homeSubdirs:    []string{"PolyStrata", "polystrata"},
		extraParentDir: "PolyStrata-data",
		isRoot:         isPolystrataRoot,
		validateLayout: config.ValidatePolystrataOnlyLayout,
		runtimeRoots:   polystrataRuntimeRoots,
		versionOf:      func(root, _ string) string { return readBuildVersion(root) },
		pythonEnvDirs: func(resolved string) []string {
			dirs := []string{
				filepath.Join(resolved, ".venv"),
				filepath.Join(resolved, "venv"),
				filepath.Join(resolved, "terminal", ".venv"),
				filepath.Join(resolved, "terminal", "venv"),
			}
			if term := config.VersionedTerminal(resolved); term != "" {
				dirs = append([]string{filepath.Join(term, "python")}, dirs...)
				dirs = append(dirs, filepath.Join(term, ".venv"))
			}
			return dirs
		},
	}
)

func flavorForFamily(family string) (strataFlavor, bool) {
	switch family {
	case "strata":
		return strataFlavorOfficial, true
	case "polystrata":
		return strataFlavorPoly, true
	default:
		return strataFlavor{}, false
	}
}

func isStrataRoot(dir string) bool {
	if !fileio.IsDir(dir) || config.ResolveStrataServerScript(dir) == "" {
		return false
	}
	return config.VersionedTerminal(dir) != "" ||
		len(config.Q4LiteEngineDirs(dir, "")) > 0 ||
		fileio.IsDir(filepath.Join(dir, "Strata-data")) ||
		fileio.IsRegularFile(filepath.Join(dir, "strata.py"))
}

func isPolystrataRoot(dir string) bool {
	if !fileio.IsDir(dir) || isStrataRoot(dir) || config.ResolvePolystrataServerScript(dir) == "" {
		return false
	}
	return config.ResolvePolystrataSetupScript(dir) != "" || fileio.IsRegularFile(filepath.Join(dir, "polystrata.py"))
}

func isStrataPythonEnv(dir, system string) bool {
	if res, ok := safeResolve(dir); ok {
		dir = res
	}
	return fileio.IsRegularFile(filepath.Join(dir, "pyvenv.cfg")) ||
		fileio.IsDir(filepath.Join(dir, "conda-meta")) ||
		pickVenvPython(dir, "", system, false, true) != ""
}

func (f strataFlavor) normalizeRoot(dir string) string {
	clean := filepath.Clean(dir)
	parent := filepath.Dir(clean)
	grandParent := filepath.Dir(parent)
	if filepath.Base(parent) == "terminal" && f.isRoot(grandParent) {
		return grandParent
	}
	if filepath.Base(clean) == "terminal" && f.isRoot(parent) {
		return parent
	}
	return clean
}

func (f strataFlavor) inferRoot(executable, system string) string {
	parentRaw, baseName := splitParentBaseRaw(executable)
	if parentRaw == "" {
		return ""
	}
	venvDirRaw, parentBase := splitParentBaseRaw(parentRaw)
	var candRaw string
	if parentBase == "python" && strings.EqualFold(baseName, "python.exe") {
		candRaw = venvDirRaw
	} else if (parentBase == "bin" || parentBase == "Scripts") && isStrataPythonEnv(venvDirRaw, system) {
		candRaw, _ = splitParentBaseRaw(venvDirRaw)
	}
	if candRaw == "" {
		return ""
	}
	resolvedCand, ok := safeResolve(candRaw)
	if !ok {
		return ""
	}
	if cand := f.normalizeRoot(resolvedCand); cand != "" && f.isRoot(cand) {
		if res, ok := safeResolve(cand); ok {
			return res
		}
	}
	return ""
}

func collectCleanRuntimeRoots(dirs []string, root string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(dirs))
	for _, item := range dirs {
		itemParentRaw, _ := splitParentBaseRaw(item)
		if !fileio.IsDir(item) || fileio.IsLinkedPath(item) || fileio.IsLinkedPath(itemParentRaw) {
			continue
		}
		if target, ok := safeResolve(item); ok && !seen[target] {
			seen[target] = true
			out = append(out, target)
		}
	}
	if len(out) == 0 {
		if target, ok := safeResolve(root); ok {
			out = append(out, target)
		}
	}
	sort.Strings(out)
	return out
}

func strataRuntimeRoots(root, executable, system string) []string {
	dirs := []string{
		filepath.Join(root, "serve"),
		filepath.Join(root, "terminal", "serve"),
		filepath.Join(root, "terminal", "tools"),
		filepath.Join(root, "terminal", "strata_control"),
		filepath.Join(root, "terminal", "strata_cli"),
	}
	if executable != "" {
		parentRaw, _ := splitParentBaseRaw(executable)
		if venvRaw, _ := splitParentBaseRaw(parentRaw); venvRaw != "" && fileio.IsRegularFile(evidence.JoinRaw(venvRaw, "pyvenv.cfg")) {
			dirs = append(dirs, venvRaw)
		}
	}
	if term := config.VersionedTerminal(root); term != "" {
		for _, n := range []string{"serve", "tools", "strata_control", "strata_cli", "python"} {
			dirs = append(dirs, filepath.Join(term, n))
		}
	}
	dirs = append(dirs, config.Q4LiteEngineDirs(root, system)...)
	return collectCleanRuntimeRoots(dirs, root)
}

func polystrataRuntimeRoots(root, executable, _ string) []string {
	dirs := []string{
		filepath.Join(root, "serve"),
		filepath.Join(root, "terminal", "serve"),
		filepath.Join(root, "terminal", "tools"),
	}
	var venvCands []string
	if executable != "" {
		parentRaw, _ := splitParentBaseRaw(executable)
		if venvRaw, _ := splitParentBaseRaw(parentRaw); venvRaw != "" {
			venvCands = append(venvCands, venvRaw)
		}
	}
	venvCands = append(venvCands, filepath.Join(root, ".venv"), filepath.Join(root, "terminal", ".venv"))
	for _, vc := range venvCands {
		if fileio.IsRegularFile(evidence.JoinRaw(vc, "pyvenv.cfg")) {
			dirs = append(dirs, vc)
			break
		}
	}
	for _, rel := range polystrataEngineRelDirs {
		dirs = append(dirs, filepath.Join(append([]string{root}, rel...)...))
	}
	dirs = append(dirs, filepath.Join(root, "engine", "build-vision"), filepath.Join(root, "build-vision"))
	if !fileio.IsRegularFile(filepath.Join(root, "engine", "CMakeLists.txt")) {
		dirs = append(dirs, filepath.Join(root, "engine"))
	}
	return collectCleanRuntimeRoots(dirs, root)
}

func readBuildVersion(root string) string {
	searchDirs := make([]string, 0, len(polystrataEngineRelDirs)+2)
	for _, rel := range polystrataEngineRelDirs {
		searchDirs = append(searchDirs, filepath.Join(append([]string{root}, rel...)...))
	}
	searchDirs = append(searchDirs, filepath.Join(root, "engine"), root)
	for _, dir := range searchDirs {
		for _, fname := range polystrataBuildJSONNames {
			buildPath := filepath.Join(dir, fname)
			info, err := os.Stat(buildPath)
			if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildJSONBytes {
				continue
			}
			raw, err := os.ReadFile(buildPath)
			if err != nil || !utf8.Valid(raw) {
				continue
			}
			var data map[string]any
			if err := json.Unmarshal(raw, &data); err != nil || data == nil {
				continue
			}
			for _, k := range []string{"version", "release", "tag", "commit"} {
				if v, ok := data[k].(string); ok {
					if trimmed := strings.TrimSpace(v); trimmed != "" {
						return trimmed
					}
				}
			}
			return ""
		}
	}
	return ""
}

func strataReleaseFromDir(root string) string {
	if m := strataReleaseDirRe.FindStringSubmatch(filepath.Base(root)); m != nil {
		return "v" + m[1]
	}
	return ""
}

func (f strataFlavor) defaultDataDir(root string) string {
	parent := filepath.Dir(root)
	cands := []string{
		filepath.Join(root, "Strata-data"),
		filepath.Join(root, "data"),
		filepath.Join(parent, "Strata-data"),
	}
	if f.extraParentDir != "" {
		cands = append(cands, filepath.Join(parent, f.extraParentDir))
	}
	for _, cand := range cands {
		if fileio.IsDir(cand) && !fileio.IsLinkedPath(cand) {
			if res, ok := safeResolve(cand); ok {
				return res
			}
		}
	}
	return ""
}

func strataModelConfigs(root, dataDir string) []string {
	searchDirs := []string{root, filepath.Join(root, "install")}
	termDir := config.VersionedTerminal(root)
	if termDir == "" {
		termDir = filepath.Join(root, "terminal")
	}
	if fileio.IsDir(termDir) && !fileio.IsLinkedPath(termDir) {
		searchDirs = append(searchDirs, termDir)
	}
	if dataDir != "" && fileio.IsDir(dataDir) {
		searchDirs = append(searchDirs, dataDir)
		if modelsSub := filepath.Join(dataDir, "models"); fileio.IsDir(modelsSub) {
			searchDirs = append(searchDirs, modelsSub)
			searchDirs = append(searchDirs, childDirs(nil, modelsSub, "", false)...)
		}
	}
	seen := map[string]bool{}
	found := make([]string, 0)
	for _, dir := range searchDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasPrefix(name, "strata-") || !strings.HasSuffix(name, ".json") {
				continue
			}
			full := filepath.Join(dir, name)
			if !fileio.IsRegularFile(full) {
				continue
			}
			if res, ok := safeResolve(full); ok && !seen[res] {
				seen[res] = true
				found = append(found, res)
			}
		}
	}
	sort.Strings(found)
	return found
}

func (f strataFlavor) resolvePython(resolved, preferred, system string, getenv func(string) string) string {
	envCands := f.pythonEnvDirs(resolved)
	if condaPrefix := getenv("CONDA_PREFIX"); condaPrefix != "" {
		envCands = append(envCands, condaPrefix)
	}
	for _, d := range envCands {
		if isStrataPythonEnv(d, system) {
			return pickVenvPython(d, preferred, system, false, true)
		}
	}
	return ""
}

func (f strataFlavor) probeRoot(
	rootDir, preferred, system string,
	getenv func(string) string,
	seen map[dedupeKey]bool,
	out *[]DetectedEngine,
) bool {
	resolved, ok := safeResolve(f.normalizeRoot(rootDir))
	if ok {
		resolved, ok = safeResolve(f.normalizeRoot(resolved))
	}
	if !ok || !f.isRoot(resolved) {
		return false
	}
	pythonExec := f.resolvePython(resolved, preferred, system, getenv)
	if pythonExec == "" {
		return false
	}
	if _, err := f.validateLayout(resolved, pythonExec, system); err != nil {
		return false
	}
	key := dedupeKey{family: f.family, target: resolved}
	if seen[key] {
		return true
	}
	seen[key] = true
	version := f.versionOf(resolved, system)
	dataDir := f.defaultDataDir(resolved)
	labelTag := version
	if labelTag == "" {
		labelTag = filepath.Base(resolved)
	}
	*out = append(*out, DetectedEngine{
		Family:           f.family,
		Executable:       pythonExec,
		WorkingDirectory: resolved,
		RuntimeRoots:     f.runtimeRoots(resolved, pythonExec, system),
		DataDir:          strPtr(dataDir),
		Version:          strPtr(version),
		ModelConfigs:     strataModelConfigs(resolved, dataDir),
		Label:            fmt.Sprintf("%s · %s (%s)", f.family, labelTag, resolved),
	})
	return true
}

func (f strataFlavor) collectMatchedTargets(ctx context.Context, extraPaths []string, sys string) []strataTarget {
	if sys == "" {
		sys, _ = currentPlatform()
	}
	targets := make([]strataTarget, 0, len(extraPaths)+8)
	for _, raw := range extraPaths {
		if ctxCancelled(ctx) {
			return nil
		}
		if raw == "" {
			continue
		}
		if fileio.IsRegularFile(raw) {
			parentRaw, baseName := splitParentBaseRaw(raw)
			parentResolved, ok := safeResolve(parentRaw)
			if !ok || baseName == "" || baseName == "." || baseName == ".." {
				continue
			}
			name := strings.ToLower(baseName)
			switch {
			case name == "server.py" && filepath.Base(parentResolved) == "serve":
				targets = append(targets, strataTarget{root: f.normalizeRoot(filepath.Dir(parentResolved))})
			case slices.Contains(f.markerFiles, name):
				targets = append(targets, strataTarget{root: f.normalizeRoot(parentResolved)})
			case strings.HasPrefix(name, "python"):
				preserved := filepath.Join(parentResolved, baseName)
				inferred, preferred := f.inferRoot(raw, sys), raw
				if inferred == "" {
					inferred, preferred = f.inferRoot(preserved, sys), preserved
				}
				if inferred != "" {
					targets = append(targets, strataTarget{root: inferred, preferred: preferred})
				}
			}
		} else if fileio.IsDir(raw) {
			dirResolved, ok := safeResolve(raw)
			if !ok {
				continue
			}
			if normDir := f.normalizeRoot(dirResolved); f.isRoot(normDir) {
				targets = append(targets, strataTarget{root: normDir})
			} else {
				for _, rawChild := range childDirs(ctx, dirResolved, "", true) {
					if child := f.normalizeRoot(rawChild); f.isRoot(child) {
						targets = append(targets, strataTarget{root: child})
					}
				}
			}
		}
	}
	return targets
}

func (f strataFlavor) collectTargets(ctx context.Context, extraPaths []string, home, cwd, envRoot, sys string) []strataTarget {
	if sys == "" {
		sys, _ = currentPlatform()
	}
	if ctxCancelled(ctx) {
		return nil
	}
	targets := f.collectMatchedTargets(ctx, extraPaths, sys)
	if ctxCancelled(ctx) {
		return nil
	}
	if envRoot != "" {
		targets = append(targets, strataTarget{root: envRoot})
	}
	scans := []string{
		filepath.Join(cwd, "engines"),
		filepath.Join(home, ".inferyard", "engine"),
	}
	if f.scanLocalShare {
		scans = append(scans, filepath.Join(home, ".local", "share"))
	}
	for _, parent := range scans {
		for _, child := range childDirs(ctx, parent, f.family, true) {
			targets = append(targets, strataTarget{root: child})
		}
	}
	for _, sub := range f.homeSubdirs {
		targets = append(targets, strataTarget{root: filepath.Join(home, sub)})
	}
	return targets
}
