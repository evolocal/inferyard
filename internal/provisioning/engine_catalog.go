package provisioning

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/engines"
)

const (
	DefaultManagedVenvPython = "3.12"
	qwen4MinLlamaBuild       = 12969

	MLXLMVersion                = "0.32.2"
	MLXLMWheelURL               = "https://files.pythonhosted.org/packages/d1/4f/000eefdeb41388782b47e7f39904cf2d9e7e49a60df5e172097c358dba8e/mlx_lm-0.32.2-py3-none-any.whl"
	MLXLMWheelSHA256            = "5c0991248cfff5872503d74f466d2532dd8cb7fb3670cb9be7a06d7305dadc04"
	MLXLMWheelBytes       int64 = 546040
	MLXRuntimeVersion           = "0.32.4"
	MLXRuntimeWheelURL          = "https://files.pythonhosted.org/packages/6d/92/7a999dcf6460525a31e555905cdca2f835ec0d786c528e969e04cd00d158/mlx-0.32.4-cp312-cp312-macosx_15_0_arm64.whl"
	MLXRuntimeWheelSHA256       = "f0604cb3015091f285c79c7b7dbfcabcfa9948248728c7bab6e0263513c3d3fe"
	MLXRuntimeWheelBytes  int64 = 667599
	MLXVLMVersion               = engines.MinMLXVLMVersion
	MLXVLMWheelURL              = "https://files.pythonhosted.org/packages/45/0e/dec0256c4f14ad3dd09a063da7d70336a21ef2f32d10be7f68f2eba0e91c/mlx_vlm-0.8.4-py3-none-any.whl"
	MLXVLMWheelSHA256           = "0cd209b4917207dbbb60cfd8fb51ab5c48de3fd8410975c023f983c223acbe17"
	MLXVLMWheelBytes      int64 = 4040174

	VLLMVersion                 = "0.31.0"
	VLLMDarwinWheelURL          = "https://github.com/vllm-project/vllm/releases/download/v0.31.0/vllm-0.31.0%2Bcpu-cp312-cp312-macosx_11_0_arm64.whl"
	VLLMDarwinWheelSHA256       = "21378516a51ff15029f71168e827b94660e21b39484eb52277166f01ac7dd686"
	VLLMDarwinWheelBytes  int64 = 29500084
	VLLMMetalWheelURL           = "https://github.com/vllm-project/vllm-metal/releases/download/v0.31.0/vllm_metal-0.31.0-cp312-cp312-macosx_15_0_arm64.whl"
	VLLMMetalWheelSHA256        = "e2ab31296f8c42d8b65c8d5f5490f160087d1070178444870a5672e44aaacf6e"
	VLLMMetalWheelBytes   int64 = 4290205
	OMLXVersion                 = "0.8.5"
	OMLXWheelURL                = "https://github.com/jundot/omlx/releases/download/v0.8.5/omlx-0.8.5-cp312-cp312-macosx_15_0_universal2.whl"
	OMLXWheelSHA256             = "97b89298d279ee1cad8b501cea2da539cce828d95f7faace339030a921a907cf"
	OMLXWheelBytes        int64 = 41764404

	upstreamLlamaVer     = "b12973"
	upstreamLlamaRelID   = "llama-cpp-upstream-b12973"
	upstreamLlamaRelURL  = "https://github.com/ggml-org/llama.cpp/releases/tag/b12973"
	upstreamLlamaDLDir   = "https://github.com/ggml-org/llama.cpp/releases/download/b12973/"
	prismLlamaVer        = "prism-b12232-f702476"
	prismLlamaRelID      = "llama-cpp-prism-b12232"
	prismLlamaRelURL     = "https://github.com/PrismML-Eng/llama.cpp/releases/tag/prism-b12232-f702476"
	prismLlamaDLDir      = "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b12232-f702476/"
	prismLlamaWinRelID   = "llama-cpp-prism-b10743"
	prismLlamaWinRelURL  = "https://github.com/PrismML-Eng/llama.cpp/releases/tag/" + pinnedWinRelease
	prismLinuxCUDAURL    = prismLlamaDLDir + "llama-prism-b12232-f702476-bin-linux-cuda-12.8-x64.tar.gz"
	upstreamLinuxCUDAURL = upstreamLlamaDLDir + "llama-b12973-bin-ubuntu-cuda-12.8-x64.tar.gz"
	linuxCudartURL       = "https://files.pythonhosted.org/packages/0d/9b/a997b638fcd068ad6e4d53b8551a7d30fe8b404d6f1804abf1df69838932/nvidia_cuda_runtime_cu12-12.8.90-py3-none-manylinux2014_x86_64.manylinux_2_17_x86_64.whl"
	linuxCudartSHA256    = "adade8dcbd0edf427b7204d480d6066d33902cab2a4707dcfc48a2d0fd44ab90"
	linuxCudartBytes     = int64(954765)
	linuxCublasURL       = "https://files.pythonhosted.org/packages/8f/b0/343560086301700f0009f8155413771e775e6e2af5bb8d73e2b895c08159/nvidia_cublas_cu12-12.8.5.5-py3-none-manylinux_2_27_x86_64.whl"
	linuxCublasSHA256    = "9dfc0b26e565683cb15b7e273a0757ea4237948291036710a41e42207eba3e0b"
	linuxCublasBytes     = int64(594346061)
	ninferVer            = "0.19.ninfer1"
	ninferRelID          = "ninfer-0.19.ninfer1"
	ninferRelURL         = "https://github.com/kvmem/kvmem/releases/tag/v0.19.1"
	ninferDLPrefix       = "https://github.com/kvmem/kvmem/releases/download/v0.19.1/kvmem-v0.19.1-windows-x64-nvidia-"
	polystrataRelID      = "polystrata-v0.2.20-poly.5"
	polystrataRelURL     = "https://github.com/simplexai-labs/PolyStrata/releases/tag/v0.2.20-poly.5"
	strataRelID          = "strata-v0.2.26"
	strataRelURL         = "https://github.com/Niko1221/Strata/releases/tag/v0.2.26"
)

type AutoEngineInstallMode string

const (
	AutoEngineInstallDirect       AutoEngineInstallMode = "direct_download"
	AutoEngineInstallManagedVenv  AutoEngineInstallMode = "managed_venv"
	AutoEngineInstallManagedSetup AutoEngineInstallMode = "managed_setup"
	AutoEngineInstallManual       AutoEngineInstallMode = "manual_only"
)

type RuntimeSourceSpec struct {
	URL            string `json:"url"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

type runtimeArchiveSpec struct {
	source         engineSource
	expectedSHA256 string
	knownBytes     *int64
}

type AutoEngineResolveRequest struct {
	CatalogID, Source, Format, Name, Architecture, PreferredEngine, Note string
	GOOS, GOARCH, GPUName                                                string
	HasMetal, HasCUDA                                                    bool
}

type AutoEngineBuildSpec struct {
	Family         string                `json:"family"`
	ReleaseID      string                `json:"release_id,omitempty"`
	BuildID        string                `json:"build_id,omitempty"`
	Version        string                `json:"version,omitempty"`
	Distribution   string                `json:"distribution,omitempty"`
	Platform       string                `json:"platform,omitempty"`
	Variant        string                `json:"variant,omitempty"`
	InstallMode    AutoEngineInstallMode `json:"install_mode"`
	ManualOnly     bool                  `json:"manual_only,omitempty"`
	ManualReason   string                `json:"manual_reason,omitempty"`
	ReleaseURL     string                `json:"release_url,omitempty"`
	SourceURL      string                `json:"source_url,omitempty"`
	ExpectedSHA256 string                `json:"expected_sha256,omitempty"`
	Profile        string                `json:"profile,omitempty"`
	RuntimeSources []RuntimeSourceSpec   `json:"runtime_sources,omitempty"`
	Python         string                `json:"python,omitempty"`
	WheelURLs      []string              `json:"wheel_urls,omitempty"`
	Packages       []string              `json:"packages,omitempty"`
	PrebuiltURL    string                `json:"prebuilt_url,omitempty"`
	PrebuiltSHA256 string                `json:"prebuilt_sha256,omitempty"`
	Backend        string                `json:"backend,omitempty"`
	FeedURL        string                `json:"feed_url,omitempty"`
}

type AutoEngineResolution struct {
	Family           string              `json:"family"`
	Format           string              `json:"format"`
	RequiresQwen4    bool                `json:"requires_qwen4,omitempty"`
	RequiresPrism    bool                `json:"requires_prism,omitempty"`
	RequiresMLXVLM   bool                `json:"requires_mlx_vlm,omitempty"`
	MinMLXVLMVersion string              `json:"min_mlx_vlm_version,omitempty"`
	Build            AutoEngineBuildSpec `json:"build"`
}

type pinnedDirectArchive struct{ buildID, variant, url, sha256, profile string }

var (
	pyDistNamePrefixRE     = regexp.MustCompile(`^[A-Za-z0-9._-]+`)
	nvidiaRTXSeriesRE      = regexp.MustCompile(`(?i)\brtx\s*(50|40|30|20)(?:\d{2}|\b)`)
	llamaBuildNumRE        = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b(\d{4,6})(?:$|[^a-z0-9])`)
	llamaVerSemverRE       = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])v?(\d+)\.(\d+)(?:\.(\d+))?(?:$|[^a-z0-9])`)
	knownArchiveBytesByURL = map[string]int64{prismLinuxCUDAURL: 227998718, upstreamLinuxCUDAURL: 229761544, linuxCudartURL: linuxCudartBytes, linuxCublasURL: linuxCublasBytes}
	linuxCUDA128EngineURLs = map[string]bool{prismLinuxCUDAURL: true, upstreamLinuxCUDAURL: true}
	directoryAutoEngines   = map[string]bool{"mlx-lm": true, "omlx": true, "vllm": true}
	linuxCUDARuntimeSpecs  = []RuntimeSourceSpec{{linuxCudartURL, linuxCudartSHA256}, {linuxCublasURL, linuxCublasSHA256}}

	upstreamLlamaDirect = map[string]pinnedDirectArchive{
		"darwin/arm64:cpu": {"engine-upstream-b12973-macos-arm64", "Metal / CPU", upstreamLlamaDLDir + "llama-b12973-bin-macos-arm64.tar.gz", "532a020383a8f6a6431a5ea84bf8c65e5cfa8e6be6a89d1f6ef40d5a283b366e", ""},
		"linux/amd64:cpu":  {"engine-upstream-b12973-linux-x64", "CPU", upstreamLlamaDLDir + "llama-b12973-bin-ubuntu-x64.tar.gz", "ab43171d0d7abe93d89c5eb87f4e0979ed1f576a151e60ffda3562d6fd347b04", ""},
		"linux/amd64:cuda": {"engine-upstream-b12973-linux-cuda-x64", "CUDA 12.8", upstreamLinuxCUDAURL, "82b3f9079add7d141315bb194bd8b2e875b8c00f1960f9e16227be2a38733f36", ""},
	}
	prismLlamaDirect = map[string]pinnedDirectArchive{
		"darwin/arm64:cpu":   {"engine-macos-arm64", "Metal / CPU", prismLlamaDLDir + "llama-prism-b12232-f702476-bin-macos-arm64.tar.gz", "d39332891793dfcaf690ed86a783bd3eda30c5a855c453c179a197236243e19d", ""},
		"darwin/amd64:cpu":   {"engine-macos-x64", "CPU", prismLlamaDLDir + "llama-prism-b12232-f702476-bin-macos-x64.tar.gz", "cd690318a3cc0418f723ceb31d162307835433d028cac371aaebebf16a2d9a58", ""},
		"linux/amd64:cpu":    {"engine-linux-x64", "CPU", prismLlamaDLDir + "llama-prism-b12232-f702476-bin-ubuntu-x64.tar.gz", "c768a086d35baebcd836c68d4eeecf12c5221b6c6123aeed3c8d9b15e9dedbea", ""},
		"linux/amd64:cuda":   {"engine-linux-cuda-x64", "CUDA 12.8", prismLinuxCUDAURL, "5aeef1a6c543765a488920a771c4cde0931b95f4cb52dfa9aa3c7e0e106d329f", ""},
		"windows/amd64:cpu":  {"engine-windows-x64", "CPU", pinnedWinBaseURL + pinnedWinArchives["cpu"].name, pinnedWinArchives["cpu"].sha256, pinnedWinRelease + "-win-cpu-x64"},
		"windows/amd64:cuda": {"engine-windows-cuda-x64", "CUDA 12.4", pinnedWinBaseURL + pinnedWinArchives["cuda"].name, pinnedWinArchives["cuda"].sha256, pinnedWinRelease + "-win-cuda-12.4-x64"},
	}
	ninferWinCUDADirect = map[string]pinnedDirectArchive{
		"40": {"engine-ninfer-win-cuda-rtx40-x64", "CUDA 13.2 · RTX 40 (sm_89)", ninferDLPrefix + "40-unified.zip", "9af7f0e7c51a77c452b66e176d9ae50a7a5c13f1bafc3dd242fb86395a796ecd", ""},
		"50": {"engine-ninfer-win-cuda-rtx50-x64", "CUDA 13.2 · RTX 50 (sm_120)", ninferDLPrefix + "50-unified.zip", "822b18bd904e3b04a015c56cc0ca4aaef04499e3e801548dd9cd9e2656528854", ""},
		"30": {"engine-ninfer-win-cuda-rtx30-x64", "CUDA 13.2 · RTX 30 (sm_86)", ninferDLPrefix + "30-unified.zip", "9dbfdcf1e893cd60ba05a7f8b5a60522a472c1a2a5772bcbcfcf6a2650c0ea9c", ""},
		"20": {"engine-ninfer-win-cuda-rtx20-x64", "CUDA 13.2 · RTX 20 (sm_75)", ninferDLPrefix + "20-unified.zip", "98afb7e9d851cda935b440a9d2a9bbf74cdedc5754ce01aee358187447f46f20", ""},
	}
	polystrataPrebuiltByPlatform = map[string]struct{ buildID, variant, backend, url, sha256 string }{
		"darwin/arm64":  {"engine-polystrata-macos-arm64", "Apple Silicon (Metal)", "metal", "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-macos-arm64-f05645dc3b8f77a0.tar.gz", "8d71039a152699770d402d32f94925a0b9e00d50479c92689f3ed8d9ff5505b5"},
		"linux/amd64":   {"engine-polystrata-linux-x64", "NVIDIA CUDA", "cuda", "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-linux-x64-cuda13-f05645dc3b8f77a0.tar.gz", "780bf3d2314dae06e9f42d459e7dfe2a2e476a0459a766fc8ac2410932df98bc"},
		"windows/amd64": {"engine-polystrata-win-x64", "NVIDIA CUDA", "cuda", "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-windows-x64-adf95bbb55348db7.zip", "e019563d6945737b75228b6e04d5cde5a33730c7ebfbd791a0d8f368688f5724"},
	}
)

func ManagedVenvInstallWheelURLs(family string) []string {
	return map[string][]string{"mlx-lm": {MLXLMWheelURL, MLXRuntimeWheelURL, MLXVLMWheelURL}, "vllm": {VLLMDarwinWheelURL, VLLMMetalWheelURL}, "omlx": {OMLXWheelURL}}[strings.ToLower(strings.TrimSpace(family))]
}

func ManagedVenvInstallPackages(family string) []string {
	if strings.EqualFold(strings.TrimSpace(family), "mlx-lm") {
		return []string{"tiktoken"}
	}
	return nil
}

func ManagedVenvUpgradePackages(family, targetVersion string) []string {
	fam := strings.ToLower(strings.TrimSpace(family))
	if fam == "" {
		return nil
	}
	primary := fam
	if ver := strings.TrimPrefix(strings.TrimSpace(targetVersion), "v"); ver != "" {
		primary += "==" + ver
	}
	if fam == "mlx-lm" {
		return append([]string{primary, "mlx-vlm>=" + engines.MinMLXVLMVersion}, ManagedVenvInstallPackages(fam)...)
	}
	return []string{primary}
}

func MLXVLMRepairWheelURLs() []string { return []string{MLXVLMWheelURL} }
func MLXVLMRepairPackages() []string  { return ManagedVenvInstallPackages("mlx-lm") }

func managedVenvSpecDistName(spec string) string {
	s := strings.TrimSpace(spec)
	if s == "" {
		return ""
	}
	base := filepath.Base(s)
	if u, err := url.Parse(s); err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
		base = path.Base(u.Path)
	}
	norm := func(n string) string {
		return strings.NewReplacer("_", "-", ".", "-").Replace(strings.ToLower(strings.TrimSpace(n)))
	}
	if strings.HasSuffix(strings.ToLower(base), ".whl") {
		if m := receiptWheelNameRE.FindStringSubmatch(base); len(m) > 1 {
			return norm(m[1])
		}
		return ""
	}
	if strings.Contains(s, ";") {
		return ""
	}
	return norm(pyDistNamePrefixRE.FindString(s))
}

func mergeManagedVenvCompanionPackages(family string, wheels, pkgs []string) []string {
	companions := ManagedVenvInstallPackages(family)
	if len(companions) == 0 {
		return pkgs
	}
	seen := make(map[string]bool, len(wheels)+len(pkgs))
	for _, spec := range append(append([]string(nil), wheels...), pkgs...) {
		if n := managedVenvSpecDistName(spec); n != "" {
			seen[n] = true
		}
	}
	merged := append([]string(nil), pkgs...)
	for _, req := range companions {
		if n := managedVenvSpecDistName(req); n == "" || !seen[n] {
			merged, seen[n] = append(merged, req), true
		}
	}
	return merged
}

func ResolveAutoInstallEngine(req AutoEngineResolveRequest) AutoEngineResolution {
	platform := firstNonEmpty(strings.ToLower(strings.TrimSpace(req.GOOS)), runtime.GOOS) + "/" + firstNonEmpty(strings.ToLower(strings.TrimSpace(req.GOARCH)), runtime.GOARCH)
	format := normalizeAutoModelFormat(req.Format, req.Source, req.Name)
	pref := strings.ToLower(strings.TrimSpace(req.PreferredEngine))
	if pref == "strata-poly" {
		pref = "polystrata"
	}
	family := pref
	switch format {
	case "gguf":
		if pref != "polystrata" {
			family = "llama-cpp"
		}
	case "directory":
		if !directoryAutoEngines[pref] {
			if platform == "darwin/arm64" {
				family = "mlx-lm"
			} else {
				family = "vllm"
			}
		}
	case "ninfer":
		family = "ninfer"
	case "strata_pack":
		if pref != "strata" {
			family = "polystrata"
		}
	}
	hay := strings.ToLower(strings.Join([]string{req.CatalogID, req.Name, req.Source}, " "))
	res := AutoEngineResolution{
		Family: family, Format: format,
		RequiresQwen4:  format == "gguf" && (strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.Architecture)), "qwen4") || strings.Contains(hay, "qwen4") || strings.Contains(hay, "qwen-4")),
		RequiresPrism:  format == "gguf" && (strings.Contains(hay, "ptq1_0") || strings.Contains(hay, "pq2_0") || strings.Contains(hay, "ptq1-0") || strings.Contains(hay, "pq2-0")),
		RequiresMLXVLM: format == "directory" && family == "mlx-lm" && (engines.ModelNeedsMLXVLMByMeta(req.CatalogID, req.Name, req.Architecture) || engines.ModelNeedsMLXVLMByMeta("", req.Source, "") || strings.Contains(strings.ToLower(req.Note), "mlx-vlm")),
	}
	if res.RequiresMLXVLM {
		res.MinMLXVLMVersion = engines.MinMLXVLMVersion
	}
	res.Build = resolveAutoBuildForFamily(platform, req, res)
	return res
}

func normalizeAutoModelFormat(rawFormat, source, name string) string {
	switch f := strings.ToLower(strings.TrimSpace(rawFormat)); f {
	case "gguf", "directory", "ninfer", "strata_pack":
		return f
	}
	for _, sample := range []string{source, name} {
		low := strings.ToLower(strings.TrimSpace(sample))
		switch {
		case strings.HasSuffix(low, ".gguf") || strings.Contains(low, ".gguf?"):
			return "gguf"
		case strings.HasSuffix(low, ".ninfer") || strings.Contains(low, ".ninfer?"):
			return "ninfer"
		case strings.Contains(low, "/tree/") || strings.Contains(low, "mlx"):
			return "directory"
		}
	}
	return ""
}

func makeAutoBuild(family, relID, buildID, ver, dist, platform, variant string, mode AutoEngineInstallMode, relURL string) AutoEngineBuildSpec {
	return AutoEngineBuildSpec{
		Family: family, ReleaseID: relID, BuildID: buildID, Version: ver, Distribution: dist,
		Platform: platform, Variant: variant, InstallMode: mode, ReleaseURL: relURL,
	}
}

func manualAutoBuild(family, releaseID, version, dist, relURL, platform, reason string) AutoEngineBuildSpec {
	b := makeAutoBuild(family, releaseID, "", version, dist, platform, "", AutoEngineInstallManual, relURL)
	b.ManualOnly, b.ManualReason = true, reason
	return b
}

func resolveAutoBuildForFamily(platform string, req AutoEngineResolveRequest, res AutoEngineResolution) AutoEngineBuildSpec {
	switch res.Family {
	case "llama-cpp":
		useCUDA := req.HasCUDA && (platform == "linux/amd64" || platform == "windows/amd64")
		key := platform + ":cpu"
		if useCUDA {
			key = platform + ":cuda"
		}
		buildDirect := func(arch pinnedDirectArchive, relID, ver, dist, relURL string) AutoEngineBuildSpec {
			b := makeAutoBuild("llama-cpp", relID, arch.buildID, ver, dist, platform, arch.variant, AutoEngineInstallDirect, relURL)
			b.SourceURL, b.ExpectedSHA256, b.Profile = arch.url, arch.sha256, arch.profile
			if useCUDA && platform == "linux/amd64" {
				b.RuntimeSources = linuxCUDARuntimeSpecs
			} else if useCUDA && platform == "windows/amd64" {
				rt := pinnedWinArchives["runtime"]
				b.RuntimeSources = []RuntimeSourceSpec{{pinnedWinBaseURL + rt.name, rt.sha256}}
			}
			return b
		}
		if !res.RequiresPrism {
			if arch, ok := upstreamLlamaDirect[key]; ok {
				return buildDirect(arch, upstreamLlamaRelID, upstreamLlamaVer, "ggml-org", upstreamLlamaRelURL)
			}
			if res.RequiresQwen4 {
				return manualAutoBuild("llama-cpp", upstreamLlamaRelID, upstreamLlamaVer, "ggml-org", upstreamLlamaRelURL, platform, "upstream llama.cpp b12973 (required for Qwen4 GGUF) has no direct auto-install build on "+platform)
			}
		}
		if arch, ok := prismLlamaDirect[key]; ok {
			relID, ver, relURL := prismLlamaRelID, prismLlamaVer, prismLlamaRelURL
			if platform == "windows/amd64" {
				relID, ver, relURL = prismLlamaWinRelID, pinnedWinRelease, prismLlamaWinRelURL
			}
			return buildDirect(arch, relID, ver, "PrismML", relURL)
		}
		return manualAutoBuild("llama-cpp", "", "", "", upstreamLlamaRelURL, platform, "no direct auto-install llama.cpp build available on "+platform)
	case "mlx-lm", "omlx":
		ver, dist, relURL, label := MLXLMVersion, "PyPI", "https://pypi.org/project/mlx-lm/"+MLXLMVersion+"/", "mlx-lm"
		if res.Family == "omlx" {
			ver, dist, relURL, label = OMLXVersion, "GitHub", "https://github.com/jundot/omlx/releases/tag/v"+OMLXVersion, "oMLX"
		}
		if platform != "darwin/arm64" {
			return manualAutoBuild(res.Family, res.Family+"-"+ver, ver, dist, relURL, platform, label+" requires Apple Silicon (darwin/arm64)")
		}
		b := makeAutoBuild(res.Family, res.Family+"-"+ver, "engine-"+res.Family+"-macos-arm64", ver, dist, platform, "Python venv", AutoEngineInstallManagedVenv, relURL)
		b.Python, b.WheelURLs, b.Packages = DefaultManagedVenvPython, ManagedVenvInstallWheelURLs(res.Family), ManagedVenvInstallPackages(res.Family)
		return b
	case "vllm":
		relURL := "https://github.com/vllm-project/vllm/releases/tag/v" + VLLMVersion
		if platform == "darwin/arm64" {
			b := makeAutoBuild("vllm", "vllm-"+VLLMVersion, "engine-vllm-macos-arm64", VLLMVersion, "GitHub", platform, "CPU + vllm-metal", AutoEngineInstallManagedVenv, relURL)
			b.Python, b.WheelURLs = DefaultManagedVenvPython, ManagedVenvInstallWheelURLs("vllm")
			return b
		}
		if platform == "linux/amd64" && req.HasCUDA {
			b := makeAutoBuild("vllm", "vllm-"+VLLMVersion, "engine-vllm-linux-x64", VLLMVersion, "GitHub", platform, "CUDA", AutoEngineInstallManagedVenv, relURL)
			b.Python, b.Packages = DefaultManagedVenvPython, []string{"vllm==" + VLLMVersion}
			return b
		}
		reason := "no auto-installable vLLM build available on " + platform
		if platform == "linux/amd64" {
			reason = "vLLM auto-install on linux/amd64 requires an NVIDIA CUDA GPU"
		}
		return manualAutoBuild("vllm", "vllm-"+VLLMVersion, VLLMVersion, "GitHub", relURL, platform, reason)
	case "ninfer":
		if platform != "windows/amd64" {
			return manualAutoBuild("ninfer", ninferRelID, ninferVer, "KVMem", ninferRelURL, platform, "NInfer direct builds are only available on windows/amd64 with NVIDIA RTX 20/30/40/50 GPUs")
		}
		if m := nvidiaRTXSeriesRE.FindStringSubmatch(strings.TrimSpace(req.GPUName)); len(m) == 2 {
			if arch, ok := ninferWinCUDADirect[m[1]]; ok {
				b := makeAutoBuild("ninfer", ninferRelID, arch.buildID, ninferVer, "KVMem", platform, arch.variant, AutoEngineInstallDirect, ninferRelURL)
				b.SourceURL, b.ExpectedSHA256 = arch.url, arch.sha256
				return b
			}
		}
		return manualAutoBuild("ninfer", ninferRelID, ninferVer, "KVMem", ninferRelURL, platform, "unable to match an NVIDIA RTX 20/30/40/50 GPU for NInfer auto-install")
	case "polystrata":
		pb, ok := polystrataPrebuiltByPlatform[platform]
		if !ok || (pb.backend == "cuda" && !req.HasCUDA) {
			reason := "no auto-installable PolyStrata build available on " + platform
			if ok && pb.backend == "cuda" {
				reason = "PolyStrata auto-install on " + platform + " requires an NVIDIA CUDA GPU"
			}
			return manualAutoBuild("polystrata", polystrataRelID, PolystrataPinnedTag, "simplexai-labs", polystrataRelURL, platform, reason)
		}
		b := makeAutoBuild("polystrata", polystrataRelID, pb.buildID, PolystrataPinnedTag, "simplexai-labs", platform, pb.variant, AutoEngineInstallManagedSetup, polystrataRelURL)
		b.SourceURL, b.ExpectedSHA256, b.PrebuiltURL, b.PrebuiltSHA256, b.Backend = DefaultPolystrataSourceURL, DefaultPolystrataSourceSHA256, pb.url, pb.sha256, pb.backend
		return b
	case "strata":
		termURL, spec, ok := defaultStrataTerminal(platform)
		if !ok {
			return manualAutoBuild("strata", strataRelID, StrataPinnedRelease, "Niko1221", strataRelURL, platform, "no auto-installable Strata build available on "+platform)
		}
		b := makeAutoBuild("strata", strataRelID, "engine-strata-"+strings.ReplaceAll(platform, "/", "-"), StrataPinnedRelease, "Niko1221", platform, "", AutoEngineInstallManagedSetup, strataRelURL)
		b.SourceURL, b.ExpectedSHA256, b.FeedURL = termURL, spec.sha256, StrataPinnedFeed+"/strata-feed.json"
		return b
	default:
		return manualAutoBuild(res.Family, "", "", "", "", platform, "no auto-installable engine build for family "+res.Family)
	}
}

func LlamaVersionSupportsQwen4(candidates ...string) bool {
	for _, raw := range candidates {
		s := strings.TrimSpace(raw)
		if m := llamaBuildNumRE.FindStringSubmatch(s); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return n >= qwen4MinLlamaBuild
			}
		}
		if s != "" && !strings.Contains(strings.ToLower(s), "prism") {
			if m := llamaVerSemverRE.FindStringSubmatch(s); len(m) >= 3 {
				maj, e1 := strconv.Atoi(m[1])
				minV, e2 := strconv.Atoi(m[2])
				if e1 == nil && e2 == nil {
					return maj > 1 || (maj == 1 && minV >= 2)
				}
			}
		}
	}
	return false
}

func knownArchiveBytes(rawURL string) *int64 {
	if v, ok := knownArchiveBytesByURL[rawURL]; ok {
		return &v
	}
	return nil
}

func parseRuntimeSpecs(engineURL string, hasProfile bool, rawSpecs []RuntimeSourceSpec, urls, shas []string) ([]runtimeArchiveSpec, error) {
	if len(rawSpecs) == 0 && len(urls) > 0 {
		if len(shas) > 0 && len(shas) != len(urls) {
			return nil, NewPrepError("invalid_input", 2, nil)
		}
		rawSpecs = make([]RuntimeSourceSpec, len(urls))
		for i, u := range urls {
			sha := ""
			if i < len(shas) {
				sha = shas[i]
			}
			rawSpecs[i] = RuntimeSourceSpec{u, sha}
		}
	} else if len(rawSpecs) == 0 && len(shas) > 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	specs := make([]runtimeArchiveSpec, 0, len(rawSpecs))
	for _, rs := range rawSpecs {
		parsed, err := parseEngineSource(rs.URL)
		if err != nil {
			return nil, err
		}
		sha, err := validateSHA256(rs.ExpectedSHA256)
		if err != nil {
			return nil, err
		}
		specs = append(specs, runtimeArchiveSpec{parsed, sha, knownArchiveBytes(parsed.URL)})
	}
	if hasProfile && len(specs) > 1 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	if !hasProfile && len(specs) == 0 && linuxCUDA128EngineURLs[engineURL] {
		s1, _ := parseEngineSource(linuxCudartURL)
		s2, _ := parseEngineSource(linuxCublasURL)
		return []runtimeArchiveSpec{{s1, linuxCudartSHA256, ptr(linuxCudartBytes)}, {s2, linuxCublasSHA256, ptr(linuxCublasBytes)}}, nil
	}
	return specs, nil
}

func parseParamsRuntimeSpecs(params map[string]any) ([]runtimeArchiveSpec, error) {
	toStrings := func(raw any) ([]string, error) {
		switch v := raw.(type) {
		case nil:
			return nil, nil
		case string:
			return []string{v}, nil
		case []string:
			return v, nil
		case []any:
			out := make([]string, len(v))
			for i, it := range v {
				if s, ok := it.(string); !ok {
					return nil, NewPrepError("invalid_input", 2, nil)
				} else {
					out[i] = s
				}
			}
			return out, nil
		}
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	var rawSpecs []RuntimeSourceSpec
	addItem := func(it any) error {
		switch e := it.(type) {
		case string:
			rawSpecs = append(rawSpecs, RuntimeSourceSpec{URL: e})
		case RuntimeSourceSpec:
			rawSpecs = append(rawSpecs, e)
		case map[string]any:
			u1, _ := e["source_url"].(string)
			u2, _ := e["url"].(string)
			sha := ""
			for _, k := range []string{"expected_sha256", "sha256"} {
				if v := e[k]; v != nil {
					if s, ok := v.(string); !ok {
						return NewPrepError("invalid_input", 2, nil)
					} else if s != "" {
						sha = s
						break
					}
				}
			}
			rawSpecs = append(rawSpecs, RuntimeSourceSpec{firstNonEmpty(u1, u2), sha})
		default:
			return NewPrepError("invalid_input", 2, nil)
		}
		return nil
	}
	switch v := params["runtime_sources"].(type) {
	case nil:
	case []RuntimeSourceSpec:
		rawSpecs = v
	case []string:
		for _, u := range v {
			rawSpecs = append(rawSpecs, RuntimeSourceSpec{URL: u})
		}
	case []map[string]any:
		for _, m := range v {
			if err := addItem(m); err != nil {
				return nil, err
			}
		}
	case []any:
		for _, it := range v {
			if err := addItem(it); err != nil {
				return nil, err
			}
		}
	default:
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	urls, err := toStrings(params["runtime_source_url"])
	if err != nil {
		return nil, err
	}
	shas, err := toStrings(params["runtime_expected_sha256"])
	if err != nil {
		return nil, err
	}
	srcURL, _ := params["source_url"].(string)
	rp, hasRP := params["runtime_profile"]
	sRP, isStr := rp.(string)
	return parseRuntimeSpecs(srcURL, hasRP && rp != nil && (!isStr || sRP != ""), rawSpecs, urls, shas)
}

func NormalizeRuntimeSpecs(params map[string]any) ([]RuntimeSourceSpec, error) {
	specs, err := parseParamsRuntimeSpecs(params)
	if err != nil {
		return nil, err
	}
	out := make([]RuntimeSourceSpec, len(specs))
	for i, s := range specs {
		out[i] = RuntimeSourceSpec{s.source.URL, s.expectedSHA256}
	}
	return out, nil
}

func runtimePartNames(enginePartName string, specs []runtimeArchiveSpec) []string {
	used, names := map[string]bool{enginePartName: true}, make([]string, 0, len(specs))
	for idx, spec := range specs {
		cand := spec.source.Filename + ".part"
		if used[cand] {
			if len(specs) == 1 {
				cand = spec.source.Filename + ".runtime.part"
			} else {
				cand = fmt.Sprintf("runtime_%02d_%s.part", idx, spec.source.Filename)
			}
		}
		used[cand], names = true, append(names, cand)
	}
	return names
}

func ExpectedEnginePartNames(params map[string]any) ([]string, error) {
	srcURL, _ := params["source_url"].(string)
	source, err := parseEngineSource(srcURL)
	if err != nil {
		return nil, err
	}
	specs, err := parseParamsRuntimeSpecs(params)
	if err != nil {
		return nil, err
	}
	parts := append([]string{source.Filename + ".part"}, runtimePartNames(source.Filename+".part", specs)...)
	sort.Strings(parts)
	return parts, nil
}

func engineArchiveKind(filename string) (string, error) {
	low := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz"):
		return "tar_gz", nil
	case strings.HasSuffix(low, ".zip"):
		return "zip", nil
	case filename == "llama-server" || filename == "llama-server.exe" || ninferBinaryNames[filename]:
		return "binary", nil
	default:
		return "", NewPrepError("engine_binary_missing", 2, nil)
	}
}

const (
	DefaultEngineMirrorBase   = "https://updates.evolocal.ai"
	EngineMirrorBaseEnvVar    = "INFERYARD_ENGINE_MIRROR_BASE"
	EngineMirrorSchemaVersion = 1
	EngineMirrorTier2         = "tier2"
	engineMirrorBlobPrefix    = "engines/blobs"
)

type EngineMirrorAsset struct {
	ID          string `json:"id"`
	Family      string `json:"family"`
	ReleaseID   string `json:"release_id"`
	Platform    string `json:"platform"`
	Role        string `json:"role"`
	Filename    string `json:"filename"`
	UpstreamURL string `json:"upstream_url"`
	R2Key       string `json:"r2_key"`
	R2URL       string `json:"r2_url"`
	SHA256      string `json:"sha256"`
	Bytes       int64  `json:"bytes"`
}

type EngineMirrorManifest struct {
	SchemaVersion int                 `json:"schema_version"`
	Tier          string              `json:"tier"`
	MirrorBase    string              `json:"mirror_base"`
	TotalBytes    int64               `json:"total_bytes"`
	Assets        []EngineMirrorAsset `json:"assets"`
	Retired       []string            `json:"retired"`
}

type tier2AssetSeed struct {
	id, family, releaseID, platform, role, filename, upstreamURL, sha256 string
	bytes                                                                int64
}

type engineMirrorIndex struct {
	seeds                   []tier2AssetSeed
	byUpstream, wheelsByURL map[string]tier2AssetSeed
}

var tier2MirrorRegistry = buildTier2MirrorIndex(defaultTier2AssetSeeds())

func buildTier2MirrorIndex(seeds []tier2AssetSeed) engineMirrorIndex {
	byUpstream, wheelsByURL := make(map[string]tier2AssetSeed, len(seeds)), make(map[string]tier2AssetSeed, 6)
	out := make([]tier2AssetSeed, 0, len(seeds))
	for _, s := range seeds {
		s.sha256 = strings.ToLower(strings.TrimSpace(s.sha256))
		if s.filename == "" {
			if src, err := parseEngineSource(s.upstreamURL); err == nil && src.Filename != "" {
				s.filename = src.Filename
			} else if u, err := url.Parse(s.upstreamURL); err == nil {
				if dec, err := url.PathUnescape(path.Base(u.Path)); err == nil && dec != "" && dec != "." && dec != "/" {
					s.filename = dec
				} else {
					s.filename = path.Base(u.Path)
				}
			} else {
				s.filename = path.Base(s.upstreamURL)
			}
		}
		out, byUpstream[s.upstreamURL] = append(out, s), s
		if s.role == "wheel" {
			wheelsByURL[s.upstreamURL] = s
		}
	}
	return engineMirrorIndex{out, byUpstream, wheelsByURL}
}

func defaultTier2AssetSeeds() []tier2AssetSeed {
	directLlama := func(arch pinnedDirectArchive, releaseID, platform string, size int64) tier2AssetSeed {
		return tier2AssetSeed{arch.buildID, "llama-cpp", releaseID, platform, "engine", "", arch.url, arch.sha256, size}
	}
	strata := func(platform string) tier2AssetSeed {
		spec := strataTerminalArchives[platform]
		return tier2AssetSeed{"engine-strata-" + strings.ReplaceAll(platform, "/", "-"), "strata", strataRelID, platform, "engine", spec.filename, StrataPinnedFeed + "/" + spec.filename, spec.sha256, spec.bytes}
	}
	polyPB := func(platform string, size int64) tier2AssetSeed {
		pb := polystrataPrebuiltByPlatform[platform]
		return tier2AssetSeed{pb.buildID, "polystrata", polystrataRelID, platform, "engine", "", pb.url, pb.sha256, size}
	}
	winCPU, winCUDA, winRT := pinnedWinArchives["cpu"], pinnedWinArchives["cuda"], pinnedWinArchives["runtime"]
	return []tier2AssetSeed{
		directLlama(prismLlamaDirect["darwin/arm64:cpu"], prismLlamaRelID, "darwin/arm64", 13217281),
		directLlama(prismLlamaDirect["darwin/amd64:cpu"], prismLlamaRelID, "darwin/amd64", 12636129),
		directLlama(prismLlamaDirect["linux/amd64:cpu"], prismLlamaRelID, "linux/amd64", 19834002),
		directLlama(prismLlamaDirect["linux/amd64:cuda"], prismLlamaRelID, "linux/amd64", 227998718),
		{"engine-linux-arm64", "llama-cpp", prismLlamaRelID, "linux/arm64", "engine", "", prismLlamaDLDir + "llama-prism-b12232-f702476-bin-ubuntu-arm64.tar.gz", "fd96b0a238c8efe51abfe1f27d025d83db80583761efa860c2ac3faab5f0b3de", 15091998},
		directLlama(prismLlamaDirect["windows/amd64:cpu"], prismLlamaWinRelID, "windows/amd64", winCPU.bytes),
		directLlama(prismLlamaDirect["windows/amd64:cuda"], prismLlamaWinRelID, "windows/amd64", winCUDA.bytes),
		directLlama(upstreamLlamaDirect["darwin/arm64:cpu"], upstreamLlamaRelID, "darwin/arm64", 17065928),
		{"engine-upstream-b12973-macos-x64", "llama-cpp", upstreamLlamaRelID, "darwin/amd64", "engine", "", upstreamLlamaDLDir + "llama-b12973-bin-macos-x64.tar.gz", "2a80b40f2e5aab0fea20d3bd06e9ab3cae88188d15dcc2d5957609b08b2365b3", 12778121},
		directLlama(upstreamLlamaDirect["linux/amd64:cpu"], upstreamLlamaRelID, "linux/amd64", 23770836),
		directLlama(upstreamLlamaDirect["linux/amd64:cuda"], upstreamLlamaRelID, "linux/amd64", 229761544),
		{"engine-upstream-b12973-linux-arm64", "llama-cpp", upstreamLlamaRelID, "linux/arm64", "engine", "", upstreamLlamaDLDir + "llama-b12973-bin-ubuntu-arm64.tar.gz", "465f5a667489d0f5505cafe40157e19b85d41cc1850cf3cac4d8e5189933d265", 19311484},
		{"engine-upstream-b12973-win-x64", "llama-cpp", upstreamLlamaRelID, "windows/amd64", "engine", "", upstreamLlamaDLDir + "llama-b12973-bin-win-cpu-x64.zip", "617e10f8d9ad0029660fa2507c330e2141f98fb29c8712af6f4e4af7a2b3785f", 25598826},
		{"runtime-windows-cuda-cudart", "llama-cpp", prismLlamaWinRelID, "windows/amd64", "runtime", winRT.name, pinnedWinBaseURL + winRT.name, winRT.sha256, winRT.bytes},
		{"runtime-linux-cuda-cudart", "llama-cpp", "cuda-runtime-12.8.90", "linux/amd64", "runtime", "", linuxCudartURL, linuxCudartSHA256, linuxCudartBytes},
		{"runtime-linux-cuda-cublas", "llama-cpp", "cuda-cublas-12.8.5.5", "linux/amd64", "runtime", "", linuxCublasURL, linuxCublasSHA256, linuxCublasBytes},
		{"engine-mlx-lm", "mlx-lm", "mlx-lm-" + MLXLMVersion, "darwin/arm64", "wheel", "mlx_lm-0.32.2-py3-none-any.whl", MLXLMWheelURL, MLXLMWheelSHA256, MLXLMWheelBytes},
		{"runtime-mlx", "mlx-lm", "mlx-" + MLXRuntimeVersion, "darwin/arm64", "wheel", "mlx-0.32.4-cp312-cp312-macosx_15_0_arm64.whl", MLXRuntimeWheelURL, MLXRuntimeWheelSHA256, MLXRuntimeWheelBytes},
		{"runtime-mlx-vlm", "mlx-lm", "mlx-vlm-" + MLXVLMVersion, "darwin/arm64", "wheel", "mlx_vlm-0.8.4-py3-none-any.whl", MLXVLMWheelURL, MLXVLMWheelSHA256, MLXVLMWheelBytes},
		{"engine-vllm", "vllm", "vllm-" + VLLMVersion, "darwin/arm64", "wheel", "", VLLMDarwinWheelURL, VLLMDarwinWheelSHA256, VLLMDarwinWheelBytes},
		{"engine-vllm-metal", "vllm", "vllm-" + VLLMVersion, "darwin/arm64", "wheel", "", VLLMMetalWheelURL, VLLMMetalWheelSHA256, VLLMMetalWheelBytes},
		{"engine-omlx", "omlx", "omlx-" + OMLXVersion, "darwin/arm64", "wheel", "", OMLXWheelURL, OMLXWheelSHA256, OMLXWheelBytes},
		strata("darwin/arm64"), strata("linux/amd64"), strata("windows/amd64"),
		{"engine-polystrata", "polystrata", polystrataRelID, "any", "source", "", DefaultPolystrataSourceURL, DefaultPolystrataSourceSHA256, DefaultPolystrataSourceBytes},
		polyPB("darwin/arm64", 1221526), polyPB("linux/amd64", 81212258), polyPB("windows/amd64", 81166456),
	}
}

func ValidateEngineMirrorBase(raw string) (string, bool) {
	t := strings.TrimSpace(raw)
	if !isCleanASCIIURLText(t) || strings.ContainsAny(t, "?#@") {
		return "", false
	}
	u, err := url.Parse(t)
	if err != nil || u.User != nil || u.Host == "" || strings.HasSuffix(u.Host, ":") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	if host == "" || (scheme != "https" && !(scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1"))) {
		return "", false
	}
	if p := u.Port(); p != "" {
		if _, ok := parsePortSpec(p); !ok {
			return "", false
		}
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath != "" {
		for seg := range strings.SplitSeq(strings.TrimPrefix(cleanPath, "/"), "/") {
			if seg == "" || seg == "." || seg == ".." {
				return "", false
			}
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" {
		host += ":" + p
	}
	return scheme + "://" + host + cleanPath, true
}

func resolveActiveEngineMirrorBase() (string, bool) {
	raw := strings.TrimSpace(os.Getenv(EngineMirrorBaseEnvVar))
	if raw == "" {
		return DefaultEngineMirrorBase, true
	}
	if l := strings.ToLower(raw); l == "off" || l == "disabled" || l == "none" {
		return "", false
	}
	return ValidateEngineMirrorBase(raw)
}

func BuildTier2MirrorManifest(mirrorBase string) EngineMirrorManifest {
	base := DefaultEngineMirrorBase
	if t := strings.TrimSpace(mirrorBase); t != "" {
		if norm, ok := ValidateEngineMirrorBase(t); ok {
			base = norm
		} else {
			base = strings.TrimRight(t, "/")
		}
	}
	assets := make([]EngineMirrorAsset, 0, len(tier2MirrorRegistry.seeds))
	var total int64
	for _, s := range tier2MirrorRegistry.seeds {
		r2Key := engineMirrorBlobPrefix + "/" + s.sha256 + "/" + s.filename
		assets = append(assets, EngineMirrorAsset{s.id, s.family, s.releaseID, s.platform, s.role, s.filename, s.upstreamURL, r2Key, base + "/" + r2Key, s.sha256, s.bytes})
		total += s.bytes
	}
	return EngineMirrorManifest{EngineMirrorSchemaVersion, EngineMirrorTier2, base, total, assets, []string{}}
}

func lookupSeedInMap(m map[string]tier2AssetSeed, rawURL string) (tier2AssetSeed, bool) {
	t := strings.TrimSpace(rawURL)
	if t == "" {
		return tier2AssetSeed{}, false
	}
	if s, ok := m[t]; ok {
		return s, true
	}
	if parsed, err := parseEngineSource(t); err == nil {
		s, ok := m[parsed.URL]
		return s, ok
	}
	return tier2AssetSeed{}, false
}

func resolveEngineMirrorURL(upstreamURL, expectedSHA256 string) (string, bool) {
	sha := strings.ToLower(strings.TrimSpace(expectedSHA256))
	base, enabled := resolveActiveEngineMirrorBase()
	if !sha256RE.MatchString(sha) || !enabled {
		return "", false
	}
	seed, ok := lookupSeedInMap(tier2MirrorRegistry.byUpstream, upstreamURL)
	if !ok || seed.sha256 != sha {
		return "", false
	}
	mirrorURL := base + "/" + engineMirrorBlobPrefix + "/" + seed.sha256 + "/" + seed.filename
	return mirrorURL, mirrorURL != strings.TrimSpace(upstreamURL)
}

func HasPinnedTier2Wheel(specs []string) bool {
	for _, spec := range specs {
		if _, ok := lookupSeedInMap(tier2MirrorRegistry.wheelsByURL, spec); ok {
			return true
		}
	}
	return false
}

type StagePinnedWheelsOptions struct {
	ProxyOrigin string
	Timeout     time.Duration
	Emitter     *ProgressEmitter
	Client      *HTTPClient
}

func StagePinnedWheels(ctx context.Context, wheelURLs []string, stageDir string, opts StagePinnedWheelsOptions) ([]string, error) {
	if len(wheelURLs) == 0 {
		return nil, nil
	}
	out := append([]string(nil), wheelURLs...)
	if !HasPinnedTier2Wheel(out) {
		return out, nil
	}
	if strings.TrimSpace(stageDir) == "" || opts.Timeout < 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return nil, diskErr(err)
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultUVInstallTimeout
	}
	client := opts.Client
	if client == nil {
		var err error
		if client, err = newHTTPClient(opts.ProxyOrigin, timeout); err != nil {
			return nil, err
		}
		defer client.CloseIdleConnections()
	}
	staged := make(map[string]string, len(out))
	for i, raw := range out {
		seed, ok := lookupSeedInMap(tier2MirrorRegistry.wheelsByURL, raw)
		if !ok {
			continue
		}
		if prev, exists := staged[seed.upstreamURL]; exists {
			out[i] = prev
			continue
		}
		destPath, size := filepath.Join(stageDir, seed.filename), seed.bytes
		if _, err := downloadFile(ctx, downloadFileOpts{
			URL: seed.upstreamURL, DestPath: destPath, ExpectedSHA256: seed.sha256, ExpectedSize: &size,
			ProxyOrigin: opts.ProxyOrigin, Timeout: timeout, Stage: "downloading_wheels", VerifyStage: "downloading_wheels",
			Detail: seed.filename, Emitter: opts.Emitter, Client: client,
			IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch,
		}); err != nil {
			return nil, err
		}
		staged[seed.upstreamURL], out[i] = destPath, destPath
	}
	return out, nil
}

func shouldFallbackFromEngineMirror(ctx context.Context, err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
		return false
	}
	prep, ok := errors.AsType[*PreparationError](err)
	if !ok || prep == nil || prep.Reason == "io_error" || prep.Reason == "invalid_input" || prep.Reason == "invalid_proxy_origin" || prep.Reason == "output_exists" {
		return false
	}
	stage, _ := prep.Details["failure_stage"].(string)
	cause, _ := prep.Details["failure_cause"].(string)
	if stage == "disk_write" || cause == "io_error" || cause == "disk_full" || cause == "permission_denied" {
		return false
	}
	return stage == "download_open" || stage == "download_body" || stage == "verify"
}

func IsWheelStageNetworkError(ctx context.Context, err error) bool {
	if !shouldFallbackFromEngineMirror(ctx, err) {
		return false
	}
	prep, ok := errors.AsType[*PreparationError](err)
	stage, _ := prep.Details["failure_stage"].(string)
	return ok && prep != nil && (stage == "download_open" || stage == "download_body")
}
