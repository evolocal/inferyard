package preparation

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
)

func TestMetadataOnlyPrimarySplitGGUFServeAndTemplate(t *testing.T) {
	tmp := t.TempDir()
	completeDir := filepath.Join(tmp, "complete")
	shard1 := writeTestGGUF(t, filepath.Join(completeDir, "DeepSeek-V4.1-Flash-1214-UD-IQ1_M-00001-of-00005.gguf"), 0,
		ggufKV{"general.name", "DeepSeek-V4.1-Flash-1214"},
		ggufKV{"general.architecture", "deepseek2"},
		ggufKV{"deepseek2.context_length", uint32(163840)},
		ggufKV{"deepseek2.block_count", uint32(60)},
		ggufKV{"split.no", uint16(0)},
		ggufKV{"split.count", uint16(5)},
		ggufKV{"split.tensors.count", int32(1043)},
		ggufKV{"tokenizer.chat_template", "{% for m in messages %}{{ m.content }}{% endfor %}"},
	)
	for idx := 2; idx <= 5; idx++ {
		tensors := uint64(260)
		if idx == 5 {
			tensors = 263
		}
		writeTestGGUF(t, filepath.Join(completeDir, fmt.Sprintf("DeepSeek-V4.1-Flash-1214-UD-IQ1_M-%05d-of-00005.gguf", idx)), tensors,
			ggufKV{"split.no", uint16(idx - 1)},
			ggufKV{"split.count", uint16(5)},
			ggufKV{"split.tensors.count", int32(1043)},
		)
	}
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

	// Incomplete shard set (only shard 1 present) must be rejected.
	onlyPrimary := writeTestGGUF(t, filepath.Join(tmp, "partial", "DeepSeek-00001-of-00005.gguf"), 0,
		ggufKV{"general.architecture", "deepseek2"},
		ggufKV{"deepseek2.context_length", uint32(163840)},
		ggufKV{"split.no", uint16(0)},
		ggufKV{"split.count", uint16(5)},
		ggufKV{"split.tensors.count", int32(1043)},
	)
	_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: onlyPrimary, EnginePath: exe, ContextSize: 8192,
		OutDir: filepath.Join(tmp, "out-partial"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	assertPrepReason(t, err, "split_gguf_incomplete")

	// Renamed standalone copy of a split primary shard must be rejected.
	renamedPrimary := writeTestGGUF(t, filepath.Join(tmp, "renamed", "header-only.gguf"), 0,
		ggufKV{"general.architecture", "deepseek2"},
		ggufKV{"deepseek2.context_length", uint32(163840)},
		ggufKV{"split.no", uint16(0)},
		ggufKV{"split.count", uint16(5)},
		ggufKV{"split.tensors.count", int32(1043)},
	)
	_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: renamedPrimary, EnginePath: exe, ContextSize: 8192,
		OutDir: filepath.Join(tmp, "out-renamed"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	assertPrepReason(t, err, "split_gguf_incomplete")

	// Filename total (2) conflicting with metadata split.count (5) must be rejected.
	mismatchDir := filepath.Join(tmp, "mismatch")
	m1 := writeTestGGUF(t, filepath.Join(mismatchDir, "Bad-00001-of-00002.gguf"), 0,
		ggufKV{"general.architecture", "deepseek2"},
		ggufKV{"deepseek2.context_length", uint32(163840)},
		ggufKV{"split.no", uint16(0)},
		ggufKV{"split.count", uint16(5)},
		ggufKV{"split.tensors.count", int32(1043)},
	)
	writeTestGGUF(t, filepath.Join(mismatchDir, "Bad-00002-of-00002.gguf"), 260,
		ggufKV{"split.no", uint16(1)},
		ggufKV{"split.count", uint16(5)},
	)
	_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: m1, EnginePath: exe, ContextSize: 8192,
		OutDir: filepath.Join(tmp, "out-mismatch"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	assertPrepReason(t, err, "split_gguf_incomplete")
}
