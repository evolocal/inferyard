package provisioning

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestInspectModelSourceExcludesRealWorldAuxiliaryGGUFs(t *testing.T) {
	rev := "abcdef1234567890abcdef1234567890abcdef12"
	type repoCase struct {
		name         string
		repo         string
		entries      []map[string]any
		wantSelected string
		wantCount    int
		wantErr      string
	}
	cases := []repoCase{
		{
			name: "vision_mmproj_alongside_ud_quants",
			repo: "unsloth/NemoChonk-Nano-95B-A7B-Preview-GGUF",
			entries: []map[string]any{
				{"type": "file", "path": "mmproj-F16.gguf", "size": int64(3 << 30)},
				{"type": "file", "path": "mmproj-BF16.gguf", "size": int64(3 << 30)},
				{"type": "file", "path": "NemoChonk-Nano-95B-A7B-Preview-UD-IQ2_XXS.gguf", "size": int64(10 << 30)},
				{"type": "file", "path": "NemoChonk-Nano-95B-A7B-Preview-UD-IQ3_XXS.gguf", "size": int64(12 << 30)},
			},
			wantSelected: "NemoChonk-Nano-95B-A7B-Preview-UD-IQ2_XXS.gguf",
			wantCount:    2,
		},
		{
			name: "bartowski_imatrix_alongside_iq_quants",
			repo: "bartowski/Agent-Venus-35BA3B-GGUF",
			entries: []map[string]any{
				{"type": "file", "path": "Agent-Venus-35BA3B-imatrix.gguf", "size": int64(380 << 20)},
				{"type": "file", "path": "Agent-Venus-35BA3B-IQ4_XS.gguf", "size": int64(10 << 30)},
				{"type": "file", "path": "Agent-Venus-35BA3B-IQ3_M.gguf", "size": int64(8 << 30)},
			},
			wantSelected: "Agent-Venus-35BA3B-IQ4_XS.gguf",
			wantCount:    2,
		},
		{
			name: "speculative_eagle3_draft_alongside_mxfp4",
			repo: "ggml-org/gpt-oss-120b-GGUF",
			entries: []map[string]any{
				{"type": "file", "path": "eagle3-gpt-oss-120b-Q8_0.gguf", "size": int64(800 << 20)},
				{"type": "file", "path": "gpt-oss-120b-MXFP4-00001-of-00002.gguf", "size": int64(5 << 30)},
				{"type": "file", "path": "gpt-oss-120b-MXFP4-00002-of-00002.gguf", "size": int64(5 << 30)},
			},
			wantSelected: "gpt-oss-120b-MXFP4-00001-of-00002.gguf",
			wantCount:    1,
		},
		{
			name: "speculative_dspark_and_dflash_alongside_main_weight",
			repo: "unsloth/DeepSeek-V4.1-Flash-1214-GGUF",
			entries: []map[string]any{
				{"type": "file", "path": "dspark-DeepSeek-V4.1-Flash-1214-Q8_0.gguf", "size": int64(7 << 30)},
				{"type": "file", "path": "dflash-DeepSeek-V4.1-Flash-1214-Q8_0.gguf", "size": int64(2 << 30)},
				{"type": "file", "path": "DeepSeek-V4.1-Flash-1214-draft.gguf", "size": int64(1 << 30)},
				{"type": "file", "path": "DeepSeek-V4.1-Flash-1214-UD-IQ1_M.gguf", "size": int64(11 << 30)},
			},
			wantSelected: "DeepSeek-V4.1-Flash-1214-UD-IQ1_M.gguf",
			wantCount:    1,
		},
		{
			name: "lora_only_repo_rejected_as_not_standalone",
			repo: "example/SelfForge-35B-LoRA",
			entries: []map[string]any{
				{"type": "file", "path": "SelfForge-35B-Gen8.1-F16-LoRA.gguf", "size": int64(15 << 20)},
			},
			wantErr: "incomplete_model_directory",
		},
		{
			name: "standalone_models_with_dspark_or_dflash_variant_suffix_kept",
			repo: "LiquidAI/LFM3-1.7B-DFlash2-GGUF",
			entries: []map[string]any{
				{"type": "file", "path": "LFM3-1.7B-DFlash2-Q4_K_M.gguf", "size": int64(1 << 30)},
				{"type": "file", "path": "MiniCPM5-2B-DSpark-Q4_K_M.gguf", "size": int64(2 << 30)},
			},
			wantSelected: "LFM3-1.7B-DFlash2-Q4_K_M.gguf",
			wantCount:    2,
		},
		{
			name: "imatrix_calibrated_quantized_weights_kept",
			repo: "T0MANnn/llm-jp-4.2-8b-thinking-imatrix-GGUF",
			entries: []map[string]any{
				{"type": "file", "path": "llm-jp-4.2-8b-thinking-imatrix-IQ2_S.gguf", "size": int64(3 << 30)},
				{"type": "file", "path": "llm-jp-4.2-8b-thinking-imatrix-Q4_K_M.gguf", "size": int64(5 << 30)},
				{"type": "file", "path": "llm-jp-4.2-8b-thinking-imatrix-Q8_0.gguf", "size": int64(8 << 30)},
			},
			wantSelected: "llm-jp-4.2-8b-thinking-imatrix-Q4_K_M.gguf",
			wantCount:    3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			treeJSON, err := json.Marshal(tc.entries)
			if err != nil {
				t.Fatalf("marshal tree: %v", err)
			}
			hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/models/" + tc.repo + "/revision/main":
					return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
				case "/api/models/" + tc.repo + "/tree/" + rev:
					return httpResp(r, 200, string(treeJSON), nil), nil
				}
				return httpResp(r, 404, "missing", nil), nil
			})
			res, err := InspectModelSource(context.Background(), ModelInspectOptions{
				URL:      "https://huggingface.co/" + tc.repo,
				Hardware: inspectTestHardware(),
				Client:   hc,
			})
			if tc.wantErr != "" {
				requirePrepReason(t, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatalf("InspectModelSource(%s): %v", tc.repo, err)
			}
			if len(res.Variants) != tc.wantCount {
				t.Fatalf("variants len = %d, want %d: %+v", len(res.Variants), tc.wantCount, res.Variants)
			}
			rv, err := SelectInspectVariant(res, "auto")
			if err != nil {
				t.Fatalf("SelectInspectVariant: %v", err)
			}
			if rv.Filename != tc.wantSelected {
				t.Fatalf("selected filename = %q, want %q (all variants: %+v)", rv.Filename, tc.wantSelected, res.Variants)
			}
		})
	}
}
