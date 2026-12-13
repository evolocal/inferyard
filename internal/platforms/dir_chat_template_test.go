package platforms

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func TestReadCustomTokenizerChatTemplateAndScanAssets(t *testing.T) {
	root := t.TempDir()
	modelDir := filepath.Join(root, "qwen4-oq4e-mtp")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestJSON(t, filepath.Join(modelDir, "config.json"), map[string]any{
		"model_type": "qwen4_moe",
		"text_config": map[string]any{
			"max_position_embeddings": 1048576,
		},
		"quantization": map[string]any{"bits": 4, "group_size": 64},
	})
	writeTestJSON(t, filepath.Join(modelDir, "tokenizer_config.json"), map[string]any{
		"tokenizer_class": "Qwen4Tokenizer",
		"auto_map": map[string]any{
			"AutoTokenizer": []any{"tokenization_qwen4.Qwen4Tokenizer", nil},
		},
	})
	if err := os.WriteFile(filepath.Join(modelDir, "tiktoken.model"), []byte("rank 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "model.safetensors"), []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	encV1 := "class Qwen4ChatEncoder:\n    THINK_O = '<think>'\n"
	tokSrc := "from .encoding_qwen4 import Qwen4ChatEncoder\nclass Qwen4Tokenizer:\n    def apply_chat_template(self, conversation, **kwargs):\n        return Qwen4ChatEncoder()\n"
	if err := os.WriteFile(filepath.Join(modelDir, "encoding_qwen4.py"), []byte(encV1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "tokenization_qwen4.py"), []byte(tokSrc), 0o600); err != nil {
		t.Fatal(err)
	}

	tokCfg := map[string]any{
		"auto_map": map[string]any{
			"AutoTokenizer": []any{"tokenization_qwen4.Qwen4Tokenizer", nil},
		},
	}
	raw1, ok := ReadCustomTokenizerChatTemplate(modelDir, tokCfg)
	if !ok || !bytes.Contains(raw1, []byte("# file: encoding_qwen4.py")) || !bytes.Contains(raw1, []byte("# file: tokenization_qwen4.py")) {
		t.Fatalf("expected custom tokenizer freeze with helper module, got ok=%v raw=%q", ok, string(raw1))
	}
	sha1 := evidence.SHA256Bytes(raw1)

	// Changing a local helper module must change the frozen template hash.
	encV2 := "class Qwen4ChatEncoder:\n    THINK_O = '<think>'\n    VERSION = 2\n"
	if err := os.WriteFile(filepath.Join(modelDir, "encoding_qwen4.py"), []byte(encV2), 0o600); err != nil {
		t.Fatal(err)
	}
	raw2, ok := ReadCustomTokenizerChatTemplate(modelDir, tokCfg)
	if !ok || evidence.SHA256Bytes(raw2) == sha1 {
		t.Fatalf("expected template digest change after helper edit: ok=%v", ok)
	}

	// ScanAssets must report this directory model as available.
	execRes, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{root}})
	if err != nil || execRes.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", execRes, err)
	}
	models, _ := execRes.Details["models"].([]map[string]any)
	if len(models) != 1 || models[0]["available"] != true || models[0]["reason"] != nil {
		t.Fatalf("expected 1 available model, got %+v", models)
	}
}

func TestReadCustomTokenizerFastPrecedenceAndEdgeCases(t *testing.T) {
	t.Run("prefers_fast_over_slow_in_pair", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "slow_tok.py"), []byte("class SlowTok:\n    def apply_chat_template(self):\n        return 'slow'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "fast_tok.py"), []byte("class FastTok:\n    def apply_chat_template(self):\n        return 'fast'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := map[string]any{"auto_map": map[string]any{"AutoTokenizer": []any{"slow_tok.SlowTok", "fast_tok.FastTok"}}}
		raw, ok := ReadCustomTokenizerChatTemplate(dir, cfg)
		if !ok || !bytes.Contains(raw, []byte("# file: fast_tok.py")) || bytes.Contains(raw, []byte("# file: slow_tok.py")) {
			t.Fatalf("expected fast_tok.py selection, got ok=%v raw=%q", ok, string(raw))
		}
	})

	t.Run("missing_relative_helper_rejected", func(t *testing.T) {
		dir := t.TempDir()
		tok := "from .encoding_qwen4 import Qwen4ChatEncoder\nclass Q:\n    def apply_chat_template(self):\n        return ''\n"
		if err := os.WriteFile(filepath.Join(dir, "tokenization_qwen4.py"), []byte(tok), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := map[string]any{"auto_map": map[string]any{"AutoTokenizer": []any{"tokenization_qwen4.Q", nil}}}
		if _, ok := ReadCustomTokenizerChatTemplate(dir, cfg); ok {
			t.Fatal("expected missing relative helper to be rejected")
		}
	})

	t.Run("cross_repo_and_legacy_list_rejected", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "fast.py"), []byte("class Fast:\n    def apply_chat_template(self):\n        return ''\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, cfg := range []map[string]any{
			{"auto_map": map[string]any{"AutoTokenizer": "evil/repo--fast.Fast"}},
			{"auto_map": map[string]any{"AutoTokenizer": []any{"evil/repo--slow.Slow", "fast.Fast"}}},
			{"auto_map": []any{"evil/repo--slow.Slow", nil}},
		} {
			if _, ok := ReadCustomTokenizerChatTemplate(dir, cfg); ok {
				t.Fatalf("expected cross-repo auto_map to be rejected: %+v", cfg)
			}
		}
	})

	t.Run("missing_apply_chat_template", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "tokenization_base.py"), []byte("class BaseTok:\n    def encode(self, x):\n        return []\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := map[string]any{"auto_map": map[string]any{"AutoTokenizer": "tokenization_base.BaseTok"}}
		if _, ok := ReadCustomTokenizerChatTemplate(dir, cfg); ok {
			t.Fatal("expected custom tokenizer without apply_chat_template to be rejected")
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("escaping_symlink_entry_helper_or_config_rejected", func(t *testing.T) {
			outside := t.TempDir()
			extPy := filepath.Join(outside, "ext.py")
			if err := os.WriteFile(extPy, []byte("def apply_chat_template(self):\n    return ''\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := os.Symlink(extPy, filepath.Join(dir, "tokenization_escape.py")); err != nil {
				t.Fatal(err)
			}
			cfg := map[string]any{"auto_map": map[string]any{"AutoTokenizer": "tokenization_escape.Tok"}}
			if _, ok := ReadCustomTokenizerChatTemplate(dir, cfg); ok {
				t.Fatal("expected escaping entry symlink to be rejected")
			}

			dir2 := t.TempDir()
			tok := "from .helper_escape import X\nclass T:\n    def apply_chat_template(self):\n        return ''\n"
			if err := os.WriteFile(filepath.Join(dir2, "tokenization_ok.py"), []byte(tok), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(extPy, filepath.Join(dir2, "helper_escape.py")); err != nil {
				t.Fatal(err)
			}
			cfg2 := map[string]any{"auto_map": map[string]any{"AutoTokenizer": "tokenization_ok.T"}}
			if _, ok := ReadCustomTokenizerChatTemplate(dir2, cfg2); ok {
				t.Fatal("expected escaping helper symlink to be rejected")
			}

			// Symlinked tokenizer_config.json outside model dir (e.g. HF blobs) is also rejected to match mlx_backend.py.
			extCfg := filepath.Join(outside, "tokenizer_config.json")
			writeTestJSON(t, extCfg, map[string]any{"auto_map": map[string]any{"AutoTokenizer": "tok.T"}})
			dir3 := t.TempDir()
			if err := os.Symlink(extCfg, filepath.Join(dir3, "tokenizer_config.json")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir3, "tok.py"), []byte("class T:\n    def apply_chat_template(self):\n        return ''\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg3 := map[string]any{"auto_map": map[string]any{"AutoTokenizer": "tok.T"}}
			if _, ok := ReadCustomTokenizerChatTemplate(dir3, cfg3); ok {
				t.Fatal("expected external symlinked tokenizer_config.json to be rejected")
			}
		})
	}
}

func TestEngineFitInventoryTracksTiktokenModelChanges(t *testing.T) {
	dir := t.TempDir()
	writeTestJSON(t, filepath.Join(dir, "config.json"), map[string]any{"model_type": "qwen4_moe"})
	writeTestJSON(t, filepath.Join(dir, "tokenizer_config.json"), map[string]any{"tokenizer_class": "Qwen4Tokenizer"})
	if err := os.WriteFile(filepath.Join(dir, "model.safetensors"), []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	tiktokenPath := filepath.Join(dir, "tiktoken.model")
	if err := os.WriteFile(tiktokenPath, []byte("vocab-v1"), 0o600); err != nil {
		t.Fatal(err)
	}

	snap1, err := EngineFitModelAssetManifest(dir, EngineFitModelAssetsDefinition, true)
	if err != nil {
		t.Fatalf("EngineFitModelAssetManifest v1: %v", err)
	}
	files1, _ := snap1["files"].([]map[string]any)
	foundTiktoken := false
	for _, f := range files1 {
		if f["path"] == "tiktoken.model" {
			foundTiktoken = true
			break
		}
	}
	if !foundTiktoken {
		t.Fatalf("expected tiktoken.model in engine-fit model manifest, got %+v", files1)
	}
	raw1, err := canonicaljson.MarshalCompact(snap1)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(tiktokenPath, []byte("vocab-v2-modified"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap2, err := EngineFitModelAssetManifest(dir, EngineFitModelAssetsDefinition, true)
	if err != nil {
		t.Fatalf("EngineFitModelAssetManifest v2: %v", err)
	}
	raw2, err := canonicaljson.MarshalCompact(snap2)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(raw1, raw2) {
		t.Fatalf("expected engine-fit manifest to change after tiktoken.model edit: %s", string(raw1))
	}
}
