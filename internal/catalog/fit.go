package catalog

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/engine"
)

const (
	HostMemoryFraction = .75
	GPUMemoryFraction  = .90
)

var (
	versionPartRE    = regexp.MustCompile(`\d+`)
	errNotJSONObject = errors.New("expected JSON object")
	fitTierRanks     = map[FitTier]int{FitOptimal: 4, FitFits: 3, FitTight: 2, FitHybrid: 2}
	llamaKVFactors   = map[string]float64{"q8_0": 0.55, "q4_0": 0.32, "q4_1": 0.32, "iq4_nl": 0.32}
	mlxKVFactors     = map[string]float64{"4": 0.28, "8": 0.55}
)

func EstimateMemoryBytes(downloadBytes int64) int64 { return int64(float64(downloadBytes)*1.2) + GiB }
func DefaultMinDiskBytes(downloadBytes int64) int64 { return int64(float64(downloadBytes)*1.15) + GiB }
func IsFP8CacheDtype(v string) bool                 { return v == "fp8" || v == "fp8_e4m3" || v == "fp8_e5m2" }
func fitRank(level FitTier) int                     { return fitTierRanks[level] }
func asMap(v any) map[string]any                    { m, _ := v.(map[string]any); return m }
func asString(v any) string                         { s, _ := v.(string); return s }
func asBool(v any) bool                             { b, _ := v.(bool); return b }

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}
func copyStringsOrEmpty(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return slices.Clone(in)
}
func roundMemoryGB(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return math.Round(v*100) / 100
}
func memRatio(estMem, capBytes int64) float64 {
	if capBytes <= 0 {
		return 1.0
	}
	return math.RoundToEven(min(float64(estMem)/float64(capBytes), 1.0)*1000) / 1000
}
func nowUTC(fn func() time.Time) time.Time {
	if fn == nil {
		return time.Now().UTC()
	}
	return fn().UTC()
}

func ExtractHardwareProfile(snapshotJSON []byte) HardwareProfile {
	if doc, err := decodeJSONObjectUseNumber(bytes.TrimSpace(snapshotJSON)); err == nil {
		return ExtractHardwareProfileFromMap(doc)
	}
	return HardwareProfile{Platform: "Unknown", Backend: "cpu"}
}

func ExtractHardwareProfileFromMap(doc map[string]any) HardwareProfile {
	hw := unwrapHardwareDoc(doc)
	system, mem, storage := asString(hw["platform"]), asMap(hw["memory"]), asMap(hw["storage"])
	ramTotal := derefInt64(firstBytes(true, hw["memory_total_bytes"], mem["total_bytes"]))
	devices := mapSlice(asMap(hw["gpu"])["devices"])
	backend, vramBytes, gpuLabel, ok := detectAppleMetal(hw, devices, system, ramTotal)
	var freeVRAM *int64
	if !ok {
		backend, vramBytes, gpuLabel, freeVRAM = detectDiscreteGPU(devices)
	}
	return HardwareProfile{
		cpuLabel: asString(hw["cpu_model"]), Platform: cmp.Or(system, "Unknown"), Backend: backend,
		OSVersion:     strings.TrimSpace(asString(hw["os_version"])),
		RAMTotalBytes: ramTotal, RAMAvailableBytes: firstBytes(false, hw["memory_available_bytes"], mem["available_bytes"]),
		VRAMBytes: vramBytes, VRAMAvailableBytes: freeVRAM, GPULabel: gpuLabel,
		DiskFreeBytes: firstNonnegInt(hw["models_disk_free_bytes"], hw["disk_free_bytes"], storage["models_disk_free_bytes"], storage["disk_free_bytes"]),
	}
}

func DetectLocalHardware(diskPath string) HardwareProfile {
	p := strings.TrimSpace(diskPath)
	if p == "" {
		cwd, _ := os.Getwd()
		p = cmp.Or(cwd, ".")
	}
	return detectLocalHardwarePlatform(p)
}

func probeNVIDIAGPU() (int64, string, bool) {
	query := func(fields string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu="+fields, "--format=csv,noheader,nounits").Output()
		return string(out), err
	}
	out, err := query("name,memory.total,compute_cap")
	hasCap := err == nil
	if err != nil {
		if out, err = query("name,memory.total"); err != nil {
			return 0, "", false
		}
	}
	var bestVRAM int64
	var bestName string
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) < 2 {
			continue
		}
		mib, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err != nil || mib <= 0 || (hasCap && len(parts) >= 3 && strings.TrimSpace(parts[2]) != "" &&
			!isEligibleNVIDIA(map[string]any{"compute_capability": strings.TrimSpace(parts[2])})) {
			continue
		}
		if b := int64(mib * 1024 * 1024); b > bestVRAM {
			bestVRAM, bestName = b, strings.TrimSpace(parts[0])
		}
	}
	if bestVRAM <= 0 {
		return 0, "", false
	}
	return bestVRAM, cmp.Or(bestName, "NVIDIA GPU"), true
}

func unwrapHardwareDoc(doc map[string]any) map[string]any {
	if hw := asMap(doc["hardware"]); len(hw) > 0 {
		return hw
	}
	if hw := asMap(asMap(doc["details"])["hardware"]); len(hw) > 0 {
		return hw
	}
	return doc
}
func parseVersion(raw any, limit int) []int {
	matches := versionPartRE.FindAllString(strings.TrimSpace(asString(raw)), limit)
	if len(matches) == 0 {
		return nil
	}
	out := make([]int, len(matches))
	for i, part := range matches {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil
		}
		out[i] = n
	}
	return out
}
func isEligibleNVIDIA(dev map[string]any) bool {
	capVer := parseVersion(dev["compute_capability"], 3)
	return capVer == nil || (len(capVer) >= 2 && slices.Compare(capVer[:2], []int{MinNVIDIAComputeMajor, MinNVIDIAComputeMinor}) >= 0)
}

func detectAppleMetal(hw map[string]any, devices []map[string]any, system string, ramTotal int64) (string, int64, string, bool) {
	if system != "Darwin" {
		return "", 0, "", false
	}
	name, found := "", false
	for _, onlyMetal := range []bool{true, false} {
		if onlyMetal && !asBool(hw["apple_silicon"]) {
			continue
		}
		for _, dev := range devices {
			if asBool(dev["metal_supported"]) || (!onlyMetal && strings.ToLower(asString(dev["vendor"])) == "apple") {
				name, found = asString(dev["name"]), true
				break
			}
		}
		if found {
			break
		}
	}
	if osVer := parseVersion(hw["os_version"], 3); !found || (osVer != nil && slices.Compare(osVer, []int{MinMacOSMetalMajor, MinMacOSMetalMinor}) < 0) {
		return "", 0, "", false
	}
	return "metal", int64(float64(ramTotal) * 0.75), cmp.Or(name, "Apple Silicon"), true
}

func detectDiscreteGPU(devices []map[string]any) (string, int64, string, *int64) {
	var free *int64
	backend, vramBytes, gpuLabel := "cpu", int64(0), ""
	for _, dev := range devices {
		vram, ok := validBytes(dev["memory_total_bytes"])
		if !ok || vram <= 0 || vram <= vramBytes {
			continue
		}
		if vendor := strings.ToLower(asString(dev["vendor"])); vendor == "nvidia" && isEligibleNVIDIA(dev) {
			backend, vramBytes, gpuLabel, free = "cuda", vram, cmp.Or(asString(dev["name"]), "NVIDIA GPU"), firstNonnegInt(dev["memory_free_bytes"])
		} else if vendor == "amd" && backend != "cuda" {
			backend, vramBytes, gpuLabel, free = "hip", vram, cmp.Or(asString(dev["name"]), "AMD GPU"), firstNonnegInt(dev["memory_free_bytes"])
		}
	}
	return backend, vramBytes, gpuLabel, free
}

func decodeJSONUseNumber(raw []byte) (any, error) {
	return jsonschema.UnmarshalJSON(bytes.NewReader(raw))
}
func decodeJSONObjectUseNumber(raw []byte) (map[string]any, error) {
	val, err := decodeJSONUseNumber(raw)
	if err != nil {
		return nil, err
	}
	if doc := asMap(val); doc != nil {
		return doc, nil
	}
	return nil, errNotJSONObject
}
func readJSONObject(filePath string) (map[string]any, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	return decodeJSONObjectUseNumber(raw)
}
func readJSONObjectFile(filePath string) map[string]any {
	if !isRegularFile(filePath) {
		return nil
	}
	doc, _ := readJSONObject(filePath)
	return doc
}
func marshalIndentedJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
func writeJSONAtomic(dest string, v any) error {
	raw, err := marshalIndentedJSON(v)
	if err != nil {
		return err
	}
	return writeFileAtomic(dest, raw)
}

func validBytes(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil && n >= 0
	case int64:
		return x, x >= 0
	case int:
		return int64(x), x >= 0
	case float64:
		return int64(x), x >= 0 && !math.IsInf(x, 0) && !math.IsNaN(x) && math.Trunc(x) == x
	}
	return 0, false
}

func firstBytes(posOnly bool, values ...any) *int64 {
	for _, v := range values {
		if n, ok := validBytes(v); ok && (!posOnly || n > 0) {
			return &n
		}
	}
	return nil
}
func firstNonnegInt(values ...any) *int64 {
	for _, v := range values {
		if n := optInt64(v); n != nil && *n >= 0 {
			return n
		}
	}
	return nil
}
func mapSlice(v any) []map[string]any {
	if rows, ok := v.([]map[string]any); ok {
		return rows
	}
	raw, _ := v.([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func optFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

func optInt64(v any) *int64 {
	switch x := v.(type) {
	case int:
		n := int64(x)
		return &n
	case int64:
		return &x
	case json.Number:
		if n, err := strconv.ParseInt(string(x), 10, 64); err == nil {
			return &n
		}
	}
	if f, ok := optFloat64(v); ok {
		n := int64(f)
		return &n
	}
	return nil
}

type fitContext struct {
	system, backend                                                          string
	ramTotal, vramBytes, estMem, minRAM, minDisk, minVRAM, maxVRAM, capBytes int64
	diskFree                                                                 *int64
	ratio                                                                    float64
	isHybrid                                                                 bool
}

func (c fitContext) result(level FitTier, reasonCode string, reasonBytes *int64, reasonText string) FitResult {
	return FitResult{
		Level: level, Backend: c.backend, ReasonCode: reasonCode, ReasonBytes: reasonBytes, ReasonText: reasonText,
		MemUsedBytes: c.estMem, MemCapBytes: c.capBytes, MemRatio: c.ratio,
	}
}

func buildFitContext(art RawArtifact, profile RawProfile, hw HardwareProfile) fitContext {
	backend, eng := cmp.Or(hw.Backend, "cpu"), cmp.Or(profile.Engine, "llama-cpp")
	caps, _ := engine.CapabilitiesOf(eng)
	isHybrid := caps.SupportsCustomSizing
	estMem, capBytes := cmp.Or(profile.EstimatedMemBytes, EstimateMemoryBytes(art.DownloadBytes)), hw.VRAMBytes
	if isHybrid || backend == "cpu" {
		capBytes = hw.RAMTotalBytes
	}
	return fitContext{
		system: hw.Platform, backend: backend, ramTotal: hw.RAMTotalBytes, vramBytes: hw.VRAMBytes,
		diskFree: hw.DiskFreeBytes, estMem: estMem, minRAM: cmp.Or(profile.MinRAMBytes, estMem),
		minDisk: cmp.Or(profile.MinDiskBytes, DefaultMinDiskBytes(art.DownloadBytes)),
		minVRAM: derefInt64(profile.MinVRAMBytes), maxVRAM: derefInt64(profile.MaxVRAMBytes),
		capBytes: capBytes, ratio: memRatio(estMem, capBytes), isHybrid: isHybrid,
	}
}

func inferDefaultPlatforms(artPlatform string) map[string][]string {
	switch plat := strings.ToLower(strings.TrimSpace(artPlatform)); {
	case strings.HasPrefix(plat, "darwin"):
		return map[string][]string{"Darwin": {"metal"}}
	case strings.HasPrefix(plat, "linux"):
		return map[string][]string{"Linux": {"cuda", "hip", "rocm", "cpu"}}
	case strings.HasPrefix(plat, "windows"):
		return map[string][]string{"Windows": {"cuda", "hip", "rocm", "cpu"}}
	}
	return nil
}

func applyPlatformGate(art RawArtifact, profile RawProfile, ctx fitContext) (fitContext, *FitResult) {
	platforms := profile.Platforms
	if len(platforms) == 0 {
		if platforms = inferDefaultPlatforms(art.Platform); len(platforms) == 0 {
			return ctx, nil
		}
	}
	allowed := platforms[ctx.system]
	if len(allowed) == 0 {
		res := ctx.result(FitIncompatible, "platform_unsupported", nil, strings.Join(slices.Sorted(maps.Keys(platforms)), "/"))
		return ctx, &res
	}
	if slices.ContainsFunc(allowed, func(a string) bool {
		return a == ctx.backend || (a == "rocm" && ctx.backend == "hip") || (a == "hip" && ctx.backend == "rocm")
	}) {
		return ctx, nil
	}
	if slices.Contains(allowed, "cpu") && !ctx.isHybrid {
		ctx.backend, ctx.capBytes, ctx.ratio = "cpu", ctx.ramTotal, memRatio(ctx.estMem, ctx.ramTotal)
		return ctx, nil
	}
	res := ctx.result(FitIncompatible, "backend_unsupported", nil, strings.Join(allowed, "/"))
	return ctx, &res
}

func evaluateHybridFit(profile RawProfile, ctx fitContext) FitResult {
	var sizing PolystrataSizing
	if profile.PolystrataSizing != nil {
		sizing = *profile.PolystrataSizing
	}
	if ctx.system == "Darwin" {
		macRes := cmp.Or(sizing.MacResidentBytes, ctx.estMem)
		if ctx.ramTotal <= 0 || macRes > int64(float64(ctx.ramTotal)*HostMemoryFraction) {
			need := int64(float64(macRes) / HostMemoryFraction)
			return ctx.result(FitIncompatible, "insufficient_ram", &need, "")
		}
		return ctx.result(FitHybrid, "hybrid_offload", nil, "")
	}
	needVRAM, needRAM := ctx.minVRAM, cmp.Or(sizing.RAMNeededBytes, ctx.minRAM)
	if needVRAM > 0 && ctx.vramBytes+VRAMTolerance < needVRAM {
		return ctx.result(FitIncompatible, "insufficient_vram", &needVRAM, "")
	}
	if ctx.ramTotal > 0 && ctx.ramTotal+HybridPCExtraRAMTolerance < needRAM {
		return ctx.result(FitIncompatible, "insufficient_ram", &needRAM, "")
	}
	return ctx.result(FitHybrid, "hybrid_offload", nil, "")
}

func scoreGPUHeadroomTier(capBytes, estMem int64) (FitTier, string) {
	switch {
	case capBytes >= int64(float64(estMem)*1.35):
		return FitOptimal, "optimal_headroom"
	case capBytes >= int64(float64(estMem)*1.05):
		return FitFits, "fits_recommended_context"
	case capBytes >= int64(float64(estMem)*0.90):
		return FitTight, "tight_memory"
	}
	return FitIncompatible, "insufficient_vram"
}
func scoreCPUHeadroomTier(capBytes, estMem int64) (FitTier, string) {
	if capBytes >= int64(float64(estMem)*1.4) {
		return FitFits, "cpu_runs"
	}
	return FitTight, "tight_memory"
}
func profileArgsForBackend(profile RawProfile, backend string) []string {
	if backend == "cpu" {
		return copyStringsOrEmpty(profile.CPURecommendedArgs)
	}
	if profile.RecommendedArgsBackends != nil && !slices.Contains(profile.RecommendedArgsBackends, backend) {
		return []string{}
	}
	return copyStringsOrEmpty(profile.RecommendedArgs)
}

func evaluateStandardFit(ctx fitContext) FitResult {
	switch {
	case ctx.minVRAM > 0 && ctx.backend != "cpu" && ctx.vramBytes+VRAMTolerance < ctx.minVRAM:
		return ctx.result(FitIncompatible, "insufficient_vram", &ctx.minVRAM, "")
	case ctx.ramTotal > 0 && ctx.ramTotal < ctx.minRAM:
		return ctx.result(FitIncompatible, "insufficient_ram", &ctx.minRAM, "")
	case ctx.maxVRAM > 0 && ctx.vramBytes > ctx.maxVRAM:
		return ctx.result(FitFits, "smaller_tier_available", nil, "")
	case ctx.backend == "cpu":
		tier, reason := scoreCPUHeadroomTier(ctx.capBytes, ctx.estMem)
		return ctx.result(tier, reason, nil, "")
	}
	tier, reason := scoreGPUHeadroomTier(ctx.capBytes, ctx.estMem)
	if tier == FitIncompatible {
		need := max(ctx.estMem, ctx.minVRAM)
		return ctx.result(tier, reason, &need, "")
	}
	return ctx.result(tier, reason, nil, "")
}

func checkEngineHardwareGate(eng string, hw HardwareProfile, fit FitResult) (FitResult, bool) {
	hwSpec, ok := engine.HardwareOf(eng)
	if !ok || !hwSpec.AppleSiliconOnly {
		return fit, true
	}
	if hw.Platform != "Darwin" {
		fit.Level, fit.ReasonCode, fit.ReasonText = FitIncompatible, "platform_unsupported", "Darwin"
		return fit, false
	}
	if cmp.Or(fit.Backend, hw.Backend) != "metal" {
		fit.Level, fit.ReasonCode, fit.ReasonText = FitIncompatible, "backend_unsupported", "metal"
		return fit, false
	}
	chipBrand := cmp.Or(hw.cpuLabel, hw.GPULabel)
	if reason, detail := hwSpec.DarwinHardwareIncompatReason(hw.OSVersion, chipBrand, false); reason != "" {
		fit.Level, fit.ReasonCode, fit.ReasonText = FitIncompatible, reason, detail
		return fit, false
	}
	return fit, true
}

func EvaluateArtifactFit(art RawArtifact, profile RawProfile, hw HardwareProfile) FitResult {
	gated, rejected := applyPlatformGate(art, profile, buildFitContext(art, profile, hw))
	if rejected != nil {
		return *rejected
	}
	if fit, ok := checkEngineHardwareGate(cmp.Or(profile.Engine, "llama-cpp"), hw, gated.result(FitFits, "", nil, "")); !ok {
		return fit
	}
	if gated.diskFree != nil && *gated.diskFree < gated.minDisk {
		return gated.result(FitIncompatible, "insufficient_disk", &gated.minDisk, "")
	}
	if gated.isHybrid {
		if free := hw.VRAMAvailableBytes; free != nil && *free >= 0 {
			gated.vramBytes = min(gated.vramBytes, *free)
		}
		return evaluateHybridFit(profile, gated)
	}
	return evaluateStandardFit(gated)
}

func ClassifyArtifactFit(hw HardwareProfile, sizeBytes int64) FitTier {
	if sizeBytes <= 0 || (hw.VRAMBytes <= 0 && hw.RAMTotalBytes <= 0) {
		return ""
	}
	estMem := EstimateMemoryBytes(sizeBytes)
	if hw.Backend == "cpu" || hw.VRAMBytes <= 0 {
		if hw.RAMTotalBytes < estMem {
			return FitIncompatible
		}
		tier, _ := scoreCPUHeadroomTier(hw.RAMTotalBytes, estMem)
		return tier
	}
	if hw.RAMTotalBytes > 0 && hw.RAMTotalBytes < estMem {
		return FitIncompatible
	}
	if tier, _ := scoreGPUHeadroomTier(hw.VRAMBytes, estMem); tier != FitIncompatible {
		return tier
	}
	if hw.Backend != "metal" && hw.RAMTotalBytes >= estMem {
		return FitHybrid
	}
	return FitIncompatible
}

type ModelKVArch struct {
	BlockCount, KVHeadCount, HeadDim, KVElementsPerToken int64
}

func (a ModelKVArch) Complete() bool {
	return a.KVElementsPerToken > 0 || (a.BlockCount > 0 && a.KVHeadCount > 0 && a.HeadDim > 0)
}

func EstimateModelWeightsAndKVGBWithArch(modelGB float64, contextSize int64, kvFactor float64, arch ModelKVArch) (weightsGB, kvGB float64) {
	if modelGB <= 0 {
		return 0, 0
	}
	if kvFactor <= 0 {
		kvFactor = 1.0
	}
	weights := roundMemoryGB(modelGB * 1.15)
	if arch.Complete() && contextSize > 0 {
		kvElems := float64(arch.KVElementsPerToken)
		if kvElems <= 0 {
			kvElems = 2.0 * float64(arch.BlockCount) * float64(arch.KVHeadCount) * float64(arch.HeadDim)
		}
		return weights, roundMemoryGB(kvElems * float64(contextSize) * 2.0 * kvFactor / float64(GiB))
	}
	if contextSize <= 0 {
		contextSize = 4096
	}
	return weights, roundMemoryGB((float64(contextSize) / 8192.0) * max(modelGB*0.08, 0.25) * kvFactor)
}

func EstimateModelMemoryWithArch(sizeBytes, contextSize int64, kvFactor float64, arch ModelKVArch) (weightsGB, kvGB, totalGB float64, ok bool) {
	if sizeBytes <= 0 {
		return 0, 0, 0, false
	}
	weights, kv := EstimateModelWeightsAndKVGBWithArch(float64(sizeBytes)/float64(GiB), contextSize, kvFactor, arch)
	return weights, kv, roundMemoryGB(max(0.1, weights+kv)), true
}
func EstimateModelWeightsAndKVGB(sizeBytes, contextSize int64, kvFactor float64) (weightsGB, kvGB, totalGB float64, ok bool) {
	return EstimateModelMemoryWithArch(sizeBytes, contextSize, kvFactor, ModelKVArch{})
}

func ExtraArgsKVFactor(family string, extraArgs []string) float64 {
	readFlag := func(names ...string) string {
		val := ""
		for i := 0; i < len(extraArgs); i++ {
			for _, n := range names {
				if extraArgs[i] == n && i+1 < len(extraArgs) {
					val, i = extraArgs[i+1], i+1
					break
				}
				if after, ok := strings.CutPrefix(extraArgs[i], n+"="); ok {
					val = after
					break
				}
			}
		}
		return strings.TrimSpace(val)
	}
	switch strings.TrimSpace(family) {
	case "", "llama-cpp":
		factor := (cmp.Or(llamaKVFactors[strings.ToLower(readFlag("-ctk", "--cache-type-k"))], 1.0) +
			cmp.Or(llamaKVFactors[strings.ToLower(readFlag("-ctv", "--cache-type-v"))], 1.0)) / 2.0
		if np, err := strconv.Atoi(readFlag("-np", "--parallel")); err == nil && np > 1 {
			factor *= 1.0 + min(float64(np-1), 7.0)*0.22
		}
		return factor
	case "vllm":
		if IsFP8CacheDtype(strings.ToLower(readFlag("--kv-cache-dtype"))) {
			return 0.55
		}
	case "mlx-lm":
		return cmp.Or(mlxKVFactors[readFlag("--kv-bits")], 1.0)
	}
	return 1.0
}

func (v RecommendedVariant) HardwareFit() FitResult {
	if v.profileFit != nil {
		return *v.profileFit
	}
	return v.Fit
}
func (v RecommendedVariant) HardwareFitForInstalled(installed bool) FitResult {
	if installed && v.installedProfileFit != nil {
		return *v.installedProfileFit
	}
	return v.HardwareFit()
}
func (fit FitResult) UsesVRAMBudget() bool {
	return fit.Level != FitHybrid && (fit.Backend == "cuda" || fit.Backend == "hip" || fit.Backend == "rocm")
}

func WithLaunchBudget(fit FitResult, estimatedGB, remainingGB float64, known bool) FitResult {
	if estimatedGB <= 0 || fit.Level == FitIncompatible {
		return fit
	}
	fit.MemUsedBytes = int64(estimatedGB * float64(GiB))
	if known {
		fit.MemCapBytes = int64(remainingGB * float64(GiB))
	}
	fit.MemRatio = memRatio(fit.MemUsedBytes, fit.MemCapBytes)
	if known && estimatedGB > remainingGB {
		fit.Level, fit.ReasonCode = FitIncompatible, "launch_memory"
	} else if fit.MemRatio >= .85 && fit.Level != FitHybrid {
		fit.Level, fit.ReasonCode = FitTight, "tight_memory"
	}
	return fit
}

func EstimateCalibratedModelMemoryGB(downloadBytes, calibratedMemBytes, baseContext, targetContext int64, baseKVFactor, targetKVFactor float64) (weightsGB, kvGB, totalGB float64, ok bool) {
	if calibratedMemBytes <= 0 || (downloadBytes > 0 && calibratedMemBytes < downloadBytes) {
		return 0, 0, 0, false
	}
	baseGB := roundMemoryGB(float64(calibratedMemBytes) / float64(GiB))
	baseCtx := cmp.Or(baseContext, defaultRecommendedContext)
	targetCtx := cmp.Or(targetContext, baseCtx)
	if baseKVFactor <= 0 {
		baseKVFactor = 1.0
	}
	if targetKVFactor <= 0 {
		targetKVFactor = baseKVFactor
	}
	sizeBytes := cmp.Or(downloadBytes, calibratedMemBytes)
	_, baseKV, heuristicBaseTotal, _ := EstimateModelWeightsAndKVGB(sizeBytes, baseCtx, baseKVFactor)
	if downloadBytes > 0 && heuristicBaseTotal > 0 && baseGB > heuristicBaseTotal {
		return 0, 0, 0, false
	}
	_, targetKV, _, _ := EstimateModelWeightsAndKVGB(sizeBytes, targetCtx, targetKVFactor)
	minGB := roundMemoryGB(float64(downloadBytes) / float64(GiB))
	total := baseGB
	if targetCtx != baseCtx || math.Abs(targetKVFactor-baseKVFactor) >= 1e-6 {
		total = roundMemoryGB(max(0.1, max(minGB, baseGB+targetKV-baseKV)))
	}
	kv := targetKV
	if kv > total {
		kv = roundMemoryGB(max(0, total-minGB))
	}
	weights := roundMemoryGB(max(0, total-kv))
	return weights, kv, total, true
}

func (v RecommendedVariant) EstimatedLaunchGBFor(contextSize int64, kvFactor float64) float64 {
	fit := v.HardwareFit()
	if fit.ReasonCode == "insufficient_disk" && v.installedProfileFit != nil {
		fit = *v.installedProfileFit
	}
	if fit.Level == FitHybrid {
		resident := float64(fit.MemUsedBytes) / float64(GiB)
		if v.profileContext > 0 && contextSize > v.profileContext {
			_, base, _, _ := EstimateModelWeightsAndKVGB(fit.MemUsedBytes, v.profileContext, 1)
			_, target, _, _ := EstimateModelWeightsAndKVGB(fit.MemUsedBytes, contextSize, 1)
			resident = roundMemoryGB(resident + target - base)
		}
		return resident
	}
	if _, _, total, ok := EstimateCalibratedModelMemoryGB(
		v.DownloadBytes, v.profileEstimatedMem, v.profileContext, contextSize,
		ExtraArgsKVFactor(v.Engine, v.RecommendedArgs), kvFactor,
	); ok {
		return total
	}
	if kvFactor <= 0 {
		kvFactor = 1.0
	}
	_, _, total, _ := EstimateModelWeightsAndKVGB(v.DownloadBytes, contextSize, kvFactor)
	return total
}

func (v RecommendedVariant) EstimatedLaunchGB() float64 {
	return v.EstimatedLaunchGBFor(v.RecommendedContext, ExtraArgsKVFactor(v.Engine, v.RecommendedArgs))
}

func (v RecommendedVariant) WithHardwareBudget(hw HardwareProfile) RecommendedVariant {
	fit := v.HardwareFit()
	if fit.Level == FitIncompatible {
		return v
	}
	pool := memoryPool(hw.RAMTotalBytes, hw.RAMAvailableBytes, true, hw.Backend == "metal" || hw.Backend == "cpu")
	if fit.UsesVRAMBudget() {
		pool = memoryPool(hw.VRAMBytes, hw.VRAMAvailableBytes, false, false)
	}
	v.profileFit, v.Fit = &fit, WithLaunchBudget(fit, v.EstimatedLaunchGB(), pool.CapGB, pool.Known)
	return v
}

type MemoryPool struct {
	TotalGB, AvailableGB, CapGB, SnapshotFreeGB float64
	HasSnapshotFree, Unified, UsingHostPool     bool
	Known                                       bool
}

func memoryPool(total int64, free *int64, host, unified bool) MemoryPool {
	fraction := GPUMemoryFraction
	if host {
		fraction = HostMemoryFraction
	}
	if total <= 0 {
		if free == nil || *free < 0 {
			return MemoryPool{}
		}
		total, fraction = *free, 1
	}
	gb := float64(total) / float64(GiB)
	capGB := roundMemoryGB(gb * fraction)
	pool := MemoryPool{TotalGB: roundMemoryGB(gb), CapGB: capGB, AvailableGB: capGB, UsingHostPool: host, Unified: unified, Known: true}
	if free != nil && *free >= 0 {
		pool.HasSnapshotFree, pool.SnapshotFreeGB = true, roundMemoryGB(float64(*free)/float64(GiB))
		pool.AvailableGB = min(pool.SnapshotFreeGB, capGB)
	}
	return pool
}

type memorySnapshot struct {
	AppleSilicon bool   `json:"apple_silicon"`
	Total        int64  `json:"memory_total_bytes"`
	Available    *int64 `json:"memory_available_bytes"`
	GPU          struct {
		Devices []struct {
			Kind  string `json:"memory_kind"`
			Total int64  `json:"memory_total_bytes"`
			Free  *int64 `json:"memory_free_bytes"`
		} `json:"devices"`
	} `json:"gpu"`
}

func LaunchMemoryPools(snapshot []byte) (host, primary MemoryPool) {
	var doc struct {
		memorySnapshot
		Hardware *memorySnapshot `json:"hardware"`
	}
	if json.Unmarshal(snapshot, &doc) != nil {
		return MemoryPool{}, MemoryPool{}
	}
	hw := doc.memorySnapshot
	if doc.Hardware != nil {
		hw = *doc.Hardware
	}
	var gpu MemoryPool
	if !hw.AppleSilicon {
		var total, free int64
		var avail *int64
		for _, d := range hw.GPU.Devices {
			if d.Kind != "shared_host" {
				total += max(0, d.Total)
				if d.Free != nil && *d.Free >= 0 {
					free += *d.Free
					avail = &free
				}
			}
		}
		if total > 0 {
			gpu = memoryPool(total, avail, false, false)
		}
	}
	host = memoryPool(hw.Total, hw.Available, true, !gpu.Known)
	if gpu.Known {
		return host, gpu
	}
	return host, host
}
