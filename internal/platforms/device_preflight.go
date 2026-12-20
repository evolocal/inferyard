package platforms

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"inferyard/internal/catalog"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const (
	DefaultRuntimeDiskBytes int64   = 2 * GIB
	ResumeRuntimeDiskBytes  int64   = 256 * MIB
	GGUFWorkDiskBytes       int64   = 512 * MIB
	StrataMTPDiskBytes      int64   = 8_000_000_000
	MacPackHeadroomBytes    int64   = 6 * GIB
	GGUFHeadroomBytes       int64   = 2 * GIB
	MinNVIDIADriverMajor            = 580
	pcRAMTolerance          int64   = 3 * GIB / 2
	vramTierTolerance       int64   = 512 * MIB
	polyRAMBesideGB         float64 = 10.0
	polyRAMToleranceGB      float64 = 4.0
	gibToGB                 float64 = 1.073741824
	macGPUShare             float64 = 0.75
	macResidentLeaveShare   float64 = 0.30
	macBigRAMBytes          int64   = 64 * GIB
	polyDiskComfortHeadroom int64   = 10 * GIB
	pcRAMComfortHeadroom    int64   = 2 * GIB
	pcVRAMComfortHeadroom   int64   = 1 * GIB
)

var (
	MinNVIDIACompute = []int{7, 5}
	MinMacOSMetal    = []int{15, 0}
	SupportedAMDArch = stringSet("gfx1030", "gfx1100", "gfx1101", "gfx1151", "gfx1200", "gfx1201")
	ninferNameTags   = []string{"rtx 20", "rtx 30", "rtx 40", "rtx 50", "gtx 16"}
	blockedNullKeys  = []string{
		"engine", "backend", "model_id", "model_title", "family", "size", "engine_core", "model_format",
		"fit_level", "recommended_context", "estimated_download_bytes", "estimated_ram_bytes", "gpu",
	}
	recommendationLimitations = []string{
		"memory_estimates_require_live_preflight",
		"runtime_backend_and_model_compatibility_require_verification",
		"accelerator_execution_requires_verified_backend_and_service_binding",
	}
	starterCatMu    sync.Mutex
	starterCatFP    string
	starterCatValue *starterCatalog
)

type (
	starterCatalog struct {
		models     *catalog.RawCatalog
		evidence   map[string][]catalog.RawEvidence
		polyModels []map[string]any
	}
	// AcceleratorCandidate pairs a backend name ("metal", "cuda", "hip") with its summary map.
	AcceleratorCandidate struct {
		Backend string
		GPU     map[string]any
	}
)

// ExistingAncestor resolves path and walks up until an existing path is found.
func ExistingAncestor(path string) string {
	cand, err := evidence.ResolvePath(path)
	if err != nil || cand == "" {
		cand = path
	}
	for {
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
	sources, missing := asMap(hardware["sources"]), asMap(hardware["missing"])
	if sources == nil {
		sources = map[string]any{}
		hardware["sources"] = sources
	}
	if missing == nil {
		missing = map[string]any{}
		hardware["missing"] = missing
	}
	sources["models_disk_free_bytes"] = "shutil.disk_usage"
	setDisk := func(pathText string, free any, errReason string) {
		hardware["models_disk_path"], hardware["models_disk_free_bytes"] = pathText, free
		delete(missing, "models_disk_path")
		if errReason == "" {
			delete(missing, "models_disk_free_bytes")
		} else {
			missing["models_disk_free_bytes"] = errReason
		}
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
		if errReason != "" {
			entry["missing"] = errReason
		}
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
		action := "resolve_blocker"
		if asString(recommendation["reason"]) == "no_local_model" {
			action = "provide_local_gguf"
		}
		return []map[string]any{{"action": action, "reason": recommendation["reason"]}}
	}
	return []map[string]any{
		{"action": "configure_and_bind_existing_service", "reason": "live_preflight_required"},
		{"action": "probe", "command": []string{"inferyard", "probe", "--config", "CONFIG.toml"}},
	}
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
	if err != nil {
		return nil, err
	}
	if modelsErr != nil {
		return nil, modelsErr
	}
	rec := Recommend(hardware, models, false)
	attachModelsDisk(hardware, roots, modelPath, asString(asMap(rec["selected"])["model_path"]), diskFreeWithReason, statDeviceID)
	starterRec, plat := RecommendStarter(hardware, models), firstNonBlankText(hardware["platform"], PlatformName())
	report := func(interf any) map[string]any {
		return map[string]any{
			"kind": PreflightKind, "hardware": hardware, "models": models, "recommendation": rec,
			"starter_recommendation": starterRec, "process_interference": interf, "model_requests_sent": 0,
			"platform_capabilities": PlatformCapabilities(plat), "ready_to_run": false, "next_steps": deviceNextSteps(rec),
		}
	}
	if onPreliminary != nil && ctx.Err() == nil {
		onPreliminary(report(nil))
	}
	interfOpts := ProcessInterferenceOptions{
		TotalMemoryBytes:     asInt64Default(hardware["memory_total_bytes"], 0),
		AvailableMemoryBytes: asInt64Default(hardware["memory_available_bytes"], 0),
		LogicalCPUs:          int(asInt64Default(hardware["logical_cpus"], 0)),
	}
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

// InspectDevice runs full device-check.
func InspectDevice(ctx context.Context, opts InspectDeviceOptions) (*DeviceCheckExecution, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.ModelCache != nil {
		ctx = WithGGUFMetaStore(ctx, opts.ModelCache)
	}
	roots := []string{"artifacts"}
	if opts.NoModelsRoots {
		roots = []string{}
	} else if len(opts.ModelsRoots) > 0 {
		roots = append([]string(nil), opts.ModelsRoots...)
	}
	diskPath := opts.DiskPath
	if diskPath == "" {
		base := opts.OutDir
		if base == "" {
			base, _ = os.Getwd()
		}
		diskPath = ExistingAncestor(base)
	}
	report, err := inspectDeviceReportWithHook(ctx, roots, opts.ModelPath, diskPath, opts.OnPreliminary, opts.PreScannedModels)
	if err != nil || ctx.Err() != nil {
		if err == nil {
			err = ctx.Err()
		}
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
		if writeErr == nil {
			if writeErr = os.Mkdir(opts.OutDir, 0o755); writeErr == nil {
				if raw, mErr := canonicaljson.MarshalCompact(report); mErr != nil {
					writeErr = mErr
				} else {
					writeErr = evidence.AtomicBytes(evidence.JoinRaw(opts.OutDir, "device-preflight.json"), raw)
				}
			}
		}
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

// ValidateDevicePreflightDetails verifies the in-process device_preflight.v1 details map.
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
	if m, ok := details["models"].([]map[string]any); ok && m != nil {
	} else if a, ok := details["models"].([]any); ok && a != nil {
	} else {
		return errors.New("invalid device field models")
	}
	for _, k := range []string{"starter_recommendation", "process_interference"} {
		if details[k] != nil && asMap(details[k]) == nil {
			return fmt.Errorf("invalid device field %s", k)
		}
	}
	return nil
}

// Recommend selects an explicit local execution mode for discovered GGUF models.
func Recommend(hardware map[string]any, models []map[string]any, modelLoaded bool) map[string]any {
	return RecommendWithContext(hardware, models, modelLoaded, 0)
}

// RecommendWithContext selects a local execution mode using targetContext for memory estimation when > 0.
func RecommendWithContext(hardware map[string]any, models []map[string]any, modelLoaded bool, targetContext int64) map[string]any {
	var availPtr *int64
	if a, ok := validBytes(hardware["memory_available_bytes"]); ok {
		availPtr = &a
	}
	devices := asMapSlice(asMap(hardware["gpu"])["devices"])
	var metal map[string]any
	if asString(hardware["platform"]) == "Darwin" && hardware["apple_silicon"] == true {
		for _, d := range devices {
			if d["metal_supported"] == true {
				metal = d
				break
			}
		}
	}
	var gpus []map[string]any
	for _, g := range devices {
		_, okF := strictInt(g["memory_free_bytes"])
		_, okT := strictInt(g["memory_total_bytes"])
		if _, hasIdx := g["index"]; (g["vendor"] == nil || asString(g["vendor"]) == "nvidia") && okF && okT && hasIdx {
			gpus = append(gpus, g)
		}
	}
	sort.SliceStable(gpus, func(i, j int) bool {
		return asInt64Default(gpus[i]["memory_free_bytes"], 0) > asInt64Default(gpus[j]["memory_free_bytes"], 0)
	})
	logicalCPUs := asInt64Default(hardware["logical_cpus"], 0)
	if logicalCPUs <= 0 {
		logicalCPUs = 2
	}
	threads, candidates, anyAvail := min(int64(8), max(int64(1), logicalCPUs/2)), []map[string]any{}, false
	for _, model := range models {
		if asString(model["status"]) != "available" {
			continue
		}
		anyAvail = true
		if model["chat_template_available"] == false {
			continue
		}
		size, ctxSize := asInt64Default(model["size_bytes"], 0), targetContext
		if ctxSize <= 0 {
			ctxLen := asInt64Default(model["context_length"], 0)
			if ctxLen <= 0 {
				ctxLen = 4096
			}
			ctxSize = min(int64(8192), ctxLen)
		}
		startup := max(size, 256*MIB)
		arch := catalog.ModelKVArch{
			BlockCount: asInt64Default(model["block_count"], 0), KVHeadCount: asInt64Default(model["head_count_kv"], 0),
			HeadDim: asInt64Default(model["head_dim"], 0), KVElementsPerToken: asInt64Default(model["kv_elements_per_token"], 0),
		}
		if _, _, totalGB, ok := catalog.EstimateModelMemoryWithArch(size, ctxSize, 1.0, arch); ok {
			startup = max(size, int64(totalGB*float64(GIB)))
		}
		gpuEstimate := int64(float64(size)*1.2) + GPUReserve
		if targetContext > 0 {
			gpuEstimate = max(gpuEstimate, startup)
		}
		var availVal int64
		if availPtr != nil {
			availVal = *availPtr
		}
		reserve := max(MinAvailableMemoryBytes, min(8*GIB, availVal-startup-GIB/2))
		needed, freeNeed := startup+reserve, gpuEstimate
		if modelLoaded {
			needed, freeNeed = reserve, GIB/2
		}
		hostFits := availPtr != nil && *availPtr >= needed
		var gpu map[string]any
		for _, g := range gpus {
			if asInt64Default(g["memory_total_bytes"], 0) >= gpuEstimate && asInt64Default(g["memory_free_bytes"], 0) >= freeNeed {
				gpu = g
				break
			}
		}
		mode, modeReason := "blocked", "insufficient_host_memory"
		switch {
		case metal != nil && hostFits:
			mode, modeReason = "metal", "unified_memory_fit_estimate"
		case gpu != nil && hostFits:
			mode, modeReason = "cuda", "gpu_and_memory_fit_estimate"
		case hostFits:
			mode, modeReason = "cpu", "host_memory_fit_estimate"
		case availPtr == nil:
			modeReason = "host_memory_unavailable"
		}
		var gpuIdx, gpuName, estGPUMem any
		if mode == "cuda" {
			gpuIdx, gpuName = gpu["index"], gpu["name"]
		} else if mode == "metal" {
			gpuName = metal["name"]
		}
		if mode != "metal" {
			estGPUMem = gpuEstimate
		}
		candidates = append(candidates, map[string]any{
			"model_path": model["path"], "model_name": model["name"], "mode": mode, "gpu_index": gpuIdx, "gpu_name": gpuName,
			"estimated_gpu_memory_bytes": estGPUMem, "min_available_memory_bytes": reserve, "min_disk_bytes": 5 * GIB,
			"context_size": ctxSize, "threads": threads, "reason": modeReason,
		})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		mi, mj := asString(candidates[i]["mode"]), asString(candidates[j]["mode"])
		ai, aj := mi == "cuda" || mi == "metal", mj == "cuda" || mj == "metal"
		if ai != aj {
			return ai
		}
		if (mi == "blocked") != (mj == "blocked") {
			return mi != "blocked"
		}
		return asString(candidates[i]["model_path"]) < asString(candidates[j]["model_path"])
	})
	var selected map[string]any
	for _, c := range candidates {
		if asString(c["mode"]) != "blocked" {
			selected = c
			break
		}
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
	case availPtr == nil:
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
	status := "blocked"
	var selectedAny any
	if selected != nil {
		status, selectedAny = "recommended", selected
	}
	return map[string]any{
		"status": status, "selected": selectedAny, "reason": reason,
		"candidates": candidates, "limitations": append([]string(nil), recommendationLimitations...),
	}
}

// --- PolyStrata sizing & starter catalog recommendation ---

func strataPackBytes(entry map[string]any, system string, avx512 *bool) int64 {
	if system == "Darwin" {
		return asInt64Default(entry["mac_pack_bytes"], 0)
	}
	size := asInt64Default(entry["arena_bytes"], 0)
	if avx512 != nil && *avx512 {
		size = max(size, asInt64Default(entry["avx512_conversion_bytes"], 0))
	}
	return size
}

// PolystrataModelDiskBytes computes required model disk space for a PolyStrata catalog entry.
func PolystrataModelDiskBytes(entry map[string]any, system string, hasGGUFPath bool, avx512 *bool) int64 {
	isPack := asString(entry["model_format"]) == "strata_pack"
	if hasGGUFPath {
		if isPack {
			return max(GGUFWorkDiskBytes, strataPackBytes(entry, system, avx512)+GGUFHeadroomBytes)
		}
		return GGUFWorkDiskBytes
	}
	if rawMin, exists := entry["min_disk_bytes"]; exists && rawMin != nil {
		return asInt64Default(rawMin, 0)
	}
	download := asInt64Default(entry["download_bytes"], 0)
	if isPack {
		headroom := StrataMTPDiskBytes
		if system == "Darwin" {
			headroom = MacPackHeadroomBytes
		}
		return download + strataPackBytes(entry, system, avx512) + headroom
	}
	return download + asInt64Default(asMap(entry["gguf_sources"])["draft_bytes"], 0) + GGUFHeadroomBytes
}

func PolystrataTotalDiskBytes(entry map[string]any, system string, hasGGUFPath bool, avx512 *bool, runtimeBytes int64) int64 {
	return PolystrataModelDiskBytes(entry, system, hasGGUFPath, avx512) + runtimeBytes
}

// LoadStarterCatalog supplies pack sizing to provisioning preflight.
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
				if art.Sources.Polystrata != nil && (prof.Engine == "strata" || prof.Engine == "strata-poly") {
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
	entry := map[string]any{
		"id": art.ID, "title": art.Title.En, "model_format": firstNonBlankText(art.Format, "gguf"),
		"download_bytes": art.DownloadBytes, "quality_rank": int64(prof.QualityRank),
		"family": ps.Family, "size": firstNonBlankText(ps.Size, art.Quantization), "engine_core": firstNonBlankText(ps.EngineCore, prof.Engine),
	}
	if prof.Platforms != nil {
		entry["platforms"] = cloneAny(prof.Platforms)
	}
	if prof.MinVRAMBytes != nil {
		entry["min_vram_bytes"] = *prof.MinVRAMBytes
	}
	if sz := prof.PolystrataSizing; sz != nil {
		for k, v := range map[string]int64{
			"arena_bytes": sz.ArenaBytes, "ram_needed_bytes": sz.RAMNeededBytes, "mac_resident_bytes": sz.MacResidentBytes,
			"mac_pack_bytes": sz.MacPackBytes, "avx512_conversion_bytes": sz.AVX512ConversionBytes,
		} {
			if v > 0 {
				entry[k] = v
			}
		}
		if sz.VRAMBesideGiB != nil {
			entry["vram_beside_gib"] = *sz.VRAMBesideGiB
		}
	}
	if ps.GGUFSources != nil {
		gs := map[string]any{"huggingface_repo": ps.GGUFSources.HuggingFaceRepo, "filename": ps.GGUFSources.Filename}
		if ps.GGUFSources.DraftBytes != nil {
			gs["draft_bytes"] = *ps.GGUFSources.DraftBytes
		}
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

func AppleMetalGPUSummary(hardware map[string]any) map[string]any {
	if asString(hardware["platform"]) != "Darwin" || hardware["apple_silicon"] != true {
		return nil
	}
	for _, d := range asMapSlice(asMap(hardware["gpu"])["devices"]) {
		if d["metal_supported"] == true {
			var unified any
			if n, ok := validBytes(hardware["memory_total_bytes"]); ok {
				unified = n
			}
			return map[string]any{"vendor": "apple", "name": d["name"], "vram_bytes": nil, "unified_memory_bytes": unified}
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
		var note string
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
		if note != "" {
			notes = append(notes, note)
		}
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
	entries := make([]bestEntry, 0, len(order))
	for _, b := range order {
		entries = append(entries, bestByBackend[b])
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].vram > entries[j].vram || (entries[i].vram == entries[j].vram && entries[i].backend == "cuda" && entries[j].backend != "cuda")
	})
	out := make([]AcceleratorCandidate, len(entries))
	for i, e := range entries {
		out[i] = AcceleratorCandidate{e.backend, e.summary}
	}
	return out, nil
}

func platformSupportsBackend(platformsVal any, system, backend string) (bool, bool) {
	switch p := platformsVal.(type) {
	case map[string][]string:
		return true, slices.Contains(p[system], backend)
	case map[string]any:
		return true, slices.Contains(asStringSlice(p[system]), backend)
	default:
		return false, true
	}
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
	var vramGiB float64
	if vramBytes != nil {
		vramGiB = float64(*vramBytes) / float64(GIB)
	}
	arenaGB := float64(asInt64Default(model["arena_bytes"], 0)) / 1e9
	return arenaGB - min(arenaGB, max(0.0, vramGiB-asFloat64Default(model["vram_beside_gib"], 12.0))*gibToGB) + polyRAMBesideGB
}

func PolystrataFitLevel(backend, engineCore string, ramTotal int64, ramAvailable *int64, estRAM, diskFree, needDisk int64, metalBudget, vram *int64, minVRAM int64, besideGiB float64, polyRAMNeedGB *float64) string {
	if diskFree-needDisk < polyDiskComfortHeadroom || (ramAvailable != nil && *ramAvailable < int64(float64(estRAM)*0.6)) {
		return "tight"
	}
	if backend == "metal" {
		if metalBudget != nil && estRAM > int64(float64(*metalBudget)*0.85) {
			return "tight"
		}
		return "fits"
	}
	if (vram != nil && *vram < minVRAM+pcVRAMComfortHeadroom) ||
		(engineCore == "strata-poly" && ((vram != nil && float64(*vram)/float64(GIB) < besideGiB+3.0) || (polyRAMNeedGB != nil && float64(ramTotal)/1e9 < *polyRAMNeedGB+2.0))) ||
		(engineCore != "strata-poly" && ramTotal < estRAM+pcRAMComfortHeadroom) {
		return "tight"
	}
	return "fits"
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
			estRAM := int64(needGB * 1e9)
			if acc.Backend == "metal" {
				estRAM = asInt64Default(model["mac_resident_bytes"], 0)
			} else if core == "strata" {
				estRAM = asInt64Default(model["ram_needed_bytes"], 0)
			}
			metalBudget := int64(float64(hw.RAMTotalBytes) * macGPUShare)
			if hw.RAMTotalBytes >= macBigRAMBytes {
				metalBudget = min(metalBudget, int64(float64(hw.RAMTotalBytes)*(1.0-macResidentLeaveShare)))
			}
			ramOK := hw.RAMTotalBytes+pcRAMTolerance >= estRAM
			if acc.Backend == "metal" {
				ramOK = estRAM <= metalBudget
			} else if core == "strata-poly" {
				ramOK = float64(hw.RAMTotalBytes)/1e9 >= needGB-polyRAMToleranceGB
			}
			if !ramOK {
				rejects = append(rejects, "insufficient_ram")
				continue
			}
			needDisk := PolystrataTotalDiskBytes(model, hw.Platform, false, avx512, DefaultRuntimeDiskBytes)
			if *hw.DiskFreeBytes < needDisk {
				rejects = append(rejects, "insufficient_disk")
				continue
			}
			fitting = append(fitting, map[string]any{
				"engine": "polystrata", "backend": acc.Backend, "model_id": model["id"], "model_title": model["title"],
				"family": model["family"], "size": model["size"], "engine_core": model["engine_core"], "model_format": model["model_format"],
				"fit_level":                PolystrataFitLevel(acc.Backend, core, hw.RAMTotalBytes, hw.RAMAvailableBytes, estRAM, *hw.DiskFreeBytes, needDisk, &metalBudget, &vram, minVRAM, besideGiB, &needGB),
				"estimated_download_bytes": model["download_bytes"], "_gpu": acc.GPU,
			})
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
	if tier != "" {
		out["tier"] = tier
	}
	return out
}

func blockedStarterResult(reason string, diskFree *int64, notes []string) map[string]any {
	out := map[string]any{
		"definition": StarterDefinition, "status": "blocked", "reason": reason,
		"notes": dedupeStrings(notes), "alternatives": []map[string]any{}, "disk_free_bytes": ptrVal(diskFree),
	}
	for _, field := range blockedNullKeys {
		out[field] = nil
	}
	return out
}

func starterBenchmark(v catalog.RecommendedVariant) map[string]any {
	ev := v.Evidence
	var passed, total any
	if ev.Passed != nil {
		passed = int64(*ev.Passed)
	}
	if ev.Total != nil {
		total = int64(*ev.Total)
	}
	return map[string]any{
		"suite": firstNonBlankText(ev.Suite, "zh-core"), "reasoning_mode": ev.ReasoningMode, "bundle_version": ev.BundleVersion,
		"scorer_version": ev.ScorerVersion, "passed": passed, "total": total, "pass_rate": ptrVal(ev.PassRate),
		"speed_tps": ptrVal(ev.SpeedTPS), "speed_metric": ptrVal(ev.SpeedMetric), "reference_only": v.ReferenceOnly,
		"peak_mem_bytes": ptrVal(ev.PeakMemBytes), "hardware_label": ev.HardwareLabel,
	}
}

func starterGPU(hardware map[string]any, hw catalog.HardwareProfile) map[string]any {
	if hw.Backend == "metal" {
		return AppleMetalGPUSummary(hardware)
	}
	if hw.Backend == "cuda" || hw.Backend == "hip" {
		for _, d := range asMapSlice(asMap(hardware["gpu"])["devices"]) {
			if asInt64Default(d["memory_total_bytes"], 0) == hw.VRAMBytes {
				if hw.Backend == "cuda" {
					return NVIDIAGPUSummary(d, &hw.VRAMBytes)
				}
				return map[string]any{"vendor": "amd", "name": d["name"], "vram_bytes": hw.VRAMBytes}
			}
		}
	}
	return nil
}

// RecommendStarter recommends a starter engine and model from observed hardware.
func RecommendStarter(hardware map[string]any, _ []map[string]any) map[string]any {
	cat, err := loadStarterCatalog()
	if err != nil {
		return blockedStarterResult("catalog_unavailable", nil, nil)
	}
	var diskFree *int64
	var notes []string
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
	var polyFits []map[string]any
	var polyRejects []string
	if len(accs) > 0 && hw.RAMTotalBytes > 0 {
		polyFits, polyRejects = evaluatePolystrata(hardware, cat.polyModels, accs, hw)
	} else if len(accs) > 0 {
		notes = append(notes, "total_memory_unverified")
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
			device := gpu
			if v.Fit.Backend == "cpu" {
				device = nil
			}
			var item map[string]any
			switch v.Engine {
			case "strata", "strata-poly":
				if item = packs[v.ID]; item == nil || asString(item["backend"]) != v.Fit.Backend {
					continue
				}
			case "mlx-lm", "omlx", "vllm":
				if v.Fit.Backend == "metal" && !metalReady {
					continue
				}
			case "ninfer":
				if ninfer == nil {
					continue
				}
				device = ninfer
			}
			if item == nil {
				item = map[string]any{
					"model_id": v.ID, "model_title": v.Title.En, "engine": v.Engine, "backend": v.Fit.Backend, "family": v.Engine,
					"size": nil, "engine_core": nil, "model_format": v.Format, "fit_level": string(v.Fit.Level),
					"estimated_download_bytes": v.DownloadBytes, "_gpu": device,
				}
			}
			item["estimated_ram_bytes"], item["recommended_context"] = v.Fit.MemUsedBytes, v.RecommendedContext
			if v.Evidence != nil {
				item["benchmark"] = starterBenchmark(v)
			}
			if len(v.RecommendedArgs) > 0 {
				item["recommended_args"] = v.RecommendedArgs
			}
			cards[v.ID], selected = item, append(selected, v)
		}
		if len(selected) > 0 {
			fam.Variants = selected
			families = append(families, fam)
		}
	}
	spot := catalog.BuildSpotlight(catalog.RankModels(families, "all"))
	if spot.Primary == nil {
		lowDisk := false
		for _, fam := range snap.Families {
			for _, v := range fam.Variants {
				if v.Fit.ReasonCode == "launch_memory" {
					if v.HardwareFit().UsesVRAMBudget() {
						return blockedStarterResult("insufficient_vram", diskFree, notes)
					}
					return blockedStarterResult("insufficient_host_memory", diskFree, notes)
				}
				lowDisk = lowDisk || v.Fit.ReasonCode == "insufficient_disk"
			}
		}
		if lowDisk || slices.Contains(polyRejects, "insufficient_disk") {
			return blockedStarterResult("insufficient_disk_space", diskFree, notes)
		}
		return blockedStarterResult("insufficient_host_memory", diskFree, notes)
	}

	chosen := cards[spot.Primary.ArtifactID]
	if asString(chosen["engine"]) == "polystrata" {
		if clt := asBoolPtr(hardware["xcode_clt_installed"]); asString(hardware["platform"]) == "Darwin" && hardware["apple_silicon"] == true && clt != nil && !*clt {
			notes = append(notes, "xcode_clt_missing")
		}
		if avx2 := asBoolPtr(asMap(hardware["cpu_features"])["avx2"]); avx2 != nil && !*avx2 {
			notes = append(notes, "cpu_missing_avx2_experimental_build")
		}
		if pf, ok := validBytes(hardware["page_file_total_bytes"]); asString(hardware["platform"]) == "Windows" && ok && pf < 16*GIB {
			notes = append(notes, "windows_page_file_low")
		}
	}
	estRAM := asInt64Default(chosen["estimated_ram_bytes"], 0)
	if hw.RAMAvailableBytes != nil && *hw.RAMAvailableBytes < int64(float64(estRAM)*0.6) {
		notes = append(notes, "host_available_memory_tight")
	}

	alts, tiers := make([]map[string]any, 0, len(spot.SidePicks)), map[string]string{spot.Primary.ArtifactID: "best"}
	for _, pick := range spot.SidePicks {
		item, tier := cards[pick.ArtifactID], "balanced"
		if asInt64Default(item["estimated_ram_bytes"], 0) < estRAM*2/3 {
			tier = "lightweight"
		}
		alts, tiers[pick.ArtifactID] = append(alts, publicStarterItem(item, tier)), tier
	}
	reason := "fallback_llama_cpp_no_compatible_polystrata_gpu"
	switch {
	case asString(chosen["engine"]) == "polystrata":
		reason = "polystrata_hardware_fit"
	case asMap(chosen["benchmark"]) != nil:
		reason = "benchmark_hardware_fit"
	case slices.Contains(polyRejects, "insufficient_disk"):
		reason = "fallback_llama_cpp_insufficient_disk_for_polystrata"
	case slices.Contains(polyRejects, "insufficient_ram"):
		reason = "fallback_llama_cpp_insufficient_ram_for_polystrata"
	case slices.Contains(polyRejects, "insufficient_vram"):
		reason = "fallback_llama_cpp_insufficient_vram_for_polystrata"
	}
	result := publicStarterItem(chosen, "best")
	result["definition"], result["status"], result["disk_free_bytes"] = StarterDefinition, "recommended", *diskFree
	result["reason"], result["gpu"], result["notes"], result["alternatives"] = reason, cloneAny(chosen["_gpu"]), dedupeStrings(notes), alts
	var polyList []map[string]any
	for _, item := range polyFits {
		if id := asString(item["model_id"]); cards[id] != nil {
			polyList = append(polyList, publicStarterItem(cards[id], tiers[id]))
		}
	}
	if len(polyList) > 0 {
		result["polystrata_models"] = polyList
	}
	return result
}
