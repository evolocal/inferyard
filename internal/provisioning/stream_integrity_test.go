package provisioning

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProbeHFMirrorRejectsBrokenStreamsAndNonJSON200(t *testing.T) {
	t.Run("mid_stream_chunk_abort", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			_, _ = io.WriteString(rw, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n3e8\r\n")
			_ = rw.Flush()
			_ = conn.Close()
		}))
		defer srv.Close()

		hc, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{
			Endpoint: srv.URL,
			Client:   hc,
			Timeout:  5 * time.Second,
		})
		if res.Status != HFMirrorProbeUnreachable || res.HTTPStatus != http.StatusOK || res.Cause != "transfer_error" {
			t.Fatalf("mid-stream abort probe = %+v, want unreachable/200/transfer_error", res)
		}
	})

	for _, tc := range []struct {
		name       string
		ct         string
		body       string
		wantStatus string
		wantCause  string
	}{
		{"plain_text_error_200", "text/plain", "502 Bad Gateway - upstream proxy error", HFMirrorProbeUnreachable, "unexpected_content"},
		{"empty_body_200", "application/json", "", HFMirrorProbeUnreachable, "unexpected_content"},
		{"truncated_json_200", "application/json", `{"sha":"abc`, HFMirrorProbeUnreachable, "unexpected_content"},
		{"json_null_200", "application/json", "null", HFMirrorProbeUnreachable, "unexpected_content"},
		{"json_scalar_200", "application/json", `"ok"`, HFMirrorProbeUnreachable, "unexpected_content"},
		{"large_valid_json_object", "application/json", fmt.Sprintf(`{"id":"model","pad":"%s"}`, strings.Repeat("x", 16*1024)), HFMirrorProbeActive, ""},
		{"valid_json_array", "application/json", `[{"id":"model-1"}]`, HFMirrorProbeActive, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.ct)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			hc, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
			if err != nil {
				t.Fatal(err)
			}
			res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{
				Endpoint: srv.URL,
				Client:   hc,
				Timeout:  5 * time.Second,
			})
			if res.Status != tc.wantStatus || res.Cause != tc.wantCause {
				t.Fatalf("probe(%s) = %+v, want status=%q cause=%q", tc.name, res, tc.wantStatus, tc.wantCause)
			}
		})
	}
}

func TestWalkTarGzDetectsCorruptedOrTruncatedGzipTrailer(t *testing.T) {
	var validBuf bytes.Buffer
	gw := gzip.NewWriter(&validBuf)
	tw := tar.NewWriter(gw)
	payload := []byte("hello engine binary")
	if err := tw.WriteHeader(&tar.Header{Name: "llama-server", Mode: 0o755, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	validBytes := validBuf.Bytes()

	corruptCRC := append([]byte(nil), validBytes...)
	for i := len(corruptCRC) - 8; i < len(corruptCRC); i++ {
		corruptCRC[i] ^= 0xff
	}
	truncatedTrailer := append([]byte(nil), validBytes[:len(validBytes)-4]...)
	trailingGarbage := append(append([]byte(nil), validBytes...), []byte("not-a-gzip-stream")...)

	tmp := t.TempDir()
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"corrupt_crc_isize", corruptCRC},
		{"truncated_trailer", truncatedTrailer},
		{"trailing_garbage", trailingGarbage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap := filepath.Join(tmp, tc.name+".tar.gz")
			if err := os.WriteFile(ap, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			err := extractArchive(context.Background(), ap, filepath.Join(tmp, "out-"+tc.name), "tar_gz", archiveExtractOpts{})
			requirePrepReason(t, err, "engine_unpack_failed")
		})
	}

	validPath := filepath.Join(tmp, "valid.tar.gz")
	if err := os.WriteFile(validPath, validBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	validOut := filepath.Join(tmp, "out-valid")
	if err := extractArchive(context.Background(), validPath, validOut, "tar_gz", archiveExtractOpts{}); err != nil {
		t.Fatalf("extract valid tar.gz: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(validOut, "llama-server"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("extracted payload = %q err=%v, want %q", got, err, payload)
	}
}

func TestDownloadResume206UnknownTotalEnforcesRangeLength(t *testing.T) {
	prefix := bytes.Repeat([]byte("A"), 100)
	fullSuffix := bytes.Repeat([]byte("B"), 100)
	fullSum := sha256.Sum256(append(append([]byte(nil), prefix...), fullSuffix...))
	wantSHA := hex.EncodeToString(fullSum[:])

	for _, tc := range []struct {
		name          string
		contentRange  string
		contentLength string
		body          []byte
		wantErr       bool
	}{
		{"short_chunked_body", "bytes 100-199/*", "", bytes.Repeat([]byte("B"), 50), true},
		{"oversized_chunked_body", "bytes 100-199/*", "", bytes.Repeat([]byte("B"), 120), true},
		{"mismatched_content_length", "bytes 100-199/*", "50", bytes.Repeat([]byte("B"), 50), true},
		{"exact_chunked_body", "bytes 100-199/*", "", fullSuffix, false},
		{"exact_with_content_length", "bytes 100-199/*", "100", fullSuffix, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Range", tc.contentRange)
				w.Header().Set("Content-Encoding", "identity")
				if tc.contentLength != "" {
					w.Header().Set("Content-Length", tc.contentLength)
				}
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(tc.body)
			}))
			defer srv.Close()

			dest := filepath.Join(t.TempDir(), "model.bin.part")
			if err := os.WriteFile(dest, prefix, 0o600); err != nil {
				t.Fatal(err)
			}
			hc, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
			if err != nil {
				t.Fatal(err)
			}
			retries := 0
			res, dlErr := downloadFile(context.Background(), downloadFileOpts{
				URL:             srv.URL + "/model.bin",
				DestPath:        dest,
				Resume:          true,
				Concurrency:     1,
				MaxChunkRetries: &retries,
				Client:          hc,
				Timeout:         5 * time.Second,
			})
			if tc.wantErr {
				requirePrepReason(t, dlErr, "download_incomplete")
				return
			}
			if dlErr != nil || res.Bytes != 200 || res.SHA256 != wantSHA {
				t.Fatalf("resume(%s) = %+v err=%v, want bytes=200 sha=%s", tc.name, res, dlErr, wantSHA)
			}
		})
	}
}
