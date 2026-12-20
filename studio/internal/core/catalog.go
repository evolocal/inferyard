package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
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

type CatalogKind string
type EngineAcquireMode string
type ReleaseChannel string

const (
	CatalogEngine CatalogKind = "engine"
	CatalogModel  CatalogKind = "model"

	EngineAcquireDirect        EngineAcquireMode = "direct_download"
	EngineAcquireManagedSetup  EngineAcquireMode = "managed_setup"
	EngineAcquireManagedVenv   EngineAcquireMode = "managed_venv"
	EngineAcquireManualArchive EngineAcquireMode = "manual_archive"
	EngineAcquireExternalPage  EngineAcquireMode = "external_page"

	ReleaseStable     ReleaseChannel = "stable"
	ReleaseLatest     ReleaseChannel = "latest"
	ReleasePreRelease ReleaseChannel = "prerelease"
	ReleaseSnapshot   ReleaseChannel = "snapshot"

	catalogEngineBase               = "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b12232-f702476/"
	catalogEngineWindowsBase        = "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b10743-adfffbe/"
	catalogEngineUpstreamB12973Base = "https://github.com/ggml-org/llama.cpp/releases/download/b12973/"
	giB                             = int64(1 << 30)

	StrataCatalogVersion  = "v0.2.26"
	strataCatalogHomepage = "https://github.com/Niko1221/Strata"
	strataCatalogReleases = "https://github.com/Niko1221/Strata/releases"
	strataCatalogTagURL   = "https://github.com/Niko1221/Strata/releases/tag/v0.2.26"
	strataCatalogDownload = "https://github.com/Niko1221/Strata/releases/download/v0.2.26/"
)

var (
	liveCatalogGen        atomic.Uint64
	liveCatalogMu         sync.RWMutex
	liveCatalogSnapshot   *inferyard.ModelCatalogSnapshot
	cachedCatalogMu       sync.RWMutex
	cachedCatalogKey      string
	cachedCatalogRaw      *catalog.RawCatalog
	cachedEvidenceRaw     map[string][]catalog.RawEvidence
	cachedCatalogSource   string
	bundledBundleFileOnce sync.Once
	bundledBundleFilePath string

	linuxCUDA128Cudart = CatalogRuntimeArchive{
		URL:   "https://files.pythonhosted.org/packages/0d/9b/a997b638fcd068ad6e4d53b8551a7d30fe8b404d6f1804abf1df69838932/nvidia_cuda_runtime_cu12-12.8.90-py3-none-manylinux2014_x86_64.manylinux_2_17_x86_64.whl",
		Bytes: 954765, SHA256: "adade8dcbd0edf427b7204d480d6066d33902cab2a4707dcfc48a2d0fd44ab90",
	}
	linuxCUDA128Cublas = CatalogRuntimeArchive{
		URL:   "https://files.pythonhosted.org/packages/8f/b0/343560086301700f0009f8155413771e775e6e2af5bb8d73e2b895c08159/nvidia_cublas_cu12-12.8.5.5-py3-none-manylinux_2_27_x86_64.whl",
		Bytes: 594346061, SHA256: "9dfc0b26e565683cb15b7e273a0757ea4237948291036710a41e42207eba3e0b",
	}
	winCUDA124Cudart = CatalogRuntimeArchive{
		URL:   catalogEngineWindowsBase + "cudart-llama-bin-win-cuda-12.4-x64.zip",
		Bytes: 391443627, SHA256: "8c79a9b226de4b3cacfd1f83d24f962d0773be79f1e7b75c6af4ded7e32ae1d6",
	}
	strataPinnedTerminals = map[string]EngineArtifact{
		"darwin/arm64":  {Role: "engine", Version: StrataCatalogVersion, Filename: "strata-control-0.1.74-macos-arm64.tar.gz", Bytes: 43619808, SHA256: "2af3bf02d75b07cbc6f9ec0cea8fac41ffafb486ee0f50b91d7567affb8b1bc9"},
		"linux/amd64":   {Role: "engine", Version: StrataCatalogVersion, Filename: "strata-control-0.1.74.1-linux-x86_64.tar.gz", Bytes: 96458643, SHA256: "62de4006570bc270df2aae22432e78506812d99f9cfd2062d8d7d6798b12f7bd"},
		"windows/amd64": {Role: "engine", Version: StrataCatalogVersion, Filename: "strata-control-0.1.74.1-windows-x86_64.zip", Bytes: 63424306, SHA256: "ffc4848e65bacccc64487d9a1e0db330e5406edf2dfc8371828b916585f8cc68"},
	}
)

type CatalogRuntimeArchive struct {
	URL, SHA256 string
	Bytes       int64
}
type CatalogEntry struct {
	ID, Format, Title, Family, Publisher, Architecture, Parameters, Quantization string
	Kind                                                                         CatalogKind
	RecommendedContext, MinRAMBytes, Bytes, RuntimeBytes                         int64
	HomepageURL, Summary, URL, MirrorLabel, MirrorURL, SHA256, Profile           string
	RuntimeURL, RuntimeSHA256, Revision, Platform, PolystrataFamily              string
	PolystrataModel, Reason, Note                                                string
	RuntimeArchives                                                              []CatalogRuntimeArchive
}
type EngineArtifact struct {
	Role, Label, Version, Filename, URL, SHA256 string
	Bytes                                       int64
}
type EngineManagedVenvSpec struct {
	Python              string
	Packages, WheelURLs []string
}
type EnginePlatformBuild struct {
	ID, Platform, Variant string
	AcquireMode           EngineAcquireMode
	Profile               string
	Artifacts             []EngineArtifact
	ManagedSpec           *EngineManagedVenvSpec
	InstallCommand, Note  string
}
type EngineRelease struct {
	ID, Version, Revision, Distribution string
	Channel                             ReleaseChannel
	Recommended                         bool
	ReleaseURL                          string
	Builds                              []EnginePlatformBuild
}
type EngineFamilyCatalog struct {
	ID, Name, Description, ModelFormat, HomepageURL, ReleasesURL string
	SupportsWizard, ExternalApp                                  bool
	Releases                                                     []EngineRelease
}
type EngineCatalogProvider interface {
	FamilyID() string
	Catalog() EngineFamilyCatalog
}
type StaticEngineProvider struct{ Family EngineFamilyCatalog }

func (p StaticEngineProvider) FamilyID() string             { return p.Family.ID }
func (p StaticEngineProvider) Catalog() EngineFamilyCatalog { return clone(p.Family) }

type EngineCatalogRegistry struct {
	order    []string
	families map[string]EngineFamilyCatalog
}

func CatalogGeneration() uint64 { return liveCatalogGen.Load() }
func CurrentPlatform() string   { return runtime.GOOS + "/" + runtime.GOARCH }

func (e CatalogEntry) AllRuntimeArchives() []CatalogRuntimeArchive {
	if len(e.RuntimeArchives) > 0 {
		return slices.Clone(e.RuntimeArchives)
	}
	if e.RuntimeURL != "" {
		return []CatalogRuntimeArchive{{URL: e.RuntimeURL, Bytes: e.RuntimeBytes, SHA256: e.RuntimeSHA256}}
	}
	return nil
}

func (e CatalogEntry) ModelScopeOnly() bool {
	return e.Kind == CatalogModel && e.Format != "strata_pack" && strings.TrimSpace(e.URL) == "" && strings.TrimSpace(e.MirrorURL) != ""
}

func (e CatalogEntry) Downloadable() bool {
	if e.Reason != "" {
		return false
	}
	switch e.Kind {
	case CatalogEngine:
		lower := strings.ToLower(e.URL)
		return (strings.Contains(lower, "/llama.cpp/releases/") || strings.Contains(lower, "/kvmem/kvmem/releases/")) && isEngineArchive(lower) && validEngineSource(e.URL)
	case CatalogModel:
		if e.Format == "strata_pack" {
			return strings.TrimSpace(e.PolystrataFamily) != "" && strings.TrimSpace(e.PolystrataModel) != ""
		}
		target := pickStr(e.ModelScopeOnly(), e.MirrorURL, e.URL)
		return validSource(target) || (e.Format == "directory" && validDirectorySource(target))
	}
	return false
}

func (e CatalogEntry) SharesTitle() bool {
	count := 0
	for _, entry := range Catalog() {
		if entry.Kind == e.Kind && entry.Title == e.Title {
			if count++; count > 1 {
				return true
			}
		}
	}
	return false
}

func (e CatalogEntry) DisplayName() string {
	return pickStr(e.SharesTitle(), e.Title+" · "+PlatformLabel(e.Platform), e.Title)
}

func PlatformLabel(platform string) string {
	if platform == "any" {
		return l10n.TR("core.catalog.platform.any")
	}
	osName, arch, ok := strings.Cut(platform, "/")
	if !ok {
		return platform
	}
	osName = cmp.Or(map[string]string{"darwin": "macOS", "linux": "Linux", "windows": "Windows"}[osName], osName)
	return osName + " " + pickStr(arch == "amd64", "x64", arch)
}

func Catalog() []CatalogEntry { return append(catalogEngineEntries(), unifiedModelCatalogEntries()...) }

func CatalogEntryByID(id string) (CatalogEntry, bool) {
	cat := Catalog()
	if i := slices.IndexFunc(cat, func(e CatalogEntry) bool { return e.ID == id }); i >= 0 {
		return cat[i], true
	}
	return CatalogEntry{}, false
}

func CatalogEntryByURL(u string) (CatalogEntry, bool) {
	if u == "" {
		return CatalogEntry{}, false
	}
	cat := Catalog()
	if i := slices.IndexFunc(cat, func(e CatalogEntry) bool { return e.URL == u || e.MirrorURL == u }); i >= 0 {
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
	linuxCUDA := []CatalogRuntimeArchive{linuxCUDA128Cudart, linuxCUDA128Cublas}
	linuxCUDANote, linuxManual, manualReg, cudaPrep, pyVenv, ninferNote := l10n.TR("core.catalog.engine.linux_cuda.note"), l10n.TR("core.catalog.reason.linux_manual_engine"), l10n.TR("core.catalog.reason.manual_engine_register"), l10n.TR("core.catalog.reason.cuda_runtime_prepare"), l10n.TR("core.catalog.reason.python_wheel_venv"), l10n.TR("core.catalog.engine.ninfer_win_cuda.note")
	ninferBase := "https://github.com/kvmem/kvmem/releases/download/v0.19.1/kvmem-v0.19.1-windows-x64-nvidia-"

	entries := []CatalogEntry{
		{ID: "engine-macos-arm64", Kind: CatalogEngine, Title: "llama-server", Family: "llama-cpp", URL: catalogEngineBase + "llama-prism-b12232-f702476-bin-macos-arm64.tar.gz", Bytes: 13217281, SHA256: "d39332891793dfcaf690ed86a783bd3eda30c5a855c453c179a197236243e19d", Revision: "prism-b12232-f702476", Platform: "darwin/arm64"},
		{ID: "engine-macos-x64", Kind: CatalogEngine, Title: "llama-server", Family: "llama-cpp", URL: catalogEngineBase + "llama-prism-b12232-f702476-bin-macos-x64.tar.gz", Bytes: 12636129, SHA256: "cd690318a3cc0418f723ceb31d162307835433d028cac371aaebebf16a2d9a58", Revision: "prism-b12232-f702476", Platform: "darwin/amd64"},
		{ID: "engine-linux-x64", Kind: CatalogEngine, Title: "llama-server", Family: "llama-cpp", URL: catalogEngineBase + "llama-prism-b12232-f702476-bin-ubuntu-x64.tar.gz", Bytes: 19834002, SHA256: "c768a086d35baebcd836c68d4eeecf12c5221b6c6123aeed3c8d9b15e9dedbea", Revision: "prism-b12232-f702476", Platform: "linux/amd64"},
		{ID: "engine-linux-cuda-x64", Kind: CatalogEngine, Title: "llama-server · CUDA 12.8", Family: "llama-cpp", URL: catalogEngineBase + "llama-prism-b12232-f702476-bin-linux-cuda-12.8-x64.tar.gz", Bytes: 227998718, SHA256: "5aeef1a6c543765a488920a771c4cde0931b95f4cb52dfa9aa3c7e0e106d329f", RuntimeArchives: linuxCUDA, Revision: "prism-b12232-f702476", Platform: "linux/amd64", Note: linuxCUDANote},
		{ID: "engine-linux-arm64", Kind: CatalogEngine, Title: "llama-server", Family: "llama-cpp", URL: catalogEngineBase + "llama-prism-b12232-f702476-bin-ubuntu-arm64.tar.gz", Bytes: 15091998, SHA256: "fd96b0a238c8efe51abfe1f27d025d83db80583761efa860c2ac3faab5f0b3de", Revision: "prism-b12232-f702476", Platform: "linux/arm64", Reason: linuxManual},
		{ID: "engine-windows-x64", Kind: CatalogEngine, Title: "llama-server", Family: "llama-cpp", URL: catalogEngineWindowsBase + "llama-prism-b10743-adfffbe-bin-win-cpu-x64.zip", Bytes: 19441568, SHA256: "d0b3016c9cc4bc1385de68be034adee570277ba952dd94292ba3888b7f18cc44", Profile: "prism-b10743-adfffbe-win-cpu-x64", Revision: "prism-b10743-adfffbe", Platform: "windows/amd64"},
		{ID: "engine-windows-cuda-x64", Kind: CatalogEngine, Title: "llama-server · CUDA 12.4", Family: "llama-cpp", URL: catalogEngineWindowsBase + "llama-prism-b10743-adfffbe-bin-win-cuda-12.4-x64.zip", Bytes: 257322810, SHA256: "1b849f713bee42fda258de83770cd422e8f48dd631ce370eb0641f6458c69d87", Profile: "prism-b10743-adfffbe-win-cuda-12.4-x64", RuntimeURL: winCUDA124Cudart.URL, RuntimeBytes: winCUDA124Cudart.Bytes, RuntimeSHA256: winCUDA124Cudart.SHA256, Revision: "prism-b10743-adfffbe", Platform: "windows/amd64", Note: l10n.TR("core.catalog.engine.win_cuda.note")},
		{ID: "runtime-windows-cuda-cudart", Kind: CatalogEngine, Title: l10n.TR("core.catalog.runtime.win_cuda.title"), Family: "llama-cpp", URL: winCUDA124Cudart.URL, Bytes: winCUDA124Cudart.Bytes, SHA256: winCUDA124Cudart.SHA256, Revision: "prism-b10743-adfffbe", Platform: "windows/amd64", Reason: cudaPrep},
		{ID: "engine-upstream-b12973-macos-arm64", Kind: CatalogEngine, Title: "llama-server · b12973", Family: "llama-cpp", URL: catalogEngineUpstreamB12973Base + "llama-b12973-bin-macos-arm64.tar.gz", Bytes: 17065928, SHA256: "532a020383a8f6a6431a5ea84bf8c65e5cfa8e6be6a89d1f6ef40d5a283b366e", Revision: "b12973-59b716523", Platform: "darwin/arm64"},
		{ID: "engine-upstream-b12973-macos-x64", Kind: CatalogEngine, Title: "llama-server · b12973", Family: "llama-cpp", URL: catalogEngineUpstreamB12973Base + "llama-b12973-bin-macos-x64.tar.gz", Bytes: 12778121, SHA256: "2a80b40f2e5aab0fea20d3bd06e9ab3cae88188d15dcc2d5957609b08b2365b3", Revision: "b12973-59b716523", Platform: "darwin/amd64", Reason: manualReg},
		{ID: "engine-upstream-b12973-linux-x64", Kind: CatalogEngine, Title: "llama-server · b12973", Family: "llama-cpp", URL: catalogEngineUpstreamB12973Base + "llama-b12973-bin-ubuntu-x64.tar.gz", Bytes: 23770836, SHA256: "ab43171d0d7abe93d89c5eb87f4e0979ed1f576a151e60ffda3562d6fd347b04", Revision: "b12973-59b716523", Platform: "linux/amd64"},
		{ID: "engine-upstream-b12973-linux-cuda-x64", Kind: CatalogEngine, Title: "llama-server · b12973 · CUDA 12.8", Family: "llama-cpp", URL: catalogEngineUpstreamB12973Base + "llama-b12973-bin-ubuntu-cuda-12.8-x64.tar.gz", Bytes: 229761544, SHA256: "82b3f9079add7d141315bb194bd8b2e875b8c00f1960f9e16227be2a38733f36", RuntimeArchives: linuxCUDA, Revision: "b12973-59b716523", Platform: "linux/amd64", Note: linuxCUDANote},
		{ID: "engine-upstream-b12973-linux-arm64", Kind: CatalogEngine, Title: "llama-server · b12973", Family: "llama-cpp", URL: catalogEngineUpstreamB12973Base + "llama-b12973-bin-ubuntu-arm64.tar.gz", Bytes: 19311484, SHA256: "465f5a667489d0f5505cafe40157e19b85d41cc1850cf3cac4d8e5189933d265", Revision: "b12973-59b716523", Platform: "linux/arm64", Reason: linuxManual},
		{ID: "engine-upstream-b12973-win-x64", Kind: CatalogEngine, Title: "llama-server · b12973", Family: "llama-cpp", URL: catalogEngineUpstreamB12973Base + "llama-b12973-bin-win-cpu-x64.zip", Bytes: 25598826, SHA256: "617e10f8d9ad0029660fa2507c330e2141f98fb29c8712af6f4e4af7a2b3785f", Revision: "b12973-59b716523", Platform: "windows/amd64", Reason: manualReg},
		{ID: "runtime-linux-cuda-cudart", Kind: CatalogEngine, Title: l10n.TR("core.catalog.runtime.linux_cuda_cudart.title"), Family: "llama-cpp", URL: linuxCUDA128Cudart.URL, Bytes: linuxCUDA128Cudart.Bytes, SHA256: linuxCUDA128Cudart.SHA256, Revision: "12.8.90", Platform: "linux/amd64", Reason: cudaPrep},
		{ID: "runtime-linux-cuda-cublas", Kind: CatalogEngine, Title: l10n.TR("core.catalog.runtime.linux_cuda_cublas.title"), Family: "llama-cpp", URL: linuxCUDA128Cublas.URL, Bytes: linuxCUDA128Cublas.Bytes, SHA256: linuxCUDA128Cublas.SHA256, Revision: "12.8.5.5", Platform: "linux/amd64", Reason: cudaPrep},
		{ID: "engine-mlx-lm", Kind: CatalogEngine, Title: "mlx-lm " + provisioning.MLXLMVersion, Family: "mlx-lm", URL: provisioning.MLXLMWheelURL, Bytes: provisioning.MLXLMWheelBytes, SHA256: provisioning.MLXLMWheelSHA256, Revision: provisioning.MLXLMVersion, Platform: "darwin/arm64", Reason: pyVenv},
		{ID: "runtime-mlx", Kind: CatalogEngine, Title: "mlx " + provisioning.MLXRuntimeVersion, Family: "mlx-lm", URL: provisioning.MLXRuntimeWheelURL, Bytes: provisioning.MLXRuntimeWheelBytes, SHA256: provisioning.MLXRuntimeWheelSHA256, Revision: provisioning.MLXRuntimeVersion, Platform: "darwin/arm64", Reason: pyVenv},
		{ID: "runtime-mlx-vlm", Kind: CatalogEngine, Title: "mlx-vlm " + provisioning.MLXVLMVersion, Family: "mlx-lm", URL: provisioning.MLXVLMWheelURL, Bytes: provisioning.MLXVLMWheelBytes, SHA256: provisioning.MLXVLMWheelSHA256, Revision: provisioning.MLXVLMVersion, Platform: "darwin/arm64", Reason: pyVenv},
		{ID: "engine-vllm", Kind: CatalogEngine, Title: "vLLM " + provisioning.VLLMVersion + " (CPU)", Family: "vllm", URL: provisioning.VLLMDarwinWheelURL, Bytes: provisioning.VLLMDarwinWheelBytes, SHA256: provisioning.VLLMDarwinWheelSHA256, Revision: "v" + provisioning.VLLMVersion, Platform: "darwin/arm64", Reason: pyVenv},
		{ID: "engine-vllm-metal", Kind: CatalogEngine, Title: "vllm-metal " + provisioning.VLLMVersion, Family: "vllm", URL: provisioning.VLLMMetalWheelURL, Bytes: provisioning.VLLMMetalWheelBytes, SHA256: provisioning.VLLMMetalWheelSHA256, Revision: "v" + provisioning.VLLMVersion, Platform: "darwin/arm64", Reason: pyVenv},
		{ID: "engine-omlx", Kind: CatalogEngine, Title: "oMLX " + provisioning.OMLXVersion, Family: "omlx", URL: provisioning.OMLXWheelURL, Bytes: provisioning.OMLXWheelBytes, SHA256: provisioning.OMLXWheelSHA256, Revision: provisioning.OMLXVersion, Platform: "darwin/arm64", Reason: pyVenv},
		{ID: "engine-polystrata", Kind: CatalogEngine, Title: "PolyStrata v0.2.20-poly.5", Family: "polystrata", URL: polystrataDefaultSourceURL, Bytes: polystrataDefaultSourceBytes, SHA256: polystrataDefaultSourceSHA256, Revision: "v0.2.20-poly.5", Platform: "any", Reason: l10n.TR("core.catalog.reason.polystrata_managed")},
	}
	for _, g := range []struct {
		s string
		b int64
		h string
	}{
		{"40", 1163191191, "9af7f0e7c51a77c452b66e176d9ae50a7a5c13f1bafc3dd242fb86395a796ecd"},
		{"50", 1069379363, "822b18bd904e3b04a015c56cc0ca4aaef04499e3e801548dd9cd9e2656528854"},
		{"30", 1169737483, "9dbfdcf1e893cd60ba05a7f8b5a60522a472c1a2a5772bcbcfcf6a2650c0ea9c"},
		{"20", 1359916065, "98afb7e9d851cda935b440a9d2a9bbf74cdedc5754ce01aee358187447f46f20"},
	} {
		entries = append(entries, CatalogEntry{
			ID: "engine-ninfer-win-cuda-rtx" + g.s + "-x64", Kind: CatalogEngine, Title: "NInfer 0.19.ninfer1 · RTX " + g.s + " (CUDA 13.2)",
			Family: "ninfer", URL: ninferBase + g.s + "-unified.zip", Bytes: g.b, SHA256: g.h, Revision: "0.19.ninfer1", Platform: "windows/amd64", Note: ninferNote,
		})
	}
	return entries
}

// --- Engine Catalog Registry & Providers ---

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
		r.order = append(r.order, in.ID)
		r.families[in.ID] = in
		return
	}
	ex.Name, ex.Description = cmp.Or(ex.Name, in.Name), cmp.Or(ex.Description, in.Description)
	ex.ModelFormat, ex.HomepageURL, ex.ReleasesURL = cmp.Or(ex.ModelFormat, in.ModelFormat), cmp.Or(ex.HomepageURL, in.HomepageURL), cmp.Or(ex.ReleasesURL, in.ReleasesURL)
	ex.SupportsWizard, ex.ExternalApp = ex.SupportsWizard || in.SupportsWizard, ex.ExternalApp || in.ExternalApp
	merged := slices.Clone(ex.Releases)
	for _, rel := range in.Releases {
		if i := slices.IndexFunc(merged, func(cur EngineRelease) bool { return rel.ID != "" && cur.ID == rel.ID }); i >= 0 {
			merged[i] = rel
		} else {
			merged = append(merged, rel)
		}
	}
	ex.Releases = SortEngineReleases(merged)
	r.families[in.ID] = ex
}

func (r *EngineCatalogRegistry) Families() []EngineFamilyCatalog {
	if r == nil {
		return nil
	}
	out := make([]EngineFamilyCatalog, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, clone(r.families[id]))
	}
	return out
}

func (r *EngineCatalogRegistry) FamilyByID(id string) (EngineFamilyCatalog, bool) {
	if r == nil || r.families == nil {
		return EngineFamilyCatalog{}, false
	}
	fam, ok := r.families[id]
	return clone(fam), ok
}

func ReleaseChannelRank(ch ReleaseChannel) int {
	if rank, ok := map[ReleaseChannel]int{ReleaseStable: 0, ReleaseLatest: 1, ReleasePreRelease: 2, ReleaseSnapshot: 3}[ch]; ok {
		return rank
	}
	return 4
}

func SortEngineReleases(releases []EngineRelease) []EngineRelease {
	out := clone(releases)
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := ReleaseChannelRank(out[i].Channel), ReleaseChannelRank(out[j].Channel); ri != rj {
			return ri < rj
		}
		return out[i].Recommended && !out[j].Recommended
	})
	return out
}

func (f EngineFamilyCatalog) ReleasesForPlatform(platform string, stableOnly bool) []EngineRelease {
	var out []EngineRelease
	for _, rel := range f.Releases {
		if stableOnly && rel.Channel != ReleaseStable && rel.Channel != ReleaseLatest {
			continue
		}
		if builds := rel.BuildsForPlatform(platform); len(builds) > 0 {
			cp := rel
			cp.Builds = builds
			out = append(out, cp)
		}
	}
	return SortEngineReleases(out)
}

func (r EngineRelease) Platforms() []string {
	var out []string
	for _, b := range r.Builds {
		if b.Platform != "" && !slices.Contains(out, b.Platform) {
			out = append(out, b.Platform)
		}
	}
	return out
}

func (r EngineRelease) BuildsForPlatform(platform string) []EnginePlatformBuild {
	var out []EnginePlatformBuild
	for _, b := range r.Builds {
		if platform == "" || platform == "all" || b.Platform == platform || b.Platform == "any" {
			out = append(out, clone(b))
		}
	}
	return out
}

func (b EnginePlatformBuild) PrimaryURL() string {
	if len(b.Artifacts) == 0 {
		return ""
	}
	return b.Artifacts[0].URL
}
func (b EnginePlatformBuild) TotalBytes() int64 {
	var total int64
	for _, a := range b.Artifacts {
		if a.Bytes > 0 {
			total += a.Bytes
		}
	}
	return total
}
func (b EnginePlatformBuild) CanDirectDownloadOn(plat string) bool {
	return b.AcquireMode == EngineAcquireDirect && (b.Platform == plat || b.Platform == "any")
}
func (b EnginePlatformBuild) CanManagedVenvInstallOn(plat string) bool {
	return b.AcquireMode == EngineAcquireManagedVenv && b.ManagedSpec != nil && (b.Platform == plat || b.Platform == "any")
}

func lookupTR[K comparable](m map[K]string, key K, fallback string) string {
	if trKey, ok := m[key]; ok {
		return l10n.TR(trKey)
	}
	return fallback
}

func ChannelLabel(ch ReleaseChannel) string {
	return lookupTR(map[ReleaseChannel]string{ReleaseStable: "core.engine_catalog.channel.stable", ReleaseLatest: "core.engine_catalog.channel.latest", ReleasePreRelease: "core.engine_catalog.channel.prerelease", ReleaseSnapshot: "core.engine_catalog.channel.snapshot"}, ch, string(ch))
}
func DistributionLabel(dist string) string {
	return lookupTR(map[string]string{"ggml-org": "core.engine_catalog.distribution.ggml_org", "prismml": "core.engine_catalog.distribution.prismml"}, strings.ToLower(strings.TrimSpace(dist)), dist)
}
func AcquireModeLabel(mode EngineAcquireMode) string {
	return lookupTR(map[EngineAcquireMode]string{EngineAcquireDirect: "core.engine_catalog.acquire.direct", EngineAcquireManagedSetup: "core.engine_catalog.acquire.managed_setup", EngineAcquireManagedVenv: "core.engine_catalog.acquire.managed_venv", EngineAcquireManualArchive: "core.engine_catalog.acquire.manual_archive", EngineAcquireExternalPage: "core.engine_catalog.acquire.external_page"}, mode, string(mode))
}
func ModelFormatLabel(format string) string {
	if format == "gguf" {
		return "GGUF"
	}
	return lookupTR(map[string]string{"directory": "core.engine_catalog.model_format.directory", "strata_pack": "core.engine_catalog.model_format.polystrata_pack", "strata": "core.engine_catalog.model_format.strata", "ninfer": "core.engine_catalog.model_format.ninfer"}, format, format)
}

func IsPrismLlamaEngine(name, ver, dist string) bool {
	return containsAnySub(strings.ToLower(name+" "+ver+" "+dist), "prism")
}

func EngineFamilyHomepageURL(family, name, ver, dist string) string {
	cat := DefaultEngineCatalog()
	fid := strings.ToLower(strings.TrimSpace(family))
	fam, ok := cat.FamilyByID(fid)
	if !ok {
		if fid = version.NormalizeCatalogFamilyID(family, name); fid == "" {
			return ""
		}
		if fam, ok = cat.FamilyByID(fid); !ok {
			return ""
		}
	}
	if fid == "llama-cpp" {
		return pickStr(IsPrismLlamaEngine(name, ver, dist), "https://github.com/PrismML-Eng/llama.cpp", "https://github.com/ggml-org/llama.cpp")
	}
	return strings.TrimSpace(fam.HomepageURL)
}

func DefaultEngineCatalog() *EngineCatalogRegistry {
	entryByID := map[string]CatalogEntry{}
	for _, e := range catalogEngineEntries() {
		entryByID[e.ID] = e
	}
	urlFile := func(raw string) string {
		if u, err := url.Parse(raw); err == nil && u.Path != "" {
			if b := path.Base(u.Path); b != "." && b != "/" {
				return b
			}
		}
		return ""
	}
	trOpt := func(k string) string {
		if k == "" {
			return ""
		}
		return l10n.TR(k)
	}
	art := func(id, role, label, ver string) EngineArtifact {
		e := entryByID[id]
		return EngineArtifact{Role: role, Label: label, Version: cmp.Or(ver, e.Revision), Filename: urlFile(e.URL), URL: e.URL, Bytes: e.Bytes, SHA256: e.SHA256}
	}
	cBuild := func(id, plat, variant string, mode EngineAcquireMode, label, ver, noteKey string, extra ...EngineArtifact) EnginePlatformBuild {
		return EnginePlatformBuild{ID: id, Platform: plat, Variant: variant, AcquireMode: mode, Profile: entryByID[id].Profile, Artifacts: append([]EngineArtifact{art(id, "engine", label, ver)}, extra...), Note: trOpt(noteKey)}
	}
	rBuild := func(id, plat, variant, ver, relURL, cmd, noteKey string) EnginePlatformBuild {
		return EnginePlatformBuild{ID: id, Platform: plat, Variant: variant, AcquireMode: EngineAcquireExternalPage, Artifacts: []EngineArtifact{{Role: "release_page", Label: l10n.TRf("core.engine_catalog.artifact.release_page", "version", ver), Version: ver, URL: relURL}}, InstallCommand: cmd, Note: trOpt(noteKey)}
	}
	linuxCUDA := []EngineArtifact{art("runtime-linux-cuda-cudart", "runtime", "CUDA 12.8 (cudart)", "12.8.90"), art("runtime-linux-cuda-cublas", "runtime", "CUDA 12.8 (cuBLAS)", "12.8.5.5")}
	psSrc := art("engine-polystrata", "source", "PolyStrata v0.2.20-poly.5", "v0.2.20-poly.5")
	psBuild := func(id, plat, variant, outFlag, backend, noteKey string) EnginePlatformBuild {
		arts, cmd := []EngineArtifact{psSrc}, "inferyard engine prepare-polystrata --engine-only --out "+outFlag+" --backend "+backend
		if spec, ok := defaultPolystrataPrebuilt(plat); ok {
			arts = append(arts, EngineArtifact{Role: "engine", Label: "PolyStrata (" + PlatformLabel(plat) + ")", Version: polystrataPinnedTag, Filename: spec.Filename, URL: spec.URL, Bytes: spec.Bytes, SHA256: spec.SHA256})
			cmd += " --prebuilt-source " + spec.URL
		}
		return EnginePlatformBuild{ID: id, Platform: plat, Variant: variant, AcquireMode: EngineAcquireManagedSetup, Artifacts: arts, InstallCommand: cmd, Note: l10n.TR(noteKey)}
	}
	strataBuild := func(plat, varKey, noteKey string) EnginePlatformBuild {
		var arts []EngineArtifact
		if a, ok := strataPinnedTerminals[plat]; ok {
			a.Label, a.URL = l10n.TR("core.engine_catalog.artifact.strata_terminal"), strataCatalogDownload+a.Filename
			arts = []EngineArtifact{a, {Role: "update_feed", Label: l10n.TR("core.engine_catalog.artifact.strata_feed"), Version: StrataCatalogVersion, Filename: "strata-feed.json", URL: strataCatalogDownload + "strata-feed.json"}}
		}
		return EnginePlatformBuild{ID: "engine-strata-" + strings.ReplaceAll(plat, "/", "-"), Platform: plat, Variant: l10n.TR(varKey), AcquireMode: EngineAcquireManagedSetup, Artifacts: arts, InstallCommand: "inferyard engine prepare-strata --out ./strata", Note: l10n.TR(noteKey)}
	}

	const b12232, b10743 = "prism-b12232-f702476", "prism-b10743-adfffbe"
	const b12973URL, v100URL, b11146URL = "https://github.com/ggml-org/llama.cpp/releases/tag/b12973", "https://github.com/ggml-org/llama.cpp/releases/tag/v1.0.0", "https://github.com/ggml-org/llama.cpp/releases/tag/b11146"
	winCUDA := entryByID["engine-windows-cuda-x64"]
	extraMLX := provisioning.ManagedVenvInstallPackages("mlx-lm")
	mlxCmd := "uv venv ~/.venvs/mlx-lm --python " + provisioning.DefaultManagedVenvPython + " && uv pip install --python ~/.venvs/mlx-lm/bin/python mlx-lm==" + provisioning.MLXLMVersion + " mlx==" + provisioning.MLXRuntimeVersion + " mlx-vlm==" + provisioning.MLXVLMVersion
	if len(extraMLX) > 0 {
		mlxCmd += " " + strings.Join(extraMLX, " ")
	}
	vllmTag, vllmLinuxCmd := "https://github.com/vllm-project/vllm/releases/tag/v0.31.0", "uv venv ~/.venvs/vllm --python 3.12 && uv pip install --python ~/.venvs/vllm/bin/python vllm==0.31.0"
	vllmRelArt := []EngineArtifact{{Role: "release_page", Label: l10n.TRf("core.engine_catalog.artifact.release_page", "version", "vLLM v0.31.0"), Version: "v0.31.0", URL: vllmTag}}
	var ninferBuilds []EnginePlatformBuild
	for _, g := range []struct{ series, sm string }{{"40", "sm_89"}, {"50", "sm_120"}, {"30", "sm_86"}, {"20", "sm_75"}} {
		ninferBuilds = append(ninferBuilds, cBuild("engine-ninfer-win-cuda-rtx"+g.series+"-x64", "windows/amd64", "CUDA 13.2 · RTX "+g.series+" ("+g.sm+")", EngineAcquireDirect, "ninfer-kvmem-server (RTX "+g.series+")", "0.19.ninfer1", "core.engine_catalog.note.ninfer_win_cuda"))
	}
	omlxEntry := entryByID["engine-omlx"]
	fam := func(id, name, descKey, fmtName, home, rels string, releases ...EngineRelease) EngineCatalogProvider {
		return StaticEngineProvider{Family: EngineFamilyCatalog{
			ID: id, Name: name, Description: l10n.TR(descKey), ModelFormat: fmtName,
			HomepageURL: home, ReleasesURL: rels, SupportsWizard: true, Releases: releases,
		}}
	}
	return NewEngineCatalogRegistry(
		fam("polystrata", "PolyStrata", "core.engine_catalog.description.polystrata", "gguf", "https://github.com/simplexai-labs/PolyStrata", "https://github.com/simplexai-labs/PolyStrata/releases",
			EngineRelease{
				ID: "polystrata-v0.2.20-poly.5", Version: "v0.2.20-poly.5", Revision: "v0.2.20-poly.5", Distribution: "simplexai-labs", Channel: ReleaseStable, Recommended: true,
				ReleaseURL: "https://github.com/simplexai-labs/PolyStrata/releases/tag/v0.2.20-poly.5",
				Builds: []EnginePlatformBuild{
					psBuild("engine-polystrata-macos-arm64", "darwin/arm64", "Apple Silicon (Metal)", "./polystrata", "metal", "core.engine_catalog.note.polystrata_macos"),
					psBuild("engine-polystrata-win-x64", "windows/amd64", "NVIDIA CUDA", `.\polystrata`, "cuda", "core.engine_catalog.note.polystrata_win"),
					psBuild("engine-polystrata-linux-x64", "linux/amd64", "NVIDIA CUDA", "./polystrata", "cuda", "core.engine_catalog.note.polystrata_linux"),
				},
			},
		),
		fam("strata", "Strata", "core.engine_catalog.description.strata", "strata", strataCatalogHomepage, strataCatalogReleases,
			EngineRelease{
				ID: "strata-v0.2.26", Version: StrataCatalogVersion, Revision: StrataCatalogVersion, Distribution: "Niko1221", Channel: ReleaseStable, Recommended: true, ReleaseURL: strataCatalogTagURL,
				Builds: []EnginePlatformBuild{
					strataBuild("darwin/arm64", "core.engine_catalog.variant.strata_macos", "core.engine_catalog.note.strata_macos"),
					strataBuild("linux/amd64", "core.engine_catalog.variant.strata_linux", "core.engine_catalog.note.strata_linux"),
					strataBuild("windows/amd64", "core.engine_catalog.variant.strata_windows", "core.engine_catalog.note.strata_win"),
				},
			},
		),
		fam("llama-cpp", "llama.cpp", "core.engine_catalog.description.llama_cpp", "gguf", "https://github.com/ggml-org/llama.cpp", "https://github.com/ggml-org/llama.cpp/releases",
			EngineRelease{ID: "llama-cpp-upstream-b12973", Version: "b12973", Revision: "b12973-59b716523", Distribution: "ggml-org", Channel: ReleaseSnapshot, Recommended: true, ReleaseURL: b12973URL, Builds: []EnginePlatformBuild{
				cBuild("engine-upstream-b12973-macos-arm64", "darwin/arm64", "Metal / CPU", EngineAcquireDirect, "llama-server", "b12973", ""),
				cBuild("engine-upstream-b12973-macos-x64", "darwin/amd64", "CPU", EngineAcquireManualArchive, "llama-server", "b12973", "core.engine_catalog.note.download_extract_register"),
				cBuild("engine-upstream-b12973-linux-x64", "linux/amd64", "CPU", EngineAcquireDirect, "llama-server", "b12973", ""),
				cBuild("engine-upstream-b12973-linux-cuda-x64", "linux/amd64", "CUDA 12.8", EngineAcquireDirect, "llama-server (CUDA 12.8)", "b12973", "core.engine_catalog.note.llama_linux_cuda", linuxCUDA...),
				cBuild("engine-upstream-b12973-linux-arm64", "linux/arm64", "CPU", EngineAcquireManualArchive, "llama-server", "b12973", "core.engine_catalog.note.download_extract_register"),
				cBuild("engine-upstream-b12973-win-x64", "windows/amd64", "CPU", EngineAcquireManualArchive, "llama-server", "b12973", "core.engine_catalog.note.download_extract_register"),
				rBuild("llama-upstream-b12973-win-cuda-x64", "windows/amd64", "CUDA 12.4", "b12973", b12973URL, "", "core.engine_catalog.note.gpu_archive_register"),
			}},
			EngineRelease{ID: "llama-cpp-upstream-v1.0.0", Version: "v1.0.0", Revision: "v1.0.0", Distribution: "ggml-org", Channel: ReleaseStable, ReleaseURL: v100URL, Builds: []EnginePlatformBuild{
				rBuild("llama-upstream-v1.0.0-macos-arm64", "darwin/arm64", "Metal / CPU", "v1.0.0", v100URL, "brew install llama.cpp", "core.engine_catalog.note.homebrew_or_release_register"),
				rBuild("llama-upstream-v1.0.0-macos-x64", "darwin/amd64", "CPU", "v1.0.0", v100URL, "brew install llama.cpp", "core.engine_catalog.note.homebrew_or_release_register"),
				rBuild("llama-upstream-v1.0.0-win-x64", "windows/amd64", "CPU / CUDA", "v1.0.0", v100URL, "irm https://llama.app/install.ps1 | iex", "core.engine_catalog.note.script_or_release_register"),
				rBuild("llama-upstream-v1.0.0-linux-x64", "linux/amd64", "CPU / CUDA", "v1.0.0", v100URL, "curl -LsSf https://llama.app/install.sh | sh", "core.engine_catalog.note.script_or_release_register"),
				rBuild("llama-upstream-v1.0.0-linux-arm64", "linux/arm64", "CPU", "v1.0.0", v100URL, "curl -LsSf https://llama.app/install.sh | sh", ""),
			}},
			EngineRelease{ID: "llama-cpp-upstream-b11146", Version: "b11146", Revision: "b11146-7fe450e19", Distribution: "ggml-org", Channel: ReleaseSnapshot, ReleaseURL: b11146URL, Builds: []EnginePlatformBuild{
				rBuild("llama-upstream-b11146-macos-arm64", "darwin/arm64", "Metal / CPU", "b11146", b11146URL, "", "core.engine_catalog.note.download_and_extract_register"),
				rBuild("llama-upstream-b11146-macos-x64", "darwin/amd64", "CPU", "b11146", b11146URL, "", "core.engine_catalog.note.download_and_extract_register"),
				rBuild("llama-upstream-b11146-win-x64", "windows/amd64", "CPU / CUDA", "b11146", b11146URL, "", "core.engine_catalog.note.gpu_archive_register"),
				rBuild("llama-upstream-b11146-linux-x64", "linux/amd64", "CPU", "b11146", b11146URL, "", "core.engine_catalog.note.download_and_extract_register"),
				rBuild("llama-upstream-b11146-linux-arm64", "linux/arm64", "CPU", "b11146", b11146URL, "", ""),
			}},
			EngineRelease{ID: "llama-cpp-prism-b12232", Version: b12232, Revision: b12232, Distribution: "PrismML", Channel: ReleaseStable, ReleaseURL: "https://github.com/PrismML-Eng/llama.cpp/releases/tag/" + b12232, Builds: []EnginePlatformBuild{
				cBuild("engine-macos-arm64", "darwin/arm64", "Metal / CPU", EngineAcquireDirect, "llama-server", b12232, ""),
				cBuild("engine-macos-x64", "darwin/amd64", "CPU", EngineAcquireDirect, "llama-server", b12232, ""),
				cBuild("engine-linux-x64", "linux/amd64", "CPU", EngineAcquireDirect, "llama-server", b12232, ""),
				cBuild("engine-linux-cuda-x64", "linux/amd64", "CUDA 12.8", EngineAcquireDirect, "llama-server (CUDA 12.8)", b12232, "core.engine_catalog.note.llama_linux_cuda", linuxCUDA...),
				cBuild("engine-linux-arm64", "linux/arm64", "CPU", EngineAcquireManualArchive, "llama-server", b12232, "core.engine_catalog.note.download_extract_register"),
			}},
			EngineRelease{ID: "llama-cpp-prism-b10743", Version: b10743, Revision: b10743, Distribution: "PrismML", Channel: ReleaseStable, ReleaseURL: "https://github.com/PrismML-Eng/llama.cpp/releases/tag/" + b10743, Builds: []EnginePlatformBuild{
				cBuild("engine-windows-x64", "windows/amd64", "CPU", EngineAcquireDirect, "llama-server", b10743, ""),
				cBuild("engine-windows-cuda-x64", "windows/amd64", "CUDA 12.4", EngineAcquireDirect, "llama-server (CUDA 12.4)", b10743, "core.engine_catalog.note.llama_win_cuda",
					EngineArtifact{Role: "runtime", Label: "CUDA 12.4 (cudart)", Version: "12.4", Filename: urlFile(winCUDA.RuntimeURL), URL: winCUDA.RuntimeURL, Bytes: winCUDA.RuntimeBytes, SHA256: winCUDA.RuntimeSHA256}),
			}},
		),
		fam("mlx-lm", "mlx-lm", "core.engine_catalog.description.mlx_lm", "directory", "https://github.com/ml-explore/mlx-lm", "https://pypi.org/project/mlx-lm/#history",
			EngineRelease{
				ID: "mlx-lm-0.32.2", Version: provisioning.MLXLMVersion, Revision: provisioning.MLXLMVersion, Distribution: "PyPI", Channel: ReleaseStable, Recommended: true,
				ReleaseURL: "https://pypi.org/project/mlx-lm/" + provisioning.MLXLMVersion + "/",
				Builds: []EnginePlatformBuild{{
					ID: "engine-mlx-lm-macos-arm64", Platform: "darwin/arm64", Variant: "Python venv", AcquireMode: EngineAcquireManagedVenv,
					Artifacts:      []EngineArtifact{art("engine-mlx-lm", "engine", "mlx-lm", provisioning.MLXLMVersion), art("runtime-mlx", "runtime", "mlx", provisioning.MLXRuntimeVersion), art("runtime-mlx-vlm", "runtime", "mlx-vlm", provisioning.MLXVLMVersion)},
					ManagedSpec:    &EngineManagedVenvSpec{Python: provisioning.DefaultManagedVenvPython, WheelURLs: provisioning.ManagedVenvInstallWheelURLs("mlx-lm"), Packages: extraMLX},
					InstallCommand: mlxCmd, Note: l10n.TR("core.engine_catalog.note.python_venv_register"),
				}},
			},
		),
		fam("omlx", "oMLX", "core.engine_catalog.description.omlx", "directory", "https://github.com/jundot/omlx", "https://github.com/jundot/omlx/releases",
			EngineRelease{
				ID: "omlx-0.8.5", Version: "0.8.5", Revision: "0.8.5", Distribution: "GitHub", Channel: ReleaseStable, Recommended: true, ReleaseURL: "https://github.com/jundot/omlx/releases/tag/v0.8.5",
				Builds: []EnginePlatformBuild{{
					ID: "engine-omlx-macos-arm64", Platform: "darwin/arm64", Variant: "Python venv", AcquireMode: EngineAcquireManagedVenv,
					Artifacts: []EngineArtifact{art("engine-omlx", "engine", "oMLX", "0.8.5")}, ManagedSpec: &EngineManagedVenvSpec{Python: "3.12", WheelURLs: []string{omlxEntry.URL}},
					InstallCommand: "uv venv ~/.venvs/omlx --python 3.12 && uv pip install --python ~/.venvs/omlx/bin/python " + omlxEntry.URL, Note: l10n.TR("core.engine_catalog.note.python_venv_register"),
				}},
			},
		),
		fam("vllm", "vLLM", "core.engine_catalog.description.vllm", "directory", "https://github.com/vllm-project/vllm", "https://github.com/vllm-project/vllm/releases",
			EngineRelease{
				ID: "vllm-0.31.0", Version: "0.31.0", Revision: "0.31.0", Distribution: "GitHub", Channel: ReleaseStable, Recommended: true, ReleaseURL: vllmTag,
				Builds: []EnginePlatformBuild{
					{
						ID: "engine-vllm-macos-arm64", Platform: "darwin/arm64", Variant: "CPU + vllm-metal", AcquireMode: EngineAcquireManagedVenv,
						Artifacts:      []EngineArtifact{art("engine-vllm", "engine", "vLLM (CPU)", "v0.31.0"), art("engine-vllm-metal", "plugin", "vllm-metal", "0.31.0")},
						ManagedSpec:    &EngineManagedVenvSpec{Python: "3.12", WheelURLs: []string{entryByID["engine-vllm"].URL, entryByID["engine-vllm-metal"].URL}},
						InstallCommand: "uv venv ~/.venvs/vllm --python 3.12 && uv pip install --python ~/.venvs/vllm/bin/python vllm-0.31.0+cpu-cp312-cp312-macosx_11_0_arm64.whl vllm_metal-0.31.0-cp312-cp312-macosx_15_0_arm64.whl",
						Note:           l10n.TR("core.engine_catalog.note.python_venv_register"),
					},
					{ID: "engine-vllm-linux-x64", Platform: "linux/amd64", Variant: "CUDA", AcquireMode: EngineAcquireManagedVenv, Artifacts: vllmRelArt, ManagedSpec: &EngineManagedVenvSpec{Python: "3.12", Packages: []string{"vllm==0.31.0"}}, InstallCommand: vllmLinuxCmd},
					{ID: "engine-vllm-linux-arm64", Platform: "linux/arm64", Variant: "CUDA / CPU", AcquireMode: EngineAcquireExternalPage, Artifacts: vllmRelArt, InstallCommand: vllmLinuxCmd},
				},
			},
		),
		fam("ninfer", "NInfer", "core.engine_catalog.description.ninfer", "ninfer", "https://github.com/kvmem/kvmem", "https://github.com/kvmem/kvmem/releases",
			EngineRelease{
				ID: "ninfer-0.19.ninfer1", Version: "0.19.ninfer1", Revision: "v0.19.1", Distribution: "KVMem", Channel: ReleaseStable, Recommended: true,
				ReleaseURL: "https://github.com/kvmem/kvmem/releases/tag/v0.19.1", Builds: ninferBuilds,
			},
		),
	)
}

// --- Model Catalog Loading & Evaluation ---

func SetLiveModelCatalogSnapshot(snap *inferyard.ModelCatalogSnapshot) {
	liveCatalogMu.Lock()
	liveCatalogSnapshot = cloneValPtr(snap)
	liveCatalogGen.Add(1)
	liveCatalogMu.Unlock()
}

func LiveModelCatalogSnapshot() *inferyard.ModelCatalogSnapshot {
	liveCatalogMu.RLock()
	defer liveCatalogMu.RUnlock()
	return cloneValPtr(liveCatalogSnapshot)
}

func loadBestCatalogCached() (*catalog.RawCatalog, map[string][]catalog.RawEvidence, string) {
	bundledBundleFileOnce.Do(func() { bundledBundleFilePath = catalog.FindBundledBundleFile() })
	key := catalog.CachedBundleFingerprint() + "|" + bundledBundleFilePath
	cachedCatalogMu.RLock()
	if cachedCatalogRaw != nil && cachedCatalogKey == key {
		doc, ev, src := cachedCatalogRaw, cachedEvidenceRaw, cachedCatalogSource
		cachedCatalogMu.RUnlock()
		return doc, ev, src
	}
	cachedCatalogMu.RUnlock()
	doc, ev, src, err := catalog.LoadBestCatalog()
	if err != nil || doc == nil {
		return nil, nil, ""
	}
	cachedCatalogMu.Lock()
	cachedCatalogKey, cachedCatalogRaw, cachedEvidenceRaw, cachedCatalogSource = key, doc, ev, src
	cachedCatalogMu.Unlock()
	return doc, ev, src
}

func BundledCatalogData() (*catalog.RawCatalog, map[string][]catalog.RawEvidence) {
	doc, ev, _ := loadBestCatalogCached()
	return doc, ev
}

func CatalogCacheFingerprint() string { return catalog.CachedBundleFingerprint() }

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
	note, rev := "", ""
	if v.Note != nil {
		note = v.Note.ForLocale(locale)
	}
	for _, marker := range []string{"/blob/", "/tree/"} {
		if idx := strings.Index(v.URL, marker); idx >= 0 {
			rev, _, _ = strings.Cut(v.URL[idx+len(marker):], "/")
			break
		}
	}
	family, homepage := v.Engine, v.HomepageURL
	if v.Format == "strata_pack" {
		family, homepage = "polystrata", cmp.Or(homepage, "https://github.com/simplexai-labs/PolyStrata")
	}
	return CatalogEntry{
		ID: v.ID, Kind: CatalogModel, Format: v.Format, Title: v.Title.ForLocale(locale), Family: family, Publisher: v.Publisher,
		Architecture: fam.Architecture, Parameters: fam.Params, Quantization: v.Quantization, RecommendedContext: v.RecommendedContext,
		MinRAMBytes: v.Fit.MemUsedBytes, Bytes: v.DownloadBytes, HomepageURL: homepage, Summary: v.Summary.ForLocale(locale),
		URL: v.URL, MirrorLabel: v.MirrorLabel, MirrorURL: v.MirrorURL, SHA256: v.SHA256, Revision: rev, Platform: v.Platform,
		PolystrataFamily: v.PolystrataFamily, PolystrataModel: v.PolystrataModel, Note: note,
	}
}

func unifiedModelCatalogEntries() []CatalogEntry {
	locale := l10n.CurrentLocale()
	if snap := LiveModelCatalogSnapshot(); snap != nil && len(snap.Families) > 0 {
		var out []CatalogEntry
		for _, fam := range snap.Families {
			for _, v := range fam.Variants {
				if v.URL != "" || v.MirrorURL != "" || v.Format == "strata_pack" {
					out = append(out, CatalogEntryFromVariant(fam, v, locale))
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	repo, _ := BundledCatalogData()
	if repo == nil {
		return nil
	}
	var out []CatalogEntry
	for _, fam := range repo.Models {
		for _, art := range fam.Artifacts {
			urlStr, mirrorLabel, mirrorURL, homepage := catalog.ArtifactURLs(art)
			if urlStr == "" && mirrorURL == "" && art.Format != "strata_pack" {
				continue
			}
			var prof catalog.RawProfile
			if len(art.Profiles) > 0 {
				prof = art.Profiles[0]
			}
			note, psFam, psModel, rev := "", "", "", ""
			if art.Note != nil {
				note = art.Note.ForLocale(locale)
			}
			if art.Sources.Polystrata != nil {
				psFam, psModel = art.Sources.Polystrata.Family, art.Sources.Polystrata.Size
			}
			if art.Sources.HF != nil {
				rev = art.Sources.HF.Revision
			}
			family := prof.Engine
			if art.Format == "strata_pack" {
				family, homepage = "polystrata", cmp.Or(homepage, "https://github.com/simplexai-labs/PolyStrata")
			}
			out = append(out, CatalogEntry{
				ID: art.ID, Kind: CatalogModel, Format: art.Format, Title: art.Title.ForLocale(locale), Family: family, Publisher: art.Publisher,
				Architecture: fam.Architecture, Parameters: fam.Params, Quantization: art.Quantization,
				RecommendedContext: prof.EffectiveRecommendedContext(), MinRAMBytes: prof.MinRAMBytes, Bytes: art.DownloadBytes,
				HomepageURL: homepage, Summary: art.Summary.ForLocale(locale), URL: urlStr, MirrorLabel: mirrorLabel, MirrorURL: mirrorURL,
				SHA256: art.SHA256, Revision: rev, Platform: art.Platform, PolystrataFamily: psFam, PolystrataModel: psModel, Note: note,
			})
		}
	}
	return out
}

func decodeHardwareJSONObject(raw json.RawMessage) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if dec.Decode(&doc) != nil || doc == nil {
		return nil, false
	}
	var trailing any
	return doc, dec.Decode(&trailing) == io.EOF
}

func EvaluateBundledModelCatalog(hardwareJSON json.RawMessage) (inferyard.ModelCatalogSnapshot, bool) {
	doc, ok := decodeHardwareJSONObject(hardwareJSON)
	repo, evMap, src := loadBestCatalogCached()
	if !ok || repo == nil {
		return inferyard.ModelCatalogSnapshot{}, false
	}
	return catalog.RecommendCatalog(repo, evMap, catalog.ExtractHardwareProfileFromMap(doc), catalog.RecommendOptions{SourceKind: src}), true
}

func (s *Service) ModelCatalogForHardware(ctx context.Context, hardwareJSON json.RawMessage) (inferyard.ModelCatalogSnapshot, *ApiError) {
	if ctx != nil && ctx.Err() != nil {
		return inferyard.ModelCatalogSnapshot{}, Err("cancelled")
	}
	repo, evMap, src := loadBestCatalogCached()
	if repo == nil {
		return inferyard.ModelCatalogSnapshot{}, Err("internal_error")
	}
	if trimmed := bytes.TrimSpace(hardwareJSON); len(trimmed) > 0 {
		doc, ok := decodeHardwareJSONObject(trimmed)
		if !ok {
			return inferyard.ModelCatalogSnapshot{}, Err("invalid_request")
		}
		return catalog.RecommendCatalog(repo, evMap, catalog.ExtractHardwareProfileFromMap(doc), catalog.RecommendOptions{SourceKind: src}), nil
	}
	diskPath := ""
	if s != nil {
		diskPath = str(s.modelsRoot(s.userSettings()))
	}
	snap := catalog.RecommendCatalog(repo, evMap, catalog.DetectLocalHardware(diskPath), catalog.RecommendOptions{SourceKind: src})
	SetLiveModelCatalogSnapshot(&snap)
	return snap, nil
}

func BuildFallbackModelCatalogSnapshotFromDevice(rawDeviceJSON json.RawMessage) inferyard.ModelCatalogSnapshot {
	repo, evMap := BundledCatalogData()
	return catalog.RecommendCatalog(repo, evMap, catalog.ExtractHardwareProfile(rawDeviceJSON), catalog.RecommendOptions{SourceKind: "bundled"})
}

// --- Model Engine Recommendation & Evidence ---

func CatalogVariantEngineFamily(v inferyard.ModelCatalogVariant) string {
	return pickStr(v.PolystrataFamily != "" || v.Engine == "strata-poly", inferyard.PolystrataFamily, v.Engine)
}

func CatalogVariantModel(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant) ModelAsset {
	model := ModelAsset{Name: strings.Join([]string{v.ID, v.Title.En, v.Quantization}, " "), Format: v.Format, Architecture: strings.ToLower(fam.Architecture), Available: true}
	switch {
	case v.Format == "strata_pack" || v.PolystrataFamily != "" || v.Engine == "strata-poly":
		model.Format, model.PackFamily = "strata_pack", CatalogVariantEngineFamily(v)
	case v.Format == "directory":
		model.QuantFormat = v.DirectoryQuant()
	case v.Format == "gguf":
		model.Architecture = cmp.Or(map[string]string{
			"gemma4-moe": "gemma4", "qwen3.5-moe": "qwen35moe", "qwen3.6-moe": "qwen35moe",
			"qwen4-moe": "qwen4exp", "lfm2-moe": "lfm2moe", "lfm2.5-moe": "lfm2moe", "flint-moe": "flint",
		}[model.Architecture], model.Architecture)
	}
	return model
}

func RankedModelEngines(model ModelAsset, engines []EngineAsset, evidence ModelEvidenceSummary) []EngineAsset {
	if !model.Available {
		return nil
	}
	groups := map[string][]EngineAsset{}
	var families []string
	for _, eng := range engines {
		if !CompatibleStandaloneEngine(model, eng) {
			continue
		}
		eng.Family = cmp.Or(eng.Family, "llama-cpp")
		if len(groups[eng.Family]) == 0 {
			families = append(families, eng.Family)
		}
		groups[eng.Family] = append(groups[eng.Family], eng)
	}
	if len(families) == 0 {
		return nil
	}
	for _, group := range groups {
		slices.SortStableFunc(group, func(a, b EngineAsset) int {
			if a.Family == "llama-cpp" {
				if pa, pb := EngineVariantLabel(a) != "", EngineVariantLabel(b) != ""; pa != pb {
					return pick(pa, 1, -1)
				}
			}
			return CompareEnginePreference(a, b, "", "")
		})
	}
	if len(families) == 1 {
		return groups[families[0]]
	}
	preferred := ""
	if model.SourceURL != "" {
		if entry, ok := CatalogEntryByURL(model.SourceURL); ok && entry.Kind == CatalogModel && entry.Format == model.Format {
			preferred = entry.Family
		} else if model.Format == "directory" {
			repo, _, _ := strings.Cut(strings.TrimRight(model.SourceURL, "/"), "/tree/")
			if i := slices.IndexFunc(Catalog(), func(e CatalogEntry) bool {
				return e.Kind == CatalogModel && e.Format == "directory" && (strings.HasPrefix(e.URL, repo+"/tree/") || strings.HasPrefix(e.MirrorURL, repo+"/tree/"))
			}); i >= 0 {
				preferred = Catalog()[i].Family
			}
		}
	}
	candidates := make([]catalog.Candidate, 0, len(families))
	for _, fam := range families {
		pri := 1
		if (model.Format == "gguf" && fam == "llama-cpp") || (model.Format == "strata_pack" && fam == inferyard.PolystrataFamily) ||
			(model.Format == "directory" && ((model.QuantFormat == "mlx" && fam == "mlx-lm") || (model.QuantFormat != "mlx" && fam == "omlx"))) {
			pri = 0
		} else if model.Format == "directory" && fam == "vllm" {
			pri = 2
		}
		candidates = append(candidates, catalog.Candidate{QualityRank: pick(fam == preferred, 1, -pri), Evidence: evidence.RecommendationRecord(groups[fam][0]).Measurement})
	}
	var out []EngineAsset
	for _, i := range catalog.RankCandidates(candidates, "all") {
		out = append(out, groups[families[i]]...)
	}
	return out
}

type EngineSpeedRecord struct {
	Measurement     *catalog.RawEvidence `json:"-"`
	binaryPath      string
	Engine          string   `json:"engine"`
	TokensPerSecond float64  `json:"tokens_per_second"`
	TTFTMs          *float64 `json:"ttft_ms,omitempty"`
	ReportRef       string   `json:"report_ref"`
	Exclusivity     string   `json:"exclusivity,omitempty"`
	CreatedAt       string   `json:"created_at,omitempty"`
}

type ModelEvidenceSummary struct {
	samples       []EngineSpeedRecord
	targetContext int64
	Model         string              `json:"model"`
	Best          *EngineSpeedRecord  `json:"best,omitempty"`
	ByEngine      []EngineSpeedRecord `json:"by_engine,omitempty"`
}

func (ev ModelEvidenceSummary) AtContext(context int64) ModelEvidenceSummary {
	ev.targetContext = context
	return ev
}

func (ev ModelEvidenceSummary) RecommendationRecord(engine EngineAsset) EngineSpeedRecord {
	family := NormalizeEvidenceEngineKey(engine.Family)
	var chosen EngineSpeedRecord
	consider := func(r EngineSpeedRecord) {
		m := r.Measurement
		if !validReportSpeed(&r.TokensPerSecond) || NormalizeEvidenceEngineKey(r.Engine) != family || !m.UsableForRecommendation() ||
			(r.binaryPath != "" && engine.Path != "" && filepath.Clean(engine.Path) != filepath.Clean(r.binaryPath)) ||
			(NormalizeComputeBackend(engine.Backend) != "" && len(m.Backends) > 0 && m.Backends[0] != NormalizeComputeBackend(engine.Backend)) ||
			(m.ContextSize == nil && ev.targetContext >= catalog.LongContext) ||
			(m.ContextSize != nil && ev.targetContext > 0 && *m.ContextSize != ev.targetContext) {
			return
		}
		rCore, cCore := m.Suite == "zh-core", chosen.Measurement != nil && chosen.Measurement.Suite == "zh-core"
		if chosen.Engine == "" || (rCore && !cCore) || (rCore == cCore && r.CreatedAt > chosen.CreatedAt) {
			chosen = r
		}
	}
	if len(ev.samples) > 0 {
		for _, r := range ev.samples {
			consider(r)
		}
	} else {
		if ev.Best != nil {
			consider(*ev.Best)
		}
		for _, r := range ev.ByEngine {
			consider(r)
		}
	}
	if m := chosen.Measurement; m != nil && validReportSpeed(m.SpeedTPS) {
		chosen.TokensPerSecond = *m.SpeedTPS
	}
	return chosen
}

func (e ModelEvidenceSummary) RecommendationFingerprint() uint64 {
	h := fnv.New64a()
	wStr := func(s string) { _, _ = h.Write([]byte(s)); _, _ = h.Write([]byte{0}) }
	wU64 := func(v uint64) { var b [8]byte; binary.LittleEndian.PutUint64(b[:], v); _, _ = h.Write(b[:]) }
	wStr(e.Model)
	wU64(uint64(e.targetContext))
	for _, list := range [][]EngineSpeedRecord{e.samples, e.ByEngine} {
		wU64(uint64(len(list)))
		for _, r := range list {
			wStr(r.Engine)
			wStr(r.binaryPath)
			wStr(r.ReportRef)
			wStr(r.Exclusivity)
			wStr(r.CreatedAt)
			wU64(math.Float64bits(r.TokensPerSecond))
			if m := r.Measurement; m != nil {
				wStr(m.Suite)
				wStr(m.MeasuredAt)
				for _, b := range m.Backends {
					wStr(b)
				}
				if m.ContextSize != nil {
					wU64(uint64(*m.ContextSize))
				}
				for _, fp := range []*float64{m.SpeedTPS, m.PassRate} {
					if fp != nil {
						wU64(math.Float64bits(*fp))
					}
				}
			}
		}
	}
	return h.Sum64()
}

func NormalizeModelEvidenceKey(model string) string {
	s := strings.TrimSpace(model)
	if filepath.IsAbs(s) || strings.HasPrefix(s, "~/") {
		s = filepath.Base(s)
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.ToLower(s), ".gguf"))
}

var evidenceEngineRules = []struct {
	key, display                 string
	tokens, binaryOnly, textOnly []string
}{
	{"polystrata", "PolyStrata", []string{"polystrata", "strata-poly"}, nil, nil},
	{"strata", "Strata", []string{"strata-q4-lite", "strata-v"}, []string{"/strata/"}, nil},
	{"ninfer", "NInfer", []string{"ninfer"}, nil, nil},
	{"kvmem", "KVMem", []string{"kvmem"}, nil, nil},
	{"llama.cpp", "llama.cpp", []string{"llama-server", "llama.cpp", "llama-cpp"}, nil, []string{"llama_cpp", "prism_llama_server_v1", "llama_cpp_b11146_v1", "llama"}},
	{"omlx", "oMLX", []string{"omlx"}, nil, nil},
	{"mlx-lm", "mlx-lm", []string{"mlx_lm", "mlx-lm"}, nil, []string{"mlx"}},
	{"vllm", "vLLM", []string{"vllm"}, nil, nil},
	{"ollama", "Ollama", []string{"ollama"}, nil, nil},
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
	lower := strings.ToLower(s)
	if s == "" || lower == "local_openai_v1" {
		return "", ""
	}
	if k, d, ok := matchEvidenceEngine(lower, false); ok {
		return k, d
	}
	return lower, s
}

func NormalizeEvidenceEngineKey(raw string) string { k, _ := normalizeEvidenceEngine(raw); return k }

func engineFromReportProfile(eng ReportEngine) (string, string) {
	if eng.Family != nil && strings.TrimSpace(*eng.Family) != "" {
		if k, d := normalizeEvidenceEngine(*eng.Family); k != "" {
			return k, d
		}
	}
	if eng.BinaryPath != nil && strings.TrimSpace(*eng.BinaryPath) != "" {
		trimmed := strings.TrimSpace(*eng.BinaryPath)
		if k, d, ok := matchEvidenceEngine(strings.ToLower(trimmed), true); ok {
			return k, d
		}
		if base := filepath.Base(strings.ReplaceAll(trimmed, "\\", "/")); base != "" && base != "." && base != "/" {
			return strings.ToLower(base), base
		}
	}
	return normalizeEvidenceEngine(eng.Adapter)
}

func ReportEngineDisplay(eng ReportEngine) string { _, d := engineFromReportProfile(eng); return d }
func validReportSpeed(speed *float64) bool {
	return speed != nil && *speed > 0 && !math.IsInf(*speed, 0)
}

func readRunInputsConfig(path string) cachedRunInputs {
	var inputs cachedRunInputs
	raw, err := os.ReadFile(path)
	if err != nil {
		return inputs
	}
	if cfg := payload(raw, "config"); cfg != nil {
		inputs.engineFamily = strings.TrimSpace(str(text(obj(cfg["engine"])["family"])))
		inputs.reasoningMode = strings.TrimSpace(str(text(obj(cfg["generation"])["reasoning_mode"])))
		if ctx := integer(obj(cfg["conditions"])["context_size"]); ctx != nil && *ctx > 0 {
			inputs.contextSize = *ctx
		}
		model := obj(cfg["model"])
		inputs.modelPath = cmp.Or(strings.TrimSpace(str(text(model["local_path"]))), strings.TrimSpace(str(text(model["display_name"]))))
		return inputs
	}
	var doc struct {
		ModelPath string                      `json:"model_path"`
		Model     struct{ Path, Name string } `json:"model"`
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
	if len(summaries) == 0 {
		return map[string]ModelEvidenceSummary{}
	}
	runAliases, regAliases := map[string][]string{}, map[string][]string{}
	addRun := func(r RunSummary) {
		if r.RunId == "" {
			return
		}
		for _, raw := range []string{str(r.ModelName), str(r.ModelPath)} {
			if k := NormalizeModelEvidenceKey(raw); k != "" {
				runAliases[r.RunId] = append(runAliases[r.RunId], k)
			}
		}
	}
	for _, b := range history.Batches {
		for _, r := range b.Runs {
			addRun(r)
		}
	}
	for _, r := range history.StandaloneRuns {
		addRun(r)
	}
	for _, e := range reg.models {
		var group []string
		for _, raw := range []string{e.model.Name, e.displayName, filepath.Base(e.path), filepath.Base(e.rawPath)} {
			if k := NormalizeModelEvidenceKey(raw); k != "" && !slices.Contains(group, k) {
				group = append(group, k)
			}
		}
		if len(group) >= 2 {
			for _, k := range group {
				regAliases[k] = append(regAliases[k], group...)
			}
		}
	}
	exclStore := s.loadExclusivityStore()
	type bucket struct {
		samples     []EngineSpeedRecord
		displayName string
		byEngine    map[string]EngineSpeedRecord
	}
	buckets := map[string]*bucket{}
	for _, summary := range summaries {
		if summary.Unreadable || summary.ReportId == "" {
			continue
		}
		meta, err := s.reportMeta(summary.ReportId)
		if err != nil {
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
			ev := &catalog.RawEvidence{
				Engine: key, Backends: []string{NormalizeComputeBackend(run.Profile.Engine.Backend)},
				Suite: cmp.Or(suite, run.Facets.BundleLabel), BundleVersion: ver, ReasoningMode: inputs.reasoningMode,
				ContextSize: run.ContextSize, HardwareLabel: str(run.Profile.Machine.CPU),
				SpeedTPS: tp.OutputTokensPerSecond, SpeedMetric: ptr("output_tps"),
				OutputTPS: tp.OutputTokensPerSecond, DecodeTPS: tp.DecodeTokensPerSecond, SourceRunID: run.Source.RunID,
			}
			if validReportSpeed(ev.DecodeTPS) {
				ev.SpeedTPS, ev.SpeedMetric = ev.DecodeTPS, ptr("decode_tps")
			}
			if ev.ContextSize == nil && inputs.contextSize > 0 {
				ev.ContextSize = ptr(inputs.contextSize)
			}
			if q := run.Dashboard.Quality; q.Numerator != nil && q.Denominator != nil {
				ev.Passed, ev.Total = ptr(int(*q.Numerator)), ptr(int(*q.Denominator))
				if *q.Denominator > 0 {
					ev.PassRate = ptr(float64(*q.Numerator) / float64(*q.Denominator))
				}
			}
			for _, c := range run.Dashboard.Categories {
				if c.ID == "coding" && c.Rate.Numerator != nil && c.Rate.Denominator != nil {
					ev.CodingPassed, ev.CodingTotal = ptr(int(*c.Rate.Numerator)), ptr(int(*c.Rate.Denominator))
				}
			}
			if n := run.Dashboard.SampledPeakRSSBytes; n != nil {
				ev.PeakMemBytes = ptr(int64(*n))
			}
			speed := pick(validReportSpeed(ev.OutputTPS), ev.OutputTPS, ev.SpeedTPS)
			excl := ExclusivityUnknown
			if st, ok := exclStore.Runs[run.Source.RunID]; run.Source.RunID != "" && ok && validExclusivityStatus(st) {
				excl = st
			} else if st, ok := exclStore.Reports[summary.ReportId]; ok && validExclusivityStatus(st) {
				excl = st
			}
			rec := EngineSpeedRecord{Engine: display, TokensPerSecond: *speed, ReportRef: summary.ReportId, binaryPath: str(run.Profile.Engine.BinaryPath), Measurement: ev, Exclusivity: excl, CreatedAt: str(summary.ModifiedAt)}
			var modelKeys []string
			addKey := func(k string) { modelKeys = appendUniqueStr(modelKeys, k) }
			addKey(NormalizeModelEvidenceKey(run.Model))
			for _, k := range runAliases[run.Source.RunID] {
				addKey(k)
			}
			if inputs.modelPath != "" {
				addKey(NormalizeModelEvidenceKey(filepath.Base(inputs.modelPath)))
				addKey(NormalizeModelEvidenceKey(inputs.modelPath))
			}
			for i := 0; i < len(modelKeys); i++ {
				for _, alias := range regAliases[modelKeys[i]] {
					addKey(alias)
				}
			}
			for _, mk := range modelKeys {
				b, ok := buckets[mk]
				if !ok {
					b = &bucket{displayName: strings.TrimSpace(run.Model), byEngine: map[string]EngineSpeedRecord{}}
					buckets[mk] = b
				}
				b.samples = append(b.samples, rec)
				if prev, exists := b.byEngine[key]; !exists || rec.TokensPerSecond > prev.TokensPerSecond || (rec.TokensPerSecond == prev.TokensPerSecond && rec.CreatedAt > prev.CreatedAt) {
					b.byEngine[key] = rec
				}
			}
		}
	}
	out := make(map[string]ModelEvidenceSummary, len(buckets))
	for mk, b := range buckets {
		if len(b.byEngine) == 0 {
			continue
		}
		records := slices.Collect(maps.Values(b.byEngine))
		sort.SliceStable(records, func(i, j int) bool {
			return pick(records[i].TokensPerSecond != records[j].TokensPerSecond, records[i].TokensPerSecond > records[j].TokensPerSecond, records[i].Engine < records[j].Engine)
		})
		best := records[0]
		out[mk] = ModelEvidenceSummary{samples: b.samples, Model: b.displayName, Best: &best, ByEngine: records}
	}
	return out
}

func (s *Service) BestSpeedFor(model, engine string) (*EngineSpeedRecord, bool) {
	mk := NormalizeModelEvidenceKey(model)
	summary, ok := s.ModelBenchmarkEvidence()[mk]
	if mk == "" || !ok || summary.Best == nil {
		return nil, false
	}
	ek, _ := normalizeEvidenceEngine(engine)
	if ek == "" {
		best := *summary.Best
		return &best, true
	}
	if i := slices.IndexFunc(summary.ByEngine, func(r EngineSpeedRecord) bool { k, _ := normalizeEvidenceEngine(r.Engine); return k == ek }); i >= 0 {
		cp := summary.ByEngine[i]
		return &cp, true
	}
	return nil, false
}
