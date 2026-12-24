package platforms

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeTestNInferV3(t *testing.T, path, template string, resourceKey string) string {
	t.Helper()
	dir := map[string]any{
		"metadata": map[string]any{"name": "Qwen-NInfer-V3"},
		"components": map[string]any{
			"text": map[string]any{
				"config":    map[string]any{"model_type": "qwen3", "max_position_embeddings": int64(16384)},
				"resources": map[string]any{resourceKey: "r.chat_template"},
			},
		},
		"objects": []any{map[string]any{
			"id": "r.chat_template", "kind": "resource", "encoding": "raw_bytes_v1",
			"offset": int64(0), "bytes": int64(len(template)),
		}},
		"files": []any{map[string]any{"path": nil, "payload_bytes": int64(len(template))}},
	}
	rawDir, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	payloadStart := (32 + len(rawDir) + 4095) / 4096 * 4096
	buf := make([]byte, payloadStart+len(template))
	copy(buf, "NINFER\x00")
	buf[7] = 3
	binary.LittleEndian.PutUint64(buf[8:16], uint64(len(rawDir)))
	copy(buf[32:], rawDir)
	copy(buf[payloadStart:], template)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestNInferV3DualResources(t *testing.T, path, tokenizerConfig, template string) string {
	t.Helper()
	payload := []byte(tokenizerConfig + template)
	dir := map[string]any{
		"metadata": map[string]any{"name": "Qwen-NInfer-Dual"},
		"components": map[string]any{
			"text": map[string]any{
				"config": map[string]any{"model_type": "qwen3", "max_position_embeddings": int64(16384)},
				"resources": map[string]any{
					"tokenizer_config.json": "r.tokenizer_config",
					"chat_template.jinja":   "r.chat_template",
				},
			},
		},
		"objects": []any{
			map[string]any{"id": "r.tokenizer_config", "kind": "resource", "encoding": "raw_bytes_v1", "offset": int64(0), "bytes": int64(len(tokenizerConfig))},
			map[string]any{"id": "r.chat_template", "kind": "resource", "encoding": "raw_bytes_v1", "offset": int64(len(tokenizerConfig)), "bytes": int64(len(template))},
		},
		"files": []any{map[string]any{"path": nil, "payload_bytes": int64(len(payload))}},
	}
	rawDir, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	payloadStart := (32 + len(rawDir) + 4095) / 4096 * 4096
	buf := make([]byte, payloadStart+len(payload))
	copy(buf, "NINFER\x00")
	buf[7] = 3
	binary.LittleEndian.PutUint64(buf[8:16], uint64(len(rawDir)))
	copy(buf[32:], rawDir)
	copy(buf[payloadStart:], payload)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadNinferChatTemplateV2AndV3Resources(t *testing.T) {
	tmp := t.TempDir()
	v2 := writeTestNinfer(t, filepath.Join(tmp, "v2.ninfer"), 2, map[string]any{
		"metadata":      map[string]any{"name": "Qwen-V2"},
		"components":    map[string]any{"text": map[string]any{"config": map[string]any{"model_type": "qwen3", "max_position_embeddings": 8192}}},
		"chat_template": "{% for m in messages %}{{ m.content }}{% endfor %}",
	})
	if tpl, ok := ReadNinferChatTemplate(v2); !ok || string(tpl) != "{% for m in messages %}{{ m.content }}{% endfor %}" {
		t.Fatalf("v2 template = (%q, %v)", tpl, ok)
	}
	info := InspectNinferFile(v2, "")
	if info["status"] != "available" || info["chat_template_available"] != true {
		t.Fatalf("v2 inspect = %#v", info)
	}

	v3 := writeTestNInferV3(t, filepath.Join(tmp, "v3.ninfer"), "{{ messages[0].content }}", "chat_template.jinja")
	if tpl, ok := ReadNinferChatTemplate(v3); !ok || string(tpl) != "{{ messages[0].content }}" {
		t.Fatalf("v3 resource template = (%q, %v)", tpl, ok)
	}
	info = InspectNinferFile(v3, "")
	if info["status"] != "available" || info["chat_template_available"] != true || info["name"] != "Qwen-NInfer-V3" {
		t.Fatalf("v3 inspect = %#v", info)
	}

	tokCfg := `{"chat_template":"{{ messages[0].content }}"}` + "\n"
	v3Tok := writeTestNInferV3(t, filepath.Join(tmp, "v3-tokenizer.ninfer"), tokCfg, "tokenizer_config.json")
	if tpl, ok := ReadNinferChatTemplate(v3Tok); !ok || string(tpl) != "{{ messages[0].content }}" {
		t.Fatalf("v3 tokenizer_config template = (%q, %v)", tpl, ok)
	}
	// Dual resources: tokenizer_config.json precedes chat_template.jinja in the object table,
	// but the dedicated Jinja resource must win even when tokenizer_config embeds a template.
	for _, tok := range []string{tokCfg, `{"pad_token":"<|endoftext|>"}`} {
		dual := writeTestNInferV3DualResources(t, filepath.Join(tmp, "dual.ninfer"), tok, "{{ messages[0].content }}")
		if tpl, ok := ReadNinferChatTemplate(dual); !ok || string(tpl) != "{{ messages[0].content }}" {
			t.Fatalf("dual resource template = (%q, %v) for tokenizer_config=%s", tpl, ok, tok)
		}
		if info := InspectNinferFile(dual, ""); info["chat_template_available"] != true {
			t.Fatalf("dual resource inspect = %#v", info)
		}
	}
	// Object offset must stay within the aligned entry payload; corrupt offset rejects.
	raw, err := os.ReadFile(v3)
	if err != nil {
		t.Fatal(err)
	}
	bad := bytes.Replace(raw, []byte(`"offset":0`), []byte(`"offset":999999`), 1)
	badPath := filepath.Join(tmp, "bad-offset.ninfer")
	if err := os.WriteFile(badPath, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadNinferChatTemplate(badPath); ok {
		t.Fatal("expected out-of-range chat template offset to fail")
	}
	if _, ok := ReadNinferChatTemplate(filepath.Join(tmp, "missing.ninfer")); ok {
		t.Fatal("expected missing .ninfer to fail")
	}
}
