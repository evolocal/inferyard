package tuning

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/localnode"
	"inferyard/internal/redaction"
)

type localNodeProbeHandle struct {
	sess          *localnode.CLISession
	serviceID     string
	logDir        string
	logPath       string
	pid           int
	startTicks    int64
	immediateExit *localnode.ServiceRecord
}

func startLocalNodeProbe(ctx context.Context, spec cliServerProbeSpec) (*localNodeProbeHandle, error) {
	sess, err := localnode.OpenCLISession(ctx, localnode.CLISessionOptions{})
	if err != nil {
		return nil, fmt.Errorf("open localnode session for %s server: %w", spec.EngineLabel, err)
	}
	logDir, err := os.MkdirTemp("", "inferyard-tune-log-*")
	if err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("create %s server log dir: %w", spec.EngineLabel, err)
	}
	logPath := filepath.Join(logDir, "server.log")
	fam := ""
	if drv, ok := engine.Lookup(spec.EngineLabel); ok {
		fam = drv.ID()
	}
	serviceID := "cli-tune-" + randomTuneProbeHex()
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", spec.Port)
	rec, err := sess.Client().StartService(ctx, localnode.StartServiceParams{
		ServiceID:            serviceID,
		Family:               fam,
		Engine:               spec.EngineLabel,
		Cmd:                  spec.Executable,
		Args:                 spec.LaunchArgs,
		WorkingDirectory:     spec.WorkingDir,
		Env:                  spec.Env,
		ReplaceEnv:           len(spec.Env) > 0,
		InitialState:         localnode.ServiceStateStarting,
		SkipReadinessMonitor: true,
		Retention:            localnode.RetentionStopWithOwner,
		AcquireLease:         true,
		Endpoint:             baseURL,
		Model:                spec.ServedModel,
		ContextSize:          int64(spec.ContextSize),
		Port:                 spec.Port,
		LogFile:              logPath,
		Origin:               "benchmark",
	})
	if err != nil {
		_ = sess.Close()
		_ = os.RemoveAll(logDir)
		return nil, fmt.Errorf("start %s server: %w", spec.EngineLabel, err)
	}
	h := &localNodeProbeHandle{
		sess:       sess,
		serviceID:  serviceID,
		logDir:     logDir,
		logPath:    logPath,
		pid:        int(rec.PID),
		startTicks: rec.StartTicks,
	}
	if rec.State == localnode.ServiceStateExited || rec.State == localnode.ServiceStateStopped {
		cp := rec
		h.immediateExit = &cp
	}
	return h, nil
}

func (h *localNodeProbeHandle) PID() int {
	if h == nil {
		return 0
	}
	return h.pid
}

func (h *localNodeProbeHandle) Close() {
	if h == nil {
		return
	}
	if h.sess != nil {
		_, _ = h.sess.StopService(context.Background(), h.serviceID)
		_ = h.sess.Close()
		h.sess = nil
	}
	if h.logDir != "" {
		_ = os.RemoveAll(h.logDir)
		h.logDir = ""
	}
}

func (h *localNodeProbeHandle) WaitReady(ctx context.Context, client *http.Client, baseURL string, readyPaths []string, timeout time.Duration, engineLabel string) error {
	if len(readyPaths) == 0 {
		readyPaths = []string{"/health", "/v1/models"}
	}
	if h.immediateExit != nil {
		return h.formatExitErr(*h.immediateExit, engineLabel)
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	checkOnce := func() bool {
		for _, path := range readyPaths {
			reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+path, nil)
			if err != nil {
				cancel()
				continue
			}
			resp, err := client.Do(httpReq)
			if err != nil {
				cancel()
				continue
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			cancel()
			if resp.StatusCode == http.StatusOK {
				return true
			}
		}
		return false
	}

	markReady := func() {
		if h.sess != nil && h.pid > 0 && h.startTicks > 0 {
			_, _ = h.sess.Client().MarkServiceReady(ctx, h.serviceID, int64(h.pid), h.startTicks)
		}
	}

	if checkOnce() {
		markReady()
		return nil
	}
	backoff := [...]time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond, 50 * time.Millisecond, 75 * time.Millisecond}
	pollTimer := time.NewTimer(backoff[0])
	defer pollTimer.Stop()
	for attempt := 0; ; {
		if rec, found, err := h.sess.GetService(ctx, h.serviceID); err == nil {
			if !found {
				return h.formatExitErr(localnode.ServiceRecord{}, engineLabel)
			}
			if rec.State == localnode.ServiceStateExited || rec.State == localnode.ServiceStateStopped {
				return h.formatExitErr(rec, engineLabel)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("%s server did not become ready within %s", engineLabel, timeout)
		case <-pollTimer.C:
			if checkOnce() {
				markReady()
				return nil
			}
			attempt++
			if !pollTimer.Stop() {
				select {
				case <-pollTimer.C:
				default:
				}
			}
			pollTimer.Reset(backoff[min(attempt, len(backoff)-1)])
		}
	}
}

func (h *localNodeProbeHandle) formatExitErr(rec localnode.ServiceRecord, engineLabel string) error {
	detail := "exited"
	if rec.ExitCode != nil {
		detail = fmt.Sprintf("exit status %d", *rec.ExitCode)
	}
	if reason := strings.TrimSpace(rec.ExitReason); reason != "" {
		detail = detail + " (" + reason + ")"
	}
	excerpt := readRedactedProbeLogTail(h.logPath, 400)
	if excerpt != "" {
		return fmt.Errorf("%s exited before ready (%s): %s", engineLabel, detail, excerpt)
	}
	return fmt.Errorf("%s exited before ready: %s", engineLabel, detail)
}

func readRedactedProbeLogTail(logPath string, maxChars int) string {
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Size() <= 0 {
		return ""
	}
	const maxRead = 64 * 1024
	if info.Size() > maxRead {
		_, _ = f.Seek(info.Size()-maxRead, io.SeekStart)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxRead))
	if err != nil {
		return ""
	}
	excerpt := redaction.RedactSensitiveText(strings.TrimSpace(string(raw)))
	if maxChars > 0 && len(excerpt) > maxChars {
		excerpt = excerpt[len(excerpt)-maxChars:]
	}
	return excerpt
}

func randomTuneProbeHex() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
