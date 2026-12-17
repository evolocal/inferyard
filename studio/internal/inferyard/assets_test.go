package inferyard

import "testing"

func TestParseAssetScanKVArchFieldsAndStrictValidation(t *testing.T) {
	t.Run("accepts positive KV arch fields and omitted legacy fields", func(t *testing.T) {
		raw := []byte(`{
			"definition": "asset-scan.v1",
			"models": [
				{
					"path": "/models/qwen3-32b.gguf",
					"name": "Qwen3-32B",
					"format": "gguf",
					"size_bytes": 21474836480,
					"architecture": "qwen3",
					"context_length": 32768,
					"block_count": 64,
					"head_count_kv": 8,
					"head_dim": 128,
					"kv_elements_per_token": 131072,
					"available": true,
					"reason": null
				},
				{
					"path": "/models/legacy.gguf",
					"name": "Legacy",
					"format": "gguf",
					"size_bytes": 4294967296,
					"architecture": "llama",
					"context_length": 8192,
					"available": true,
					"reason": null
				},
				{
					"path": "/models/null-kv.gguf",
					"name": "NullKV",
					"format": "gguf",
					"size_bytes": 4294967296,
					"architecture": "llama",
					"context_length": 8192,
					"block_count": null,
					"head_count_kv": null,
					"head_dim": null,
					"kv_elements_per_token": null,
					"available": true,
					"reason": null
				}
			],
			"engines": [],
			"model_requests_sent": 0
		}`)
		scan, err := ParseAssetScan(raw)
		if err != nil {
			t.Fatalf("ParseAssetScan failed: %v", err)
		}
		if len(scan.Models) != 3 {
			t.Fatalf("len(models) = %d, want 3", len(scan.Models))
		}
		m0 := scan.Models[0]
		if m0.BlockCount == nil || *m0.BlockCount != 64 ||
			m0.HeadCountKV == nil || *m0.HeadCountKV != 8 ||
			m0.HeadDim == nil || *m0.HeadDim != 128 ||
			m0.KVElementsPerToken == nil || *m0.KVElementsPerToken != 131072 {
			t.Fatalf("m0 KV arch = (%v, %v, %v, %v), want (64, 8, 128, 131072)",
				m0.BlockCount, m0.HeadCountKV, m0.HeadDim, m0.KVElementsPerToken)
		}
		for idx, m := range scan.Models[1:] {
			if m.BlockCount != nil || m.HeadCountKV != nil || m.HeadDim != nil || m.KVElementsPerToken != nil {
				t.Fatalf("m[%d] expected nil KV arch pointers, got (%v, %v, %v, %v)",
					idx+1, m.BlockCount, m.HeadCountKV, m.HeadDim, m.KVElementsPerToken)
			}
		}
	})

	t.Run("rejects zero or negative KV arch fields", func(t *testing.T) {
		for _, field := range []string{
			`"block_count": 0`, `"head_count_kv": 0`, `"head_dim": 0`, `"head_dim": -128`,
			`"kv_elements_per_token": 0`, `"kv_elements_per_token": -6144`,
		} {
			raw := []byte(`{
				"definition": "asset-scan.v1",
				"models": [{
					"path": "/models/bad.gguf",
					"name": "Bad",
					"format": "gguf",
					"size_bytes": 1024,
					"architecture": "llama",
					"context_length": 8192,
					` + field + `,
					"available": true,
					"reason": null
				}],
				"engines": [],
				"model_requests_sent": 0
			}`)
			if _, err := ParseAssetScan(raw); err == nil {
				t.Fatalf("expected ParseAssetScan to reject %s", field)
			}
		}
	})
}
