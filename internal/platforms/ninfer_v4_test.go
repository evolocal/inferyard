package platforms

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

type testV4Object struct {
	id       string
	kind     string
	format   string
	layout   string
	shape    []uint64
	data     []byte
	divisors uint64
}

type testV4Spec struct {
	components   map[string]any
	metadata     map[string]any
	provenance   map[string]any
	objects      []testV4Object
	linearExtent bool
	artifactID   [16]byte
}

func neutrinoV4Spec(tpl string) testV4Spec {
	comps := map[string]any{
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
				"chat_template.jinja":    "resource/text/chat_template.jinja",
				"generation_config.json": "resource/text/generation_config.json",
				"tokenizer.json":         "resource/text/tokenizer.json",
				"tokenizer_config.json":  "resource/text/tokenizer_config.json",
			},
		},
		"vision": map[string]any{
			"config":    map[string]any{"model_type": "inkling2_vision"},
			"resources": map[string]any{"processor_config.json": "resource/vision/processor_config.json"},
			"target":    "text",
		},
		"dspark": map[string]any{"config": map[string]any{"model_type": "inkling2_dspark"}, "target": "text"},
		"eagle3": map[string]any{"config": map[string]any{"model_type": "inkling2_eagle3"}, "target": "text"},
	}
	return testV4Spec{
		components: comps,
		metadata:   map[string]any{"name": "Neutrino-2"},
		provenance: map[string]any{"source": "test"},
		objects: []testV4Object{
			{id: "resource/text/tokenizer.json", kind: "resource", data: []byte(`{"version":"1.0"}`)},
			{id: "resource/text/chat_template.jinja", kind: "resource", data: []byte(tpl)},
			{id: "resource/text/tokenizer_config.json", kind: "resource", data: []byte(`{"chat_template":"fallback"}`)},
			{id: "resource/text/generation_config.json", kind: "resource", data: []byte(`{}`)},
			{id: "resource/vision/processor_config.json", kind: "resource", data: []byte(`{}`)},
			{id: "w.test", kind: "tensor", format: "bf16", layout: "contiguous_le_v1", shape: []uint64{2, 2}, data: make([]byte, 8)},
		},
	}
}

func writeTestNinferV4(t *testing.T, path string, spec testV4Spec) string {
	t.Helper()
	pool := []byte{0}
	strOffsets := map[string]uint32{}
	strRef := func(s string) uint32 {
		if s == "" {
			return 0
		}
		if off, ok := strOffsets[s]; ok {
			return off
		}
		off := uint32(len(pool))
		pool = append(pool, s...)
		pool = append(pool, 0)
		strOffsets[s] = off
		return off
	}
	var payload, objectsSec, shapesSec []byte
	tensorIndices := []uint32{}
	for _, obj := range spec.objects {
		offset := uint64(len(payload))
		payload = append(payload, obj.data...)
		format := obj.format
		if obj.kind == "resource" {
			format = "raw_bytes_v1"
		}
		shapeFirst := uint32(len(shapesSec) / 8)
		for _, dim := range obj.shape {
			shapesSec = binary.LittleEndian.AppendUint64(shapesSec, dim)
		}
		layoutRef := uint32(0)
		rank := uint32(0)
		if obj.kind == "tensor" {
			layoutRef = strRef(obj.layout)
			rank = uint32(len(obj.shape))
			tensorIndices = append(tensorIndices, uint32(len(objectsSec)/48))
		}
		divisors := obj.divisors
		if divisors == 0 {
			divisors = 1
		}
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, strRef(obj.id))
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, strRef(format))
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, layoutRef)
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, shapeFirst)
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, rank)
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, 0)
		objectsSec = binary.LittleEndian.AppendUint64(objectsSec, offset)
		objectsSec = binary.LittleEndian.AppendUint64(objectsSec, uint64(len(obj.data)))
		objectsSec = binary.LittleEndian.AppendUint64(objectsSec, divisors)
	}
	filesSec := binary.LittleEndian.AppendUint32(nil, 0)
	filesSec = binary.LittleEndian.AppendUint64(filesSec, uint64(len(payload)))
	var bindingsSec, partsSec, usesSec []byte
	if len(tensorIndices) > 0 {
		partsSec = binary.LittleEndian.AppendUint32(partsSec, tensorIndices[0])
		partsSec = binary.LittleEndian.AppendUint64(partsSec, 0)
		partsSec = binary.LittleEndian.AppendUint64(partsSec, 0)
		bindingsSec = binary.LittleEndian.AppendUint32(bindingsSec, strRef("text/final_norm"))
		bindingsSec = binary.LittleEndian.AppendUint32(bindingsSec, 0)
		bindingsSec = binary.LittleEndian.AppendUint32(bindingsSec, 0)
		usesSec = binary.LittleEndian.AppendUint32(usesSec, strRef("text/final_norm"))
		usesSec = binary.LittleEndian.AppendUint32(usesSec, strRef("text/final_norm_input"))
		usesSec = binary.LittleEndian.AppendUint32(usesSec, 0)
		usesSec = binary.LittleEndian.AppendUint32(usesSec, 0)
		usesSec = binary.LittleEndian.AppendUint32(usesSec, 0)
	}
	cold := map[string]any{"components": spec.components}
	if spec.metadata != nil {
		cold["metadata"] = spec.metadata
	}
	if spec.provenance != nil {
		cold["provenance"] = spec.provenance
	}
	coldRaw, err := json.Marshal(cold)
	if err != nil {
		t.Fatal(err)
	}
	var extentsSec []byte
	if spec.linearExtent {
		extentsSec = binary.LittleEndian.AppendUint64(extentsSec, 0)
		extentsSec = binary.LittleEndian.AppendUint64(extentsSec, 0)
		extentsSec = binary.LittleEndian.AppendUint64(extentsSec, uint64(len(payload)))
		extentsSec = binary.LittleEndian.AppendUint32(extentsSec, 0)
		extentsSec = binary.LittleEndian.AppendUint32(extentsSec, 0)
	}
	hashes := make([]byte, 64+32*(len(objectsSec)/48))
	sections := map[uint32][]byte{
		1: pool, 2: filesSec, 3: objectsSec, 4: shapesSec, 5: bindingsSec, 6: partsSec,
		7: usesSec, 8: nil, 9: coldRaw, 10: extentsSec, 11: hashes,
	}
	const count = 11
	at := 16 + count*24
	desc := make([]byte, 0, count*24)
	body := make([]byte, 0, len(pool)+len(objectsSec)+len(coldRaw)+128)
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
	artifactID := spec.artifactID
	if artifactID == ([16]byte{}) {
		copy(artifactID[:], bytes.Repeat([]byte{0x11}, 16))
	}
	copy(raw[16:32], artifactID[:])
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

func TestNinferV4NeutrinoDirectoryShapeAndTemplate(t *testing.T) {
	tmp := t.TempDir()
	tpl := "{% for m in messages %}{{ m.content }}{% endfor %}"
	model := writeTestNinferV4(t, filepath.Join(tmp, "Neutrino-2-ninferall-v4.ninfer"), neutrinoV4Spec(tpl))
	info := InspectNinferFile(model, "fallback")
	if info["status"] != "available" || info["version"] != 4 || info["name"] != "Neutrino-2" ||
		info["architecture"] != "inkling2" || info["context_length"] != int64(131072) ||
		info["has_mtp"] != false || info["chat_template_available"] != true ||
		info["block_count"] != int64(24) || info["head_count_kv"] != int64(8) || info["head_dim"] != int64(128) {
		t.Fatalf("v4 inspect = %#v", info)
	}
	if info["size_bytes"] != mustStatSize(t, model) {
		t.Fatalf("size_bytes = %v want %d", info["size_bytes"], mustStatSize(t, model))
	}
	if tplRaw, ok := ReadNinferChatTemplate(model); !ok || string(tplRaw) != tpl {
		t.Fatalf("v4 template = (%q, %v)", tplRaw, ok)
	}
	raw, err := os.ReadFile(model)
	if err != nil {
		t.Fatal(err)
	}
	dirLen := int(binary.LittleEndian.Uint64(raw[8:16]))
	payloadStart := (32 + dirLen + 4095) / 4096 * 4096
	if !bytes.Contains(raw[payloadStart:], []byte(tpl)) || payloadStart%4096 != 0 {
		t.Fatalf("v4 payload alignment mismatch: dirLen=%d payloadStart=%d", dirLen, payloadStart)
	}
}

func TestNinferV4TokenizerConfigTemplateAndExtents(t *testing.T) {
	tmp := t.TempDir()
	tpl := "{{ messages[0].content }}"
	spec := testV4Spec{
		components: map[string]any{
			"text": map[string]any{
				"config":    map[string]any{"model_type": "qwen3", "max_position_embeddings": int64(8192)},
				"resources": map[string]any{"tokenizer_config.json": "r.tokenizer_config"},
			},
		},
		metadata:     map[string]any{"name": "V4-Tokenizer"},
		objects:      []testV4Object{{id: "r.tokenizer_config", kind: "resource", data: []byte(`{"chat_template":"{{ messages[0].content }}"}`)}},
		linearExtent: true,
	}
	model := writeTestNinferV4(t, filepath.Join(tmp, "v4-tokenizer.ninfer"), spec)
	if got, ok := ReadNinferChatTemplate(model); !ok || string(got) != tpl {
		t.Fatalf("v4 tokenizer_config template = (%q, %v)", got, ok)
	}
	info := InspectNinferFile(model, "")
	if info["status"] != "available" || info["name"] != "V4-Tokenizer" || info["chat_template_available"] != true || info["context_length"] != int64(8192) {
		t.Fatalf("v4 tokenizer inspect = %#v", info)
	}
}

func TestNinferV4TokenizerConfigWithoutChatTemplateUnavailable(t *testing.T) {
	tmp := t.TempDir()
	spec := testV4Spec{
		components: map[string]any{
			"text": map[string]any{
				"config":    map[string]any{"model_type": "qwen3", "max_position_embeddings": int64(8192)},
				"resources": map[string]any{"tokenizer_config.json": "r.tokenizer_config"},
			},
		},
		metadata: map[string]any{"name": "V4-Base"},
		objects:  []testV4Object{{id: "r.tokenizer_config", kind: "resource", data: []byte(`{"pad_token":"<|endoftext|>"}`)}},
	}
	model := writeTestNinferV4(t, filepath.Join(tmp, "v4-base-tokenizer.ninfer"), spec)
	info := InspectNinferFile(model, "")
	if info["status"] != "available" || info["chat_template_available"] != false {
		t.Fatalf("v4 base tokenizer inspect = %#v", info)
	}
	if _, ok := ReadNinferChatTemplate(model); ok {
		t.Fatal("v4 tokenizer_config without chat_template must not be readable")
	}
}

func TestNinferV4MTPDetectionRequiresMTPComponentOrObject(t *testing.T) {
	tmp := t.TempDir()
	plain := writeTestNinferV4(t, filepath.Join(tmp, "draft-only.ninfer"), neutrinoV4Spec("{{ messages }}"))
	if InspectNinferFile(plain, "")["has_mtp"] != false {
		t.Fatal("dspark/eagle3 must not be reported as MTP")
	}
	withComponent := neutrinoV4Spec("{{ messages }}")
	withComponent.components["mtp"] = map[string]any{"config": map[string]any{"model_type": "mtp"}, "target": "text"}
	withCompPath := writeTestNinferV4(t, filepath.Join(tmp, "with-mtp.ninfer"), withComponent)
	if InspectNinferFile(withCompPath, "")["has_mtp"] != true {
		t.Fatal("mtp component should set has_mtp")
	}
	withObject := neutrinoV4Spec("{{ messages }}")
	withObject.objects = append(withObject.objects, testV4Object{id: "mtp.0.weight", kind: "tensor", format: "bf16", layout: "contiguous_le_v1", shape: []uint64{2}, data: make([]byte, 4)})
	withObjPath := writeTestNinferV4(t, filepath.Join(tmp, "with-mtp-object.ninfer"), withObject)
	if InspectNinferFile(withObjPath, "")["has_mtp"] != true {
		t.Fatal("mtp object prefix should set has_mtp")
	}
}

func TestNinferV4RejectsInvalidHeadersAndDirectories(t *testing.T) {
	tmp := t.TempDir()
	valid := writeTestNinferV4(t, filepath.Join(tmp, "valid.ninfer"), neutrinoV4Spec("{{ messages }}"))
	raw, err := os.ReadFile(valid)
	if err != nil {
		t.Fatal(err)
	}
	assertRejected := func(name string, data []byte) {
		t.Helper()
		path := filepath.Join(tmp, name+".ninfer")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if info := InspectNinferFile(path, ""); info["status"] != "unavailable" || info["reason"] != "invalid_or_unreadable_ninfer" {
			t.Fatalf("%s inspect = %#v", name, info)
		}
		if _, ok := ReadNinferChatTemplate(path); ok {
			t.Fatalf("%s template unexpectedly readable", name)
		}
	}
	withVersion := func(ver byte) []byte {
		cloned := bytes.Clone(raw)
		cloned[7] = ver
		return cloned
	}
	assertRejected("bad-version-1", withVersion(1))
	assertRejected("bad-version-5", withVersion(5))
	assertRejected("truncated-header", raw[:15])
	assertRejected("truncated-v4-header", raw[:24])
	badMagic := bytes.Clone(raw)
	badMagic[0] = 'X'
	assertRejected("bad-magic", badMagic)
	shortDir := bytes.Clone(raw)
	binary.LittleEndian.PutUint64(shortDir[8:16], uint64(len(raw)))
	assertRejected("directory-overflow", shortDir)
	truncatedDir := bytes.Clone(raw)
	binary.LittleEndian.PutUint64(truncatedDir[8:16], uint64(len(raw)-32))
	assertRejected("directory-truncated", truncatedDir)
	badCRC := bytes.Clone(raw)
	badCRC[32+16+24] ^= 0xff
	assertRejected("bad-crc", badCRC)
	badFlags := bytes.Clone(raw)
	binary.LittleEndian.PutUint32(badFlags[32+16+4:32+16+8], 0)
	assertRejected("bad-section-flags", badFlags)
	badPayload := bytes.Clone(raw)
	badPayload = badPayload[:len(badPayload)-1]
	assertRejected("truncated-payload", badPayload)
	missingResource := neutrinoV4Spec("{{ messages }}")
	res := asMap(asMap(missingResource.components["text"])["resources"])
	res["chat_template.jinja"] = "resource/text/missing.jinja"
	assertRejected("missing-resource", func() []byte {
		p := writeTestNinferV4(t, filepath.Join(tmp, "missing-resource-src.ninfer"), missingResource)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}())
}

func TestAssetScanDiscoversNinferV4(t *testing.T) {
	root := t.TempDir()
	models := filepath.Join(root, "models")
	model := writeTestNinferV4(t, filepath.Join(models, "neutrino", "Neutrino-2-ninferall-v4.ninfer"), neutrinoV4Spec("{{ messages }}"))
	res, err := ScanAssets(t.Context(), ScanAssetsOptions{ModelsRoots: []string{models}})
	if err != nil {
		t.Fatalf("ScanAssets: %v", err)
	}
	found := false
	for _, m := range asMapSlice(res.Details["models"]) {
		if asString(m["path"]) == safeResolveText(model) {
			found = true
			if m["format"] != "ninfer" || m["name"] != "Neutrino-2" || m["context_length"] != int64(131072) || m["available"] != true {
				t.Fatalf("scanned v4 = %#v", m)
			}
		}
	}
	if !found {
		t.Fatalf("v4 model not discovered: %#v", res.Details["models"])
	}
}
