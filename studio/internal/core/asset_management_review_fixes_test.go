package core

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeRealTestGGUF(t *testing.T, path string, kvs map[string]any, padBytes int) {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(4))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	for k, v := range kvs {
		writeStr(k)
		switch val := v.(type) {
		case string:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			writeStr(val)
		case uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, val)
		}
	}
	if padBytes > 0 {
		buf.Write(make([]byte, padBytes))
	}
	mustWriteFile(t, path, buf.Bytes(), 0o600)
}

func scanModelsIntoService(t *testing.T, s *Service, modelsRoot string) inferyard.AssetScan {
	t.Helper()
	execRes, err := platforms.ScanAssets(context.Background(), platforms.ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || execRes.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", execRes, err)
	}
	raw, err := json.Marshal(execRes.Details)
	if err != nil {
		t.Fatalf("marshal scan: %v", err)
	}
	parsed, err := inferyard.ParseAssetScan(raw)
	if err != nil {
		t.Fatalf("ParseAssetScan: %v", err)
	}
	s.mu.Lock()
	s.assets.Parsed = &parsed
	s.mu.Unlock()
	return parsed
}

func findRegistryModelByPath(t *testing.T, reg Registry, rawPath string) ModelAsset {
	t.Helper()
	canon, err := canonical(rawPath)
	if err != nil {
		t.Fatalf("canonical(%q): %v", rawPath, err)
	}
	for _, m := range reg.Models {
		if sameFileOrPath(m.Path, canon) {
			return m
		}
	}
	t.Fatalf("model %q not found in registry: %+v", canon, reg.Models)
	return ModelAsset{}
}

func TestStrataDeletePreservesNonStrataSharedShardsAndSymlinkTargets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlinks not used on Windows test fixture")
	}
	_, base := isolatedHomeAndBase(t)
	ws := filepath.Join(base, "ws")
	modelsRoot := filepath.Join(ws, "models")
	strataData := filepath.Join(modelsRoot, "polystrata-data")
	mustMkdir(t, ws, strataData)
	psDir := filepath.Join(ws, "engines", "polystrata-main")
	strataInst := setupPolystrataInstallFixture(t, psDir, strataData, "v0.1.45-poly.10", true)

	// Case A: Direct --ple-gguf reference to standalone UD-Q4_K_XL shard 2.
	qwenDir := filepath.Join(strataData, "models", "qwen4")
	udS1 := filepath.Join(qwenDir, "UD-Q4_K_XL-00001-of-00002.gguf")
	udS2 := filepath.Join(qwenDir, "UD-Q4_K_XL-00002-of-00002.gguf")
	packA := filepath.Join(strataData, "packs", "ud-iq4-xs")
	mustWriteFile(t, filepath.Join(packA, "weights.bin"), bytes.Repeat([]byte("a"), 1200), 0o600)
	writeRealTestGGUF(t, udS1, map[string]any{
		"general.name": "UD-Q4_K_XL", "general.architecture": "llama",
		"tokenizer.chat_template": "{{ messages }}", "split.no": uint32(0), "split.count": uint32(2),
	}, 400)
	writeRealTestGGUF(t, udS2, map[string]any{"split.no": uint32(1), "split.count": uint32(2)}, 600)
	cfgA := writeStrataConfigFixture(t, filepath.Join(qwenDir, "strata-ud-iq4.json"),
		"UD-IQ4_XS", []string{"--pack", packA, "--ple-gguf", udS2})

	// Case B: Symlinked sharing where standalone Q2 symlinks shard 2 to Strata's shared-ple.gguf.
	sharedDir := filepath.Join(strataData, "models", "shared")
	sharedPLE := filepath.Join(sharedDir, "shared-ple.gguf")
	packB := filepath.Join(strataData, "packs", "sym-pack")
	mustWriteFile(t, filepath.Join(packB, "weights.bin"), bytes.Repeat([]byte("b"), 900), 0o600)
	writeRealTestGGUF(t, sharedPLE, map[string]any{"split.no": uint32(1), "split.count": uint32(2)}, 500)
	cfgB := writeStrataConfigFixture(t, filepath.Join(sharedDir, "strata-sym.json"),
		"Sym-Pack", []string{"--pack", packB, "--ple-gguf", sharedPLE})

	q2Dir := filepath.Join(modelsRoot, "model-q2")
	q2S1 := filepath.Join(q2Dir, "Q2-00001-of-00002.gguf")
	q2S2 := filepath.Join(q2Dir, "Q2-00002-of-00002.gguf")
	writeRealTestGGUF(t, q2S1, map[string]any{
		"general.name": "Q2-Model", "general.architecture": "llama",
		"tokenizer.chat_template": "{{ messages }}", "split.no": uint32(0), "split.count": uint32(2),
	}, 300)
	must(t, os.Symlink(filepath.Join("..", "polystrata-data", "models", "shared", "shared-ple.gguf"), q2S2))

	t.Cleanup(SetTestScanAssets(func(ctx context.Context, _ platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return platforms.ScanAssets(ctx, platforms.ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	}))
	s := testService(t)
	configureTestService(s, ws, strataInst)
	scanModelsIntoService(t, s, modelsRoot)

	reg := s.Registry()
	modelA := findRegistryModelByPath(t, reg, cfgA)
	modelB := findRegistryModelByPath(t, reg, cfgB)
	if !findRegistryModelByPath(t, reg, udS1).Available || !findRegistryModelByPath(t, reg, q2S1).Available {
		t.Fatalf("expected standalone UD-Q4_K_XL and Q2 available before delete: %+v", reg.Models)
	}

	infoA, apiErr := s.InspectDeleteAsset("model", modelA.Name)
	mustAPI(t, apiErr)
	cfgAStat, _ := os.Stat(cfgA)
	wantReclaimA := int64(1200) + cfgAStat.Size()
	if !infoA.PreservedShared || infoA.ReclaimableBytes == nil || *infoA.ReclaimableBytes != wantReclaimA {
		t.Fatalf("expected PreservedShared=true and ReclaimableBytes=%d (excluding udS2), got %+v", wantReclaimA, infoA)
	}
	mustAPI(t, s.DeleteManagedAssetVerified("model", modelA.Name, infoA.TargetPath, infoA.Fingerprint))
	mustNotExist(t, cfgA)
	mustNotExist(t, packA)
	mustExist(t, udS1)
	mustExist(t, udS2)

	infoB, apiErr := s.InspectDeleteAsset("model", modelB.Name)
	mustAPI(t, apiErr)
	cfgBStat, _ := os.Stat(cfgB)
	wantReclaimB := int64(900) + cfgBStat.Size()
	if !infoB.PreservedShared || infoB.ReclaimableBytes == nil || *infoB.ReclaimableBytes != wantReclaimB {
		t.Fatalf("expected PreservedShared=true and ReclaimableBytes=%d (excluding sharedPLE), got %+v", wantReclaimB, infoB)
	}
	mustAPI(t, s.DeleteManagedAssetVerified("model", modelB.Name, infoB.TargetPath, infoB.Fingerprint))
	mustNotExist(t, cfgB)
	mustNotExist(t, packB)
	mustExist(t, sharedPLE)

	rescan := scanModelsIntoService(t, s, modelsRoot)
	regAfter := s.Registry()
	if !findRegistryModelByPath(t, regAfter, udS1).Available {
		t.Fatalf("UD-Q4_K_XL must stay available after Strata delete, rescan=%+v", rescan.Models)
	}
	if !findRegistryModelByPath(t, regAfter, q2S1).Available {
		t.Fatalf("Q2 must stay available after Strata delete, rescan=%+v", rescan.Models)
	}
}
