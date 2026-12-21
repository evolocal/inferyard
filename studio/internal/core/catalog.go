package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"inferyard/internal/catalog"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

type (
	CatalogKind           string
	EngineAcquireMode     string
	ReleaseChannel        string
	CatalogRuntimeArchive struct {
		URL, SHA256 string
		Bytes       int64
	}
	EngineArtifact struct {
		Role, Label, Version, Filename, URL, SHA256 string
		Bytes                                       int64
	}
	EngineManagedVenvSpec struct {
		Python              string
		Packages, WheelURLs []string
	}
	EnginePlatformBuild struct {
		ID, Platform, Variant, Profile, InstallCommand, Note string
		AcquireMode                                          EngineAcquireMode
		Artifacts                                            []EngineArtifact
		ManagedSpec                                          *EngineManagedVenvSpec
	}
	EngineRelease struct {
		ID, Version, Revision, Distribution, ReleaseURL string
		Channel                                         ReleaseChannel
		Recommended                                     bool
		Builds                                          []EnginePlatformBuild
	}
	EngineFamilyCatalog struct {
		ID, Name, Description, ModelFormat, HomepageURL, ReleasesURL string
		SupportsWizard, ExternalApp                                  bool
		Releases                                                     []EngineRelease
	}
	EngineCatalogProvider interface {
		FamilyID() string
		Catalog() EngineFamilyCatalog
	}
	StaticEngineProvider  struct{ Family EngineFamilyCatalog }
	EngineCatalogRegistry struct {
		order    []string
		families map[string]EngineFamilyCatalog
	}
	CatalogEntry struct {
		ID, Format, Title, Family, Publisher, Architecture, Parameters, Quantization, HomepageURL, Summary, URL, MirrorLabel, MirrorURL, SHA256, Profile, RuntimeURL, RuntimeSHA256, Revision, Platform, PolystrataFamily, PolystrataModel, Reason, Note string
		Kind                                                                                                                                                                                                                                             CatalogKind
		RecommendedContext, MinRAMBytes, Bytes, RuntimeBytes                                                                                                                                                                                             int64
		RuntimeArchives                                                                                                                                                                                                                                  []CatalogRuntimeArchive
	}
	EngineSpeedRecord struct {
		Measurement     *catalog.RawEvidence `json:"-"`
		binaryPath      string
		Engine          string   `json:"engine"`
		TokensPerSecond float64  `json:"tokens_per_second"`
		TTFTMs          *float64 `json:"ttft_ms,omitempty"`
		ReportRef       string   `json:"report_ref"`
		Exclusivity     string   `json:"exclusivity,omitempty"`
		CreatedAt       string   `json:"created_at,omitempty"`
	}
	ModelEvidenceSummary struct {
		samples       []EngineSpeedRecord
		targetContext int64
		Model         string              `json:"model"`
		Best          *EngineSpeedRecord  `json:"best,omitempty"`
		ByEngine      []EngineSpeedRecord `json:"by_engine,omitempty"`
	}
)

const (
	CatalogEngine, CatalogModel                                                                                                     CatalogKind       = "engine", "model"
	EngineAcquireDirect, EngineAcquireManagedSetup, EngineAcquireManagedVenv, EngineAcquireManualArchive, EngineAcquireExternalPage EngineAcquireMode = "direct_download", "managed_setup", "managed_venv", "manual_archive", "external_page"
	ReleaseStable, ReleaseLatest, ReleasePreRelease, ReleaseSnapshot                                                                ReleaseChannel    = "stable", "latest", "prerelease", "snapshot"
	catalogEngineBase, catalogEngineWindowsBase, catalogEngineUpstreamB12973Base                                                                      = "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b12232-f702476/", "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b10743-adfffbe/", "https://github.com/ggml-org/llama.cpp/releases/download/b12973/"
	StrataCatalogVersion, strataCatalogDownload                                                                                                       = "v0.2.26", "https://github.com/Niko1221/Strata/releases/download/v0.2.26/"
)

var (
	liveCatalogGen                                           atomic.Uint64
	liveCatalogMu, cachedCatalogMu                           sync.RWMutex
	liveCatalogSnapshot                                      *inferyard.ModelCatalogSnapshot
	cachedCatalogKey, cachedCatalogSource, bundledBundlePath string
	cachedCatalogRaw                                         *catalog.RawCatalog
	cachedEvidenceRaw                                        map[string][]catalog.RawEvidence
	bundledBundleFileOnce                                    sync.Once
	linuxCUDA128Cudart                                       = CatalogRuntimeArchive{"https://files.pythonhosted.org/packages/0d/9b/a997b638fcd068ad6e4d53b8551a7d30fe8b404d6f1804abf1df69838932/nvidia_cuda_runtime_cu12-12.8.90-py3-none-manylinux2014_x86_64.manylinux_2_17_x86_64.whl", "adade8dcbd0edf427b7204d480d6066d33902cab2a4707dcfc48a2d0fd44ab90", 954765}
	linuxCUDA128Cublas                                       = CatalogRuntimeArchive{"https://files.pythonhosted.org/packages/8f/b0/343560086301700f0009f8155413771e775e6e2af5bb8d73e2b895c08159/nvidia_cublas_cu12-12.8.5.5-py3-none-manylinux_2_27_x86_64.whl", "9dfc0b26e565683cb15b7e273a0757ea4237948291036710a41e42207eba3e0b", 594346061}
	winCUDA124Cudart                                         = CatalogRuntimeArchive{catalogEngineWindowsBase + "cudart-llama-bin-win-cuda-12.4-x64.zip", "8c79a9b226de4b3cacfd1f83d24f962d0773be79f1e7b75c6af4ded7e32ae1d6", 391443627}
	strataPinnedTerminals                                    = map[string]EngineArtifact{
		"darwin/arm64":  {Role: "engine", Version: StrataCatalogVersion, Filename: "strata-control-0.1.74-macos-arm64.tar.gz", Bytes: 43619808, SHA256: "2af3bf02d75b07cbc6f9ec0cea8fac41ffafb486ee0f50b91d7567affb8b1bc9"},
		"linux/amd64":   {Role: "engine", Version: StrataCatalogVersion, Filename: "strata-control-0.1.74.1-linux-x86_64.tar.gz", Bytes: 96458643, SHA256: "62de4006570bc270df2aae22432e78506812d99f9cfd2062d8d7d6798b12f7bd"},
		"windows/amd64": {Role: "engine", Version: StrataCatalogVersion, Filename: "strata-control-0.1.74.1-windows-x86_64.zip", Bytes: 63424306, SHA256: "ffc4848e65bacccc64487d9a1e0db330e5406edf2dfc8371828b916585f8cc68"},
	}
	evidenceEngineRules = []struct {
		key, display                 string
		tokens, binaryOnly, textOnly []string
	}{
		{"polystrata", "PolyStrata", []string{"polystrata", "strata-poly"}, nil, nil}, {"strata", "Strata", []string{"strata-q4-lite", "strata-v"}, []string{"/strata/"}, nil},
		{"ninfer", "NInfer", []string{"ninfer"}, nil, nil}, {"kvmem", "KVMem", []string{"kvmem"}, nil, nil},
		{"llama.cpp", "llama.cpp", []string{"llama-server", "llama.cpp", "llama-cpp"}, nil, []string{"llama_cpp", "prism_llama_server_v1", "llama_cpp_b11146_v1", "llama"}},
		{"omlx", "oMLX", []string{"omlx"}, nil, nil}, {"mlx-lm", "mlx-lm", []string{"mlx_lm", "mlx-lm"}, nil, []string{"mlx"}},
		{"vllm", "vLLM", []string{"vllm"}, nil, nil}, {"ollama", "Ollama", []string{"ollama"}, nil, nil},
	}
	catalogLabelKeys = map[string]string{
		"ch:stable": "core.engine_catalog.channel.stable", "ch:latest": "core.engine_catalog.channel.latest", "ch:prerelease": "core.engine_catalog.channel.prerelease", "ch:snapshot": "core.engine_catalog.channel.snapshot", "d:ggml-org": "core.engine_catalog.distribution.ggml_org", "d:prismml": "core.engine_catalog.distribution.prismml",
		"a:direct_download": "core.engine_catalog.acquire.direct", "a:managed_setup": "core.engine_catalog.acquire.managed_setup", "a:managed_venv": "core.engine_catalog.acquire.managed_venv", "a:manual_archive": "core.engine_catalog.acquire.manual_archive", "a:external_page": "core.engine_catalog.acquire.external_page", "f:directory": "core.engine_catalog.model_format.directory", "f:strata_pack": "core.engine_catalog.model_format.polystrata_pack", "f:strata": "core.engine_catalog.model_format.strata", "f:ninfer": "core.engine_catalog.model_format.ninfer",
	}
)

func (p StaticEngineProvider) FamilyID() string             { return p.Family.ID }
func (p StaticEngineProvider) Catalog() EngineFamilyCatalog { return clone(p.Family) }
func CatalogGeneration() uint64                             { return liveCatalogGen.Load() }
func CurrentPlatform() string                               { return runtime.GOOS + "/" + runtime.GOARCH }
func Catalog() []CatalogEntry                               { return append(catalogEngineEntries(), unifiedModelCatalogEntries()...) }
func CatalogCacheFingerprint() string                       { return catalog.CachedBundleFingerprint() }
func (e CatalogEntry) ModelScopeOnly() bool {
	return e.Kind == CatalogModel && e.Format != "strata_pack" && strings.TrimSpace(e.URL) == "" && strings.TrimSpace(e.MirrorURL) != ""
}
func (e CatalogEntry) DisplayName() string {
	return pickStr(e.SharesTitle(), e.Title+" · "+PlatformLabel(e.Platform), e.Title)
}
func CatalogEntryByID(id string) (CatalogEntry, bool) {
	return catalogFind(func(e CatalogEntry) bool { return e.ID == id })
}
func CatalogEntryByURL(u string) (CatalogEntry, bool) {
	return catalogFind(func(e CatalogEntry) bool { return u != "" && (e.URL == u || e.MirrorURL == u) })
}
func ReleaseChannelRank(ch ReleaseChannel) int {
	return cmp.Or(map[ReleaseChannel]int{ReleaseStable: 1, ReleaseLatest: 2, ReleasePreRelease: 3, ReleaseSnapshot: 4}[ch], 5) - 1
}
func (b EnginePlatformBuild) CanDirectDownloadOn(p string) bool {
	return b.AcquireMode == EngineAcquireDirect && (b.Platform == p || b.Platform == "any")
}
func (b EnginePlatformBuild) CanManagedVenvInstallOn(p string) bool {
	return b.AcquireMode == EngineAcquireManagedVenv && b.ManagedSpec != nil && (b.Platform == p || b.Platform == "any")
}
func IsPrismLlamaEngine(name, ver, dist string) bool {
	return containsAnySub(strings.ToLower(name+" "+ver+" "+dist), "prism")
}
func BundledCatalogData() (*catalog.RawCatalog, map[string][]catalog.RawEvidence) {
	doc, ev, _ := loadBestCatalogCached()
	return doc, ev
}
func CatalogVariantEngineFamily(v inferyard.ModelCatalogVariant) string {
	return pickStr(v.PolystrataFamily != "" || v.Engine == "strata-poly", inferyard.PolystrataFamily, v.Engine)
}
func (ev ModelEvidenceSummary) AtContext(ctx int64) ModelEvidenceSummary {
	ev.targetContext = ctx
	return ev
}
func NormalizeEvidenceEngineKey(raw string) string { k, _ := normalizeEvidenceEngine(raw); return k }
func ReportEngineDisplay(eng ReportEngine) string  { _, d := engineFromReportProfile(eng); return d }
func validReportSpeed(s *float64) bool             { return s != nil && *s > 0 && !math.IsInf(*s, 0) }
func trCat(k, fb string) string {
	return pickStr(catalogLabelKeys[k] != "", l10n.TR(catalogLabelKeys[k]), fb)
}
func ChannelLabel(ch ReleaseChannel) string       { return trCat("ch:"+string(ch), string(ch)) }
func DistributionLabel(d string) string           { return trCat("d:"+strings.ToLower(strings.TrimSpace(d)), d) }
func AcquireModeLabel(m EngineAcquireMode) string { return trCat("a:"+string(m), string(m)) }
func ModelFormatLabel(f string) string            { return trCat("f:"+f, pickStr(f == "gguf", "GGUF", f)) }
func BuildFallbackModelCatalogSnapshotFromDevice(raw json.RawMessage) inferyard.ModelCatalogSnapshot {
	repo, ev := BundledCatalogData()
	return catalog.RecommendCatalog(repo, ev, catalog.ExtractHardwareProfile(raw), catalog.RecommendOptions{SourceKind: "bundled"})
}
func (e CatalogEntry) AllRuntimeArchives() []CatalogRuntimeArchive {
	return pick(len(e.RuntimeArchives) > 0, slices.Clone(e.RuntimeArchives), pick(e.RuntimeURL != "", []CatalogRuntimeArchive{{e.RuntimeURL, e.RuntimeSHA256, e.RuntimeBytes}}, nil))
}
func (e CatalogEntry) Downloadable() bool {
	if e.Reason != "" {
		return false
	}
	if e.Kind == CatalogEngine {
		lower := strings.ToLower(e.URL)
		return (strings.Contains(lower, "/llama.cpp/releases/") || strings.Contains(lower, "/kvmem/kvmem/releases/")) && isEngineArchive(lower) && validEngineSource(e.URL)
	}
	if e.Kind != CatalogModel {
		return false
	}
	t := pickStr(e.ModelScopeOnly(), e.MirrorURL, e.URL)
	return pick(e.Format == "strata_pack", strings.TrimSpace(e.PolystrataFamily) != "" && strings.TrimSpace(e.PolystrataModel) != "", validSource(t) || (e.Format == "directory" && validDirectorySource(t)))
}
func (e CatalogEntry) SharesTitle() bool {
	n := 0
	for _, x := range Catalog() {
		n += pick(x.Kind == e.Kind && x.Title == e.Title, 1, 0)
	}
	return n > 1
}
func PlatformLabel(platform string) string {
	if osName, arch, ok := strings.Cut(platform, "/"); ok {
		return cmp.Or(map[string]string{"darwin": "macOS", "linux": "Linux", "windows": "Windows"}[osName], osName) + " " + pickStr(arch == "amd64", "x64", arch)
	}
	return pickStr(platform == "any", l10n.TR("core.catalog.platform.any"), platform)
}
func catalogFind(match func(CatalogEntry) bool) (CatalogEntry, bool) {
	cat := Catalog()
	if i := slices.IndexFunc(cat, match); i >= 0 {
		return cat[i], true
	}
	return CatalogEntry{}, false
}
func DefaultModelURL() string {
	for _, id := range []string{"model-qwen3-0.6b-q8", "model-smollm2-135m"} {
		if e, ok := CatalogEntryByID(id); ok && e.Downloadable() {
			return pickStr(e.ModelScopeOnly(), e.MirrorURL, e.URL)
		}
	}
	return ""
}

func catalogEngineEntries() []CatalogEntry {
	linuxCUDA, tr := []CatalogRuntimeArchive{linuxCUDA128Cudart, linuxCUDA128Cublas}, l10n.TR
	linuxCUDANote, linuxManual, manualReg, cudaPrep, pyVenv, ninferNote := tr("core.catalog.engine.linux_cuda.note"), tr("core.catalog.reason.linux_manual_engine"), tr("core.catalog.reason.manual_engine_register"), tr("core.catalog.reason.cuda_runtime_prepare"), tr("core.catalog.reason.python_wheel_venv"), tr("core.catalog.engine.ninfer_win_cuda.note")
	const b12232, b10743, b12973 = "prism-b12232-f702476", "prism-b10743-adfffbe", "b12973-59b716523"
	ce := func(id, title, fam, u string, bytes int64, sha, rev, plat, reason string) CatalogEntry {
		return CatalogEntry{ID: id, Kind: CatalogEngine, Title: title, Family: fam, URL: u, Bytes: bytes, SHA256: sha, Revision: rev, Platform: plat, Reason: reason}
	}
	entries := []CatalogEntry{
		ce("engine-macos-arm64", "llama-server", "llama-cpp", catalogEngineBase+"llama-prism-b12232-f702476-bin-macos-arm64.tar.gz", 13217281, "d39332891793dfcaf690ed86a783bd3eda30c5a855c453c179a197236243e19d", b12232, "darwin/arm64", ""), ce("engine-macos-x64", "llama-server", "llama-cpp", catalogEngineBase+"llama-prism-b12232-f702476-bin-macos-x64.tar.gz", 12636129, "cd690318a3cc0418f723ceb31d162307835433d028cac371aaebebf16a2d9a58", b12232, "darwin/amd64", ""),
		ce("engine-linux-x64", "llama-server", "llama-cpp", catalogEngineBase+"llama-prism-b12232-f702476-bin-ubuntu-x64.tar.gz", 19834002, "c768a086d35baebcd836c68d4eeecf12c5221b6c6123aeed3c8d9b15e9dedbea", b12232, "linux/amd64", ""), ce("engine-linux-arm64", "llama-server", "llama-cpp", catalogEngineBase+"llama-prism-b12232-f702476-bin-ubuntu-arm64.tar.gz", 15091998, "fd96b0a238c8efe51abfe1f27d025d83db80583761efa860c2ac3faab5f0b3de", b12232, "linux/arm64", linuxManual),
		{ID: "engine-linux-cuda-x64", Kind: CatalogEngine, Title: "llama-server · CUDA 12.8", Family: "llama-cpp", URL: catalogEngineBase + "llama-prism-b12232-f702476-bin-linux-cuda-12.8-x64.tar.gz", Bytes: 227998718, SHA256: "5aeef1a6c543765a488920a771c4cde0931b95f4cb52dfa9aa3c7e0e106d329f", RuntimeArchives: linuxCUDA, Revision: b12232, Platform: "linux/amd64", Note: linuxCUDANote},
		{ID: "engine-windows-x64", Kind: CatalogEngine, Title: "llama-server", Family: "llama-cpp", URL: catalogEngineWindowsBase + "llama-prism-b10743-adfffbe-bin-win-cpu-x64.zip", Bytes: 19441568, SHA256: "d0b3016c9cc4bc1385de68be034adee570277ba952dd94292ba3888b7f18cc44", Profile: "prism-b10743-adfffbe-win-cpu-x64", Revision: b10743, Platform: "windows/amd64"},
		{ID: "engine-windows-cuda-x64", Kind: CatalogEngine, Title: "llama-server · CUDA 12.4", Family: "llama-cpp", URL: catalogEngineWindowsBase + "llama-prism-b10743-adfffbe-bin-win-cuda-12.4-x64.zip", Bytes: 257322810, SHA256: "1b849f713bee42fda258de83770cd422e8f48dd631ce370eb0641f6458c69d87", Profile: "prism-b10743-adfffbe-win-cuda-12.4-x64", RuntimeURL: winCUDA124Cudart.URL, RuntimeBytes: winCUDA124Cudart.Bytes, RuntimeSHA256: winCUDA124Cudart.SHA256, Revision: b10743, Platform: "windows/amd64", Note: tr("core.catalog.engine.win_cuda.note")},
		ce("runtime-windows-cuda-cudart", tr("core.catalog.runtime.win_cuda.title"), "llama-cpp", winCUDA124Cudart.URL, winCUDA124Cudart.Bytes, winCUDA124Cudart.SHA256, b10743, "windows/amd64", cudaPrep),
		ce("engine-upstream-b12973-macos-arm64", "llama-server · b12973", "llama-cpp", catalogEngineUpstreamB12973Base+"llama-b12973-bin-macos-arm64.tar.gz", 17065928, "532a020383a8f6a6431a5ea84bf8c65e5cfa8e6be6a89d1f6ef40d5a283b366e", b12973, "darwin/arm64", ""), ce("engine-upstream-b12973-macos-x64", "llama-server · b12973", "llama-cpp", catalogEngineUpstreamB12973Base+"llama-b12973-bin-macos-x64.tar.gz", 12778121, "2a80b40f2e5aab0fea20d3bd06e9ab3cae88188d15dcc2d5957609b08b2365b3", b12973, "darwin/amd64", manualReg),
		ce("engine-upstream-b12973-linux-x64", "llama-server · b12973", "llama-cpp", catalogEngineUpstreamB12973Base+"llama-b12973-bin-ubuntu-x64.tar.gz", 23770836, "ab43171d0d7abe93d89c5eb87f4e0979ed1f576a151e60ffda3562d6fd347b04", b12973, "linux/amd64", ""), ce("engine-upstream-b12973-linux-arm64", "llama-server · b12973", "llama-cpp", catalogEngineUpstreamB12973Base+"llama-b12973-bin-ubuntu-arm64.tar.gz", 19311484, "465f5a667489d0f5505cafe40157e19b85d41cc1850cf3cac4d8e5189933d265", b12973, "linux/arm64", linuxManual),
		{ID: "engine-upstream-b12973-linux-cuda-x64", Kind: CatalogEngine, Title: "llama-server · b12973 · CUDA 12.8", Family: "llama-cpp", URL: catalogEngineUpstreamB12973Base + "llama-b12973-bin-ubuntu-cuda-12.8-x64.tar.gz", Bytes: 229761544, SHA256: "82b3f9079add7d141315bb194bd8b2e875b8c00f1960f9e16227be2a38733f36", RuntimeArchives: linuxCUDA, Revision: b12973, Platform: "linux/amd64", Note: linuxCUDANote},
		ce("engine-upstream-b12973-win-x64", "llama-server · b12973", "llama-cpp", catalogEngineUpstreamB12973Base+"llama-b12973-bin-win-cpu-x64.zip", 25598826, "617e10f8d9ad0029660fa2507c330e2141f98fb29c8712af6f4e4af7a2b3785f", b12973, "windows/amd64", manualReg),
		ce("runtime-linux-cuda-cudart", tr("core.catalog.runtime.linux_cuda_cudart.title"), "llama-cpp", linuxCUDA128Cudart.URL, linuxCUDA128Cudart.Bytes, linuxCUDA128Cudart.SHA256, "12.8.90", "linux/amd64", cudaPrep), ce("runtime-linux-cuda-cublas", tr("core.catalog.runtime.linux_cuda_cublas.title"), "llama-cpp", linuxCUDA128Cublas.URL, linuxCUDA128Cublas.Bytes, linuxCUDA128Cublas.SHA256, "12.8.5.5", "linux/amd64", cudaPrep),
		ce("engine-mlx-lm", "mlx-lm "+provisioning.MLXLMVersion, "mlx-lm", provisioning.MLXLMWheelURL, provisioning.MLXLMWheelBytes, provisioning.MLXLMWheelSHA256, provisioning.MLXLMVersion, "darwin/arm64", pyVenv), ce("runtime-mlx", "mlx "+provisioning.MLXRuntimeVersion, "mlx-lm", provisioning.MLXRuntimeWheelURL, provisioning.MLXRuntimeWheelBytes, provisioning.MLXRuntimeWheelSHA256, provisioning.MLXRuntimeVersion, "darwin/arm64", pyVenv),
		ce("runtime-mlx-vlm", "mlx-vlm "+provisioning.MLXVLMVersion, "mlx-lm", provisioning.MLXVLMWheelURL, provisioning.MLXVLMWheelBytes, provisioning.MLXVLMWheelSHA256, provisioning.MLXVLMVersion, "darwin/arm64", pyVenv), ce("engine-vllm", "vLLM "+provisioning.VLLMVersion+" (CPU)", "vllm", provisioning.VLLMDarwinWheelURL, provisioning.VLLMDarwinWheelBytes, provisioning.VLLMDarwinWheelSHA256, "v"+provisioning.VLLMVersion, "darwin/arm64", pyVenv),
		ce("engine-vllm-metal", "vllm-metal "+provisioning.VLLMVersion, "vllm", provisioning.VLLMMetalWheelURL, provisioning.VLLMMetalWheelBytes, provisioning.VLLMMetalWheelSHA256, "v"+provisioning.VLLMVersion, "darwin/arm64", pyVenv), ce("engine-omlx", "oMLX "+provisioning.OMLXVersion, "omlx", provisioning.OMLXWheelURL, provisioning.OMLXWheelBytes, provisioning.OMLXWheelSHA256, provisioning.OMLXVersion, "darwin/arm64", pyVenv),
		ce("engine-polystrata", "PolyStrata v0.2.20-poly.5", "polystrata", polystrataDefaultSourceURL, polystrataDefaultSourceBytes, polystrataDefaultSourceSHA256, "v0.2.20-poly.5", "any", tr("core.catalog.reason.polystrata_managed")),
	}
	for _, g := range []struct {
		s, h string
		b    int64
	}{{"40", "9af7f0e7c51a77c452b66e176d9ae50a7a5c13f1bafc3dd242fb86395a796ecd", 1163191191}, {"50", "822b18bd904e3b04a015c56cc0ca4aaef04499e3e801548dd9cd9e2656528854", 1069379363}, {"30", "9dbfdcf1e893cd60ba05a7f8b5a60522a472c1a2a5772bcbcfcf6a2650c0ea9c", 1169737483}, {"20", "98afb7e9d851cda935b440a9d2a9bbf74cdedc5754ce01aee358187447f46f20", 1359916065}} {
		e := ce("engine-ninfer-win-cuda-rtx"+g.s+"-x64", "NInfer 0.19.ninfer1 · RTX "+g.s+" (CUDA 13.2)", "ninfer", "https://github.com/kvmem/kvmem/releases/download/v0.19.1/kvmem-v0.19.1-windows-x64-nvidia-"+g.s+"-unified.zip", g.b, g.h, "0.19.ninfer1", "windows/amd64", "")
		e.Note = ninferNote
		entries = append(entries, e)
	}
	return entries
}

func NewEngineCatalogRegistry(providers ...EngineCatalogProvider) *EngineCatalogRegistry {
	reg := &EngineCatalogRegistry{families: map[string]EngineFamilyCatalog{}}
	for _, p := range providers {
		reg.Register(p)
	}
	return reg
}
func (r *EngineCatalogRegistry) Register(provider EngineCatalogProvider) {
	if r == nil || provider == nil {
		return
	}
	if r.families == nil {
		r.families = map[string]EngineFamilyCatalog{}
	}
	in := clone(provider.Catalog())
	if in.ID = cmp.Or(in.ID, provider.FamilyID()); in.ID == "" {
		return
	}
	ex, ok := r.families[in.ID]
	if !ok {
		in.Releases = SortEngineReleases(in.Releases)
		r.order, r.families[in.ID] = append(r.order, in.ID), in
		return
	}
	ex.Name, ex.Description, ex.ModelFormat, ex.HomepageURL, ex.ReleasesURL = cmp.Or(ex.Name, in.Name), cmp.Or(ex.Description, in.Description), cmp.Or(ex.ModelFormat, in.ModelFormat), cmp.Or(ex.HomepageURL, in.HomepageURL), cmp.Or(ex.ReleasesURL, in.ReleasesURL)
	ex.SupportsWizard, ex.ExternalApp, ex.Releases = ex.SupportsWizard || in.SupportsWizard, ex.ExternalApp || in.ExternalApp, slices.Clone(ex.Releases)
	for _, rel := range in.Releases {
		if i := slices.IndexFunc(ex.Releases, func(cur EngineRelease) bool { return rel.ID != "" && cur.ID == rel.ID }); i >= 0 {
			ex.Releases[i] = rel
		} else {
			ex.Releases = append(ex.Releases, rel)
		}
	}
	ex.Releases, r.families[in.ID] = SortEngineReleases(ex.Releases), ex
}
func (r *EngineCatalogRegistry) Families() (out []EngineFamilyCatalog) {
	if r != nil {
		for _, id := range r.order {
			out = append(out, clone(r.families[id]))
		}
	}
	return out
}
func (r *EngineCatalogRegistry) FamilyByID(id string) (EngineFamilyCatalog, bool) {
	if r == nil {
		return EngineFamilyCatalog{}, false
	}
	fam, ok := r.families[id]
	return clone(fam), ok
}
func SortEngineReleases(releases []EngineRelease) []EngineRelease {
	out := clone(releases)
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := ReleaseChannelRank(out[i].Channel), ReleaseChannelRank(out[j].Channel)
		return pick(ri != rj, ri < rj, out[i].Recommended && !out[j].Recommended)
	})
	return out
}
func (f EngineFamilyCatalog) ReleasesForPlatform(platform string, stableOnly bool) (out []EngineRelease) {
	for _, rel := range f.Releases {
		if !stableOnly || rel.Channel == ReleaseStable || rel.Channel == ReleaseLatest {
			if rel.Builds = rel.BuildsForPlatform(platform); len(rel.Builds) > 0 {
				out = append(out, rel)
			}
		}
	}
	return SortEngineReleases(out)
}
func (r EngineRelease) Platforms() (out []string) {
	for _, b := range r.Builds {
		out = appendUniqueStr(out, b.Platform)
	}
	return out
}
func (r EngineRelease) BuildsForPlatform(platform string) (out []EnginePlatformBuild) {
	for _, b := range r.Builds {
		if platform == "" || platform == "all" || b.Platform == platform || b.Platform == "any" {
			out = append(out, clone(b))
		}
	}
	return out
}
func (b EnginePlatformBuild) PrimaryURL() string {
	if len(b.Artifacts) > 0 {
		return b.Artifacts[0].URL
	}
	return ""
}
func (b EnginePlatformBuild) TotalBytes() (total int64) {
	for _, a := range b.Artifacts {
		total += max(a.Bytes, 0)
	}
	return total
}
func EngineFamilyHomepageURL(family, name, ver, dist string) string {
	cat, fid := DefaultEngineCatalog(), strings.ToLower(strings.TrimSpace(family))
	fam, ok := cat.FamilyByID(fid)
	if !ok {
		fid = version.NormalizeCatalogFamilyID(family, name)
		fam, ok = cat.FamilyByID(fid)
	}
	return pickStr(!ok || fid == "", "", pickStr(fid == "llama-cpp", pickStr(IsPrismLlamaEngine(name, ver, dist), "https://github.com/PrismML-Eng/llama.cpp", "https://github.com/ggml-org/llama.cpp"), strings.TrimSpace(fam.HomepageURL)))
}

func DefaultEngineCatalog() *EngineCatalogRegistry {
	entryByID := map[string]CatalogEntry{}
	for _, e := range catalogEngineEntries() {
		entryByID[e.ID] = e
	}
	urlFile := func(raw string) string {
		if u, err := url.Parse(raw); err == nil && u.Path != "" && path.Base(u.Path) != "." && path.Base(u.Path) != "/" {
			return path.Base(u.Path)
		}
		return ""
	}
	art := func(id, role, label, ver string) EngineArtifact {
		e := entryByID[id]
		return EngineArtifact{Role: role, Label: label, Version: cmp.Or(ver, e.Revision), Filename: urlFile(e.URL), URL: e.URL, Bytes: e.Bytes, SHA256: e.SHA256}
	}
	cBuild := func(id, variant string, mode EngineAcquireMode, label, ver, noteKey string, extra ...EngineArtifact) EnginePlatformBuild {
		e := entryByID[id]
		return EnginePlatformBuild{ID: id, Platform: e.Platform, Variant: variant, AcquireMode: mode, Profile: e.Profile, Artifacts: append([]EngineArtifact{art(id, "engine", cmp.Or(label, "llama-server"), ver)}, extra...), Note: pickStr(noteKey != "", l10n.TR(noteKey), "")}
	}
	rBuild := func(id, plat, variant, ver, relURL, cmd, noteKey string) EnginePlatformBuild {
		return EnginePlatformBuild{ID: id, Platform: plat, Variant: variant, AcquireMode: EngineAcquireExternalPage, Artifacts: []EngineArtifact{{Role: "release_page", Label: l10n.TRf("core.engine_catalog.artifact.release_page", "version", ver), Version: ver, URL: relURL}}, InstallCommand: cmd, Note: pickStr(noteKey != "", l10n.TR(noteKey), "")}
	}
	rTable := func(prefix, ver, relURL string, cmds, notes [5]string) (out []EnginePlatformBuild) {
		for i, p := range [][3]string{{"macos-arm64", "darwin/arm64", "Metal / CPU"}, {"macos-x64", "darwin/amd64", "CPU"}, {"win-x64", "windows/amd64", "CPU / CUDA"}, {"linux-x64", "linux/amd64", "CPU / CUDA"}, {"linux-arm64", "linux/arm64", "CPU"}} {
			out = append(out, rBuild(prefix+p[0], p[1], p[2], ver, relURL, cmds[i], notes[i]))
		}
		return out
	}
	linuxCUDA, psSrc := []EngineArtifact{art("runtime-linux-cuda-cudart", "runtime", "CUDA 12.8 (cudart)", "12.8.90"), art("runtime-linux-cuda-cublas", "runtime", "CUDA 12.8 (cuBLAS)", "12.8.5.5")}, art("engine-polystrata", "source", "PolyStrata v0.2.20-poly.5", "v0.2.20-poly.5")
	var psBuilds, strataBuilds, ninferBuilds []EnginePlatformBuild
	for _, r := range [][6]string{{"engine-polystrata-macos-arm64", "darwin/arm64", "Apple Silicon (Metal)", "./polystrata", "metal", "core.engine_catalog.note.polystrata_macos"}, {"engine-polystrata-win-x64", "windows/amd64", "NVIDIA CUDA", `.\polystrata`, "cuda", "core.engine_catalog.note.polystrata_win"}, {"engine-polystrata-linux-x64", "linux/amd64", "NVIDIA CUDA", "./polystrata", "cuda", "core.engine_catalog.note.polystrata_linux"}} {
		arts, cmd := []EngineArtifact{psSrc}, "inferyard engine prepare-polystrata --engine-only --out "+r[3]+" --backend "+r[4]
		if spec, ok := defaultPolystrataPrebuilt(r[1]); ok {
			arts, cmd = append(arts, EngineArtifact{Role: "engine", Label: "PolyStrata (" + PlatformLabel(r[1]) + ")", Version: polystrataPinnedTag, Filename: spec.Filename, URL: spec.URL, Bytes: spec.Bytes, SHA256: spec.SHA256}), cmd+" --prebuilt-source "+spec.URL
		}
		psBuilds = append(psBuilds, EnginePlatformBuild{ID: r[0], Platform: r[1], Variant: r[2], AcquireMode: EngineAcquireManagedSetup, Artifacts: arts, InstallCommand: cmd, Note: l10n.TR(r[5])})
	}
	for _, r := range [][3]string{{"darwin/arm64", "core.engine_catalog.variant.strata_macos", "core.engine_catalog.note.strata_macos"}, {"linux/amd64", "core.engine_catalog.variant.strata_linux", "core.engine_catalog.note.strata_linux"}, {"windows/amd64", "core.engine_catalog.variant.strata_windows", "core.engine_catalog.note.strata_win"}} {
		a, ok := strataPinnedTerminals[r[0]]
		a.Label, a.URL = l10n.TR("core.engine_catalog.artifact.strata_terminal"), strataCatalogDownload+a.Filename
		strataBuilds = append(strataBuilds, EnginePlatformBuild{ID: "engine-strata-" + strings.ReplaceAll(r[0], "/", "-"), Platform: r[0], Variant: l10n.TR(r[1]), AcquireMode: EngineAcquireManagedSetup, Artifacts: pick(ok, []EngineArtifact{a, {Role: "update_feed", Label: l10n.TR("core.engine_catalog.artifact.strata_feed"), Version: StrataCatalogVersion, Filename: "strata-feed.json", URL: strataCatalogDownload + "strata-feed.json"}}, nil), InstallCommand: "inferyard engine prepare-strata --out ./strata", Note: l10n.TR(r[2])})
	}
	for _, g := range [][2]string{{"40", "sm_89"}, {"50", "sm_120"}, {"30", "sm_86"}, {"20", "sm_75"}} {
		ninferBuilds = append(ninferBuilds, cBuild("engine-ninfer-win-cuda-rtx"+g[0]+"-x64", "CUDA 13.2 · RTX "+g[0]+" ("+g[1]+")", EngineAcquireDirect, "ninfer-kvmem-server (RTX "+g[0]+")", "0.19.ninfer1", "core.engine_catalog.note.ninfer_win_cuda"))
	}
	const b12232, b10743, b12973URL, v100URL, b11146URL, vllmTag, manualNote, dlNote = "prism-b12232-f702476", "prism-b10743-adfffbe", "https://github.com/ggml-org/llama.cpp/releases/tag/b12973", "https://github.com/ggml-org/llama.cpp/releases/tag/v1.0.0", "https://github.com/ggml-org/llama.cpp/releases/tag/b11146", "https://github.com/vllm-project/vllm/releases/tag/v0.31.0", "core.engine_catalog.note.download_extract_register", "core.engine_catalog.note.download_and_extract_register"
	winCUDA, extraMLX, omlxURL, vllmLinuxCmd := entryByID["engine-windows-cuda-x64"], provisioning.ManagedVenvInstallPackages("mlx-lm"), entryByID["engine-omlx"].URL, "uv venv ~/.venvs/vllm --python 3.12 && uv pip install --python ~/.venvs/vllm/bin/python vllm==0.31.0"
	vllmRelArt, venvNote := []EngineArtifact{{Role: "release_page", Label: l10n.TRf("core.engine_catalog.artifact.release_page", "version", "vLLM v0.31.0"), Version: "v0.31.0", URL: vllmTag}}, l10n.TR("core.engine_catalog.note.python_venv_register")
	fam := func(id, name, descKey, fmtName, home, rels string, releases ...EngineRelease) EngineCatalogProvider {
		return StaticEngineProvider{EngineFamilyCatalog{ID: id, Name: name, Description: l10n.TR(descKey), ModelFormat: fmtName, HomepageURL: home, ReleasesURL: rels, SupportsWizard: true, Releases: releases}}
	}
	fam1 := func(id, name, descKey, fmtName, home, rels, relID, ver, rev, dist, relURL string, builds ...EnginePlatformBuild) EngineCatalogProvider {
		return fam(id, name, descKey, fmtName, home, rels, EngineRelease{ID: relID, Version: ver, Revision: rev, Distribution: dist, Channel: ReleaseStable, Recommended: true, ReleaseURL: relURL, Builds: builds})
	}
	return NewEngineCatalogRegistry(
		fam1("polystrata", "PolyStrata", "core.engine_catalog.description.polystrata", "gguf", "https://github.com/simplexai-labs/PolyStrata", "https://github.com/simplexai-labs/PolyStrata/releases", "polystrata-v0.2.20-poly.5", "v0.2.20-poly.5", "v0.2.20-poly.5", "simplexai-labs", "https://github.com/simplexai-labs/PolyStrata/releases/tag/v0.2.20-poly.5", psBuilds...),
		fam1("strata", "Strata", "core.engine_catalog.description.strata", "strata", "https://github.com/Niko1221/Strata", "https://github.com/Niko1221/Strata/releases", "strata-v0.2.26", StrataCatalogVersion, StrataCatalogVersion, "Niko1221", "https://github.com/Niko1221/Strata/releases/tag/v0.2.26", strataBuilds...),
		fam("llama-cpp", "llama.cpp", "core.engine_catalog.description.llama_cpp", "gguf", "https://github.com/ggml-org/llama.cpp", "https://github.com/ggml-org/llama.cpp/releases",
			EngineRelease{ID: "llama-cpp-upstream-b12973", Version: "b12973", Revision: "b12973-59b716523", Distribution: "ggml-org", Channel: ReleaseSnapshot, Recommended: true, ReleaseURL: b12973URL, Builds: []EnginePlatformBuild{
				cBuild("engine-upstream-b12973-macos-arm64", "Metal / CPU", EngineAcquireDirect, "", "b12973", ""), cBuild("engine-upstream-b12973-macos-x64", "CPU", EngineAcquireManualArchive, "", "b12973", manualNote),
				cBuild("engine-upstream-b12973-linux-x64", "CPU", EngineAcquireDirect, "", "b12973", ""), cBuild("engine-upstream-b12973-linux-cuda-x64", "CUDA 12.8", EngineAcquireDirect, "llama-server (CUDA 12.8)", "b12973", "core.engine_catalog.note.llama_linux_cuda", linuxCUDA...),
				cBuild("engine-upstream-b12973-linux-arm64", "CPU", EngineAcquireManualArchive, "", "b12973", manualNote), cBuild("engine-upstream-b12973-win-x64", "CPU", EngineAcquireManualArchive, "", "b12973", manualNote),
				rBuild("llama-upstream-b12973-win-cuda-x64", "windows/amd64", "CUDA 12.4", "b12973", b12973URL, "", "core.engine_catalog.note.gpu_archive_register"),
			}},
			EngineRelease{ID: "llama-cpp-upstream-v1.0.0", Version: "v1.0.0", Revision: "v1.0.0", Distribution: "ggml-org", Channel: ReleaseStable, ReleaseURL: v100URL, Builds: rTable("llama-upstream-v1.0.0-", "v1.0.0", v100URL, [5]string{"brew install llama.cpp", "brew install llama.cpp", "irm https://llama.app/install.ps1 | iex", "curl -LsSf https://llama.app/install.sh | sh", "curl -LsSf https://llama.app/install.sh | sh"}, [5]string{"core.engine_catalog.note.homebrew_or_release_register", "core.engine_catalog.note.homebrew_or_release_register", "core.engine_catalog.note.script_or_release_register", "core.engine_catalog.note.script_or_release_register", ""})},
			EngineRelease{ID: "llama-cpp-upstream-b11146", Version: "b11146", Revision: "b11146-7fe450e19", Distribution: "ggml-org", Channel: ReleaseSnapshot, ReleaseURL: b11146URL, Builds: rTable("llama-upstream-b11146-", "b11146", b11146URL, [5]string{}, [5]string{dlNote, dlNote, "core.engine_catalog.note.gpu_archive_register", dlNote, ""})},
			EngineRelease{ID: "llama-cpp-prism-b12232", Version: b12232, Revision: b12232, Distribution: "PrismML", Channel: ReleaseStable, ReleaseURL: "https://github.com/PrismML-Eng/llama.cpp/releases/tag/" + b12232, Builds: []EnginePlatformBuild{
				cBuild("engine-macos-arm64", "Metal / CPU", EngineAcquireDirect, "", b12232, ""), cBuild("engine-macos-x64", "CPU", EngineAcquireDirect, "", b12232, ""), cBuild("engine-linux-x64", "CPU", EngineAcquireDirect, "", b12232, ""),
				cBuild("engine-linux-cuda-x64", "CUDA 12.8", EngineAcquireDirect, "llama-server (CUDA 12.8)", b12232, "core.engine_catalog.note.llama_linux_cuda", linuxCUDA...), cBuild("engine-linux-arm64", "CPU", EngineAcquireManualArchive, "", b12232, manualNote),
			}},
			EngineRelease{ID: "llama-cpp-prism-b10743", Version: b10743, Revision: b10743, Distribution: "PrismML", Channel: ReleaseStable, ReleaseURL: "https://github.com/PrismML-Eng/llama.cpp/releases/tag/" + b10743, Builds: []EnginePlatformBuild{
				cBuild("engine-windows-x64", "CPU", EngineAcquireDirect, "", b10743, ""),
				cBuild("engine-windows-cuda-x64", "CUDA 12.4", EngineAcquireDirect, "llama-server (CUDA 12.4)", b10743, "core.engine_catalog.note.llama_win_cuda", EngineArtifact{Role: "runtime", Label: "CUDA 12.4 (cudart)", Version: "12.4", Filename: urlFile(winCUDA.RuntimeURL), URL: winCUDA.RuntimeURL, Bytes: winCUDA.RuntimeBytes, SHA256: winCUDA.RuntimeSHA256}),
			}}),
		fam1("mlx-lm", "mlx-lm", "core.engine_catalog.description.mlx_lm", "directory", "https://github.com/ml-explore/mlx-lm", "https://pypi.org/project/mlx-lm/#history", "mlx-lm-0.32.2", provisioning.MLXLMVersion, provisioning.MLXLMVersion, "PyPI", "https://pypi.org/project/mlx-lm/"+provisioning.MLXLMVersion+"/", EnginePlatformBuild{ID: "engine-mlx-lm-macos-arm64", Platform: "darwin/arm64", Variant: "Python venv", AcquireMode: EngineAcquireManagedVenv, Artifacts: []EngineArtifact{art("engine-mlx-lm", "engine", "mlx-lm", provisioning.MLXLMVersion), art("runtime-mlx", "runtime", "mlx", provisioning.MLXRuntimeVersion), art("runtime-mlx-vlm", "runtime", "mlx-vlm", provisioning.MLXVLMVersion)}, ManagedSpec: &EngineManagedVenvSpec{Python: provisioning.DefaultManagedVenvPython, WheelURLs: provisioning.ManagedVenvInstallWheelURLs("mlx-lm"), Packages: extraMLX}, InstallCommand: strings.TrimSpace("uv venv ~/.venvs/mlx-lm --python " + provisioning.DefaultManagedVenvPython + " && uv pip install --python ~/.venvs/mlx-lm/bin/python mlx-lm==" + provisioning.MLXLMVersion + " mlx==" + provisioning.MLXRuntimeVersion + " mlx-vlm==" + provisioning.MLXVLMVersion + " " + strings.Join(extraMLX, " ")), Note: venvNote}),
		fam1("omlx", "oMLX", "core.engine_catalog.description.omlx", "directory", "https://github.com/jundot/omlx", "https://github.com/jundot/omlx/releases", "omlx-0.8.5", "0.8.5", "0.8.5", "GitHub", "https://github.com/jundot/omlx/releases/tag/v0.8.5", EnginePlatformBuild{ID: "engine-omlx-macos-arm64", Platform: "darwin/arm64", Variant: "Python venv", AcquireMode: EngineAcquireManagedVenv, Artifacts: []EngineArtifact{art("engine-omlx", "engine", "oMLX", "0.8.5")}, ManagedSpec: &EngineManagedVenvSpec{Python: "3.12", WheelURLs: []string{omlxURL}}, InstallCommand: "uv venv ~/.venvs/omlx --python 3.12 && uv pip install --python ~/.venvs/omlx/bin/python " + omlxURL, Note: venvNote}),
		fam1("vllm", "vLLM", "core.engine_catalog.description.vllm", "directory", "https://github.com/vllm-project/vllm", "https://github.com/vllm-project/vllm/releases", "vllm-0.31.0", "0.31.0", "0.31.0", "GitHub", vllmTag,
			EnginePlatformBuild{ID: "engine-vllm-macos-arm64", Platform: "darwin/arm64", Variant: "CPU + vllm-metal", AcquireMode: EngineAcquireManagedVenv, Artifacts: []EngineArtifact{art("engine-vllm", "engine", "vLLM (CPU)", "v0.31.0"), art("engine-vllm-metal", "plugin", "vllm-metal", "0.31.0")}, ManagedSpec: &EngineManagedVenvSpec{Python: "3.12", WheelURLs: []string{entryByID["engine-vllm"].URL, entryByID["engine-vllm-metal"].URL}}, InstallCommand: "uv venv ~/.venvs/vllm --python 3.12 && uv pip install --python ~/.venvs/vllm/bin/python vllm-0.31.0+cpu-cp312-cp312-macosx_11_0_arm64.whl vllm_metal-0.31.0-cp312-cp312-macosx_15_0_arm64.whl", Note: venvNote},
			EnginePlatformBuild{ID: "engine-vllm-linux-x64", Platform: "linux/amd64", Variant: "CUDA", AcquireMode: EngineAcquireManagedVenv, Artifacts: vllmRelArt, ManagedSpec: &EngineManagedVenvSpec{Python: "3.12", Packages: []string{"vllm==0.31.0"}}, InstallCommand: vllmLinuxCmd},
			EnginePlatformBuild{ID: "engine-vllm-linux-arm64", Platform: "linux/arm64", Variant: "CUDA / CPU", AcquireMode: EngineAcquireExternalPage, Artifacts: vllmRelArt, InstallCommand: vllmLinuxCmd}),
		fam1("ninfer", "NInfer", "core.engine_catalog.description.ninfer", "ninfer", "https://github.com/kvmem/kvmem", "https://github.com/kvmem/kvmem/releases", "ninfer-0.19.ninfer1", "0.19.ninfer1", "v0.19.1", "KVMem", "https://github.com/kvmem/kvmem/releases/tag/v0.19.1", ninferBuilds...),
	)
}

func SetLiveModelCatalogSnapshot(snap *inferyard.ModelCatalogSnapshot) {
	liveCatalogMu.Lock()
	liveCatalogSnapshot = cloneValPtr(snap)
	liveCatalogMu.Unlock()
	liveCatalogGen.Add(1)
}
func LiveModelCatalogSnapshot() *inferyard.ModelCatalogSnapshot {
	liveCatalogMu.RLock()
	defer liveCatalogMu.RUnlock()
	return cloneValPtr(liveCatalogSnapshot)
}
func loadBestCatalogCached() (*catalog.RawCatalog, map[string][]catalog.RawEvidence, string) {
	bundledBundleFileOnce.Do(func() { bundledBundlePath = catalog.FindBundledBundleFile() })
	key := catalog.CachedBundleFingerprint() + "|" + bundledBundlePath
	cachedCatalogMu.RLock()
	doc, ev, src, hit := cachedCatalogRaw, cachedEvidenceRaw, cachedCatalogSource, cachedCatalogRaw != nil && cachedCatalogKey == key
	cachedCatalogMu.RUnlock()
	if hit {
		return doc, ev, src
	}
	var err error
	if doc, ev, src, err = catalog.LoadBestCatalog(); err != nil || doc == nil {
		return nil, nil, ""
	}
	cachedCatalogMu.Lock()
	cachedCatalogKey, cachedCatalogRaw, cachedEvidenceRaw, cachedCatalogSource = key, doc, ev, src
	cachedCatalogMu.Unlock()
	return doc, ev, src
}
func RefreshModelCatalogRemote(ctx context.Context) catalog.RefreshResult {
	res := catalog.RefreshRemote(ctx, "", nil)
	if res.Status == "updated" {
		cachedCatalogMu.Lock()
		cachedCatalogKey, cachedCatalogRaw, cachedEvidenceRaw, cachedCatalogSource = "", nil, nil, ""
		cachedCatalogMu.Unlock()
		SetLiveModelCatalogSnapshot(nil)
	}
	return res
}
func CatalogEntryFromVariant(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, locale string) CatalogEntry {
	e := CatalogEntry{Kind: CatalogModel, ID: v.ID, Format: v.Format, Title: v.Title.ForLocale(locale), Family: pickStr(v.Format == "strata_pack", "polystrata", v.Engine), Publisher: v.Publisher, Architecture: fam.Architecture, Parameters: fam.Params, Quantization: v.Quantization, RecommendedContext: v.RecommendedContext, MinRAMBytes: v.Fit.MemUsedBytes, Bytes: v.DownloadBytes, HomepageURL: pickStr(v.Format == "strata_pack", cmp.Or(v.HomepageURL, "https://github.com/simplexai-labs/PolyStrata"), v.HomepageURL), Summary: v.Summary.ForLocale(locale), URL: v.URL, MirrorLabel: v.MirrorLabel, MirrorURL: v.MirrorURL, SHA256: v.SHA256, Platform: v.Platform, PolystrataFamily: v.PolystrataFamily, PolystrataModel: v.PolystrataModel}
	if v.Note != nil {
		e.Note = v.Note.ForLocale(locale)
	}
	for _, m := range []string{"/blob/", "/tree/"} {
		if _, after, ok := strings.Cut(v.URL, m); ok {
			e.Revision, _, _ = strings.Cut(after, "/")
			break
		}
	}
	return e
}
func unifiedModelCatalogEntries() (out []CatalogEntry) {
	locale := l10n.CurrentLocale()
	if snap := LiveModelCatalogSnapshot(); snap != nil {
		for _, fam := range snap.Families {
			for _, v := range fam.Variants {
				if v.URL != "" || v.MirrorURL != "" || v.Format == "strata_pack" {
					out = append(out, CatalogEntryFromVariant(fam, v, locale))
				}
			}
		}
	}
	repo, _ := BundledCatalogData()
	if len(out) > 0 || repo == nil {
		return out
	}
	for _, fam := range repo.Models {
		for _, art := range fam.Artifacts {
			urlStr, mirrorLabel, mirrorURL, homepage := catalog.ArtifactURLs(art)
			if urlStr == "" && mirrorURL == "" && art.Format != "strata_pack" {
				continue
			}
			prof := pick(len(art.Profiles) > 0, append(art.Profiles, catalog.RawProfile{})[0], catalog.RawProfile{})
			e := CatalogEntry{Kind: CatalogModel, ID: art.ID, Format: art.Format, Title: art.Title.ForLocale(locale), Family: pickStr(art.Format == "strata_pack", "polystrata", prof.Engine), Publisher: art.Publisher, Architecture: fam.Architecture, Parameters: fam.Params, Quantization: art.Quantization, RecommendedContext: prof.EffectiveRecommendedContext(), MinRAMBytes: prof.MinRAMBytes, Bytes: art.DownloadBytes, HomepageURL: pickStr(art.Format == "strata_pack", cmp.Or(homepage, "https://github.com/simplexai-labs/PolyStrata"), homepage), Summary: art.Summary.ForLocale(locale), URL: urlStr, MirrorLabel: mirrorLabel, MirrorURL: mirrorURL, SHA256: art.SHA256, Platform: art.Platform}
			if art.Note != nil {
				e.Note = art.Note.ForLocale(locale)
			}
			if art.Sources.Polystrata != nil {
				e.PolystrataFamily, e.PolystrataModel = art.Sources.Polystrata.Family, art.Sources.Polystrata.Size
			}
			if art.Sources.HF != nil {
				e.Revision = art.Sources.HF.Revision
			}
			out = append(out, e)
		}
	}
	return out
}
func EvaluateBundledModelCatalog(hardwareJSON json.RawMessage) (inferyard.ModelCatalogSnapshot, bool) {
	trimmed := bytes.TrimSpace(hardwareJSON)
	repo, evMap, src := loadBestCatalogCached()
	var doc map[string]any
	var trailing any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if len(trimmed) == 0 || repo == nil || dec.Decode(&doc) != nil || doc == nil || dec.Decode(&trailing) != io.EOF {
		return inferyard.ModelCatalogSnapshot{}, false
	}
	return catalog.RecommendCatalog(repo, evMap, catalog.ExtractHardwareProfileFromMap(doc), catalog.RecommendOptions{SourceKind: src}), true
}
func (s *Service) ModelCatalogForHardware(ctx context.Context, hardwareJSON json.RawMessage) (inferyard.ModelCatalogSnapshot, *ApiError) {
	if ctx != nil && ctx.Err() != nil {
		return inferyard.ModelCatalogSnapshot{}, Err("cancelled")
	}
	repo, evMap, src := loadBestCatalogCached()
	if len(bytes.TrimSpace(hardwareJSON)) > 0 {
		if snap, ok := EvaluateBundledModelCatalog(hardwareJSON); ok {
			return snap, nil
		}
		return inferyard.ModelCatalogSnapshot{}, Err(pickStr(repo == nil, "internal_error", "invalid_request"))
	}
	if repo == nil {
		return inferyard.ModelCatalogSnapshot{}, Err("internal_error")
	}
	diskPath := ""
	if s != nil {
		diskPath = str(s.modelsRoot(s.userSettings()))
	}
	snap := catalog.RecommendCatalog(repo, evMap, catalog.DetectLocalHardware(diskPath), catalog.RecommendOptions{SourceKind: src})
	SetLiveModelCatalogSnapshot(&snap)
	return snap, nil
}
func CatalogVariantModel(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant) ModelAsset {
	m := ModelAsset{Name: strings.Join([]string{v.ID, v.Title.En, v.Quantization}, " "), Format: v.Format, Architecture: strings.ToLower(fam.Architecture), Available: true}
	if v.Format == "strata_pack" || v.PolystrataFamily != "" || v.Engine == "strata-poly" {
		m.Format, m.PackFamily = "strata_pack", CatalogVariantEngineFamily(v)
	} else if v.Format == "directory" {
		m.QuantFormat = v.DirectoryQuant()
	} else if v.Format == "gguf" {
		m.Architecture = cmp.Or(map[string]string{"gemma4-moe": "gemma4", "qwen3.5-moe": "qwen35moe", "qwen3.6-moe": "qwen35moe", "qwen4-moe": "qwen4exp", "lfm2-moe": "lfm2moe", "lfm2.5-moe": "lfm2moe", "flint-moe": "flint"}[m.Architecture], m.Architecture)
	}
	return m
}
func RankedModelEngines(model ModelAsset, engines []EngineAsset, evidence ModelEvidenceSummary) (out []EngineAsset) {
	groups, families := map[string][]EngineAsset{}, []string{}
	for _, eng := range engines {
		if model.Available && CompatibleStandaloneEngine(model, eng) {
			eng.Family = cmp.Or(eng.Family, "llama-cpp")
			families, groups[eng.Family] = appendUniqueStr(families, eng.Family), append(groups[eng.Family], eng)
		}
	}
	if len(families) == 0 {
		return nil
	}
	for _, group := range groups {
		slices.SortStableFunc(group, func(a, b EngineAsset) int {
			return pick(a.Family == "llama-cpp" && (EngineVariantLabel(a) != "") != (EngineVariantLabel(b) != ""), pick(EngineVariantLabel(a) != "", 1, -1), CompareEnginePreference(a, b, "", ""))
		})
	}
	if len(families) == 1 {
		return groups[families[0]]
	}
	preferred := ""
	if e, ok := CatalogEntryByURL(model.SourceURL); model.SourceURL != "" && ok && e.Kind == CatalogModel && e.Format == model.Format {
		preferred = e.Family
	} else if model.SourceURL != "" && model.Format == "directory" {
		repo, _, _ := strings.Cut(strings.TrimRight(model.SourceURL, "/"), "/tree/")
		if e, ok := catalogFind(func(c CatalogEntry) bool {
			return c.Kind == CatalogModel && c.Format == "directory" && (strings.HasPrefix(c.URL, repo+"/tree/") || strings.HasPrefix(c.MirrorURL, repo+"/tree/"))
		}); ok {
			preferred = e.Family
		}
	}
	candidates := make([]catalog.Candidate, 0, len(families))
	for _, fam := range families {
		pri := pick((model.Format == "gguf" && fam == "llama-cpp") || (model.Format == "strata_pack" && fam == inferyard.PolystrataFamily) || (model.Format == "directory" && ((model.QuantFormat == "mlx" && fam == "mlx-lm") || (model.QuantFormat != "mlx" && fam == "omlx"))), 0, pick(model.Format == "directory" && fam == "vllm", 2, 1))
		candidates = append(candidates, catalog.Candidate{QualityRank: pick(fam == preferred, 1, -pri), Evidence: evidence.RecommendationRecord(groups[fam][0]).Measurement})
	}
	for _, i := range catalog.RankCandidates(candidates, "all") {
		out = append(out, groups[families[i]]...)
	}
	return out
}
func (ev ModelEvidenceSummary) RecommendationRecord(engine EngineAsset) (chosen EngineSpeedRecord) {
	family, engBackend, pool := NormalizeEvidenceEngineKey(engine.Family), NormalizeComputeBackend(engine.Backend), ev.samples
	if len(pool) == 0 {
		pool = append(pick(ev.Best != nil, []EngineSpeedRecord{*cmp.Or(ev.Best, &EngineSpeedRecord{})}, nil), ev.ByEngine...)
	}
	for _, r := range pool {
		m := r.Measurement
		if !validReportSpeed(&r.TokensPerSecond) || NormalizeEvidenceEngineKey(r.Engine) != family || !m.UsableForRecommendation() ||
			(r.binaryPath != "" && engine.Path != "" && filepath.Clean(engine.Path) != filepath.Clean(r.binaryPath)) ||
			(engBackend != "" && len(m.Backends) > 0 && m.Backends[0] != engBackend) ||
			(m.ContextSize == nil && ev.targetContext >= catalog.LongContext) || (m.ContextSize != nil && ev.targetContext > 0 && *m.ContextSize != ev.targetContext) {
			continue
		}
		if rCore, cCore := m.Suite == "zh-core", chosen.Measurement != nil && chosen.Measurement.Suite == "zh-core"; chosen.Engine == "" || (rCore && !cCore) || (rCore == cCore && r.CreatedAt > chosen.CreatedAt) {
			chosen = r
		}
	}
	if m := chosen.Measurement; m != nil && validReportSpeed(m.SpeedTPS) {
		chosen.TokensPerSecond = *m.SpeedTPS
	}
	return chosen
}
func (e ModelEvidenceSummary) RecommendationFingerprint() uint64 {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s\x00%d\x00", e.Model, e.targetContext)
	for _, list := range [][]EngineSpeedRecord{e.samples, e.ByEngine} {
		_, _ = fmt.Fprintf(h, "%d\x00", len(list))
		for _, r := range list {
			_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%x\x00", r.Engine, r.binaryPath, r.ReportRef, r.Exclusivity, r.CreatedAt, math.Float64bits(r.TokensPerSecond))
			if m := r.Measurement; m != nil {
				_, _ = fmt.Fprintf(h, "%s\x00%s\x00%v\x00%v\x00%v\x00%v\x00", m.Suite, m.MeasuredAt, m.Backends, m.ContextSize != nil, m.SpeedTPS != nil, m.PassRate != nil)
				_, _ = fmt.Fprintf(h, "%s%s%s", pickStr(m.ContextSize != nil, fmt.Sprintf("%d\x00", *cmp.Or(m.ContextSize, new(int64))), ""), pickStr(m.SpeedTPS != nil, fmt.Sprintf("%x\x00", math.Float64bits(*cmp.Or(m.SpeedTPS, new(float64)))), ""), pickStr(m.PassRate != nil, fmt.Sprintf("%x\x00", math.Float64bits(*cmp.Or(m.PassRate, new(float64)))), ""))
			}
		}
	}
	return h.Sum64()
}
func NormalizeModelEvidenceKey(model string) string {
	s := strings.TrimSpace(model)
	return strings.TrimSpace(strings.TrimSuffix(strings.ToLower(pickStr(filepath.IsAbs(s) || strings.HasPrefix(s, "~/"), filepath.Base(s), s)), ".gguf"))
}
func matchEvidenceEngine(lower string, binaryPath bool) (string, string, bool) {
	if !binaryPath && lower == "strata" {
		return "strata", "Strata", true
	}
	for _, r := range evidenceEngineRules {
		if containsAnySub(lower, r.tokens...) || (binaryPath && containsAnySub(lower, r.binaryOnly...)) || (!binaryPath && containsAnySub(lower, r.textOnly...)) {
			return r.key, r.display, true
		}
	}
	return "", "", false
}
func normalizeEvidenceEngine(raw string) (string, string) {
	s := strings.TrimSpace(raw)
	if lower := strings.ToLower(s); s == "" || lower == "local_openai_v1" {
		return "", ""
	} else if k, d, ok := matchEvidenceEngine(lower, false); ok {
		return k, d
	}
	return strings.ToLower(s), s
}
func engineFromReportProfile(eng ReportEngine) (string, string) {
	if k, d := normalizeEvidenceEngine(str(eng.Family)); k != "" {
		return k, d
	}
	if bp := strings.TrimSpace(str(eng.BinaryPath)); bp != "" {
		if k, d, ok := matchEvidenceEngine(strings.ToLower(bp), true); ok {
			return k, d
		}
		if base := filepath.Base(strings.ReplaceAll(bp, "\\", "/")); base != "" && base != "." && base != "/" {
			return strings.ToLower(base), base
		}
	}
	return normalizeEvidenceEngine(eng.Adapter)
}
func readRunInputsConfig(p string) (inputs cachedRunInputs) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return inputs
	}
	if cfg := payload(raw, "config"); cfg != nil {
		m, ctx := obj(cfg["model"]), integer(obj(cfg["conditions"])["context_size"])
		inputs.engineFamily, inputs.reasoningMode, inputs.modelPath, inputs.contextSize = strings.TrimSpace(str(text(obj(cfg["engine"])["family"]))), strings.TrimSpace(str(text(obj(cfg["generation"])["reasoning_mode"]))), cmp.Or(strings.TrimSpace(str(text(m["local_path"]))), strings.TrimSpace(str(text(m["display_name"])))), pick(ctx != nil && *cmp.Or(ctx, new(int64)) > 0, *cmp.Or(ctx, new(int64)), int64(0))
		return inputs
	}
	var doc struct {
		ModelPath string `json:"model_path"`
		Model     struct{ Path, Name string }
	}
	if json.Unmarshal(raw, &doc) == nil {
		inputs.modelPath = cmp.Or(strings.TrimSpace(doc.ModelPath), strings.TrimSpace(doc.Model.Path), doc.Model.Name)
	}
	return inputs
}
func (s *Service) ModelBenchmarkEvidence() map[string]ModelEvidenceSummary {
	_, summaries, apiErr := s.Reports()
	if apiErr != nil || len(summaries) == 0 {
		return map[string]ModelEvidenceSummary{}
	}
	history, _ := s.History()
	return s.ModelBenchmarkEvidenceWith(summaries, history)
}
func (s *Service) ModelBenchmarkEvidenceWith(summaries []ReportSummary, history RunHistoryResponse) map[string]ModelEvidenceSummary {
	if len(summaries) == 0 {
		return map[string]ModelEvidenceSummary{}
	}
	return s.modelBenchmarkEvidenceFromData(summaries, history, s.registry())
}
func (s *Service) modelBenchmarkEvidenceFromData(summaries []ReportSummary, history RunHistoryResponse, reg registryData) map[string]ModelEvidenceSummary {
	runAliases, regAliases, exclStore := map[string][]string{}, map[string][]string{}, s.loadExclusivityStore()
	allRuns := slices.Clone(history.StandaloneRuns)
	for _, b := range history.Batches {
		allRuns = append(allRuns, b.Runs...)
	}
	for _, r := range allRuns {
		for _, raw := range []string{str(r.ModelName), str(r.ModelPath)} {
			if k := NormalizeModelEvidenceKey(raw); r.RunId != "" && k != "" {
				runAliases[r.RunId] = append(runAliases[r.RunId], k)
			}
		}
	}
	for _, e := range reg.models {
		var group []string
		for _, raw := range []string{e.model.Name, e.displayName, filepath.Base(e.path), filepath.Base(e.rawPath)} {
			group = appendUniqueStr(group, NormalizeModelEvidenceKey(raw))
		}
		for _, k := range pick(len(group) >= 2, group, nil) {
			regAliases[k] = append(regAliases[k], group...)
		}
	}
	type bucket struct {
		samples     []EngineSpeedRecord
		displayName string
		byEngine    map[string]EngineSpeedRecord
	}
	buckets := map[string]*bucket{}
	for _, summary := range summaries {
		meta, err := s.reportMeta(summary.ReportId)
		if summary.Unreadable || summary.ReportId == "" || err != nil {
			continue
		}
		for _, run := range meta.evidenceRuns {
			tp := run.Dashboard.Throughput
			if run.Diagnostic || run.Summary.StopReason != "completed" || !run.Dashboard.Quality.Complete || tp == nil || (!validReportSpeed(tp.DecodeTokensPerSecond) && !validReportSpeed(tp.OutputTokensPerSecond)) {
				continue
			}
			inputs := s.readRunInputsConfigCached(run.Source.Path, summary.Path)
			key, display := normalizeEvidenceEngine(inputs.engineFamily)
			if key == "" {
				key, display = engineFromReportProfile(run.Profile.Engine)
			}
			if key == "" {
				continue
			}
			suite, ver := catalog.EvidenceSuiteVersion(run.Facets.BundleLabel)
			useDec := validReportSpeed(tp.DecodeTokensPerSecond)
			ev := &catalog.RawEvidence{Engine: key, Backends: []string{NormalizeComputeBackend(run.Profile.Engine.Backend)}, Suite: cmp.Or(suite, run.Facets.BundleLabel), BundleVersion: ver, ReasoningMode: inputs.reasoningMode, ContextSize: cmp.Or(run.ContextSize, pick(inputs.contextSize > 0, ptr(inputs.contextSize), (*int64)(nil))), HardwareLabel: str(run.Profile.Machine.CPU), SpeedTPS: pick(useDec, tp.DecodeTokensPerSecond, tp.OutputTokensPerSecond), SpeedMetric: ptr(pickStr(useDec, "decode_tps", "output_tps")), OutputTPS: tp.OutputTokensPerSecond, DecodeTPS: tp.DecodeTokensPerSecond, SourceRunID: run.Source.RunID}
			if q := run.Dashboard.Quality; q.Numerator != nil && q.Denominator != nil {
				ev.Passed, ev.Total, ev.PassRate = ptr(int(*q.Numerator)), ptr(int(*q.Denominator)), pick(*q.Denominator > 0, ptr(float64(*q.Numerator)/float64(max(*q.Denominator, 1))), (*float64)(nil))
			}
			for _, c := range run.Dashboard.Categories {
				if c.ID == "coding" && c.Rate.Numerator != nil && c.Rate.Denominator != nil {
					ev.CodingPassed, ev.CodingTotal = ptr(int(*c.Rate.Numerator)), ptr(int(*c.Rate.Denominator))
				}
			}
			if n := run.Dashboard.SampledPeakRSSBytes; n != nil {
				ev.PeakMemBytes = ptr(int64(*n))
			}
			excl := pickStr(run.Source.RunID != "" && validExclusivityStatus(exclStore.Runs[run.Source.RunID]), exclStore.Runs[run.Source.RunID], pickStr(validExclusivityStatus(exclStore.Reports[summary.ReportId]), exclStore.Reports[summary.ReportId], ExclusivityUnknown))
			rec := EngineSpeedRecord{Engine: display, TokensPerSecond: *pick(validReportSpeed(ev.OutputTPS), ev.OutputTPS, ev.SpeedTPS), ReportRef: summary.ReportId, binaryPath: str(run.Profile.Engine.BinaryPath), Measurement: ev, Exclusivity: excl, CreatedAt: str(summary.ModifiedAt)}
			var modelKeys []string
			for _, k := range append([]string{NormalizeModelEvidenceKey(run.Model), NormalizeModelEvidenceKey(filepath.Base(inputs.modelPath)), NormalizeModelEvidenceKey(inputs.modelPath)}, runAliases[run.Source.RunID]...) {
				modelKeys = appendUniqueStr(modelKeys, k)
			}
			for i := 0; i < len(modelKeys); i++ {
				for _, alias := range regAliases[modelKeys[i]] {
					modelKeys = appendUniqueStr(modelKeys, alias)
				}
			}
			for _, mk := range modelKeys {
				if buckets[mk] == nil {
					buckets[mk] = &bucket{displayName: strings.TrimSpace(run.Model), byEngine: map[string]EngineSpeedRecord{}}
				}
				b := buckets[mk]
				b.samples = append(b.samples, rec)
				if prev, exists := b.byEngine[key]; !exists || rec.TokensPerSecond > prev.TokensPerSecond || (rec.TokensPerSecond == prev.TokensPerSecond && rec.CreatedAt > prev.CreatedAt) {
					b.byEngine[key] = rec
				}
			}
		}
	}
	out := make(map[string]ModelEvidenceSummary, len(buckets))
	for mk, b := range buckets {
		records := slices.Collect(maps.Values(b.byEngine))
		sort.SliceStable(records, func(i, j int) bool {
			return pick(records[i].TokensPerSecond != records[j].TokensPerSecond, records[i].TokensPerSecond > records[j].TokensPerSecond, records[i].Engine < records[j].Engine)
		})
		out[mk] = ModelEvidenceSummary{samples: b.samples, Model: b.displayName, Best: ptr(records[0]), ByEngine: records}
	}
	return out
}
func (s *Service) BestSpeedFor(model, engine string) (*EngineSpeedRecord, bool) {
	mk := NormalizeModelEvidenceKey(model)
	summary, ok := s.ModelBenchmarkEvidence()[mk]
	if mk == "" || !ok || summary.Best == nil {
		return nil, false
	}
	if ek, _ := normalizeEvidenceEngine(engine); ek == "" {
		return ptr(*summary.Best), true
	} else if i := slices.IndexFunc(summary.ByEngine, func(r EngineSpeedRecord) bool { k, _ := normalizeEvidenceEngine(r.Engine); return k == ek }); i >= 0 {
		return ptr(summary.ByEngine[i]), true
	}
	return nil, false
}
