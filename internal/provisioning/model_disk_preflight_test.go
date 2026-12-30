package provisioning

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"inferyard/internal/catalog"
)

func TestApplyInspectFitIncludesKVCache(t *testing.T) {
	hw := catalog.HardwareProfile{
		Platform:      "Darwin",
		Backend:       "metal",
		RAMTotalBytes: 24 * catalog.GiB,
		VRAMBytes:     18 * catalog.GiB,
		DiskFreeBytes: ptr(int64(200 * catalog.GiB)),
	}
	v := ModelInspectVariant{
		ID:    "q4",
		Kind:  "gguf",
		Bytes: 15 * catalog.GiB,
	}
	applyInspectFit(&v, hw)
	wantW, wantKV, wantTotal := catalog.EstimateWeightsAndKVBytes(v.Bytes, 8192, 1.0, catalog.ModelKVArch{})
	if v.AssumedContextSize != 8192 {
		t.Fatalf("AssumedContextSize = %d, want 8192", v.AssumedContextSize)
	}
	if v.EstimatedWeightsBytes != wantW || v.EstimatedKVBytes != wantKV || v.EstimatedMemBytes != wantTotal {
		t.Fatalf("weights=%d kv=%d total=%d, want %d/%d/%d", v.EstimatedWeightsBytes, v.EstimatedKVBytes, v.EstimatedMemBytes, wantW, wantKV, wantTotal)
	}
	if v.EstimatedKVBytes <= 0 || v.EstimatedMemBytes <= v.EstimatedWeightsBytes {
		t.Fatalf("expected KV cache to contribute to EstimatedMemBytes: %+v", v)
	}
	if v.Fit != "tight" && v.Fit != "wont_fit" {
		t.Fatalf("15 GiB model + KV on 18 GiB budget should be tight/wont_fit, got %+v", v)
	}
}

func TestAcquireModelDiskPreflightBlocksBeforeWrite(t *testing.T) {
	rev := strings.Repeat("a", 40)
	pinnedURL := "https://huggingface.co/org/repo/blob/" + rev + "/big-model.gguf"

	t.Run("known_expected_size_blocks_before_http", func(t *testing.T) {
		var requests atomic.Int32
		hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
			requests.Add(1)
			return httpResp(r, 200, "should-not-download", map[string]string{"Content-Length": "19"}), nil
		})
		outDir := filepath.Join(t.TempDir(), "model")
		knownSize := int64(4 * catalog.GiB)
		_, err := AcquireModel(context.Background(), ModelAcquireOptions{
			Source:        pinnedURL,
			OutDir:        outDir,
			Kind:          "gguf",
			RequirePinned: true,
			ExpectedSize:  &knownSize,
			DiskFreeFn:    func(string) (int64, error) { return 2 * catalog.GiB, nil },
			Client:        hc,
		})
		requirePrepReason(t, err, "insufficient_disk_space")
		if requests.Load() != 0 {
			t.Fatalf("expected 0 HTTP requests when known size fails disk preflight, got %d", requests.Load())
		}
	})

	t.Run("content_length_header_blocks_before_disk_write", func(t *testing.T) {
		hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
			return httpResp(r, 200, "payload-bytes", map[string]string{
				"Content-Length": "5368709120",
			}), nil
		})
		outDir := filepath.Join(t.TempDir(), "model-cl")
		_, err := AcquireModel(context.Background(), ModelAcquireOptions{
			Source:        pinnedURL,
			OutDir:        outDir,
			Kind:          "gguf",
			RequirePinned: true,
			DiskFreeFn:    func(string) (int64, error) { return 2 * catalog.GiB, nil },
			Client:        hc,
		})
		requirePrepReason(t, err, "insufficient_disk_space")
		if _, statErr := os.Stat(filepath.Join(outDir, "big-model.gguf")); !os.IsNotExist(statErr) {
			t.Fatalf("expected model file not to exist on disk, stat err=%v", statErr)
		}
		if _, statErr := os.Stat(filepath.Join(outDir, "big-model.gguf.part")); !os.IsNotExist(statErr) {
			t.Fatalf("expected part file not to exist on disk, stat err=%v", statErr)
		}
	})
}

func TestAcquireModelResumeDiskPreflightDeductsExistingPartBytes(t *testing.T) {
	rev := strings.Repeat("b", 40)
	pinnedURL := "https://huggingface.co/org/repo/blob/" + rev + "/resume-model.gguf"
	total := int64(1 << 20)
	offset := total * 3 / 4
	fullReq := catalog.DefaultMinDiskBytes(total)
	body := "GGUF" + strings.Repeat("x", int(total)-4)

	for _, knownSize := range []bool{true, false} {
		t.Run(fmt.Sprintf("resume_known_%t", knownSize), func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "resume-model.gguf.part"), []byte(body[:offset]), 0o600); err != nil {
				t.Fatal(err)
			}
			hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
				if !strings.HasPrefix(r.Header.Get("Range"), fmt.Sprintf("bytes=%d-", offset)) {
					t.Fatalf("expected Range from %d, got %q", offset, r.Header.Get("Range"))
				}
				return httpResp(r, 206, body[offset:], map[string]string{
					"Content-Range":  fmt.Sprintf("bytes %d-%d/%d", offset, total-1, total),
					"Content-Length": fmt.Sprint(total - offset),
				}), nil
			})
			var exp *int64
			if knownSize {
				exp = &total
			}
			free := fullReq - offset + 1024
			_, err := AcquireModel(context.Background(), ModelAcquireOptions{
				Source:        pinnedURL,
				OutDir:        dir,
				Kind:          "gguf",
				ExpectedSize:  exp,
				Resume:        true,
				RequirePinned: true,
				DiskFreeFn:    func(string) (int64, error) { return free, nil },
				Client:        hc,
			})
			if err != nil {
				t.Fatalf("expected resume with existing part offset to pass disk preflight: %v", err)
			}
		})
	}

	t.Run("resume_still_enforces_reserve", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "resume-model.gguf.part"), []byte(body[:offset]), 0o600); err != nil {
			t.Fatal(err)
		}
		hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
			return httpResp(r, 206, body[offset:], map[string]string{
				"Content-Range":  fmt.Sprintf("bytes %d-%d/%d", offset, total-1, total),
				"Content-Length": fmt.Sprint(total - offset),
			}), nil
		})
		_, err := AcquireModel(context.Background(), ModelAcquireOptions{
			Source:        pinnedURL,
			OutDir:        dir,
			Kind:          "gguf",
			ExpectedSize:  &total,
			Resume:        true,
			RequirePinned: true,
			DiskFreeFn:    func(string) (int64, error) { return total - offset + 1024, nil },
			Client:        hc,
		})
		requirePrepReason(t, err, "insufficient_disk_space")
	})
}
