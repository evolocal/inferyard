package core

import (
	"cmp"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const qwen4MinLlamaBuild = 12969

var (
	llamaReportedBuildPattern    = regexp.MustCompile(`(?i)\bbuild\s+(\d{4,})\b`)
	embeddedSemverTokenPattern   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])v?(\d+\.\d+(?:\.\d+)?)(?:[^0-9]|$)`)
	polystrataSupportedGGUFArchs = []string{
		"qwen35moe", "gemma4", "lfm2moe", "flint", "glm5-next", "glm5next", "deepseek4", "kolibri1", "clover_moe",
	}
)

func NormalizeComputeBackend(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	switch s {
	case "cuda", "metal", "hip", "vulkan", "sycl", "gpu", "cpu":
		return s
	case "rocm":
		return "hip"
	}
	switch {
	case strings.Contains(s, "cuda"):
		return "cuda"
	case strings.Contains(s, "rocm") || hasWordToken(s, "hip"):
		return "hip"
	case strings.Contains(s, "vulkan"):
		return "vulkan"
	case strings.Contains(s, "sycl"):
		return "sycl"
	case strings.Contains(s, "metal"):
		return "metal"
	case hasWordToken(s, "gpu"):
		return "gpu"
	case hasWordToken(s, "cpu"):
		return "cpu"
	default:
		return ""
	}
}

func ComputeBackendClass(backend string) string {
	switch NormalizeComputeBackend(backend) {
	case "cpu":
		return "cpu"
	case "cuda", "metal", "hip", "vulkan", "sycl", "gpu":
		return "gpu"
	default:
		return ""
	}
}

func ComputeBackendList(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '/' || r == ',' || r == '|' || r == '+' })
	seen := map[string]bool{}
	var out []string
	for _, part := range parts {
		if b := NormalizeComputeBackend(part); b != "" && !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	if len(out) == 0 {
		if b := NormalizeComputeBackend(s); b != "" {
			return []string{b}
		}
	}
	return out
}

func ComputeBackendLabel(backend string) string {
	return map[string]string{
		"cpu": "CPU", "cuda": "GPU · CUDA", "metal": "GPU · Metal", "hip": "GPU · HIP",
		"vulkan": "GPU · Vulkan", "sycl": "GPU · SYCL", "gpu": "GPU",
	}[NormalizeComputeBackend(backend)]
}

func BackendFromEligibility(el EngineEligibility) string {
	if b := NormalizeComputeBackend(el.Mode); b != "" {
		return b
	}
	for _, key := range []string{"cuda", "metal", "hip", "rocm", "vulkan", "sycl", "cpu"} {
		if el.Modes[key] {
			return NormalizeComputeBackend(key)
		}
	}
	return ""
}

type EngineBackendQuery struct {
	Family       string
	EnginePath   string
	Name         string
	Distribution string
	Variant      string
	Platform     string
	CheckLocalFS bool
}

func detectBackendFromFamily(family, enginePath, platform string, checkLocalFS bool) string {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "mlx-lm", "omlx":
		return "metal"
	case "ninfer":
		return "cuda"
	case "llama-cpp":
		if platform == "darwin/arm64" {
			return "metal"
		}
		if checkLocalFS && enginePath != "" && platform != "" {
			return "cpu"
		}
	case "vllm", "polystrata", "strata":
		if platform == "darwin/arm64" {
			return "metal"
		}
	}
	return ""
}

func DetectEngineBackend(q EngineBackendQuery) string {
	for _, candidate := range []string{q.Variant, q.Distribution, q.Name, q.EnginePath} {
		if b := NormalizeComputeBackend(candidate); b != "" {
			return b
		}
	}
	if q.CheckLocalFS && q.EnginePath != "" {
		if b := detectBackendFromLocalDir(q.EnginePath); b != "" {
			return b
		}
	}
	platform := q.Platform
	if platform == "" && q.CheckLocalFS {
		platform = runtime.GOOS + "/" + runtime.GOARCH
	}
	return detectBackendFromFamily(q.Family, q.EnginePath, platform, q.CheckLocalFS)
}

func DetectServiceBackend(state EngineState, asset *EngineAsset, el *EngineEligibility) string {
	if state.GPULayers != nil && *state.GPULayers == 0 && (state.Family == "llama-cpp" || state.Family == "") {
		return "cpu"
	}
	if el != nil {
		if b := BackendFromEligibility(*el); b != "" {
			return b
		}
	}
	if asset != nil {
		if b := NormalizeComputeBackend(asset.Backend); b != "" {
			return b
		}
	}
	return DetectEngineBackend(EngineBackendQuery{Family: state.Family, EnginePath: state.Executable, Name: state.EngineName})
}

func BackendFromConfigTOML(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	section := ""
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(strings.Trim(line, "[]"))
			continue
		}
		if section != "engine" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != "backend" {
			continue
		}
		if idx := strings.IndexByte(v, '#'); idx >= 0 {
			v = v[:idx]
		}
		return NormalizeComputeBackend(strings.Trim(strings.TrimSpace(v), `"'`))
	}
	return ""
}

func detectBackendFromLocalDir(enginePath string) string {
	entries, err := os.ReadDir(filepath.Dir(enginePath))
	if err != nil {
		return ""
	}
	var hasCPU bool
	for _, entry := range entries {
		lower := strings.ToLower(entry.Name())
		switch {
		case strings.Contains(lower, "ggml-cuda") || strings.HasPrefix(lower, "cudart"):
			return "cuda"
		case strings.Contains(lower, "ggml-metal"):
			return "metal"
		case strings.Contains(lower, "ggml-hip") || strings.Contains(lower, "amdhip"):
			return "hip"
		case strings.Contains(lower, "ggml-vulkan"):
			return "vulkan"
		case strings.Contains(lower, "ggml-sycl"):
			return "sycl"
		case strings.Contains(lower, "ggml-cpu"):
			hasCPU = true
		}
	}
	if hasCPU {
		return "cpu"
	}
	return ""
}

func hasWordToken(s, token string) bool {
	for start := 0; ; {
		idx := strings.Index(s[start:], token)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(token)
		if (pos == 0 || !isASCIIAlphaNum(s[pos-1])) && (end == len(s) || !isASCIIAlphaNum(s[end])) {
			return true
		}
		start = pos + 1
	}
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func IsPrismOnlyGGUF(model ModelAsset) bool {
	if model.Format == "directory" || model.Format == "strata_pack" || model.Format == "ninfer" {
		return false
	}
	if model.FileType != nil {
		return *model.FileType == 141 || *model.FileType == 143
	}
	hay := strings.ToLower(model.Name + " " + model.Path)
	return strings.Contains(hay, "ptq1_0") || strings.Contains(hay, "pq2_0")
}

func IsNonPrismLlamaEngine(eng EngineAsset) bool {
	if strings.EqualFold(eng.Distribution, "PrismML") {
		return false
	}
	if strings.EqualFold(eng.Distribution, "ggml-org") {
		return true
	}
	if strings.Contains(strings.ToLower(eng.Name+" "+eng.Path+" "+eng.Version), "prism") {
		return false
	}
	return eng.Kind == "local_installation" || strings.TrimSpace(eng.Version) != ""
}

func IsQwen4GGUF(model ModelAsset) bool {
	if model.Format == "directory" || model.Format == "strata_pack" || model.Format == "ninfer" {
		return false
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model.Architecture)), "qwen4") ||
		strings.Contains(strings.ToLower(model.Name+" "+model.Path), "qwen4")
}

func isMTPSidecarFilename(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(s, "\\", "/")))
	return strings.HasPrefix(base, "mtp-") || strings.HasPrefix(base, "mtp_")
}

func isMetalUnsupportedStrataGSQ(model ModelAsset) bool {
	hay := strings.ToLower(model.Name + " " + model.Path)
	if !strings.Contains(hay, "gsq") {
		return false
	}
	for _, tok := range []string{"iq2_s", "iq2s", "iq3_xxs", "iq3xxs", "iq3_s", "iq3s", "q2_k_xl", "q2kxl"} {
		if strings.Contains(hay, tok) {
			return true
		}
	}
	return false
}

func CompatibleStrataQwen4GGUF(model ModelAsset, eng EngineAsset) bool {
	if !IsStrataCompatibleQwen4GGUF(model) {
		return false
	}
	return !(engineUsesMetalBackend(eng) && isMetalUnsupportedStrataGSQ(model))
}

func IsStrataCompatibleQwen4GGUF(model ModelAsset) bool {
	if model.Format != "gguf" || !IsQwen4GGUF(model) {
		return false
	}
	if isMTPSidecarFilename(model.Name) || isMTPSidecarFilename(model.Path) {
		return false
	}
	hay := strings.ToLower(model.Name + " " + model.Path)
	return !strings.Contains(hay, "reap") && !hasWordToken(hay, "27b")
}

func llamaVersionSupportsQwen4(raw string) (supported bool, known bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false, false
	}
	if n, ok := version.ParseBuildVersion(s); ok {
		return n >= qwen4MinLlamaBuild, true
	}
	if m := llamaReportedBuildPattern.FindStringSubmatch(s); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n >= qwen4MinLlamaBuild, true
		}
	}
	if sv, ok := version.ParseSemverVersion(s); ok {
		return sv.Major > 1 || (sv.Major == 1 && sv.Minor >= 2), true
	}
	if m := embeddedSemverTokenPattern.FindStringSubmatch(s); len(m) == 2 {
		if sv, ok := version.ParseSemverVersion(m[1]); ok {
			return sv.Major > 1 || (sv.Major == 1 && sv.Minor >= 2), true
		}
	}
	return false, false
}

func SupportsQwen4LlamaVersion(candidates ...string) bool {
	for _, cand := range candidates {
		if supported, known := llamaVersionSupportsQwen4(cand); known {
			return supported
		}
	}
	return false
}

func EngineWithVerifiedVersion(eng EngineAsset, el EngineEligibility) EngineAsset {
	if strings.TrimSpace(eng.Version) == "" && el.State == EngineCheckEligible {
		eng.Version = cmp.Or(strings.TrimSpace(el.Release), strings.TrimSpace(el.Version))
	}
	return eng
}

func SupportsQwen4LlamaEngine(eng EngineAsset) bool {
	return (eng.Family == "" || eng.Family == "llama-cpp") && SupportsQwen4LlamaVersion(eng.Version, eng.Name, eng.Path)
}

func engineUsesMetalBackend(eng EngineAsset) bool {
	if b := NormalizeComputeBackend(eng.Backend); b != "" {
		return b == "metal"
	}
	return DetectEngineBackend(EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution}) == "metal"
}

func compatibleStrataServerEngine(model ModelAsset, family string) bool {
	if model.Format == "strata_pack" {
		return model.PackFamily == "" || model.PackFamily == family
	}
	return family == inferyard.PolystrataFamily &&
		model.Format == "gguf" &&
		model.Architecture != "" &&
		slices.Contains(polystrataSupportedGGUFArchs, model.Architecture)
}

func compatibleDirectoryEngine(model ModelAsset, eng EngineAsset) bool {
	return model.Format == "directory" && catalog.DirectoryEngineCompatible(model.QuantFormat, eng.Family, engineUsesMetalBackend(eng))
}

func CompatibleStandaloneEngine(model ModelAsset, eng EngineAsset) bool {
	if IsPrismOnlyGGUF(model) {
		return model.Format == "gguf" && (eng.Family == "" || eng.Family == "llama-cpp") && !IsNonPrismLlamaEngine(eng)
	}
	if IsQwen4GGUF(model) {
		if eng.Family == inferyard.StrataFamily {
			return CompatibleStrataQwen4GGUF(model, eng)
		}
		return model.Format == "gguf" && SupportsQwen4LlamaEngine(eng)
	}
	switch eng.Family {
	case "", "llama-cpp":
		return model.Format == "gguf"
	case inferyard.StrataFamily, inferyard.PolystrataFamily:
		return compatibleStrataServerEngine(model, eng.Family)
	case "mlx-lm", "omlx", "vllm":
		return compatibleDirectoryEngine(model, eng)
	case "ninfer":
		return model.Format == "ninfer"
	default:
		return false
	}
}
