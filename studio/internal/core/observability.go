package core

import (
	"cmp"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"inferyard/internal/logging"
	iyruntime "inferyard/internal/runtime"
)

const (
	streamingDialTimeout           = 10 * time.Second
	streamingTLSHandshakeTimeout   = 10 * time.Second
	streamingExpectContinueTimeout = 1 * time.Second
)

func coreLog() *slog.Logger {
	return logging.Component("studio.core")
}

// newStreamingHTTPClient builds an HTTP client with bounded dial/TLS/idle
// timeouts while leaving Client.Timeout unset so long SSE chat streams are
// governed by request context cancellation rather than a short wall-clock cap.
func newStreamingHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   streamingDialTimeout,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   streamingTLSHandshakeTimeout,
			ExpectContinueTimeout: streamingExpectContinueTimeout,
			IdleConnTimeout:       chatDefaultClientIdle,
			MaxIdleConns:          16,
			MaxIdleConnsPerHost:   4,
		},
	}
}

func attachErrorDetail(e *ApiError, rawDetail string) {
	if e == nil {
		return
	}
	if clean := sanitizeErrorDetail(rawDetail); clean != "" {
		mapPut(&e.Details, "detail", any(clean))
	}
}

func buildRunFailureError(runID, engine string, exitCode int, tailErr, execErr error, elapsed time.Duration) *ApiError {
	coreLog().Error("studio_run_failed",
		"run_id", runID,
		"engine", engine,
		"exit_code", exitCode,
		"tail_err", tailErr,
		"exec_err", execErr,
		"elapsed_ms", elapsed.Milliseconds(),
	)
	apiErr := Err("internal_error")
	var execDetail, tailDetail string
	if execErr != nil {
		execDetail = sanitizeErrorDetail(execErr.Error())
		if execDetail != "" {
			mapPut(&apiErr.Details, "exec_error", any(execDetail))
		}
	}
	if tailErr != nil {
		tailDetail = sanitizeErrorDetail(tailErr.Error())
		if tailDetail != "" {
			mapPut(&apiErr.Details, "tail_error", any(tailDetail))
		}
	}
	if primary := cmp.Or(execDetail, tailDetail); primary != "" {
		mapPut(&apiErr.Details, "detail", any(primary))
	}
	return apiErr
}

func logRunResultFailure(runID, engine string, res iyruntime.RunResult, elapsed time.Duration) {
	coreLog().Error("studio_run_failed",
		"run_id", runID,
		"engine", engine,
		"exit_code", res.ExitCode,
		"status", res.Status,
		"limitations", res.Limitations,
		"stderr", sanitizeErrorDetail(res.Stderr),
		"elapsed_ms", elapsed.Milliseconds(),
	)
}

func backupCorruptSettings(path string, raw []byte) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("settings path %s is not a regular file", path)
	}
	backupPath := path + ".corrupt"
	if bInfo, bErr := os.Lstat(backupPath); bErr == nil && bInfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("refusing symlink corrupt settings backup: %s", backupPath)
	}
	if err := writeFileAtomic(filepath.Dir(path), backupPath, raw, 0o600); err != nil {
		return "", err
	}
	return backupPath, nil
}
