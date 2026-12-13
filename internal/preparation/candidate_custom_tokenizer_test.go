package preparation

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/provisioning"
)

func TestCandReadModelTemplateCustomTokenizerAndPrecedence(t *testing.T) {
	t.Run("custom_auto_map_tokenizer", func(t *testing.T) {
		dir := t.TempDir()
		writeJSONFixture(t, filepath.Join(dir, "tokenizer_config.json"), map[string]any{
			"tokenizer_class": "Qwen4Tokenizer",
			"auto_map": map[string]any{
				"AutoTokenizer": []any{"tokenization_qwen4.Qwen4Tokenizer", nil},
			},
		})
		if err := os.WriteFile(filepath.Join(dir, "encoding_qwen4.py"), []byte("THINK_O = '<think>'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "tokenization_qwen4.py"), []byte("from .encoding_qwen4 import THINK_O\nclass Qwen4Tokenizer:\n    def apply_chat_template(self, conv, **kw):\n        return THINK_O\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		name, raw, err := candReadModelTemplate(dir, "")
		if err != nil {
			t.Fatalf("candReadModelTemplate: %v", err)
		}
		if name != filepath.Base(dir) {
			t.Fatalf("display name = %q, want %q", name, filepath.Base(dir))
		}
		if !bytes.Contains(raw, []byte("encoding_qwen4.py")) || !bytes.Contains(raw, []byte("tokenization_qwen4.py")) {
			t.Fatalf("unexpected frozen custom template bytes: %q", string(raw))
		}
	})

	t.Run("chat_template_jinja_beats_custom_auto_map", func(t *testing.T) {
		dir := t.TempDir()
		writeJSONFixture(t, filepath.Join(dir, "tokenizer_config.json"), map[string]any{
			"auto_map": map[string]any{"AutoTokenizer": "tokenization_qwen4.Qwen4Tokenizer"},
		})
		if err := os.WriteFile(filepath.Join(dir, "tokenization_qwen4.py"), []byte("def apply_chat_template(self):\n    pass\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "chat_template.jinja"), []byte("{{ messages }}"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, raw, err := candReadModelTemplate(dir, "")
		if err != nil {
			t.Fatalf("candReadModelTemplate: %v", err)
		}
		if string(raw) != "{{ messages }}" {
			t.Fatalf("expected chat_template.jinja precedence, got %q", string(raw))
		}
	})

	t.Run("custom_without_apply_chat_template_stays_blocked", func(t *testing.T) {
		dir := t.TempDir()
		writeJSONFixture(t, filepath.Join(dir, "tokenizer_config.json"), map[string]any{
			"auto_map": map[string]any{"AutoTokenizer": "tokenization_plain.PlainTokenizer"},
		})
		if err := os.WriteFile(filepath.Join(dir, "tokenization_plain.py"), []byte("class PlainTokenizer:\n    pass\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, _, err := candReadModelTemplate(dir, "")
		var pe *provisioning.PreparationError
		if !errors.As(err, &pe) || pe.Reason != "local_engine_chat_template_unavailable" {
			t.Fatalf("expected local_engine_chat_template_unavailable, got %v", err)
		}
	})
}
