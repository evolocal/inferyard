package transfer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDownloadChecksumMismatchRemovesPartFile(t *testing.T) {
	payload, _ := makePayload(32 * 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveRangePayload(w, r, payload, `"etag-badsha"`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest, part := filepath.Join(dir, "bad.bin"), filepath.Join(dir, "bad.bin.part")
	_, err := Download(context.Background(), DownloadRequest{
		URL: srv.URL + "/bad", DestPath: dest, PartPath: part,
		ExpectedSHA256: strings.Repeat("0", 64), ChunkBytes: 16 * 1024, Client: srv.Client(),
	})
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}
	if _, statErr := os.Stat(part); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected .part deleted on checksum mismatch, stat err=%v", statErr)
	}
	if _, statErr := os.Stat(dest); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected dest not created on checksum mismatch, stat err=%v", statErr)
	}
}

func TestDownloadRejectsUntrustedRedirectAndStripsCrossOriginAuth(t *testing.T) {
	payload, wantSHA := makePayload(32 * 1024)
	var seenAuthOnCDN atomic.Value
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuthOnCDN.Store(r.Header.Get("Authorization"))
		serveRangePayload(w, r, payload, `"etag-cdn"`)
	}))
	defer cdn.Close()

	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("evil"))
	}))
	defer evil.Close()

	var targetURL atomic.Value
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetURL.Load().(string), http.StatusFound)
	}))
	defer origin.Close()

	originParsed, _ := url.Parse(origin.URL)
	cdnParsed, _ := url.Parse(cdn.URL)
	validate := func(raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			return err
		}
		if u.Host == originParsed.Host || u.Host == cdnParsed.Host {
			return nil
		}
		return fmt.Errorf("disallowed host %s", u.Host)
	}

	targetURL.Store(evil.URL + "/payload")
	_, err := Download(context.Background(), DownloadRequest{
		URL: origin.URL + "/start", DestPath: filepath.Join(t.TempDir(), "blocked.bin"),
		ValidateURL: validate, Client: origin.Client(),
	})
	if !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("expected ErrInvalidURL on untrusted redirect, got %v", err)
	}

	targetURL.Store(cdn.URL + "/payload")
	hdr := make(http.Header)
	hdr.Set("Authorization", "Bearer secret-token")
	res, err := Download(context.Background(), DownloadRequest{
		URL: origin.URL + "/start", DestPath: filepath.Join(t.TempDir(), "ok.bin"),
		ExpectedSHA256: wantSHA, ChunkBytes: 16 * 1024, Headers: hdr,
		ValidateURL: validate, Client: origin.Client(),
	})
	if err != nil || res.SHA256 != wantSHA {
		t.Fatalf("trusted redirect download failed: res=%+v err=%v", res, err)
	}
	if auth, _ := seenAuthOnCDN.Load().(string); auth != "" {
		t.Fatalf("expected Authorization stripped on cross-origin redirect, got %q", auth)
	}
}
