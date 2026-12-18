package provisioning

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSinglePassPsExtractSafeTarSecurityAndStrip(t *testing.T) {
	tmp := t.TempDir()
	stripFn := func(names []string) string { return psStripSingleRoot(names, "setup.py") }
	isReserved := func(n string) bool { return psPolystrataReservedNames[strings.ToLower(n)] }
	validate := func(files map[string]bool) error {
		if !files["setup.py"] {
			return NewPrepError("polystrata_runtime_invalid", 2, nil)
		}
		return nil
	}

	cases := []struct {
		name   string
		specs  []tarSpec
		reason string
	}{
		{
			name: "strip_root_symlink_escape",
			specs: []tarSpec{
				{kind: tar.TypeDir, name: "pkg/"},
				{name: "pkg/setup.py", data: []byte("ok")},
				{kind: tar.TypeSymlink, name: "pkg/esc", link: "../outside"},
			},
			reason: "unsafe_archive_entry",
		},
		{
			name: "strip_root_reserved_name",
			specs: []tarSpec{
				{kind: tar.TypeDir, name: "pkg/"},
				{name: "pkg/setup.py", data: []byte("ok")},
				{name: "pkg/" + InstallationFileName, data: []byte("{}")},
			},
			reason: "unsafe_archive_entry",
		},
		{
			name: "reverse_order_write_through_symlink",
			specs: []tarSpec{
				{name: "setup.py", data: []byte("ok")},
				{name: "sub/file.txt", data: []byte("x")},
				{kind: tar.TypeSymlink, name: "sub", link: "other"},
			},
			reason: "unsafe_archive_entry",
		},
		{
			name: "casefold_parent_collision",
			specs: []tarSpec{
				{name: "setup.py", data: []byte("ok")},
				{name: "Dir/a.txt", data: []byte("1")},
				{name: "dir/b.txt", data: []byte("2")},
			},
			reason: "unsafe_archive_entry",
		},
		{
			name: "symlink_loop",
			specs: []tarSpec{
				{name: "setup.py", data: []byte("ok")},
				{kind: tar.TypeSymlink, name: "a", link: "b"},
				{kind: tar.TypeSymlink, name: "b", link: "a"},
			},
			reason: "unsafe_archive_entry",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			arch := filepath.Join(tmp, tc.name+".tar.gz")
			if err := os.WriteFile(arch, makeTestTarGz(t, tc.specs), 0o600); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(tmp, "out-"+tc.name)
			err := psExtractSafeTar(t.Context(), arch, out, stripFn, isReserved, validate, nil)
			assertPrepReason(t, err, tc.reason)
			if _, statErr := os.Lstat(out); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("failed extraction left %s", out)
			}
		})
	}
}

func TestSinglePassRuntimeTarLibsExtractAndReject(t *testing.T) {
	tmp := t.TempDir()
	goodTar := filepath.Join(tmp, "rt-good.tar.gz")
	if err := os.WriteFile(goodTar, makeTestTarGz(t, []tarSpec{
		{name: "lib/libcudart.so.12.4", data: []byte("CUDART_BIN"), mode: 0o755},
		{kind: tar.TypeSymlink, name: "lib/libcudart.so.12", link: "libcudart.so.12.4"},
	}), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyTar := filepath.Join(tmp, "rt-empty.tar.gz")
	if err := os.WriteFile(emptyTar, makeTestTarGz(t, []tarSpec{
		{name: "README.txt", data: []byte("no libs")},
	}), 0o600); err != nil {
		t.Fatal(err)
	}
	collideTar := filepath.Join(tmp, "rt-collide.tar.gz")
	if err := os.WriteFile(collideTar, makeTestTarGz(t, []tarSpec{
		{name: "lib/libcudart.so.12.4", data: []byte("DIFFERENT_SIZE_BIN"), mode: 0o755},
	}), 0o600); err != nil {
		t.Fatal(err)
	}

	outDir, err := openAnchoredDir(filepath.Join(tmp, "stage-ok"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer outDir.close()
	installed, err := installRuntimeSharedLibsFromArchives(t.Context(), []string{goodTar}, outDir, "bin/llama-server")
	if err != nil {
		t.Fatalf("installRuntimeSharedLibsFromArchives good failed: %v", err)
	}
	if len(installed) != 2 {
		t.Fatalf("installed=%v want 2 entries", installed)
	}
	if got, err := os.ReadFile(filepath.Join(outDir.path, "bin", "libcudart.so.12.4")); err != nil || string(got) != "CUDART_BIN" {
		t.Fatalf("extracted lib mismatch: %q err=%v", string(got), err)
	}

	outEmpty, err := openAnchoredDir(filepath.Join(tmp, "stage-empty"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer outEmpty.close()
	_, err = installRuntimeSharedLibsFromArchives(t.Context(), []string{emptyTar}, outEmpty, "bin/llama-server")
	assertPrepReason(t, err, "runtime_asset_mismatch")

	outCollide, err := openAnchoredDir(filepath.Join(tmp, "stage-collide"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer outCollide.close()
	_, err = installRuntimeSharedLibsFromArchives(t.Context(), []string{goodTar, collideTar}, outCollide, "bin/llama-server")
	assertPrepReason(t, err, "runtime_library_collision")
}

func TestResumeWithoutExpectedSizeSkipsHalfPartHashAndVerifiesEndToEnd(t *testing.T) {
	payload := distinctPayload(128 * 1024)
	wantSHA := testSHA256(payload)
	part := filepath.Join(t.TempDir(), "half.part")
	if err := os.WriteFile(part, payload[:64*1024], 0o600); err != nil {
		t.Fatal(err)
	}

	// checkResumeOffset must not mark done or delete a half-downloaded .part when expectedSize == nil.
	off, done, _, err := checkResumeOffset(part, true, nil, wantSHA)
	if err != nil || done || off != 64*1024 {
		t.Fatalf("checkResumeOffset(expectedSize=nil) = (off=%d, done=%v, err=%v), want (65536, false, nil)", off, done, err)
	}

	var rangeSeen atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeSeen.Store(r.Header.Get("Range"))
		start, end, ok := parseTestRange(r.Header.Get("Range"), len(payload))
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeRangeChunk(w, payload, start, end, `"v1"`)
	}))
	defer srv.Close()

	res, err := DownloadFile(context.Background(), DownloadFileOptions{
		URL: srv.URL + "/model.gguf", DestPath: part, Resume: true, ExpectedSHA256: wantSHA,
		ChunkBytes: 64 * 1024, Concurrency: 2, Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("DownloadFile resume failed: %v", err)
	}
	if res.Bytes != int64(len(payload)) || res.SHA256 != wantSHA {
		t.Fatalf("unexpected resumed result: %+v", res)
	}
	if rng, _ := rangeSeen.Load().(string); !strings.HasPrefix(rng, "bytes=65536-") {
		t.Fatalf("expected resume from 65536, got Range=%q", rng)
	}
}

func TestIdleTimeoutBodyThrottledResetKeepsStreamAliveAndTimesOutOnStall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.WriteHeader(http.StatusOK)
		if r.URL.Path == "/trickle" {
			for range 8 {
				_, _ = w.Write(bytes.Repeat([]byte("a"), 1024))
				if flusher != nil {
					flusher.Flush()
				}
				time.Sleep(35 * time.Millisecond)
			}
			return
		}
		_, _ = w.Write([]byte("head"))
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(500 * time.Millisecond)
	}))
	defer srv.Close()

	client, err := NewHTTPClientWithTransport("", 150*time.Millisecond, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	// Trickle total ~280ms (>150ms timeout) succeeds because reads keep resetting the timer.
	res, err := DownloadFile(context.Background(), DownloadFileOptions{
		URL: srv.URL + "/trickle", DestPath: filepath.Join(t.TempDir(), "trickle.part"),
		Client: client, Concurrency: 1, Timeout: 150 * time.Millisecond,
	})
	if err != nil || res.Bytes != 8*1024 {
		t.Fatalf("trickle download failed: res=%+v err=%v", res, err)
	}
	zero := 0
	_, err = DownloadFile(context.Background(), DownloadFileOptions{
		URL: srv.URL + "/stall", DestPath: filepath.Join(t.TempDir(), "stall.part"),
		Client: client, Concurrency: 1, MaxChunkRetries: &zero, Timeout: 150 * time.Millisecond,
	})
	var prep *PreparationError
	if !errors.As(err, &prep) || prep.Details["failure_cause"] != "network_timeout" {
		t.Fatalf("expected network_timeout on stalled stream, got %v", err)
	}
}

func TestProbeBundleItemSizesRunsConcurrently(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		inFlight.Add(-1)
		w.Header().Set("Content-Length", strconv.Itoa(1024))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	items := make([]stagedBundleItem, 6)
	for i := range items {
		items[i] = stagedBundleItem{relPath: fmt.Sprintf("shard-%d.gguf", i), url: fmt.Sprintf("%s/s%d", srv.URL, i)}
	}
	if err := probeBundleItemSizes(context.Background(), client, items, "", nil); err != nil {
		t.Fatalf("probeBundleItemSizes: %v", err)
	}
	for i, it := range items {
		if it.expectedSize == nil || *it.expectedSize != 1024 {
			t.Fatalf("item %d expectedSize=%v want 1024", i, it.expectedSize)
		}
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected concurrent probes (maxInFlight >= 2), got %d", maxInFlight.Load())
	}
}

func TestPolystrataPythonSingleProcessVenvCheckAndUserBinUV(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell mock scripts")
	}
	tmp := t.TempDir()

	// 1. CheckPythonVenv invokes python exactly once with `-c import venv, ensurepip`.
	logFile := filepath.Join(tmp, "py-calls.log")
	mockPy := filepath.Join(tmp, "python3")
	script := "#!/bin/sh\necho \"$*\" >> \"" + logFile + "\"\nexit 0\n"
	if err := os.WriteFile(mockPy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if !CheckPythonVenv(context.Background(), mockPy) {
		t.Fatal("expected CheckPythonVenv to succeed")
	}
	rawLog, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "import venv, ensurepip") {
		t.Fatalf("expected 1 probe call with 'import venv, ensurepip', got %q", lines)
	}

	// 2. ResolvePolystrataVenvCreator discovers uv in HOME/.local/bin when HOME is present.
	fakeHome := filepath.Join(tmp, "home")
	uvPath := filepath.Join(fakeHome, ".local", "bin", "uv")
	if err := os.MkdirAll(filepath.Dir(uvPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uvPath, []byte("#!/bin/sh\necho 'uv 0.13.6'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	creator, blockers := ResolvePolystrataVenvCreator(context.Background(), PolystrataPythonOptions{
		System: "Linux",
		Env:    map[string]string{"PATH": "", "HOME": fakeHome},
	})
	if len(blockers) != 0 || creator == nil || creator.Kind != "uv" || creator.Executable != uvPath {
		t.Fatalf("expected user-bin uv %q, got creator=%+v blockers=%+v", uvPath, creator, blockers)
	}
}
