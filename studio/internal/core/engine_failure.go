package core

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/supervisor"
	"inferyard/studio/internal/l10n"
)

func detectServiceExitHintFromInput(exitCode *int, signal string, lines []string, timedOut, lowMemPressure bool) string {
	code := 0
	if exitCode != nil {
		code = *exitCode
	}
	f := supervisor.ClassifyStartFailure(supervisor.StartFailureInput{
		ExitCode:       code,
		Signal:         signal,
		LogTail:        lines,
		TimedOut:       timedOut,
		LowMemPressure: lowMemPressure,
	})
	if f.IsOOM {
		return ExitHintOOM
	}
	joined := strings.ToLower(strings.Join(lines, "\n"))
	switch {
	case containsAnySub(joined, "out of memory", "outofmemory", "sigkill", "cudamalloc", "cudaerrormemoryallocation", "failed to allocate", "can't allocate", "cannot allocate", "insufficient memory", "vk_error_out_of_device_memory") ||
		containsASCIIWord(joined, "oom") ||
		slices.ContainsFunc(lines, func(line string) bool {
			l := strings.ToLower(line)
			return strings.Contains(l, "metal") && ((strings.Contains(l, "failed") && containsAnySub(l, "buffer", "alloc", "memory")) || (strings.Contains(l, "attempting to allocate") && strings.Contains(l, "maximum allowed")))
		}):
		return ExitHintOOM
	case containsAnySub(joined, "address already in use", "only one usage of each socket address") || containsASCIIWord(joined, "eaddrinuse") || containsASCIIWord(joined, "wsaeaddrinuse"):
		return ExitHintPortInUse
	}
	return ""
}

func populateExitNoticeDiagnostics(n *ServiceExitNotice) {
	if n == nil {
		return
	}
	var clean []string
	if strings.TrimSpace(n.LogPath) != "" {
		if rawTail, err := readLogTailWindow(n.LogPath); err == nil && strings.TrimSpace(rawTail) != "" {
			clean = extractCleanTailLines(rawTail, exitNoticeLogTailLines)
			if len(clean) > 0 {
				n.LogTail = summarizeLogTailLines(rawTail, exitNoticeLogTailLines)
			}
		}
	}
	n.Hint = cmp.Or(n.Hint, detectServiceExitHintFromInput(n.ExitCode, "", clean, false, false))
}

func measureLocalModelPathBytes(modelPath string) int64 {
	raw := strings.TrimSpace(modelPath)
	if raw == "" {
		return 0
	}
	info, err := os.Stat(raw)
	if err != nil {
		return 0
	}
	if info.Mode().IsRegular() {
		return info.Size()
	}
	if !info.IsDir() {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(raw, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if fi, sErr := d.Info(); sErr == nil && fi.Mode().IsRegular() {
			total += fi.Size()
		}
		return nil
	})
	return total
}

func (s *Service) effectiveEngineReadyTimeout(e *engineEntry) time.Duration {
	if s != nil && s.engineTimeout > 0 {
		return s.engineTimeout
	}
	var modelBytes int64
	if e != nil {
		modelBytes = measureLocalModelPathBytes(e.state.Model)
		if modelBytes <= 0 && s != nil {
			if m, ok := modelAssetFromRegistry(s.registry(), cmp.Or(e.state.ModelName, e.state.Model)); ok {
				modelBytes = int64Val(m.EffectiveMemoryBytes())
			}
		}
	}
	return supervisor.RecommendedReadyTimeout(modelBytes)
}

func isHostLowAvailableMemory() bool {
	avail, ok := sampleHostAvailableMemoryBytesFunc()
	return ok && avail > 0 && avail < platforms.MinAvailableMemoryBytes
}

func extractWaitProcessExit(cmd *exec.Cmd, waitErr error) (int, string, *int) {
	var ps *os.ProcessState
	if cmd != nil && cmd.ProcessState != nil {
		ps = cmd.ProcessState
	} else if ee := (*exec.ExitError)(nil); errors.As(waitErr, &ee) && ee != nil {
		ps = ee.ProcessState
	}
	code, sig := supervisor.ExtractProcessExit(ps, waitErr)
	var codePtr *int
	if ps != nil {
		c := code
		if c < 0 && strings.EqualFold(sig, "killed") {
			c = 137
		}
		codePtr = &c
	}
	return code, sig, codePtr
}

func classifyEngineMonitorFailure(exitCode int, signal, logPath, preloadDetail string, timedOut, wasHealthy bool) *ApiError {
	tail := supervisor.ReadLogTail(logPath, exitNoticeLogTailLines)
	lowMem := isHostLowAvailableMemory()
	f := supervisor.ClassifyStartFailure(supervisor.StartFailureInput{
		ExitCode:       exitCode,
		Signal:         signal,
		LogTail:        tail,
		TimedOut:       timedOut,
		LowMemPressure: lowMem,
		PreloadDetail:  preloadDetail,
	})
	return buildClassifiedEngineAPIError(f, exitCode, signal, tail, lowMem, wasHealthy)
}

func buildClassifiedEngineAPIError(f supervisor.StartFailure, exitCode int, signal string, tail []string, lowMem, wasHealthy bool) *ApiError {
	details := map[string]any{}
	if len(f.LogTail) > 0 {
		details["log_tail"] = strings.Join(f.LogTail, "\n")
	} else if len(tail) > 0 {
		details["log_tail"] = strings.Join(tail, "\n")
	}
	if exitCode != 0 {
		details["exit_code"] = exitCode
	}
	if strings.TrimSpace(signal) != "" {
		details["signal"] = strings.TrimSpace(signal)
	}
	if detail := sanitizeErrorDetail(f.Detail); detail != "" {
		details["failure_detail"] = detail
	}

	var apiErr *ApiError
	switch f.Code {
	case supervisor.FailurePreload:
		d := cmp.Or(sanitizeErrorDetail(f.Detail), "model preload failed")
		details["preload_failures"] = d
		if f.IsOOM {
			details["exit_hint"] = ExitHintOOM
		}
		apiErr = &ApiError{
			Code:    "model_preload_failed",
			Message: l10n.TRf("core.engine.err.model_preload_failed", "detail", d),
			Details: details,
		}
	case supervisor.FailureOOM:
		details["exit_hint"] = ExitHintOOM
		apiErr = &ApiError{
			Code:    "engine_oom",
			Message: l10n.TR("core.engine.err.oom"),
			Details: details,
		}
	case supervisor.FailureTimeout:
		msg := l10n.TR("core.engine.err.start_timeout")
		if f.IsOOM || lowMem {
			details["exit_hint"] = ExitHintOOM
			details["low_memory_pressure"] = true
			msg = l10n.TR("core.engine.err.start_timeout_low_memory")
		}
		apiErr = &ApiError{
			Code:    "engine_start_timeout",
			Message: msg,
			Details: details,
		}
	default:
		hint := detectServiceExitHintFromInput(nil, signal, tail, false, lowMem)
		if hint == ExitHintOOM {
			details["exit_hint"] = ExitHintOOM
			apiErr = &ApiError{
				Code:    "engine_oom",
				Message: l10n.TR("core.engine.err.oom"),
				Details: details,
			}
		} else if hint == ExitHintPortInUse {
			details["exit_hint"] = ExitHintPortInUse
			apiErr = &ApiError{
				Code:    "engine_port_in_use",
				Message: l10n.TR("core.engine.err.port_in_use"),
				Details: details,
			}
		} else {
			if hint != "" {
				details["exit_hint"] = hint
			}
			code := pickStr(wasHealthy, "engine_exited", "engine_exited")
			apiErr = &ApiError{
				Code:    code,
				Message: l10n.TR("core.engine.err.exited"),
				Details: details,
			}
		}
	}
	if len(apiErr.Details) == 0 {
		apiErr.Details = nil
	}
	return apiErr
}
