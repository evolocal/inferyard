package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClassifyStartFailureCases(t *testing.T) {
	cases := []struct {
		name     string
		in       StartFailureInput
		wantCode FailureCode
		wantOOM  bool
		wantSub  string
	}{
		{
			name:     "exit_137_silent_oom",
			in:       StartFailureInput{ExitCode: 137},
			wantCode: FailureOOM,
			wantOOM:  true,
			wantSub:  "SIGKILL",
		},
		{
			name:     "sigkill_minus_one",
			in:       StartFailureInput{ExitCode: -1, Signal: "killed"},
			wantCode: FailureOOM,
			wantOOM:  true,
			wantSub:  "SIGKILL",
		},
		{
			name:     "cuda_oom_log",
			in:       StartFailureInput{ExitCode: 1, LogTail: []string{"loading weights...", "RuntimeError: CUDA out of memory. Tried to allocate 4.00 GiB"}},
			wantCode: FailureOOM,
			wantOOM:  true,
			wantSub:  "CUDA out of memory",
		},
		{
			name:     "vllm_kv_cache_oom",
			in:       StartFailureInput{ExitCode: 1, LogTail: []string{"ValueError: No available memory for the cache blocks. Try increasing gpu_memory_utilization"}},
			wantCode: FailureOOM,
			wantOOM:  true,
			wantSub:  "cache blocks",
		},
		{
			name:     "metal_buffer_oom",
			in:       StartFailureInput{ExitCode: 1, LogTail: []string{"ggml_metal_buffer_init: failed to allocate Metal buffer of size 18 GiB"}},
			wantCode: FailureOOM,
			wantOOM:  true,
			wantSub:  "Metal buffer",
		},
		{
			name:     "std_bad_alloc",
			in:       StartFailureInput{ExitCode: 134, LogTail: []string{"terminate called after throwing an instance of 'std::bad_alloc'"}},
			wantCode: FailureOOM,
			wantOOM:  true,
			wantSub:  "bad_alloc",
		},
		{
			name:     "preload_failure_with_oom",
			in:       StartFailureInput{PreloadDetail: "OOM loading model"},
			wantCode: FailurePreload,
			wantOOM:  true,
			wantSub:  "OOM loading model",
		},
		{
			name:     "preload_failure_non_oom",
			in:       StartFailureInput{PreloadDetail: "corrupt safetensors header"},
			wantCode: FailurePreload,
			wantOOM:  false,
			wantSub:  "corrupt safetensors",
		},
		{
			name:     "timeout_low_mem_pressure",
			in:       StartFailureInput{TimedOut: true, LowMemPressure: true, LogTail: []string{"loading tensor 42/80"}},
			wantCode: FailureTimeout,
			wantOOM:  true,
			wantSub:  "low available memory",
		},
		{
			name:     "timeout_normal",
			in:       StartFailureInput{TimedOut: true, LowMemPressure: false},
			wantCode: FailureTimeout,
			wantOOM:  false,
			wantSub:  "startup timeout",
		},
		{
			name:     "generic_non_oom_word_boundary",
			in:       StartFailureInput{ExitCode: 2, LogTail: []string{"bloom filter initialized", "invalid flag --bad"}},
			wantCode: FailureStartFailed,
			wantOOM:  false,
			wantSub:  "invalid flag",
		},
		{
			name:     "cancelled",
			in:       StartFailureInput{Cancelled: true},
			wantCode: FailureCancelled,
			wantOOM:  false,
			wantSub:  "cancelled",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyStartFailure(tc.in)
			if got.Code != tc.wantCode || got.IsOOM != tc.wantOOM {
				t.Fatalf("ClassifyStartFailure() = %+v, want code=%s isOOM=%v", got, tc.wantCode, tc.wantOOM)
			}
			if tc.wantSub != "" && !strings.Contains(got.Detail, tc.wantSub) {
				t.Fatalf("Detail = %q, want substring %q", got.Detail, tc.wantSub)
			}
		})
	}
}

func TestRecommendedReadyTimeout(t *testing.T) {
	if got := RecommendedReadyTimeout(0); got != 180*time.Second {
		t.Fatalf("0 bytes timeout = %v, want 180s", got)
	}
	if got := RecommendedReadyTimeout(-5); got != 180*time.Second {
		t.Fatalf("neg bytes timeout = %v, want 180s", got)
	}
	if got := RecommendedReadyTimeout(8 * gibBytes); got != 120*time.Second {
		t.Fatalf("8 GiB timeout = %v, want 120s", got)
	}
	if got := RecommendedReadyTimeout(16 * gibBytes); got != 240*time.Second {
		t.Fatalf("16 GiB timeout = %v, want 240s", got)
	}
	if got := RecommendedReadyTimeout(24 * gibBytes); got != 240*time.Second {
		t.Fatalf("24 GiB timeout = %v, want 240s", got)
	}
	if got := RecommendedReadyTimeout(25 * gibBytes); got != 360*time.Second {
		t.Fatalf("25 GiB timeout = %v, want 360s", got)
	}
}

func TestReadLogTail(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "engine.log")
	content := "line-1\n\nline-2\nline-3\nline-4\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	tail := ReadLogTail(p, 2)
	if len(tail) != 2 || tail[0] != "line-3" || tail[1] != "line-4" {
		t.Fatalf("ReadLogTail(2) = %v, want [line-3 line-4]", tail)
	}
	if missing := ReadLogTail(filepath.Join(dir, "missing.log"), 5); len(missing) != 0 {
		t.Fatalf("missing file tail = %v, want empty", missing)
	}
}
