package provisioning

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const engineArchiveCacheDirEnv = "INFERYARD_ENGINE_ARCHIVE_CACHE_DIR"

func resolveEngineArchiveCacheRoot() string {
	raw := strings.TrimSpace(os.Getenv(engineArchiveCacheDirEnv))
	if raw == "" || !filepath.IsAbs(raw) {
		return ""
	}
	clean := filepath.Clean(raw)
	info, err := os.Lstat(clean)
	if err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.IsDir()) {
		return ""
	}
	return clean
}

func safeCacheArchivePath(cacheRoot, sha, filename string) (string, bool) {
	normSHA := normLower(sha)
	if cacheRoot == "" || !sha256RE.MatchString(normSHA) {
		return "", false
	}
	base := filepath.Base(strings.TrimSpace(filename))
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, "/\\\x00") {
		return "", false
	}
	return filepath.Join(cacheRoot, normSHA, base), true
}

func isRegularNonSymlinkPath(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func loadCachedEngineArchive(sourceURL, expectedSHA, filename, dest string, expectedSize *int64) (downloadFileResult, bool) {
	cacheRoot := resolveEngineArchiveCacheRoot()
	cachedPath, ok := safeCacheArchivePath(cacheRoot, expectedSHA, filename)
	if !ok {
		return downloadFileResult{}, false
	}
	dirInfo, dirErr := os.Lstat(filepath.Dir(cachedPath))
	if dirErr != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() || !isRegularNonSymlinkPath(cachedPath) {
		return downloadFileResult{}, false
	}
	src, err := os.Open(cachedPath)
	if err != nil {
		return downloadFileResult{}, false
	}
	if err := mkdirDisk(filepath.Dir(dest)); err != nil {
		_ = src.Close()
		return downloadFileResult{}, false
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".archive-cache-stage-*.part")
	if err != nil {
		_ = src.Close()
		return downloadFileResult{}, false
	}
	tmpPath := tmp.Name()
	hasher := sha256.New()
	written, copyErr := io.Copy(tmp, io.TeeReader(src, hasher))
	srcCloseErr := src.Close()
	closeErr := tmp.Close()
	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	wantSHA := normLower(expectedSHA)
	sizeMismatch := expectedSize != nil && *expectedSize > 0 && written != *expectedSize
	if copyErr != nil || srcCloseErr != nil || closeErr != nil || actualSHA != wantSHA || sizeMismatch {
		_ = os.Remove(tmpPath)
		if actualSHA != wantSHA || sizeMismatch {
			_ = os.Remove(cachedPath)
		}
		return downloadFileResult{}, false
	}
	if err := renamePathWithRetry(tmpPath, dest, false); err != nil {
		_ = os.Remove(tmpPath)
		return downloadFileResult{}, false
	}
	return downloadFileResult{Bytes: written, SHA256: actualSHA, FinalURL: sourceURL}, true
}

func storeCachedEngineArchive(actualSHA, filename, srcPath string) {
	cacheRoot := resolveEngineArchiveCacheRoot()
	cachedPath, ok := safeCacheArchivePath(cacheRoot, actualSHA, filename)
	if !ok || isRegularNonSymlinkPath(cachedPath) {
		return
	}
	parent := filepath.Dir(cachedPath)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return
	}
	if info, err := os.Lstat(parent); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return
	}
	defer src.Close()
	tmp, err := os.CreateTemp(parent, ".archive-cache-*.part")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	_, copyErr := io.Copy(tmp, src)
	closeErr := tmp.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, cachedPath); err != nil {
		_ = os.Remove(tmpPath)
	}
}
