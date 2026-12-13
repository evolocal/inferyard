package core

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/engines"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const (
	maxEngineLogTailBytes     = 64 * 1024
	defaultEngineLogTailLines = 20
)

var openPathFunc = func(cmd string, args ...string) error { return exec.Command(cmd, args...).Start() }

func (s *Service) configuredWorkspace() string {
	if s == nil {
		return ""
	}
	if u := s.userSettings(); u.WorkspaceRoot != nil && *u.WorkspaceRoot != "" {
		return *u.WorkspaceRoot
	}
	if s.paths != nil && s.paths.Workspace != "" {
		return s.paths.Workspace
	}
	return ""
}

func (s *Service) ResolveEngineLogPath(logPath string) (string, error) {
	if s == nil {
		return "", errors.New("service unavailable")
	}
	if strings.TrimSpace(logPath) == "" || strings.ContainsRune(logPath, 0) {
		return "", errors.New("invalid log path")
	}
	if workspace := s.configuredWorkspace(); workspace != "" {
		return Resolve(filepath.Join(workspace, "logs"), logPath)
	}
	if !filepath.IsAbs(logPath) {
		if w := workspaceRoot(s.userSettings()); w != nil && *w != "" {
			return Resolve(filepath.Join(*w, "logs"), logPath)
		}
		return "", errors.New("invalid log path")
	}
	return filepath.Clean(logPath), nil
}

func (s *Service) EngineLogTail(logPath string, maxLines int) (string, error) {
	resolved, err := s.ResolveEngineLogPath(logPath)
	if err != nil {
		return "", err
	}
	return ReadLogTail(resolved, maxLines)
}

func readLogTailWindow(logPath string) (string, error) {
	if strings.TrimSpace(logPath) == "" || strings.ContainsRune(logPath, 0) {
		return "", errors.New("invalid log path")
	}
	f, err := os.Open(logPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("log path is not a regular file")
	}
	size := info.Size()
	if size == 0 {
		return "", nil
	}
	truncated := size > maxEngineLogTailBytes
	if truncated {
		if _, err := f.Seek(size-maxEngineLogTailBytes, io.SeekStart); err != nil {
			return "", err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxEngineLogTailBytes))
	if err != nil {
		return "", err
	}
	if truncated {
		if idx := bytes.IndexByte(raw, '\n'); idx >= 0 && len(bytes.TrimSpace(raw[idx+1:])) > 0 {
			raw = raw[idx+1:]
		} else {
			for len(raw) > 0 && raw[0]&0xC0 == 0x80 {
				raw = raw[1:]
			}
		}
	}
	return string(raw), nil
}

func ReadLogTail(logPath string, maxLines int) (string, error) {
	if maxLines <= 0 {
		maxLines = defaultEngineLogTailLines
	}
	window, err := readLogTailWindow(logPath)
	if err != nil || window == "" {
		return "", err
	}
	rawLines := strings.Split(strings.ReplaceAll(window, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if line = strings.TrimRight(line, "\r"); strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n"), nil
}

func openOSCommand(goos string) (string, error) {
	if cmd, ok := map[string]string{"darwin": "open", "windows": "explorer", "linux": "xdg-open"}[goos]; ok {
		return cmd, nil
	}
	return "", fmt.Errorf("unsupported platform: %s", goos)
}

func OpenPathInOS(path string) error {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) {
		return errors.New("invalid path")
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	cmd, err := openOSCommand(runtime.GOOS)
	if err != nil {
		return err
	}
	return openPathFunc(cmd, path)
}

func formatPreloadFailureItem(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		if len(x) == 0 {
			return ""
		}
		for _, k := range []string{"error", "message", "detail", "reason"} {
			if s, ok := x[k].(string); ok && strings.TrimSpace(s) != "" {
				if m, _ := x["model"].(string); strings.TrimSpace(m) != "" {
					return strings.TrimSpace(m) + ": " + strings.TrimSpace(s)
				}
				return strings.TrimSpace(s)
			}
		}
		if raw, err := json.Marshal(x); err == nil {
			return string(raw)
		}
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func formatPreloadFailureSlice(items []any, fallback string) string {
	if len(items) == 0 {
		return ""
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		if s := formatPreloadFailureItem(item); s != "" {
			parts = append(parts, s)
		}
	}
	return sanitizeErrorDetail(cmp.Or(strings.Join(parts, "; "), fallback))
}

func formatPreloadFailureMap(entries map[string]any) string {
	if len(entries) == 0 {
		return ""
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if s := formatPreloadFailureItem(entries[k]); s != "" {
			parts = append(parts, k+": "+s)
		} else {
			parts = append(parts, k)
		}
	}
	return sanitizeErrorDetail(strings.Join(parts, "; "))
}

func formatPreloadFailures(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var val any
	if json.Unmarshal(trimmed, &val) != nil {
		return sanitizeErrorDetail(string(trimmed))
	}
	switch v := val.(type) {
	case nil:
		return ""
	case bool:
		return pickStr(v, "preload failed", "")
	case string:
		return sanitizeErrorDetail(v)
	case []any:
		return formatPreloadFailureSlice(v, string(trimmed))
	case map[string]any:
		return formatPreloadFailureMap(v)
	default:
		return sanitizeErrorDetail(fmt.Sprint(v))
	}
}

func entryUsesMLXVLMServer(e *engineEntry) bool {
	if e == nil || strings.TrimSpace(e.family) != "mlx-lm" {
		return false
	}
	if e.cmd != nil {
		return engines.MLXArgsUseVLMServer(e.cmd.Args)
	}
	if len(e.state.Command) > 0 {
		return engines.MLXArgsUseVLMServer(e.state.Command)
	}
	return ownerUsesMLXVLMServer(e.owner)
}

func mlxVLMPreloadFailureError(fatalErr, logPath string) *ApiError {
	detail := cmp.Or(sanitizeErrorDetail(fatalErr), "model preload failed")
	apiErr := &ApiError{
		Code:    "engine_model_preload_failed",
		Message: "mlx_vlm.server model preload failed: " + detail,
		Details: map[string]any{"preload_failures": detail},
	}
	if logPath != "" {
		if rawTail, tailErr := readLogTailWindow(logPath); tailErr == nil {
			if tail := summarizeLogTail(rawTail, 8); tail != "" {
				apiErr.Details["log_tail"] = tail
			}
		}
	}
	return apiErr
}

func (s *Service) monitorEngine(e *engineEntry, endpoint string) {
	defer close(e.done)
	m := newEngineMonitorLoop(s, e, endpoint)
	defer m.releasePort()
	defer e.logFile.Close()
	defer m.close()
	m.run()
}
