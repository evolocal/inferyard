package platforms

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"inferyard/internal/engines"
	"inferyard/internal/evidence"
)

const (
	managedEngineReceiptName = ".inferyard-managed-engine.json"
	managedEngineDefinition  = "inferyard-managed-engine.v1"
	maxManagedReceiptBytes   = 1 << 20
)

var venvPackageByFamily = map[string]string{
	"mlx-lm": "mlx-lm",
	"vllm":   "vllm",
	"omlx":   "omlx",
}

func readJSONDictFile(path string, allowSymlink bool) map[string]any {
	if path == "" {
		return nil
	}
	if !allowSymlink && !isFileNoSymlink(path) {
		return nil
	}
	if allowSymlink && !isFileFollow(path) {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	doc, ok := decodeJSONObjectBytes(raw)
	if !ok {
		return nil
	}
	return doc
}

func readManagedEngineReceipt(installDir string) map[string]any {
	path := evidence.JoinRaw(installDir, managedEngineReceiptName)
	lstat, err := os.Lstat(path)
	if err != nil || lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() || lstat.Size() > maxManagedReceiptBytes {
		return nil
	}
	doc := readJSONDictFile(path, false)
	if len(doc) == 0 || doc["definition"] != managedEngineDefinition {
		return nil
	}
	if strings.TrimSpace(truthyStringField(doc["family"])) == "" ||
		strings.TrimSpace(truthyStringField(doc["install_mode"])) == "" {
		return nil
	}
	return doc
}

func readPyvenvCfg(cfgPath string, rejectDuplicates bool) map[string]string {
	if !isFileFollow(cfgPath) {
		return nil
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil || !utf8.Valid(raw) {
		return nil
	}
	text := strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\r", "\n")
	values := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		normKey := strings.ToLower(strings.TrimSpace(key))
		if _, exists := values[normKey]; exists {
			if rejectDuplicates {
				return nil
			}
			continue
		}
		values[normKey] = strings.TrimSpace(val)
	}
	return values
}

func allASCIIDigits(s string) bool {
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

func parsePy3Minor(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, ".")
	if len(parts) >= 2 && parts[0] == "3" && allASCIIDigits(parts[1]) {
		return "3." + parts[1]
	}
	return ""
}

func readVenvPythonMinor(venvDir string) string {
	if !isDirNoSymlink(venvDir) {
		return ""
	}
	cfgPath := evidence.JoinRaw(venvDir, "pyvenv.cfg")
	if isFileNoSymlink(cfgPath) {
		if cfg := readPyvenvCfg(cfgPath, false); cfg != nil {
			if ver := parsePy3Minor(cfg["version"]); ver != "" {
				return ver
			}
		}
	}
	libDir := evidence.JoinRaw(venvDir, "lib")
	if isDirFollow(libDir) {
		entries, err := os.ReadDir(libDir)
		if err == nil {
			for _, ent := range entries {
				name := ent.Name()
				if strings.HasPrefix(name, "python3.") {
					if ver := parsePy3Minor(strings.TrimPrefix(name, "python")); ver != "" {
						return ver
					}
				}
			}
		}
	}
	return ""
}

func findVenvDistInfos(venvDir, family string) []string {
	pkg := venvPackageByFamily[strings.ToLower(strings.TrimSpace(family))]
	if pkg == "" || !isDirNoSymlink(venvDir) {
		return nil
	}
	var siteCandidates []string
	winSite := filepath.Join(venvDir, "Lib", "site-packages")
	if isDirFollow(winSite) {
		siteCandidates = append(siteCandidates, winSite)
	}
	libDir := filepath.Join(venvDir, "lib")
	if isDirFollow(libDir) {
		if entries, err := os.ReadDir(libDir); err == nil {
			for _, ent := range entries {
				name := ent.Name()
				if !strings.HasPrefix(name, ".") && strings.HasPrefix(name, "python") {
					site := filepath.Join(libDir, name, "site-packages")
					if isDirFollow(site) {
						siteCandidates = append(siteCandidates, site)
					}
				}
			}
		}
	}
	prefixUnder := strings.ReplaceAll(pkg, "-", "_") + "-"
	prefixDash := pkg + "-"
	var found []string
	for _, site := range siteCandidates {
		entries, err := os.ReadDir(site)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".dist-info") {
				continue
			}
			lowStem := strings.ToLower(strings.TrimSuffix(name, ".dist-info"))
			if strings.HasPrefix(lowStem, prefixUnder) || strings.HasPrefix(lowStem, prefixDash) {
				found = append(found, filepath.Join(site, name))
			}
		}
	}
	return found
}

// parseDistMetadataVersion parses the RFC 822 Version header from dist-info METADATA / PKG-INFO,
// matching importlib.metadata.PathDistribution(dist_info).version.
func parseDistMetadataVersion(raw []byte) string {
	text := strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(text, "\n")
	var currentKey string
	var currentVal strings.Builder
	flush := func() (string, bool) {
		if strings.EqualFold(currentKey, "version") {
			if v := strings.TrimSpace(currentVal.String()); v != "" {
				return v, true
			}
		}
		return "", false
	}
	for _, line := range lines {
		if line == "" {
			break
		}
		if (line[0] == ' ' || line[0] == '\t') && currentKey != "" {
			currentVal.WriteByte('\n')
			currentVal.WriteString(line)
			continue
		}
		if v, ok := flush(); ok {
			return v
		}
		k, val, ok := strings.Cut(line, ":")
		if !ok {
			currentKey = ""
			currentVal.Reset()
			continue
		}
		currentKey = strings.TrimSpace(k)
		currentVal.Reset()
		currentVal.WriteString(strings.TrimSpace(val))
	}
	if v, ok := flush(); ok {
		return v
	}
	return ""
}

func readVenvPackageVersion(venvDir, family string) string {
	for _, distInfo := range findVenvDistInfos(venvDir, family) {
		for _, metaName := range []string{"METADATA", "PKG-INFO"} {
			metaPath := filepath.Join(distInfo, metaName)
			raw, err := os.ReadFile(metaPath)
			if err != nil || len(raw) == 0 {
				continue
			}
			if ver := parseDistMetadataVersion(raw); ver != "" {
				return ver
			}
			break
		}
	}
	return ""
}

func childDirsFollow(parent, prefix string) []string {
	if !isDirFollow(parent) {
		return nil
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil
	}
	var out []string
	for _, ent := range entries {
		name := ent.Name()
		if prefix != "" && !strings.HasPrefix(strings.ToLower(name), prefix) {
			continue
		}
		full := filepath.Join(parent, name)
		if isDirFollow(full) {
			out = append(out, full)
		}
	}
	sort.Strings(out)
	return out
}

func venvPythonDirName(venvDir string, cfg map[string]string) string {
	if cfg != nil {
		for _, key := range []string{"version", "version_info"} {
			parts := strings.Split(strings.TrimSpace(cfg[key]), ".")
			if len(parts) >= 2 && allASCIIDigits(parts[0]) && allASCIIDigits(parts[1]) {
				return "python" + parts[0] + "." + parts[1]
			}
		}
	}
	names := map[string]bool{}
	for _, lib := range []string{"lib", "lib64"} {
		for _, child := range childDirsFollow(filepath.Join(venvDir, lib), "python") {
			names[filepath.Base(child)] = true
		}
	}
	if len(names) == 1 {
		for name := range names {
			return name
		}
	}
	return ""
}

func envSiteDirs(envDir, pythonDirName string) []string {
	var found []string
	winSite := filepath.Join(envDir, "Lib", "site-packages")
	if isDirFollow(winSite) {
		found = append(found, winSite)
	}
	for _, lib := range []string{"lib", "lib64"} {
		for _, child := range childDirsFollow(filepath.Join(envDir, lib), "python") {
			if pythonDirName != "" && filepath.Base(child) != pythonDirName {
				continue
			}
			site := filepath.Join(child, "site-packages")
			if isDirFollow(site) {
				found = append(found, site)
			}
		}
	}
	sort.Strings(found)
	return found
}

func sitePackagesDirs(venvDir string) []string {
	found := envSiteDirs(venvDir, "")
	seen := make(map[string]bool, len(found))
	for _, s := range found {
		seen[s] = true
	}
	cfg := readPyvenvCfg(filepath.Join(venvDir, "pyvenv.cfg"), true)
	if cfg != nil && strings.EqualFold(cfg["include-system-site-packages"], "true") {
		if homeRaw := cfg["home"]; homeRaw != "" && filepath.IsAbs(homeRaw) {
			pyDirName := venvPythonDirName(venvDir, cfg)
			baseName := strings.ToLower(pathBaseName(homeRaw))
			roots := []string{homeRaw}
			if baseName == "bin" || baseName == "scripts" {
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

func hasVLLMPackageInSite(site string) bool {
	return isFileFollow(filepath.Join(site, "vllm", "entrypoints", "openai", "api_server.py")) ||
		isFileFollow(filepath.Join(site, "vllm", "entrypoints", "openai", "api_server", "__init__.py")) ||
		isFileFollow(filepath.Join(site, "vllm", "__init__.py"))
}

func envRootForPython(executable string) string {
	parent := filepath.Dir(executable)
	parentName := pathBaseName(parent)
	if parentName == "bin" || parentName == "Scripts" {
		return filepath.Dir(parent)
	}
	return parent
}

// vllmVenvSupportsMetal returns "metal", "cpu", or "" (unknown), matching detect.py:vllm_venv_supports_metal.
func vllmVenvSupportsMetal(executable string) string {
	sites := sitePackagesDirs(envRootForPython(executable))
	if len(sites) == 0 {
		return ""
	}
	for _, site := range sites {
		if isDirFollow(filepath.Join(site, "vllm_metal")) {
			return "metal"
		}
		if entries, err := os.ReadDir(site); err == nil {
			for _, ent := range entries {
				name := ent.Name()
				if !strings.HasPrefix(name, ".") && strings.HasPrefix(name, "vllm_metal-") && strings.HasSuffix(name, ".dist-info") {
					return "metal"
				}
			}
		}
	}
	for _, site := range sites {
		if hasVLLMPackageInSite(site) {
			return "cpu"
		}
	}
	return ""
}

func vllmInstallationBackend(instDir string, installationDoc map[string]any, family string) string {
	if family != "vllm" || PlatformName() != "Darwin" {
		return ""
	}
	rawExe, ok := installationDoc["executable"].(string)
	if !ok || strings.TrimSpace(rawExe) == "" {
		return ""
	}
	exePath := strings.TrimSpace(rawExe)
	if !filepath.IsAbs(exePath) {
		exePath = evidence.JoinRaw(instDir, exePath)
	}
	return vllmVenvSupportsMetal(exePath)
}

func venvDirFromInstallationJSON(instPath string) string {
	instDir := filepath.Dir(instPath)
	if nested := evidence.JoinRaw(instDir, "venv"); isDirNoSymlink(nested) {
		return nested
	}
	doc := readJSONDictFile(instPath, true)
	if len(doc) == 0 {
		return ""
	}
	exe, ok := doc["executable"].(string)
	exePath := strings.TrimSpace(exe)
	if !ok || exePath == "" {
		return ""
	}
	if !filepath.IsAbs(exePath) {
		exePath = evidence.JoinRaw(instDir, exePath)
	}
	if root := engines.VenvRootFromExecutable(exePath); root != "" {
		return root
	}
	if root := envRootForPython(exePath); isDirFollow(root) {
		return root
	}
	return ""
}

func resolveScannedMLXVenvDir(item map[string]any) string {
	for _, cand := range []string{strings.TrimSpace(asString(item["path"])), strings.TrimSpace(asString(item["receipt"]))} {
		if cand == "" {
			continue
		}
		if strings.EqualFold(filepath.Base(cand), "installation.json") {
			if root := venvDirFromInstallationJSON(cand); root != "" {
				return root
			}
		}
		if root := engines.VenvRootFromExecutable(cand); root != "" {
			return root
		}
	}
	return ""
}

func annotateScannedEnginePackages(details map[string]any) {
	for _, item := range asMapSlice(details["engines"]) {
		if !strings.EqualFold(strings.TrimSpace(asString(item["family"])), "mlx-lm") {
			continue
		}
		venvDir := resolveScannedMLXVenvDir(item)
		if venvDir == "" {
			continue
		}
		pkgs := map[string]string{}
		if ver := engines.VenvPackageVersion(venvDir, "mlx-vlm"); ver != "" {
			pkgs["mlx-vlm"] = ver
		}
		if ver := engines.VenvPackageVersion(venvDir, "tiktoken"); ver != "" {
			pkgs["tiktoken"] = ver
		}
		if len(pkgs) > 0 {
			item["packages"] = pkgs
		}
	}
}
