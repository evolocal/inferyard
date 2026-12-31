package catalog

import (
	"math"
	"slices"
	"testing"
)

func TestDeriveDeviceCapabilityTiers(t *testing.T) {
	m1 := DeriveDeviceCapability(HardwareProfile{
		Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true,
		RAMTotalBytes: 8 * GiB, VRAMBytes: 6 * GiB, GPULabel: "Apple M1", LogicalCPUs: 8, GPUCores: 8,
	})
	m4Pro := DeriveDeviceCapability(HardwareProfile{
		Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true,
		RAMTotalBytes: 48 * GiB, VRAMBytes: 36 * GiB, GPULabel: "Apple M4 Pro", LogicalCPUs: 14, GPUCores: 20,
	})
	m4Max := DeriveDeviceCapability(HardwareProfile{
		Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true,
		RAMTotalBytes: 128 * GiB, VRAMBytes: 96 * GiB, GPULabel: "Apple M4 Max", LogicalCPUs: 16, GPUCores: 40,
	})
	m3Ultra := DeriveDeviceCapability(HardwareProfile{
		Platform: "Darwin", Backend: "metal", OSVersion: "26.4", AppleSilicon: true,
		RAMTotalBytes: 256 * GiB, VRAMBytes: 192 * GiB, GPULabel: "Apple M3 Ultra", LogicalCPUs: 32, GPUCores: 80,
	})
	if !(m1.BandwidthGBs < m4Pro.BandwidthGBs && m4Pro.BandwidthGBs < m4Max.BandwidthGBs && m4Max.BandwidthGBs < m3Ultra.BandwidthGBs) {
		t.Fatalf("expected strictly increasing Apple Silicon bandwidths, got m1=%.0f m4pro=%.0f m4max=%.0f m3ultra=%.0f",
			m1.BandwidthGBs, m4Pro.BandwidthGBs, m4Max.BandwidthGBs, m3Ultra.BandwidthGBs)
	}
	if !(m1.TargetQuantBits < m4Pro.TargetQuantBits && m4Pro.TargetQuantBits < m4Max.TargetQuantBits && m4Max.TargetQuantBits < m3Ultra.TargetQuantBits) {
		t.Fatalf("expected strictly increasing Apple Silicon target quant bits, got m1=%.1f m4pro=%.1f m4max=%.1f m3ultra=%.1f",
			m1.TargetQuantBits, m4Pro.TargetQuantBits, m4Max.TargetQuantBits, m3Ultra.TargetQuantBits)
	}
	if m1.InteractiveSpeedFloorTPS >= m4Pro.InteractiveSpeedFloorTPS {
		t.Fatalf("expected low-bandwidth M1 speed floor (%.1f) below M4 Pro (%.1f)", m1.InteractiveSpeedFloorTPS, m4Pro.InteractiveSpeedFloorTPS)
	}

	rtx4060 := DeriveDeviceCapability(HardwareProfile{
		Platform: "Windows", Backend: "cuda", RAMTotalBytes: 16 * GiB, VRAMBytes: 8 * GiB, GPULabel: "NVIDIA GeForce RTX 4060 Laptop GPU",
	})
	rtx4090 := DeriveDeviceCapability(HardwareProfile{
		Platform: "Linux", Backend: "cuda", RAMTotalBytes: 64 * GiB, VRAMBytes: 24 * GiB, GPULabel: "NVIDIA GeForce RTX 4090",
	})
	a100 := DeriveDeviceCapability(HardwareProfile{
		Platform: "Linux", Backend: "cuda", RAMTotalBytes: 256 * GiB, VRAMBytes: 80 * GiB, GPULabel: "NVIDIA A100-SXM4-80GB",
	})
	rx7900 := DeriveDeviceCapability(HardwareProfile{
		Platform: "Linux", Backend: "rocm", RAMTotalBytes: 64 * GiB, VRAMBytes: 24 * GiB, GPULabel: "AMD Radeon RX 7900 XTX",
	})
	if rtx4060.AcceleratorKind != AcceleratorDiscreteGPU || rx7900.Backend != "hip" {
		t.Fatalf("unexpected discrete GPU classification: 4060=%+v rx7900=%+v", rtx4060, rx7900)
	}
	if !(rtx4060.BandwidthGBs < rtx4090.BandwidthGBs && rtx4090.BandwidthGBs < a100.BandwidthGBs) {
		t.Fatalf("expected GPU bandwidth progression, got 4060=%.0f 4090=%.0f a100=%.0f",
			rtx4060.BandwidthGBs, rtx4090.BandwidthGBs, a100.BandwidthGBs)
	}

	avx512 := true
	laptopCPU := DeriveDeviceCapability(HardwareProfile{
		Platform: "Windows", Backend: "cpu", RAMTotalBytes: 16 * GiB, CPUModel: "Intel Core i7-1255U", LogicalCPUs: 12,
	})
	epycCPU := DeriveDeviceCapability(HardwareProfile{
		Platform: "Linux", Backend: "cpu", RAMTotalBytes: 128 * GiB, CPUModel: "AMD EPYC 9654", LogicalCPUs: 96, AVX512: &avx512,
	})
	if laptopCPU.AcceleratorKind != AcceleratorCPU || epycCPU.BandwidthGBs <= laptopCPU.BandwidthGBs*2 {
		t.Fatalf("expected EPYC CPU bandwidth (%.1f) well above laptop CPU (%.1f)", epycCPU.BandwidthGBs, laptopCPU.BandwidthGBs)
	}
	if laptopCPU.InteractiveSpeedFloorTPS >= epycCPU.InteractiveSpeedFloorTPS {
		t.Fatalf("expected laptop CPU speed floor (%.1f) below EPYC server (%.1f)", laptopCPU.InteractiveSpeedFloorTPS, epycCPU.InteractiveSpeedFloorTPS)
	}
}

func TestParseModelTraitsAndSpeedEstimation(t *testing.T) {
	total, active, moe := ParseParamsBillions("35B-A3B", nil)
	if total != 35 || active != 3 || !moe {
		t.Fatalf("ParseParamsBillions(35B-A3B) = %.1f, %.1f, %v", total, active, moe)
	}
	totalM, activeM, moeM := ParseParamsBillions("135M", nil)
	if math.Abs(totalM-0.135) > 1e-6 || math.Abs(activeM-0.135) > 1e-6 || moeM {
		t.Fatalf("ParseParamsBillions(135M) = %.4f, %.4f, %v", totalM, activeM, moeM)
	}
	for _, tc := range []struct {
		quant string
		id    string
		want  float64
	}{
		{"Q8_0", "m-q8", 8.0},
		{"UD-Q6_K_XL", "m-q6", 6.5},
		{"UD-Q4_K_XL", "m-q4", 4.6},
		{"UD-IQ4_XS", "m-iq4", 4.2},
		{"GSQ-RCO-IQ3_S", "m-iq3s", 3.3},
		{"GSQ-RCO-IQ3_XXS", "m-iq3xxs", 3.1},
		{"Trellis-1.34bpw", "model-neutrino-2-ninfer", 1.34},
		{"PTQ1_0", "model-bonsai-ptq1", 1.5},
	} {
		if got := ParseQuantBits(tc.quant, tc.id); math.Abs(got-tc.want) > 1e-6 {
			t.Fatalf("ParseQuantBits(%q, %q) = %.2f, want %.2f", tc.quant, tc.id, got, tc.want)
		}
	}

	m4Max := DeriveDeviceCapability(HardwareProfile{
		Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true,
		RAMTotalBytes: 128 * GiB, VRAMBytes: 96 * GiB, GPULabel: "Apple M4 Max",
	})
	m1 := DeriveDeviceCapability(HardwareProfile{
		Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true,
		RAMTotalBytes: 16 * GiB, VRAMBytes: 12 * GiB, GPULabel: "Apple M1",
	})
	refSpeed := 60.0
	refEv := &RawEvidence{Engine: "llama-cpp", Backends: []string{"metal"}, HardwareLabel: "Apple M5 Pro 64GB", SpeedTPS: &refSpeed}
	traits := ModelTraits{TotalParamsB: 35, ActiveParamsB: 3, QuantBits: 4.2, IsMoE: true}
	fitMetal := FitResult{Level: FitOptimal, Backend: "metal"}
	tpsMax := EstimateDeviceSpeedTPS(m4Max, traits, "llama-cpp", fitMetal, 20*GiB, refEv, true)
	tpsM1 := EstimateDeviceSpeedTPS(m1, traits, "llama-cpp", fitMetal, 20*GiB, refEv, true)
	if !(tpsMax > refSpeed && tpsM1 < refSpeed) {
		t.Fatalf("expected bandwidth-scaled speed M4Max(%.1f) > M5Pro(%.1f) > M1(%.1f)", tpsMax, refSpeed, tpsM1)
	}
	fitHybrid := FitResult{Level: FitHybrid, Backend: "cuda"}
	rtx4090 := DeriveDeviceCapability(HardwareProfile{
		Platform: "Linux", Backend: "cuda", RAMTotalBytes: 64 * GiB, VRAMBytes: 24 * GiB, GPULabel: "NVIDIA GeForce RTX 4090",
	})
	tpsGPU := EstimateDeviceSpeedTPS(rtx4090, traits, "llama-cpp", FitResult{Level: FitOptimal, Backend: "cuda"}, 20*GiB, nil, true)
	tpsHybrid := EstimateDeviceSpeedTPS(rtx4090, traits, "llama-cpp", fitHybrid, 20*GiB, nil, true)
	if !(tpsGPU > tpsHybrid*3) {
		t.Fatalf("expected native GPU speed (%.1f) far above hybrid offload (%.1f)", tpsGPU, tpsHybrid)
	}
}

func TestWindowWinnerComparesAgainstCurrentWinnerNotTop(t *testing.T) {
	hw := HardwareProfile{
		Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true,
		RAMTotalBytes: 192 * GiB, VRAMBytes: 144 * GiB, GPULabel: "Apple M2 Ultra", LogicalCPUs: 24, GPUCores: 76,
	}
	mkEv := func(passed int, tps float64) *RawEvidence {
		p, tot, sp, metric := passed, 120, tps, "decode_tps"
		return &RawEvidence{
			Engine: "llama-cpp", Backends: []string{"metal"}, HardwareLabel: "Apple M5 Pro 64GB",
			Suite: "zh-core", ReasoningMode: "on", Passed: &p, Total: &tot, SpeedTPS: &sp, SpeedMetric: &metric,
		}
	}
	fit := FitResult{Level: FitOptimal, Backend: "metal"}
	candidates := []Candidate{
		{
			Fit: fit, Evidence: mkEv(120, 47.0), Hardware: hw, Engine: "mlx-lm", ReferenceOnly: true,
			DownloadBytes: 40 * GiB, EstimatedMemGB: 46,
			Traits: ModelTraits{TotalParamsB: 35, ActiveParamsB: 3, QuantBits: 6.5, IsMoE: true, CommunityTuned: true},
		},
		{
			Fit: fit, Evidence: mkEv(117, 50.0), Hardware: hw, Engine: "llama-cpp", ReferenceOnly: true,
			DownloadBytes: 56 * GiB, EstimatedMemGB: 66.7,
			Traits: ModelTraits{TotalParamsB: 35, ActiveParamsB: 3, QuantBits: 8.0, IsMoE: true, CommunityTuned: false},
		},
		{
			Fit: fit, Evidence: mkEv(119, 62.1), Hardware: hw, Engine: "llama-cpp", ReferenceOnly: true,
			DownloadBytes: 36 * GiB, EstimatedMemGB: 44.0,
			Traits: ModelTraits{TotalParamsB: 35, ActiveParamsB: 3, QuantBits: 3.3, IsMoE: true, CommunityTuned: false},
		},
	}
	order := RankCandidates(candidates, "")
	if order[0] != 1 {
		t.Fatalf("expected 8-bit official Q8_0 (index 1) to hold win over 3.3-bit IQ3_S (index 2) on 192GB Ultra, got order %v", order)
	}
}

func TestLiveCatalogHardwareAdaptiveDifferentiation(t *testing.T) {
	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	cat, evMap, err := LoadFromDir(modelsDir)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	avx2, avx512 := true, true
	devices := []struct {
		name        string
		hw          HardwareProfile
		expectGPU   bool
		wantBackend string
	}{
		{"mac-m1-8gb", HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true, RAMTotalBytes: 8 * GiB, VRAMBytes: 6 * GiB, GPULabel: "Apple M1", CPUModel: "Apple M1", LogicalCPUs: 8, GPUCores: 8}, true, "metal"},
		{"mac-m2-16gb", HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true, RAMTotalBytes: 16 * GiB, VRAMBytes: 12 * GiB, GPULabel: "Apple M2", CPUModel: "Apple M2", LogicalCPUs: 8, GPUCores: 10}, true, "metal"},
		{"mac-m3-24gb", HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true, RAMTotalBytes: 24 * GiB, VRAMBytes: 18 * GiB, GPULabel: "Apple M3", CPUModel: "Apple M3", LogicalCPUs: 8, GPUCores: 10}, true, "metal"},
		{"mac-m4pro-48gb", HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true, RAMTotalBytes: 48 * GiB, VRAMBytes: 36 * GiB, GPULabel: "Apple M4 Pro", CPUModel: "Apple M4 Pro", LogicalCPUs: 14, GPUCores: 20}, true, "metal"},
		{"mac-m5pro-64gb-15", HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true, RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB, GPULabel: "Apple M5 Pro", CPUModel: "Apple M5 Pro", LogicalCPUs: 14, GPUCores: 20}, true, "metal"},
		{"mac-m5pro-64gb-26", HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "26.4", AppleSilicon: true, RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB, GPULabel: "Apple M5 Pro", CPUModel: "Apple M5 Pro", LogicalCPUs: 14, GPUCores: 20}, true, "metal"},
		{"mac-m4max-128gb", HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true, RAMTotalBytes: 128 * GiB, VRAMBytes: 96 * GiB, GPULabel: "Apple M4 Max", CPUModel: "Apple M4 Max", LogicalCPUs: 16, GPUCores: 40}, true, "metal"},
		{"win-3050-4gb", HardwareProfile{Platform: "Windows", Backend: "cuda", RAMTotalBytes: 16 * GiB, VRAMBytes: 4 * GiB, GPULabel: "NVIDIA GeForce RTX 3050 Laptop GPU", CPUModel: "Intel Core i5-12500H", LogicalCPUs: 16, AVX2: &avx2}, true, "cuda"},
		{"win-4060-8gb", HardwareProfile{Platform: "Windows", Backend: "cuda", RAMTotalBytes: 16 * GiB, VRAMBytes: 8 * GiB, GPULabel: "NVIDIA GeForce RTX 4060 Laptop GPU", CPUModel: "Intel Core i7-13700H", LogicalCPUs: 20, AVX2: &avx2}, true, "cuda"},
		{"win-4090-24gb", HardwareProfile{Platform: "Windows", Backend: "cuda", RAMTotalBytes: 64 * GiB, VRAMBytes: 24 * GiB, GPULabel: "NVIDIA GeForce RTX 4090", CPUModel: "Intel Core i9-14900K", LogicalCPUs: 32, AVX2: &avx2}, true, "cuda"},
		{"linux-4090-24gb", HardwareProfile{Platform: "Linux", Backend: "cuda", RAMTotalBytes: 64 * GiB, VRAMBytes: 24 * GiB, GPULabel: "NVIDIA GeForce RTX 4090", CPUModel: "AMD EPYC 7543", LogicalCPUs: 64, AVX2: &avx2}, true, "cuda"},
		{"linux-a100-80gb", HardwareProfile{Platform: "Linux", Backend: "cuda", RAMTotalBytes: 256 * GiB, VRAMBytes: 80 * GiB, GPULabel: "NVIDIA A100-SXM4-80GB", CPUModel: "AMD EPYC 7763", LogicalCPUs: 64, AVX2: &avx2}, true, "cuda"},
		{"linux-7900xtx-24gb", HardwareProfile{Platform: "Linux", Backend: "hip", RAMTotalBytes: 64 * GiB, VRAMBytes: 24 * GiB, GPULabel: "AMD Radeon RX 7900 XTX", CPUModel: "AMD Ryzen 9 7950X", LogicalCPUs: 32, AVX2: &avx2}, true, "hip"},
		{"linux-cpu-16gb", HardwareProfile{Platform: "Linux", Backend: "cpu", RAMTotalBytes: 16 * GiB, CPUModel: "Intel Core i5-12400", LogicalCPUs: 12, AVX2: &avx2}, false, "cpu"},
		{"win-cpu-39gb", HardwareProfile{Platform: "Windows", Backend: "cpu", RAMTotalBytes: 39 * GiB, CPUModel: "Intel(R) Core(TM) i7-1255U CPU @ 1.70GHz", LogicalCPUs: 12, AVX2: &avx2}, false, "cpu"},
		{"linux-epyc-128gb", HardwareProfile{Platform: "Linux", Backend: "cpu", RAMTotalBytes: 128 * GiB, CPUModel: "AMD EPYC 9654 96-Core Processor", LogicalCPUs: 96, AVX2: &avx2, AVX512: &avx512}, false, "cpu"},
	}

	primaries := map[string]string{}
	distinctPrimaries := map[string]bool{}
	snaps := map[string]RecommendationSnapshot{}

	for _, d := range devices {
		snap := RecommendCatalog(cat, evMap, d.hw, RecommendOptions{})
		snaps[d.name] = snap
		if snap.Spotlight.Primary == nil {
			t.Fatalf("%s: expected non-nil primary spotlight", d.name)
		}
		var primaryVar RecommendedVariant
		for _, fam := range snap.Families {
			if fam.ID == snap.Spotlight.Primary.FamilyID {
				primaryVar = fam.BestVariant
				break
			}
		}
		if d.expectGPU && primaryVar.Fit.Backend == "cpu" {
			t.Fatalf("%s: GPU machine fell back to CPU primary %s (%s/%s)", d.name, primaryVar.ID, primaryVar.Engine, primaryVar.Fit.Backend)
		}
		if primaryVar.Fit.Backend != d.wantBackend {
			t.Fatalf("%s: primary backend = %q, want %q (artifact=%s engine=%s)", d.name, primaryVar.Fit.Backend, d.wantBackend, primaryVar.ID, primaryVar.Engine)
		}
		sig := primaryVar.ID + "|" + primaryVar.Engine + "|" + primaryVar.Fit.Backend
		primaries[d.name] = sig
		distinctPrimaries[sig] = true

		for _, fam := range snap.Families {
			for _, v := range fam.Variants {
				if v.CurationTier == "verified" && v.Evidence == nil {
					t.Fatalf("%s: variant %s marked verified without direct evidence", d.name, v.ID)
				}
				if v.Evidence != nil && v.Evidence.Engine != "" && !v.Evidence.matchesEngine(v.Engine) {
					t.Fatalf("%s: variant %s leaked mismatched engine evidence %q into %q", d.name, v.ID, v.Evidence.Engine, v.Engine)
				}
				if v.Evidence != nil && len(v.Evidence.Backends) > 0 {
					wantB := v.Fit.Backend
					hasMatch := slices.ContainsFunc(v.Evidence.Backends, func(b string) bool {
						return b == wantB || (b == "rocm" && wantB == "hip") || (b == "hip" && wantB == "rocm")
					})
					if !hasMatch {
						t.Fatalf("%s: variant %s leaked cross-backend evidence %v into %q", d.name, v.ID, v.Evidence.Backends, wantB)
					}
				}
			}
		}
	}

	if len(distinctPrimaries) < 10 {
		t.Fatalf("expected at least 10 distinct primaries across 16 hardware profiles, got %d: %v", len(distinctPrimaries), primaries)
	}
	if primaries["mac-m1-8gb"] == primaries["mac-m2-16gb"] || primaries["mac-m2-16gb"] == primaries["mac-m3-24gb"] || primaries["mac-m3-24gb"] == primaries["mac-m4pro-48gb"] {
		t.Fatalf("expected Apple Silicon 8GB/16GB/24GB/48GB tiers to differentiate, got %v", primaries)
	}
	if primaries["mac-m5pro-64gb-15"] == primaries["mac-m5pro-64gb-26"] {
		t.Fatalf("expected macOS 26.4 to unlock Splash differentiation vs 15.4 on M5 Pro 64GB, both got %s", primaries["mac-m5pro-64gb-15"])
	}
	if got := snaps["mac-m5pro-64gb-15"].Spotlight.Primary.ArtifactID; got != "model-qwen4-35b-a3b-ud-q4kxl" && got != "model-qwen4-35b-a3b-ud-iq4xs" {
		t.Fatalf("expected M5 Pro 64GB (15.4) to pick 4-bit Qwen4 over 3-bit IQ3_XXS, got %s", got)
	}
	if snaps["mac-m4max-128gb"].Spotlight.Primary.ArtifactID != "model-qwen4-35b-a3b-q8-0" {
		t.Fatalf("expected M4 Max 128GB to step up to Q8_0, got %s", snaps["mac-m4max-128gb"].Spotlight.Primary.ArtifactID)
	}
	if primaries["win-3050-4gb"] == primaries["win-4060-8gb"] || primaries["win-4060-8gb"] == primaries["win-4090-24gb"] || primaries["win-4090-24gb"] == primaries["linux-a100-80gb"] {
		t.Fatalf("expected NVIDIA 4GB/8GB/24GB/80GB to differentiate across tiers, got %v", primaries)
	}
	if primaries["linux-cpu-16gb"] == primaries["win-cpu-39gb"] || primaries["win-cpu-39gb"] == primaries["linux-epyc-128gb"] {
		t.Fatalf("expected CPU 16GB/39GB/128GB tiers to differentiate, got %v", primaries)
	}
	for _, side := range snaps["win-3050-4gb"].Spotlight.SidePicks {
		if side.Role == "fast" && side.ArtifactID == "model-smollm2-135m" {
			t.Fatalf("expected win-3050-4gb fast pick to avoid 135M smoke model, got %+v", side)
		}
	}
}

func TestCrossGPUBackendSpeedAnchoring(t *testing.T) {
	rtx5090 := DeriveDeviceCapability(HardwareProfile{
		Platform: "Windows", Backend: "cuda", RAMTotalBytes: 64 * GiB, VRAMBytes: 32 * GiB, GPULabel: "NVIDIA GeForce RTX 5090",
	})
	cpuOnly := DeriveDeviceCapability(HardwareProfile{
		Platform: "Linux", Backend: "cpu", RAMTotalBytes: 64 * GiB, CPUModel: "Intel Core i5-12400", LogicalCPUs: 12,
	})
	slowMetalSpeed := 21.3
	metalEv := &RawEvidence{
		Engine: "llama-cpp", Backends: []string{"metal"}, HardwareLabel: "Apple M5 Pro 64GB", SpeedTPS: &slowMetalSpeed,
	}
	traits := ModelTraits{TotalParamsB: 26.4, ActiveParamsB: 3.4, QuantBits: 4.6, IsMoE: true}
	cudaTPS := EstimateDeviceSpeedTPS(rtx5090, traits, "llama-cpp", FitResult{Level: FitFits, Backend: "cuda"}, 16*GiB, metalEv, true)
	if cudaTPS < 60 || cudaTPS > 150 {
		t.Fatalf("expected cross-GPU anchored speed on RTX 5090 in [60, 150], got %.1f", cudaTPS)
	}
	cpuTPS := EstimateDeviceSpeedTPS(cpuOnly, traits, "llama-cpp", FitResult{Level: FitFits, Backend: "cpu"}, 16*GiB, metalEv, true)
	if cpuTPS >= 30 {
		t.Fatalf("expected CPU backend NOT to scale from Metal GPU evidence, got %.1f", cpuTPS)
	}
}

func TestLiveCatalogMultiIntentHardwareDifferentiation(t *testing.T) {
	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	cat, evMap, err := LoadFromDir(modelsDir)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	rtx4090 := HardwareProfile{Platform: "Windows", Backend: "cuda", RAMTotalBytes: 64 * GiB, VRAMBytes: 24 * GiB, GPULabel: "NVIDIA GeForce RTX 4090", CPUModel: "Intel Core i9-14900K", LogicalCPUs: 32}
	rtx5090 := HardwareProfile{Platform: "Windows", Backend: "cuda", RAMTotalBytes: 64 * GiB, VRAMBytes: 32 * GiB, GPULabel: "NVIDIA GeForce RTX 5090", CPUModel: "AMD Ryzen 9 9950X", LogicalCPUs: 32}
	a100 := HardwareProfile{Platform: "Linux", Backend: "cuda", RAMTotalBytes: 256 * GiB, VRAMBytes: 80 * GiB, GPULabel: "NVIDIA A100-SXM4-80GB", CPUModel: "AMD EPYC 7763", LogicalCPUs: 64}
	m5Pro15 := HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true, RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB, GPULabel: "Apple M5 Pro", CPUModel: "Apple M5 Pro", LogicalCPUs: 14, GPUCores: 20}

	pick := func(hw HardwareProfile, intent string) string {
		snap := RecommendCatalog(cat, evMap, hw, RecommendOptions{Intent: intent})
		if len(snap.Families) == 0 {
			return ""
		}
		return snap.Families[0].BestVariant.ID
	}

	if got := pick(rtx5090, "fast"); got != "model-neutrino-2-ninfer" {
		t.Fatalf("RTX 5090 fast intent = %s, want model-neutrino-2-ninfer", got)
	}
	if pick(rtx4090, "long_context") == pick(rtx5090, "long_context") {
		t.Fatalf("expected RTX 5090 32GB long_context to step up beyond RTX 4090 24GB, both got %s", pick(rtx4090, "long_context"))
	}
	if got := pick(a100, "all"); got != "model-qwen4-35b-a3b-q8-0" {
		t.Fatalf("A100 80GB default = %s, want model-qwen4-35b-a3b-q8-0", got)
	}
	if got := pick(a100, "fast"); got == "model-nemochonk-nano-95b-a7b-preview-ud-iq2-xxs" {
		t.Fatalf("A100 80GB fast intent must not pick 95B nemochonk, got %s", got)
	}
	m5Intents := map[string]bool{
		pick(m5Pro15, "all"):          true,
		pick(m5Pro15, "fast"):         true,
		pick(m5Pro15, "coding"):       true,
		pick(m5Pro15, "long_context"): true,
	}
	if len(m5Intents) < 3 {
		t.Fatalf("expected M5 Pro 64GB (15.4) to differentiate across intents, got %v", m5Intents)
	}
}

func TestEvidenceConfidenceAndAmplifiedSpeedMemoryWeights(t *testing.T) {
	hw := HardwareProfile{
		Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true,
		RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB, GPULabel: "Apple M5 Pro", LogicalCPUs: 14, GPUCores: 20,
	}
	mkEv := func(passed int, tps float64) *RawEvidence {
		p, tot, sp, metric := passed, 120, tps, "decode_tps"
		return &RawEvidence{
			Engine: "llama-cpp", Backends: []string{"metal"}, HardwareLabel: "Apple M5 Pro 64GB",
			Suite: "zh-core", ReasoningMode: "on", Passed: &p, Total: &tot, SpeedTPS: &sp, SpeedMetric: &metric,
		}
	}
	fit := FitResult{Level: FitOptimal, Backend: "metal"}
	narrow := Candidate{
		Fit: fit, Evidence: mkEv(118, 90.0), Hardware: hw, Engine: "ninfer",
		DownloadBytes: 6 * GiB, EstimatedMemGB: 7.7,
		Traits:      ModelTraits{TotalParamsB: 26.4, ActiveParamsB: 3.4, QuantBits: 1.34, IsMoE: true},
		EvidenceCov: ModelEvidenceCoverage{EngineCount: 1, HardwareCount: 1, RunCount: 3, OtherTrackAvg: 0.71},
	}
	thorough := Candidate{
		Fit: fit, Evidence: mkEv(117, 110.0), Hardware: hw, Engine: "llama-cpp",
		DownloadBytes: 28 * GiB, EstimatedMemGB: 32.0,
		Traits:      ModelTraits{TotalParamsB: 35, ActiveParamsB: 3, QuantBits: 4.6, IsMoE: true},
		EvidenceCov: ModelEvidenceCoverage{EngineCount: 4, HardwareCount: 2, RunCount: 20, OtherTrackAvg: 0.94},
	}
	if order := RankCandidates([]Candidate{narrow, thorough}, "all"); order[0] != 1 {
		t.Fatalf("expected thoroughly tested, well-fitted faster model (index 1) to beat narrowly tested tiny-quant model (index 0), got %v", order)
	}
	if !(computeEvidenceConfidence(thorough.EvidenceCov) > computeEvidenceConfidence(narrow.EvidenceCov)+0.15) {
		t.Fatalf("expected clear confidence gap: thorough=%.2f narrow=%.2f",
			computeEvidenceConfidence(thorough.EvidenceCov), computeEvidenceConfidence(narrow.EvidenceCov))
	}
}

func TestQualityIntentPrioritizesMeasuredPassRateAndCPUNormalization(t *testing.T) {
	shortCap := DeriveDeviceCapability(HardwareProfile{
		Platform: "Windows", Backend: "cpu", RAMTotalBytes: 16 * GiB, CPUModel: "Intel Core i7-1255U", LogicalCPUs: 12,
	})
	regCap := DeriveDeviceCapability(HardwareProfile{
		Platform: "Windows", Backend: "cpu", RAMTotalBytes: 16 * GiB, CPUModel: "Intel(R) Core(TM) i7-1255U CPU @ 1.70GHz", LogicalCPUs: 12,
	})
	if shortCap.BandwidthGBs != regCap.BandwidthGBs || shortCap.BandwidthGBs != 48.0 {
		t.Fatalf("expected normalized i7-1255U bandwidth 48.0 for both formats, got short=%.1f reg=%.1f", shortCap.BandwidthGBs, regCap.BandwidthGBs)
	}

	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	cat, evMap, err := LoadFromDir(modelsDir)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	m5 := HardwareProfile{
		Platform: "Darwin", Backend: "metal", OSVersion: "15.4", AppleSilicon: true,
		RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB, GPULabel: "Apple M5 Pro", CPUModel: "Apple M5 Pro", LogicalCPUs: 14, GPUCores: 20,
	}
	snap := RecommendCatalog(cat, evMap, m5, RecommendOptions{Intent: "quality", Engine: "llama-cpp", Curation: "verified", OnlyCompatible: true})
	for _, fam := range snap.Families {
		if fam.ID != "qwen4-35b-a3b" {
			continue
		}
		if fam.BestVariant.Evidence == nil || *fam.BestVariant.Evidence.Passed < 119 {
			t.Fatalf("expected quality intent on M5 Pro llama-cpp to pick 119/120 variant, got %s (%+v)", fam.BestVariant.ID, fam.BestVariant.Evidence)
		}
	}
}
