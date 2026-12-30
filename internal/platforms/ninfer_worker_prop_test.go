package platforms

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/evidence"
)

type propNinferV4Obj struct {
	id, kind, format, layout string
	shape                    []uint64
	data                     []byte
}

func buildPropNinferV4(components, metadata map[string]any, objs []propNinferV4Obj, linearExtent bool) []byte {
	pool := []byte{0}
	strOff := map[string]uint32{}
	strRef := func(s string) uint32 {
		if s == "" {
			return 0
		}
		if off, ok := strOff[s]; ok {
			return off
		}
		off := uint32(len(pool))
		pool = append(pool, s...)
		pool = append(pool, 0)
		strOff[s] = off
		return off
	}
	var payload, objectsSec, shapesSec []byte
	var tensorIndices []uint32
	for _, obj := range objs {
		offset := uint64(len(payload))
		payload = append(payload, obj.data...)
		format := obj.format
		if obj.kind == "resource" {
			format = "raw_bytes_v1"
		}
		shapeFirst := uint32(len(shapesSec) / 8)
		for _, d := range obj.shape {
			shapesSec = binary.LittleEndian.AppendUint64(shapesSec, d)
		}
		layoutRef, rank := uint32(0), uint32(0)
		if obj.kind == "tensor" {
			layoutRef, rank = strRef(obj.layout), uint32(len(obj.shape))
			tensorIndices = append(tensorIndices, uint32(len(objectsSec)/48))
		}
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, strRef(obj.id))
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, strRef(format))
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, layoutRef)
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, shapeFirst)
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, rank)
		objectsSec = binary.LittleEndian.AppendUint32(objectsSec, 0)
		objectsSec = binary.LittleEndian.AppendUint64(objectsSec, offset)
		objectsSec = binary.LittleEndian.AppendUint64(objectsSec, uint64(len(obj.data)))
		objectsSec = binary.LittleEndian.AppendUint64(objectsSec, 1)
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
	coldRaw, _ := json.Marshal(map[string]any{"components": components, "metadata": metadata, "provenance": map[string]any{"source": "prop"}})
	var extentsSec []byte
	if linearExtent {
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
	dirBody := append(desc, body...)
	header := make([]byte, 16)
	binary.LittleEndian.PutUint32(header[0:4], count)
	binary.LittleEndian.PutUint32(header[8:12], crc32.ChecksumIEEE(dirBody))
	directory := append(header, dirBody...)
	payloadStart := (32 + len(directory) + 4095) / 4096 * 4096
	raw := make([]byte, payloadStart+len(payload))
	copy(raw, "NINFER\x00")
	raw[7] = 4
	binary.LittleEndian.PutUint64(raw[8:16], uint64(len(directory)))
	copy(raw[16:32], bytes.Repeat([]byte{0x22}, 16))
	copy(raw[32:], directory)
	copy(raw[payloadStart:], payload)
	return raw
}

func buildPropNinferV3(dir map[string]any, payload []byte) []byte {
	dirRaw, _ := json.Marshal(dir)
	payloadStart := (32 + len(dirRaw) + 4095) / 4096 * 4096
	raw := make([]byte, payloadStart+len(payload))
	copy(raw, "NINFER\x00")
	raw[7] = 3
	binary.LittleEndian.PutUint64(raw[8:16], uint64(len(dirRaw)))
	copy(raw[32:], dirRaw)
	copy(raw[payloadStart:], payload)
	return raw
}

func TestPropNinferV4ContainerRoundTripCRCAndTemplateParity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tmp := t.TempDir()
		modelName := "Model-" + rapid.StringMatching(`[A-Za-z0-9]{3,10}`).Draw(rt, "modelName")
		arch := rapid.SampledFrom([]string{"inkling2", "qwen3", "llama"}).Draw(rt, "arch")
		ctxLen := int64(rapid.SampledFrom([]int{4096, 8192, 32768, 131072}).Draw(rt, "ctxLen"))
		tplMode := rapid.SampledFrom([]string{"jinja_and_tok", "tok_with_tpl", "tok_no_tpl"}).Draw(rt, "tplMode")
		mtpMode := rapid.SampledFrom([]string{"none", "dspark_only", "mtp_comp", "mtp_obj"}).Draw(rt, "mtpMode")
		linearExtent := rapid.Bool().Draw(rt, "linearExtent")
		jinjaTpl := "{% for m in messages %}" + rapid.StringMatching(`[a-z0-9_]{3,12}`).Draw(rt, "tplTok") + "{{ m.content }}{% endfor %}"
		tokTpl := "tok-tpl-" + rapid.StringMatching(`[a-z0-9]{3,10}`).Draw(rt, "tokTpl")

		resources := map[string]any{"tokenizer_config.json": "res/tok_cfg"}
		objs := []propNinferV4Obj{
			{id: "w.test", kind: "tensor", format: "bf16", layout: "contiguous_le_v1", shape: []uint64{2, 2}, data: make([]byte, 8)},
		}

		wantTplOK := false
		wantTpl := ""
		switch tplMode {
		case "jinja_and_tok":
			resources["chat_template.jinja"] = "res/tpl"
			objs = append(objs,
				propNinferV4Obj{id: "res/tpl", kind: "resource", data: []byte(jinjaTpl)},
				propNinferV4Obj{id: "res/tok_cfg", kind: "resource", data: []byte(fmt.Sprintf(`{"chat_template":%q}`, tokTpl))},
			)
			wantTplOK = true
			wantTpl = jinjaTpl
		case "tok_with_tpl":
			objs = append(objs,
				propNinferV4Obj{id: "res/tok_cfg", kind: "resource", data: []byte(fmt.Sprintf(`{"chat_template":%q}`, tokTpl))},
			)
			wantTplOK = true
			wantTpl = tokTpl
		case "tok_no_tpl":
			objs = append(objs,
				propNinferV4Obj{id: "res/tok_cfg", kind: "resource", data: []byte(`{"pad_token":"<|end|>"}`)},
			)
			wantTplOK = false
		}

		comps := map[string]any{
			"text": map[string]any{
				"config":    map[string]any{"model_type": arch, "max_position_embeddings": ctxLen},
				"resources": resources,
			},
		}
		wantMTP := false
		switch mtpMode {
		case "dspark_only":
			comps["dspark"] = map[string]any{"config": map[string]any{"model_type": "dspark"}, "target": "text"}
			comps["eagle3"] = map[string]any{"config": map[string]any{"model_type": "eagle3"}, "target": "text"}
		case "mtp_comp":
			comps["mtp"] = map[string]any{"config": map[string]any{"model_type": "mtp"}, "target": "text"}
			wantMTP = true
		case "mtp_obj":
			objs = append(objs, propNinferV4Obj{id: "mtp.0.weight", kind: "tensor", format: "bf16", layout: "contiguous_le_v1", shape: []uint64{2}, data: make([]byte, 4)})
			wantMTP = true
		}

		raw := buildPropNinferV4(comps, map[string]any{"name": modelName}, objs, linearExtent)
		path := filepath.Join(tmp, "model.ninfer")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			rt.Fatalf("write v4 ninfer: %v", err)
		}

		info := InspectNinferFile(path, "fallback")
		if info["status"] != "available" || info["version"] != 4 || info["name"] != modelName || info["architecture"] != arch || info["context_length"] != ctxLen {
			rt.Fatalf("InspectNinferFile v4 mismatch: %#v", info)
		}
		if info["has_mtp"] != wantMTP {
			rt.Fatalf("has_mtp = %v, want %v (mode=%s)", info["has_mtp"], wantMTP, mtpMode)
		}
		gotTpl, readOK := ReadNinferChatTemplate(path)
		if info["chat_template_available"] != readOK || readOK != wantTplOK {
			rt.Fatalf("template parity mismatch (%s): inspect=%v readOK=%v want=%v", tplMode, info["chat_template_available"], readOK, wantTplOK)
		}
		if wantTplOK && string(gotTpl) != wantTpl {
			rt.Fatalf("template text = %q, want %q", string(gotTpl), wantTpl)
		}

		dirLen := int(binary.LittleEndian.Uint64(raw[8:16]))
		flipOff := rapid.IntRange(32+16, 32+dirLen-1).Draw(rt, "flipOff")
		flipMask := byte(1 << rapid.IntRange(0, 7).Draw(rt, "flipBit"))
		corrupt := bytes.Clone(raw)
		corrupt[flipOff] ^= flipMask
		corruptPath := filepath.Join(tmp, "corrupt.ninfer")
		if err := os.WriteFile(corruptPath, corrupt, 0o600); err != nil {
			rt.Fatalf("write corrupt v4: %v", err)
		}
		if cInfo := InspectNinferFile(corruptPath, ""); cInfo["status"] != "unavailable" {
			rt.Fatalf("bit-flip at %d not rejected by CRC32: %#v", flipOff, cInfo)
		}
		if _, ok := ReadNinferChatTemplate(corruptPath); ok {
			rt.Fatalf("bit-flip at %d still readable via ReadNinferChatTemplate", flipOff)
		}
	})
}

func TestPropNinferV3OpaqueJinjaResourceDetection(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tmp := t.TempDir()
		opaqueID := "res/opaque-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "opaqueID")
		tplBody := "{{ messages[0].content }}-" + rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "tplBody")

		dir := map[string]any{
			"metadata": map[string]any{"name": "Opaque-V3"},
			"components": map[string]any{
				"text": map[string]any{
					"config":    map[string]any{"model_type": "qwen3", "max_position_embeddings": int64(8192)},
					"resources": map[string]any{"chat_template.jinja": opaqueID},
				},
			},
			"objects": []any{
				map[string]any{
					"id":       opaqueID,
					"kind":     "resource",
					"encoding": "raw_bytes_v1",
					"offset":   int64(0),
					"bytes":    int64(len(tplBody)),
				},
			},
		}
		raw := buildPropNinferV3(dir, []byte(tplBody))
		p := filepath.Join(tmp, "v3-opaque.ninfer")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			rt.Fatalf("write v3: %v", err)
		}
		info := InspectNinferFile(p, "fallback")
		if info["status"] != "available" || info["chat_template_available"] != true {
			rt.Fatalf("InspectNinferFile missed opaque chat_template.jinja resource %q: %#v", opaqueID, info)
		}
	})
}

func TestPropNinferJinjaPriorityOverTokenizerConfig(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tmp := t.TempDir()
		jinjaID := "res/j-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "jID")
		tokID := "res/t-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "tID")
		jinjaTpl := "{% raw %}jinja-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "jTpl") + "{% endraw %}"
		tokPayload := []byte(fmt.Sprintf(`{"chat_template":"fallback-%s"}`, rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "tTpl")))
		jinjaKey := rapid.SampledFrom([]string{"chat_template.jinja", "custom.jinja"}).Draw(rt, "jinjaKey")

		payload := append(append([]byte(nil), tokPayload...), []byte(jinjaTpl)...)
		tokObj := map[string]any{"id": tokID, "kind": "resource", "encoding": "raw_bytes_v1", "offset": int64(0), "bytes": int64(len(tokPayload))}
		jinjaObj := map[string]any{"id": jinjaID, "kind": "resource", "encoding": "raw_bytes_v1", "offset": int64(len(tokPayload)), "bytes": int64(len(jinjaTpl))}
		objects := []any{tokObj, jinjaObj}
		if rapid.Bool().Draw(rt, "swapOrder") {
			objects = []any{jinjaObj, tokObj}
		}

		dir := map[string]any{
			"metadata": map[string]any{"name": "Priority-V3"},
			"components": map[string]any{
				"text": map[string]any{
					"config": map[string]any{"model_type": "qwen3", "max_position_embeddings": int64(8192)},
					"resources": map[string]any{
						jinjaKey:                jinjaID,
						"tokenizer_config.json": tokID,
					},
				},
			},
			"objects": objects,
		}

		obj, isTok := ninferSelectChatTemplateObject(dir)
		if obj == nil || isTok || obj["id"] != jinjaID {
			rt.Fatalf("ninferSelectChatTemplateObject picked (%#v, isTok=%v), want jinja id=%q", obj, isTok, jinjaID)
		}

		p := filepath.Join(tmp, "priority.ninfer")
		if err := os.WriteFile(p, buildPropNinferV3(dir, payload), 0o600); err != nil {
			rt.Fatalf("write v3: %v", err)
		}
		got, ok := ReadNinferChatTemplate(p)
		if !ok || string(got) != jinjaTpl {
			rt.Fatalf("ReadNinferChatTemplate = (%q, %v), want (%q, true)", string(got), ok, jinjaTpl)
		}
	})
}

func TestPropPlatformsObserveWorkerTreeSettleAndRetry(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rootPID := rapid.IntRange(100, 9999).Draw(rt, "rootPID")
		nBase := rapid.IntRange(0, 4).Draw(rt, "nBase")
		baseRows := make([]map[string]any, nBase)
		for i := 0; i < nBase; i++ {
			baseRows[i] = map[string]any{
				"pid":               rootPID + i + 1,
				"parent_pid":        rootPID,
				"start_ticks":       int64(1000 + i),
				"executable_sha256": fmt.Sprintf("%064x", i+1),
			}
		}
		transientRows := append(append([]map[string]any(nil), baseRows...), map[string]any{
			"pid":               rootPID + 99,
			"parent_pid":        rootPID,
			"start_ticks":       int64(9999),
			"executable_sha256": fmt.Sprintf("%064x", 99),
		})

		if !workerRowsEqual(baseRows, baseRows) || workerRowsEqual(baseRows, transientRows) {
			rt.Fatal("workerRowsEqual reflexivity/inequality violated")
		}

		if _, err := observeWorkerTreeWith(0, func(int) ([]map[string]any, error) { return baseRows, nil }, func(time.Duration) {}, func(int) (int64, error) { return 1, nil }); !errors.Is(err, os.ErrNotExist) {
			rt.Fatalf("rootPID=0 got err=%v, want os.ErrNotExist", err)
		}

		calls := 0
		_, err := observeWorkerTreeWith(rootPID, func(int) ([]map[string]any, error) {
			calls++
			if calls%2 == 1 {
				return transientRows, nil
			}
			return baseRows, nil
		}, func(time.Duration) {}, func(int) (int64, error) { return 1, nil })
		var pe *evidence.PreflightError
		if !errors.As(err, &pe) || pe.Code != "local_engine_worker_tree_changed" {
			rt.Fatalf("always-transient worker tree got err=%v, want local_engine_worker_tree_changed", err)
		}

		failAttempts := rapid.IntRange(1, workerTreeRetryAttempts-1).Draw(rt, "failAttempts")
		retryErr := rapid.SampledFrom([]error{
			os.ErrPermission,
			os.ErrNotExist,
			preflightErr("local_engine_worker_tree_changed"),
		}).Draw(rt, "retryErr")
		obsIdx := 0
		got, err := observeWorkerTreeWith(rootPID, func(int) ([]map[string]any, error) {
			obsIdx++
			if obsIdx <= failAttempts {
				return nil, retryErr
			}
			return baseRows, nil
		}, func(time.Duration) {}, func(int) (int64, error) { return 42, nil })
		if err != nil || !workerRowsEqual(got, baseRows) {
			rt.Fatalf("transient retryable error (k=%d, err=%v) failed: got=%v err=%v", failAttempts, retryErr, got, err)
		}

		permCalls := 0
		_, err = observeWorkerTreeWith(rootPID, func(int) ([]map[string]any, error) {
			permCalls++
			return nil, os.ErrPermission
		}, func(time.Duration) {}, func(int) (int64, error) { return 42, nil })
		if !errors.Is(err, os.ErrPermission) || permCalls != workerTreeRetryAttempts {
			rt.Fatalf("persistent permission error: calls=%d err=%v, want calls=%d os.ErrPermission", permCalls, err, workerTreeRetryAttempts)
		}

		deadCalls := 0
		_, err = observeWorkerTreeWith(rootPID, func(int) ([]map[string]any, error) {
			deadCalls++
			return nil, os.ErrPermission
		}, func(time.Duration) {}, func(int) (int64, error) { return 0, os.ErrNotExist })
		if !errors.Is(err, os.ErrPermission) || deadCalls != 1 {
			rt.Fatalf("dead root should stop retries immediately: calls=%d err=%v", deadCalls, err)
		}

		nonRetryCalls := 0
		_, err = observeWorkerTreeWith(rootPID, func(int) ([]map[string]any, error) {
			nonRetryCalls++
			return nil, preflightErr("local_engine_service_user_mismatch")
		}, func(time.Duration) {}, func(int) (int64, error) { return 42, nil })
		if !errors.As(err, &pe) || pe.Code != "local_engine_service_user_mismatch" || nonRetryCalls != 1 {
			rt.Fatalf("non-retryable error retried unexpectedly: calls=%d err=%v", nonRetryCalls, err)
		}
	})
}
