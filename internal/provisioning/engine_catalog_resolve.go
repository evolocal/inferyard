package provisioning

import (
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"inferyard/internal/engines"
)

const qwen4MinLlamaBuild = 12969

// AutoEngineInstallMode describes how a resolved engine build can be installed.
type AutoEngineInstallMode string

const (
	AutoEngineInstallDirect       AutoEngineInstallMode = "direct_download"
	AutoEngineInstallManagedVenv  AutoEngineInstallMode = "managed_venv"
	AutoEngineInstallManagedSetup AutoEngineInstallMode = "managed_setup"
	AutoEngineInstallManual       AutoEngineInstallMode = "manual_only"
)

// AutoEngineResolveRequest provides model metadata and target host hardware
// capabilities used to select a compatible auto-installable engine build.
type AutoEngineResolveRequest struct {
	CatalogID       string
	Source          string
	Format          string
	Name            string
	Architecture    string
	PreferredEngine string
	Note            string
	GOOS            string
	GOARCH          string
	HasMetal        bool
	HasCUDA         bool
	GPUName         string
}

// AutoEngineBuildSpec describes the concrete auto-installable (or manual-only)
// engine artifact/venv specification for a target platform.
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

// AutoEngineResolution is the output of ResolveAutoInstallEngine.
type AutoEngineResolution struct {
	Family           string              `json:"family"`
	Format           string              `json:"format"`
	RequiresQwen4    bool                `json:"requires_qwen4,omitempty"`
	RequiresPrism    bool                `json:"requires_prism,omitempty"`
	RequiresMLXVLM   bool                `json:"requires_mlx_vlm,omitempty"`
	MinMLXVLMVersion string              `json:"min_mlx_vlm_version,omitempty"`
	Build            AutoEngineBuildSpec `json:"build"`
}

var (
	nvidiaRTXSeriesRE = regexp.MustCompile(`(?i)\brtx\s*(50|40|30|20)(?:\d{2}|\b)`)
	llamaBuildNumRE   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b(\d{4,6})(?:$|[^a-z0-9])`)
	llamaVerSemverRE  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])v?(\d+)\.(\d+)(?:\.(\d+))?(?:$|[^a-z0-9])`)
)

type manualBuildInfo struct {
	family, releaseID, version, dist, releaseURL string
}

var directoryAutoEngines = map[string]bool{
	"mlx-lm": true,
	"omlx":   true,
	"vllm":   true,
}

func resolveTargetPlatform(req AutoEngineResolveRequest) (string, bool) {
	goos := strings.ToLower(strings.TrimSpace(req.GOOS))
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.ToLower(strings.TrimSpace(req.GOARCH))
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	platform := goos + "/" + goarch
	return platform, req.HasMetal || platform == "darwin/arm64"
}

func modelRequiresMLXVLM(req AutoEngineResolveRequest) bool {
	return engines.ModelNeedsMLXVLMByMeta(req.CatalogID, req.Name, req.Architecture) ||
		engines.ModelNeedsMLXVLMByMeta("", req.Source, "") ||
		strings.Contains(strings.ToLower(req.Note), "mlx-vlm")
}

func resolveAutoBuildForFamily(platform string, req AutoEngineResolveRequest, res AutoEngineResolution) AutoEngineBuildSpec {
	switch res.Family {
	case "llama-cpp":
		return resolveLlamaAutoBuild(platform, req.HasCUDA, res.RequiresQwen4, res.RequiresPrism)
	case "mlx-lm":
		return resolveMLXLMAutoBuild(platform)
	case "omlx":
		return resolveOMLXAutoBuild(platform)
	case "vllm":
		return resolveVLLMAutoBuild(platform, req.HasCUDA)
	case "ninfer":
		return resolveNInferAutoBuild(platform, req.GPUName)
	case "polystrata":
		return resolvePolystrataAutoBuild(platform, req.HasCUDA)
	case "strata":
		return resolveStrataAutoBuild(platform)
	default:
		return manualAutoBuild(manualBuildInfo{family: res.Family}, platform, "no auto-installable engine build for family "+res.Family)
	}
}

// ResolveAutoInstallEngine selects the recommended engine family and concrete
// build specification for the requested model metadata and target machine.
func ResolveAutoInstallEngine(req AutoEngineResolveRequest) AutoEngineResolution {
	platform, hasMetal := resolveTargetPlatform(req)
	format := normalizeAutoModelFormat(req.Format, req.Source, req.Name)
	family := resolveAutoEngineFamily(format, req.PreferredEngine, platform, hasMetal)

	res := AutoEngineResolution{
		Family:         family,
		Format:         format,
		RequiresQwen4:  format == "gguf" && modelIsQwen4GGUF(req),
		RequiresPrism:  format == "gguf" && modelRequiresPrismGGUF(req),
		RequiresMLXVLM: format == "directory" && family == "mlx-lm" && modelRequiresMLXVLM(req),
	}
	if res.RequiresMLXVLM {
		res.MinMLXVLMVersion = engines.MinMLXVLMVersion
	}
	res.Build = resolveAutoBuildForFamily(platform, req, res)
	return res
}

func manualAutoBuild(info manualBuildInfo, platform, reason string) AutoEngineBuildSpec {
	return AutoEngineBuildSpec{
		Family: info.family, ReleaseID: info.releaseID, Version: info.version, Distribution: info.dist,
		Platform: platform, InstallMode: AutoEngineInstallManual,
		ManualOnly: true, ManualReason: reason, ReleaseURL: info.releaseURL,
	}
}

func normalizeAutoModelFormat(rawFormat, source, name string) string {
	switch f := strings.ToLower(strings.TrimSpace(rawFormat)); f {
	case "gguf", "directory", "ninfer", "strata_pack":
		return f
	}
	for _, sample := range []string{source, name} {
		low := strings.ToLower(strings.TrimSpace(sample))
		if low == "" {
			continue
		}
		if strings.HasSuffix(low, ".gguf") || strings.Contains(low, ".gguf?") {
			return "gguf"
		}
		if strings.HasSuffix(low, ".ninfer") || strings.Contains(low, ".ninfer?") {
			return "ninfer"
		}
		if strings.Contains(low, "/tree/") || strings.Contains(low, "mlx") {
			return "directory"
		}
	}
	return ""
}

func modelIsQwen4GGUF(req AutoEngineResolveRequest) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.Architecture)), "qwen4") {
		return true
	}
	hay := strings.ToLower(strings.Join([]string{req.CatalogID, req.Name, req.Source}, " "))
	return strings.Contains(hay, "qwen4") || strings.Contains(hay, "qwen-4")
}

func modelRequiresPrismGGUF(req AutoEngineResolveRequest) bool {
	hay := strings.ToLower(strings.Join([]string{req.CatalogID, req.Name, req.Source}, " "))
	return strings.Contains(hay, "ptq1_0") || strings.Contains(hay, "pq2_0") ||
		strings.Contains(hay, "ptq1-0") || strings.Contains(hay, "pq2-0")
}

func resolveDirectoryAutoFamily(pref, platform string, hasMetal bool) string {
	if directoryAutoEngines[pref] {
		return pref
	}
	if platform == "darwin/arm64" && hasMetal {
		return "mlx-lm"
	}
	return "vllm"
}

func resolveAutoEngineFamily(format, preferred, platform string, hasMetal bool) string {
	pref := strings.ToLower(strings.TrimSpace(preferred))
	if pref == "strata-poly" {
		pref = "polystrata"
	}
	switch format {
	case "gguf":
		if pref == "polystrata" {
			return "polystrata"
		}
		return "llama-cpp"
	case "directory":
		return resolveDirectoryAutoFamily(pref, platform, hasMetal)
	case "ninfer":
		return "ninfer"
	case "strata_pack":
		if pref == "strata" {
			return "strata"
		}
		return "polystrata"
	default:
		return pref
	}
}

func resolveUpstreamLlamaAutoBuild(platform, variantKey string, useCUDA, requiresQwen4 bool) (AutoEngineBuildSpec, bool) {
	if arch, ok := upstreamLlamaB12973Direct[variantKey]; ok {
		spec := AutoEngineBuildSpec{
			Family: "llama-cpp", ReleaseID: UpstreamLlamaB12973ReleaseID, BuildID: arch.buildID,
			Version: UpstreamLlamaB12973Version, Distribution: "ggml-org", Platform: platform,
			Variant: arch.variant, InstallMode: AutoEngineInstallDirect,
			ReleaseURL: UpstreamLlamaB12973ReleaseURL, SourceURL: arch.url, ExpectedSHA256: arch.sha256,
		}
		if useCUDA && platform == "linux/amd64" {
			spec.RuntimeSources = linuxCUDA128RuntimeSources()
		}
		return spec, true
	}
	if requiresQwen4 {
		info := manualBuildInfo{
			family: "llama-cpp", releaseID: UpstreamLlamaB12973ReleaseID,
			version: UpstreamLlamaB12973Version, dist: "ggml-org", releaseURL: UpstreamLlamaB12973ReleaseURL,
		}
		reason := "upstream llama.cpp b12973 (required for Qwen4 GGUF) has no direct auto-install build on " + platform
		return manualAutoBuild(info, platform, reason), true
	}
	return AutoEngineBuildSpec{}, false
}

func resolvePrismLlamaAutoBuild(platform, variantKey string, useCUDA bool) (AutoEngineBuildSpec, bool) {
	arch, ok := prismLlamaDirect[variantKey]
	if !ok {
		return AutoEngineBuildSpec{}, false
	}
	releaseID, ver, relURL := PrismLlamaMacLinuxReleaseID, PrismLlamaMacLinuxVersion, PrismLlamaMacLinuxReleaseURL
	if platform == "windows/amd64" {
		releaseID, ver, relURL = PrismLlamaWinReleaseID, PrismLlamaWinVersion, PrismLlamaWinReleaseURL
	}
	spec := AutoEngineBuildSpec{
		Family: "llama-cpp", ReleaseID: releaseID, BuildID: arch.buildID,
		Version: ver, Distribution: "PrismML", Platform: platform, Variant: arch.variant,
		InstallMode: AutoEngineInstallDirect, ReleaseURL: relURL,
		SourceURL: arch.url, ExpectedSHA256: arch.sha256, Profile: arch.profile,
	}
	if useCUDA {
		spec.RuntimeSources = prismLlamaCUDARuntimeSources(platform)
	}
	return spec, true
}

func prismLlamaCUDARuntimeSources(platform string) []RuntimeSourceSpec {
	switch platform {
	case "linux/amd64":
		return linuxCUDA128RuntimeSources()
	case "windows/amd64":
		return winCUDA124RuntimeSources()
	default:
		return nil
	}
}

func resolveLlamaAutoBuild(platform string, hasCUDA, requiresQwen4, requiresPrism bool) AutoEngineBuildSpec {
	useCUDA := hasCUDA && (platform == "linux/amd64" || platform == "windows/amd64")
	variantKey := platform + ":cpu"
	if useCUDA {
		variantKey = platform + ":cuda"
	}
	if !requiresPrism {
		if spec, ok := resolveUpstreamLlamaAutoBuild(platform, variantKey, useCUDA, requiresQwen4); ok {
			return spec
		}
	}
	if spec, ok := resolvePrismLlamaAutoBuild(platform, variantKey, useCUDA); ok {
		return spec
	}
	return manualAutoBuild(
		manualBuildInfo{family: "llama-cpp", releaseURL: UpstreamLlamaB12973ReleaseURL},
		platform, "no direct auto-install llama.cpp build available on "+platform,
	)
}

func resolveMLXLMAutoBuild(platform string) AutoEngineBuildSpec {
	relURL := "https://pypi.org/project/mlx-lm/" + MLXLMVersion + "/"
	if platform != "darwin/arm64" {
		return manualAutoBuild(manualBuildInfo{"mlx-lm", "mlx-lm-" + MLXLMVersion, MLXLMVersion, "PyPI", relURL}, platform, "mlx-lm requires Apple Silicon (darwin/arm64)")
	}
	return AutoEngineBuildSpec{
		Family: "mlx-lm", ReleaseID: "mlx-lm-" + MLXLMVersion, BuildID: "engine-mlx-lm-macos-arm64",
		Version: MLXLMVersion, Distribution: "PyPI", Platform: platform, Variant: "Python venv",
		InstallMode: AutoEngineInstallManagedVenv, ReleaseURL: relURL,
		Python: DefaultManagedVenvPython, WheelURLs: ManagedVenvInstallWheelURLs("mlx-lm"), Packages: ManagedVenvInstallPackages("mlx-lm"),
	}
}

func resolveOMLXAutoBuild(platform string) AutoEngineBuildSpec {
	relURL := "https://github.com/jundot/omlx/releases/tag/v" + OMLXVersion
	if platform != "darwin/arm64" {
		return manualAutoBuild(manualBuildInfo{"omlx", "omlx-" + OMLXVersion, OMLXVersion, "GitHub", relURL}, platform, "oMLX requires Apple Silicon (darwin/arm64)")
	}
	return AutoEngineBuildSpec{
		Family: "omlx", ReleaseID: "omlx-" + OMLXVersion, BuildID: "engine-omlx-macos-arm64",
		Version: OMLXVersion, Distribution: "GitHub", Platform: platform, Variant: "Python venv",
		InstallMode: AutoEngineInstallManagedVenv, ReleaseURL: relURL,
		Python: DefaultManagedVenvPython, WheelURLs: ManagedVenvInstallWheelURLs("omlx"),
	}
}

func resolveVLLMAutoBuild(platform string, hasCUDA bool) AutoEngineBuildSpec {
	relURL := "https://github.com/vllm-project/vllm/releases/tag/v" + VLLMVersion
	switch {
	case platform == "darwin/arm64":
		return AutoEngineBuildSpec{
			Family: "vllm", ReleaseID: "vllm-" + VLLMVersion, BuildID: "engine-vllm-macos-arm64",
			Version: VLLMVersion, Distribution: "GitHub", Platform: platform, Variant: "CPU + vllm-metal",
			InstallMode: AutoEngineInstallManagedVenv, ReleaseURL: relURL,
			Python: DefaultManagedVenvPython, WheelURLs: ManagedVenvInstallWheelURLs("vllm"),
		}
	case platform == "linux/amd64" && hasCUDA:
		return AutoEngineBuildSpec{
			Family: "vllm", ReleaseID: "vllm-" + VLLMVersion, BuildID: "engine-vllm-linux-x64",
			Version: VLLMVersion, Distribution: "GitHub", Platform: platform, Variant: "CUDA",
			InstallMode: AutoEngineInstallManagedVenv, ReleaseURL: relURL,
			Python: DefaultManagedVenvPython, Packages: []string{"vllm==" + VLLMVersion},
		}
	default:
		reason := "no auto-installable vLLM build available on " + platform
		if platform == "linux/amd64" && !hasCUDA {
			reason = "vLLM auto-install on linux/amd64 requires an NVIDIA CUDA GPU"
		}
		return manualAutoBuild(manualBuildInfo{"vllm", "vllm-" + VLLMVersion, VLLMVersion, "GitHub", relURL}, platform, reason)
	}
}

func resolveNInferAutoBuild(platform, gpuName string) AutoEngineBuildSpec {
	info := manualBuildInfo{"ninfer", NInferReleaseID, NInferVersion, "KVMem", NInferReleaseURL}
	if platform != "windows/amd64" {
		return manualAutoBuild(info, platform, "NInfer direct builds are only available on windows/amd64 with NVIDIA RTX 20/30/40/50 GPUs")
	}
	arch, ok := ninferWinCUDADirect[MatchNVIDIARTXSeries(gpuName)]
	if !ok {
		return manualAutoBuild(info, platform, "unable to match an NVIDIA RTX 20/30/40/50 GPU for NInfer auto-install")
	}
	return AutoEngineBuildSpec{
		Family: "ninfer", ReleaseID: NInferReleaseID, BuildID: arch.buildID,
		Version: NInferVersion, Distribution: "KVMem", Platform: platform, Variant: arch.variant,
		InstallMode: AutoEngineInstallDirect, ReleaseURL: NInferReleaseURL,
		SourceURL: arch.url, ExpectedSHA256: arch.sha256,
	}
}

func resolvePolystrataAutoBuild(platform string, hasCUDA bool) AutoEngineBuildSpec {
	pb, ok := polystrataPinnedPrebuiltByPlatform[platform]
	if !ok || (pb.backend == "cuda" && !hasCUDA) {
		reason := "no auto-installable PolyStrata build available on " + platform
		if ok && pb.backend == "cuda" && !hasCUDA {
			reason = "PolyStrata auto-install on " + platform + " requires an NVIDIA CUDA GPU"
		}
		info := manualBuildInfo{"polystrata", PolystrataPinnedReleaseID, PolystrataPinnedVersion, "simplexai-labs", PolystrataPinnedReleaseURL}
		return manualAutoBuild(info, platform, reason)
	}
	return AutoEngineBuildSpec{
		Family: "polystrata", ReleaseID: PolystrataPinnedReleaseID, BuildID: pb.buildID,
		Version: PolystrataPinnedVersion, Distribution: "simplexai-labs", Platform: platform, Variant: pb.variant,
		InstallMode: AutoEngineInstallManagedSetup, ReleaseURL: PolystrataPinnedReleaseURL,
		SourceURL: DefaultPolystrataSourceURL, ExpectedSHA256: DefaultPolystrataSourceSHA256,
		PrebuiltURL: pb.url, PrebuiltSHA256: pb.sha256, Backend: pb.backend,
	}
}

func resolveStrataAutoBuild(platform string) AutoEngineBuildSpec {
	termURL, spec, ok := DefaultStrataTerminal(platform)
	if !ok {
		info := manualBuildInfo{"strata", StrataPinnedReleaseID, StrataPinnedRelease, "Niko1221", StrataPinnedReleaseURL}
		return manualAutoBuild(info, platform, "no auto-installable Strata build available on "+platform)
	}
	return AutoEngineBuildSpec{
		Family: "strata", ReleaseID: StrataPinnedReleaseID, BuildID: "engine-strata-" + strings.ReplaceAll(platform, "/", "-"),
		Version: StrataPinnedRelease, Distribution: "Niko1221", Platform: platform,
		InstallMode: AutoEngineInstallManagedSetup, ReleaseURL: StrataPinnedReleaseURL,
		SourceURL: termURL, ExpectedSHA256: spec.SHA256, FeedURL: StrataPinnedFeed + "/strata-feed.json",
	}
}

// MatchNVIDIARTXSeries extracts "20", "30", "40", or "50" from an NVIDIA GPU label.
func MatchNVIDIARTXSeries(gpuName string) string {
	m := nvidiaRTXSeriesRE.FindStringSubmatch(strings.TrimSpace(gpuName))
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

func parsePositiveLlamaBuildNum(s string) (int, bool) {
	m := llamaBuildNumRE.FindStringSubmatch(s)
	if len(m) != 2 {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil && n > 0
}

func parseLlamaSemver(s string) (int, int, bool) {
	m := llamaVerSemverRE.FindStringSubmatch(s)
	if len(m) < 3 {
		return 0, 0, false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	return maj, min, err1 == nil && err2 == nil
}

// LlamaVersionSupportsQwen4 reports whether any candidate llama.cpp version or
// path string indicates build b12969+ or release v1.2+ (required for Qwen4 GGUF).
func LlamaVersionSupportsQwen4(candidates ...string) bool {
	for _, raw := range candidates {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if n, ok := parsePositiveLlamaBuildNum(s); ok {
			return n >= qwen4MinLlamaBuild
		}
		if strings.Contains(strings.ToLower(s), "prism") {
			continue
		}
		if maj, min, ok := parseLlamaSemver(s); ok {
			return maj > 1 || (maj == 1 && min >= 2)
		}
	}
	return false
}
