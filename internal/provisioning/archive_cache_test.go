package provisioning

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
)

func TestPrepareEngineArchiveCacheHitCorruptionRecoveryAndSymlinkRejection(t *testing.T) {
	binName := "llama-server"
	if runtime.GOOS == "windows" {
		binName = "llama-server.exe"
	}
	tarPath := writeTestTarGz(t, filepath.Join(t.TempDir(), "eng.tar.gz"), []tarSpec{{name: "bin/" + binName, body: "#!/bin/sh\necho ok\n", mode: 0o755}})
	tarBytes, err := os.ReadFile(tarPath)
	if err != nil {
		t.Fatalf("read test tar: %v", err)
	}
	tarSHA := sha256Hex(tarBytes)

	cacheDir := t.TempDir()
	t.Setenv(engineArchiveCacheDirEnv, cacheDir)

	var hits atomic.Int32
	hc := newMockClient(t, func(req *http.Request) (*http.Response, error) {
		hits.Add(1)
		return httpResp(req, http.StatusOK, string(tarBytes), map[string]string{"Content-Length": fmt.Sprint(len(tarBytes))}), nil
	})

	const srcURL = "https://dl.example/llama-b9999-bin-linux-x64.tar.gz"
	out1 := filepath.Join(t.TempDir(), "eng1")
	if _, err := PrepareEngine(context.Background(), EnginePrepareOptions{
		Source: srcURL, OutDir: out1, ExpectedSHA256: tarSHA, Client: hc,
	}); err != nil {
		t.Fatalf("first PrepareEngine failed: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 HTTP download on cold cache, got %d", got)
	}
	cachedFile := filepath.Join(cacheDir, tarSHA, "llama-b9999-bin-linux-x64.tar.gz")
	if _, err := os.Stat(cachedFile); err != nil {
		t.Fatalf("expected cached archive at %s: %v", cachedFile, err)
	}

	// Second PrepareEngine hits local SHA256 cache with 0 HTTP requests.
	out2 := filepath.Join(t.TempDir(), "eng2")
	if _, err := PrepareEngine(context.Background(), EnginePrepareOptions{
		Source: srcURL, OutDir: out2, ExpectedSHA256: tarSHA, Client: hc,
	}); err != nil {
		t.Fatalf("second PrepareEngine (cache hit) failed: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 0 extra HTTP downloads on warm cache, got total %d", got)
	}

	// Corrupting the cached archive forces verification failure, eviction, and clean HTTP re-fetch.
	if err := os.WriteFile(cachedFile, []byte("corrupted-bytes"), 0o600); err != nil {
		t.Fatalf("corrupt cache file: %v", err)
	}
	out3 := filepath.Join(t.TempDir(), "eng3")
	if _, err := PrepareEngine(context.Background(), EnginePrepareOptions{
		Source: srcURL, OutDir: out3, ExpectedSHA256: tarSHA, Client: hc,
	}); err != nil {
		t.Fatalf("third PrepareEngine (corrupt recovery) failed: %v", err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected HTTP re-download after corruption, got total %d", got)
	}

	// Symlinked cache entry must never be trusted.
	realOther := filepath.Join(t.TempDir(), "other.tar.gz")
	if err := os.WriteFile(realOther, tarBytes, 0o600); err != nil {
		t.Fatalf("write other file: %v", err)
	}
	_ = os.Remove(cachedFile)
	if err := os.Symlink(realOther, cachedFile); err == nil {
		if _, hit := loadCachedEngineArchive(srcURL, tarSHA, "llama-b9999-bin-linux-x64.tar.gz", filepath.Join(t.TempDir(), "dest"), nil); hit {
			t.Fatal("symlinked cached archive must be rejected")
		}
	}

	// Missing expected SHA must never hit or populate cache.
	if _, hit := loadCachedEngineArchive(srcURL, "", "llama-b9999-bin-linux-x64.tar.gz", filepath.Join(t.TempDir(), "dest2"), nil); hit {
		t.Fatal("empty expected SHA must never hit archive cache")
	}
	noSHACache := t.TempDir()
	t.Setenv(engineArchiveCacheDirEnv, noSHACache)
	if _, err := PrepareEngine(context.Background(), EnginePrepareOptions{
		Source: srcURL, OutDir: filepath.Join(t.TempDir(), "eng-nosha"), Client: hc,
	}); err != nil {
		t.Fatalf("PrepareEngine without ExpectedSHA256 failed: %v", err)
	}
	if entries, err := os.ReadDir(noSHACache); err != nil || len(entries) != 0 {
		t.Fatalf("expected empty cache when ExpectedSHA256 is omitted, got entries=%v err=%v", entries, err)
	}

	// Corrupt cache entry must not clobber an existing partial resume file at dest.
	t.Setenv(engineArchiveCacheDirEnv, cacheDir)
	_ = os.Remove(cachedFile)
	if err := os.WriteFile(cachedFile, []byte("bad-cache"), 0o600); err != nil {
		t.Fatalf("write bad cache: %v", err)
	}
	resumePart := filepath.Join(t.TempDir(), "existing.part")
	if err := os.WriteFile(resumePart, []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatalf("write resume part: %v", err)
	}
	if _, hit := loadCachedEngineArchive(srcURL, tarSHA, "llama-b9999-bin-linux-x64.tar.gz", resumePart, nil); hit {
		t.Fatal("expected corrupt cache miss")
	}
	if got, err := os.ReadFile(resumePart); err != nil || string(got) != "0123456789abcdef" {
		t.Fatalf("corrupt cache must preserve existing resume part, got %q err=%v", string(got), err)
	}
}
