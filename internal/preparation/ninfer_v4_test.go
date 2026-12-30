package preparation

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/engines"
)

func prepNeutrinoV4Components() map[string]any {
	return map[string]any{
		"text": map[string]any{
			"config": map[string]any{
				"architectures":           []any{"Inkling2ForCausalLM"},
				"model_type":              "inkling2",
				"max_position_embeddings": int64(131072),
				"num_hidden_layers":       int64(24),
				"hidden_size":             int64(2304),
				"head_dim":                int64(128),
				"num_attention_heads":     int64(24),
				"num_key_value_heads":     int64(8),
			},
			"resources": map[string]any{
				"chat_template.jinja":   "resource/text/chat_template.jinja",
				"tokenizer_config.json": "resource/text/tokenizer_config.json",
			},
		},
		"vision": map[string]any{"config": map[string]any{"model_type": "inkling2_vision"}, "target": "text"},
		"dspark": map[string]any{"config": map[string]any{"model_type": "inkling2_dspark"}, "target": "text"},
		"eagle3": map[string]any{"config": map[string]any{"model_type": "inkling2_eagle3"}, "target": "text"},
	}
}

func writePrepNInferV4(t *testing.T, path, tpl string, extraComponents map[string]any) string {
	t.Helper()
	components := prepNeutrinoV4Components()
	for name, comp := range extraComponents {
		components[name] = comp
	}
	resources := []struct {
		id   string
		data []byte
	}{
		{"resource/text/chat_template.jinja", []byte(tpl)},
		{"resource/text/tokenizer_config.json", []byte(`{"chat_template":"fallback"}`)},
	}
	pool := []byte{0}
	offsets := map[string]uint32{}
	ref := func(s string) uint32 {
		if s == "" {
			return 0
		}
		if off, ok := offsets[s]; ok {
			return off
		}
		off := uint32(len(pool))
		pool = append(pool, s...)
		pool = append(pool, 0)
		offsets[s] = off
		return off
	}
	var payload, objects []byte
	for _, res := range resources {
		offset := uint64(len(payload))
		payload = append(payload, res.data...)
		objects = binary.LittleEndian.AppendUint32(objects, ref(res.id))
		objects = binary.LittleEndian.AppendUint32(objects, ref("raw_bytes_v1"))
		objects = binary.LittleEndian.AppendUint32(objects, 0)
		objects = binary.LittleEndian.AppendUint32(objects, 0)
		objects = binary.LittleEndian.AppendUint32(objects, 0)
		objects = binary.LittleEndian.AppendUint32(objects, 0)
		objects = binary.LittleEndian.AppendUint64(objects, offset)
		objects = binary.LittleEndian.AppendUint64(objects, uint64(len(res.data)))
		objects = binary.LittleEndian.AppendUint64(objects, 1)
	}
	files := binary.LittleEndian.AppendUint32(nil, 0)
	files = binary.LittleEndian.AppendUint64(files, uint64(len(payload)))
	coldRaw, err := json.Marshal(map[string]any{"components": components, "metadata": map[string]any{"name": "Neutrino-2"}})
	if err != nil {
		t.Fatal(err)
	}
	sections := map[uint32][]byte{
		1: pool, 2: files, 3: objects, 4: nil, 5: nil, 6: nil, 7: nil, 8: nil, 9: coldRaw,
		10: nil, 11: make([]byte, 64+32*len(resources)),
	}
	const count = 11
	at := 16 + count*24
	desc := make([]byte, 0, count*24)
	body := make([]byte, 0, len(pool)+len(objects)+len(coldRaw)+256)
	for tag := uint32(1); tag <= count; tag++ {
		part := sections[tag]
		desc = binary.LittleEndian.AppendUint32(desc, tag)
		desc = binary.LittleEndian.AppendUint32(desc, 1)
		desc = binary.LittleEndian.AppendUint64(desc, uint64(at))
		desc = binary.LittleEndian.AppendUint64(desc, uint64(len(part)))
		body = append(body, part...)
		at += len(part)
	}
	directoryBody := append(desc, body...)
	header := make([]byte, 16)
	binary.LittleEndian.PutUint32(header[0:4], count)
	binary.LittleEndian.PutUint32(header[8:12], crc32.ChecksumIEEE(directoryBody))
	directory := append(header, directoryBody...)
	payloadStart := (32 + len(directory) + 4095) / 4096 * 4096
	raw := make([]byte, payloadStart+len(payload))
	copy(raw, "NINFER\x00")
	raw[7] = 4
	binary.LittleEndian.PutUint64(raw[8:16], uint64(len(directory)))
	copy(raw[16:32], bytes.Repeat([]byte{0x22}, 16))
	copy(raw[32:], directory)
	copy(raw[payloadStart:], payload)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNInferV4NeutrinoTemplateServePlanAndCandidate(t *testing.T) {
	root := t.TempDir()
	exe := writeBytes(t, filepath.Join(root, "engines", "ninfer", "ninfer-serve"), []byte("ninfer-binary"), 0o755)
	tpl := "{% for m in messages %}{{ m.content }}{% endfor %}"
	model := writePrepNInferV4(t, filepath.Join(root, "models", "Neutrino-2-ninferall-v4.ninfer"), tpl, nil)
	displayName, raw, err := candReadModelTemplate(model, "")
	if err != nil || displayName != "Neutrino-2" || string(raw) != tpl {
		t.Fatalf("candReadModelTemplate = (%q, %q, %v)", displayName, raw, err)
	}
	if served, err := validateNinferServeModel(model, 4096); err != nil || served != "Neutrino-2" {
		t.Fatalf("validateNinferServeModel(4096) = (%q, %v)", served, err)
	}
	if served, err := validateNinferServeModel(model, 131072); err != nil || served != "Neutrino-2" {
		t.Fatalf("validateNinferServeModel(131072) = (%q, %v)", served, err)
	}
	if _, err := validateNinferServeModel(model, 131073); err == nil {
		t.Fatal("validateNinferServeModel accepted context beyond max_position_embeddings")
	}
	plan := verifyServePlanSchema(t, "community-ninfer-v4", ServePrepareOptions{
		ModelPath: model, EnginePath: exe, ContextSize: 4096, Port: IntPtr(48931), OutDir: filepath.Join(root, "out-serve"),
	}, "ninfer", false)
	for _, flag := range []string{"--spec", "--draft-tokens", "--adaptive-mtp"} {
		if slices.Contains(plan.Argv, flag) {
			t.Fatalf("v4 Neutrino serve args unexpectedly contain %s: %v", flag, plan.Argv)
		}
	}
	instFile := writeTestInstallation(t, filepath.Join(root, "engines", "ninfer", "installation.json"), "ninfer", exe, filepath.Join(root, "engines", "ninfer"), nil, "", nil)
	inst, err := engines.ReadInstallation(instFile)
	if err != nil {
		t.Fatalf("ReadInstallation: %v", err)
	}
	bctx := &candBatchContext{
		opts:         CreateCandidateOptions{ContextSize: IntPtr(4096), ServedModel: "smollm2-gate"},
		installation: inst, runtime: map[string]any{"installation": inst}, environment: map[string]any{},
		family: "ninfer", system: "Windows", modelInput: model, results: filepath.Join(root, "results"), port: 48858, batchContext: 4096,
	}
	spec, _, err := candResolveTargetLaunch(context.Background(), bctx, filepath.Join(root, "cand"), nil)
	if err != nil {
		t.Fatalf("candResolveTargetLaunch: %v", err)
	}
	wantArgs := []string{
		model, "--max-context", "4096", "--model-id", "smollm2-gate", "--kv-dtype", "int8",
		"--host-cache-mib", "1024", "--host", "127.0.0.1", "--port", "48858",
	}
	if !slices.Equal(spec.args, wantArgs) {
		t.Fatalf("ninfer v4 args = %#v, want %#v", spec.args, wantArgs)
	}
	if err := engines.ValidateLocalArguments("ninfer", spec.args, model, 4096, ""); err != nil {
		t.Fatalf("ValidateLocalArguments: %v", err)
	}
}

func TestNInferV4MTPComponentEnablesSpec(t *testing.T) {
	root := t.TempDir()
	exe := writeBytes(t, filepath.Join(root, "bin", "ninfer-serve"), []byte("ninfer-binary"), 0o755)
	model := writePrepNInferV4(t, filepath.Join(root, "mtp-v4.ninfer"), "{{ messages }}", map[string]any{
		"mtp": map[string]any{"config": map[string]any{"model_type": "mtp"}, "target": "text"},
	})
	spec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "ninfer", "executable": exe, "working_directory": filepath.Dir(exe)},
		ModelPath:    model, ServedModel: "mtp-v4", ContextSize: 4096, Port: 48932, Standalone: true, System: "Windows",
	})
	if err != nil {
		t.Fatalf("BuildLocalLaunchSpec: %v", err)
	}
	idx := slices.Index(spec.StartupArgs, "--spec")
	if idx < 0 || idx+1 >= len(spec.StartupArgs) || spec.StartupArgs[idx+1] != "mtp" {
		t.Fatalf("expected --spec mtp for v4 mtp component, got %v", spec.StartupArgs)
	}
}
