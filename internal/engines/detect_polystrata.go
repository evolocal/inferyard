package engines

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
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

type polystrataTarget struct {
	root      string
	preferred string
}

func isPolystrataRoot(dir string) bool {
	if !isDir(dir) || isStrataRoot(dir) || config.ResolvePolystrataServerScript(dir) == "" {
		return false
	}
	return config.ResolvePolystrataSetupScript(dir) != "" || isRegularFile(filepath.Join(dir, "polystrata.py"))
}

func normalizePolystrataRoot(dir string) string {
	clean := filepath.Clean(dir)
	parent := filepath.Dir(clean)
	grandParent := filepath.Dir(parent)
	if filepath.Base(parent) == "terminal" && isPolystrataRoot(grandParent) {
		return grandParent
	}
	if filepath.Base(clean) == "terminal" && isPolystrataRoot(parent) {
		return parent
	}
	return clean
}

func isPolystrataPythonEnv(dir, system string) bool {
	if res, ok := safeResolve(dir); ok {
		dir = res
	}
	return isRegularFile(filepath.Join(dir, "pyvenv.cfg")) ||
		isDir(filepath.Join(dir, "conda-meta")) ||
		pickVenvPython(dir, "", system, false, true) != ""
}

func inferPolystrataRoot(executable, system string) string {
	parentRaw, baseName := splitParentBaseRaw(executable)
	if parentRaw == "" {
		return ""
	}
	venvDirRaw, parentBase := splitParentBaseRaw(parentRaw)
	var candRaw string
	if parentBase == "python" && strings.EqualFold(baseName, "python.exe") {
		candRaw = venvDirRaw
	} else if (parentBase == "bin" || parentBase == "Scripts") && isPolystrataPythonEnv(venvDirRaw, system) {
		candRaw, _ = splitParentBaseRaw(venvDirRaw)
	}
	if candRaw == "" {
		return ""
	}
	resolvedCand, ok := safeResolve(candRaw)
	if !ok {
		return ""
	}
	cand := normalizePolystrataRoot(resolvedCand)
	if cand != "" && isPolystrataRoot(cand) {
		if res, ok := safeResolve(cand); ok {
			return res
		}
	}
	return ""
}

func polystrataRuntimeRoots(root, executable, _ string) []string {
	dirs := []string{
		filepath.Join(root, "serve"),
		filepath.Join(root, "terminal", "serve"),
		filepath.Join(root, "terminal", "tools"),
	}
	venvCands := []string{}
	if executable != "" {
		parentRaw, _ := splitParentBaseRaw(executable)
		if venvRaw, _ := splitParentBaseRaw(parentRaw); venvRaw != "" {
			venvCands = append(venvCands, venvRaw)
		}
	}
	venvCands = append(venvCands, filepath.Join(root, ".venv"), filepath.Join(root, "terminal", ".venv"))
	for _, vc := range venvCands {
		if isRegularFile(evidence.JoinRaw(vc, "pyvenv.cfg")) {
			dirs = append(dirs, vc)
			break
		}
	}
	for _, rel := range polystrataEngineRelDirs {
		dirs = append(dirs, filepath.Join(append([]string{root}, rel...)...))
	}
	dirs = append(dirs, filepath.Join(root, "engine", "build-vision"), filepath.Join(root, "build-vision"))
	if !isRegularFile(filepath.Join(root, "engine", "CMakeLists.txt")) {
		dirs = append(dirs, filepath.Join(root, "engine"))
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(dirs))
	for _, item := range dirs {
		itemParentRaw, _ := splitParentBaseRaw(item)
		if !isDir(item) || isSymlink(item) || isSymlink(itemParentRaw) {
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

func readBuildJSON(root, engineDir, _ string) map[string]any {
	searchDirs := make([]string, 0, len(polystrataEngineRelDirs)+3)
	if engineDir != "" {
		searchDirs = append(searchDirs, engineDir)
	}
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
			if err := json.Unmarshal(raw, &data); err == nil && data != nil {
				return data
			}
		}
	}
	return nil
}

func readBuildVersion(root, engineDir, system string) string {
	data := readBuildJSON(root, engineDir, system)
	if data == nil {
		return ""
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

func strataReleaseFromDir(root string) string {
	m := strataReleaseDirRe.FindStringSubmatch(filepath.Base(root))
	if m == nil {
		return ""
	}
	return "v" + m[1]
}

func polystrataInstallationFamily(root string) string {
	if config.VersionedTerminal(root) != "" ||
		len(config.Q4LiteEngineDirs(root, "")) > 0 ||
		isDir(filepath.Join(root, "Strata-data")) ||
		isRegularFile(filepath.Join(root, "strata.py")) {
		return "strata"
	}
	return "polystrata"
}

func defaultDataDir(root string) string {
	parent := filepath.Dir(root)
	cands := []string{
		filepath.Join(root, "Strata-data"),
		filepath.Join(root, "data"),
		filepath.Join(parent, "Strata-data"),
		filepath.Join(parent, "PolyStrata-data"),
	}
	for _, cand := range cands {
		if isDir(cand) && !isSymlink(cand) {
			if res, ok := safeResolve(cand); ok {
				return res
			}
		}
	}
	return ""
}

func polystrataModelConfigs(root, dataDir string) []string {
	searchDirs := []string{root, filepath.Join(root, "install")}
	termDir := config.VersionedTerminal(root)
	if termDir == "" {
		termDir = filepath.Join(root, "terminal")
	}
	if isDir(termDir) && !isSymlink(termDir) {
		searchDirs = append(searchDirs, termDir)
	}
	if dataDir != "" && isDir(dataDir) {
		searchDirs = append(searchDirs, dataDir)
		modelsSub := filepath.Join(dataDir, "models")
		if isDir(modelsSub) {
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
			if !isRegularFile(full) {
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

func resolvePolystrataPython(resolved, preferred, system string, getenv func(string) string) string {
	envCands := []string{
		filepath.Join(resolved, ".venv"),
		filepath.Join(resolved, "venv"),
		filepath.Join(resolved, "terminal", ".venv"),
		filepath.Join(resolved, "terminal", "venv"),
	}
	if term := config.VersionedTerminal(resolved); term != "" {
		envCands = append([]string{filepath.Join(term, "python")}, envCands...)
		envCands = append(envCands, filepath.Join(term, ".venv"))
	}
	if condaPrefix := getenv("CONDA_PREFIX"); condaPrefix != "" {
		envCands = append(envCands, condaPrefix)
	}
	for _, d := range envCands {
		if isPolystrataPythonEnv(d, system) {
			return pickVenvPython(d, preferred, system, false, true)
		}
	}
	return ""
}

func probePolystrataRoot(
	rootDir, preferred, system string,
	getenv func(string) string,
	seen map[dedupeKey]bool,
	out *[]map[string]any,
) bool {
	resolved, ok := safeResolve(normalizePolystrataRoot(rootDir))
	if ok {
		resolved, ok = safeResolve(normalizePolystrataRoot(resolved))
	}
	if !ok || !isPolystrataRoot(resolved) {
		return false
	}
	pythonExec := resolvePolystrataPython(resolved, preferred, system, getenv)
	if pythonExec == "" {
		return false
	}
	if _, err := config.ValidatePolystrataOnlyLayout(resolved, pythonExec, system); err != nil {
		return false
	}
	const family = "polystrata"
	key := dedupeKey{family: family, target: resolved}
	if seen[key] {
		return true
	}
	seen[key] = true
	version := readBuildVersion(resolved, "", system)
	dataDir := defaultDataDir(resolved)
	var dataDirVal any
	if dataDir != "" {
		dataDirVal = dataDir
	}
	var versionVal any
	if version != "" {
		versionVal = version
	}
	labelTag := version
	if labelTag == "" {
		labelTag = filepath.Base(resolved)
	}
	*out = append(*out, map[string]any{
		"family":            family,
		"executable":        pythonExec,
		"working_directory": resolved,
		"runtime_roots":     polystrataRuntimeRoots(resolved, pythonExec, system),
		"data_dir":          dataDirVal,
		"version":           versionVal,
		"model_configs":     polystrataModelConfigs(resolved, dataDir),
		"label":             fmt.Sprintf("%s · %s (%s)", family, labelTag, resolved),
	})
	return true
}

func collectPolystrataTargets(ctx context.Context, extraPaths []string, home, cwd, envRoot, sys string) []polystrataTarget {
	if sys == "" {
		sys, _ = currentPlatform()
	}
	targets := make([]polystrataTarget, 0, len(extraPaths)+8)
	for _, raw := range extraPaths {
		if ctxCancelled(ctx) {
			return nil
		}
		if raw == "" {
			continue
		}
		if isRegularFile(raw) {
			parentRaw, baseName := splitParentBaseRaw(raw)
			parentResolved, ok := safeResolve(parentRaw)
			if !ok || baseName == "" || baseName == "." || baseName == ".." {
				continue
			}
			name := strings.ToLower(baseName)
			switch {
			case name == "server.py" && filepath.Base(parentResolved) == "serve":
				targets = append(targets, polystrataTarget{root: normalizePolystrataRoot(filepath.Dir(parentResolved))})
			case name == "setup.py" || name == "polystrata.py" || name == "build.json":
				targets = append(targets, polystrataTarget{root: normalizePolystrataRoot(parentResolved)})
			case strings.HasPrefix(name, "python"):
				preserved := filepath.Join(parentResolved, baseName)
				inferred := inferPolystrataRoot(raw, sys)
				preferred := raw
				if inferred == "" {
					inferred = inferPolystrataRoot(preserved, sys)
					preferred = preserved
				}
				if inferred != "" {
					targets = append(targets, polystrataTarget{root: inferred, preferred: preferred})
				}
			}
		} else if isDir(raw) {
			dirResolved, ok := safeResolve(raw)
			if !ok {
				continue
			}
			if normDir := normalizePolystrataRoot(dirResolved); isPolystrataRoot(normDir) {
				targets = append(targets, polystrataTarget{root: normDir})
			} else {
				for _, rawChild := range childDirs(ctx, dirResolved, "", true) {
					if ctxCancelled(ctx) {
						return nil
					}
					if child := normalizePolystrataRoot(rawChild); isPolystrataRoot(child) {
						targets = append(targets, polystrataTarget{root: child})
					}
				}
			}
		}
	}
	if envRoot != "" {
		targets = append(targets, polystrataTarget{root: envRoot})
	}
	for _, scan := range []struct{ parent, prefix string }{
		{filepath.Join(cwd, "engines"), "polystrata"},
		{filepath.Join(home, ".inferyard", "engine"), "polystrata"},
	} {
		if ctxCancelled(ctx) {
			return nil
		}
		for _, child := range childDirs(ctx, scan.parent, scan.prefix, true) {
			if ctxCancelled(ctx) {
				return nil
			}
			targets = append(targets, polystrataTarget{root: child})
		}
	}
	return append(targets,
		polystrataTarget{root: filepath.Join(home, "PolyStrata")},
		polystrataTarget{root: filepath.Join(home, "polystrata")},
	)
}
