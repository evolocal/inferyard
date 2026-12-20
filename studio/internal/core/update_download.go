package core

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/transfer"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	updateProgressInterval = 250 * time.Millisecond
	updateDownloadTimeout  = 15 * time.Minute
	updateVerifyTimeout    = 30 * time.Second
)

type updateDownloadSession struct {
	seq                                     uint64
	opCtx                                   context.Context
	cancel                                  context.CancelFunc
	rel                                     UpdateRelease
	currentVer, stagingDir, partPath, final string
}

func parseSHA256Sums(content, targetName string) (string, bool) {
	scanner := bufio.NewScanner(strings.NewReader(content))
	found := ""
	for scanner.Scan() {
		line := strings.TrimSpace(strings.TrimSuffix(scanner.Text(), "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		if len(sum) != 64 {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		if strings.TrimPrefix(strings.TrimPrefix(fields[1], "*"), "./") != targetName {
			continue
		}
		if found != "" && found != sum {
			return "", false
		}
		found = sum
	}
	if scanner.Err() != nil || found == "" {
		return "", false
	}
	return found, true
}

func (m *updateManager) downloadUpdate(ctx context.Context, manual bool) (UpdateState, error) {
	return m.downloadUpdateWithSeq(ctx, manual, 0)
}

func (m *updateManager) downloadUpdateWithSeq(ctx context.Context, manual bool, expectedSeq uint64) (UpdateState, error) {
	ctx = m.defaultCtx(ctx)
	sess, earlySnap, earlyErr, ok := m.beginDownload(ctx, manual, expectedSeq)
	if !ok {
		return earlySnap, earlyErr
	}
	defer sess.cancel()

	if err := m.prepareUpdateStagingDir(&sess); err != nil {
		if errors.Is(err, context.Canceled) {
			return m.currentStateSnapshot(), context.Canceled
		}
		return m.failDownload(sess, manual, err)
	}

	proxy := m.proxy()
	expectedHex, checksumsFromFallback, err := m.fetchExpectedChecksum(sess.opCtx, sess.rel, sess.currentVer, proxy)
	if err != nil {
		return m.failDownload(sess, manual, err)
	}

	res, verifiedHex, dlErr := m.transferUpdateArtifact(sess, proxy, expectedHex, checksumsFromFallback)
	if dlErr != nil {
		return m.failDownload(sess, manual, dlErr)
	}
	return m.finishDownload(sess, res.TotalBytes, verifiedHex)
}

func (m *updateManager) currentStateSnapshot() UpdateState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cloneStateLocked()
}

func (m *updateManager) beginDownload(ctx context.Context, manual bool, expectedSeq uint64) (updateDownloadSession, UpdateState, error, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if snap, err, stop := m.checkDownloadPreconditionsLocked(expectedSeq); stop {
		return updateDownloadSession{}, snap, err, false
	}
	rel := *m.state.Release
	if snap, err, bad := m.validateReleaseURLsLocked(rel); bad {
		return updateDownloadSession{}, snap, err, false
	}
	if manual {
		m.userCancelledVersion = ""
	}
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	reuseDir := ""
	if m.stagedDir != "" && isUpdateStagingDirForVersion(m.stagingRootDir(), m.stagedDir, rel.Version) {
		reuseDir = m.stagedDir
	} else if m.stagedDir != "" {
		m.removeStagedLocked()
	}
	m.stagedArtifact, m.stagedSHA256, m.preserveStagingOnExit, m.state.FallbackPath = "", "", false, ""
	m.opSeq++
	m.checkSeq = 0
	opCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	currentVer := m.currentVersionLocked()
	m.state.State, m.state.DownloadedBytes, m.state.TotalBytes = UpdateDownloading, 0, optPositiveInt64(rel.AssetSize)
	m.state.BytesPerSecond, m.state.ErrorCode, m.state.ErrorMessage = nil, "", ""
	m.publishLocked()
	return updateDownloadSession{
		seq: m.opSeq, opCtx: opCtx, cancel: cancel, rel: rel, currentVer: currentVer, stagingDir: reuseDir,
	}, UpdateState{}, nil, true
}

func (m *updateManager) checkDownloadPreconditionsLocked(expectedSeq uint64) (UpdateState, error, bool) {
	if m.applyInFlight {
		return m.cloneStateLocked(), newUpdateErr("update_busy", "core.update.err.busy"), true
	}
	if expectedSeq != 0 && (m.state.Seq != expectedSeq || m.state.State != UpdateAvailable) {
		return m.cloneStateLocked(), nil, true
	}
	if m.state.State == UpdateReadyToApply && m.stagedArtifact != "" {
		if st, err := os.Stat(m.stagedArtifact); err == nil && st.Mode().IsRegular() {
			return m.cloneStateLocked(), nil, true
		}
	}
	switch m.state.State {
	case UpdateChecking, UpdateDownloading, UpdateVerifying, UpdateApplying:
		return m.cloneStateLocked(), newUpdateErr("update_busy", "core.update.err.busy"), true
	}
	if m.state.Release == nil {
		return m.cloneStateLocked(), newUpdateErr("update_not_available", "core.update.err.not_available"), true
	}
	return UpdateState{}, nil, false
}

func (m *updateManager) validateReleaseURLsLocked(rel UpdateRelease) (UpdateState, error, bool) {
	if rel.AssetName == "" || !m.validateURL(rel.AssetURL) {
		snap, err := m.setErrorLocked("update_asset_missing", l10n.TR("core.update.err.asset_missing"))
		return snap, err, true
	}
	if !m.validateURL(rel.ChecksumsURL) {
		snap, err := m.setErrorLocked("update_checksums_missing", l10n.TR("core.update.err.checksums_missing"))
		return snap, err, true
	}
	return UpdateState{}, nil, false
}

func cleanUpdateVersionSlug(ver string) string {
	cleanVer := strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, strings.TrimSpace(ver))
	if cleanVer == "" {
		return "unknown"
	}
	return cleanVer
}

func updateStagingDirPath(baseDir, ver string, seq uint64) string {
	return filepath.Join(baseDir, fmt.Sprintf("update-v%s-%d", cleanUpdateVersionSlug(ver), seq))
}

func isUpdateStagingDirForVersion(baseDir, dir, ver string) bool {
	if filepath.Clean(filepath.Dir(dir)) != filepath.Clean(baseDir) {
		return false
	}
	prefix := "update-v" + cleanUpdateVersionSlug(ver) + "-"
	base := filepath.Base(dir)
	if !strings.HasPrefix(base, prefix) {
		return false
	}
	_, err := strconv.ParseUint(strings.TrimPrefix(base, prefix), 10, 64)
	return err == nil
}

func (m *updateManager) prepareUpdateStagingDir(sess *updateDownloadSession) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess.seq != m.opSeq {
		return context.Canceled
	}
	baseDir, err := m.stagingBaseDir()
	if err != nil {
		return newUpdateErr("update_staging_failed", "core.update.err.staging_dir_failed", err)
	}
	stagingDir := sess.stagingDir
	if stagingDir == "" {
		stagingDir = updateStagingDirPath(baseDir, sess.rel.Version, sess.seq)
	}
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return newUpdateErr("update_staging_failed", "core.update.err.staging_dir_failed", err)
	}
	sess.stagingDir = stagingDir
	sess.partPath = filepath.Join(stagingDir, sess.rel.AssetName+".part")
	sess.final = filepath.Join(stagingDir, sess.rel.AssetName)
	_ = os.Remove(sess.final)
	m.stagedDir = stagingDir
	return nil
}

func (m *updateManager) validateDownloadURL(raw string) error {
	if !m.validateURL(raw) {
		return fmt.Errorf("untrusted update url: %s", raw)
	}
	return nil
}

func (m *updateManager) fallbackChecksumsURL(rel UpdateRelease) string {
	primary := strings.TrimSpace(rel.ChecksumsURL)
	fallback := strings.TrimSpace(rel.FallbackChecksumsURL)
	if fallback == "" || fallback == primary || !m.validateURL(fallback) {
		return ""
	}
	return fallback
}

func (m *updateManager) fallbackAssetURL(rel UpdateRelease) string {
	primary := strings.TrimSpace(rel.AssetURL)
	fallback := strings.TrimSpace(rel.FallbackAssetURL)
	if fallback == "" || fallback == primary || !m.validateURL(fallback) {
		return ""
	}
	return fallback
}

func (m *updateManager) fetchExpectedChecksum(ctx context.Context, rel UpdateRelease, currentVer, proxy string) (string, bool, error) {
	client, err := m.httpClient(proxy, updateVerifyTimeout)
	if err != nil {
		return "", false, err
	}
	primaryCtx, primaryCancel := context.WithTimeout(ctx, updateVerifyTimeout)
	expectedHex, err := m.fetchExpectedChecksumFromURL(primaryCtx, client, rel.ChecksumsURL, rel.AssetName, currentVer)
	primaryCancel()
	if err == nil {
		return expectedHex, false, nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return "", false, context.Canceled
	}
	fallbackURL := m.fallbackChecksumsURL(rel)
	if fallbackURL == "" {
		return "", false, err
	}
	log.Printf("update: primary SHA256SUMS fetch failed (%v); falling back to %s", err, fallbackURL)
	fbCtx, fbCancel := context.WithTimeout(ctx, updateVerifyTimeout)
	fbHex, fbErr := m.fetchExpectedChecksumFromURL(fbCtx, client, fallbackURL, rel.AssetName, currentVer)
	fbCancel()
	if fbErr != nil {
		if errors.Is(fbErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return "", false, context.Canceled
		}
		return "", false, fbErr
	}
	return fbHex, true, nil
}

func (m *updateManager) fetchExpectedChecksumFromURL(ctx context.Context, client *http.Client, checksumsURL, assetName, currentVer string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return "", newUpdateErr("update_verify_failed", "core.update.err.verify_request_failed", err)
	}
	req.Header.Set("User-Agent", "InferYard-Studio/"+strings.TrimPrefix(currentVer, "v"))
	resp, err := m.wrapUpdateRedirectClient(client).Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return "", context.Canceled
		}
		if errors.Is(err, transfer.ErrInvalidURL) {
			return "", newUpdateErr("update_invalid_url", "core.update.err.invalid_url", err)
		}
		return "", newUpdateErr("update_verify_failed", "core.update.err.verify_download_failed", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", &updateCheckError{code: "update_verify_failed", message: l10n.TRf("core.update.err.verify_http_status", "status", strconv.Itoa(resp.StatusCode))}
	}
	const maxUpdateChecksumsBytes = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxUpdateChecksumsBytes+1))
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return "", context.Canceled
		}
		return "", newUpdateErr("update_verify_failed", "core.update.err.verify_read_failed", err)
	}
	if int64(len(raw)) > maxUpdateChecksumsBytes {
		return "", newUpdateErr("update_verify_failed", "core.update.err.verify_read_failed", fmt.Errorf("SHA256SUMS exceeds %d bytes", maxUpdateChecksumsBytes))
	}
	expectedHex, ok := parseSHA256Sums(string(raw), assetName)
	if !ok {
		return "", newUpdateErr("update_checksum_missing", "core.update.err.checksum_missing")
	}
	return expectedHex, nil
}

func (m *updateManager) wrapUpdateRedirectClient(base *http.Client) *http.Client {
	copied := *base
	prev := copied.CheckRedirect
	copied.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if prev != nil {
			if err := prev(req, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if err := m.validateDownloadURL(req.URL.String()); err != nil {
			return fmt.Errorf("%w: %w", transfer.ErrInvalidURL, err)
		}
		return nil
	}
	return &copied
}

func (m *updateManager) downloadArtifactFromURL(sess updateDownloadSession, client *http.Client, headers http.Header, targetURL, wantSHA string) (transfer.DownloadResult, error) {
	var emitMu sync.Mutex
	var lastEmit time.Time
	onProgress := func(p transfer.Progress) {
		emitMu.Lock()
		nowTime := time.Now()
		isDone := p.Total > 0 && p.Downloaded >= p.Total
		if !isDone && !lastEmit.IsZero() && nowTime.Sub(lastEmit) < updateProgressInterval {
			emitMu.Unlock()
			return
		}
		lastEmit = nowTime
		emitMu.Unlock()
		m.publishDownloadProgress(sess.seq, sess.rel.AssetSize, p)
	}
	return transfer.Download(sess.opCtx, transfer.DownloadRequest{
		URL:            targetURL,
		DestPath:       sess.final,
		PartPath:       sess.partPath,
		ExpectedSHA256: wantSHA,
		Resume:         true,
		Client:         client,
		Headers:        headers,
		ValidateURL:    m.validateDownloadURL,
		OnProgress:     onProgress,
	})
}

func (m *updateManager) refreshFallbackChecksum(sess updateDownloadSession, proxy, currentHex, reason string, checksumsFromFallback *bool) (string, bool, error) {
	if *checksumsFromFallback {
		return currentHex, false, nil
	}
	fbChecksumsURL := m.fallbackChecksumsURL(sess.rel)
	if fbChecksumsURL == "" {
		return currentHex, false, nil
	}
	verifyClient, verifyErr := m.httpClient(proxy, updateVerifyTimeout)
	if verifyErr != nil {
		return currentHex, false, nil
	}
	log.Printf("update: %s; re-fetching SHA256SUMS from fallback %s", reason, fbChecksumsURL)
	fbCtx, fbCancel := context.WithTimeout(sess.opCtx, updateVerifyTimeout)
	refreshedHex, refreshErr := m.fetchExpectedChecksumFromURL(fbCtx, verifyClient, fbChecksumsURL, sess.rel.AssetName, sess.currentVer)
	fbCancel()
	if refreshErr != nil {
		if errors.Is(refreshErr, context.Canceled) || errors.Is(sess.opCtx.Err(), context.Canceled) {
			return currentHex, false, context.Canceled
		}
		log.Printf("update: fallback SHA256SUMS refresh failed (%v); keeping existing checksum", refreshErr)
		return currentHex, false, nil
	}
	*checksumsFromFallback = true
	return refreshedHex, refreshedHex != currentHex, nil
}

func (m *updateManager) transferUpdateArtifact(sess updateDownloadSession, proxy, expectedHex string, checksumsFromFallback bool) (transfer.DownloadResult, string, error) {
	client, err := m.httpClient(proxy, updateDownloadTimeout)
	if err != nil {
		return transfer.DownloadResult{}, expectedHex, err
	}
	headers := make(http.Header)
	headers.Set("User-Agent", "InferYard-Studio/"+strings.TrimPrefix(sess.currentVer, "v"))

	res, err := m.downloadArtifactFromURL(sess, client, headers, sess.rel.AssetURL, expectedHex)
	if err == nil {
		return res, expectedHex, nil
	}
	mappedErr := mapTransferError(sess.opCtx, err)
	if errors.Is(mappedErr, context.Canceled) || sess.opCtx.Err() != nil {
		return transfer.DownloadResult{}, expectedHex, context.Canceled
	}
	var fioErr *transfer.FileIOError
	if errors.As(err, &fioErr) {
		return transfer.DownloadResult{}, expectedHex, mappedErr
	}
	fallbackURL := m.fallbackAssetURL(sess.rel)
	if fallbackURL == "" {
		return transfer.DownloadResult{}, expectedHex, mappedErr
	}

	_ = os.Remove(sess.partPath)
	_ = os.Remove(sess.partPath + ".meta")

	if errors.Is(err, transfer.ErrChecksumMismatch) {
		refreshedHex, _, cancelErr := m.refreshFallbackChecksum(sess, proxy, expectedHex, "primary asset checksum mismatch", &checksumsFromFallback)
		if cancelErr != nil {
			return transfer.DownloadResult{}, expectedHex, context.Canceled
		}
		expectedHex = refreshedHex
	}

	log.Printf("update: primary asset download failed (%v); falling back to %s", err, fallbackURL)
	fbRes, fbErr := m.downloadArtifactFromURL(sess, client, headers, fallbackURL, expectedHex)
	if fbErr == nil {
		return fbRes, expectedHex, nil
	}
	if errors.Is(fbErr, transfer.ErrChecksumMismatch) && sess.opCtx.Err() == nil && !checksumsFromFallback {
		refreshedHex, changed, cancelErr := m.refreshFallbackChecksum(sess, proxy, expectedHex, "fallback asset checksum mismatch", &checksumsFromFallback)
		if cancelErr != nil {
			return transfer.DownloadResult{}, expectedHex, context.Canceled
		}
		if changed {
			_ = os.Remove(sess.partPath)
			_ = os.Remove(sess.partPath + ".meta")
			expectedHex = refreshedHex
			log.Printf("update: fallback SHA256SUMS differed from primary; retrying fallback %s", fallbackURL)
			fbRes, fbErr = m.downloadArtifactFromURL(sess, client, headers, fallbackURL, expectedHex)
			if fbErr == nil {
				return fbRes, expectedHex, nil
			}
		}
	}
	return transfer.DownloadResult{}, expectedHex, mapTransferError(sess.opCtx, fbErr)
}

func (m *updateManager) publishDownloadProgress(seq uint64, fallbackSize int64, p transfer.Progress) {
	total := optPositiveInt64(cmp.Or(p.Total, fallbackSize))
	var rate *float64
	if p.BytesPerSecond > 0 {
		rate = ptr(p.BytesPerSecond)
	}
	m.mu.Lock()
	if seq == m.opSeq {
		m.state.DownloadedBytes, m.state.BytesPerSecond = p.Downloaded, rate
		if total != nil {
			m.state.TotalBytes = total
		}
		m.publishLocked()
	}
	m.mu.Unlock()
}

func mapTransferError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return context.Canceled
	}
	if errors.Is(err, transfer.ErrChecksumMismatch) {
		return newUpdateErr("update_checksum_mismatch", "core.update.err.download_checksum_mismatch", err)
	}
	if errors.Is(err, transfer.ErrInvalidURL) {
		return newUpdateErr("update_invalid_url", "core.update.err.invalid_url", err)
	}
	var httpErr *transfer.HTTPStatusError
	if errors.As(err, &httpErr) {
		return &updateCheckError{
			code:    "update_download_failed",
			message: l10n.TRf("core.update.err.download_http_status", "status", strconv.Itoa(httpErr.StatusCode)),
			cause:   err,
		}
	}
	var fioErr *transfer.FileIOError
	if errors.As(err, &fioErr) {
		return newUpdateErr("update_staging_failed", updateFileIOErrorKey(fioErr.Op), err)
	}
	return newUpdateErr("update_download_failed", "core.update.err.download_interrupted", err)
}

func updateFileIOErrorKey(op string) string {
	switch op {
	case "open", "mkdir", "stat", "truncate":
		return "core.update.err.temp_file_open_failed"
	case "write":
		return "core.update.err.temp_file_write_failed"
	case "sync", "close":
		return "core.update.err.temp_file_sync_failed"
	case "rename":
		return "core.update.err.staging_finalize_failed"
	default:
		return "core.update.err.staging_dir_failed"
	}
}

func (m *updateManager) finishDownload(sess updateDownloadSession, downloaded int64, expectedHex string) (UpdateState, error) {
	var workloads UpdateActiveWorkloads
	if m.service != nil {
		workloads = m.service.ActiveUpdateWorkloads()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess.seq != m.opSeq {
		if sess.stagingDir != "" && sess.stagingDir != m.stagedDir {
			_ = os.RemoveAll(sess.stagingDir)
		}
		return m.cloneStateLocked(), context.Canceled
	}
	m.cancel, m.stagedArtifact, m.stagedSHA256 = nil, sess.final, expectedHex
	m.state.State, m.state.DownloadedBytes, m.state.TotalBytes = UpdateReadyToApply, downloaded, ptr(downloaded)
	m.state.BytesPerSecond, m.state.ErrorCode, m.state.ErrorMessage, m.state.Workloads = nil, "", "", workloads
	m.publishLocked()
	return m.cloneStateLocked(), nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (m *updateManager) resetToAvailableOrIdleLocked(recordCancel bool) {
	m.state.DownloadedBytes, m.state.BytesPerSecond, m.state.ErrorCode, m.state.ErrorMessage = 0, nil, "", ""
	if m.state.Release != nil {
		if recordCancel {
			m.userCancelledVersion = m.state.Release.Version
		}
		m.state.State, m.state.TotalBytes = UpdateAvailable, optPositiveInt64(m.state.Release.AssetSize)
		return
	}
	m.state.State, m.state.TotalBytes = UpdateIdle, nil
}

func shouldPreserveUpdatePart(sess updateDownloadSession, err error) bool {
	if sess.stagingDir == "" || sess.partPath == "" || sess.opCtx.Err() != nil || errors.Is(err, context.Canceled) {
		return false
	}
	var ce *updateCheckError
	if !errors.As(err, &ce) || ce.code != "update_download_failed" {
		return false
	}
	st, statErr := os.Stat(sess.partPath)
	return statErr == nil && st.Mode().IsRegular() && st.Size() > 0
}

func (m *updateManager) failDownload(sess updateDownloadSession, manual bool, err error) (UpdateState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess.seq != m.opSeq {
		if sess.stagingDir != "" && sess.stagingDir != m.stagedDir {
			_ = os.RemoveAll(sess.stagingDir)
		}
		return m.cloneStateLocked(), err
	}
	keepPartial := shouldPreserveUpdatePart(sess, err)
	if !keepPartial && sess.stagingDir != "" {
		_ = os.RemoveAll(sess.stagingDir)
	}
	m.cancel = nil
	if keepPartial {
		m.stagedDir, m.stagedArtifact, m.stagedSHA256 = sess.stagingDir, "", ""
	} else {
		m.removeStagedLocked()
	}
	if !manual || errors.Is(err, context.Canceled) || sess.opCtx.Err() != nil {
		m.resetToAvailableOrIdleLocked(false)
		m.publishLocked()
		return m.cloneStateLocked(), err
	}
	var ce *updateCheckError
	code, msg := "update_download_failed", l10n.TR("core.update.err.download_failed")
	if errors.As(err, &ce) {
		code, msg = ce.code, ce.message
	}
	m.state.DownloadedBytes, m.state.BytesPerSecond = 0, nil
	snap, _ := m.setErrorLocked(code, msg)
	return snap, err
}

func (m *updateManager) cancelUpdate() UpdateState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.State == UpdateApplying || m.applyInFlight {
		return m.cloneStateLocked()
	}
	m.opSeq++
	m.checkSeq = 0
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.removeStagedLocked()
	m.resetToAvailableOrIdleLocked(true)
	m.publishLocked()
	return m.cloneStateLocked()
}
