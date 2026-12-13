package provisioning

import (
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"inferyard/internal/engines"
)

const (
	// DefaultManagedVenvPython is the pinned Python minor used for managed venv engines.
	DefaultManagedVenvPython = "3.12"

	// Pinned mlx-lm wheel metadata (macOS Apple Silicon).
	MLXLMVersion           = "0.32.2"
	MLXLMWheelFilename     = "mlx_lm-0.32.2-py3-none-any.whl"
	MLXLMWheelURL          = "https://files.pythonhosted.org/packages/d1/4f/000eefdeb41388782b47e7f39904cf2d9e7e49a60df5e172097c358dba8e/mlx_lm-0.32.2-py3-none-any.whl"
	MLXLMWheelSHA256       = "5c0991248cfff5872503d74f466d2532dd8cb7fb3670cb9be7a06d7305dadc04"
	MLXLMWheelBytes  int64 = 546040

	// Pinned mlx runtime wheel metadata (required >=0.32.4 by mlx-vlm 0.8.4).
	MLXRuntimeVersion           = "0.32.4"
	MLXRuntimeWheelFilename     = "mlx-0.32.4-cp312-cp312-macosx_15_0_arm64.whl"
	MLXRuntimeWheelURL          = "https://files.pythonhosted.org/packages/6d/92/7a999dcf6460525a31e555905cdca2f835ec0d786c528e969e04cd00d158/mlx-0.32.4-cp312-cp312-macosx_15_0_arm64.whl"
	MLXRuntimeWheelSHA256       = "f0604cb3015091f285c79c7b7dbfcabcfa9948248728c7bab6e0263513c3d3fe"
	MLXRuntimeWheelBytes  int64 = 667599

	// Pinned mlx-vlm wheel metadata (required for Qwen4 MLX / qwen4_moe serving).
	MLXVLMVersion          = engines.MinMLXVLMVersion
	MLXVLMWheelFilename    = "mlx_vlm-0.8.4-py3-none-any.whl"
	MLXVLMWheelURL         = "https://files.pythonhosted.org/packages/45/0e/dec0256c4f14ad3dd09a063da7d70336a21ef2f32d10be7f68f2eba0e91c/mlx_vlm-0.8.4-py3-none-any.whl"
	MLXVLMWheelSHA256      = "0cd209b4917207dbbb60cfd8fb51ab5c48de3fd8410975c023f983c223acbe17"
	MLXVLMWheelBytes int64 = 4040174

	// Pinned vLLM wheel metadata.
	VLLMVersion                = "0.31.0"
	VLLMDarwinWheelURL         = "https://github.com/vllm-project/vllm/releases/download/v0.31.0/vllm-0.31.0%2Bcpu-cp312-cp312-macosx_11_0_arm64.whl"
	VLLMDarwinWheelSHA256      = "21378516a51ff15029f71168e827b94660e21b39484eb52277166f01ac7dd686"
	VLLMDarwinWheelBytes int64 = 29500084
	VLLMMetalWheelURL          = "https://github.com/vllm-project/vllm-metal/releases/download/v0.31.0/vllm_metal-0.31.0-cp312-cp312-macosx_15_0_arm64.whl"
	VLLMMetalWheelSHA256       = "e2ab31296f8c42d8b65c8d5f5490f160087d1070178444870a5672e44aaacf6e"
	VLLMMetalWheelBytes  int64 = 4290205

	// Pinned oMLX wheel metadata.
	OMLXVersion          = "0.8.5"
	OMLXWheelURL         = "https://github.com/jundot/omlx/releases/download/v0.8.5/omlx-0.8.5-cp312-cp312-macosx_15_0_universal2.whl"
	OMLXWheelSHA256      = "97b89298d279ee1cad8b501cea2da539cce828d95f7faace339030a921a907cf"
	OMLXWheelBytes int64 = 41764404

	// Pinned upstream llama.cpp b12973 metadata.
	UpstreamLlamaB12973Version     = "b12973"
	UpstreamLlamaB12973Revision    = "b12973-59b716523"
	UpstreamLlamaB12973ReleaseID   = "llama-cpp-upstream-b12973"
	UpstreamLlamaB12973ReleaseURL  = "https://github.com/ggml-org/llama.cpp/releases/tag/b12973"
	UpstreamLlamaB12973DownloadDir = "https://github.com/ggml-org/llama.cpp/releases/download/b12973/"

	// Pinned PrismML llama.cpp metadata.
	PrismLlamaMacLinuxVersion     = "prism-b12232-f702476"
	PrismLlamaMacLinuxReleaseID   = "llama-cpp-prism-b12232"
	PrismLlamaMacLinuxReleaseURL  = "https://github.com/PrismML-Eng/llama.cpp/releases/tag/prism-b12232-f702476"
	PrismLlamaMacLinuxDownloadDir = "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b12232-f702476/"
	PrismLlamaWinVersion          = pinnedWinRelease
	PrismLlamaWinReleaseID        = "llama-cpp-prism-b10743"
	PrismLlamaWinReleaseURL       = "https://github.com/PrismML-Eng/llama.cpp/releases/tag/" + pinnedWinRelease

	// Pinned NInfer 0.19.ninfer1 metadata.
	NInferVersion     = "0.19.ninfer1"
	NInferReleaseID   = "ninfer-0.19.ninfer1"
	NInferReleaseURL  = "https://github.com/kvmem/kvmem/releases/tag/v0.19.1"
	NInferDownloadDir = "https://github.com/kvmem/kvmem/releases/download/v0.19.1/kvmem-v0.19.1-windows-x64-nvidia-"

	// Pinned PolyStrata and Strata versions.
	PolystrataPinnedVersion    = "v0.2.20-poly.5"
	PolystrataPinnedReleaseID  = "polystrata-v0.2.20-poly.5"
	PolystrataPinnedReleaseURL = "https://github.com/simplexai-labs/PolyStrata/releases/tag/v0.2.20-poly.5"
	StrataPinnedReleaseID      = "strata-v0.2.26"
	StrataPinnedReleaseURL     = "https://github.com/Niko1221/Strata/releases/tag/v0.2.26"
)

type pinnedDirectArchive struct {
	buildID string
	variant string
	url     string
	sha256  string
	profile string
}

var (
	upstreamLlamaB12973Direct = map[string]pinnedDirectArchive{
		"darwin/arm64:cpu": {
			buildID: "engine-upstream-b12973-macos-arm64",
			variant: "Metal / CPU",
			url:     UpstreamLlamaB12973DownloadDir + "llama-b12973-bin-macos-arm64.tar.gz",
			sha256:  "532a020383a8f6a6431a5ea84bf8c65e5cfa8e6be6a89d1f6ef40d5a283b366e",
		},
		"linux/amd64:cpu": {
			buildID: "engine-upstream-b12973-linux-x64",
			variant: "CPU",
			url:     UpstreamLlamaB12973DownloadDir + "llama-b12973-bin-ubuntu-x64.tar.gz",
			sha256:  "ab43171d0d7abe93d89c5eb87f4e0979ed1f576a151e60ffda3562d6fd347b04",
		},
		"linux/amd64:cuda": {
			buildID: "engine-upstream-b12973-linux-cuda-x64",
			variant: "CUDA 12.8",
			url:     UpstreamB12973LinuxCUDA128URL,
			sha256:  "82b3f9079add7d141315bb194bd8b2e875b8c00f1960f9e16227be2a38733f36",
		},
	}

	prismLlamaDirect = map[string]pinnedDirectArchive{
		"darwin/arm64:cpu": {
			buildID: "engine-macos-arm64",
			variant: "Metal / CPU",
			url:     PrismLlamaMacLinuxDownloadDir + "llama-prism-b12232-f702476-bin-macos-arm64.tar.gz",
			sha256:  "d39332891793dfcaf690ed86a783bd3eda30c5a855c453c179a197236243e19d",
		},
		"darwin/amd64:cpu": {
			buildID: "engine-macos-x64",
			variant: "CPU",
			url:     PrismLlamaMacLinuxDownloadDir + "llama-prism-b12232-f702476-bin-macos-x64.tar.gz",
			sha256:  "cd690318a3cc0418f723ceb31d162307835433d028cac371aaebebf16a2d9a58",
		},
		"linux/amd64:cpu": {
			buildID: "engine-linux-x64",
			variant: "CPU",
			url:     PrismLlamaMacLinuxDownloadDir + "llama-prism-b12232-f702476-bin-ubuntu-x64.tar.gz",
			sha256:  "c768a086d35baebcd836c68d4eeecf12c5221b6c6123aeed3c8d9b15e9dedbea",
		},
		"linux/amd64:cuda": {
			buildID: "engine-linux-cuda-x64",
			variant: "CUDA 12.8",
			url:     PrismLinuxCUDA128URL,
			sha256:  "5aeef1a6c543765a488920a771c4cde0931b95f4cb52dfa9aa3c7e0e106d329f",
		},
		"windows/amd64:cpu": {
			buildID: "engine-windows-x64",
			variant: "CPU",
			url:     pinnedWinBaseURL + pinnedWinArchives["cpu"].name,
			sha256:  pinnedWinArchives["cpu"].sha256,
			profile: pinnedWinRelease + "-win-cpu-x64",
		},
		"windows/amd64:cuda": {
			buildID: "engine-windows-cuda-x64",
			variant: "CUDA 12.4",
			url:     pinnedWinBaseURL + pinnedWinArchives["cuda"].name,
			sha256:  pinnedWinArchives["cuda"].sha256,
			profile: pinnedWinRelease + "-win-cuda-12.4-x64",
		},
	}

	ninferWinCUDADirect = map[string]pinnedDirectArchive{
		"40": {
			buildID: "engine-ninfer-win-cuda-rtx40-x64",
			variant: "CUDA 13.2 · RTX 40 (sm_89)",
			url:     NInferDownloadDir + "40-unified.zip",
			sha256:  "9af7f0e7c51a77c452b66e176d9ae50a7a5c13f1bafc3dd242fb86395a796ecd",
		},
		"50": {
			buildID: "engine-ninfer-win-cuda-rtx50-x64",
			variant: "CUDA 13.2 · RTX 50 (sm_120)",
			url:     NInferDownloadDir + "50-unified.zip",
			sha256:  "822b18bd904e3b04a015c56cc0ca4aaef04499e3e801548dd9cd9e2656528854",
		},
		"30": {
			buildID: "engine-ninfer-win-cuda-rtx30-x64",
			variant: "CUDA 13.2 · RTX 30 (sm_86)",
			url:     NInferDownloadDir + "30-unified.zip",
			sha256:  "9dbfdcf1e893cd60ba05a7f8b5a60522a472c1a2a5772bcbcfcf6a2650c0ea9c",
		},
		"20": {
			buildID: "engine-ninfer-win-cuda-rtx20-x64",
			variant: "CUDA 13.2 · RTX 20 (sm_75)",
			url:     NInferDownloadDir + "20-unified.zip",
			sha256:  "98afb7e9d851cda935b440a9d2a9bbf74cdedc5754ce01aee358187447f46f20",
		},
	}

	polystrataPinnedPrebuiltByPlatform = map[string]struct {
		buildID string
		variant string
		backend string
		url     string
		sha256  string
	}{
		"darwin/arm64": {
			buildID: "engine-polystrata-macos-arm64",
			variant: "Apple Silicon (Metal)",
			backend: "metal",
			url:     "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-macos-arm64-f05645dc3b8f77a0.tar.gz",
			sha256:  "8d71039a152699770d402d32f94925a0b9e00d50479c92689f3ed8d9ff5505b5",
		},
		"linux/amd64": {
			buildID: "engine-polystrata-linux-x64",
			variant: "NVIDIA CUDA",
			backend: "cuda",
			url:     "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-linux-x64-cuda13-f05645dc3b8f77a0.tar.gz",
			sha256:  "780bf3d2314dae06e9f42d459e7dfe2a2e476a0459a766fc8ac2410932df98bc",
		},
		"windows/amd64": {
			buildID: "engine-polystrata-win-x64",
			variant: "NVIDIA CUDA",
			backend: "cuda",
			url:     "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-windows-x64-adf95bbb55348db7.zip",
			sha256:  "e019563d6945737b75228b6e04d5cde5a33730c7ebfbd791a0d8f368688f5724",
		},
	}
)

// ManagedVenvInstallWheelURLs returns the pinned wheel URLs installed for a fresh
// managed Python venv of the given engine family on macOS Apple Silicon.
func ManagedVenvInstallWheelURLs(family string) []string {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "mlx-lm":
		return []string{MLXLMWheelURL, MLXRuntimeWheelURL, MLXVLMWheelURL}
	case "vllm":
		return []string{VLLMDarwinWheelURL, VLLMMetalWheelURL}
	case "omlx":
		return []string{OMLXWheelURL}
	default:
		return nil
	}
}

// ManagedVenvInstallPackages returns extra pip/uv package requirements installed
// alongside ManagedVenvInstallWheelURLs for a managed Python venv of family.
// For mlx-lm it includes tiktoken, required by custom tokenizers such as Qwen4
// (tokenization_qwen4.py / Qwen4Tokenizer).
func ManagedVenvInstallPackages(family string) []string {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "mlx-lm":
		return []string{"tiktoken"}
	default:
		return nil
	}
}

// ManagedVenvUpgradePackages returns the pip/uv package requirement specs for
// upgrading a managed venv engine. For mlx-lm it always includes mlx-vlm>=0.8.4
// and companion packages (such as tiktoken) so upgraded venvs can serve Qwen4
// MLX models without an extra repair step.
func ManagedVenvUpgradePackages(family, targetVersion string) []string {
	fam := strings.ToLower(strings.TrimSpace(family))
	if fam == "" {
		return nil
	}
	ver := strings.TrimPrefix(strings.TrimSpace(targetVersion), "v")
	primary := fam
	if ver != "" {
		primary = fam + "==" + ver
	}
	if fam == "mlx-lm" {
		return append([]string{primary, "mlx-vlm>=" + engines.MinMLXVLMVersion}, ManagedVenvInstallPackages(fam)...)
	}
	return []string{primary}
}

// MLXVLMRepairWheelURLs returns the pinned wheel URL(s) used to install or
// repair mlx-vlm inside an existing mlx-lm virtual environment.
func MLXVLMRepairWheelURLs() []string {
	return []string{MLXVLMWheelURL}
}

// MLXVLMRepairPackages returns companion pip/uv package requirements installed
// alongside MLXVLMRepairWheelURLs when repairing an existing mlx-lm venv.
func MLXVLMRepairPackages() []string {
	return ManagedVenvInstallPackages("mlx-lm")
}

var pyDistNamePrefixRE = regexp.MustCompile(`^[A-Za-z0-9._-]+`)

func normalizePyDistName(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, ".", "-")
	return s
}

func wheelFileBase(spec string) string {
	if u, err := url.Parse(spec); err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
		return path.Base(u.Path)
	}
	return filepath.Base(spec)
}

func managedVenvSpecDistName(spec string) string {
	s := strings.TrimSpace(spec)
	if s == "" {
		return ""
	}
	if base := wheelFileBase(s); strings.HasSuffix(strings.ToLower(base), ".whl") {
		if m := receiptWheelNameRE.FindStringSubmatch(base); len(m) > 1 {
			return normalizePyDistName(m[1])
		}
		return ""
	}
	// Conditional PEP 508 markers (e.g. "; python_version < '3.12'") may skip
	// installation at runtime, so keep unconditional companion deps for uv to resolve.
	if strings.Contains(s, ";") {
		return ""
	}
	return normalizePyDistName(pyDistNamePrefixRE.FindString(s))
}

func mergeManagedVenvCompanionPackages(family string, wheels, pkgs []string) []string {
	companions := ManagedVenvInstallPackages(family)
	if len(companions) == 0 {
		return pkgs
	}
	seen := make(map[string]bool, len(wheels)+len(pkgs))
	for _, group := range [][]string{wheels, pkgs} {
		for _, spec := range group {
			if name := managedVenvSpecDistName(spec); name != "" {
				seen[name] = true
			}
		}
	}
	merged := append([]string(nil), pkgs...)
	for _, req := range companions {
		name := managedVenvSpecDistName(req)
		if name != "" && seen[name] {
			continue
		}
		merged = append(merged, req)
		if name != "" {
			seen[name] = true
		}
	}
	return merged
}

func linuxCUDA128RuntimeSources() []RuntimeSourceSpec {
	return []RuntimeSourceSpec{
		{URL: LinuxCUDA128CudartURL, ExpectedSHA256: LinuxCUDA128CudartSHA256},
		{URL: LinuxCUDA128CublasURL, ExpectedSHA256: LinuxCUDA128CublasSHA256},
	}
}

func winCUDA124RuntimeSources() []RuntimeSourceSpec {
	rt := pinnedWinArchives["runtime"]
	return []RuntimeSourceSpec{
		{URL: pinnedWinBaseURL + rt.name, ExpectedSHA256: rt.sha256},
	}
}
