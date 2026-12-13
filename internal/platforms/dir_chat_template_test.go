package platforms

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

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
	if len(models) != 1 {
		t.Fatalf("expected 1 discovered model, got %d (%+v)", len(models), models)
	}
	if models[0]["available"] != true || models[0]["reason"] != nil {
		t.Fatalf("expected available=true reason=nil, got %+v", models[0])
	}
}

func TestReadCustomTokenizerChatTemplateRejectsUnsafeOrIncompleteCases(t *testing.T) {
	t.Run("cross_repo_remote_spec", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "tokenization_qwen4.py"), []byte("def apply_chat_template(self):\n    pass\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := map[string]any{"auto_map": map[string]any{"AutoTokenizer": "evil/repo--tokenization_qwen4.Qwen4Tokenizer"}}
		if _, ok := ReadCustomTokenizerChatTemplate(dir, cfg); ok {
			t.Fatal("expected cross-repo auto_map spec to be rejected")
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
		t.Run("escaping_symlink_entry_and_helper", func(t *testing.T) {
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
		})
	}
}
