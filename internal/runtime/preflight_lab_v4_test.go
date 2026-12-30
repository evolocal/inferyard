package runtime

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func runtimeNeutrinoV4Components() M {
	return M{
		"text": M{
			"config": M{
				"model_type":              "inkling2",
				"max_position_embeddings": int64(131072),
			},
			"resources": M{"chat_template.jinja": "resource/text/chat_template.jinja"},
		},
		"vision": M{"config": M{"model_type": "inkling2_vision"}, "target": "text"},
		"dspark": M{"config": M{"model_type": "inkling2_dspark"}, "target": "text"},
		"eagle3": M{"config": M{"model_type": "inkling2_eagle3"}, "target": "text"},
	}
}

func writeRuntimeNinferV4(t *testing.T, path string, components M, artifactID [16]byte) []byte {
	t.Helper()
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
	payload := []byte("{{ messages }}")
	objects := binary.LittleEndian.AppendUint32(nil, ref("resource/text/chat_template.jinja"))
	objects = binary.LittleEndian.AppendUint32(objects, ref("raw_bytes_v1"))
	objects = binary.LittleEndian.AppendUint32(objects, 0)
	objects = binary.LittleEndian.AppendUint32(objects, 0)
	objects = binary.LittleEndian.AppendUint32(objects, 0)
	objects = binary.LittleEndian.AppendUint32(objects, 0)
	objects = binary.LittleEndian.AppendUint64(objects, 0)
	objects = binary.LittleEndian.AppendUint64(objects, uint64(len(payload)))
	objects = binary.LittleEndian.AppendUint64(objects, 1)
	files := binary.LittleEndian.AppendUint32(nil, 0)
	files = binary.LittleEndian.AppendUint64(files, uint64(len(payload)))
	coldRaw, err := json.Marshal(map[string]any{"components": components, "metadata": map[string]any{"name": "Neutrino-2"}})
	if err != nil {
		t.Fatal(err)
	}
	sections := map[uint32][]byte{
		1: pool, 2: files, 3: objects, 4: nil, 5: nil, 6: nil, 7: nil, 8: nil, 9: coldRaw,
		10: nil, 11: make([]byte, 64+32),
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
	copy(raw[16:32], artifactID[:])
	copy(raw[32:], directory)
	copy(raw[payloadStart:], payload)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestInspectLabAssetNinferV4(t *testing.T) {
	tmp := t.TempDir()
	artifactID := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	components := runtimeNeutrinoV4Components()
	modelPath := filepath.Join(tmp, "Neutrino-2-ninferall-v4.ninfer")
	raw := writeRuntimeNinferV4(t, modelPath, components, artifactID)
	compRaw, err := canonicaljson.MarshalCompact(components)
	if err != nil {
		t.Fatal(err)
	}
	modelSHA := evidence.SHA256Bytes(raw)
	ledgerPath := filepath.Join(tmp, "ledger.json")
	writeJSONFile(t, ledgerPath, M{
		"artifact_id":       hex.EncodeToString(artifactID[:]),
		"model_sha256":      modelSHA,
		"components_sha256": evidence.SHA256Bytes(compRaw),
	})
	cfg := M{"model": M{
		"kind": "ninfer", "local_path": modelPath, "sha256": modelSHA, "bytes": int64(len(raw)),
		"component_ledger_path": ledgerPath,
	}}
	out, err := inspectLabAsset(context.Background(), cfg)
	if err != nil {
		t.Fatalf("inspectLabAsset(v4): %v", err)
	}
	if out["version"] != int64(4) || out["source"] != "NINFER:v4:single_file" || out["artifact_id"] != hex.EncodeToString(artifactID[:]) {
		t.Fatalf("inspectLabAsset(v4) = %#v", out)
	}
	gotComps, ok := out["components"].([]string)
	if !ok || !slices.Equal(gotComps, []string{"dspark", "eagle3", "text", "vision"}) {
		t.Fatalf("components = %#v", out["components"])
	}
	badLedgerPath := filepath.Join(tmp, "bad-ledger.json")
	writeJSONFile(t, badLedgerPath, M{
		"artifact_id":       hex.EncodeToString(artifactID[:]),
		"model_sha256":      modelSHA,
		"components_sha256": evidence.SHA256Bytes([]byte("wrong")),
	})
	cfg["model"].(M)["component_ledger_path"] = badLedgerPath
	_, err = inspectLabAsset(context.Background(), cfg)
	assertPreflightCode(t, err, "lab_component_ledger_mismatch")
	badVersion := bytes.Clone(raw)
	badVersion[7] = 5
	mustNoErr(t, os.WriteFile(modelPath, badVersion, 0o644))
	if _, err := inspectLabAsset(context.Background(), cfg); err == nil {
		t.Fatal("expected unsupported v5 container to fail")
	}
}
