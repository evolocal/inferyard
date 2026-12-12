package pages

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestStarterDirectEngineURLSelectsNInferGPUVariant(t *testing.T) {
	vram := ptr(int64(8589934592))
	opt := starterOption{Engine: "ninfer", Backend: "cuda", ModelID: "model-qwen3.5-4b-ninfer", ModelFormat: "ninfer"}
	for _, tc := range []struct{ computeCap, gpuName, wantSubstr string }{
		{"7.5", "NVIDIA GeForce RTX 2060", "nvidia-20-unified"},
		{"8.6", "NVIDIA GeForce RTX 3080", "nvidia-30-unified"},
		{"8.9", "NVIDIA GeForce RTX 4060", "nvidia-40-unified"},
		{"12.0", "NVIDIA GeForce RTX 5090", "nvidia-50-unified"},
	} {
		rec := core.StarterRecommendation{Status: "recommended", GPU: &core.StarterRecommendationGPU{Vendor: "nvidia", Name: tc.gpuName, VRAMBytes: vram, ComputeCap: tc.computeCap}}
		if got := starterDirectEngineURL(rec, "windows/amd64", opt); !strings.Contains(got, tc.wantSubstr) {
			t.Fatalf("computeCap=%s gpu=%q got URL %q, want %q", tc.computeCap, tc.gpuName, got, tc.wantSubstr)
		}
	}
}

func TestStarterPanelRendersBenchmarksAndRecommendedArgs(t *testing.T) {
	s := readyState("overview")
	s.ensureDownloadsUI().hostPlatform = "windows/amd64"
	s.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Windows","architecture":"x64","memory_total_bytes":17179869184,"disk_free_bytes":107374182400},"starter_recommendation":{"definition":"starter-recommendation.v1","status":"recommended","engine":"llama-cpp","backend":"cuda","model_id":"model-qwen3-8b-q4km","model_title":"Qwen3-8B-Q4_K_M (GGUF)","model_format":"gguf","fit_level":"fits","tier":"best","recommended_context":16384,"estimated_download_bytes":5027783488,"estimated_ram_bytes":10737418240,"recommended_args":["-fa","on","-ctk","q8_0","-ctv","q8_0","--no-mmap"],"benchmark":{"suite":"zh-core","reasoning_mode":"on","passed":98,"total":120,"pass_rate":0.817,"speed_tps":48.44,"speed_metric":"decode_tps"},"reason":"benchmark_hardware_fit","gpu":{"vendor":"nvidia","name":"NVIDIA GeForce RTX 4060","vram_bytes":8585740288,"compute_capability":"8.9"},"alternatives":[{"engine":"ninfer","backend":"cuda","model_id":"model-qwen3.5-4b-ninfer","model_title":"Qwen3.5-4B-MTP (NInfer)","model_format":"ninfer","fit_level":"fits","tier":"lightweight","recommended_context":8192,"estimated_download_bytes":3641012992,"estimated_ram_bytes":8589934592,"benchmark":{"suite":"zh-core","reasoning_mode":"on","passed":94,"total":120,"pass_rate":0.783,"speed_tps":131.6,"speed_metric":"decode_tps"}}]}}`)

	tt := testUI(func(c *ui.Context) { s.renderStarterRecommendationPanel(c, "overview") }, 960, 800)
	tt.Frame()
	requireTexts(t, tt, "98/120 (81.7%)", "48.4 tok/s", "94/120 (78.3%)", "131.6 tok/s", "-fa on -ctk q8_0 -ctv q8_0 --no-mmap")

	opts := starterOptions(s.starterRecommendation())
	node := core.NodeSnapshot{Record: core.NodeRecord{NodeID: "node-win", DisplayName: "WinNode"}, Online: true}
	remoteTT := testUI(func(c *ui.Context) { s.renderRemoteRecommendedTab(c, node, inferyard.AssetScan{}, opts) }, 960, 800)
	remoteTT.Frame()
	requireTexts(t, remoteTT, "-fa on -ctk q8_0 -ctv q8_0 --no-mmap")
}

func TestStarterOptionRowInstalledStatusPreservesUniformHeightAndBounds(t *testing.T) {
	opts := []starterOption{
		{
			Engine: "llama-cpp", Backend: "cuda", ModelID: "model-qwen3-8b-q4km", ModelTitle: "Qwen3-8B-Q4_K_M (GGUF)",
			ModelFormat: "gguf", FitLevel: "fits", Tier: "best", RecommendedContext: 8192,
			EstimatedDownloadBytes: 5027783488, EstimatedRAMBytes: 10737418240,
			Benchmark: &core.StarterBenchmark{Passed: 98, Total: 120, PassRate: 0.817, SpeedTPS: 48.3, SpeedMetric: "decode_tps"},
		},
		{
			Engine: "llama-cpp", Backend: "cuda", ModelID: "model-qwen3.5-9b-ud-q4kxl", ModelTitle: "Qwen3.5-9B-UD-Q4_K_XL (GGUF)",
			ModelFormat: "gguf", FitLevel: "tight", Tier: "balanced", RecommendedContext: 8192,
			EstimatedDownloadBytes: 5970000000, EstimatedRAMBytes: 12884901888,
			Benchmark: &core.StarterBenchmark{Passed: 97, Total: 120, PassRate: 0.808, SpeedTPS: 40.8, SpeedMetric: "decode_tps"},
		},
		{
			Engine: "ninfer", Backend: "cuda", ModelID: "model-qwen3.5-4b-ninfer", ModelTitle: "Qwen3.5-4B-MTP (NInfer)",
			ModelFormat: "ninfer", FitLevel: "fits", Tier: "lightweight", RecommendedContext: 8192,
			EstimatedDownloadBytes: 3641012992, EstimatedRAMBytes: 8589934592,
		},
	}

	for _, tc := range []struct {
		locale string
		width  int
	}{{"zh-Hans", 1080}, {"zh-Hans", 1120}, {"en", 1120}, {"en", 1050}} {
		t.Run(tc.locale, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(tc.locale))
			s := readyState("overview")
			hasScore, hasSpeed, speedKey := starterAnyBenchmark(opts)
			selectedIdx := 0
			tt := testUI(func(c *ui.Context) {
				ui.RadioGroup(c, func() {
					for i, opt := range opts {
						s.starterOptionRow(c, starterOptionRowSpec{
							key:             "starter-opt-" + opt.ModelID,
							opt:             opt,
							selectedIdx:     &selectedIdx,
							idx:             i,
							installed:       i < 2,
							onCanvas:        true,
							showScoreCol:    hasScore,
							showSpeedCol:    hasSpeed,
							defaultSpeedKey: speedKey,
						})
					}
				}).Width(float32(tc.width - 253)).Gap(10)
			}, tc.width, 760)
			tt.SetLocale(tc.locale)
			tt.Frame()
			tt.Frame()

			var baseH float32
			for i, opt := range opts {
				rowAcc, ok := tt.Access(l10n.TRf("downloads.starter.select_option_label", "id", opt.ModelID))
				if !ok {
					t.Fatalf("width=%d: missing starter option row %s", tc.width, opt.ModelID)
				}
				if i == 0 {
					baseH = rowAcc.Bounds.H
				} else if !almostEq(rowAcc.Bounds.H, baseH, 1.0) {
					t.Fatalf("width=%d: row %s height=%.1f != first %.1f", tc.width, opt.ModelID, rowAcc.Bounds.H, baseH)
				}
			}
			if !(tc.width < 1050 || float32(tc.width)-379-441 < 250) {
				scoreRect := requireFind(t, tt, "97/120 (80.8%)")
				if fitAcc, ok := tt.Access(deviceLabel("tight")); ok && fitAcc.Bounds.X+fitAcc.Bounds.W > scoreRect.X {
					t.Fatalf("width=%d: fit status %+v overlaps score %+v", tc.width, fitAcc.Bounds, scoreRect)
				}
				requireTexts(t, tt, l10n.TR("downloads.badge.installed"))
			}
		})
	}
}
