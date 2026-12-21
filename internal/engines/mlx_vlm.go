package engines

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/fileio"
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
// python executable path, installation file/dir, or the venv directory itself.
func VenvRootFromExecutable(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	clean := filepath.Clean(trimmed)
	parent := filepath.Dir(clean)
	for _, cand := range []string{
		clean,
		filepath.Join(clean, "venv"),
		envRootForPython(clean),
		parent,
		filepath.Join(parent, "venv"),
	} {
		if cand != "" && isPythonEnvDir(cand) {
			return cand
		}
	}
	return ""
}

// ResolveVenvDir resolves a Python venv root from runtimeRoots or execPath.
func ResolveVenvDir(execPath string, runtimeRoots ...string) string {
	for _, root := range runtimeRoots {
		if dir := VenvRootFromExecutable(root); dir != "" {
			return dir
		}
	}
	return VenvRootFromExecutable(execPath)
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
			idx := strings.LastIndex(distBase, "-")
			if idx <= 0 || normalizePythonDistName(distBase[:idx]) != target {
				continue
			}
			ver := readMetadataVersion(filepath.Join(site, entry.Name(), "METADATA"))
			if ver == "" {
				ver = strings.TrimSpace(distBase[idx+1:])
			}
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
		if fileio.IsRegularFile(filepath.Join(site, mod, "__init__.py")) || fileio.IsRegularFile(filepath.Join(site, mod+".py")) {
			return true
		}
	}
	return false
}

// MLXVLMVersionSatisfied reports whether ver meets MinMLXVLMVersion (0.8.4).
func MLXVLMVersionSatisfied(ver string) bool {
	return strings.TrimSpace(ver) != "" && CompareSimpleSemver(ver, MinMLXVLMVersion) >= 0
}

// CompareSimpleSemver compares numeric dot-separated version segments. Returns -1, 0, or 1.
func CompareSimpleSemver(a, b string) int {
	pa, pb := parseNumericVersionParts(a), parseNumericVersionParts(b)
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var va, vb int
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va != vb {
			if va < vb {
				return -1
			}
			return 1
		}
	}
	return 0
}

// ModelNeedsMLXVLMByMeta reports whether a model's metadata indicates mlx-vlm is required.
func ModelNeedsMLXVLMByMeta(modelID, name, arch string) bool {
	for _, raw := range []string{arch, modelID, name} {
		s := strings.ToLower(strings.TrimSpace(raw))
		if strings.Contains(s, "qwen4") || strings.Contains(s, "qwen-4") ||
			strings.Contains(s, "inkling2") || strings.Contains(s, "inkling-2") {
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
	return mt, cfg.Architectures, mt != ""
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
// modelDir should launch mlx_lm.server or mlx_vlm.server.
func ResolveMLXStandaloneServer(modelDir, execPath string, runtimeRoots ...string) MLXStandaloneServerPlan {
	plan := MLXStandaloneServerPlan{
		Module:        "mlx_lm.server",
		NeedsTiktoken: ModelNeedsTiktoken(modelDir),
	}
	var sites []string
	if venvDir := ResolveVenvDir(execPath, runtimeRoots...); venvDir != "" {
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

	lower := strings.ToLower(strings.TrimSpace(modelType))
	remapped := lower
	if lower == "bailing_hybrid" && slices.Contains(architectures, "BailingMoeV3ForCausalLM") {
		remapped = "bailing_moe_v3"
	} else if mapped, ok := mlxLMModelRemapping[lower]; ok {
		remapped = mapped
	}

	var hasLMDir, lmSupports, vlmInstalled, vlmSupports bool
	for _, site := range sites {
		if lmDir := filepath.Join(site, "mlx_lm", "models"); fileio.IsDir(lmDir) {
			hasLMDir = true
			if fileio.IsRegularFile(filepath.Join(lmDir, remapped+".py")) || fileio.IsDir(filepath.Join(lmDir, remapped)) {
				lmSupports = true
			}
		}
		if fileio.IsRegularFile(filepath.Join(site, "mlx_vlm", "__init__.py")) || fileio.IsRegularFile(filepath.Join(site, "mlx_vlm", "server", "__init__.py")) {
			vlmInstalled = true
		}
		if vlmDir := filepath.Join(site, "mlx_vlm", "models"); fileio.IsDir(vlmDir) {
			if fileio.IsDir(filepath.Join(vlmDir, lower)) || fileio.IsRegularFile(filepath.Join(vlmDir, lower+".py")) {
				vlmSupports = true
			}
		}
	}
	if lmSupports {
		return plan
	}
	satisfied := func(requireMin bool) bool {
		if vlmSupports || MLXVLMVersionSatisfied(plan.VLMVersion) {
			return true
		}
		return vlmInstalled && (!requireMin || plan.VLMVersion == "")
	}
	setVLM := func(hasVLM bool) {
		plan.NeedsVLM, plan.HasVLM = true, hasVLM
		if hasVLM {
			plan.Module = "mlx_vlm.server"
		} else {
			plan.Module = ""
		}
	}
	if hasLMDir {
		setVLM(satisfied(true))
	} else if ModelNeedsMLXVLMByMeta("", filepath.Base(modelDir), modelType) {
		setVLM(!plan.HasVenv || satisfied(false))
	}
	return plan
}

// MLXArgsUseVLMServer reports whether args invokes Python with "-m mlx_vlm.server".
func MLXArgsUseVLMServer(args []string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-m" && strings.TrimSpace(args[i+1]) == "mlx_vlm.server" {
			return true
		}
	}
	return false
}

func normalizePythonDistName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	return strings.ReplaceAll(strings.ReplaceAll(n, "-", "_"), ".", "_")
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
		if v, ok := strings.CutPrefix(line, "Version:"); ok {
			return strings.TrimSpace(v)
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
		i := 0
		for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
		if i == 0 {
			break
		}
		n, err := strconv.Atoi(raw[:i])
		if err != nil {
			break
		}
		parts = append(parts, n)
	}
	return parts
}
