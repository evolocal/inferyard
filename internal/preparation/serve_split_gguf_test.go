package preparation

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMetadataOnlyPrimarySplitGGUFServeAndTemplate(t *testing.T) {
	tmp := t.TempDir()
	shard1 := writeTestGGUF(t, filepath.Join(tmp, "DeepSeek-V4.1-Flash-1214-UD-IQ1_M-00001-of-00005.gguf"), 0,
		ggufKV{"general.name", "DeepSeek-V4.1-Flash-1214"},
		ggufKV{"general.architecture", "deepseek2"},
		ggufKV{"deepseek2.context_length", uint32(163840)},
		ggufKV{"deepseek2.block_count", uint32(60)},
		ggufKV{"split.no", uint16(0)},
		ggufKV{"split.count", uint16(5)},
		ggufKV{"split.tensors.count", int32(1043)},
		ggufKV{"tokenizer.chat_template", "{% for m in messages %}{{ m.content }}{% endfor %}"},
	)
	exe := writeBytes(t, filepath.Join(tmp, "bin", "llama-server"), []byte("bin"), 0o755)
	writeBytes(t, filepath.Join(tmp, "bin", "libggml-base.dylib"), []byte("d"), 0o644)
	writeBytes(t, filepath.Join(tmp, "bin", "libggml-metal.dylib"), []byte("d"), 0o644)

	plan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: shard1, EnginePath: exe, ContextSize: 8192,
		OutDir: filepath.Join(tmp, "out-split"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("PrepareServePlan metadata-only primary shard: %v", err)
	}
	if plan["model_kind"] != "gguf" || !isRegularFile(strVal(plan["plan_path"])) {
		t.Fatalf("unexpected serve plan: %+v", plan)
	}

	md, rawTpl, err := candReadGGUFTemplate(shard1)
	if err != nil {
		t.Fatalf("candReadGGUFTemplate metadata-only primary shard: %v", err)
	}
	if strVal(md["general.architecture"]) != "deepseek2" || string(rawTpl) != "{% for m in messages %}{{ m.content }}{% endfor %}" {
		t.Fatalf("unexpected template result: md=%+v tpl=%q", md, string(rawTpl))
	}
}
