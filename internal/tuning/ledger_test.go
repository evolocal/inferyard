package tuning

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLedgerAppendAndReadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "tuning-ledger.jsonl")

	firstBatch := []LedgerEntry{
		{
			Source:             "matrix",
			RunID:              "run-001",
			Engine:             "llama-server",
			Family:             "llama-cpp",
			Model:              "Qwen3-8B-Q4_K_M",
			ContextSize:        int64Ptr(16384),
			Variant:            "baseline",
			ExtraArgs:          []string{"-fa", "on", "-ctk", "f16"},
			Lossy:              false,
			ParamStatus:        "verified",
			ParamMismatchCount: int64Ptr(0),
			NoiseStatus:        NoiseClean,
			SpeedMetric:        "decode_tokens_per_second",
			SpeedTPS:           floatPtr(42.5),
			Passed:             int64Ptr(58),
			Total:              int64Ptr(60),
			PeakMemoryBytes:    int64Ptr(6_442_450_944),
			Verdict:            VerdictPassed,
			VerdictReasons:     []string{"z_reason", "a_reason", "z_reason"},
		},
	}
	if err := AppendLedger(path, firstBatch); err != nil {
		t.Fatalf("first AppendLedger failed: %v", err)
	}

	secondBatch := []LedgerEntry{
		{
			RecordedAt:     "2026-12-17T08:00:00Z",
			Source:         "sweep",
			RunID:          "run-002",
			Engine:         "llama-server",
			Family:         "llama-cpp",
			Model:          "Qwen3-8B-Q4_K_M",
			Variant:        "ctk-q8",
			ExtraArgs:      []string{"-ctk", "q8_0"},
			Lossy:          true,
			LossyReasons:   []string{"kv_cache_quantized:k=q8_0"},
			NoiseStatus:    NoiseNoisy,
			NoiseReasons:   []string{"swap_activity", "high_external_cpu"},
			SpeedMetric:    "decode_tokens_per_second",
			SpeedTPS:       floatPtr(46.0),
			SpeedDeltaPct:  floatPtr(8.24),
			Passed:         int64Ptr(57),
			Total:          int64Ptr(60),
			PairedFlips:    &PairedFlips{ComparedCases: 60, NewPass: 0, NewFail: 1, NetDelta: -1, NewFailCases: []string{"qa-09", "math-02"}},
			Verdict:        VerdictLeaning,
			VerdictReasons: []string{"noisy_environment", "lossy_track", "has_quality_flips"},
		},
	}
	if err := AppendLedger(path, secondBatch); err != nil {
		t.Fatalf("second AppendLedger failed: %v", err)
	}

	// Insert blank lines to verify ReadLedger ignores them.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open for blank line append: %v", err)
	}
	if _, err := f.WriteString("\n   \n"); err != nil {
		t.Fatalf("write blank lines: %v", err)
	}
	_ = f.Close()

	// Confirm absent numeric pointers were omitted rather than backfilled as 0.
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read raw ledger: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawBytes)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 JSONL lines, got %d", len(lines))
	}
	if strings.Contains(lines[0], `"speed_delta_pct"`) {
		t.Fatalf("nil SpeedDeltaPct must not serialize as 0: %s", lines[0])
	}
	if strings.Contains(lines[1], `"context_size"`) || strings.Contains(lines[1], `"peak_memory_bytes"`) {
		t.Fatalf("nil ContextSize/PeakMemoryBytes must not serialize as 0: %s", lines[1])
	}

	got, err := ReadLedger(path)
	if err != nil {
		t.Fatalf("ReadLedger failed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2", len(got))
	}

	e0, e1 := got[0], got[1]
	if e0.Definition != LedgerDefinition || e1.Definition != LedgerDefinition {
		t.Fatalf("unexpected definitions: %q / %q", e0.Definition, e1.Definition)
	}
	if _, err := time.Parse(time.RFC3339, e0.RecordedAt); err != nil {
		t.Fatalf("default RecordedAt %q is not RFC3339: %v", e0.RecordedAt, err)
	}
	if !strings.HasSuffix(e0.RecordedAt, "Z") {
		t.Fatalf("default RecordedAt %q should be UTC", e0.RecordedAt)
	}
	if e1.RecordedAt != "2026-12-17T08:00:00Z" {
		t.Fatalf("explicit RecordedAt = %q", e1.RecordedAt)
	}
	if !slices.Equal(e0.ExtraArgs, []string{"-fa", "on", "-ctk", "f16"}) {
		t.Fatalf("ExtraArgs order must be preserved, got %v", e0.ExtraArgs)
	}
	if !slices.Equal(e0.VerdictReasons, []string{"a_reason", "z_reason"}) {
		t.Fatalf("VerdictReasons should be deduplicated and sorted, got %v", e0.VerdictReasons)
	}
	if e0.SpeedDeltaPct != nil || e0.PairedFlips != nil {
		t.Fatalf("expected nil SpeedDeltaPct and PairedFlips on baseline entry, got %+v", e0)
	}
	if e1.ContextSize != nil || e1.PeakMemoryBytes != nil || e1.ParamMismatchCount != nil {
		t.Fatalf("expected nil optional numeric fields on second entry, got %+v", e1)
	}
	if e1.PairedFlips == nil || !slices.Equal(e1.PairedFlips.NewFailCases, []string{"math-02", "qa-09"}) {
		t.Fatalf("expected sorted PairedFlips.NewFailCases, got %+v", e1.PairedFlips)
	}
	if !slices.Equal(e1.NoiseReasons, []string{"high_external_cpu", "swap_activity"}) {
		t.Fatalf("expected sorted NoiseReasons, got %v", e1.NoiseReasons)
	}
}

func TestLedgerValidationErrors(t *testing.T) {
	dir := t.TempDir()

	badDefPath := filepath.Join(dir, "bad-def.jsonl")
	if err := os.WriteFile(badDefPath, []byte(`{"definition":"other.v0","recorded_at":"2026-12-17T00:00:00Z"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	if _, err := ReadLedger(badDefPath); err == nil || !strings.Contains(err.Error(), "unexpected definition") {
		t.Fatalf("expected definition mismatch error, got %v", err)
	}

	malformedPath := filepath.Join(dir, "malformed.jsonl")
	if err := os.WriteFile(malformedPath, []byte(`{"definition":"tuning-ledger.v1"`+"\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	if _, err := ReadLedger(malformedPath); err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("expected decode error with line number, got %v", err)
	}

	rejectAppendPath := filepath.Join(dir, "reject.jsonl")
	if err := AppendLedger(rejectAppendPath, []LedgerEntry{{Definition: "wrong.v2"}}); err == nil {
		t.Fatalf("expected AppendLedger to reject unsupported definition")
	}
	if _, err := os.Stat(rejectAppendPath); !os.IsNotExist(err) {
		t.Fatalf("rejected AppendLedger must not create file, stat err=%v", err)
	}

	if err := AppendLedger(rejectAppendPath, nil); err != nil {
		t.Fatalf("empty AppendLedger should be a no-op, got %v", err)
	}
}
