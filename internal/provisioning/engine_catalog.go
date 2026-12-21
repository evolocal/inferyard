package provisioning

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/engines"
)

const (
	DefaultManagedVenvPython, qwen4MinLlamaBuild                            = "3.12", 12969
	MLXLMVersion, MLXRuntimeVersion, MLXVLMVersion                          = "0.32.2", "0.32.4", engines.MinMLXVLMVersion
	VLLMVersion, OMLXVersion                                                = "0.31.0", "0.8.5"
	MLXLMWheelURL, MLXLMWheelSHA256                                         = "https://files.pythonhosted.org/packages/d1/4f/000eefdeb41388782b47e7f39904cf2d9e7e49a60df5e172097c358dba8e/mlx_lm-0.32.2-py3-none-any.whl", "5c0991248cfff5872503d74f466d2532dd8cb7fb3670cb9be7a06d7305dadc04"
	MLXRuntimeWheelURL, MLXRuntimeWheelSHA256                               = "https://files.pythonhosted.org/packages/6d/92/7a999dcf6460525a31e555905cdca2f835ec0d786c528e969e04cd00d158/mlx-0.32.4-cp312-cp312-macosx_15_0_arm64.whl", "f0604cb3015091f285c79c7b7dbfcabcfa9948248728c7bab6e0263513c3d3fe"
	MLXVLMWheelURL, MLXVLMWheelSHA256                                       = "https://files.pythonhosted.org/packages/45/0e/dec0256c4f14ad3dd09a063da7d70336a21ef2f32d10be7f68f2eba0e91c/mlx_vlm-0.8.4-py3-none-any.whl", "0cd209b4917207dbbb60cfd8fb51ab5c48de3fd8410975c023f983c223acbe17"
	VLLMDarwinWheelURL, VLLMDarwinWheelSHA256                               = "https://github.com/vllm-project/vllm/releases/download/v0.31.0/vllm-0.31.0%2Bcpu-cp312-cp312-macosx_11_0_arm64.whl", "21378516a51ff15029f71168e827b94660e21b39484eb52277166f01ac7dd686"
	VLLMMetalWheelURL, VLLMMetalWheelSHA256                                 = "https://github.com/vllm-project/vllm-metal/releases/download/v0.31.0/vllm_metal-0.31.0-cp312-cp312-macosx_15_0_arm64.whl", "e2ab31296f8c42d8b65c8d5f5490f160087d1070178444870a5672e44aaacf6e"
	OMLXWheelURL, OMLXWheelSHA256                                           = "https://github.com/jundot/omlx/releases/download/v0.8.5/omlx-0.8.5-cp312-cp312-macosx_15_0_universal2.whl", "97b89298d279ee1cad8b501cea2da539cce828d95f7faace339030a921a907cf"
	MLXLMWheelBytes, MLXRuntimeWheelBytes, MLXVLMWheelBytes           int64 = 546040, 667599, 4040174
	VLLMDarwinWheelBytes, VLLMMetalWheelBytes, OMLXWheelBytes         int64 = 29500084, 4290205, 41764404
	upstreamLlamaVer, upstreamLlamaRelID, upstreamLlamaRelURL               = "b12973", "llama-cpp-upstream-b12973", "https://github.com/ggml-org/llama.cpp/releases/tag/b12973"
	upstreamLlamaDLDir, upstreamLinuxCUDAURL                                = "https://github.com/ggml-org/llama.cpp/releases/download/b12973/", "https://github.com/ggml-org/llama.cpp/releases/download/b12973/llama-b12973-bin-ubuntu-cuda-12.8-x64.tar.gz"
	prismLlamaVer, prismLlamaRelID, prismLlamaRelURL                        = "prism-b12232-f702476", "llama-cpp-prism-b12232", "https://github.com/PrismML-Eng/llama.cpp/releases/tag/prism-b12232-f702476"
	prismLlamaDLDir, prismLinuxCUDAURL                                      = "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b12232-f702476/", "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b12232-f702476/llama-prism-b12232-f702476-bin-linux-cuda-12.8-x64.tar.gz"
	prismLlamaWinRelID, prismLlamaWinRelURL                                 = "llama-cpp-prism-b10743", "https://github.com/PrismML-Eng/llama.cpp/releases/tag/" + pinnedWinRelease
	linuxCudartURL, linuxCudartSHA256, linuxCudartBytes                     = "https://files.pythonhosted.org/packages/0d/9b/a997b638fcd068ad6e4d53b8551a7d30fe8b404d6f1804abf1df69838932/nvidia_cuda_runtime_cu12-12.8.90-py3-none-manylinux2014_x86_64.manylinux_2_17_x86_64.whl", "adade8dcbd0edf427b7204d480d6066d33902cab2a4707dcfc48a2d0fd44ab90", int64(954765)
	linuxCublasURL, linuxCublasSHA256, linuxCublasBytes                     = "https://files.pythonhosted.org/packages/8f/b0/343560086301700f0009f8155413771e775e6e2af5bb8d73e2b895c08159/nvidia_cublas_cu12-12.8.5.5-py3-none-manylinux_2_27_x86_64.whl", "9dfc0b26e565683cb15b7e273a0757ea4237948291036710a41e42207eba3e0b", int64(594346061)
	ninferVer, ninferRelID, ninferRelURL, ninferDLPrefix                    = "0.19.ninfer1", "ninfer-0.19.ninfer1", "https://github.com/kvmem/kvmem/releases/tag/v0.19.1", "https://github.com/kvmem/kvmem/releases/download/v0.19.1/kvmem-v0.19.1-windows-x64-nvidia-"
	polystrataRelID, polystrataRelURL                                       = "polystrata-v0.2.20-poly.5", "https://github.com/simplexai-labs/PolyStrata/releases/tag/v0.2.20-poly.5"
	strataRelID, strataRelURL                                               = "strata-v0.2.26", "https://github.com/Niko1221/Strata/releases/tag/v0.2.26"
	DefaultEngineMirrorBase, EngineMirrorBaseEnvVar                         = "https://updates.evolocal.ai", "INFERYARD_ENGINE_MIRROR_BASE"
	EngineMirrorSchemaVersion, EngineMirrorTier2, engineMirrorBlobPfx       = 1, "tier2", "engines/blobs"
)

type AutoEngineInstallMode string

const (
	AutoEngineInstallDirect       AutoEngineInstallMode = "direct_download"
	AutoEngineInstallManagedVenv  AutoEngineInstallMode = "managed_venv"
	AutoEngineInstallManagedSetup AutoEngineInstallMode = "managed_setup"
	AutoEngineInstallManual       AutoEngineInstallMode = "manual_only"
)

type (
	RuntimeSourceSpec struct {
		URL            string `json:"url"`
		ExpectedSHA256 string `json:"expected_sha256,omitempty"`
	}
	runtimeArchiveSpec struct {
		source         engineSource
		expectedSHA256 string
		knownBytes     *int64
	}
	AutoEngineResolveRequest struct {
		CatalogID, Source, Format, Name, Architecture, PreferredEngine, Note, GOOS, GOARCH, GPUName string
		HasMetal, HasCUDA                                                                           bool
	}
	AutoEngineBuildSpec struct {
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
	AutoEngineResolution struct {
		Family           string              `json:"family"`
		Format           string              `json:"format"`
		RequiresQwen4    bool                `json:"requires_qwen4,omitempty"`
		RequiresPrism    bool                `json:"requires_prism,omitempty"`
		RequiresMLXVLM   bool                `json:"requires_mlx_vlm,omitempty"`
		MinMLXVLMVersion string              `json:"min_mlx_vlm_version,omitempty"`
		Build            AutoEngineBuildSpec `json:"build"`
	}
	pinnedDirectArchive struct{ buildID, variant, url, sha256, profile string }
	EngineMirrorAsset   struct {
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
	EngineMirrorManifest struct {
		SchemaVersion int                 `json:"schema_version"`
		Tier          string              `json:"tier"`
		MirrorBase    string              `json:"mirror_base"`
		TotalBytes    int64               `json:"total_bytes"`
		Assets        []EngineMirrorAsset `json:"assets"`
		Retired       []string            `json:"retired"`
	}
	tier2AssetSeed struct {
		id, family, releaseID, platform, role, filename, upstreamURL, sha256 string
		bytes                                                                int64
	}
	engineMirrorIndex struct {
		seeds                   []tier2AssetSeed
		byUpstream, wheelsByURL map[string]tier2AssetSeed
	}
	StagePinnedWheelsOptions struct {
		ProxyOrigin string
		Timeout     time.Duration
		Emitter     *ProgressEmitter
		Client      *HTTPClient
	}
)

var (
	pyDistNamePrefixRE, nvidiaRTXSeriesRE = regexp.MustCompile(`^[A-Za-z0-9._-]+`), regexp.MustCompile(`(?i)\brtx\s*(50|40|30|20)(?:\d{2}|\b)`)
	llamaBuildNumRE, llamaVerSemverRE     = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b(\d{4,6})(?:$|[^a-z0-9])`), regexp.MustCompile(`(?i)(?:^|[^a-z0-9])v?(\d+)\.(\d+)(?:\.(\d+))?(?:$|[^a-z0-9])`)
	knownArchiveBytesByURL                = map[string]int64{prismLinuxCUDAURL: 227998718, upstreamLinuxCUDAURL: 229761544, linuxCudartURL: linuxCudartBytes, linuxCublasURL: linuxCublasBytes}
	linuxCUDA128EngineURLs                = stringSet(prismLinuxCUDAURL, upstreamLinuxCUDAURL)
	directoryAutoEngines                  = stringSet("mlx-lm", "omlx", "vllm")
	linuxCUDARuntimeSpecs                 = []RuntimeSourceSpec{{linuxCudartURL, linuxCudartSHA256}, {linuxCublasURL, linuxCublasSHA256}}
	upstreamLlamaDirect                   = map[string]pinnedDirectArchive{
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
	tier2MirrorRegistry = buildTier2MirrorIndex(defaultTier2AssetSeeds())
)

func ManagedVenvInstallWheelURLs(family string) []string {
	return map[string][]string{"mlx-lm": {MLXLMWheelURL, MLXRuntimeWheelURL, MLXVLMWheelURL}, "vllm": {VLLMDarwinWheelURL, VLLMMetalWheelURL}, "omlx": {OMLXWheelURL}}[normLower(family)]
}
func ManagedVenvInstallPackages(family string) []string {
	return pick(strings.EqualFold(strings.TrimSpace(family), "mlx-lm"), []string{"tiktoken"}, nil)
}
func ManagedVenvUpgradePackages(family, targetVersion string) []string {
	fam := normLower(family)
	if fam == "" {
		return nil
	}
	ver := strings.TrimPrefix(strings.TrimSpace(targetVersion), "v")
	primary := fam + pick(ver != "", "=="+ver, "")
	return pick(fam == "mlx-lm", append([]string{primary, "mlx-vlm>=" + engines.MinMLXVLMVersion}, ManagedVenvInstallPackages(fam)...), []string{primary})
}
func MLXVLMRepairWheelURLs() []string { return []string{MLXVLMWheelURL} }
func MLXVLMRepairPackages() []string  { return ManagedVenvInstallPackages("mlx-lm") }
func mergeManagedVenvCompanionPackages(family string, wheels, pkgs []string) []string {
	companions := ManagedVenvInstallPackages(family)
	if len(companions) == 0 {
		return pkgs
	}
	distName := func(spec string) string {
		s := strings.TrimSpace(spec)
		norm := func(n string) string { return strings.NewReplacer("_", "-", ".", "-").Replace(normLower(n)) }
		if base := wheelBaseName(s); strings.HasSuffix(strings.ToLower(base), ".whl") {
			if m := receiptWheelNameRE.FindStringSubmatch(base); len(m) > 1 {
				return norm(m[1])
			}
			return ""
		}
		return pick(s == "" || strings.Contains(s, ";"), "", norm(pyDistNamePrefixRE.FindString(s)))
	}
	seen, merged := make(map[string]bool, len(wheels)+len(pkgs)), slices.Clone(pkgs)
	for _, spec := range append(slices.Clone(wheels), pkgs...) {
		if n := distName(spec); n != "" {
			seen[n] = true
		}
	}
	for _, req := range companions {
		if n := distName(req); n == "" || !seen[n] {
			merged, seen[n] = append(merged, req), true
		}
	}
	return merged
}
func ResolveAutoInstallEngine(req AutoEngineResolveRequest) AutoEngineResolution {
	platform := cmp.Or(normLower(req.GOOS), runtime.GOOS) + "/" + cmp.Or(normLower(req.GOARCH), runtime.GOARCH)
	format := normLower(req.Format)
	if !slices.Contains([]string{"gguf", "directory", "ninfer", "strata_pack"}, format) {
		format = ""
		for _, sample := range []string{req.Source, req.Name} {
			switch low := normLower(sample); {
			case strings.HasSuffix(low, ".gguf") || strings.Contains(low, ".gguf?"):
				format = "gguf"
			case strings.HasSuffix(low, ".ninfer") || strings.Contains(low, ".ninfer?"):
				format = "ninfer"
			case strings.Contains(low, "/tree/") || strings.Contains(low, "mlx"):
				format = "directory"
			}
			if format != "" {
				break
			}
		}
	}
	pref := normLower(req.PreferredEngine)
	pref = pick(pref == "strata-poly", "polystrata", pref)
	family := pref
	switch format {
	case "gguf":
		family = pick(pref == "polystrata", pref, "llama-cpp")
	case "directory":
		if !directoryAutoEngines[pref] {
			family = pick(platform == "darwin/arm64", "mlx-lm", "vllm")
		}
	case "ninfer":
		family = "ninfer"
	case "strata_pack":
		family = pick(pref == "strata", pref, "polystrata")
	}
	hay := strings.ToLower(strings.Join([]string{req.CatalogID, req.Name, req.Source}, " "))
	res := AutoEngineResolution{
		Family: family, Format: format,
		RequiresQwen4:  format == "gguf" && (strings.HasPrefix(normLower(req.Architecture), "qwen4") || strings.Contains(hay, "qwen4") || strings.Contains(hay, "qwen-4")),
		RequiresPrism:  format == "gguf" && (strings.Contains(hay, "ptq1_0") || strings.Contains(hay, "pq2_0") || strings.Contains(hay, "ptq1-0") || strings.Contains(hay, "pq2-0")),
		RequiresMLXVLM: format == "directory" && family == "mlx-lm" && (engines.ModelNeedsMLXVLMByMeta(req.CatalogID, req.Name, req.Architecture) || engines.ModelNeedsMLXVLMByMeta("", req.Source, "") || strings.Contains(strings.ToLower(req.Note), "mlx-vlm")),
	}
	res.MinMLXVLMVersion = pick(res.RequiresMLXVLM, engines.MinMLXVLMVersion, "")
	res.Build = resolveAutoBuildForFamily(platform, req, res)
	return res
}
func resolveAutoBuildForFamily(platform string, req AutoEngineResolveRequest, res AutoEngineResolution) AutoEngineBuildSpec {
	mk := func(relID, buildID, ver, dist, variant string, mode AutoEngineInstallMode, relURL string) AutoEngineBuildSpec {
		return AutoEngineBuildSpec{Family: res.Family, ReleaseID: relID, BuildID: buildID, Version: ver, Distribution: dist, Platform: platform, Variant: variant, InstallMode: mode, ReleaseURL: relURL}
	}
	manual := func(relID, ver, dist, relURL, reason string) AutoEngineBuildSpec {
		return AutoEngineBuildSpec{Family: res.Family, ReleaseID: relID, Version: ver, Distribution: dist, Platform: platform, InstallMode: AutoEngineInstallManual, ManualOnly: true, ManualReason: reason, ReleaseURL: relURL}
	}
	switch res.Family {
	case "llama-cpp":
		useCUDA := req.HasCUDA && (platform == "linux/amd64" || platform == "windows/amd64")
		key := platform + pick(useCUDA, ":cuda", ":cpu")
		buildDirect := func(arch pinnedDirectArchive, relID, ver, dist, relURL string) AutoEngineBuildSpec {
			b := mk(relID, arch.buildID, ver, dist, arch.variant, AutoEngineInstallDirect, relURL)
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
				return manual(upstreamLlamaRelID, upstreamLlamaVer, "ggml-org", upstreamLlamaRelURL, "upstream llama.cpp b12973 (required for Qwen4 GGUF) has no direct auto-install build on "+platform)
			}
		}
		if arch, ok := prismLlamaDirect[key]; ok {
			isWin := platform == "windows/amd64"
			return buildDirect(arch, pick(isWin, prismLlamaWinRelID, prismLlamaRelID), pick(isWin, pinnedWinRelease, prismLlamaVer), "PrismML", pick(isWin, prismLlamaWinRelURL, prismLlamaRelURL))
		}
		return manual("", "", "", upstreamLlamaRelURL, "no direct auto-install llama.cpp build available on "+platform)
	case "mlx-lm", "omlx":
		isOMLX := res.Family == "omlx"
		ver, dist, label := pick(isOMLX, OMLXVersion, MLXLMVersion), pick(isOMLX, "GitHub", "PyPI"), pick(isOMLX, "oMLX", "mlx-lm")
		relURL := pick(isOMLX, "https://github.com/jundot/omlx/releases/tag/v"+OMLXVersion, "https://pypi.org/project/mlx-lm/"+MLXLMVersion+"/")
		if platform != "darwin/arm64" {
			return manual(res.Family+"-"+ver, ver, dist, relURL, label+" requires Apple Silicon (darwin/arm64)")
		}
		b := mk(res.Family+"-"+ver, "engine-"+res.Family+"-macos-arm64", ver, dist, "Python venv", AutoEngineInstallManagedVenv, relURL)
		b.Python, b.WheelURLs, b.Packages = DefaultManagedVenvPython, ManagedVenvInstallWheelURLs(res.Family), ManagedVenvInstallPackages(res.Family)
		return b
	case "vllm":
		relURL := "https://github.com/vllm-project/vllm/releases/tag/v" + VLLMVersion
		if platform == "darwin/arm64" || (platform == "linux/amd64" && req.HasCUDA) {
			isMac := platform == "darwin/arm64"
			b := mk("vllm-"+VLLMVersion, pick(isMac, "engine-vllm-macos-arm64", "engine-vllm-linux-x64"), VLLMVersion, "GitHub", pick(isMac, "CPU + vllm-metal", "CUDA"), AutoEngineInstallManagedVenv, relURL)
			b.Python, b.WheelURLs, b.Packages = DefaultManagedVenvPython, pick(isMac, ManagedVenvInstallWheelURLs("vllm"), nil), pick(isMac, nil, []string{"vllm==" + VLLMVersion})
			return b
		}
		return manual("vllm-"+VLLMVersion, VLLMVersion, "GitHub", relURL, pick(platform == "linux/amd64", "vLLM auto-install on linux/amd64 requires an NVIDIA CUDA GPU", "no auto-installable vLLM build available on "+platform))
	case "ninfer":
		if platform != "windows/amd64" {
			return manual(ninferRelID, ninferVer, "KVMem", ninferRelURL, "NInfer direct builds are only available on windows/amd64 with NVIDIA RTX 20/30/40/50 GPUs")
		}
		if m := nvidiaRTXSeriesRE.FindStringSubmatch(strings.TrimSpace(req.GPUName)); len(m) == 2 {
			if arch, ok := ninferWinCUDADirect[m[1]]; ok {
				b := mk(ninferRelID, arch.buildID, ninferVer, "KVMem", arch.variant, AutoEngineInstallDirect, ninferRelURL)
				b.SourceURL, b.ExpectedSHA256 = arch.url, arch.sha256
				return b
			}
		}
		return manual(ninferRelID, ninferVer, "KVMem", ninferRelURL, "unable to match an NVIDIA RTX 20/30/40/50 GPU for NInfer auto-install")
	case "polystrata":
		pb, ok := polystrataPrebuiltByPlatform[platform]
		if !ok || (pb.backend == "cuda" && !req.HasCUDA) {
			return manual(polystrataRelID, PolystrataPinnedTag, "simplexai-labs", polystrataRelURL, pick(ok && pb.backend == "cuda", "PolyStrata auto-install on "+platform+" requires an NVIDIA CUDA GPU", "no auto-installable PolyStrata build available on "+platform))
		}
		b := mk(polystrataRelID, pb.buildID, PolystrataPinnedTag, "simplexai-labs", pb.variant, AutoEngineInstallManagedSetup, polystrataRelURL)
		b.SourceURL, b.ExpectedSHA256, b.PrebuiltURL, b.PrebuiltSHA256, b.Backend = DefaultPolystrataSourceURL, DefaultPolystrataSourceSHA256, pb.url, pb.sha256, pb.backend
		return b
	case "strata":
		termURL, spec, ok := defaultStrataTerminal(platform)
		if !ok {
			return manual(strataRelID, StrataPinnedRelease, "Niko1221", strataRelURL, "no auto-installable Strata build available on "+platform)
		}
		b := mk(strataRelID, "engine-strata-"+strings.ReplaceAll(platform, "/", "-"), StrataPinnedRelease, "Niko1221", "", AutoEngineInstallManagedSetup, strataRelURL)
		b.SourceURL, b.ExpectedSHA256, b.FeedURL = termURL, spec.sha256, StrataPinnedFeed+"/strata-feed.json"
		return b
	default:
		return manual("", "", "", "", "no auto-installable engine build for family "+res.Family)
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
	v, ok := knownArchiveBytesByURL[rawURL]
	return pick(ok, &v, nil)
}
func parseRuntimeSpecs(engineURL string, hasProfile bool, rawSpecs []RuntimeSourceSpec, urls, shas []string) ([]runtimeArchiveSpec, error) {
	if len(rawSpecs) == 0 {
		if (len(urls) == 0 && len(shas) > 0) || (len(shas) > 0 && len(shas) != len(urls)) {
			return nil, prepErr("invalid_input")
		}
		for i, u := range urls {
			sha := ""
			if i < len(shas) {
				sha = shas[i]
			}
			rawSpecs = append(rawSpecs, RuntimeSourceSpec{u, sha})
		}
	}
	specs := make([]runtimeArchiveSpec, 0, len(rawSpecs))
	for _, rs := range rawSpecs {
		parsed, e1 := parseEngineSource(rs.URL)
		sha, e2 := validateSHA256(rs.ExpectedSHA256)
		if err := cmp.Or(e1, e2); err != nil {
			return nil, err
		}
		specs = append(specs, runtimeArchiveSpec{parsed, sha, knownArchiveBytes(parsed.URL)})
	}
	if hasProfile && len(specs) > 1 {
		return nil, prepErr("invalid_input")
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
				s, ok := it.(string)
				if !ok {
					return nil, prepErr("invalid_input")
				}
				out[i] = s
			}
			return out, nil
		}
		return nil, prepErr("invalid_input")
	}
	var rawSpecs []RuntimeSourceSpec
	addMap := func(e map[string]any) error {
		sha := ""
		for _, k := range []string{"expected_sha256", "sha256"} {
			if v := e[k]; v != nil {
				s, ok := v.(string)
				if !ok {
					return prepErr("invalid_input")
				}
				if s != "" {
					sha = s
					break
				}
			}
		}
		rawSpecs = append(rawSpecs, RuntimeSourceSpec{cmp.Or(strVal(e, "source_url"), strVal(e, "url")), sha})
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
			if err := addMap(m); err != nil {
				return nil, err
			}
		}
	case []any:
		for _, it := range v {
			switch e := it.(type) {
			case string:
				rawSpecs = append(rawSpecs, RuntimeSourceSpec{URL: e})
			case RuntimeSourceSpec:
				rawSpecs = append(rawSpecs, e)
			case map[string]any:
				if err := addMap(e); err != nil {
					return nil, err
				}
			default:
				return nil, prepErr("invalid_input")
			}
		}
	default:
		return nil, prepErr("invalid_input")
	}
	urls, e1 := toStrings(params["runtime_source_url"])
	shas, e2 := toStrings(params["runtime_expected_sha256"])
	if err := cmp.Or(e1, e2); err != nil {
		return nil, err
	}
	rp, hasRP := params["runtime_profile"]
	sRP, isStr := rp.(string)
	return parseRuntimeSpecs(strVal(params, "source_url"), hasRP && rp != nil && (!isStr || sRP != ""), rawSpecs, urls, shas)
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
			cand = pick(len(specs) == 1, spec.source.Filename+".runtime.part", fmt.Sprintf("runtime_%02d_%s.part", idx, spec.source.Filename))
		}
		used[cand], names = true, append(names, cand)
	}
	return names
}
func ExpectedEnginePartNames(params map[string]any) ([]string, error) {
	source, e1 := parseEngineSource(strVal(params, "source_url"))
	specs, e2 := parseParamsRuntimeSpecs(params)
	if err := cmp.Or(e1, e2); err != nil {
		return nil, err
	}
	parts := append([]string{source.Filename + ".part"}, runtimePartNames(source.Filename+".part", specs)...)
	sort.Strings(parts)
	return parts, nil
}
func buildTier2MirrorIndex(seeds []tier2AssetSeed) engineMirrorIndex {
	byUpstream, wheelsByURL, out := make(map[string]tier2AssetSeed, len(seeds)), make(map[string]tier2AssetSeed, 6), make([]tier2AssetSeed, 0, len(seeds))
	for _, s := range seeds {
		s.sha256 = normLower(s.sha256)
		if s.filename == "" {
			if src, err := parseEngineSource(s.upstreamURL); err == nil && src.Filename != "" {
				s.filename = src.Filename
			} else if u, err := url.Parse(s.upstreamURL); err == nil {
				dec, dErr := url.PathUnescape(path.Base(u.Path))
				s.filename = pick(dErr == nil && dec != "" && dec != "." && dec != "/", dec, path.Base(u.Path))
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
	winRT := pinnedWinArchives["runtime"]
	return []tier2AssetSeed{
		directLlama(prismLlamaDirect["darwin/arm64:cpu"], prismLlamaRelID, "darwin/arm64", 13217281),
		directLlama(prismLlamaDirect["darwin/amd64:cpu"], prismLlamaRelID, "darwin/amd64", 12636129),
		directLlama(prismLlamaDirect["linux/amd64:cpu"], prismLlamaRelID, "linux/amd64", 19834002),
		directLlama(prismLlamaDirect["linux/amd64:cuda"], prismLlamaRelID, "linux/amd64", 227998718),
		{"engine-linux-arm64", "llama-cpp", prismLlamaRelID, "linux/arm64", "engine", "", prismLlamaDLDir + "llama-prism-b12232-f702476-bin-ubuntu-arm64.tar.gz", "fd96b0a238c8efe51abfe1f27d025d83db80583761efa860c2ac3faab5f0b3de", 15091998},
		directLlama(prismLlamaDirect["windows/amd64:cpu"], prismLlamaWinRelID, "windows/amd64", pinnedWinArchives["cpu"].bytes),
		directLlama(prismLlamaDirect["windows/amd64:cuda"], prismLlamaWinRelID, "windows/amd64", pinnedWinArchives["cuda"].bytes),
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
	u, err := url.Parse(t)
	if !isCleanASCIIURLText(t) || strings.ContainsAny(t, "?#@") || err != nil || u.User != nil || u.Host == "" || strings.HasSuffix(u.Host, ":") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	scheme, host, portStr := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	_, portOK := parsePortSpec(portStr)
	cleanPath := strings.TrimRight(u.Path, "/")
	if host == "" || (scheme != "https" && !(scheme == "http" && isLoopbackHost(host))) || (portStr != "" && !portOK) || (cleanPath != "" && hasBadPathSegs(strings.TrimPrefix(cleanPath, "/"))) {
		return "", false
	}
	return scheme + "://" + formatHostPort(host, portStr) + cleanPath, true
}
func BuildTier2MirrorManifest(mirrorBase string) EngineMirrorManifest {
	base := DefaultEngineMirrorBase
	if t := strings.TrimSpace(mirrorBase); t != "" {
		norm, ok := ValidateEngineMirrorBase(t)
		base = pick(ok, norm, strings.TrimRight(t, "/"))
	}
	assets, total := make([]EngineMirrorAsset, 0, len(tier2MirrorRegistry.seeds)), int64(0)
	for _, s := range tier2MirrorRegistry.seeds {
		r2Key := engineMirrorBlobPfx + "/" + s.sha256 + "/" + s.filename
		assets, total = append(assets, EngineMirrorAsset{s.id, s.family, s.releaseID, s.platform, s.role, s.filename, s.upstreamURL, r2Key, base + "/" + r2Key, s.sha256, s.bytes}), total+s.bytes
	}
	return EngineMirrorManifest{EngineMirrorSchemaVersion, EngineMirrorTier2, base, total, assets, []string{}}
}
func lookupSeedInMap(m map[string]tier2AssetSeed, rawURL string) (tier2AssetSeed, bool) {
	if t := strings.TrimSpace(rawURL); t != "" {
		if s, ok := m[t]; ok {
			return s, true
		}
		if parsed, err := parseEngineSource(t); err == nil {
			s, ok := m[parsed.URL]
			return s, ok
		}
	}
	return tier2AssetSeed{}, false
}
func resolveEngineMirrorURL(upstreamURL, expectedSHA256 string) (string, bool) {
	rawBase := strings.TrimSpace(os.Getenv(EngineMirrorBaseEnvVar))
	base, enabled := DefaultEngineMirrorBase, true
	if slices.Contains([]string{"off", "disabled", "none"}, strings.ToLower(rawBase)) {
		enabled = false
	} else if rawBase != "" {
		base, enabled = ValidateEngineMirrorBase(rawBase)
	}
	sha := normLower(expectedSHA256)
	seed, ok := lookupSeedInMap(tier2MirrorRegistry.byUpstream, upstreamURL)
	if !sha256RE.MatchString(sha) || !enabled || !ok || seed.sha256 != sha {
		return "", false
	}
	mirrorURL := base + "/" + engineMirrorBlobPfx + "/" + seed.sha256 + "/" + seed.filename
	return mirrorURL, mirrorURL != strings.TrimSpace(upstreamURL)
}
func HasPinnedTier2Wheel(specs []string) bool {
	return slices.ContainsFunc(specs, func(spec string) bool { _, ok := lookupSeedInMap(tier2MirrorRegistry.wheelsByURL, spec); return ok })
}
func StagePinnedWheels(ctx context.Context, wheelURLs []string, stageDir string, opts StagePinnedWheelsOptions) ([]string, error) {
	if len(wheelURLs) == 0 {
		return nil, nil
	}
	out := slices.Clone(wheelURLs)
	if !HasPinnedTier2Wheel(out) {
		return out, nil
	}
	err := errIf(strings.TrimSpace(stageDir) == "" || opts.Timeout < 0, "invalid_input")
	tryDo(&err, func() error { return wrapDiskErr(os.MkdirAll(stageDir, 0o700)) })
	timeout := cmp.Or(opts.Timeout, defaultUVInstallTimeout)
	client, closeClient := tryGet2(&err, func() (*HTTPClient, func(), error) {
		return acquireHTTPClient(opts.Client, opts.ProxyOrigin, "", false, timeout)
	})
	if err != nil {
		return nil, err
	}
	defer closeClient()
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
	if !ok || prep == nil || slices.Contains([]string{"io_error", "invalid_input", "invalid_proxy_origin", "output_exists"}, prep.Reason) {
		return false
	}
	stage, cause := strVal(prep.Details, "failure_stage"), strVal(prep.Details, "failure_cause")
	return stage != "disk_write" && !slices.Contains([]string{"io_error", "disk_full", "permission_denied"}, cause) &&
		(stage == "download_open" || stage == "download_body" || stage == "verify")
}
func IsWheelStageNetworkError(ctx context.Context, err error) bool {
	prep, ok := errors.AsType[*PreparationError](err)
	return shouldFallbackFromEngineMirror(ctx, err) && ok && prep != nil && slices.Contains([]string{"download_open", "download_body"}, strVal(prep.Details, "failure_stage"))
}
