package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"inferyard/internal/catalog"
	"inferyard/internal/engine"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"maps"
	"math"
	"os"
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
		ID, Format, Title, Family, Publisher, ModelTitle, ModelPublisher, BaseModel, Architecture, Parameters, Quantization, HomepageURL, Summary, URL, MirrorLabel, MirrorURL, SHA256, Profile, RuntimeURL, RuntimeSHA256, Revision, Platform, PolystrataFamily, PolystrataModel, Reason, Note string
		Kind                                                                                                                                                                                                                                                                                    CatalogKind
		RecommendedContext, MinRAMBytes, Bytes, RuntimeBytes                                                                                                                                                                                                                                    int64
		MaxContext                                                                                                                                                                                                                                                                              int64
		Capabilities                                                                                                                                                                                                                                                                            []string
		RuntimeArchives                                                                                                                                                                                                                                                                         []CatalogRuntimeArchive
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
)

var (
	liveCatalogGen                                           atomic.Uint64
	liveCatalogMu, cachedCatalogMu                           sync.RWMutex
	liveCatalogSnapshot                                      *inferyard.ModelCatalogSnapshot
	cachedCatalogKey, cachedCatalogSource, bundledBundlePath string
	cachedCatalogRaw                                         *catalog.RawCatalog
	cachedEvidenceRaw                                        map[string][]catalog.RawEvidence
	bundledBundleFileOnce                                    sync.Once
	evidenceEngineRules                                      = []struct {
		key, display                 string
		tokens, binaryOnly, textOnly []string
	}{
		{"polystrata", "PolyStrata", []string{"polystrata", "strata-poly"}, nil, nil}, {"strata", "Strata", []string{"strata-q4-lite", "strata-v"}, []string{"/strata/"}, nil},
		{"ninfer", "NInfer", []string{"ninfer"}, nil, nil}, {"kvmem", "KVMem", []string{"kvmem"}, nil, nil},
		{"llama.cpp", "llama.cpp", []string{"llama-server", "llama.cpp", "llama-cpp"}, nil, []string{"llama_cpp", "prism_llama_server_v1", "llama_cpp_b11146_v1", "llama"}},
		{"splash", "Splash", []string{"splash"}, nil, nil},
		{"omlx", "oMLX", []string{"omlx"}, nil, nil}, {"mlx-lm", "mlx-lm", []string{"mlx_lm", "mlx-lm"}, nil, []string{"mlx"}},
		{"vllm", "vLLM", []string{"vllm"}, nil, nil}, {"ollama", "Ollama", []string{"ollama"}, nil, nil},
	}
	catalogLabelKeys = map[string]string{
		"ch:stable": "core.engine_catalog.channel.stable", "ch:latest": "core.engine_catalog.channel.latest", "ch:prerelease": "core.engine_catalog.channel.prerelease", "ch:snapshot": "core.engine_catalog.channel.snapshot", "d:ggml-org": "core.engine_catalog.distribution.ggml_org", "d:prismml": "core.engine_catalog.distribution.prismml",
		"a:direct_download": "core.engine_catalog.acquire.direct", "a:managed_setup": "core.engine_catalog.acquire.managed_setup", "a:managed_venv": "core.engine_catalog.acquire.managed_venv", "a:manual_archive": "core.engine_catalog.acquire.manual_archive", "a:external_page": "core.engine_catalog.acquire.external_page", "f:directory": "core.engine_catalog.model_format.directory", "f:gguf_mlx": "core.engine_catalog.model_format.gguf_mlx", "f:strata_pack": "core.engine_catalog.model_format.polystrata_pack", "f:strata_pack_official": "core.engine_catalog.model_format.strata_pack", "f:strata": "core.engine_catalog.model_format.strata", "f:ninfer": "core.engine_catalog.model_format.ninfer",
	}
)

func (p StaticEngineProvider) FamilyID() string             { return p.Family.ID }
func (p StaticEngineProvider) Catalog() EngineFamilyCatalog { return clone(p.Family) }
func CatalogGeneration() uint64                             { return liveCatalogGen.Load() }
func CurrentPlatform() string                               { return runtime.GOOS + "/" + runtime.GOARCH }
func Catalog() []CatalogEntry                               { return append(catalogEngineEntries(), unifiedModelCatalogEntries()...) }
func CatalogCacheFingerprint() string                       { return cachedCatalogBundleFingerprint() }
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
func (e CatalogEntry) HasCapability(cap string) bool { return slices.Contains(e.Capabilities, cap) }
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
	if v.PolystrataFamily != "" {
		return inferyard.PolystrataFamily
	}
	return engine.CanonicalID(v.Engine)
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
		if !isEngineArchive(lower) || !validEngineSource(e.URL) {
			return false
		}
		if strings.Contains(lower, "/llama.cpp/releases/") {
			return true
		}
		if fam := engine.CanonicalID(e.Family); fam != "" {
			if spec, ok := engine.UpdateSpecOf(fam); ok && spec.Strategy == engine.UpdateStrategyDirectBinary {
				for _, repo := range spec.GitHubRepos {
					if repo != "" && strings.Contains(lower, "/"+strings.ToLower(repo)+"/releases/") {
						return true
					}
				}
			}
		}
		for _, id := range engine.IDsByStrategy(engine.UpdateStrategyDirectBinary) {
			if spec, ok := engine.UpdateSpecOf(id); ok {
				for _, repo := range spec.GitHubRepos {
					if repo != "" && strings.Contains(lower, "/"+strings.ToLower(repo)+"/releases/") {
						return true
					}
				}
			}
		}
		return false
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
	cat, tr := enginecatalog.Active(), l10n.TR
	linuxCUDANote, winCUDANote, linuxManual, manualReg, cudaPrep, pyVenv, ninferNote := tr("core.catalog.engine.linux_cuda.note"), tr("core.catalog.engine.win_cuda.note"), tr("core.catalog.reason.linux_manual_engine"), tr("core.catalog.reason.manual_engine_register"), tr("core.catalog.reason.cuda_runtime_prepare"), tr("core.catalog.reason.python_wheel_venv"), tr("core.catalog.engine.ninfer_win_cuda.note")
	ce := func(id, title, fam, u string, bytes int64, sha, rev, plat, reason string) CatalogEntry {
		return CatalogEntry{ID: id, Kind: CatalogEngine, Title: title, Family: fam, URL: u, Bytes: bytes, SHA256: sha, Revision: rev, Platform: plat, Reason: reason}
	}
	var entries []CatalogEntry
	if fam, ok := cat.Family("llama-cpp"); ok {
		for _, rel := range fam.Releases {
			for _, b := range rel.Builds {
				art, hasArt := b.PrimaryArtifact()
				if !hasArt {
					continue
				}
				reason := ""
				if b.AcquireMode == "manual_archive" {
					reason = pickStr(b.Platform == "linux/arm64", linuxManual, manualReg)
				}
				e := ce(b.ID, cmp.Or(b.Title, "llama-server"), fam.ID, art.URL, art.Bytes, art.SHA256, rel.Revision, b.Platform, reason)
				e.Profile = b.Profile
				rts := cat.RuntimesForBuild(b)
				if len(rts) == 1 && b.Platform == "windows/amd64" {
					e.RuntimeURL, e.RuntimeBytes, e.RuntimeSHA256, e.Note = rts[0].URL, rts[0].Bytes, rts[0].SHA256, winCUDANote
				} else if len(rts) > 0 {
					for _, rt := range rts {
						e.RuntimeArchives = append(e.RuntimeArchives, CatalogRuntimeArchive{URL: rt.URL, SHA256: rt.SHA256, Bytes: rt.Bytes})
					}
					e.Note = linuxCUDANote
				}
				entries = append(entries, e)
			}
		}
	}
	for _, rtRef := range []struct{ key, titleKey string }{
		{"windows-cuda-12.4-cudart", "core.catalog.runtime.win_cuda.title"},
		{"linux-cuda-12.8-cudart", "core.catalog.runtime.linux_cuda_cudart.title"},
		{"linux-cuda-12.8-cublas", "core.catalog.runtime.linux_cuda_cublas.title"},
	} {
		if rt, ok := cat.Runtime(rtRef.key); ok {
			entries = append(entries, ce(rt.ID, tr(rtRef.titleKey), rt.Family, rt.URL, rt.Bytes, rt.SHA256, rt.Version, rt.Platform, cudaPrep))
		}
	}
	for _, famID := range engine.IDsByStrategy(engine.UpdateStrategyManagedVenv) {
		if _, rel, ok := cat.Track(famID); ok {
			if b, found := rel.FindBuild("darwin/arm64", ""); found {
				for _, a := range b.Artifacts {
					title := strings.TrimSpace(cmp.Or(a.Label, a.ID) + " " + cmp.Or(a.Version, rel.Version))
					entries = append(entries, ce(a.ID, title, famID, a.URL, a.Bytes, a.SHA256, cmp.Or(a.Version, rel.Version), a.Platform, pyVenv))
				}
			}
		}
	}
	if _, psRel, ok := cat.Track("polystrata"); ok && psRel.Source != nil {
		s := psRel.Source
		entries = append(entries, ce(s.ID, cmp.Or(s.Label, "PolyStrata "+psRel.Version), "polystrata", s.URL, s.Bytes, s.SHA256, psRel.Version, s.Platform, tr("core.catalog.reason.polystrata_managed")))
	}
	if _, nRel, ok := cat.Track("ninfer"); ok {
		for _, b := range nRel.Builds {
			if art, hasArt := b.PrimaryArtifact(); hasArt {
				e := ce(b.ID, cmp.Or(b.Title, "NInfer "+nRel.Version), "ninfer", art.URL, art.Bytes, art.SHA256, nRel.Version, b.Platform, "")
				e.Note = ninferNote
				entries = append(entries, e)
			}
		}
	}
	if _, spRel, ok := cat.Track("splash"); ok {
		splashNote := tr("core.catalog.engine.splash_macos.note")
		splashReason := ""
		if _, detail := HostEngineHardwareIncompatReason("splash"); detail != "" {
			splashReason = l10n.TRf("core.catalog.reason.splash_hw_unsupported", "requirement", detail)
		}
		for _, b := range spRel.Builds {
			if art, hasArt := b.PrimaryArtifact(); hasArt {
				e := ce(b.ID, cmp.Or(b.Title, "Splash "+spRel.Version), "splash", art.URL, art.Bytes, art.SHA256, spRel.Version, b.Platform, splashReason)
				e.Note = splashNote
				entries = append(entries, e)
			}
		}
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
	cat, fid := DefaultEngineCatalog(), engine.CanonicalID(family)
	fam, ok := cat.FamilyByID(fid)
	if !ok {
		fid = version.NormalizeCatalogFamilyID(family, name)
		fam, ok = cat.FamilyByID(fid)
	}
	return pickStr(!ok || fid == "", "", pickStr(fid == "llama-cpp", pickStr(IsPrismLlamaEngine(name, ver, dist), "https://github.com/PrismML-Eng/llama.cpp", "https://github.com/ggml-org/llama.cpp"), strings.TrimSpace(fam.HomepageURL)))
}

func DefaultEngineCatalog() *EngineCatalogRegistry {
	cat := enginecatalog.Active()
	toArt := func(a enginecatalog.Artifact) EngineArtifact {
		return EngineArtifact{Role: a.Role, Label: cmp.Or(a.Label, a.ID), Version: a.Version, Filename: a.Filename, URL: a.URL, Bytes: a.Bytes, SHA256: a.SHA256}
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
	const v100URL, b11146URL, manualNote, dlNote = "https://github.com/ggml-org/llama.cpp/releases/tag/v1.0.0", "https://github.com/ggml-org/llama.cpp/releases/tag/b11146", "core.engine_catalog.note.download_extract_register", "core.engine_catalog.note.download_and_extract_register"
	venvNote := l10n.TR("core.engine_catalog.note.python_venv_register")
	buildLlamaRelease := func(rel enginecatalog.EngineRelease, addWinCUDAExt bool) EngineRelease {
		var builds []EnginePlatformBuild
		for _, b := range rel.Builds {
			arts := make([]EngineArtifact, 0, len(b.Artifacts)+len(b.RuntimeRefs))
			for _, a := range b.Artifacts {
				arts = append(arts, toArt(a))
			}
			for _, rt := range cat.RuntimesForBuild(b) {
				arts = append(arts, toArt(rt))
			}
			noteKey := ""
			if b.AcquireMode == "manual_archive" {
				noteKey = manualNote
			} else if b.Backend == "cuda" && b.Platform == "linux/amd64" {
				noteKey = "core.engine_catalog.note.llama_linux_cuda"
			} else if b.Backend == "cuda" && b.Platform == "windows/amd64" {
				noteKey = "core.engine_catalog.note.llama_win_cuda"
			}
			builds = append(builds, EnginePlatformBuild{
				ID: b.ID, Platform: b.Platform, Variant: b.Variant, Profile: b.Profile,
				AcquireMode: EngineAcquireMode(b.AcquireMode), Artifacts: arts,
				Note: pickStr(noteKey != "", l10n.TR(noteKey), ""),
			})
		}
		if addWinCUDAExt {
			builds = append(builds, rBuild("llama-upstream-"+rel.Version+"-win-cuda-x64", "windows/amd64", "CUDA 12.4", rel.Version, rel.ReleaseURL, "", "core.engine_catalog.note.gpu_archive_register"))
		}
		return EngineRelease{ID: rel.ID, Version: rel.Version, Revision: rel.Revision, Distribution: rel.Distribution, Channel: ReleaseChannel(rel.Channel), Recommended: rel.Recommended, ReleaseURL: rel.ReleaseURL, Builds: builds}
	}
	_, psRel := cat.MustTrack("polystrata")
	var psBuilds []EnginePlatformBuild
	psNoteByPlat := map[string][2]string{"darwin/arm64": {"./polystrata", "core.engine_catalog.note.polystrata_macos"}, "windows/amd64": {`.\polystrata`, "core.engine_catalog.note.polystrata_win"}, "linux/amd64": {"./polystrata", "core.engine_catalog.note.polystrata_linux"}}
	for _, b := range psRel.Builds {
		meta := psNoteByPlat[b.Platform]
		arts := []EngineArtifact{}
		if psRel.Source != nil {
			arts = append(arts, toArt(*psRel.Source))
		}
		cmd := "inferyard engine prepare-polystrata --engine-only --out " + cmp.Or(meta[0], "./polystrata") + " --backend " + cmp.Or(b.Backend, "auto")
		if pb, ok := b.PrimaryArtifact(); ok {
			arts = append(arts, EngineArtifact{Role: "engine", Label: "PolyStrata (" + PlatformLabel(b.Platform) + ")", Version: psRel.Version, Filename: pb.Filename, URL: pb.URL, Bytes: pb.Bytes, SHA256: pb.SHA256})
			cmd += " --prebuilt-source " + pb.URL
		}
		psBuilds = append(psBuilds, EnginePlatformBuild{ID: b.ID, Platform: b.Platform, Variant: b.Variant, AcquireMode: EngineAcquireManagedSetup, Artifacts: arts, InstallCommand: cmd, Note: pickStr(meta[1] != "", l10n.TR(meta[1]), "")})
	}
	_, strataRel := cat.MustTrack("strata")
	strataLabels := map[string][2]string{"darwin/arm64": {"core.engine_catalog.variant.strata_macos", "core.engine_catalog.note.strata_macos"}, "linux/amd64": {"core.engine_catalog.variant.strata_linux", "core.engine_catalog.note.strata_linux"}, "windows/amd64": {"core.engine_catalog.variant.strata_windows", "core.engine_catalog.note.strata_win"}}
	var strataBuilds []EnginePlatformBuild
	for _, b := range strataRel.Builds {
		lbl := strataLabels[b.Platform]
		var arts []EngineArtifact
		if a, ok := b.PrimaryArtifact(); ok {
			ea := toArt(a)
			ea.Label = l10n.TR("core.engine_catalog.artifact.strata_terminal")
			feedURL := cmp.Or(b.FeedURL, strings.TrimRight(strataRel.FeedBaseURL, "/")+"/strata-feed.json")
			arts = []EngineArtifact{ea, {Role: "update_feed", Label: l10n.TR("core.engine_catalog.artifact.strata_feed"), Version: strataRel.Version, Filename: "strata-feed.json", URL: feedURL}}
		}
		strataBuilds = append(strataBuilds, EnginePlatformBuild{ID: b.ID, Platform: b.Platform, Variant: pickStr(lbl[0] != "", l10n.TR(lbl[0]), b.Variant), AcquireMode: EngineAcquireManagedSetup, Artifacts: arts, InstallCommand: "inferyard engine prepare-strata --out ./strata", Note: pickStr(lbl[1] != "", l10n.TR(lbl[1]), "")})
	}
	_, ninferRel := cat.MustTrack("ninfer")
	var ninferBuilds []EnginePlatformBuild
	for _, b := range ninferRel.Builds {
		var arts []EngineArtifact
		for _, a := range b.Artifacts {
			arts = append(arts, toArt(a))
		}
		ninferBuilds = append(ninferBuilds, EnginePlatformBuild{ID: b.ID, Platform: b.Platform, Variant: b.Variant, AcquireMode: EngineAcquireDirect, Artifacts: arts, Note: l10n.TR("core.engine_catalog.note.ninfer_win_cuda")})
	}
	_, splashRel := cat.MustTrack("splash")
	var splashBuilds []EnginePlatformBuild
	for _, b := range splashRel.Builds {
		var arts []EngineArtifact
		for _, a := range b.Artifacts {
			arts = append(arts, toArt(a))
		}
		splashBuilds = append(splashBuilds, EnginePlatformBuild{
			ID: b.ID, Platform: b.Platform, Variant: b.Variant,
			AcquireMode: EngineAcquireDirect, Artifacts: arts,
			InstallCommand: "brew install incoai/tap/splash",
			Note:           l10n.TR("core.engine_catalog.note.splash_macos"),
		})
	}
	_, upLlama := cat.MustTrack("llama-cpp-upstream")
	_, prismLlama := cat.MustTrack("llama-cpp-prism")
	_, prismWinLlama := cat.MustTrack("llama-cpp-prism-win")
	_, mlxRel := cat.MustTrack("mlx-lm")
	mlxBuild, _ := mlxRel.FindBuild("darwin/arm64", "")
	mlxArts := make([]EngineArtifact, 0, len(mlxBuild.Artifacts))
	mlxVerMap := map[string]string{}
	for _, a := range mlxBuild.Artifacts {
		ea := toArt(a)
		ea.Role = pickStr(a.ID == "engine-mlx-lm", "engine", "runtime")
		mlxArts = append(mlxArts, ea)
		mlxVerMap[a.ID] = a.Version
	}
	extraMLX := provisioning.ManagedVenvInstallPackages("mlx-lm")
	mlxPy := provisioning.DefaultManagedVenvPython
	if mlxBuild.ManagedVenv != nil {
		mlxPy = cmp.Or(mlxBuild.ManagedVenv.Python, mlxPy)
	}
	_, omlxRel := cat.MustTrack("omlx")
	omlxBuild, _ := omlxRel.FindBuild("darwin/arm64", "")
	omlxPrimary, _ := omlxBuild.PrimaryArtifact()
	omlxArt := toArt(omlxPrimary)
	omlxArt.Role = "engine"
	_, vllmRel := cat.MustTrack("vllm")
	vllmMac, _ := vllmRel.FindBuild("darwin/arm64", "metal")
	vllmLinux, _ := vllmRel.FindBuild("linux/amd64", "cuda")
	var vllmMacArts []EngineArtifact
	for _, a := range vllmMac.Artifacts {
		ea := toArt(a)
		ea.Role = pickStr(a.ID == "engine-vllm", "engine", "plugin")
		vllmMacArts = append(vllmMacArts, ea)
	}
	vllmLinuxCmd := "uv venv ~/.venvs/vllm --python 3.12 && uv pip install --python ~/.venvs/vllm/bin/python vllm==" + vllmRel.Version
	vllmRelArt := []EngineArtifact{{Role: "release_page", Label: l10n.TRf("core.engine_catalog.artifact.release_page", "version", "vLLM v"+vllmRel.Version), Version: "v" + vllmRel.Version, URL: vllmRel.ReleaseURL}}
	vllmLinuxPkgs := []string{"vllm==" + vllmRel.Version}
	if vllmLinux.ManagedVenv != nil && len(vllmLinux.ManagedVenv.Packages) > 0 {
		vllmLinuxPkgs = slices.Clone(vllmLinux.ManagedVenv.Packages)
	}
	fam := func(id, descKey, fmtName, relsOverride string, releases ...EngineRelease) EngineCatalogProvider {
		var meta engine.Metadata
		if d, ok := engine.Lookup(id); ok {
			meta = d.Meta()
		}
		return StaticEngineProvider{EngineFamilyCatalog{ID: id, Name: cmp.Or(meta.DisplayName, id), Description: l10n.TR(descKey), ModelFormat: fmtName, HomepageURL: meta.HomepageURL, ReleasesURL: cmp.Or(relsOverride, meta.ReleasesURL), SupportsWizard: true, Releases: releases}}
	}
	fam1 := func(id, descKey, fmtName, relsOverride string, rel enginecatalog.EngineRelease, builds ...EnginePlatformBuild) EngineCatalogProvider {
		return fam(id, descKey, fmtName, relsOverride, EngineRelease{ID: rel.ID, Version: rel.Version, Revision: rel.Revision, Distribution: rel.Distribution, Channel: ReleaseChannel(rel.Channel), Recommended: rel.Recommended, ReleaseURL: rel.ReleaseURL, Builds: builds})
	}
	return NewEngineCatalogRegistry(
		fam1("polystrata", "core.engine_catalog.description.polystrata", "gguf", "", psRel, psBuilds...),
		fam1("strata", "core.engine_catalog.description.strata", "strata", "", strataRel, strataBuilds...),
		fam("llama-cpp", "core.engine_catalog.description.llama_cpp", "gguf", "",
			buildLlamaRelease(upLlama, true),
			EngineRelease{ID: "llama-cpp-upstream-v1.0.0", Version: "v1.0.0", Revision: "v1.0.0", Distribution: "ggml-org", Channel: ReleaseStable, ReleaseURL: v100URL, Builds: rTable("llama-upstream-v1.0.0-", "v1.0.0", v100URL, [5]string{"brew install llama.cpp", "brew install llama.cpp", "irm https://llama.app/install.ps1 | iex", "curl -LsSf https://llama.app/install.sh | sh", "curl -LsSf https://llama.app/install.sh | sh"}, [5]string{"core.engine_catalog.note.homebrew_or_release_register", "core.engine_catalog.note.homebrew_or_release_register", "core.engine_catalog.note.script_or_release_register", "core.engine_catalog.note.script_or_release_register", ""})},
			EngineRelease{ID: "llama-cpp-upstream-b11146", Version: "b11146", Revision: "b11146-7fe450e19", Distribution: "ggml-org", Channel: ReleaseSnapshot, ReleaseURL: b11146URL, Builds: rTable("llama-upstream-b11146-", "b11146", b11146URL, [5]string{}, [5]string{dlNote, dlNote, "core.engine_catalog.note.gpu_archive_register", dlNote, ""})},
			buildLlamaRelease(prismLlama, false),
			buildLlamaRelease(prismWinLlama, false)),
		fam1("mlx-lm", "core.engine_catalog.description.mlx_lm", "directory", "https://pypi.org/project/mlx-lm/#history", mlxRel, EnginePlatformBuild{ID: mlxBuild.ID, Platform: "darwin/arm64", Variant: "Python venv", AcquireMode: EngineAcquireManagedVenv, Artifacts: mlxArts, ManagedSpec: &EngineManagedVenvSpec{Python: mlxPy, WheelURLs: mlxBuild.WheelURLs(), Packages: extraMLX}, InstallCommand: strings.TrimSpace("uv venv ~/.venvs/mlx-lm --python " + mlxPy + " && uv pip install --python ~/.venvs/mlx-lm/bin/python mlx-lm==" + mlxRel.Version + " mlx==" + cmp.Or(mlxVerMap["runtime-mlx"], provisioning.MLXRuntimeVersion) + " mlx-vlm==" + cmp.Or(mlxVerMap["runtime-mlx-vlm"], provisioning.MLXVLMVersion) + " " + strings.Join(extraMLX, " ")), Note: venvNote}),
		fam1("omlx", "core.engine_catalog.description.omlx", "directory", "", omlxRel, EnginePlatformBuild{ID: omlxBuild.ID, Platform: "darwin/arm64", Variant: "Python venv", AcquireMode: EngineAcquireManagedVenv, Artifacts: []EngineArtifact{omlxArt}, ManagedSpec: &EngineManagedVenvSpec{Python: "3.12", WheelURLs: omlxBuild.WheelURLs()}, InstallCommand: "uv venv ~/.venvs/omlx --python 3.12 && uv pip install --python ~/.venvs/omlx/bin/python " + omlxPrimary.URL, Note: venvNote}),
		fam1("splash", "core.engine_catalog.description.splash", "gguf_mlx", "", splashRel, splashBuilds...),
		fam1("vllm", "core.engine_catalog.description.vllm", "directory", "", vllmRel,
			EnginePlatformBuild{ID: vllmMac.ID, Platform: "darwin/arm64", Variant: vllmMac.Variant, AcquireMode: EngineAcquireManagedVenv, Artifacts: vllmMacArts, ManagedSpec: &EngineManagedVenvSpec{Python: "3.12", WheelURLs: vllmMac.WheelURLs()}, InstallCommand: "uv venv ~/.venvs/vllm --python 3.12 && uv pip install --python ~/.venvs/vllm/bin/python " + strings.Join(func() []string {
				names := make([]string, 0, len(vllmMac.Artifacts))
				for _, a := range vllmMac.Artifacts {
					names = append(names, a.Filename)
				}
				return names
			}(), " "), Note: venvNote},
			EnginePlatformBuild{ID: vllmLinux.ID, Platform: "linux/amd64", Variant: vllmLinux.Variant, AcquireMode: EngineAcquireManagedVenv, Artifacts: vllmRelArt, ManagedSpec: &EngineManagedVenvSpec{Python: "3.12", Packages: vllmLinuxPkgs}, InstallCommand: vllmLinuxCmd},
			EnginePlatformBuild{ID: "engine-vllm-linux-arm64", Platform: "linux/arm64", Variant: "CUDA / CPU", AcquireMode: EngineAcquireExternalPage, Artifacts: vllmRelArt, InstallCommand: vllmLinuxCmd}),
		fam1("ninfer", "core.engine_catalog.description.ninfer", "ninfer", "", ninferRel, ninferBuilds...),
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
	key := cachedCatalogBundleFingerprint() + "|" + bundledBundlePath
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
		invalidateBestCatalogCache()
	}
	return res
}
func CatalogEntryFromVariant(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, locale string) CatalogEntry {
	e := CatalogEntry{Kind: CatalogModel, ID: v.ID, Format: v.Format, Title: v.Title.ForLocale(locale), Family: pickStr(v.Format == "strata_pack", "polystrata", v.Engine), Publisher: v.Publisher, ModelTitle: fam.Title, ModelPublisher: fam.Publisher, BaseModel: fam.BaseModel, Architecture: fam.Architecture, Parameters: fam.Params, Quantization: v.Quantization, RecommendedContext: v.RecommendedContext, MinRAMBytes: v.Fit.MemUsedBytes, Bytes: v.DownloadBytes, HomepageURL: pickStr(v.Format == "strata_pack", cmp.Or(v.HomepageURL, "https://github.com/simplexai-labs/PolyStrata"), v.HomepageURL), Summary: v.Summary.ForLocale(locale), URL: v.URL, MirrorLabel: v.MirrorLabel, MirrorURL: v.MirrorURL, SHA256: v.SHA256, Platform: v.Platform, PolystrataFamily: v.PolystrataFamily, PolystrataModel: v.PolystrataModel, MaxContext: fam.MaxContext, Capabilities: slices.Clone(fam.Capabilities)}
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
			e := CatalogEntry{Kind: CatalogModel, ID: art.ID, Format: art.Format, Title: art.Title.ForLocale(locale), Family: pickStr(art.Format == "strata_pack", "polystrata", prof.Engine), Publisher: art.Publisher, ModelTitle: fam.Title, ModelPublisher: fam.Publisher, BaseModel: fam.BaseModel, Architecture: fam.Architecture, Parameters: fam.Params, Quantization: art.Quantization, RecommendedContext: prof.EffectiveRecommendedContext(), MinRAMBytes: prof.MinRAMBytes, Bytes: art.DownloadBytes, HomepageURL: pickStr(art.Format == "strata_pack", cmp.Or(homepage, "https://github.com/simplexai-labs/PolyStrata"), homepage), Summary: art.Summary.ForLocale(locale), URL: urlStr, MirrorLabel: mirrorLabel, MirrorURL: mirrorURL, SHA256: art.SHA256, Platform: art.Platform, MaxContext: fam.MaxContext, Capabilities: slices.Clone(fam.Capabilities)}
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
