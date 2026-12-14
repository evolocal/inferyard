package engines

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// MinMLXVLMVersion is the minimum mlx-vlm version verified for Qwen4 MLX
// (qwen4_moe) model loading and serving inside the managed mlx-lm venv.
const MinMLXVLMVersion = "0.8.4"

// mlxLMModelRemapping mirrors mlx_lm.utils.MODEL_REMAPPING so filesystem-level
// model_type lookup matches mlx_lm's actual loader without spawning Python.
var mlxLMModelRemapping = map[string]string{
	"mistral":           "llama",
	"llava":             "mistral3",
	"phi-msft":          "phixtral",
	"falcon_mamba":      "mamba",
	"joyai_llm_flash":   "deepseek_v3",
	"kimi_k2":           "deepseek_v3",
	"qwen2_5_vl":        "qwen2_vl",
	"minimax_m2":        "minimax",
	"iquestcoder":       "llama",
	"xverse":            "llama",
	"gemma4_unified":    "gemma4",
	"deepseek_v41_text": "deepseek_v41",
}

// MLXStandaloneServerPlan describes which Python module should serve a
// directory model under the mlx-lm family in standalone mode.
type MLXStandaloneServerPlan struct {
	Module        string // "mlx_lm.server", "mlx_vlm.server", or "" when mlx-vlm is missing
	ModelType     string
	NeedsVLM      bool
	HasVLM        bool
	VLMVersion    string
	NeedsTiktoken bool
	HasTiktoken   bool
	HasVenv       bool
}

// VenvRootFromExecutable resolves a Python virtual environment root from a
// python executable path, an installation.json / installation directory, or
// the venv directory itself.
func VenvRootFromExecutable(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	clean := filepath.Clean(trimmed)
	if isPythonEnvDir(clean) {
		return clean
	}
	if nested := filepath.Join(clean, "venv"); isPythonEnvDir(nested) {
		return nested
	}
	if envRoot := envRootForPython(clean); envRoot != "" && isPythonEnvDir(envRoot) {
		return envRoot
	}
	parent := filepath.Dir(clean)
	if isPythonEnvDir(parent) {
		return parent
	}
	if nested := filepath.Join(parent, "venv"); isPythonEnvDir(nested) {
		return nested
	}
	return ""
}

// VenvPackageVersion inspects site-packages under venvDir and returns the
// highest installed version of pkgName (normalizing "-" and "_").
func VenvPackageVersion(venvDir, pkgName string) string {
	if strings.TrimSpace(venvDir) == "" || strings.TrimSpace(pkgName) == "" {
		return ""
	}
	target := normalizePythonDistName(pkgName)
	best := ""
	for _, site := range sitePackagesDirs(venvDir) {
		entries, err := os.ReadDir(site)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasSuffix(entry.Name(), ".dist-info") {
				continue
			}
			distBase := strings.TrimSuffix(entry.Name(), ".dist-info")
			ver := matchDistInfoVersion(filepath.Join(site, entry.Name()), distBase, target)
			if ver != "" && (best == "" || CompareSimpleSemver(ver, best) > 0) {
				best = ver
			}
		}
	}
	return best
}

// HasVenvPackage reports whether pkgName is importable or has dist-info in venvDir.
func HasVenvPackage(venvDir, pkgName string) bool {
	if VenvPackageVersion(venvDir, pkgName) != "" {
		return true
	}
	mod := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(pkgName)), "-", "_")
	if mod == "" || strings.TrimSpace(venvDir) == "" {
		return false
	}
	for _, site := range sitePackagesDirs(venvDir) {
		if isRegularFile(filepath.Join(site, mod, "__init__.py")) || isRegularFile(filepath.Join(site, mod+".py")) {
			return true
		}
	}
	return false
}

// MLXVLMVersionSatisfied reports whether ver meets MinMLXVLMVersion (0.8.4).
func MLXVLMVersionSatisfied(ver string) bool {
	if strings.TrimSpace(ver) == "" {
		return false
	}
	return CompareSimpleSemver(ver, MinMLXVLMVersion) >= 0
}

// CompareSimpleSemver compares numeric dot-separated version segments (e.g.
// "0.8.4" vs "0.10.0"). Returns -1, 0, or 1.
func CompareSimpleSemver(a, b string) int {
	pa := parseNumericVersionParts(a)
	pb := parseNumericVersionParts(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var va, vb int
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}
	return 0
}

// ModelNeedsMLXVLMByMeta reports whether a directory/MLX model identified by
// catalog ID, display name, or config architecture is known to require mlx-vlm
// (currently the Qwen4 MLX family, e.g. qwen4_moe / qwen4 / qwen4_exp).
func ModelNeedsMLXVLMByMeta(modelID, name, arch string) bool {
	for _, raw := range []string{arch, modelID, name} {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, "qwen4") || strings.Contains(s, "qwen4") || strings.Contains(s, "qwen-4") ||
			strings.HasPrefix(s, "inkling2") || strings.Contains(s, "inkling2") || strings.Contains(s, "inkling-2") {
			return true
		}
	}
	return false
}

// ReadDirectoryModelType reads model_type (falling back to text_config.model_type)
// and architectures from <modelDir>/config.json.
func ReadDirectoryModelType(modelDir string) (modelType string, architectures []string, ok bool) {
	if strings.TrimSpace(modelDir) == "" {
		return "", nil, false
	}
	f, err := os.Open(filepath.Join(modelDir, "config.json"))
	if err != nil {
		return "", nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 2<<20))
	if err != nil {
		return "", nil, false
	}
	var cfg struct {
		ModelType     string   `json:"model_type"`
		Architectures []string `json:"architectures"`
		TextConfig    *struct {
			ModelType string `json:"model_type"`
		} `json:"text_config"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return "", nil, false
	}
	mt := strings.TrimSpace(cfg.ModelType)
	if mt == "" && cfg.TextConfig != nil {
		mt = strings.TrimSpace(cfg.TextConfig.ModelType)
	}
	if mt == "" {
		return "", cfg.Architectures, false
	}
	return mt, cfg.Architectures, true
}

type mlxSiteCapabilities struct {
	hasMLXLMModelsDir bool
	mlxLMSupports     bool
	mlxVLMInstalled   bool
	mlxVLMSupports    bool
}

func siteSupportsMLXLMModel(site, remapped string) (hasModelsDir, supports bool) {
	lmModelsDir := filepath.Join(site, "mlx_lm", "models")
	if !isDir(lmModelsDir) {
		return false, false
	}
	return true, isRegularFile(filepath.Join(lmModelsDir, remapped+".py")) ||
		isDir(filepath.Join(lmModelsDir, remapped))
}

func siteHasMLXVLM(site string) bool {
	return isRegularFile(filepath.Join(site, "mlx_vlm", "__init__.py")) ||
		isRegularFile(filepath.Join(site, "mlx_vlm", "server", "__init__.py"))
}

func siteSupportsMLXVLMModel(site, lowerModelType string) bool {
	vlmModelsDir := filepath.Join(site, "mlx_vlm", "models")
	if !isDir(vlmModelsDir) {
		return false
	}
	return isDir(filepath.Join(vlmModelsDir, lowerModelType)) ||
		isRegularFile(filepath.Join(vlmModelsDir, lowerModelType+".py"))
}

func inspectMLXSiteCapabilities(sites []string, modelType, remapped string) mlxSiteCapabilities {
	lower := strings.ToLower(modelType)
	var caps mlxSiteCapabilities
	for _, site := range sites {
		hasDir, supportsLM := siteSupportsMLXLMModel(site, remapped)
		caps.hasMLXLMModelsDir = caps.hasMLXLMModelsDir || hasDir
		caps.mlxLMSupports = caps.mlxLMSupports || supportsLM
		caps.mlxVLMInstalled = caps.mlxVLMInstalled || siteHasMLXVLM(site)
		caps.mlxVLMSupports = caps.mlxVLMSupports || siteSupportsMLXVLMModel(site, lower)
	}
	return caps
}

func hasSatisfiedMLXVLM(caps mlxSiteCapabilities, vlmVersion string, requireMinVersion bool) bool {
	if caps.mlxVLMSupports || MLXVLMVersionSatisfied(vlmVersion) {
		return true
	}
	if !caps.mlxVLMInstalled {
		return false
	}
	return !requireMinVersion || vlmVersion == ""
}

func applyMLXVLMPlan(plan *MLXStandaloneServerPlan, hasVLM bool) {
	plan.NeedsVLM = true
	plan.HasVLM = hasVLM
	if hasVLM {
		plan.Module = "mlx_vlm.server"
	} else {
		plan.Module = ""
	}
}

// ModelNeedsTiktoken reports whether a directory model contains tiktoken
// tokenizer artifacts or custom tokenizer code importing tiktoken.
func ModelNeedsTiktoken(modelDir string) bool {
	if strings.TrimSpace(modelDir) == "" {
		return false
	}
	entries, err := os.ReadDir(modelDir)
	if err != nil {
		return false
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		lower := strings.ToLower(ent.Name())
		if lower == "tiktoken.model" || strings.HasSuffix(lower, ".tiktoken") {
			return true
		}
		if strings.HasPrefix(lower, "tokenization_") && strings.HasSuffix(lower, ".py") {
			if fileContainsTiktokenImport(filepath.Join(modelDir, ent.Name())) {
				return true
			}
		}
	}
	return false
}

func fileContainsTiktokenImport(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return false
	}
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "import tiktoken") || strings.HasPrefix(line, "from tiktoken") {
			return true
		}
	}
	return false
}

// ResolveMLXStandaloneServer decides whether a standalone mlx-lm service for
// modelDir should launch mlx_lm.server or mlx_vlm.server based on config.json
// and the actual packages installed in the target venv.
func ResolveMLXStandaloneServer(modelDir, execPath string, runtimeRoots ...string) MLXStandaloneServerPlan {
	plan := MLXStandaloneServerPlan{
		Module:        "mlx_lm.server",
		NeedsTiktoken: ModelNeedsTiktoken(modelDir),
	}
	var venvDir string
	var sites []string
	if dir := resolveVenvDir(execPath, runtimeRoots); dir != "" {
		venvDir = dir
		sites = sitePackagesDirs(venvDir)
		plan.HasVenv = len(sites) > 0
		if plan.HasVenv {
			plan.VLMVersion = VenvPackageVersion(venvDir, "mlx-vlm")
			plan.HasTiktoken = HasVenvPackage(venvDir, "tiktoken")
		}
	}
	modelType, architectures, ok := ReadDirectoryModelType(modelDir)
	if !ok {
		return plan
	}
	plan.ModelType = modelType

	caps := inspectMLXSiteCapabilities(sites, modelType, remapMLXLMModelType(modelType, architectures))
	if caps.mlxLMSupports {
		return plan
	}
	if caps.hasMLXLMModelsDir {
		applyMLXVLMPlan(&plan, hasSatisfiedMLXVLM(caps, plan.VLMVersion, true))
		return plan
	}
	if ModelNeedsMLXVLMByMeta("", filepath.Base(modelDir), modelType) {
		hasVLM := !plan.HasVenv || hasSatisfiedMLXVLM(caps, plan.VLMVersion, false)
		applyMLXVLMPlan(&plan, hasVLM)
	}
	return plan
}

// ResolveVenvDir resolves a Python venv root from runtimeRoots or execPath.
func ResolveVenvDir(execPath string, runtimeRoots ...string) string {
	return resolveVenvDir(execPath, runtimeRoots)
}

// MLXArgsUseVLMServer reports whether a standalone command argument slice
// invokes Python with "-m mlx_vlm.server".
func MLXArgsUseVLMServer(args []string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-m" && strings.TrimSpace(args[i+1]) == "mlx_vlm.server" {
			return true
		}
	}
	return false
}

func resolveVenvDir(execPath string, runtimeRoots []string) string {
	for _, root := range runtimeRoots {
		if dir := VenvRootFromExecutable(root); dir != "" {
			return dir
		}
	}
	return VenvRootFromExecutable(execPath)
}

func remapMLXLMModelType(modelType string, architectures []string) string {
	lower := strings.ToLower(strings.TrimSpace(modelType))
	if lower == "bailing_hybrid" {
		for _, a := range architectures {
			if a == "BailingMoeV3ForCausalLM" {
				return "bailing_moe_v3"
			}
		}
	}
	if mapped, ok := mlxLMModelRemapping[lower]; ok {
		return mapped
	}
	return lower
}

func normalizePythonDistName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.ReplaceAll(n, "-", "_")
	n = strings.ReplaceAll(n, ".", "_")
	return n
}

func matchDistInfoVersion(distInfoDir, distBase, targetNorm string) string {
	idx := strings.LastIndex(distBase, "-")
	if idx <= 0 {
		return ""
	}
	namePart := normalizePythonDistName(distBase[:idx])
	if namePart != targetNorm {
		return ""
	}
	if ver := readMetadataVersion(filepath.Join(distInfoDir, "METADATA")); ver != "" {
		return ver
	}
	return strings.TrimSpace(distBase[idx+1:])
}

func readMetadataVersion(metadataPath string) string {
	f, err := os.Open(metadataPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			break
		}
		if strings.HasPrefix(line, "Version:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "Version:"))
		}
	}
	return ""
}

func parseNumericVersionParts(ver string) []int {
	s := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(ver), "v"))
	if s == "" {
		return nil
	}
	rawParts := strings.Split(s, ".")
	parts := make([]int, 0, len(rawParts))
	for _, raw := range rawParts {
		digits := leadingDigits(raw)
		if digits == "" {
			break
		}
		n, err := strconv.Atoi(digits)
		if err != nil {
			break
		}
		parts = append(parts, n)
	}
	return parts
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}
