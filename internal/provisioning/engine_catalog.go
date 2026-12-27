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

	"inferyard/internal/engine"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/engines"
)

const (
	DefaultManagedVenvPython, qwen4MinLlamaBuild, inkling2MinLlamaBuild = "3.12", 12969, 12774
	DefaultEngineMirrorBase, EngineMirrorBaseEnvVar                   = "https://updates.evolocal.ai", "INFERYARD_ENGINE_MIRROR_BASE"
	EngineMirrorSchemaVersion, EngineMirrorTier2, engineMirrorBlobPfx = 1, "tier2", "engines/blobs"
)

var (
	MLXLMVersion, MLXRuntimeVersion, MLXVLMVersion            string
	VLLMVersion, OMLXVersion                                  string
	MLXLMWheelURL, MLXLMWheelSHA256                           string
	MLXRuntimeWheelURL, MLXRuntimeWheelSHA256                 string
	MLXVLMWheelURL, MLXVLMWheelSHA256                         string
	VLLMDarwinWheelURL, VLLMDarwinWheelSHA256                 string
	VLLMMetalWheelURL, VLLMMetalWheelSHA256                   string
	OMLXWheelURL, OMLXWheelSHA256                             string
	MLXLMWheelBytes, MLXRuntimeWheelBytes, MLXVLMWheelBytes   int64
	VLLMDarwinWheelBytes, VLLMMetalWheelBytes, OMLXWheelBytes int64
	prismLinuxCUDAURL                                         string
	tier2MirrorRegistry                                       engineMirrorIndex
)

func init() {
	cat := enginecatalog.Embedded()
	artByID := func(id string) enginecatalog.Artifact {
		for _, a := range cat.Tier2Artifacts() {
			if a.ID == id {
				return a
			}
		}
		panic("provisioning: missing embedded verified artifact " + id)
	}
	mlxLM := artByID("engine-mlx-lm")
	mlxRT := artByID("runtime-mlx")
	mlxVLM := artByID("runtime-mlx-vlm")
	vllmW := artByID("engine-vllm")
	vllmMetalW := artByID("engine-vllm-metal")
	omlxW := artByID("engine-omlx")
	_, mlxRel := cat.MustTrack("mlx-lm")
	_, vllmRel := cat.MustTrack("vllm")
	_, omlxRel := cat.MustTrack("omlx")
	_, prismRel := cat.MustTrack("llama-cpp-prism")
	if b, ok := prismRel.FindBuild("linux/amd64", "cuda"); ok {
		if a, ok2 := b.PrimaryArtifact(); ok2 {
			prismLinuxCUDAURL = a.URL
		}
	}

	MLXLMVersion, MLXRuntimeVersion, MLXVLMVersion = mlxRel.Version, mlxRT.Version, cmp.Or(mlxVLM.Version, engines.MinMLXVLMVersion)
	VLLMVersion, OMLXVersion = vllmRel.Version, omlxRel.Version
	MLXLMWheelURL, MLXLMWheelSHA256, MLXLMWheelBytes = mlxLM.URL, mlxLM.SHA256, mlxLM.Bytes
	MLXRuntimeWheelURL, MLXRuntimeWheelSHA256, MLXRuntimeWheelBytes = mlxRT.URL, mlxRT.SHA256, mlxRT.Bytes
	MLXVLMWheelURL, MLXVLMWheelSHA256, MLXVLMWheelBytes = mlxVLM.URL, mlxVLM.SHA256, mlxVLM.Bytes
	VLLMDarwinWheelURL, VLLMDarwinWheelSHA256, VLLMDarwinWheelBytes = vllmW.URL, vllmW.SHA256, vllmW.Bytes
	VLLMMetalWheelURL, VLLMMetalWheelSHA256, VLLMMetalWheelBytes = vllmMetalW.URL, vllmMetalW.SHA256, vllmMetalW.Bytes
	OMLXWheelURL, OMLXWheelSHA256, OMLXWheelBytes = omlxW.URL, omlxW.SHA256, omlxW.Bytes
}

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
		RequiresInkling2 bool                `json:"requires_inkling2,omitempty"`
		RequiresPrism    bool                `json:"requires_prism,omitempty"`
		RequiresMLXVLM   bool                `json:"requires_mlx_vlm,omitempty"`
		MinMLXVLMVersion string              `json:"min_mlx_vlm_version,omitempty"`
		Build            AutoEngineBuildSpec `json:"build"`
	}
	EngineMirrorAsset struct {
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
	StagePinnedWheelsOptions struct {
		ProxyOrigin string
		Timeout     time.Duration
		Emitter     *ProgressEmitter
		Client      *HTTPClient
	}
	tier2AssetSeed struct {
		id, family, releaseID, platform, role, filename, upstreamURL, sha256 string
		bytes                                                                int64
	}
	engineMirrorIndex struct {
		seeds                   []tier2AssetSeed
		byUpstream, wheelsByURL map[string]tier2AssetSeed
	}
)

var (
	pyDistNamePrefixRE, nvidiaRTXSeriesRE = regexp.MustCompile(`^[A-Za-z0-9._-]+`), regexp.MustCompile(`(?i)\brtx\s*(50|40|30|20)(?:\d{2}|\b)`)
	llamaBuildNumRE, llamaVerSemverRE     = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b(\d{4,6})(?:$|[^a-z0-9])`), regexp.MustCompile(`(?i)(?:^|[^a-z0-9])v?(\d+)\.(\d+)(?:\.(\d+))?(?:$|[^a-z0-9])`)
)

func activeBuildForTrack(track, platform, backend string) (enginecatalog.EngineRelease, enginecatalog.EngineBuild, bool) {
	_, rel, ok := enginecatalog.Active().Track(track)
	if !ok {
		return enginecatalog.EngineRelease{}, enginecatalog.EngineBuild{}, false
	}
	b, found := rel.FindBuild(platform, backend)
	return rel, b, found
}

func ManagedVenvInstallWheelURLs(family string) []string {
	fam := normLower(family)
	_, b, ok := activeBuildForTrack(fam, "darwin/arm64", "")
	if !ok {
		return nil
	}
	return b.WheelURLs()
}

func ManagedVenvInstallPackages(family string) []string {
	fam := normLower(family)
	_, b, ok := activeBuildForTrack(fam, "darwin/arm64", "")
	if !ok || b.ManagedVenv == nil || len(b.ManagedVenv.CompanionPackages) == 0 {
		return nil
	}
	return slices.Clone(b.ManagedVenv.CompanionPackages)
}

func ManagedVenvUpgradePackages(family, targetVersion string) []string {
	fam := normLower(family)
	if fam == "" {
		return nil
	}
	ver := strings.TrimPrefix(strings.TrimSpace(targetVersion), "v")
	upd, ok := engine.UpdateSpecOf(fam)
	pkgName := fam
	if ok && upd.VenvPackage != "" {
		pkgName = upd.VenvPackage
	}
	primary := pkgName + pick(ver != "", "=="+ver, "")
	out := []string{primary}
	if ok && len(upd.MinCompanionVersions) > 0 {
		for _, comp := range upd.CompanionPackages {
			if minVer := upd.MinCompanionVersions[comp]; minVer != "" {
				out = append(out, comp+">="+minVer)
			}
		}
		out = append(out, ManagedVenvInstallPackages(fam)...)
	}
	return out
}

func MLXVLMRepairWheelURLs() []string {
	_, b, ok := activeBuildForTrack("mlx-lm", "darwin/arm64", "")
	if ok {
		for _, a := range b.Artifacts {
			if a.ID == "runtime-mlx-vlm" {
				return []string{a.URL}
			}
		}
	}
	return []string{MLXVLMWheelURL}
}

func MLXVLMRepairPackages() []string { return ManagedVenvInstallPackages("mlx-lm") }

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
	pref := engine.CanonicalID(req.PreferredEngine)
	family := pref
	switch format {
	case "gguf":
		if pref == "polystrata" || (pref != "" && engine.SupportsFormat(pref, engine.ModelFormatGGUF) && pref != "strata") {
			family = pref
		} else {
			family = "llama-cpp"
		}
	case "directory":
		caps, hasCaps := engine.CapabilitiesOf(pref)
		if !(hasCaps && caps.DirectoryModel) && !(pref != "" && engine.SupportsFormat(pref, engine.ModelFormatDirectory)) {
			family = pick(platform == "darwin/arm64", "mlx-lm", "vllm")
		}
	case "ninfer":
		family = "ninfer"
	case "strata_pack":
		family = pick(pref == "strata", pref, "polystrata")
	}
	hay := strings.ToLower(strings.Join([]string{req.CatalogID, req.Name, req.Source}, " "))
	archLower := normLower(req.Architecture)
	res := AutoEngineResolution{
		Family: family, Format: format,
		RequiresQwen4:    format == "gguf" && (strings.HasPrefix(archLower, "qwen4") || strings.Contains(hay, "qwen4") || strings.Contains(hay, "qwen-4")),
		RequiresInkling2: format == "gguf" && (strings.HasPrefix(archLower, "inkling2") || strings.HasPrefix(archLower, "inkling-2") || strings.HasPrefix(archLower, "muse-glimmer") || strings.HasPrefix(archLower, "museglimmer") || strings.Contains(hay, "muse-glimmer") || strings.Contains(hay, "inkling-2") || strings.Contains(hay, "inkling2")),
		RequiresPrism:    format == "gguf" && (strings.Contains(hay, "ptq1_0") || strings.Contains(hay, "pq2_0") || strings.Contains(hay, "ptq1-0") || strings.Contains(hay, "pq2-0")),
		RequiresMLXVLM:   format == "directory" && family == "mlx-lm" && (engines.ModelNeedsMLXVLMByMeta(req.CatalogID, req.Name, req.Architecture) || engines.ModelNeedsMLXVLMByMeta("", req.Source, "") || strings.Contains(strings.ToLower(req.Note), "mlx-vlm")),
	}
	res.MinMLXVLMVersion = pick(res.RequiresMLXVLM, engines.MinMLXVLMVersion, "")
	res.Build = resolveAutoBuildForFamily(platform, req, res)
	return res
}

func resolveAutoBuildForFamily(platform string, req AutoEngineResolveRequest, res AutoEngineResolution) AutoEngineBuildSpec {
	cat := enginecatalog.Active()
	mk := func(rel enginecatalog.EngineRelease, b enginecatalog.EngineBuild, mode AutoEngineInstallMode) AutoEngineBuildSpec {
		return AutoEngineBuildSpec{
			Family: res.Family, ReleaseID: rel.ID, BuildID: b.ID, Version: rel.Version,
			Distribution: rel.Distribution, Platform: platform, Variant: b.Variant,
			InstallMode: mode, ReleaseURL: rel.ReleaseURL,
		}
	}
	manual := func(rel enginecatalog.EngineRelease, reason string) AutoEngineBuildSpec {
		return AutoEngineBuildSpec{
			Family: res.Family, ReleaseID: rel.ID, Version: rel.Version, Distribution: rel.Distribution,
			Platform: platform, InstallMode: AutoEngineInstallManual, ManualOnly: true,
			ManualReason: reason, ReleaseURL: rel.ReleaseURL,
		}
	}
	buildDirect := func(rel enginecatalog.EngineRelease, b enginecatalog.EngineBuild) AutoEngineBuildSpec {
		spec := mk(rel, b, AutoEngineInstallDirect)
		if primary, ok := b.PrimaryArtifact(); ok {
			spec.SourceURL, spec.ExpectedSHA256 = primary.URL, primary.SHA256
		}
		spec.Profile = b.Profile
		for _, rt := range cat.RuntimesForBuild(b) {
			spec.RuntimeSources = append(spec.RuntimeSources, RuntimeSourceSpec{URL: rt.URL, ExpectedSHA256: rt.SHA256})
		}
		return spec
	}

	switch res.Family {
	case "llama-cpp":
		useCUDA := req.HasCUDA && (platform == "linux/amd64" || platform == "windows/amd64")
		wantBackend := pick(useCUDA, "cuda", pick(platform == "darwin/arm64", "metal", "cpu"))
		_, upRel := cat.MustTrack("llama-cpp-upstream")
		if !res.RequiresPrism {
			if b, ok := upRel.FindBuild(platform, wantBackend); ok && b.AutoInstall {
				return buildDirect(upRel, b)
			}
			if res.RequiresQwen4 {
				return manual(upRel, "upstream llama.cpp "+upRel.Version+" (required for Qwen4 GGUF) has no direct auto-install build on "+platform)
			}
			if res.RequiresInkling2 {
				return manual(upRel, "upstream llama.cpp "+upRel.Version+" (required for inkling2 / Muse-Glimmer GGUF) has no direct auto-install build on "+platform)
			}
		}
		prismTrack := pick(platform == "windows/amd64", "llama-cpp-prism-win", "llama-cpp-prism")
		if _, pRel, ok := cat.Track(prismTrack); ok {
			if b, found := pRel.FindBuild(platform, wantBackend); found && b.AutoInstall {
				return buildDirect(pRel, b)
			}
		}
		return AutoEngineBuildSpec{Family: res.Family, Platform: platform, InstallMode: AutoEngineInstallManual, ManualOnly: true, ManualReason: "no direct auto-install llama.cpp build available on " + platform, ReleaseURL: upRel.ReleaseURL}
	case "mlx-lm", "omlx":
		_, rel := cat.MustTrack(res.Family)
		label := engine.DisplayName(res.Family)
		if b, ok := rel.FindBuild(platform, ""); ok && b.AutoInstall && b.ManagedVenv != nil {
			spec := mk(rel, b, AutoEngineInstallManagedVenv)
			spec.Python, spec.WheelURLs, spec.Packages = b.ManagedVenv.Python, b.WheelURLs(), slices.Clone(b.ManagedVenv.CompanionPackages)
			return spec
		}
		return manual(rel, label+" requires Apple Silicon (darwin/arm64)")
	case "vllm":
		_, rel := cat.MustTrack("vllm")
		wantBackend := pick(platform == "darwin/arm64", "metal", pick(req.HasCUDA, "cuda", ""))
		if wantBackend != "" {
			if b, ok := rel.FindBuild(platform, wantBackend); ok && b.AutoInstall && b.ManagedVenv != nil {
				spec := mk(rel, b, AutoEngineInstallManagedVenv)
				spec.Python, spec.WheelURLs, spec.Packages = b.ManagedVenv.Python, b.WheelURLs(), slices.Clone(b.ManagedVenv.Packages)
				return spec
			}
		}
		return manual(rel, pick(platform == "linux/amd64", "vLLM auto-install on linux/amd64 requires an NVIDIA CUDA GPU", "no auto-installable vLLM build available on "+platform))
	case "splash":
		_, rel := cat.MustTrack("splash")
		if hw, ok := engine.HardwareOf("splash"); ok && strings.TrimSpace(req.GPUName) != "" {
			if _, detail := hw.DarwinHardwareIncompatReason("", req.GPUName, false); detail != "" {
				return manual(rel, "Splash requires "+detail+" on macOS "+hw.MinMacOSVersion+"+ (darwin/arm64)")
			}
		}
		if b, ok := rel.FindBuild(platform, ""); ok && b.AutoInstall {
			return buildDirect(rel, b)
		}
		return manual(rel, "Splash requires Apple Silicon M3+ on macOS 26.4+ (darwin/arm64)")
	case "ninfer":
		_, rel := cat.MustTrack("ninfer")
		if platform != "windows/amd64" {
			return manual(rel, "NInfer direct builds are only available on windows/amd64 with NVIDIA RTX 20/30/40/50 GPUs")
		}
		if m := nvidiaRTXSeriesRE.FindStringSubmatch(strings.TrimSpace(req.GPUName)); len(m) == 2 {
			if b, ok := rel.FindBuildByGPUSeries(platform, m[1]); ok && b.AutoInstall {
				return buildDirect(rel, b)
			}
		}
		return manual(rel, "unable to match an NVIDIA RTX 20/30/40/50 GPU for NInfer auto-install")
	case "polystrata":
		_, rel := cat.MustTrack("polystrata")
		b, ok := rel.FindBuild(platform, "")
		if !ok || !b.AutoInstall || (b.Backend == "cuda" && !req.HasCUDA) {
			return manual(rel, pick(ok && b.Backend == "cuda", "PolyStrata auto-install on "+platform+" requires an NVIDIA CUDA GPU", "no auto-installable PolyStrata build available on "+platform))
		}
		spec := mk(rel, b, AutoEngineInstallManagedSetup)
		if rel.Source != nil {
			spec.SourceURL, spec.ExpectedSHA256 = rel.Source.URL, rel.Source.SHA256
		}
		if pb, ok := b.PrimaryArtifact(); ok {
			spec.PrebuiltURL, spec.PrebuiltSHA256 = pb.URL, pb.SHA256
		}
		spec.Backend = b.Backend
		return spec
	case "strata":
		_, rel := cat.MustTrack("strata")
		b, ok := rel.FindBuild(platform, "")
		if !ok || !b.AutoInstall {
			return manual(rel, "no auto-installable Strata build available on "+platform)
		}
		spec := mk(rel, b, AutoEngineInstallManagedSetup)
		if primary, ok := b.PrimaryArtifact(); ok {
			spec.SourceURL, spec.ExpectedSHA256 = primary.URL, primary.SHA256
		}
		spec.FeedURL = cmp.Or(b.FeedURL, strings.TrimRight(rel.FeedBaseURL, "/")+"/strata-feed.json")
		return spec
	default:
		return AutoEngineBuildSpec{Family: res.Family, Platform: platform, InstallMode: AutoEngineInstallManual, ManualOnly: true, ManualReason: "no auto-installable engine build for family " + res.Family}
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

func LlamaVersionSupportsInkling2(candidates ...string) bool {
	for _, raw := range candidates {
		if strings.Contains(strings.ToLower(raw), "prism") {
			return false
		}
	}
	for _, raw := range candidates {
		s := strings.TrimSpace(raw)
		if m := llamaBuildNumRE.FindStringSubmatch(s); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return n >= inkling2MinLlamaBuild
			}
		}
		if s != "" {
			if m := llamaVerSemverRE.FindStringSubmatch(s); len(m) >= 3 {
				maj, e1 := strconv.Atoi(m[1])
				minV, e2 := strconv.Atoi(m[2])
				if e1 == nil && e2 == nil {
					return maj > 1 || (maj == 1 && minV >= 1)
				}
			}
		}
	}
	return false
}

func knownArchiveBytes(rawURL string) *int64 {
	if a, ok := enginecatalog.Active().ArtifactByURL(rawURL); ok && a.Bytes > 0 {
		v := a.Bytes
		return &v
	}
	return nil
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
	if !hasProfile && len(specs) == 0 {
		cat := enginecatalog.Active()
		if _, _, b, ok := cat.BuildByURL(engineURL); ok && len(b.RuntimeRefs) > 0 {
			for _, rt := range cat.RuntimesForBuild(b) {
				if parsed, err := parseEngineSource(rt.URL); err == nil {
					sz := rt.Bytes
					specs = append(specs, runtimeArchiveSpec{parsed, rt.SHA256, &sz})
				}
			}
		}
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
	cat := enginecatalog.Active()
	base := cmp.Or(strings.TrimRight(cat.MirrorBase, "/"), DefaultEngineMirrorBase)
	if t := strings.TrimSpace(mirrorBase); t != "" {
		norm, ok := ValidateEngineMirrorBase(t)
		base = pick(ok, norm, strings.TrimRight(t, "/"))
	}
	tier2 := cat.Tier2Artifacts()
	assets, total := make([]EngineMirrorAsset, 0, len(tier2)), int64(0)
	for _, a := range tier2 {
		r2Key := engineMirrorBlobPfx + "/" + a.SHA256 + "/" + a.Filename
		assets = append(assets, EngineMirrorAsset{
			ID: a.ID, Family: a.Family, ReleaseID: a.ReleaseID, Platform: a.Platform,
			Role: a.Role, Filename: a.Filename, UpstreamURL: a.URL,
			R2Key: r2Key, R2URL: base + "/" + r2Key, SHA256: a.SHA256, Bytes: a.Bytes,
		})
		total += a.Bytes
	}
	return EngineMirrorManifest{EngineMirrorSchemaVersion, EngineMirrorTier2, base, total, assets, []string{}}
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

func lookupTier2Artifact(rawURL string, wheelsOnly bool) (enginecatalog.Artifact, bool) {
	if len(tier2MirrorRegistry.byUpstream) > 0 {
		m := pick(wheelsOnly, tier2MirrorRegistry.wheelsByURL, tier2MirrorRegistry.byUpstream)
		findSeed := func(u string) (enginecatalog.Artifact, bool) {
			s, ok := m[u]
			if !ok {
				return enginecatalog.Artifact{}, false
			}
			return enginecatalog.Artifact{
				ID: s.id, Family: s.family, ReleaseID: s.releaseID, Platform: s.platform,
				Role: s.role, Filename: s.filename, URL: s.upstreamURL, SHA256: s.sha256,
				Bytes: s.bytes, Tier2Mirror: true,
			}, true
		}
		if t := strings.TrimSpace(rawURL); t != "" {
			if a, ok := findSeed(t); ok {
				return a, true
			}
			if parsed, err := parseEngineSource(t); err == nil {
				return findSeed(parsed.URL)
			}
		}
		return enginecatalog.Artifact{}, false
	}
	cat := enginecatalog.Active()
	find := func(u string) (enginecatalog.Artifact, bool) {
		a, ok := cat.ArtifactByURL(u)
		if !ok || !a.Tier2Mirror || (wheelsOnly && a.Role != "wheel") {
			return enginecatalog.Artifact{}, false
		}
		return a, true
	}
	if t := strings.TrimSpace(rawURL); t != "" {
		if a, ok := find(t); ok {
			return a, true
		}
		if parsed, err := parseEngineSource(t); err == nil {
			return find(parsed.URL)
		}
	}
	return enginecatalog.Artifact{}, false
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
	a, ok := lookupTier2Artifact(upstreamURL, false)
	if !sha256RE.MatchString(sha) || !enabled || !ok || a.SHA256 != sha {
		return "", false
	}
	mirrorURL := base + "/" + engineMirrorBlobPfx + "/" + a.SHA256 + "/" + a.Filename
	return mirrorURL, mirrorURL != strings.TrimSpace(upstreamURL)
}

func HasPinnedTier2Wheel(specs []string) bool {
	return slices.ContainsFunc(specs, func(spec string) bool { _, ok := lookupTier2Artifact(spec, true); return ok })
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
		a, ok := lookupTier2Artifact(raw, true)
		if !ok {
			continue
		}
		if prev, exists := staged[a.URL]; exists {
			out[i] = prev
			continue
		}
		destPath, size := filepath.Join(stageDir, a.Filename), a.Bytes
		if _, err := downloadFile(ctx, downloadFileOpts{
			URL: a.URL, DestPath: destPath, ExpectedSHA256: a.SHA256, ExpectedSize: &size,
			ProxyOrigin: opts.ProxyOrigin, Timeout: timeout, Stage: "downloading_wheels", VerifyStage: "downloading_wheels",
			Detail: a.Filename, Emitter: opts.Emitter, Client: client,
			IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch,
		}); err != nil {
			return nil, err
		}
		staged[a.URL], out[i] = destPath, destPath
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

var _ = path.Base
