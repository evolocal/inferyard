package engine

import (
	"path/filepath"
	"slices"
	"strings"
)

// CanonicalID resolves an engine ID or alias to its canonical driver ID,
// falling back to NormalizeID(raw) when unknown.
func CanonicalID(raw string) string {
	if d, ok := Lookup(raw); ok {
		return d.ID()
	}
	return NormalizeID(raw)
}

// DisplayName returns the human-readable name for a driver ID or alias.
func DisplayName(idOrAlias string) string {
	if d, ok := Lookup(idOrAlias); ok {
		return d.Meta().DisplayName
	}
	return strings.TrimSpace(idOrAlias)
}

// BackendDisplayName returns the backend-qualified display name (e.g. "vllm-metal"
// for vllm + metal), falling back to DisplayName.
func BackendDisplayName(idOrAlias, backend string) string {
	if d, ok := Lookup(idOrAlias); ok {
		meta := d.Meta()
		if len(meta.BackendDisplayNames) > 0 {
			if override, found := meta.BackendDisplayNames[strings.ToLower(strings.TrimSpace(backend))]; found && override != "" {
				return override
			}
		}
		return meta.DisplayName
	}
	return strings.TrimSpace(idOrAlias)
}

// DetectionOf returns the DetectionSpec for idOrAlias if the driver provides one.
func DetectionOf(idOrAlias string) (DetectionSpec, bool) {
	d, ok := Lookup(idOrAlias)
	if !ok {
		return DetectionSpec{}, false
	}
	p, ok := As[DetectionSpecProvider](d)
	if !ok {
		return DetectionSpec{}, false
	}
	return p.DetectionSpec(), true
}

// HardwareOf returns the HardwareSpec for idOrAlias if the driver provides one.
func HardwareOf(idOrAlias string) (HardwareSpec, bool) {
	d, ok := Lookup(idOrAlias)
	if !ok {
		return HardwareSpec{}, false
	}
	p, ok := As[HardwareSpecProvider](d)
	if !ok {
		return HardwareSpec{}, false
	}
	return p.HardwareSpec(), true
}

// UpdateSpecOf returns the UpdateSpec for idOrAlias if the driver provides one.
func UpdateSpecOf(idOrAlias string) (UpdateSpec, bool) {
	d, ok := Lookup(idOrAlias)
	if !ok {
		return UpdateSpec{}, false
	}
	p, ok := As[UpdateStrategyProvider](d)
	if !ok {
		return UpdateSpec{}, false
	}
	return p.UpdateSpec(), true
}

// TuningSpecOf returns the TuningSpec for idOrAlias if the driver provides one.
func TuningSpecOf(idOrAlias string) (TuningSpec, bool) {
	d, ok := Lookup(idOrAlias)
	if !ok {
		return TuningSpec{}, false
	}
	p, ok := As[TuningSpecProvider](d)
	if !ok {
		return TuningSpec{}, false
	}
	return p.TuningSpec(), true
}

// IDsByStrategy returns canonical driver IDs whose UpdateSpec.Strategy matches strategy.
func IDsByStrategy(strategy UpdateStrategy) []string {
	var out []string
	for _, d := range All() {
		if p, ok := As[UpdateStrategyProvider](d); ok && p.UpdateSpec().Strategy == strategy {
			out = append(out, d.ID())
		}
	}
	return out
}

// IDsByCapability returns canonical driver IDs matching pred.
func IDsByCapability(pred func(Capabilities) bool) []string {
	var out []string
	for _, d := range All() {
		if pred(d.Capabilities()) {
			out = append(out, d.ID())
		}
	}
	return out
}

// IDsSupportingFormat returns canonical driver IDs that accept format.
func IDsSupportingFormat(format ModelFormat) []string {
	var out []string
	for _, d := range All() {
		if slices.Contains(d.Meta().ModelFormats, format) {
			out = append(out, d.ID())
		}
	}
	return out
}

// SupportsFormat reports whether the driver matching idOrAlias supports format.
func SupportsFormat(idOrAlias string, format ModelFormat) bool {
	d, ok := Lookup(idOrAlias)
	if !ok {
		return false
	}
	return slices.Contains(d.Meta().ModelFormats, format)
}

// SupportsPlatform reports whether idOrAlias supports the given GOOS and optional backend.
func SupportsPlatform(idOrAlias, goos, backend string) bool {
	d, ok := Lookup(idOrAlias)
	if !ok {
		return false
	}
	backends, ok := d.Meta().Platforms[strings.ToLower(strings.TrimSpace(goos))]
	if !ok {
		return false
	}
	if strings.TrimSpace(backend) == "" {
		return len(backends) > 0
	}
	return slices.Contains(backends, strings.ToLower(strings.TrimSpace(backend)))
}

// SamePrimaryFormat reports whether two drivers share the same PrimaryFormat.
func SamePrimaryFormat(idA, idB string) bool {
	da, okA := Lookup(idA)
	db, okB := Lookup(idB)
	if !okA || !okB {
		return false
	}
	return da.Meta().PrimaryFormat != "" && da.Meta().PrimaryFormat == db.Meta().PrimaryFormat
}

// IsSameAssetPair reports whether two distinct formal-benchmark drivers share the
// same directory model asset (e.g. mlx-lm vs omlx).
func IsSameAssetPair(idA, idB string) bool {
	da, okA := Lookup(idA)
	db, okB := Lookup(idB)
	if !okA || !okB || da.ID() == db.ID() {
		return false
	}
	ca, cb := da.Capabilities(), db.Capabilities()
	return ca.SupportsFormalBenchmark && cb.SupportsFormalBenchmark &&
		ca.DirectoryModel && cb.DirectoryModel &&
		!ca.RequiresRuntimeConfig && !cb.RequiresRuntimeConfig &&
		SamePrimaryFormat(da.ID(), db.ID())
}

// IsCrossFormatPair reports whether two distinct formal-benchmark drivers can be
// compared across formats (e.g. GGUF vs directory, excluding runtime-config engines).
func IsCrossFormatPair(idA, idB string) bool {
	da, okA := Lookup(idA)
	db, okB := Lookup(idB)
	if !okA || !okB || da.ID() == db.ID() {
		return false
	}
	ca, cb := da.Capabilities(), db.Capabilities()
	return ca.SupportsFormalBenchmark && cb.SupportsFormalBenchmark &&
		!ca.RequiresRuntimeConfig && !cb.RequiresRuntimeConfig &&
		!SamePrimaryFormat(da.ID(), db.ID()) &&
		(ca.DirectoryModel != cb.DirectoryModel)
}

// CatalogOrderedIDs returns all canonical driver IDs sorted by Meta().CatalogSortOrder.
func CatalogOrderedIDs() []string {
	drivers := All()
	slices.SortStableFunc(drivers, func(a, b Driver) int {
		oa, ob := a.Meta().CatalogSortOrder, b.Meta().CatalogSortOrder
		if oa != ob {
			return oa - ob
		}
		return strings.Compare(a.ID(), b.ID())
	})
	out := make([]string, 0, len(drivers))
	for _, d := range drivers {
		out = append(out, d.ID())
	}
	return out
}

// InferFamilyFromBinary matches a binary path or basename against every driver's
// DetectionSpec (ServeBinaryNames and RewrittenProcessTitles).
func InferFamilyFromBinary(bin string) (string, bool) {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(strings.ReplaceAll(bin, `\`, "/"))))
	if base == "" {
		return "", false
	}
	for _, d := range All() {
		p, ok := As[DetectionSpecProvider](d)
		if !ok {
			continue
		}
		spec := p.DetectionSpec()
		for _, name := range spec.ServeBinaryNames {
			if strings.ToLower(name) == base {
				return d.ID(), true
			}
		}
		for _, title := range spec.RewrittenProcessTitles {
			if strings.ToLower(title) == base {
				return d.ID(), true
			}
		}
	}
	return "", false
}

// InferFamilyFromArgv infers a canonical driver ID from a process argv slice by
// inspecting binary names, rewritten process titles, and Python -m entrypoint modules.
func InferFamilyFromArgv(argv []string) (string, bool) {
	if len(argv) == 0 {
		return "", false
	}
	if fam, ok := InferFamilyFromBinary(argv[0]); ok {
		return fam, true
	}
	for i := 0; i < len(argv)-1; i++ {
		if argv[i] == "-m" {
			mod := strings.ToLower(strings.TrimSpace(argv[i+1]))
			for _, d := range All() {
				p, ok := As[DetectionSpecProvider](d)
				if !ok {
					continue
				}
				for _, em := range p.DetectionSpec().PythonEntrypointModules {
					if strings.ToLower(em) == mod {
						return d.ID(), true
					}
				}
			}
		}
	}
	return "", false
}

// WebUIURL builds the WebUI URL for an engine service using driver capabilities,
// returning "" when the engine does not expose a WebUI.
func WebUIURL(idOrAlias, baseURL string, webUIDisabled bool) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" || webUIDisabled {
		return ""
	}
	caps, ok := CapabilitiesOf(idOrAlias)
	if !ok || !caps.SupportsWebUI {
		return ""
	}
	return base + caps.WebUIPathSuffix
}

// DriverManifest is a JSON-serializable snapshot of a driver's declarative metadata
// for CLI export (`inferyard engine list --json`) and external tooling (`tools/engine_gate`).
type DriverManifest struct {
	ID                     string              `json:"id"`
	Aliases                []string            `json:"aliases,omitempty"`
	DisplayName            string              `json:"display_name"`
	Description            string              `json:"description"`
	ModelFormats           []ModelFormat       `json:"model_formats"`
	PrimaryFormat          ModelFormat         `json:"primary_format"`
	EnvRootVar             string              `json:"env_root_var,omitempty"`
	Platforms              map[string][]string `json:"platforms"`
	UpdateStrategy         UpdateStrategy      `json:"update_strategy"`
	UpgradePlatforms       []string            `json:"upgrade_platforms,omitempty"`
	VenvPackage            string              `json:"venv_package,omitempty"`
	CompanionPackages      []string            `json:"companion_packages,omitempty"`
	GitHubRepos            []string            `json:"github_repos,omitempty"`
	PyPIPackage            string              `json:"pypi_package,omitempty"`
	VersionTagPrefix       string              `json:"version_tag_prefix,omitempty"`
	ServeBinaryNames       []string            `json:"serve_binary_names,omitempty"`
	CommandPreviewPrefix   []string            `json:"command_preview_prefix,omitempty"`
	SupportsFormalMode         bool                `json:"supports_formal_mode"`
	SupportsFormalBench        bool                `json:"supports_formal_benchmark"`
	SupportsAgentBench         bool                `json:"supports_agent_bench"`
	SupportsNativeResponsesAPI bool                `json:"supports_native_responses_api"`
	ReportsCachedTokens        bool                `json:"reports_cached_tokens"`
	SupportsLiveQueue          bool                `json:"supports_live_queue"`
	SupportsWebUI          bool                `json:"supports_web_ui"`
	WebUIPathSuffix        string              `json:"web_ui_path_suffix,omitempty"`
	RequiresRuntimeConfig  bool                `json:"requires_runtime_config"`
	SupportsNativeAutoTune bool                `json:"supports_native_auto_tune,omitempty"`
	TimingContract         string              `json:"timing_contract,omitempty"`
	VersionPath            string              `json:"version_path,omitempty"`
	MinVRAMMiB             int                 `json:"min_vram_mib,omitempty"`
	SupportedGPUSeries     []string            `json:"supported_gpu_series,omitempty"`
	AppleSiliconOnly       bool                `json:"apple_silicon_only,omitempty"`
	MinMacOSVersion        string              `json:"min_macos_version,omitempty"`
	MinAppleSiliconGen     int                 `json:"min_apple_silicon_gen,omitempty"`
	SupportsAppleMetalVenv bool                `json:"supports_apple_metal_venv,omitempty"`
}

// ExportManifest returns a deterministic manifest slice of all built-in drivers.
func ExportManifest() []DriverManifest {
	ids := CatalogOrderedIDs()
	out := make([]DriverManifest, 0, len(ids))
	for _, id := range ids {
		d, _ := Get(id)
		meta := d.Meta()
		caps := d.Capabilities()
		proto := d.Protocol()
		upd, _ := UpdateSpecOf(id)
		det, _ := DetectionOf(id)
		hw, _ := HardwareOf(id)
		out = append(out, DriverManifest{
			ID:                     d.ID(),
			Aliases:                d.Aliases(),
			DisplayName:            meta.DisplayName,
			Description:            meta.Description,
			ModelFormats:           meta.ModelFormats,
			PrimaryFormat:          meta.PrimaryFormat,
			EnvRootVar:             meta.EnvRootVar,
			Platforms:              meta.Platforms,
			UpdateStrategy:         upd.Strategy,
			UpgradePlatforms:       upd.UpgradePlatforms,
			VenvPackage:            upd.VenvPackage,
			CompanionPackages:      upd.CompanionPackages,
			GitHubRepos:            upd.GitHubRepos,
			PyPIPackage:            upd.PyPIPackage,
			VersionTagPrefix:       upd.VersionTagPrefix,
			ServeBinaryNames:       det.ServeBinaryNames,
			CommandPreviewPrefix:   det.CommandPreviewPrefix,
			SupportsFormalMode:         caps.SupportsFormalMode,
			SupportsFormalBench:        caps.SupportsFormalBenchmark,
			SupportsAgentBench:         caps.SupportsAgentBench,
			SupportsNativeResponsesAPI: caps.SupportsNativeResponsesAPI,
			ReportsCachedTokens:        caps.ReportsCachedTokens,
			SupportsLiveQueue:          caps.SupportsLiveQueue,
			SupportsWebUI:          caps.SupportsWebUI,
			WebUIPathSuffix:        caps.WebUIPathSuffix,
			RequiresRuntimeConfig:  caps.RequiresRuntimeConfig,
			SupportsNativeAutoTune: caps.SupportsNativeAutoTune,
			TimingContract:         proto.TimingContract,
			VersionPath:            proto.VersionPath,
			MinVRAMMiB:             hw.MinVRAMMiB,
			SupportedGPUSeries:     hw.SupportedGPUSeries,
			AppleSiliconOnly:       hw.AppleSiliconOnly,
			MinMacOSVersion:        hw.MinMacOSVersion,
			MinAppleSiliconGen:     hw.MinAppleSiliconGen,
			SupportsAppleMetalVenv: hw.SupportsAppleMetalVenv,
		})
	}
	return out
}
