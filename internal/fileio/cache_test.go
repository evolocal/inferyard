package fileio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyHashFileSmallLimitAndCancel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.bin")
	payload := bytes.Repeat([]byte("inferyard-fileio-check-0123456789"), 2048)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	h := sha256.New()
	n, err := CopyHashFile(context.Background(), h, f, int64(len(payload)))
	if err != nil {
		t.Fatalf("CopyHashFile: %v", err)
	}
	wantFull := sha256.Sum256(payload)
	if n != int64(len(payload)) || hex.EncodeToString(h.Sum(nil)) != hex.EncodeToString(wantFull[:]) {
		t.Fatalf("full hash mismatch: n=%d got=%x want=%x", n, h.Sum(nil), wantFull)
	}

	// Prefix limit hashing.
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	const prefixLen = 1024
	hPrefix := sha256.New()
	pn, err := CopyHashFileLimit(context.Background(), hPrefix, f, int64(len(payload)), prefixLen)
	if err != nil {
		t.Fatalf("CopyHashFileLimit: %v", err)
	}
	wantPrefix := sha256.Sum256(payload[:prefixLen])
	if pn != prefixLen || hex.EncodeToString(hPrefix.Sum(nil)) != hex.EncodeToString(wantPrefix[:]) {
		t.Fatalf("prefix hash mismatch: n=%d got=%x want=%x", pn, hPrefix.Sum(nil), wantPrefix)
	}

	// Exercise F_NOCACHE / FADV_DONTNEED path with > 16 MiB hint on the same fd.
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	hHint := sha256.New()
	hn, err := CopyHashFile(context.Background(), hHint, f, LargeFileCacheThreshold+1)
	if err != nil || hn != int64(len(payload)) || hex.EncodeToString(hHint.Sum(nil)) != hex.EncodeToString(wantFull[:]) {
		t.Fatalf("large-hint CopyHashFile failed: n=%d err=%v", hn, err)
	}

	// Pooled buffer sizes.
	smallBuf, relSmall := AcquireHashBuffer(1024)
	if len(smallBuf) != SmallHashBufSize {
		t.Fatalf("small buf len = %d, want %d", len(smallBuf), SmallHashBufSize)
	}
	relSmall()

	largeBuf, relLarge := AcquireHashBuffer(LargeFileCacheThreshold + 1)
	if len(largeBuf) != LargeHashBufSize {
		t.Fatalf("large buf len = %d, want %d", len(largeBuf), LargeHashBufSize)
	}
	relLarge()

	// Context cancellation.
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CopyHashFile(ctx, sha256.New(), f, int64(len(payload))); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
