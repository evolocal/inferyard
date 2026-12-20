package provisioning

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func psPolystrataModelConfigs(root, dataDir string) []string {
	searchDirs := []string{root, filepath.Join(root, "install")}
	termDir := firstNonEmpty(config.VersionedTerminal(root), filepath.Join(root, "terminal"))
	if psIsDirPath(termDir) && !psIsLinkedPath(termDir) {
		searchDirs = append(searchDirs, termDir)
	}
	if dataDir != "" && psIsDirPath(dataDir) {
		searchDirs = append(searchDirs, dataDir)
		if sub := filepath.Join(dataDir, "models"); psIsDirPath(sub) {
			searchDirs = append(searchDirs, sub)
			if ents, err := os.ReadDir(sub); err == nil {
				for _, e := range ents {
					if e.IsDir() && e.Type()&os.ModeSymlink == 0 {
						searchDirs = append(searchDirs, filepath.Join(sub, e.Name()))
					}
				}
			}
		}
	}
	seen, out := map[string]bool{}, []string{}
	for _, dir := range searchDirs {
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			name := e.Name()
			if !strings.HasPrefix(name, "strata-") || !strings.HasSuffix(name, ".json") {
				continue
			}
			full := filepath.Join(dir, name)
			if !psIsRegularFilePath(full) {
				continue
			}
			if res, err := evidence.ResolvePathStrict(full); err == nil && !seen[res] {
				seen[res] = true
				out = append(out, res)
			}
		}
	}
	sort.Strings(out)
	return out
}

func psResolveQ4LiteRef(root, ref, system, backend string) string {
	role := ""
	switch ref {
	case "component:strata-q4-lite":
		role = "strata"
	case "component:strata-q4-lite/strata-q4-lite":
		role = "strata-q4-lite"
	default:
		return ""
	}
	if backend == "" {
		if system == "Darwin" {
			backend = "metal"
		} else {
			backend = "cuda"
		}
	}
	suffix := ""
	if system == "Windows" {
		suffix = ".exe"
	}
	for _, d := range config.Q4LiteEngineDirs(root, system) {
		base := filepath.Base(d)
		if backend != "" && !strings.HasSuffix(base, "-"+backend) && !strings.Contains(base, "-"+backend+"-") {
			continue
		}
		cand := filepath.Join(d, role+suffix)
		if !psIsLinkedPath(cand) {
			if info, err := os.Stat(cand); err == nil && psFileExecutable(info, system) {
				if res, rErr := evidence.ResolvePathStrict(cand); rErr == nil {
					return res
				}
			}
		}
	}
	return ""
}

func psValidModelConfigs(outDir, dataDir, system string) []string {
	type item struct {
		mtime int64
		path  string
	}
	var valid []item
	for _, rawPath := range psPolystrataModelConfigs(outDir, dataDir) {
		raw, err := os.ReadFile(rawPath)
		if err != nil {
			continue
		}
		val, err := canonicaljson.ParseStrict([]byte(strings.TrimPrefix(string(raw), "\xef\xbb\xbf")))
		if err != nil {
			continue
		}
		data, ok := val.(map[string]any)
		if !ok {
			continue
		}
		exeRaw, _ := data["exe"].(string)
		argsRaw, argsOK := data["args"].([]any)
		if strings.TrimSpace(exeRaw) == "" || !argsOK {
			continue
		}
		allStrings := true
		for _, a := range argsRaw {
			if _, ok := a.(string); !ok {
				allStrings = false
				break
			}
		}
		if !allStrings {
			continue
		}
		baseDir := outDir
		if cwd, ok := data["cwd"].(string); ok && strings.TrimSpace(cwd) != "" {
			if filepath.IsAbs(cwd) {
				baseDir = cwd
			} else {
				baseDir = filepath.Join(outDir, cwd)
			}
		}
		backend, _ := data["backend"].(string)
		var exePath string
		if strings.HasPrefix(exeRaw, "component:") {
			exePath = psResolveQ4LiteRef(outDir, exeRaw, system, strings.ToLower(strings.TrimSpace(backend)))
		} else if filepath.IsAbs(exeRaw) {
			exePath = exeRaw
		} else {
			exePath = filepath.Join(baseDir, exeRaw)
		}
		info, sErr := os.Stat(exePath)
		if exePath == "" || sErr != nil || !psFileExecutable(info, system) {
			continue
		}
		asset, _, _, _, iErr := config.InspectPolystrataPayload(data, []string{outDir, filepath.Dir(rawPath), dataDir}, true)
		if iErr != nil || asset == "" {
			continue
		}
		isPoly := data["engine"] == "strata-poly"
		if !isPoly {
			stem := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(exeRaw)), filepath.Ext(strings.TrimSpace(exeRaw))))
			isPoly = stem == "strata-poly" || stem == "strata-glm" || strings.Contains(strings.ToLower(filepath.ToSlash(exeRaw)), "engine-poly")
		}
		if isPoly && psIsRegularFilePath(asset) && strings.EqualFold(filepath.Ext(asset), ".gguf") {
			meta, mErr := config.ReadGGUFMetadata(asset)
			arch, _ := meta["general.architecture"].(string)
			if mErr != nil || !config.PolystrataSupportedGGUFArchs[arch] {
				continue
			}
		}
		var mt int64
		if fi, fErr := os.Stat(rawPath); fErr == nil {
			mt = fi.ModTime().UnixNano()
		}
		valid = append(valid, item{mtime: mt, path: rawPath})
	}
	sort.Slice(valid, func(i, j int) bool {
		if valid[i].mtime != valid[j].mtime {
			return valid[i].mtime > valid[j].mtime
		}
		return valid[i].path < valid[j].path
	})
	out := make([]string, len(valid))
	for i, v := range valid {
		out[i] = v.path
	}
	return out
}

func psPolystrataRuntimeRoots(root, exePath, _ string) []string {
	dirs := []string{
		filepath.Join(root, "serve"), filepath.Join(root, "terminal", "serve"),
		filepath.Join(root, "terminal", "tools"),
	}
	var venvCands []string
	if exePath != "" {
		venvCands = append(venvCands, filepath.Dir(filepath.Dir(exePath)))
	}
	venvCands = append(venvCands, filepath.Join(root, ".venv"), filepath.Join(root, "terminal", ".venv"))
	for _, vc := range venvCands {
		if psIsRegularFilePath(filepath.Join(vc, "pyvenv.cfg")) {
			dirs = append(dirs, vc)
			break
		}
	}
	for _, rel := range [][]string{{"terminal", "engine-poly"}, {"terminal", "engine"}, {"terminal", "engine-cuda12"}, {"engine", "build-metal"}, {"engine-poly"}, {"build-metal"}, {"engine", "build-vision"}, {"build-vision"}} {
		dirs = append(dirs, filepath.Join(append([]string{root}, rel...)...))
	}
	if !psIsRegularFilePath(filepath.Join(root, "engine", "CMakeLists.txt")) {
		dirs = append(dirs, filepath.Join(root, "engine"))
	}
	seen, out := map[string]bool{}, []string{}
	for _, d := range dirs {
		if !psIsDirPath(d) || psIsLinkedPath(d) || psIsLinkedPath(filepath.Dir(d)) {
			continue
		}
		if res, err := evidence.ResolvePathStrict(d); err == nil && !seen[res] {
			seen[res] = true
			out = append(out, res)
		}
	}
	if len(out) == 0 {
		if res, err := evidence.ResolvePathStrict(root); err == nil {
			out = append(out, res)
		}
	}
	sort.Strings(out)
	return out
}

func psBuildInstallation(family, executable, workingDir, dataDir, system string) (map[string]any, error) {
	cwdRes, err := evidence.ResolvePathStrict(workingDir)
	if err != nil || !psIsDirPath(cwdRes) {
		return nil, &evidence.PreflightError{Code: "local_engine_cwd_invalid"}
	}
	roots := psPolystrataRuntimeRoots(cwdRes, executable, system)
	return managedBuildInstallationDecl(family, executable, workingDir, dataDir, roots)
}
