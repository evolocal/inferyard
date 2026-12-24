package preparation

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/provisioning"
)

func prepErrDetail(t *testing.T, err error) string {
	t.Helper()
	var pe *provisioning.PreparationError
	if !errors.As(err, &pe) {
		t.Fatalf("got %T (%v), want PreparationError", err, err)
	}
	detail, _ := pe.Details["detail"].(string)
	return detail
}

func TestPreflightSplashModelRejectsMissingPLEAndAcceptsSplitShard(t *testing.T) {
	tmp := t.TempDir()

	// Single-file qwen4exp without embedded per_layer_token_embd.weight must be rejected clearly.
	single := writeTestGGUFWithTensors(t, filepath.Join(tmp, "Qwen4-35B-A3B-Fable-5-Coding-Distilled-GGUF-Q4_K_M.gguf"), []ggufKV{
		{"general.name", "Qwen4-35B-A3B-Fable-5"},
		{"general.architecture", "qwen4exp"},
		{"qwen4exp.context_length", uint32(131072)},
	}, []string{"token_embd.weight"})
	err := preflightSplashModel(context.Background(), single, nil, nil)
	assertPrepReason(t, err, "splash_ple_embedded_missing")
	detail := prepErrDetail(t, err)
	for _, want := range []string{"per_layer_token_embd.weight", "Fable5", "llama.cpp", "Strata"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("missing-PLE detail %q does not mention %q", detail, want)
		}
	}

	// Split 2-shard qwen4exp with the PLE tensor in shard 2 passes.
	splitDir := filepath.Join(tmp, "split")
	shard1 := writeTestGGUFWithTensors(t, filepath.Join(splitDir, "Qwen4-35B-A3B-00001-of-00002.gguf"), []ggufKV{
		{"general.name", "Qwen4-35B-A3B"},
		{"general.architecture", "qwen4exp"},
		{"split.no", uint32(0)},
		{"split.count", uint32(2)},
		{"qwen4exp.context_length", uint32(131072)},
	}, []string{"token_embd.weight"})
	writeTestGGUFWithTensors(t, filepath.Join(splitDir, "Qwen4-35B-A3B-00002-of-00002.gguf"), []ggufKV{
		{"general.architecture", "qwen4exp"},
		{"split.no", uint32(1)},
		{"split.count", uint32(2)},
	}, []string{"per_layer_token_embd.weight"})
	if err := preflightSplashModel(context.Background(), shard1, []string{"--draft-model", "/models/draft.gguf"}, nil); err != nil {
		t.Fatalf("split shard with embedded PLE and explicit draft should pass, got %v", err)
	}
}

func TestPreflightSplashModelRequiresCachedDefaultDraft(t *testing.T) {
	t.Setenv("HF_HUB_OFFLINE", "1")
	origDraft := splashDefaultDraftAvailable
	t.Cleanup(func() { splashDefaultDraftAvailable = origDraft })

	tmp := t.TempDir()
	model := writeTestGGUFWithTensors(t, filepath.Join(tmp, "Qwen4-35B-A3B-UD-IQ4_XS.gguf"), []ggufKV{
		{"general.name", "Qwen4-35B-A3B"},
		{"general.architecture", "qwen4exp"},
		{"qwen4exp.context_length", uint32(131072)},
	}, []string{"token_embd.weight", "per_layer_token_embd.weight"})

	// Missing local snapshot -> clear actionable error with repo and reason.
	splashDefaultDraftAvailable = func(map[string]string) bool { return false }
	err := preflightSplashModel(context.Background(), model, nil, nil)
	assertPrepReason(t, err, "splash_draft_snapshot_missing")
	detail := prepErrDetail(t, err)
	for _, want := range []string{"incoai/Qwen4-35B-A3B-DFlash2", "RadixArk/Qwen4-35B-A3B-Dflash2", "refs/main", "--draft-model"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("draft-missing detail %q does not mention %q", detail, want)
		}
	}

	// Explicit --draft-model bypasses the local default snapshot requirement.
	if err := preflightSplashModel(context.Background(), model, []string{"--draft-model=/models/draft.gguf"}, nil); err != nil {
		t.Fatalf("explicit --draft-model should pass: %v", err)
	}
	// Cached default snapshot passes.
	splashDefaultDraftAvailable = func(map[string]string) bool { return true }
	if err := preflightSplashModel(context.Background(), model, nil, nil); err != nil {
		t.Fatalf("cached default draft should pass: %v", err)
	}
	// Online Hub env still requires the cached draft: Splash local model-dir preparation asks no Hub.
	splashDefaultDraftAvailable = func(map[string]string) bool { return false }
	err = preflightSplashModel(context.Background(), model, nil, map[string]string{"HF_HUB_OFFLINE": "0"})
	assertPrepReason(t, err, "splash_draft_snapshot_missing")
}

func TestPrepareServePlanTypedSplashPreflightWiring(t *testing.T) {
	tmp := t.TempDir()
	splashExe := writeBytes(t, filepath.Join(tmp, "splash"), []byte("#!/bin/sh\n"), 0o755)
	missingPLE := writeTestGGUFWithTensors(t, filepath.Join(tmp, "Qwen4-35B-A3B-Fable-5.gguf"), []ggufKV{
		{"general.name", "Qwen4-35B-A3B-Fable-5"},
		{"general.architecture", "qwen4exp"},
		{"qwen4exp.context_length", uint32(16384)},
	}, []string{"token_embd.weight"})
	_, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
		ModelPath: missingPLE, EnginePath: splashExe, ContextSize: 4096, Port: IntPtr(48940),
		OutDir: filepath.Join(tmp, "out-missing-ple"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	assertPrepReason(t, err, "splash_ple_embedded_missing")

	splitDir := filepath.Join(tmp, "split")
	shard1 := writeTestGGUFWithTensors(t, filepath.Join(splitDir, "Qwen4-35B-A3B-00001-of-00002.gguf"), []ggufKV{
		{"general.name", "Qwen4-35B-A3B"},
		{"general.architecture", "qwen4exp"},
		{"split.no", uint32(0)},
		{"split.count", uint32(2)},
		{"qwen4exp.context_length", uint32(16384)},
	}, []string{"token_embd.weight"})
	writeTestGGUFWithTensors(t, filepath.Join(splitDir, "Qwen4-35B-A3B-00002-of-00002.gguf"), []ggufKV{
		{"general.architecture", "qwen4exp"},
		{"split.no", uint32(1)},
		{"split.count", uint32(2)},
	}, []string{"per_layer_token_embd.weight"})
	plan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
		ModelPath: shard1, EnginePath: splashExe, ContextSize: 4096, Port: IntPtr(48941),
		OutDir: filepath.Join(tmp, "out-split"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
		ExtraArgs: []string{"--draft-model", "/models/draft.gguf"},
	})
	if err != nil {
		t.Fatalf("split shard with embedded PLE and explicit draft should plan: %v", err)
	}
	if plan.Family != "splash" {
		t.Fatalf("unexpected plan family: %+v", plan)
	}
}
