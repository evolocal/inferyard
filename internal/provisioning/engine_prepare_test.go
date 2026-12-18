package provisioning

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type tarSpec struct {
	kind byte
	name string
	data []byte
	link string
	mode int64
}

func makeTestTarGz(t *testing.T, items []tarSpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, it := range items {
		kind, mode := it.kind, it.mode
		if kind == 0 {
			kind = tar.TypeReg
		}
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Name: it.name, Typeflag: kind, Mode: mode, Linkname: it.link}
		if kind == tar.TypeReg {
			hdr.Size = int64(len(it.data))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if kind == tar.TypeReg && len(it.data) > 0 {
			if _, err := tw.Write(it.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type zipSpec struct {
	name  string
	data  []byte
	attr  uint32
	flags uint16
}

func makeTestZip(t *testing.T, items []zipSpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, it := range items {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: it.name, Method: zip.Deflate, ExternalAttrs: it.attr, Flags: it.flags})
		if err != nil {
			t.Fatal(err)
		}
		if len(it.data) > 0 {
			if _, err := w.Write(it.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256HexBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

type hostRewriteRT struct {
	target *url.URL
	base   http.RoundTripper
}

func (r hostRewriteRT) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme, clone.URL.Host, clone.Host = r.target.Scheme, r.target.Host, r.target.Host
	return r.base.RoundTrip(clone)
}

func newLocalTLSClient(t *testing.T, routes map[string][]byte) (*httptest.Server, *HTTPClient) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, ok := routes[req.URL.Path]
		if !ok {
			http.NotFound(w, req)
			return
		}
		http.ServeContent(w, req, filepath.Base(req.URL.Path), time.Unix(0, 0), bytes.NewReader(body))
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	client, err := NewHTTPClientWithTransport("", 30*time.Second, hostRewriteRT{target: u, base: srv.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	return srv, client
}

func assertPrepReason(t *testing.T, err error, want string) *PreparationError {
	t.Helper()
	var prep *PreparationError
	if !errors.As(err, &prep) {
		t.Fatalf("expected PreparationError(%q), got %v", want, err)
	}
	if prep.Reason != want {
		t.Fatalf("reason=%q want=%q (details=%v)", prep.Reason, want, prep.Details)
	}
	return prep
}

func TestEnginePrepareLocalTLS_LlamaCudaNInferAndAcquire(t *testing.T) {
	llamaTar := makeTestTarGz(t, []tarSpec{
		{name: "llama-b12232/llama-server", data: []byte("#!/bin/sh\nexit 0\n"), mode: 0o755},
		{name: "llama-b12232/libggml-cuda.so", data: []byte("GGML_CUDA"), mode: 0o755},
	})
	cudartWhl := makeTestZip(t, []zipSpec{
		{name: "nvidia/cuda_runtime/lib/libcudart.so.12", data: []byte("CUDART_12_8"), attr: (zipModeReg | 0o755) << 16},
	})
	cublasWhl := makeTestZip(t, []zipSpec{
		{name: "nvidia/cublas/lib/libcublas.so.12", data: []byte("CUBLAS_12_8"), attr: (zipModeReg | 0o755) << 16},
		{name: "nvidia/cublas/lib/libcublasLt.so.12", data: []byte("CUBLASLT_12_8"), attr: (zipModeReg | 0o755) << 16},
	})
	ninferTar := makeTestTarGz(t, []tarSpec{
		{name: "ninfer/bin/ninfer-serve", data: []byte("#!/bin/sh\nexit 0\n"), mode: 0o755},
		{name: "ninfer/runtime/cuda/libcudart.so.12", data: []byte("NINFER_CUDA"), mode: 0o755},
	})
	_, client := newLocalTLSClient(t, map[string][]byte{
		"/releases/download/prism-b12232-f702476/llama-bin.tar.gz": llamaTar,
		"/wheels/cudart.whl":                      cudartWhl,
		"/wheels/cublas.whl":                      cublasWhl,
		"/releases/download/v0.4.2/ninfer.tar.gz": ninferTar,
	})

	tmp := t.TempDir()
	var progBuf bytes.Buffer
	details, err := PrepareEngine(context.Background(), EnginePrepareOptions{
		Source:         "https://example.test/releases/download/prism-b12232-f702476/llama-bin.tar.gz",
		OutDir:         filepath.Join(tmp, "cuda-engine"),
		ExpectedSHA256: sha256HexBytes(llamaTar),
		RuntimeSources: []RuntimeSourceSpec{
			{URL: "https://example.test/wheels/cudart.whl", ExpectedSHA256: sha256HexBytes(cudartWhl)},
			{URL: "https://example.test/wheels/cublas.whl", ExpectedSHA256: sha256HexBytes(cublasWhl)},
		},
		Resume: true, ProgressStream: &progBuf, Client: client,
	})
	if err != nil {
		t.Fatalf("PrepareEngine cuda failed: %v", err)
	}
	binDir := filepath.Join(details["out"].(string), "llama-b12232")
	for file, want := range map[string]string{"libcudart.so.12": "CUDART_12_8", "libcublas.so.12": "CUBLAS_12_8", "libcublasLt.so.12": "CUBLASLT_12_8"} {
		if got, rErr := os.ReadFile(filepath.Join(binDir, file)); rErr != nil || string(got) != want {
			t.Fatalf("runtime lib %s=%q err=%v want=%q", file, string(got), rErr, want)
		}
	}
	if rcpt := ReadManagedEngineReceipt(details["out"].(string)); rcpt == nil || rcpt["family"] != "llama-cpp" || rcpt["version"] != "prism-b12232-f702476" {
		t.Fatalf("unexpected llama managed receipt: %v", rcpt)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(filepath.Join(details["out"].(string), ManagedEngineReceiptName)); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 receipt mode, got %v %v", st, err)
		}
	}
	if !strings.Contains(progBuf.String(), `"stage":"extracting"`) || !strings.Contains(progBuf.String(), `"stage":"preparing"`) {
		t.Fatalf("expected extracting/preparing events: %s", progBuf.String())
	}

	nDet, err := PrepareEngine(context.Background(), EnginePrepareOptions{
		Source: "https://example.test/releases/download/v0.4.2/ninfer.tar.gz",
		OutDir: filepath.Join(tmp, "ninfer-0.4.2"), Client: client,
	})
	if err != nil {
		t.Fatalf("PrepareEngine ninfer failed: %v", err)
	}
	nOut := nDet["out"].(string)
	if got, err := os.ReadFile(filepath.Join(nOut, "ninfer", "bin", "libcudart.so.12")); err != nil || string(got) != "NINFER_CUDA" {
		t.Fatalf("expected ninfer cuda lib copied, got %q %v", string(got), err)
	}
	var inst map[string]any
	instRaw, err := os.ReadFile(filepath.Join(nOut, "installation.json"))
	if err != nil || json.Unmarshal(instRaw, &inst) != nil || inst["family"] != "ninfer" || inst["executable"] != filepath.Join(nOut, "ninfer", "bin", "ninfer-serve") {
		t.Fatalf("unexpected remapped ninfer installation: %s err=%v", string(instRaw), err)
	}

	acqDet, err := AcquireEngine(context.Background(), EngineAcquireOptions{
		Source: "https://example.test/releases/download/v0.4.2/ninfer.tar.gz",
		OutDir: filepath.Join(tmp, "acquired"), Client: client,
	})
	if err != nil || acqDet["sha256"] != sha256HexBytes(ninferTar) || acqDet["bytes"].(int64) != int64(len(ninferTar)) {
		t.Fatalf("AcquireEngine mismatch: det=%v err=%v", acqDet, err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "acquired", "engine-source.json")); !os.IsNotExist(err) {
		t.Fatalf("engine-source.json must not be written, got err=%v", err)
	}
}
