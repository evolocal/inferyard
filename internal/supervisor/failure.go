package supervisor

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"inferyard/internal/redaction"
)

type FailureCode string

const (
	FailureOOM         FailureCode = "engine_oom"
	FailurePreload     FailureCode = "model_preload_failed"
	FailureTimeout     FailureCode = "startup_timeout"
	FailureCancelled   FailureCode = "cancelled"
	FailureStartFailed FailureCode = "engine_start_failed"

	gibBytes          int64 = 1 << 30
	maxLogTailRead    int64 = 64 * 1024
	maxFailureLineLen       = 300
)

var (
	oomWordRE     = regexp.MustCompile(`\boom\b`)
	oomSubstrings = []string{
		"out of memory",
		"out-of-memory",
		"cudamalloc",
		"cuda_error_out_of_memory",
		"cuda out of memory",
		"failed to allocate",
		"no available memory for the cache blocks",
		"std::bad_alloc",
		"bad_alloc",
		"sigkill",
		"insufficient memory",
		"oom-killer",
		"kiogpucommandbuffererroroutofmemory",
	}
	metalOOMTokens = []string{
		"buffer",
		"alloc",
		"memory",
		"working set",
		"workingset",
		"maxrecommendedworkingsize",
		"insufficient",
		"kiogpucommandbuffer",
	}
)

type StartFailureInput struct {
	ExitCode       int
	Signal         string
	LogTail        []string
	TimedOut       bool
	LowMemPressure bool
	PreloadDetail  string
	Cancelled      bool
}

type StartFailure struct {
	Code    FailureCode `json:"code"`
	Detail  string      `json:"detail,omitempty"`
	LogTail []string    `json:"log_tail,omitempty"`
	IsOOM   bool        `json:"is_oom,omitempty"`
}

func (f StartFailure) Error() string {
	code := cmp.Or(string(f.Code), string(FailureStartFailed))
	detail := strings.TrimSpace(f.Detail)
	if detail == "" {
		return code
	}
	return code + ": " + detail
}

func ClassifyStartFailure(in StartFailureInput) StartFailure {
	tail := sanitizeLogTail(in.LogTail)
	lastLine := ""
	if len(tail) > 0 {
		lastLine = tail[len(tail)-1]
	}

	if in.Cancelled {
		return StartFailure{Code: FailureCancelled, Detail: "cancelled", LogTail: tail}
	}

	if preload := redaction.SanitizeText(strings.TrimSpace(in.PreloadDetail), maxFailureLineLen, true); preload != "" {
		isOOM := matchesOOMText(preload) || findOOMLine(tail) != "" || in.LowMemPressure
		return StartFailure{Code: FailurePreload, Detail: preload, LogTail: tail, IsOOM: isOOM}
	}

	if oomLine := findOOMLine(tail); oomLine != "" {
		return StartFailure{Code: FailureOOM, Detail: oomLine, LogTail: tail, IsOOM: true}
	}

	if isKilledExit(in.ExitCode, in.Signal) {
		detail := "process killed by SIGKILL (likely kernel OOM killer)"
		if lastLine != "" {
			detail += "; last log: " + lastLine
		}
		return StartFailure{Code: FailureOOM, Detail: detail, LogTail: tail, IsOOM: true}
	}

	if in.TimedOut {
		if in.LowMemPressure {
			detail := "startup timed out under low available memory pressure"
			if lastLine != "" {
				detail += "; last log: " + lastLine
			}
			return StartFailure{Code: FailureTimeout, Detail: detail, LogTail: tail, IsOOM: true}
		}
		detail := "engine did not become ready before startup timeout"
		if lastLine != "" {
			detail += "; last log: " + lastLine
		}
		return StartFailure{Code: FailureTimeout, Detail: detail, LogTail: tail}
	}

	detail := buildGenericStartDetail(in.ExitCode, in.Signal, lastLine)
	return StartFailure{Code: FailureStartFailed, Detail: detail, LogTail: tail}
}

func RecommendedReadyTimeout(modelBytes int64) time.Duration {
	switch {
	case modelBytes <= 0:
		return 180 * time.Second
	case modelBytes <= 8*gibBytes:
		return 120 * time.Second
	case modelBytes <= 24*gibBytes:
		return 240 * time.Second
	default:
		return 360 * time.Second
	}
}

func ReadLogTail(path string, maxLines int) []string {
	trimmedPath := strings.TrimSpace(path)
	if trimmedPath == "" || maxLines <= 0 {
		return nil
	}
	f, err := os.Open(trimmedPath)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return nil
	}
	size := info.Size()
	readSize := min(size, maxLogTailRead)
	if size > readSize {
		if _, err := f.Seek(size-readSize, io.SeekStart); err != nil {
			return nil
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, readSize))
	if err != nil || len(raw) == 0 {
		return nil
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	rawLines := strings.Split(text, "\n")
	if size > readSize && len(rawLines) > 1 {
		rawLines = rawLines[1:]
	}
	var nonEmpty []string
	for _, line := range rawLines {
		cleaned := redaction.SanitizeText(strings.TrimSpace(line), maxFailureLineLen, true)
		if cleaned != "" {
			nonEmpty = append(nonEmpty, cleaned)
		}
	}
	if len(nonEmpty) > maxLines {
		nonEmpty = nonEmpty[len(nonEmpty)-maxLines:]
	}
	return nonEmpty
}

func ExtractFailureCode(reason string) FailureCode {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		return ""
	}
	prefix := trimmed
	if head, _, ok := strings.Cut(trimmed, ":"); ok {
		prefix = strings.TrimSpace(head)
	}
	switch FailureCode(prefix) {
	case FailureOOM, FailurePreload, FailureTimeout, FailureCancelled, FailureStartFailed:
		return FailureCode(prefix)
	default:
		return ""
	}
}

func IsStartupFailureCode(code FailureCode) bool {
	switch code {
	case FailureOOM, FailurePreload, FailureTimeout, FailureStartFailed:
		return true
	default:
		return false
	}
}

func IsStartupFailureReason(reason string) bool {
	return IsStartupFailureCode(ExtractFailureCode(reason))
}

func IsOOMOrPreloadReason(reason string) bool {
	code := ExtractFailureCode(reason)
	return code == FailureOOM || code == FailurePreload
}

func sanitizeLogTail(lines []string) []string {
	if len(lines) == 0 {
		return nil
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		cleaned := redaction.SanitizeText(strings.TrimSpace(line), maxFailureLineLen, true)
		if cleaned != "" {
			out = append(out, cleaned)
		}
	}
	return out
}

func matchesOOMText(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return false
	}
	for _, sub := range oomSubstrings {
		if strings.Contains(low, sub) {
			return true
		}
	}
	if oomWordRE.MatchString(low) {
		return true
	}
	if strings.Contains(low, "metal") {
		for _, tok := range metalOOMTokens {
			if strings.Contains(low, tok) {
				return true
			}
		}
	}
	return false
}

func findOOMLine(tail []string) string {
	for i := len(tail) - 1; i >= 0; i-- {
		if matchesOOMText(tail[i]) {
			return tail[i]
		}
	}
	return ""
}

func isKilledExit(exitCode int, signal string) bool {
	if exitCode == 137 {
		return true
	}
	sig := strings.ToLower(strings.TrimSpace(signal))
	sig = strings.TrimPrefix(sig, "signal:")
	sig = strings.TrimSpace(sig)
	return sig == "killed" || sig == "sigkill" || sig == "9"
}

func buildGenericStartDetail(exitCode int, signal, lastLine string) string {
	var parts []string
	if sig := strings.TrimSpace(signal); sig != "" {
		parts = append(parts, "signal="+sig)
	} else if exitCode != 0 {
		parts = append(parts, fmt.Sprintf("exit_code=%d", exitCode))
	}
	if lastLine != "" {
		parts = append(parts, lastLine)
	}
	return strings.Join(parts, "; ")
}
