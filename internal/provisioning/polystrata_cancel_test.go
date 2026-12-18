package provisioning

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeTestPolystrataTarGz(t *testing.T, archivePath string, files map[string]string) {
	t.Helper()
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeTestPolystrataZip(t *testing.T, archivePath string, files map[string]string) {
	t.Helper()
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPolystrataExtractAndPublishHonorContextCancellation(t *testing.T) {
	tmp := t.TempDir()
	files := map[string]string{
		"poly-root/setup.py":            "print('setup')\n",
		"poly-root/terminal/setup.py":   "print('term')\n",
		"poly-root/terminal/payload.go": strings.Repeat("x", 4096),
	}
	tarPath := filepath.Join(tmp, "poly.tar.gz")
	zipPath := filepath.Join(tmp, "poly.zip")
	writeTestPolystrataTarGz(t, tarPath, files)
	writeTestPolystrataZip(t, zipPath, files)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	tarOut := filepath.Join(tmp, "tar-out")
	if err := psExtractSafeTar(cancelled, tarPath, tarOut, nil, nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from psExtractSafeTar, got %v", err)
	}
	if _, err := os.Lstat(tarOut); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled psExtractSafeTar must not publish %s, stat err=%v", tarOut, err)
	}

	zipOut := filepath.Join(tmp, "zip-out")
	if err := psExtractSafeZip(cancelled, zipPath, zipOut, nil, nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from psExtractSafeZip, got %v", err)
	}
	if _, err := os.Lstat(zipOut); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled psExtractSafeZip must not publish %s, stat err=%v", zipOut, err)
	}

	pubOut := filepath.Join(tmp, "pub-out")
	staging := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	err := psExtractAndPublishPolystrata(cancelled, tarPath, pubOut, "tar_gz", "https://example.test/poly.tar.gz", strings.Repeat("a", 64), staging)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from psExtractAndPublishPolystrata, got %v", err)
	}
	if _, statErr := os.Lstat(pubOut); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("cancelled psExtractAndPublishPolystrata must not publish %s, stat err=%v", pubOut, statErr)
	}

	// Mid-stream cancellation inside ctxReader must halt immediately before reading remaining bytes.
	midCtx, midCancel := context.WithCancel(t.Context())
	r := ctxReader{ctx: midCtx, r: bytes.NewReader(bytes.Repeat([]byte("a"), 1024))}
	buf := make([]byte, 16)
	n, err := r.Read(buf)
	if err != nil || n != 16 {
		t.Fatalf("expected first read to succeed, n=%d err=%v", n, err)
	}
	midCancel()
	if _, err := io.ReadAll(r); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on subsequent read, got %v", err)
	}
}

func TestPolystrataVenvAndSubprocessHonorContextCancellation(t *testing.T) {
	tmp := t.TempDir()
	venvDir := filepath.Join(tmp, ".venv")
	if err := os.MkdirAll(filepath.Join(venvDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(venvDir, "bin", "python"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	reuse := true
	if _, err := psEnsurePolystrataVenv(cancelled, tmp, "darwin", 5*time.Second, nil, "", nil, &reuse, "", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled even when reusable .venv exists, got %v", err)
	}

	if runtime.GOOS == "windows" {
		return
	}
	subCtx, subCancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(80 * time.Millisecond)
		subCancel()
	}()
	start := time.Now()
	err := psRunVenvSubprocess(subCtx, []string{"/bin/sh", "-c", "sleep 10"}, "", nil, 10*time.Second, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from cancelled psRunVenvSubprocess, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("expected cancelled venv subprocess to return promptly, took %v", elapsed)
	}

	// Verify cancelling psRunVenvSubprocess terminates grandchild processes in the process group.
	pidFile := filepath.Join(tmp, "grandchild.pid")
	pgCtx, pgCancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		script := "sleep 30 & echo $! > " + pidFile + "; wait"
		done <- psRunVenvSubprocess(pgCtx, []string{"/bin/sh", "-c", script}, "", nil, 10*time.Second, false)
	}()
	deadline := time.Now().Add(3 * time.Second)
	var childPID int
	for time.Now().Before(deadline) {
		if raw, rErr := os.ReadFile(pidFile); rErr == nil {
			if n, pErr := strconv.Atoi(strings.TrimSpace(string(raw))); pErr == nil && n > 0 {
				childPID = n
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if childPID == 0 {
		pgCancel()
		t.Fatal("timed out waiting for grandchild PID")
	}
	pgCancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from grandchild test, got %v", err)
	}
	killDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(killDeadline) && psPIDAlive(childPID) {
		time.Sleep(25 * time.Millisecond)
	}
	if psPIDAlive(childPID) {
		t.Fatalf("expected grandchild pid %d to be terminated with process group", childPID)
	}
}

func TestPreflightAndEngineArchiveExtractHonorContextCancellation(t *testing.T) {
	tmp := t.TempDir()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := RunPolystrataPreflight(cancelled, PolystrataPreflightOptions{
		OutDir:     filepath.Join(tmp, "poly"),
		DataDir:    filepath.Join(tmp, "data"),
		EngineOnly: true,
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from RunPolystrataPreflight, got %v", err)
	}

	files := map[string]string{
		"llama/llama-server": "#!/bin/sh\necho ok\n",
	}
	tarPath := filepath.Join(tmp, "engine.tar.gz")
	zipPath := filepath.Join(tmp, "engine.zip")
	writeTestPolystrataTarGz(t, tarPath, files)
	writeTestPolystrataZip(t, zipPath, files)

	tarOut := filepath.Join(tmp, "eng-tar")
	if _, err := ExtractEngineTar(cancelled, tarPath, tarOut); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from ExtractEngineTar, got %v", err)
	}
	if _, err := os.Lstat(tarOut); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled ExtractEngineTar must not publish %s, stat err=%v", tarOut, err)
	}

	zipOut := filepath.Join(tmp, "eng-zip")
	if _, err := ExtractEngineZip(cancelled, zipPath, zipOut); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from ExtractEngineZip, got %v", err)
	}
	if _, err := os.Lstat(zipOut); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled ExtractEngineZip must not publish %s, stat err=%v", zipOut, err)
	}
}
