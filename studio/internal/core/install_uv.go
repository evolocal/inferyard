package core

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"inferyard/studio/internal/l10n"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Official SHA-256 checksums for pinned uv release archives, avoiding a second
// network round-trip for *.sha256 while preserving remote fallback for unpinned
// releases or platforms.
var pinnedUVAssetSHA256 = map[string]string{
	"0.13.6/uv-aarch64-apple-darwin.tar.gz":      "60fbd5c8a1ed681845eea28d9d622fcde03c51e91a43465b64a1e17db1ed3472",
	"0.13.6/uv-x86_64-apple-darwin.tar.gz":       "63ba17fdda55ad1a230d4b37fc6017ffa10c23688c83818bd3bfdf914c652a02",
	"0.13.6/uv-x86_64-unknown-linux-gnu.tar.gz":  "f29c3e94ffabd7e6f3ba521dba169a9b7ec12100bf3257087f0f24f6123f3645",
	"0.13.6/uv-aarch64-unknown-linux-gnu.tar.gz": "229e194255c7958d86d56e8790d969a6f74736592133f0dfd0076f754c642c1d",
	"0.13.6/uv-x86_64-pc-windows-msvc.zip":       "a2a8820d5eea32f08ef467ef3b7f66883a9b076d5737a2fc2fbb5f458d1bb50f",
}

func expectedUVAssetSHA256(ctx context.Context, base, release, asset string) (string, *ApiError) {
	if pinned, ok := pinnedUVAssetSHA256[release+"/"+asset]; ok && pinned != "" {
		return pinned, nil
	}
	sumText, e := fetchURL(ctx, base+asset+".sha256")
	if e != nil {
		return "", e
	}
	want := strings.Fields(string(sumText))
	if len(want) == 0 {
		return "", &ApiError{Code: "install_checksum_failed", Message: l10n.TR("core.install.err.checksum_file_invalid")}
	}
	return want[0], nil
}

func uvAsset() (string, *ApiError) {
	assets := map[string]string{
		"darwin/arm64": "uv-aarch64-apple-darwin.tar.gz", "darwin/amd64": "uv-x86_64-apple-darwin.tar.gz",
		"linux/amd64": "uv-x86_64-unknown-linux-gnu.tar.gz", "linux/arm64": "uv-aarch64-unknown-linux-gnu.tar.gz",
		"windows/amd64": "uv-x86_64-pc-windows-msvc.zip",
	}
	plat := runtime.GOOS + "/" + runtime.GOARCH
	if name, ok := assets[plat]; ok {
		return name, nil
	}
	return "", &ApiError{Code: "install_unsupported", Message: l10n.TR("core.install.err.unsupported_platform"), Limitations: []string{"platform:" + plat}}
}

func httpGet(ctx context.Context, rawURL string) (*http.Response, *ApiError) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, Err("internal_error")
	}
	resp, err := installHTTPDo(req)
	if err != nil {
		return nil, &ApiError{Code: "download_failed", Message: l10n.TR("core.install.err.download_failed"), Details: map[string]any{"url": rawURL, "error": err.Error()}}
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, &ApiError{Code: "download_failed", Message: l10n.TR("core.install.err.download_failed"), Details: map[string]any{"url": rawURL, "status": resp.StatusCode}}
	}
	return resp, nil
}

func fetchURL(ctx context.Context, rawURL string) ([]byte, *ApiError) {
	return fetchURLProgress(ctx, rawURL, nil)
}

func fetchURLProgress(ctx context.Context, rawURL string, onProgress func(done, total int64)) ([]byte, *ApiError) {
	resp, e := httpGet(ctx, rawURL)
	if e != nil {
		return nil, e
	}
	defer resp.Body.Close()
	if resp.ContentLength > maxFetchBytes {
		return nil, &ApiError{Code: "download_too_large", Message: l10n.TR("core.install.err.download_too_large"), Details: map[string]any{"url": rawURL, "content_length": resp.ContentLength}}
	}
	var buf bytes.Buffer
	if resp.ContentLength > 0 {
		buf.Grow(int(resp.ContentLength))
	}
	chunk := make([]byte, 32*1024)
	var done int64
	lastReportAt := time.Time{}
	lastPct := -1
	for {
		n, err := resp.Body.Read(chunk)
		if n > 0 {
			done += int64(n)
			if done > maxFetchBytes {
				return nil, &ApiError{Code: "download_too_large", Message: l10n.TR("core.install.err.download_too_large"), Details: map[string]any{"url": rawURL}}
			}
			_, _ = buf.Write(chunk[:n])
			if onProgress != nil && resp.ContentLength > 0 {
				pct := int(done * 100 / resp.ContentLength)
				now := time.Now()
				if pct >= 100 || pct-lastPct >= 2 || now.Sub(lastReportAt) >= 150*time.Millisecond {
					lastPct, lastReportAt = pct, now
					onProgress(done, resp.ContentLength)
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if ctx != nil && ctx.Err() != nil {
				return nil, Err("cancelled")
			}
			return nil, &ApiError{Code: "download_failed", Message: l10n.TR("core.install.err.download_interrupted"), Details: map[string]any{"url": rawURL}}
		}
	}
	return buf.Bytes(), nil
}

func downloadUV(ctx context.Context, toolsDir string) (string, *ApiError) {
	return downloadUVProgress(ctx, toolsDir, nil)
}

func downloadUVProgress(ctx context.Context, toolsDir string, onProgress func(done, total int64)) (string, *ApiError) {
	asset, e := uvAsset()
	if e != nil {
		return "", e
	}
	base := "https://github.com/astral-sh/uv/releases/download/" + uvRelease + "/"
	archive, e := fetchURLProgress(ctx, base+asset, onProgress)
	if e != nil {
		return "", e
	}
	wantHash, e := expectedUVAssetSHA256(ctx, base, uvRelease, asset)
	if e != nil {
		return "", e
	}
	sum := sha256.Sum256(archive)
	if !strings.EqualFold(wantHash, hex.EncodeToString(sum[:])) {
		return "", &ApiError{Code: "install_checksum_failed", Message: l10n.TR("core.install.err.checksum_mismatch")}
	}
	if os.MkdirAll(toolsDir, 0700) != nil {
		return "", Err("internal_error")
	}
	target := filepath.Join(toolsDir, uvBinaryName())
	if strings.HasSuffix(asset, ".zip") {
		e = unpackUVZip(archive, target)
	} else {
		e = unpackUVTarGz(archive, target)
	}
	if e != nil {
		return "", e
	}
	if os.Chmod(target, 0755) != nil {
		return "", Err("internal_error")
	}
	return target, nil
}

func unpackUVTarGz(archive []byte, target string) *ApiError {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return &ApiError{Code: "install_unpack_failed", Message: l10n.TR("core.install.err.archive_corrupted")}
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return &ApiError{Code: "install_unpack_failed", Message: l10n.TR("core.install.err.uv_binary_missing")}
		}
		if err != nil {
			return &ApiError{Code: "install_unpack_failed", Message: l10n.TR("core.install.err.archive_corrupted")}
		}
		if filepath.Base(h.Name) == uvBinaryName() && h.Typeflag == tar.TypeReg {
			return writeBinary(tr, target)
		}
	}
}

func unpackUVZip(archive []byte, target string) *ApiError {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return &ApiError{Code: "install_unpack_failed", Message: l10n.TR("core.install.err.archive_corrupted")}
	}
	for _, f := range zr.File {
		if filepath.Base(f.Name) != uvBinaryName() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return &ApiError{Code: "install_unpack_failed", Message: l10n.TR("core.install.err.archive_corrupted")}
		}
		defer rc.Close()
		return writeBinary(rc, target)
	}
	return &ApiError{Code: "install_unpack_failed", Message: l10n.TR("core.install.err.uv_binary_missing")}
}

func writeBinary(src io.Reader, target string) *ApiError {
	return writeBinaryTo(src, target, "install_unpack_failed", l10n.TR("core.install.err.write_tools_failed"))
}

func writeBinaryTo(src io.Reader, target, code, message string) *ApiError {
	tmp := target + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return Err("internal_error")
	}
	_, copyErr := io.Copy(f, src)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		os.Remove(tmp)
		return &ApiError{Code: code, Message: message}
	}
	if os.Rename(tmp, target) != nil {
		os.Remove(tmp)
		return Err("internal_error")
	}
	return nil
}
