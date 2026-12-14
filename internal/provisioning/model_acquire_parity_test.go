package provisioning

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelResolveAndAcquireOfflineErrors(t *testing.T) {
	rev := strings.Repeat("a", 40)

	resolveCases := []struct {
		name       string
		opts       ModelResolveOptions
		wantCode   int
		wantReason string
	}{
		{"http-rejected", ModelResolveOptions{URL: "http://huggingface.co/org/repo/blob/main/m.gguf"}, 2, "invalid_model_source"},
		{"unknown-host", ModelResolveOptions{URL: "https://example.com/org/repo/blob/main/m.gguf"}, 2, "invalid_model_source"},
		{"bad-ext", ModelResolveOptions{URL: "https://huggingface.co/org/repo/blob/main/m.bin", Kind: "gguf"}, 2, "invalid_model_source"},
		{"bad-token-env", ModelResolveOptions{URL: "https://huggingface.co/org/repo/blob/main/m.gguf", TokenEnv: "123BAD"}, 2, "invalid_model_source"},
		{"missing-token-val", ModelResolveOptions{URL: "https://huggingface.co/org/repo/blob/main/m.gguf", TokenEnv: "INFERYARD_PARITY_MISSING_TOK"}, 2, "model_resolve_failed"},
		{"bad-proxy", ModelResolveOptions{URL: "https://huggingface.co/org/repo/blob/main/m.gguf", ProxyOrigin: "socks5://127.0.0.1:1080"}, 2, "invalid_proxy_origin"},
	}
	for _, tc := range resolveCases {
		t.Run("resolve/"+tc.name, func(t *testing.T) {
			_, goErr := ResolveModelURL(context.Background(), tc.opts)
			var prep *PreparationError
			if !errors.As(goErr, &prep) {
				t.Fatalf("expected PreparationError, got %v", goErr)
			}
			if prep.Code != tc.wantCode || prep.Reason != tc.wantReason {
				t.Fatalf("got (code=%d reason=%q), want (code=%d reason=%q)", prep.Code, prep.Reason, tc.wantCode, tc.wantReason)
			}
		})
	}

	// Acquire offline errors: unpinned (strict CLI mode), kind mismatch, output_exists.
	existingDir := filepath.Join(t.TempDir(), "already-there")
	_ = os.MkdirAll(existingDir, 0o755)
	pinnedGGUF := fmt.Sprintf("https://huggingface.co/org/repo/blob/%s/model.gguf", rev)
	acquireCases := []struct {
		name       string
		opts       ModelAcquireOptions
		wantCode   int
		wantReason string
	}{
		{"unpinned-strict", ModelAcquireOptions{Source: "https://huggingface.co/org/repo/blob/main/model.gguf", OutDir: filepath.Join(t.TempDir(), "u"), RequirePinned: true}, 2, "invalid_model_source"},
		{"kind-mismatch", ModelAcquireOptions{Source: pinnedGGUF, OutDir: filepath.Join(t.TempDir(), "k"), Kind: "ninfer", RequirePinned: true}, 2, "invalid_model_source"},
		{"output-exists", ModelAcquireOptions{Source: pinnedGGUF, OutDir: existingDir, RequirePinned: true}, 2, "output_exists"},
	}
	for _, tc := range acquireCases {
		t.Run("acquire/"+tc.name, func(t *testing.T) {
			_, goErr := AcquireModel(context.Background(), tc.opts)
			var prep *PreparationError
			if !errors.As(goErr, &prep) {
				t.Fatalf("expected PreparationError, got %v", goErr)
			}
			if prep.Code != tc.wantCode || prep.Reason != tc.wantReason {
				t.Fatalf("got (code=%d reason=%q), want (code=%d reason=%q)", prep.Code, prep.Reason, tc.wantCode, tc.wantReason)
			}
		})
	}
}
