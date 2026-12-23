package platforms

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"inferyard/internal/catalog"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

const (
	DefaultRuntimeDiskBytes, ResumeRuntimeDiskBytes, GGUFWorkDiskBytes   int64   = 2 * GIB, 256 * MIB, 512 * MIB
	StrataMTPDiskBytes, MacPackHeadroomBytes, GGUFHeadroomBytes          int64   = 8_000_000_000, 6 * GIB, 2 * GIB
	MinNVIDIADriverMajor                                                         = 580
	pcRAMTolerance, vramTierTolerance, macBigRAMBytes                    int64   = 3 * GIB / 2, 512 * MIB, 64 * GIB
	polyDiskComfortHeadroom, pcRAMComfortHeadroom, pcVRAMComfortHeadroom int64   = 10 * GIB, 2 * GIB, 1 * GIB
	polyRAMBesideGB, polyRAMToleranceGB, gibToGB                         float64 = 10.0, 4.0, 1.073741824
	macGPUShare, macResidentLeaveShare                                   float64 = 0.75, 0.30
)

var (
	MinNVIDIACompute          = []int{7, 5}
	MinMacOSMetal             = []int{15, 0}
	SupportedAMDArch          = stringSet("gfx1030", "gfx1100", "gfx1101", "gfx1151", "gfx1200", "gfx1201")
	ninferNameTags            = buildNInferGPUNameTags()
	blockedNullKeys           = []string{"engine", "backend", "model_id", "model_title", "family", "size", "engine_core", "model_format", "fit_level", "recommended_context", "estimated_download_bytes", "estimated_ram_bytes", "gpu"}
	recommendationLimitations = []string{"memory_estimates_require_live_preflight", "runtime_backend_and_model_compatibility_require_verification", "accelerator_execution_requires_verified_backend_and_service_binding"}
	starterCatMu              sync.Mutex
	starterCatFP              string
	starterCatValue           *starterCatalog
)

func buildNInferGPUNameTags() []string {
	var tags []string
	if hw, ok := engine.HardwareOf("ninfer"); ok {
		for _, s := range hw.SupportedGPUSeries {
			low := strings.ToLower(strings.TrimSpace(s))
			if strings.HasPrefix(low, "rtx") && len(low) > 3 {
				tags = append(tags, "rtx "+low[3:])
			} else if low != "" {
				tags = append(tags, low)
			}
		}
	}
	return append(tags, "gtx 16")
}

type (
	starterCatalog struct {
		models     *catalog.RawCatalog
		evidence   map[string][]catalog.RawEvidence
		polyModels []map[string]any
	}
	AcceleratorCandidate struct {
		Backend string
		GPU     map[string]any
	}
)

func ExistingAncestor(path string) string {
	for cand := resolveOrRaw(path); ; {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
		if parent := filepath.Dir(cand); parent == cand {
			return cand
		} else {
			cand = parent
		}
	}
}
func attachModelsDisk(hardware map[string]any, roots []string, modelPath, selectedModelPath string, diskFn func(string) (any, string), devFn func(string) (uint64, bool)) {
	if _, exists := hardware["models_disk_free_bytes"]; exists {
		return
	}
	sources, missing := ensureMap(hardware, "sources"), ensureMap(hardware, "missing")
	sources["models_disk_free_bytes"] = "shutil.disk_usage"
	setDisk := func(pathText string, free any, errReason string) {
		hardware["models_disk_path"], hardware["models_disk_free_bytes"] = pathText, free
		delete(missing, "models_disk_path")
		delete(missing, "models_disk_free_bytes")
		setIf(missing, errReason != "", "models_disk_free_bytes", errReason)
	}
	if direct := firstNonBlankText(modelPath, selectedModelPath); direct != "" {
		target := ExistingAncestor(direct)
		free, errReason := diskFn(target)
		setDisk(target, free, errReason)
		return
	}
	if len(roots) == 0 {
		return
	}
	rootEntries, devs, anyDevMissing := make([]map[string]any, 0, len(roots)), map[uint64]bool{}, false
	for _, root := range roots {
		target := ExistingAncestor(root)
		free, errReason := diskFn(target)
		entry := map[string]any{"path": target, "disk_free_bytes": free}
		setIf(entry, errReason != "", "missing", errReason)
		rootEntries = append(rootEntries, entry)
		if dev, ok := devFn(target); ok {
			devs[dev] = true
		} else {
			anyDevMissing = true
		}
	}
	if len(roots) == 1 || (len(devs) == 1 && !anyDevMissing) {
		setDisk(asString(rootEntries[0]["path"]), rootEntries[0]["disk_free_bytes"], asString(rootEntries[0]["missing"]))
	} else {
		hardware["models_disk_path"], hardware["models_disk_free_bytes"], hardware["models_disk_roots"] = nil, nil, rootEntries
		missing["models_disk_path"], missing["models_disk_free_bytes"] = "multiple_models_roots_unselected", "multiple_models_roots_unselected"
	}
}
func deviceNextSteps(recommendation map[string]any) []map[string]any {
	if asMap(recommendation["selected"]) == nil {
		return []map[string]any{{"action": pick(asString(recommendation["reason"]) == "no_local_model", "provide_local_gguf", "resolve_blocker"), "reason": recommendation["reason"]}}
	}
	return []map[string]any{{"action": "configure_and_bind_existing_service", "reason": "live_preflight_required"}, {"action": "probe", "command": []string{"inferyard", "probe", "--config", "CONFIG.toml"}}}
}
func inspectDeviceReportWithHook(ctx context.Context, roots []string, modelPath, diskPath string, onPreliminary func(map[string]any), preScannedModels []map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var pendingInterf *pendingInterferenceSample
	if inspectProcessInterferenceFunc == nil {
		pendingInterf = beginProcessInterferenceSample(ctx, processInterferenceDefaultWindow)
		defer pendingInterf.cancel()
	}
	var models []map[string]any
	var modelsErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _, _ = loadStarterCatalog() }()
	if preScannedModels != nil {
		models = preScannedModels
	} else {
		wg.Add(1)
		go func() { defer wg.Done(); models, modelsErr = DiscoverModels(ctx, roots, modelPath) }()
	}
	hardware, err := HardwareSnapshot(ctx, diskPath)
	wg.Wait()
	if err = cmp.Or(err, modelsErr); err != nil {
		return nil, err
	}
	rec := Recommend(hardware, models, false)
	attachModelsDisk(hardware, roots, modelPath, asString(asMap(rec["selected"])["model_path"]), diskFreeWithReason, statDeviceID)
	starterRec, plat := RecommendStarter(hardware, models), firstNonBlankText(hardware["platform"], PlatformName())
	report := func(interf any) map[string]any {
		return map[string]any{"kind": PreflightKind, "hardware": hardware, "models": models, "recommendation": rec, "starter_recommendation": starterRec, "process_interference": interf, "model_requests_sent": 0, "platform_capabilities": PlatformCapabilities(plat), "ready_to_run": false, "next_steps": deviceNextSteps(rec)}
	}
	if onPreliminary != nil && ctx.Err() == nil {
		onPreliminary(report(nil))
	}
	interfOpts := ProcessInterferenceOptions{TotalMemoryBytes: asInt64Default(hardware["memory_total_bytes"], 0), AvailableMemoryBytes: asInt64Default(hardware["memory_available_bytes"], 0), LogicalCPUs: int(asInt64Default(hardware["logical_cpus"], 0))}
	var interf map[string]any
	if pendingInterf != nil {
		interf = pendingInterf.finish(ctx, interfOpts)
	} else {
		interf = inspectProcessInterferenceFunc(ctx, interfOpts)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return report(interf), nil
}
func InspectDevice(ctx context.Context, opts InspectDeviceOptions) (*DeviceCheckExecution, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = WithGGUFMetaStore(ctx, opts.ModelCache)
	roots, diskPath := pick(opts.NoModelsRoots, []string{}, pick(len(opts.ModelsRoots) > 0, slices.Clone(opts.ModelsRoots), []string{"artifacts"})), opts.DiskPath
	if diskPath == "" {
		wd, _ := os.Getwd()
		diskPath = ExistingAncestor(cmp.Or(opts.OutDir, wd))
	}
	report, err := inspectDeviceReportWithHook(ctx, roots, opts.ModelPath, diskPath, opts.OnPreliminary, opts.PreScannedModels)
	if err = cmp.Or(err, ctx.Err()); err != nil {
		return nil, err
	}
	if opts.OutDir != "" {
		var writeErr error
		if _, stErr := os.Lstat(opts.OutDir); stErr == nil {
			writeErr = &os.PathError{Op: "mkdir", Path: opts.OutDir, Err: os.ErrExist}
		} else if !os.IsNotExist(stErr) {
			writeErr = stErr
		} else if parent := filepath.Dir(opts.OutDir); parent != "" && parent != "." && parent != opts.OutDir {
			writeErr = os.MkdirAll(parent, 0o755)
		}
		tryDo(&writeErr, func() error { return os.Mkdir(opts.OutDir, 0o755) })
		raw := tryGet(&writeErr, func() ([]byte, error) { return canonicaljson.MarshalCompact(report) })
		tryDo(&writeErr, func() error { return evidence.AtomicBytes(evidence.JoinRaw(opts.OutDir, "device-preflight.json"), raw) })
		if writeErr != nil {
			return &DeviceCheckExecution{ExitCode: 4, Status: "error", Completeness: "incomplete", Limitations: []string{"io_error"}}, writeErr
		}
	}
	rec, status, exitCode, limitations := asMap(report["recommendation"]), "blocked", 2, []string{}
	if asString(rec["status"]) == "recommended" {
		status, exitCode = "recommended", 0
	} else if len(asMapSlice(report["models"])) == 0 && len(opts.ModelsRoots) == 0 && opts.ModelPath == "" {
		status, exitCode = "inspected", 0
	} else if r := asString(rec["reason"]); r != "" {
		limitations = []string{r}
	}
	return &DeviceCheckExecution{exitCode, status, "complete", opts.OutDir, limitations, report}, nil
}
func ValidateDevicePreflightDetails(details map[string]any) error {
	if details == nil {
		return errors.New("missing device preflight details")
	}
	if asString(details["kind"]) != PreflightKind {
		return errors.New("unsupported device preflight kind")
	}
	for _, k := range []string{"hardware", "recommendation", "platform_capabilities"} {
		if asMap(details[k]) == nil {
			return fmt.Errorf("invalid device field %s", k)
		}
	}
	m, okM := details["models"].([]map[string]any)
	a, okA := details["models"].([]any)
	if (!okM || m == nil) && (!okA || a == nil) {
		return errors.New("invalid device field models")
	}
	for _, k := range []string{"starter_recommendation", "process_interference"} {
		if details[k] != nil && asMap(details[k]) == nil {
			return fmt.Errorf("invalid device field %s", k)
		}
	}
	return nil
}
func Recommend(hardware map[string]any, models []map[string]any, modelLoaded bool) map[string]any {
	return RecommendWithContext(hardware, models, modelLoaded, 0)
}
func RecommendWithContext(hardware map[string]any, models []map[string]any, modelLoaded bool, targetContext int64) map[string]any {
	availVal, hasAvail := validBytes(hardware["memory_available_bytes"])
	devices := asMapSlice(asMap(hardware["gpu"])["devices"])
	var metal map[string]any
	if asString(hardware["platform"]) == "Darwin" && hardware["apple_silicon"] == true {
		if i := slices.IndexFunc(devices, func(d map[string]any) bool { return d["metal_supported"] == true }); i >= 0 {
			metal = devices[i]
		}
	}
	var gpus []map[string]any
	for _, g := range devices {
		_, okF := strictInt(g["memory_free_bytes"])
		_, okT := strictInt(g["memory_total_bytes"])
		_, hasIdx := g["index"]
		gpus = appendIf(gpus, (g["vendor"] == nil || asString(g["vendor"]) == "nvidia") && okF && okT && hasIdx, g)
	}
	slices.SortStableFunc(gpus, func(a, b map[string]any) int {
		return cmp.Compare(asInt64Default(b["memory_free_bytes"], 0), asInt64Default(a["memory_free_bytes"], 0))
	})
	threads, candidates, anyAvail := min(int64(8), max(int64(1), posOr(asInt64Default(hardware["logical_cpus"], 0), int64(2))/2)), []map[string]any{}, false
	for _, model := range models {
		if asString(model["status"]) != "available" {
			continue
		}
		anyAvail = true
		if model["chat_template_available"] == false {
			continue
		}
		size, ctxSize := asInt64Default(model["size_bytes"], 0), pick(targetContext > 0, targetContext, min(int64(8192), posOr(asInt64Default(model["context_length"], 0), int64(4096))))
		startup := max(size, 256*MIB)
		arch := catalog.ModelKVArch{BlockCount: asInt64Default(model["block_count"], 0), KVHeadCount: asInt64Default(model["head_count_kv"], 0), HeadDim: asInt64Default(model["head_dim"], 0), KVElementsPerToken: asInt64Default(model["kv_elements_per_token"], 0)}
		if _, _, totalGB, ok := catalog.EstimateModelMemoryWithArch(size, ctxSize, 1.0, arch); ok {
			startup = max(size, int64(totalGB*float64(GIB)))
		}
		gpuEstimate := int64(float64(size)*1.2) + GPUReserve
		if targetContext > 0 {
			gpuEstimate = max(gpuEstimate, startup)
		}
		runtimeHeadroom := int64(GIB / 2)
		if !modelLoaded && hasAvail {
			runtimeHeadroom = max(runtimeHeadroom, min(2*GIB, availVal/3))
		}
		reserve := max(MinAvailableMemoryBytes, min(8*GIB, pick(hasAvail, availVal, int64(0))-startup-runtimeHeadroom))
		needed, freeNeed := pick(modelLoaded, reserve, startup+reserve), pick(modelLoaded, GIB/2, gpuEstimate)
		hostFits := hasAvail && availVal >= needed
		var gpu map[string]any
		if i := slices.IndexFunc(gpus, func(g map[string]any) bool {
			return asInt64Default(g["memory_total_bytes"], 0) >= gpuEstimate && asInt64Default(g["memory_free_bytes"], 0) >= freeNeed
		}); i >= 0 {
			gpu = gpus[i]
		}
		mode, modeReason := "blocked", pick(hasAvail, "insufficient_host_memory", "host_memory_unavailable")
		switch {
		case metal != nil && hostFits:
			mode, modeReason = "metal", "unified_memory_fit_estimate"
		case gpu != nil && hostFits:
			mode, modeReason = "cuda", "gpu_and_memory_fit_estimate"
		case hostFits:
			mode, modeReason = "cpu", "host_memory_fit_estimate"
		}
		candidates = append(candidates, map[string]any{"model_path": model["path"], "model_name": model["name"], "mode": mode, "gpu_index": pick[any](mode == "cuda", gpu["index"], nil), "gpu_name": pick[any](mode == "cuda", gpu["name"], pick[any](mode == "metal", metal["name"], nil)), "estimated_gpu_memory_bytes": pick[any](mode != "metal", gpuEstimate, nil), "min_available_memory_bytes": reserve, "min_disk_bytes": 5 * GIB, "context_size": ctxSize, "threads": threads, "reason": modeReason})
	}
	slices.SortStableFunc(candidates, func(a, b map[string]any) int {
		ma, mb := asString(a["mode"]), asString(b["mode"])
		return cmp.Or(boolDesc(ma == "cuda" || ma == "metal", mb == "cuda" || mb == "metal"), boolDesc(ma != "blocked", mb != "blocked"), cmp.Compare(asString(a["model_path"]), asString(b["model_path"])))
	})
	var selected map[string]any
	if i := slices.IndexFunc(candidates, func(c map[string]any) bool { return asString(c["mode"]) != "blocked" }); i >= 0 {
		selected = candidates[i]
	}
	var reason any
	switch {
	case len(models) == 0:
		reason = "no_local_model"
	case !anyAvail:
		shared := ""
		for _, m := range models {
			if r := asString(m["reason"]); r == "" || (shared != "" && shared != r) {
				shared = "invalid_or_unreadable_gguf"
				break
			} else {
				shared = r
			}
		}
		reason = firstNonBlankText(shared, "invalid_or_unreadable_gguf")
	case len(candidates) == 0:
		reason = "chat_template_unavailable"
	case !hasAvail:
		reason = "host_memory_unavailable"
	case selected == nil:
		reason = "insufficient_host_memory"
	}
	if len(candidates) > 0 {
		if diskFree, hasDisk := validBytes(hardware["disk_free_bytes"]); !hasDisk {
			selected, reason = nil, "output_disk_unavailable"
		} else if diskFree < 5*GIB {
			selected, reason = nil, "insufficient_output_disk"
		}
	}
	return map[string]any{"status": pick(selected != nil, "recommended", "blocked"), "selected": pick[any](selected != nil, selected, nil), "reason": reason, "candidates": candidates, "limitations": slices.Clone(recommendationLimitations)}
}
func strataPackBytes(entry map[string]any, system string, avx512 *bool) int64 {
	if system == "Darwin" {
		return asInt64Default(entry["mac_pack_bytes"], 0)
	}
	size := asInt64Default(entry["arena_bytes"], 0)
	return pick(avx512 != nil && *avx512, max(size, asInt64Default(entry["avx512_conversion_bytes"], 0)), size)
}
func PolystrataModelDiskBytes(entry map[string]any, system string, hasGGUFPath bool, avx512 *bool) int64 {
	isPack := asString(entry["model_format"]) == "strata_pack"
	if hasGGUFPath {
		return pick(isPack, max(GGUFWorkDiskBytes, strataPackBytes(entry, system, avx512)+GGUFHeadroomBytes), GGUFWorkDiskBytes)
	}
	if rawMin, exists := entry["min_disk_bytes"]; exists && rawMin != nil {
		return asInt64Default(rawMin, 0)
	}
	download := asInt64Default(entry["download_bytes"], 0)
	if isPack {
		return download + strataPackBytes(entry, system, avx512) + pick(system == "Darwin", MacPackHeadroomBytes, StrataMTPDiskBytes)
	}
	return download + asInt64Default(asMap(entry["gguf_sources"])["draft_bytes"], 0) + GGUFHeadroomBytes
}
func PolystrataTotalDiskBytes(entry map[string]any, system string, hasGGUFPath bool, avx512 *bool, runtimeBytes int64) int64 {
	return PolystrataModelDiskBytes(entry, system, hasGGUFPath, avx512) + runtimeBytes
}
func LoadStarterCatalog() (map[string]any, error) {
	cat, err := loadStarterCatalog()
	if err != nil {
		return nil, err
	}
	return map[string]any{"polystrata_models": cat.polyModels}, nil
}
func loadStarterCatalog() (*starterCatalog, error) {
	fp := catalog.CachedBundleFingerprint()
	starterCatMu.Lock()
	defer starterCatMu.Unlock()
	if starterCatValue != nil && starterCatFP == fp {
		return starterCatValue, nil
	}
	raw, ev, _, err := catalog.LoadBestCatalog()
	if err != nil {
		return nil, err
	}
	cat := &starterCatalog{models: raw, evidence: ev}
	for _, fam := range raw.Models {
		if fam.Status != "" && fam.Status != "active" {
			continue
		}
		for _, art := range fam.Artifacts {
			for _, prof := range art.Profiles {
				if caps, ok := engine.CapabilitiesOf(prof.Engine); art.Sources.Polystrata != nil && ok && caps.SupportsCustomSizing {
					cat.polyModels = append(cat.polyModels, projectPolystrataModel(art, prof))
				}
			}
		}
	}
	starterCatFP, starterCatValue = fp, cat
	return cat, nil
}
func projectPolystrataModel(art catalog.RawArtifact, prof catalog.RawProfile) map[string]any {
	ps := art.Sources.Polystrata
	entry := map[string]any{"id": art.ID, "title": art.Title.En, "model_format": firstNonBlankText(art.Format, "gguf"), "download_bytes": art.DownloadBytes, "quality_rank": int64(prof.QualityRank), "family": ps.Family, "size": firstNonBlankText(ps.Size, art.Quantization), "engine_core": firstNonBlankText(ps.EngineCore, prof.Engine)}
	setIf(entry, prof.Platforms != nil, "platforms", cloneAny(prof.Platforms))
	setPtr(entry, "min_vram_bytes", prof.MinVRAMBytes)
	if sz := prof.PolystrataSizing; sz != nil {
		for k, v := range map[string]int64{"arena_bytes": sz.ArenaBytes, "ram_needed_bytes": sz.RAMNeededBytes, "mac_resident_bytes": sz.MacResidentBytes, "mac_pack_bytes": sz.MacPackBytes, "avx512_conversion_bytes": sz.AVX512ConversionBytes} {
			setIf(entry, v > 0, k, v)
		}
		setPtr(entry, "vram_beside_gib", sz.VRAMBesideGiB)
	}
	if ps.GGUFSources != nil {
		gs := map[string]any{"huggingface_repo": ps.GGUFSources.HuggingFaceRepo, "filename": ps.GGUFSources.Filename}
		setPtr(gs, "draft_bytes", ps.GGUFSources.DraftBytes)
		entry["gguf_sources"] = gs
	}
	return entry
}
func NVIDIAGPUSummary(dev map[string]any, vram *int64) map[string]any {
	out := map[string]any{"vendor": "nvidia", "name": dev["name"], "vram_bytes": ptrVal(vram)}
	for _, k := range []string{"driver_version", "compute_capability"} {
		if s := strings.TrimSpace(asString(dev[k])); s != "" {
			out[k] = s
		}
	}
	return out
}
// CheckEngineHardwareSupport evaluates engine HardwareSpec requirements (Apple Silicon,
// minimum macOS version, minimum Apple Silicon generation) against a hardware snapshot map.
func CheckEngineHardwareSupport(family string, hardware map[string]any) (string, bool) {
	hwSpec, ok := engine.HardwareOf(family)
	if !ok {
		return "", true
	}
	if hwSpec.AppleSiliconOnly {
		if asString(hardware["platform"]) != "Darwin" || hardware["apple_silicon"] != true {
			return "apple_silicon_required", false
		}
		gpu := AppleMetalGPUSummary(hardware)
		if gpu == nil {
			return "metal_not_supported", false
		}
		chipBrand := firstNonBlankText(hardware["cpu_model"], gpu["name"])
		if reason, _ := hwSpec.DarwinHardwareIncompatReason(asString(hardware["os_version"]), chipBrand, false); reason != "" {
			return reason, false
		}
	}
	return "", true
}

func AppleMetalGPUSummary(hardware map[string]any) map[string]any {
	if asString(hardware["platform"]) != "Darwin" || hardware["apple_silicon"] != true {
		return nil
	}
	for _, d := range asMapSlice(asMap(hardware["gpu"])["devices"]) {
		if d["metal_supported"] == true {
			n, ok := validBytes(hardware["memory_total_bytes"])
			return map[string]any{"vendor": "apple", "name": d["name"], "vram_bytes": nil, "unified_memory_bytes": pick[any](ok, n, nil)}
		}
	}
	return nil
}
func CollectPolystrataAccelerators(hardware map[string]any) ([]AcceleratorCandidate, []string) {
	system := asString(hardware["platform"])
	if system == "Darwin" {
		if hardware["apple_silicon"] != true {
			return nil, []string{"apple_silicon_required"}
		}
		gpu := AppleMetalGPUSummary(hardware)
		if gpu == nil {
			return nil, []string{"metal_not_supported"}
		}
		if osVer := parseVersion(hardware["os_version"], 3); osVer == nil {
			return nil, []string{"macos_version_unverified"}
		} else if slices.Compare(osVer, MinMacOSMetal) < 0 {
			return nil, []string{"macos_version_below_15"}
		}
		return []AcceleratorCandidate{{"metal", gpu}}, nil
	}
	if system != "Linux" && system != "Windows" {
		return nil, []string{"unsupported_platform"}
	}
	type bestEntry struct {
		backend string
		vram    int64
		summary map[string]any
	}
	bestByBackend, order, notes := map[string]bestEntry{}, []string{}, []string{}
	for _, dev := range asMapSlice(asMap(hardware["gpu"])["devices"]) {
		vram, hasVRAM := validBytes(dev["memory_total_bytes"])
		var cand *AcceleratorCandidate
		note := ""
		if dev["vendor"] == nil || asString(dev["vendor"]) == "nvidia" {
			capVer, drvVer := parseVersion(dev["compute_capability"], 3), parseVersion(dev["driver_version"], 3)
			switch {
			case !hasVRAM || vram == 0:
				note = "nvidia_vram_unverified"
			case capVer == nil:
				note = "nvidia_compute_capability_unverified"
			case len(capVer) < 2 || slices.Compare(capVer[:2], MinNVIDIACompute) < 0:
				note = "nvidia_compute_capability_unsupported"
			case drvVer == nil:
				note = "nvidia_driver_version_unverified"
			case drvVer[0] < MinNVIDIADriverMajor:
				note = "nvidia_driver_too_old"
			default:
				cand = &AcceleratorCandidate{"cuda", NVIDIAGPUSummary(dev, &vram)}
			}
		} else if asString(dev["vendor"]) == "amd" {
			if arch := asString(dev["arch_family"]); !hasVRAM || vram == 0 {
				note = "amd_vram_unverified"
			} else if !SupportedAMDArch[arch] {
				note = "amd_arch_unsupported"
			} else {
				cand = &AcceleratorCandidate{"hip", map[string]any{"vendor": "amd", "name": dev["name"], "vram_bytes": vram, "arch_family": arch}}
			}
		}
		notes = appendIf(notes, note != "", note)
		if cand == nil {
			continue
		}
		if prev, exists := bestByBackend[cand.Backend]; !exists {
			order, bestByBackend[cand.Backend] = append(order, cand.Backend), bestEntry{cand.Backend, vram, cand.GPU}
		} else if vram > prev.vram {
			bestByBackend[cand.Backend] = bestEntry{cand.Backend, vram, cand.GPU}
		}
	}
	if len(bestByBackend) == 0 {
		return nil, dedupeStrings(notes)
	}
	entries := mapSlice(order, func(b string) bestEntry { return bestByBackend[b] })
	slices.SortStableFunc(entries, func(a, b bestEntry) int {
		return cmp.Or(cmp.Compare(b.vram, a.vram), boolDesc(a.backend == "cuda", b.backend == "cuda"))
	})
	return mapSlice(entries, func(e bestEntry) AcceleratorCandidate { return AcceleratorCandidate{e.backend, e.summary} }), nil
}
func platformSupportsBackend(platformsVal any, system, backend string) (bool, bool) {
	switch p := platformsVal.(type) {
	case map[string][]string:
		return true, slices.Contains(p[system], backend)
	case map[string]any:
		return true, slices.Contains(asStringSlice(p[system]), backend)
	}
	return false, true
}
func ninferGPU(hardware map[string]any) map[string]any {
	if asString(hardware["platform"]) != "Windows" {
		return nil
	}
	var bestDev map[string]any
	var bestVRAM int64
	for _, dev := range asMapSlice(asMap(hardware["gpu"])["devices"]) {
		if dev["vendor"] != nil && !strings.EqualFold(asString(dev["vendor"]), "nvidia") {
			continue
		}
		var supported bool
		if capVer := parseVersion(dev["compute_capability"], 3); capVer != nil {
			supported = len(capVer) >= 2 && slices.Compare(capVer[:2], MinNVIDIACompute) >= 0
		} else {
			name := strings.ToLower(asString(dev["name"]))
			supported = slices.ContainsFunc(ninferNameTags, func(tag string) bool { return strings.Contains(name, tag) })
		}
		if supported {
			if vram, _ := validBytes(dev["memory_total_bytes"]); vram > bestVRAM {
				bestVRAM, bestDev = vram, dev
			}
		}
	}
	if bestDev == nil {
		return nil
	}
	return NVIDIAGPUSummary(bestDev, &bestVRAM)
}
func polyRAMNeedGB(model map[string]any, vramBytes *int64) float64 {
	vramGiB, arenaGB := float64(asInt64Default(ptrVal(vramBytes), 0))/float64(GIB), float64(asInt64Default(model["arena_bytes"], 0))/1e9
	return arenaGB - min(arenaGB, max(0.0, vramGiB-asFloat64Default(model["vram_beside_gib"], 12.0))*gibToGB) + polyRAMBesideGB
}
func PolystrataFitLevel(backend, engineCore string, ramTotal int64, ramAvailable *int64, estRAM, diskFree, needDisk int64, metalBudget, vram *int64, minVRAM int64, besideGiB float64, polyRAMNeedGB *float64) string {
	if diskFree-needDisk < polyDiskComfortHeadroom || (ramAvailable != nil && *ramAvailable < int64(float64(estRAM)*0.6)) {
		return "tight"
	}
	if backend == "metal" {
		return pick(metalBudget != nil && estRAM > int64(float64(*metalBudget)*0.85), "tight", "fits")
	}
	tight := (vram != nil && *vram < minVRAM+pcVRAMComfortHeadroom) ||
		(engineCore == "strata-poly" && ((vram != nil && float64(*vram)/float64(GIB) < besideGiB+3.0) || (polyRAMNeedGB != nil && float64(ramTotal)/1e9 < *polyRAMNeedGB+2.0))) ||
		(engineCore != "strata-poly" && ramTotal < estRAM+pcRAMComfortHeadroom)
	return pick(tight, "tight", "fits")
}
func evaluatePolystrata(hardware map[string]any, models []map[string]any, accelerators []AcceleratorCandidate, hw catalog.HardwareProfile) ([]map[string]any, []string) {
	if _, hasModelsDisk := hardware["models_disk_free_bytes"]; hasModelsDisk {
		if free, ok := validBytes(hardware["disk_free_bytes"]); ok && free < DefaultRuntimeDiskBytes {
			return nil, []string{"insufficient_disk"}
		}
	}
	avx512 := asBoolPtr(asMap(hardware["cpu_features"])["avx512"])
	var fitting []map[string]any
	var rejects []string
	for _, acc := range accelerators {
		if acc.Backend != hw.Backend || (acc.Backend != "metal" && asInt64Default(acc.GPU["vram_bytes"], 0) != hw.VRAMBytes) {
			continue
		}
		for _, model := range models {
			if has, ok := platformSupportsBackend(model["platforms"], hw.Platform, acc.Backend); !has || !ok {
				continue
			}
			minVRAM, besideGiB, core, vram := asInt64Default(model["min_vram_bytes"], 0), asFloat64Default(model["vram_beside_gib"], 12), asString(model["engine_core"]), hw.VRAMBytes
			if acc.Backend != "metal" && (vram+vramTierTolerance < minVRAM || core == "strata-poly" && float64(vram)/float64(GIB) < besideGiB+2) {
				rejects = append(rejects, "insufficient_vram")
				continue
			}
			needGB := polyRAMNeedGB(model, &vram)
			estRAM := pick(acc.Backend == "metal", asInt64Default(model["mac_resident_bytes"], 0), pick(core == "strata", asInt64Default(model["ram_needed_bytes"], 0), int64(needGB*1e9)))
			metalBudget := int64(float64(hw.RAMTotalBytes) * macGPUShare)
			if hw.RAMTotalBytes >= macBigRAMBytes {
				metalBudget = min(metalBudget, int64(float64(hw.RAMTotalBytes)*(1.0-macResidentLeaveShare)))
			}
			if !pick(acc.Backend == "metal", estRAM <= metalBudget, pick(core == "strata-poly", float64(hw.RAMTotalBytes)/1e9 >= needGB-polyRAMToleranceGB, hw.RAMTotalBytes+pcRAMTolerance >= estRAM)) {
				rejects = append(rejects, "insufficient_ram")
				continue
			}
			needDisk := PolystrataTotalDiskBytes(model, hw.Platform, false, avx512, DefaultRuntimeDiskBytes)
			if *hw.DiskFreeBytes < needDisk {
				rejects = append(rejects, "insufficient_disk")
				continue
			}
			fitting = append(fitting, map[string]any{"engine": "polystrata", "backend": acc.Backend, "model_id": model["id"], "model_title": model["title"], "family": model["family"], "size": model["size"], "engine_core": model["engine_core"], "model_format": model["model_format"], "fit_level": PolystrataFitLevel(acc.Backend, core, hw.RAMTotalBytes, hw.RAMAvailableBytes, estRAM, *hw.DiskFreeBytes, needDisk, &metalBudget, &vram, minVRAM, besideGiB, &needGB), "estimated_download_bytes": model["download_bytes"], "_gpu": acc.GPU})
		}
		break
	}
	return fitting, dedupeStrings(rejects)
}
func publicStarterItem(item map[string]any, tier string) map[string]any {
	out := make(map[string]any, len(item))
	for k, v := range item {
		if k != "quality_rank" && !strings.HasPrefix(k, "_") {
			out[k] = cloneAny(v)
		}
	}
	setIf(out, tier != "", "tier", tier)
	return out
}
func blockedStarterResult(reason string, diskFree *int64, notes []string) map[string]any {
	out := map[string]any{"definition": StarterDefinition, "status": "blocked", "reason": reason, "notes": dedupeStrings(notes), "alternatives": []map[string]any{}, "disk_free_bytes": ptrVal(diskFree)}
	for _, field := range blockedNullKeys {
		out[field] = nil
	}
	return out
}
func starterBenchmark(v catalog.RecommendedVariant) map[string]any {
	ev := v.Evidence
	p64 := func(p *int) any {
		if p == nil {
			return nil
		}
		return int64(*p)
	}
	return map[string]any{"suite": firstNonBlankText(ev.Suite, "zh-core"), "reasoning_mode": ev.ReasoningMode, "bundle_version": ev.BundleVersion, "scorer_version": ev.ScorerVersion, "passed": p64(ev.Passed), "total": p64(ev.Total), "pass_rate": ptrVal(ev.PassRate), "speed_tps": ptrVal(ev.SpeedTPS), "speed_metric": ptrVal(ev.SpeedMetric), "reference_only": v.ReferenceOnly, "peak_mem_bytes": ptrVal(ev.PeakMemBytes), "hardware_label": ev.HardwareLabel}
}
func starterGPU(hardware map[string]any, hw catalog.HardwareProfile) map[string]any {
	if hw.Backend == "metal" {
		return AppleMetalGPUSummary(hardware)
	}
	if hw.Backend == "cuda" || hw.Backend == "hip" {
		for _, d := range asMapSlice(asMap(hardware["gpu"])["devices"]) {
			if asInt64Default(d["memory_total_bytes"], 0) == hw.VRAMBytes {
				return pick(hw.Backend == "cuda", NVIDIAGPUSummary(d, &hw.VRAMBytes), map[string]any{"vendor": "amd", "name": d["name"], "vram_bytes": hw.VRAMBytes})
			}
		}
	}
	return nil
}
func RecommendStarter(hardware map[string]any, _ []map[string]any) map[string]any {
	cat, err := loadStarterCatalog()
	if err != nil {
		return blockedStarterResult("catalog_unavailable", nil, nil)
	}
	var (
		diskFree    *int64
		notes       []string
		polyFits    []map[string]any
		polyRejects []string
	)
	if rawModelsDisk, exists := hardware["models_disk_free_bytes"]; exists {
		if n, ok := validBytes(rawModelsDisk); ok {
			diskFree = &n
		} else if reason := asString(asMap(hardware["missing"])["models_disk_free_bytes"]); reason != "" {
			notes = append(notes, reason)
		}
	} else if n, ok := validBytes(hardware["disk_free_bytes"]); ok {
		diskFree = &n
	}
	hw := catalog.ExtractHardwareProfileFromMap(hardware)
	hw.DiskFreeBytes = diskFree
	if diskFree == nil {
		return blockedStarterResult("disk_space_unavailable", nil, notes)
	}
	if hw.RAMTotalBytes <= 0 && hw.RAMAvailableBytes == nil {
		return blockedStarterResult("host_memory_unavailable", diskFree, notes)
	}
	accs, poolNotes := CollectPolystrataAccelerators(hardware)
	notes = append(notes, poolNotes...)
	if len(accs) > 0 && hw.RAMTotalBytes > 0 {
		polyFits, polyRejects = evaluatePolystrata(hardware, cat.polyModels, accs, hw)
	} else {
		notes = appendIf(notes, len(accs) > 0, "total_memory_unverified")
	}
	if hw.RAMTotalBytes <= 0 {
		hw.RAMTotalBytes = *hw.RAMAvailableBytes
	}
	snap := catalog.RecommendCatalog(cat.models, cat.evidence, hw, catalog.RecommendOptions{})
	packs := map[string]map[string]any{}
	for _, item := range polyFits {
		packs[asString(item["model_id"])] = item
	}
	gpu, ninfer, osVer := starterGPU(hardware, snap.Hardware), ninferGPU(hardware), parseVersion(hardware["os_version"], 3)
	metalReady, cards, families := gpu != nil && osVer != nil && slices.Compare(osVer, MinMacOSMetal) >= 0, map[string]map[string]any{}, []catalog.RecommendedModel{}
	for _, fam := range snap.Families {
		var selected []catalog.RecommendedVariant
		for _, v := range fam.Variants {
			if v.Fit.Level == catalog.FitIncompatible {
				continue
			}
			device := pick(v.Fit.Backend == "cpu", nil, gpu)
			var item map[string]any
			caps, _ := engine.CapabilitiesOf(v.Engine)
			hwSpec, _ := engine.HardwareOf(v.Engine)
			switch {
			case caps.RequiresRuntimeConfig:
				if item = packs[v.ID]; item == nil || asString(item["backend"]) != v.Fit.Backend {
					continue
				}
			case caps.DirectoryModel:
				if v.Fit.Backend == "metal" && !metalReady {
					continue
				}
			case hwSpec.AppleSiliconOnly:
				if v.Fit.Backend == "metal" && !metalReady {
					continue
				}
				if _, ok := CheckEngineHardwareSupport(v.Engine, hardware); !ok {
					continue
				}
			case hwSpec.MinVRAMMiB > 0:
				if ninfer == nil {
					continue
				}
				device = ninfer
			}
			if item == nil {
				item = map[string]any{"model_id": v.ID, "model_title": v.Title.En, "engine": v.Engine, "backend": v.Fit.Backend, "family": v.Engine, "size": nil, "engine_core": nil, "model_format": v.Format, "fit_level": string(v.Fit.Level), "estimated_download_bytes": v.DownloadBytes, "_gpu": device}
			}
			item["estimated_ram_bytes"], item["recommended_context"] = v.Fit.MemUsedBytes, v.RecommendedContext
			if v.Evidence != nil {
				item["benchmark"] = starterBenchmark(v)
			}
			setIf(item, len(v.RecommendedArgs) > 0, "recommended_args", v.RecommendedArgs)
			cards[v.ID], selected = item, append(selected, v)
		}
		if len(selected) > 0 {
			fam.Variants = selected
			families = append(families, fam)
		}
	}
	spot := catalog.BuildSpotlight(catalog.RankModels(families, "all"))
	if spot.Primary == nil {
		lowDisk, lowVRAM := false, false
		for _, fam := range snap.Families {
			for _, v := range fam.Variants {
				if v.Fit.ReasonCode == "launch_memory" {
					return blockedStarterResult(pick(v.HardwareFit().UsesVRAMBudget(), "insufficient_vram", "insufficient_host_memory"), diskFree, notes)
				}
				lowVRAM = lowVRAM || v.Fit.ReasonCode == "insufficient_vram"
				lowDisk = lowDisk || v.Fit.ReasonCode == "insufficient_disk"
			}
		}
		if lowDisk || slices.Contains(polyRejects, "insufficient_disk") {
			return blockedStarterResult("insufficient_disk_space", diskFree, notes)
		}
		return blockedStarterResult(pick(lowVRAM, "insufficient_vram", "insufficient_host_memory"), diskFree, notes)
	}
	chosen := cards[spot.Primary.ArtifactID]
	if asString(chosen["engine"]) == "polystrata" {
		clt, avx2 := asBoolPtr(hardware["xcode_clt_installed"]), asBoolPtr(asMap(hardware["cpu_features"])["avx2"])
		pf, okPF := validBytes(hardware["page_file_total_bytes"])
		notes = appendIf(notes, asString(hardware["platform"]) == "Darwin" && hardware["apple_silicon"] == true && clt != nil && !*clt, "xcode_clt_missing")
		notes = appendIf(notes, avx2 != nil && !*avx2, "cpu_missing_avx2_experimental_build")
		notes = appendIf(notes, asString(hardware["platform"]) == "Windows" && okPF && pf < 16*GIB, "windows_page_file_low")
	}
	estRAM := asInt64Default(chosen["estimated_ram_bytes"], 0)
	notes = appendIf(notes, hw.RAMAvailableBytes != nil && *hw.RAMAvailableBytes < int64(float64(estRAM)*0.6), "host_available_memory_tight")
	alts, tiers := make([]map[string]any, 0, len(spot.SidePicks)), map[string]string{spot.Primary.ArtifactID: "best"}
	for _, pickItem := range spot.SidePicks {
		item := cards[pickItem.ArtifactID]
		tier := pick(asInt64Default(item["estimated_ram_bytes"], 0) < estRAM*2/3, "lightweight", "balanced")
		alts, tiers[pickItem.ArtifactID] = append(alts, publicStarterItem(item, tier)), tier
	}
	reason := "fallback_llama_cpp_no_compatible_polystrata_gpu"
	if asString(chosen["engine"]) == "polystrata" {
		reason = "polystrata_hardware_fit"
	} else if asMap(chosen["benchmark"]) != nil {
		reason = "benchmark_hardware_fit"
	} else {
		for _, rej := range []string{"insufficient_disk", "insufficient_ram", "insufficient_vram"} {
			if slices.Contains(polyRejects, rej) {
				reason = "fallback_llama_cpp_" + rej + "_for_polystrata"
				break
			}
		}
	}
	result := publicStarterItem(chosen, "best")
	result["definition"], result["status"], result["disk_free_bytes"], result["reason"], result["gpu"], result["notes"], result["alternatives"] = StarterDefinition, "recommended", *diskFree, reason, cloneAny(chosen["_gpu"]), dedupeStrings(notes), alts
	var polyList []map[string]any
	for _, item := range polyFits {
		if id := asString(item["model_id"]); cards[id] != nil {
			polyList = append(polyList, publicStarterItem(cards[id], tiers[id]))
		}
	}
	setIf(result, len(polyList) > 0, "polystrata_models", polyList)
	return result
}
