package engines

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/fileio"
)

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func venvPythonDirName(venvDir string, cfg map[string]string) string {
	if cfg != nil {
		for _, key := range []string{"version", "version_info"} {
			parts := strings.Split(strings.TrimSpace(cfg[key]), ".")
			if len(parts) >= 2 && isAllDigits(parts[0]) && isAllDigits(parts[1]) {
				return "python" + parts[0] + "." + parts[1]
			}
		}
	}
	names := map[string]bool{}
	for _, lib := range []string{"lib", "lib64"} {
		for _, c := range childDirs(nil, filepath.Join(venvDir, lib), "python", true) {
			names[filepath.Base(c)] = true
		}
	}
	if len(names) == 1 {
		for n := range names {
			return n
		}
	}
	return ""
}

func envSiteDirs(envDir, pythonDirName string) []string {
	var found []string
	if winSite := filepath.Join(envDir, "Lib", "site-packages"); fileio.IsDir(winSite) {
		found = append(found, winSite)
	}
	for _, lib := range []string{"lib", "lib64"} {
		for _, child := range childDirs(nil, filepath.Join(envDir, lib), "python", true) {
			if pythonDirName != "" && filepath.Base(child) != pythonDirName {
				continue
			}
			if site := filepath.Join(child, "site-packages"); fileio.IsDir(site) {
				found = append(found, site)
			}
		}
	}
	sort.Slice(found, func(i, j int) bool {
		pa := strings.Split(filepath.ToSlash(filepath.Clean(found[i])), "/")
		pb := strings.Split(filepath.ToSlash(filepath.Clean(found[j])), "/")
		for k := 0; k < len(pa) && k < len(pb); k++ {
			if pa[k] != pb[k] {
				return pa[k] < pb[k]
			}
		}
		return len(pa) < len(pb)
	})
	return found
}

func sitePackagesDirs(venvDir string) []string {
	found := envSiteDirs(venvDir, "")
	seen := make(map[string]bool, len(found))
	for _, p := range found {
		seen[p] = true
	}
	cfg := readPyvenvCfg(filepath.Join(venvDir, "pyvenv.cfg"), true)
	if cfg != nil && strings.EqualFold(cfg["include-system-site-packages"], "true") {
		if homeRaw := cfg["home"]; homeRaw != "" && filepath.IsAbs(homeRaw) {
			pyDirName := venvPythonDirName(venvDir, cfg)
			base := strings.ToLower(filepath.Base(homeRaw))
			roots := []string{homeRaw}
			if base == "bin" || base == "scripts" {
				roots = []string{filepath.Dir(homeRaw), homeRaw}
			}
			for _, baseRoot := range roots {
				for _, extra := range envSiteDirs(baseRoot, pyDirName) {
					if !seen[extra] {
						seen[extra] = true
						found = append(found, extra)
					}
				}
			}
		}
	}
	return found
}

func hasPackageInSite(site, family string) bool {
	det, ok := engine.DetectionOf(family)
	if !ok {
		return false
	}
	for _, marker := range det.PythonSiteMarkers {
		if strings.HasSuffix(marker, ".py") {
			if fileio.IsRegularFile(filepath.Join(site, filepath.FromSlash(marker))) {
				return true
			}
			stem := strings.TrimSuffix(marker, ".py")
			if fileio.IsRegularFile(filepath.Join(site, filepath.FromSlash(stem), "__init__.py")) {
				return true
			}
			if top, _, hasSlash := strings.Cut(marker, "/"); hasSlash && top != "" {
				if fileio.IsRegularFile(filepath.Join(site, top, "__init__.py")) {
					return true
				}
			}
		} else {
			if fileio.IsRegularFile(filepath.Join(site, filepath.FromSlash(marker), "__init__.py")) ||
				fileio.IsRegularFile(filepath.Join(site, filepath.FromSlash(marker)+".py")) {
				return true
			}
		}
	}
	return false
}

func isPythonEnvDir(dir string) bool {
	if fileio.IsRegularFile(filepath.Join(dir, "pyvenv.cfg")) || fileio.IsDir(filepath.Join(dir, "conda-meta")) {
		return true
	}
	hasPy := fileio.IsRegularFile(filepath.Join(dir, "bin", "python")) ||
		fileio.IsRegularFile(filepath.Join(dir, "Scripts", "python.exe"))
	return hasPy && len(sitePackagesDirs(dir)) > 0
}

func envRootForPython(p string) string {
	parent := filepath.Dir(p)
	if base := filepath.Base(parent); base == "bin" || base == "Scripts" {
		return filepath.Dir(parent)
	}
	return parent
}

func managedVenvDeclaredFamily(venvDir string) string {
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(venvDir), ".inferyard-managed-engine.json"))
	if err != nil {
		return ""
	}
	var meta struct {
		Definition string `json:"definition"`
		Family     string `json:"family"`
	}
	if json.Unmarshal(raw, &meta) != nil || meta.Definition != "inferyard-managed-engine.v1" {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(meta.Family))
}

func probePythonVenv(venvDir, preferred, system string, seen map[dedupeKey]bool, out *[]DetectedEngine) {
	resolved, ok := safeResolve(venvDir)
	if !ok || !fileio.IsDir(resolved) {
		return
	}
	pythonExec := pickVenvPython(resolved, preferred, system, true, false)
	if pythonExec == "" {
		return
	}
	sites := sitePackagesDirs(resolved)
	if len(sites) == 0 {
		return
	}
	declaredFamily := managedVenvDeclaredFamily(resolved)
	for _, family := range engine.IDsByStrategy(engine.UpdateStrategyManagedVenv) {
		if declaredFamily != "" && family != declaredFamily {
			continue
		}
		hasPkg := false
		for _, site := range sites {
			if hasPackageInSite(site, family) {
				hasPkg = true
				break
			}
		}
		key := dedupeKey{family: family, target: resolved}
		if !hasPkg || seen[key] {
			continue
		}
		seen[key] = true
		*out = append(*out, DetectedEngine{
			Family:           family,
			Executable:       pythonExec,
			WorkingDirectory: resolved,
			RuntimeRoots:     []string{resolved},
			Label:            fmt.Sprintf("%s · %s (%s)", family, filepath.Base(resolved), resolved),
		})
	}
}

func shebangVenvTarget(scriptPath string) (string, string, bool) {
	if !fileio.IsRegularFile(scriptPath) {
		return "", "", false
	}
	f, err := os.Open(scriptPath)
	if err != nil {
		return "", "", false
	}
	defer f.Close()
	line, err := bufio.NewReaderSize(f, 256).ReadSlice('\n')
	if err != nil && !errors.Is(err, bufio.ErrBufferFull) && len(line) == 0 {
		return "", "", false
	}
	if len(line) > 256 {
		line = line[:256]
	}
	if len(line) < 2 || line[0] != '#' || line[1] != '!' {
		return "", "", false
	}
	fields := strings.Fields(strings.ToValidUTF8(string(line[2:]), ""))
	if len(fields) == 0 {
		return "", "", false
	}
	interp := filepath.Clean(fields[0])
	if !filepath.IsAbs(interp) {
		return "", "", false
	}
	for _, cand := range []string{filepath.Dir(filepath.Dir(interp)), filepath.Dir(interp)} {
		if isPythonEnvDir(cand) {
			return cand, interp, true
		}
	}
	return "", "", false
}

func collectExtraTargets(ctx context.Context, extraPaths []string) (standaloneByFamily map[string][]string, venvTargets []venvTarget) {
	standaloneByFamily = map[string][]string{}
	for _, raw := range extraPaths {
		if ctxCancelled(ctx) {
			return nil, nil
		}
		if raw == "" {
			continue
		}
		if fileio.IsRegularFile(raw) {
			collectExtraFile(raw, standaloneByFamily, &venvTargets)
		} else if fileio.IsDir(raw) {
			if dirResolved, ok := safeResolve(raw); ok {
				collectExtraDir(ctx, dirResolved, standaloneByFamily, &venvTargets)
			}
		}
	}
	return standaloneByFamily, venvTargets
}

func isBundledInternalEngineHelper(parentResolved string) bool {
	return strings.EqualFold(filepath.Base(parentResolved), "engine") &&
		fileio.IsRegularFile(filepath.Join(filepath.Dir(parentResolved), "install", "launcher.py"))
}

func collectExtraFile(raw string, standaloneByFamily map[string][]string, venvTargets *[]venvTarget) {
	parentRaw, baseName := splitParentBaseRaw(raw)
	if baseName == "" || baseName == "." || baseName == ".." {
		return
	}
	name := strings.ToLower(baseName)
	parentResolved, hasParent := safeResolve(parentRaw)
	targetPath := raw
	if hasParent {
		targetPath = filepath.Join(parentResolved, baseName)
	}
	fam, ok := engine.InferFamilyFromBinary(name)
	caps, _ := engine.CapabilitiesOf(fam)
	upd, _ := engine.UpdateSpecOf(fam)
	if ok && hasParent && isBundledInternalEngineHelper(parentResolved) {
		return
	}
	switch {
	case ok && upd.Strategy == engine.UpdateStrategyDirectBinary:
		standaloneByFamily[fam] = append(standaloneByFamily[fam], targetPath)
	case ok && caps.DirectoryModel && hasStandardStandalonePaths(fam):
		standaloneByFamily[fam] = append(standaloneByFamily[fam], targetPath)
	default:
		if !hasParent {
			return
		}
		switch {
		case isPythonBinaryName(name):
			*venvTargets = append(*venvTargets, venvTarget{dir: envRootForPython(targetPath), preferred: targetPath})
		case isPythonEnvDir(filepath.Dir(parentResolved)):
			*venvTargets = append(*venvTargets, venvTarget{dir: filepath.Dir(parentResolved)})
		case isPythonEnvDir(parentResolved):
			*venvTargets = append(*venvTargets, venvTarget{dir: parentResolved})
		}
	}
}

func collectExtraDir(ctx context.Context, p string, standaloneByFamily map[string][]string, venvTargets *[]venvTarget) {
	if ctxCancelled(ctx) {
		return
	}
	if isPythonEnvDir(p) {
		*venvTargets = append(*venvTargets, venvTarget{dir: p})
		return
	}
	if !collectExtraDirStandalone(ctx, p, standaloneByFamily) {
		return
	}
	for _, pyCand := range []string{
		filepath.Join(p, "python"),
		filepath.Join(p, "bin", "python"),
		filepath.Join(p, "Scripts", "python.exe"),
		filepath.Join(p, "python.exe"),
	} {
		if fileio.IsRegularFile(pyCand) {
			if envRoot := envRootForPython(pyCand); isPythonEnvDir(envRoot) {
				*venvTargets = append(*venvTargets, venvTarget{dir: envRoot, preferred: pyCand})
			}
		}
	}
	for _, child := range childDirs(ctx, p, "", true) {
		if isPythonEnvDir(child) {
			*venvTargets = append(*venvTargets, venvTarget{dir: child})
		}
	}
}

func collectExtraDirStandalone(ctx context.Context, p string, standaloneByFamily map[string][]string) bool {
	for _, drv := range engine.All() {
		fam := drv.ID()
		upd, _ := engine.UpdateSpecOf(fam)
		caps := drv.Capabilities()
		if upd.Strategy != engine.UpdateStrategyDirectBinary && !(caps.DirectoryModel && hasStandardStandalonePaths(fam)) {
			continue
		}
		det, ok := engine.DetectionOf(fam)
		if !ok {
			continue
		}
		for _, binName := range det.ServeBinaryNames {
			if ctxCancelled(ctx) {
				return false
			}
			for _, cand := range []string{filepath.Join(p, binName), filepath.Join(p, "bin", binName)} {
				if fileio.IsRegularFile(cand) {
					standaloneByFamily[fam] = append(standaloneByFamily[fam], cand)
				}
			}
		}
		if det.MacAppBundleRelPath != "" {
			if appCLI := filepath.Join(p, filepath.FromSlash(det.MacAppBundleRelPath)); fileio.IsRegularFile(appCLI) {
				standaloneByFamily[fam] = append(standaloneByFamily[fam], appCLI)
			}
		}
	}
	return !ctxCancelled(ctx)
}

func omlxScriptVenv(p, resolved string) (venvTarget, bool) {
	for _, cand := range []string{p, resolved} {
		grandParent := filepath.Dir(filepath.Dir(cand))
		if fileio.IsRegularFile(filepath.Join(grandParent, "pyvenv.cfg")) {
			return venvTarget{dir: grandParent}, true
		}
	}
	for _, cand := range []string{p, resolved} {
		if dir, interp, ok := shebangVenvTarget(cand); ok {
			return venvTarget{dir: dir, preferred: interp}, true
		}
	}
	return venvTarget{}, false
}

func collectWhichVenvTargets(ctx context.Context, env detectEnv) []venvTarget {
	var targets []venvTarget
	for _, fam := range engine.IDsByStrategy(engine.UpdateStrategyManagedVenv) {
		if ctxCancelled(ctx) {
			return nil
		}
		proto, ok := engine.ProtocolOf(fam)
		if !ok || proto.ServeBinaryHint == "" {
			continue
		}
		cmdPath := env.lookPath(proto.ServeBinaryHint)
		if cmdPath == "" {
			continue
		}
		grandParent := filepath.Dir(filepath.Dir(cmdPath))
		if fileio.IsRegularFile(filepath.Join(grandParent, "pyvenv.cfg")) {
			targets = append(targets, venvTarget{dir: grandParent})
		} else if dir, interp, ok := shebangVenvTarget(cmdPath); ok {
			targets = append(targets, venvTarget{dir: dir, preferred: interp})
		}
	}
	return targets
}
