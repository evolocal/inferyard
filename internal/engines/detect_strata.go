package engines

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

type strataTarget struct {
	root      string
	preferred string
}

// isStrataRoot reports whether dir matches an official Strata Terminal layout
// (versioned terminal/<ver>, q4_lite shape engine components, or strata.py).
func isStrataRoot(dir string) bool {
	if !isDir(dir) || config.ResolveStrataServerScript(dir) == "" {
		return false
	}
	return config.VersionedTerminal(dir) != "" ||
		len(config.Q4LiteEngineDirs(dir, "")) > 0 ||
		isDir(filepath.Join(dir, "Strata-data")) ||
		isRegularFile(filepath.Join(dir, "strata.py"))
}

func normalizeStrataRoot(dir string) string {
	clean := filepath.Clean(dir)
	parent := filepath.Dir(clean)
	grandParent := filepath.Dir(parent)
	if filepath.Base(parent) == "terminal" && isStrataRoot(grandParent) {
		return grandParent
	}
	if filepath.Base(clean) == "terminal" && isStrataRoot(parent) {
		return parent
	}
	return clean
}

func inferStrataRoot(executable, system string) string {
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
	cand := normalizeStrataRoot(resolvedCand)
	if cand != "" && isStrataRoot(cand) {
		if res, ok := safeResolve(cand); ok {
			return res
		}
	}
	return ""
}

// strataRuntimeRoots computes runtime closure roots exclusively for official
// Strata Terminal installations (never scanning PolyStrata build directories).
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
		if venvRaw, _ := splitParentBaseRaw(parentRaw); venvRaw != "" && isRegularFile(evidence.JoinRaw(venvRaw, "pyvenv.cfg")) {
			dirs = append(dirs, venvRaw)
		}
	}
	if term := config.VersionedTerminal(root); term != "" {
		for _, n := range []string{"serve", "tools", "strata_control", "strata_cli", "python"} {
			dirs = append(dirs, filepath.Join(term, n))
		}
	}
	dirs = append(dirs, config.Q4LiteEngineDirs(root, system)...)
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

func resolveStrataPython(resolved, preferred, system string, getenv func(string) string) string {
	var envCands []string
	if term := config.VersionedTerminal(resolved); term != "" {
		envCands = append(envCands, filepath.Join(term, "python"), filepath.Join(term, ".venv"))
	}
	envCands = append(envCands,
		filepath.Join(resolved, ".venv"),
		filepath.Join(resolved, "venv"),
		filepath.Join(resolved, "terminal", ".venv"),
		filepath.Join(resolved, "terminal", "venv"),
	)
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

func defaultStrataDataDir(root string) string {
	parent := filepath.Dir(root)
	cands := []string{
		filepath.Join(root, "Strata-data"),
		filepath.Join(root, "data"),
		filepath.Join(parent, "Strata-data"),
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

func strataModelConfigs(root, dataDir string) []string {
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

func probeStrataRoot(
	rootDir, preferred, system string,
	getenv func(string) string,
	seen map[dedupeKey]bool,
	out *[]map[string]any,
) bool {
	resolved, ok := safeResolve(normalizeStrataRoot(rootDir))
	if ok {
		resolved, ok = safeResolve(normalizeStrataRoot(resolved))
	}
	if !ok || !isStrataRoot(resolved) {
		return false
	}
	pythonExec := resolveStrataPython(resolved, preferred, system, getenv)
	if pythonExec == "" {
		return false
	}
	if _, err := config.ValidateStrataLayout(resolved, pythonExec, system); err != nil {
		return false
	}
	key := dedupeKey{family: "strata", target: resolved}
	if seen[key] {
		return true
	}
	seen[key] = true
	version := strataReleaseFromDir(resolved)
	dataDir := defaultStrataDataDir(resolved)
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
		"family":            "strata",
		"executable":        pythonExec,
		"working_directory": resolved,
		"runtime_roots":     strataRuntimeRoots(resolved, pythonExec, system),
		"data_dir":          dataDirVal,
		"version":           versionVal,
		"model_configs":     strataModelConfigs(resolved, dataDir),
		"label":             fmt.Sprintf("strata · %s (%s)", labelTag, resolved),
	})
	return true
}

func collectStrataTargets(ctx context.Context, extraPaths []string, home, cwd, envRoot, sys string) []strataTarget {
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
		if isRegularFile(raw) {
			parentRaw, baseName := splitParentBaseRaw(raw)
			parentResolved, ok := safeResolve(parentRaw)
			if !ok || baseName == "" || baseName == "." || baseName == ".." {
				continue
			}
			name := strings.ToLower(baseName)
			switch {
			case name == "server.py" && filepath.Base(parentResolved) == "serve":
				targets = append(targets, strataTarget{root: normalizeStrataRoot(filepath.Dir(parentResolved))})
			case name == "setup.py" || name == "strata.py":
				targets = append(targets, strataTarget{root: normalizeStrataRoot(parentResolved)})
			case strings.HasPrefix(name, "python"):
				preserved := filepath.Join(parentResolved, baseName)
				inferred := inferStrataRoot(raw, sys)
				preferred := raw
				if inferred == "" {
					inferred = inferStrataRoot(preserved, sys)
					preferred = preserved
				}
				if inferred != "" {
					targets = append(targets, strataTarget{root: inferred, preferred: preferred})
				}
			}
		} else if isDir(raw) {
			dirResolved, ok := safeResolve(raw)
			if !ok {
				continue
			}
			if normDir := normalizeStrataRoot(dirResolved); isStrataRoot(normDir) {
				targets = append(targets, strataTarget{root: normDir})
			} else {
				for _, rawChild := range childDirs(ctx, dirResolved, "", true) {
					if ctxCancelled(ctx) {
						return nil
					}
					if child := normalizeStrataRoot(rawChild); isStrataRoot(child) {
						targets = append(targets, strataTarget{root: child})
					}
				}
			}
		}
	}
	if envRoot != "" {
		targets = append(targets, strataTarget{root: envRoot})
	}
	for _, scan := range []struct{ parent, prefix string }{
		{filepath.Join(cwd, "engines"), "strata"},
		{filepath.Join(home, ".inferyard", "engine"), "strata"},
		{filepath.Join(home, ".local", "share"), "strata"},
	} {
		if ctxCancelled(ctx) {
			return nil
		}
		for _, child := range childDirs(ctx, scan.parent, scan.prefix, true) {
			if ctxCancelled(ctx) {
				return nil
			}
			targets = append(targets, strataTarget{root: child})
		}
	}
	return targets
}
