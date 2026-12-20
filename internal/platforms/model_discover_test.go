package platforms

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/store"
)

func TestGGUFShardsCompanionsAndCache(t *testing.T) {
	tmp := t.TempDir()
	// 1. Shard filename parsing & completeness.
	if p, i, tot, ok := ParseGGUFShardFilename("Model-Q4-00001-of-00003.gguf"); !ok || p != "Model-Q4" || i != 1 || tot != 3 {
		t.Fatalf("ParseGGUFShardFilename failed: %q %d/%d %v", p, i, tot, ok)
	}
	if _, _, _, ok := ParseGGUFShardFilename("Model-00002-of-00001.gguf"); ok {
		t.Fatal("invalid shard range must fail")
	}
	s1 := filepath.Join(tmp, "shards", "Demo-00001-of-00002.gguf")
	s2 := filepath.Join(tmp, "shards", "Demo-00002-of-00002.gguf")
	writeTestGGUF(t, s1, map[string]any{"general.architecture": "llama", "split.no": uint32(0), "split.count": uint32(2), "tokenizer.chat_template": "ok"}, 8)
	writeTestGGUF(t, s2, map[string]any{"split.no": uint32(1), "split.count": uint32(2)}, 8)
	if !HasCompleteGGUFShards(s1, map[string]any{"split.no": int64(0), "split.count": int64(2)}) {
		t.Fatal("expected complete split shards")
	}
	if HasCompleteGGUFShards(s2, map[string]any{"split.no": int64(1), "split.count": int64(2)}) {
		t.Fatal("secondary shard must not be complete")
	}

	// 2. Persistent WorkspaceDB GGUF cache round-trip.
	wdb, err := store.OpenWorkspaceDB(t.TempDir(), store.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer wdb.Close()
	ClearGGUFMemoryCache()
	ctx := WithGGUFMetaStore(context.Background(), wdb)
	gPath := filepath.Join(tmp, "cached.gguf")
	writeTestGGUF(t, gPath, map[string]any{
		"general.name": "Cached", "general.architecture": "llama",
		"llama.context_length": uint32(8192), "llama.block_count": uint32(32),
		"llama.attention.head_count_kv": uint32(8), "llama.attention.key_length": uint32(128),
		"tokenizer.chat_template": "{{ messages }}",
	}, 16)
	res1, err := ScanAssets(ctx, ScanAssetsOptions{ModelsRoots: []string{tmp}})
	if err != nil || res1.ExitCode != 0 {
		t.Fatalf("ScanAssets warm: %+v err=%v", res1, err)
	}
	ClearGGUFMemoryCache()
	res2, err := ScanAssets(ctx, ScanAssetsOptions{ModelsRoots: []string{tmp}})
	if err != nil || res2.ExitCode != 0 {
		t.Fatalf("ScanAssets db-hit: %+v err=%v", res2, err)
	}
	typed, err := res2.TypedResult()
	if err != nil || len(typed.Models) < 2 {
		t.Fatalf("TypedResult: %+v err=%v", typed, err)
	}
}

func TestKVArchCalculationGGUFAndConfig(t *testing.T) {
	// GGUF standard + full_attention_interval + per-layer arrays + zero-KV rejection.
	std := parseGGUFKVArch(map[string]any{
		"llama.block_count": int64(32), "llama.attention.head_count_kv": int64(8),
		"llama.attention.key_length": int64(128), "llama.attention.value_length": int64(128),
	}, "llama")
	if std.kvElementsPerToken != 32*8*256 || std.headDim != 128 {
		t.Fatalf("unexpected std KV arch: %+v", std)
	}
	hyb := parseGGUFKVArch(map[string]any{
		"qwen35.block_count": int64(24), "qwen35.full_attention_interval": int64(4),
		"qwen35.attention.head_count_kv": int64(4), "qwen35.attention.key_length": int64(256),
	}, "qwen35")
	if hyb.kvElementsPerToken != 6*4*512 {
		t.Fatalf("unexpected hybrid interval KV arch: %+v", hyb)
	}
	arr := parseGGUFKVArch(map[string]any{
		"m.block_count": int64(4), "m.attention.head_count_kv": []int64{0, 4, 0, 8},
		"m.attention.key_length": int64(64), "m.attention.value_length": int64(64),
	}, "m")
	if arr.kvElementsPerToken != (4+8)*128 {
		t.Fatalf("unexpected per-layer array KV arch: %+v", arr)
	}

	// HuggingFace config.json with hybrid layer_types.
	cfgKV := extractConfigKVArch(map[string]any{
		"num_hidden_layers":   int64(4),
		"num_key_value_heads": int64(8),
		"head_dim":            int64(128),
		"layer_types":         []any{"linear_attention", "full_attention", "mamba", "sliding_attention"},
	})
	if cfgKV.kvElementsPerToken != 2*8*256 {
		t.Fatalf("unexpected config hybrid KV arch: %+v", cfgKV)
	}
	// All non-KV layer types -> zero-KV omits fields.
	zeroKV := extractConfigKVArch(map[string]any{
		"num_hidden_layers": int64(2), "num_key_value_heads": int64(8), "head_dim": int64(128),
		"layer_types": []any{"mamba", "linear_attention"},
	})
	if zeroKV.kvElementsPerToken != 0 || zeroKV.blockCount != 0 {
		t.Fatalf("expected zero-KV hybrid to omit fields, got %+v", zeroKV)
	}
}

func TestCustomTokenizerChatTemplateFreezing(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "helper.py"), []byte("X = 1\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "tok.py"), []byte("from .helper import X\nclass MyTok:\n    def apply_chat_template(self, msgs):\n        return str(msgs)\n"), 0o600)
	frozen, ok := ReadCustomTokenizerChatTemplate(dir, map[string]any{
		"auto_map": map[string]any{"AutoTokenizer": []any{"tok.MyTok", nil}},
	})
	if !ok || len(frozen) == 0 {
		t.Fatalf("expected custom tokenizer chat template to freeze, ok=%v", ok)
	}
	// Cross-repo spec rejected.
	if _, ok := ReadCustomTokenizerChatTemplate(dir, map[string]any{"auto_map": map[string]any{"AutoTokenizer": "org/repo--tok.MyTok"}}); ok {
		t.Fatal("cross-repo auto_map must be rejected")
	}
}
