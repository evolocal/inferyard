package preparation

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const maxBuildJSONBytes = 64 * 1024

var (
	polystrataBuildJSONNames = []string{"BUILD.json", "BUILD-poly.json", "BUILD-q36.json"}
	polystrataEngineRelDirs  = [][]string{
		{"terminal", "engine-poly"},
		{"terminal", "engine"},
		{"terminal", "engine-cuda12"},
		{"engine", "build-metal"},
		{"engine-poly"},
		{"build-metal"},
	}
	q4LiteRoles = map[string]string{
		"component:strata-q4-lite":                "strata",
		"component:strata-q4-lite/strata-q4-lite": "strata_q4",
	}
)

func discoverVenvCUDALibDirs(installation map[string]any, instRoot, system string) []string {
	var venvCands []string
	if exeRaw := strings.TrimSpace(strVal(installation["executable"])); exeRaw != "" {
		exeParent, _ := splitRawParentBase(exeRaw)
		venvParent, exeParentName := splitRawParentBase(exeParent)
		if isRegularFile(evidence.JoinRaw(venvParent, "pyvenv.cfg")) ||
			strings.EqualFold(exeParentName, "scripts") || strings.EqualFold(exeParentName, "bin") {
			venvCands = append(venvCands, venvParent)
		}
	}
	venvCands = append(venvCands, filepath.Join(instRoot, ".venv"), filepath.Join(instRoot, "terminal", ".venv"))

	seenVenvs := map[string]bool{}
	seenOut := map[string]bool{}
	var found []string
	for _, venvDir := range venvCands {
		if !isRealDir(venvDir) {
			continue
		}
		venvReal, err := evidence.ResolvePathStrict(venvDir)
		if err != nil || seenVenvs[venvReal] {
			continue
		}
		seenVenvs[venvReal] = true
		for _, nvidiaDir := range venvNvidiaRoots(venvReal, system) {
			collectNvidiaLibDirs(nvidiaDir, system, seenOut, &found)
		}
	}
	return found
}

func venvNvidiaRoots(venvReal, system string) []string {
	if system == "Windows" {
		return []string{filepath.Join(venvReal, "Lib", "site-packages", "nvidia")}
	}
	libDir := filepath.Join(venvReal, "lib")
	if !isRealDir(libDir) {
		return nil
	}
	entries, err := os.ReadDir(libDir)
	if err != nil {
		return nil
	}
	var roots []string
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), "python") {
			p := filepath.Join(libDir, ent.Name())
			if isRealDir(p) {
				roots = append(roots, filepath.Join(p, "site-packages", "nvidia"))
			}
		}
	}
	sort.Strings(roots)
	return roots
}

func collectNvidiaLibDirs(nvidiaDir, system string, seen map[string]bool, found *[]string) {
	if !isRealDir(nvidiaDir) {
		return
	}
	pkgEntries, err := os.ReadDir(nvidiaDir)
	if err != nil {
		return
	}
	sort.Slice(pkgEntries, func(i, j int) bool { return pkgEntries[i].Name() < pkgEntries[j].Name() })
	for _, pkgEnt := range pkgEntries {
		pkgDir := filepath.Join(nvidiaDir, pkgEnt.Name())
		if !isRealDir(pkgDir) {
			continue
		}
		libSubs := []string{filepath.Join(pkgDir, "lib")}
		if system == "Windows" {
			libSubs = []string{filepath.Join(pkgDir, "bin", "x86_64"), filepath.Join(pkgDir, "bin")}
		}
		for _, libSub := range libSubs {
			if !isRealDir(libSub) || !dirHasSharedLib(libSub, system) {
				continue
			}
			if res, rErr := evidence.ResolvePathStrict(libSub); rErr == nil && !seen[res] {
				seen[res] = true
				*found = append(*found, res)
			}
		}
	}
}

func dirHasSharedLib(dir, system string) bool {
	files, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, f := range files {
		fp := filepath.Join(dir, f.Name())
		if !isRegularFile(fp) || isSymlinkPath(fp) {
			continue
		}
		if system == "Windows" {
			if strings.EqualFold(filepath.Ext(f.Name()), ".dll") {
				return true
			}
		} else if filepath.Ext(f.Name()) == ".so" || strings.Contains(f.Name(), ".so.") {
			return true
		}
	}
	return false
}

func discoverPolystrataLibDirs(installation map[string]any, targetExe, system, backend string) []string {
	var result []string
	seen := map[string]bool{}
	metaKeys := []string{"lib_dirs"}
	if backend == "" || backend == "cuda" {
		metaKeys = []string{"lib_dirs", "cuda_dirs"}
	}
	exeDir, _ := splitRawParentBase(targetExe)
	for _, fname := range polystrataBuildJSONNames {
		buildJSON := evidence.JoinRaw(exeDir, fname)
		if isRegularFile(buildJSON) && !isSymlinkPath(buildJSON) {
			if raw, err := os.ReadFile(buildJSON); err == nil && utf8.Valid(raw) {
				var meta map[string]any
				if json.Unmarshal(raw, &meta) == nil && meta != nil {
					for _, key := range metaKeys {
						if items, ok := meta[key].([]any); ok {
							for _, item := range items {
								if rel, ok := item.(string); ok && strings.TrimSpace(rel) != "" {
									cand := evidence.JoinRaw(exeDir, strings.TrimSpace(rel))
									if isRealDir(cand) {
										if res, rErr := evidence.ResolvePathStrict(cand); rErr == nil && !seen[res] {
											seen[res] = true
											result = append(result, res)
										}
									}
								}
							}
						}
					}
				}
			}
			break
		}
	}
	if (system == "Windows" || system == "Linux") && (backend == "" || backend == "cuda") {
		for _, libDir := range discoverVenvCUDALibDirs(installation, strVal(installation["working_directory"]), system) {
			if !seen[libDir] {
				seen[libDir] = true
				result = append(result, libDir)
			}
		}
	}
	return result
}

func readBuildJSON(root, engineDir, system string) map[string]any {
	var searchDirs []string
	if engineDir != "" {
		searchDirs = append(searchDirs, engineDir)
	}
	if q4Dirs := config.Q4LiteEngineDirs(root, system); len(q4Dirs) > 0 {
		searchDirs = append(searchDirs, q4Dirs[0])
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
			if json.Unmarshal(raw, &data) == nil && data != nil {
				return data
			}
		}
	}
	return nil
}

func readBuildBackend(root, engineDir, system string) string {
	data := readBuildJSON(root, engineDir, system)
	if data == nil {
		return ""
	}
	raw, ok := data["backend"].(string)
	if !ok {
		return ""
	}
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "rocm" {
		return "hip"
	}
	switch norm {
	case "metal", "cuda", "hip", "cpu":
		return norm
	default:
		return ""
	}
}

func resolveQ4LiteReference(root, reference, system, backend string) string {
	role, ok := q4LiteRoles[reference]
	if !ok {
		return ""
	}
	if backend == "" {
		if system == "Darwin" {
			backend = "metal"
		} else {
			backend = "cuda"
		}
	}
	cands := config.Q4LiteEngineDirs(root, system)
	var filtered []string
	for _, p := range cands {
		name := filepath.Base(p)
		if strings.HasSuffix(name, "-"+backend) || strings.Contains(name, "-"+backend+"-") {
			filtered = append(filtered, p)
		}
	}
	if len(filtered) == 0 {
		return ""
	}
	dir := filtered[0]
	suffix := ""
	if system == "Windows" {
		suffix = ".exe"
	}
	binName := "strata"
	if role == "strata_q4" {
		binName = "strata-q4-lite"
	}
	cand := filepath.Join(dir, binName+suffix)
	if isSymlinkPath(cand) || !isUsableBinary(cand, system) {
		return ""
	}
	res, err := evidence.ResolvePathStrict(cand)
	if err != nil {
		return ""
	}
	return res
}

func selectPolystrataBackend(
	installation map[string]any, system, engineDir, explicitBackend string,
	gpuProbe func(ctx context.Context, system string) map[string]any,
) string {
	if system == "Darwin" {
		return "metal"
	}
	if explicitBackend == "cuda" || explicitBackend == "hip" || explicitBackend == "cpu" {
		return explicitBackend
	}
	root := strVal(installation["working_directory"])
	if engineDir == "" {
		var chosen string
		if strVal(installation["family"]) == "strata" {
			bins := config.FindStrataEngineBinaries(root, system, "")
			chosen = bins["strata"]
			if chosen == "" {
				chosen = bins["strata_q4"]
			}
		} else {
			bins := config.FindPolystrataOnlyEngineBinaries(root, system, "")
			chosen = bins["poly"]
			if chosen == "" {
				chosen = bins["strata"]
			}
		}
		if chosen != "" {
			engineDir, _ = splitRawParentBase(chosen)
		}
	}
	if declared := readBuildBackend(root, engineDir, system); declared == "cuda" || declared == "hip" || declared == "cpu" {
		return declared
	}
	probe := gpuProbe
	if probe == nil {
		probe = platforms.DetectGPUs
	}
	gpu := probe(context.Background(), system)
	if strVal(gpu["status"]) == "observed" {
		hasNVIDIA, hasAMD := false, false
		var devs []map[string]any
		switch x := gpu["devices"].(type) {
		case []map[string]any:
			devs = x
		case []any:
			for _, item := range x {
				if m, ok := item.(map[string]any); ok {
					devs = append(devs, m)
				}
			}
		}
		for _, d := range devs {
			switch strings.ToLower(strVal(d["vendor"])) {
			case "nvidia":
				hasNVIDIA = true
			case "amd":
				hasAMD = true
			}
		}
		if hasNVIDIA {
			return "cuda"
		}
		if hasAMD {
			return "hip"
		}
	}
	return "cpu"
}
