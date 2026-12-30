package remotenode

import (
	"cmp"
	"errors"
	"os"
	"strings"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor"
)

var remoteAvailMemBytesFn = platforms.HostAvailableMemoryBytes

func effectiveRemoteReadyTimeout(explicit time.Duration, hasExplicit bool, modelPath string) time.Duration {
	if hasExplicit && explicit > 0 {
		return explicit
	}
	if modelBytes := remoteModelSizeBytesFn(modelPath); modelBytes > 0 {
		return supervisor.RecommendedReadyTimeout(modelBytes)
	}
	if explicit > 0 {
		return explicit
	}
	return defaultReadyTimeout
}

func isRemoteHostLowMemory() bool {
	avail, ok := remoteAvailMemBytesFn()
	return ok && avail > 0 && avail < platforms.MinAvailableMemoryBytes
}

func classifyRemoteProcessFailure(ps *os.ProcessState, waitErr error, logPath, reason string) supervisor.StartFailure {
	exitCode, exitSig := supervisor.ExtractProcessExit(ps, waitErr)
	tail := supervisor.ReadLogTail(logPath, 12)
	preloadDetail := ""
	if d, ok := strings.CutPrefix(reason, supervisor.PreloadFailureReasonPrefix); ok {
		preloadDetail = cmp.Or(strings.TrimSpace(d), "preload_failed")
	}
	return supervisor.ClassifyStartFailure(supervisor.StartFailureInput{
		ExitCode:       exitCode,
		Signal:         exitSig,
		LogTail:        tail,
		TimedOut:       reason == "timeout",
		LowMemPressure: isRemoteHostLowMemory(),
		PreloadDetail:  preloadDetail,
	})
}

func applyClassifiedRemoteExit(rec *ServiceRecord, f supervisor.StartFailure, exitCode *int, wasRunning bool) {
	if rec == nil {
		return
	}
	errCode := pick(wasRunning, "engine_exited", "engine_start_failed")
	switch f.Code {
	case supervisor.FailureOOM:
		errCode = "engine_oom"
	case supervisor.FailurePreload:
		errCode = "model_preload_failed"
	case supervisor.FailureTimeout:
		errCode = "engine_start_timeout"
	}
	markRecordExited(rec, cmp.Or(errCode, rec.Error), exitCode)
	if len(f.LogTail) > 0 {
		rec.LogTail = f.LogTail
	}
	if f.IsOOM {
		rec.ExitHint = "oom"
	}
}

func sanitizedLogTail(logPath string, maxLines int) []string {
	raw, err := readLogTail(logPath, defaultServiceLogLimitBytes)
	if err != nil || raw == "" || maxLines <= 0 {
		return nil
	}
	lines := strings.Split(raw, "\n")
	lines = lines[max(0, len(lines)-80):]
	cleaned := make([]string, 0, min(len(lines), maxLines))
	for _, line := range lines {
		if s := redaction.SanitizeText(line, 512, true); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	return cleaned[max(0, len(cleaned)-maxLines):]
}

type serviceStartupError struct {
	code, logTail, exitHint string
	exitCode                *int
}

func (e *serviceStartupError) Error() string { return e.code }

func formatJobError(err error) map[string]any {
	if s, ok := errors.AsType[*serviceStartupError](err); ok {
		out, details := jobErrMap(s.code, s.code, []string{s.code}), map[string]any{}
		if s.exitCode != nil {
			details["exit_code"] = *s.exitCode
		}
		setNonEmpty(details, "log_tail", s.logTail)
		setNonEmpty(details, "exit_hint", s.exitHint)
		if len(details) > 0 {
			out["details"] = details
		}
		return out
	}
	msg := cmp.Or(strings.TrimSpace(err.Error()), "job_failed")
	return jobErrMap(msg, msg, []string{msg})
}
