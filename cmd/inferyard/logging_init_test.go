package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/evidence"
	"inferyard/internal/logging"
)

func TestCLIEmitCmdErrorStructuredLogAndRedactedCauseDetails(t *testing.T) {
	t.Setenv(logging.EnvLogLevel, "")
	t.Setenv(logging.EnvLogFile, "")
	if logging.EnvConfigured() {
		t.Fatal("expected logging.EnvConfigured() == false by default")
	}

	var logBuf bytes.Buffer
	logger, closer, err := logging.New(logging.Config{
		Level:  slog.LevelDebug,
		Format: logging.FormatJSON,
		Writer: &logBuf,
	})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	defer closer.Close()
	prev := logging.Default()
	logging.SetDefault(logger)
	defer logging.SetDefault(prev)

	code, stdout, stderr := captureStdio(t, func() int {
		return emitCmdError("run", &evidence.PreflightError{
			Code:    "endpoint_auth_failed",
			Message: "upstream rejected Bearer secret-cli-tok-123",
		}, cmdErrCfg{})
	})
	if code != exitBlocked {
		t.Fatalf("exit code = %d, want %d", code, exitBlocked)
	}
	if !strings.Contains(stderr, "preflight blocked (endpoint_auth_failed)") || strings.Contains(stderr, "secret-cli-tok-123") {
		t.Fatalf("unexpected stderr: %q", stderr)
	}
	var env map[string]any
	if err := json.Unmarshal(bytes.TrimSpace([]byte(stdout)), &env); err != nil {
		t.Fatalf("unmarshal stdout JSON: %v (%q)", err, stdout)
	}
	det, ok := env["details"].(map[string]any)
	if !ok {
		t.Fatalf("expected details object, got %#v", env["details"])
	}
	if det["reason"] != "endpoint_auth_failed" {
		t.Fatalf("details.reason = %v, want endpoint_auth_failed", det["reason"])
	}
	cause, _ := det["cause"].(string)
	if cause == "" || strings.Contains(cause, "secret-cli-tok-123") {
		t.Fatalf("expected redacted cause in details, got %q", cause)
	}
	if strings.Contains(stdout, "cli_command_failed") {
		t.Fatalf("structured logs must never be written to stdout: %s", stdout)
	}
	if !strings.Contains(logBuf.String(), `"msg":"cli_command_failed"`) || strings.Contains(logBuf.String(), "secret-cli-tok-123") {
		t.Fatalf("unexpected structured log output: %s", logBuf.String())
	}
}

func TestCLIInitLoggingFileOnlyKeepsStderrPure(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "cli.log")
	t.Setenv(logging.EnvLogLevel, "")
	t.Setenv(logging.EnvLogFile, logPath)

	cleanup := initCLILogging()
	defer cleanup()

	_, stdout, stderr := captureStdio(t, func() int {
		return emitCmdError("run", &evidence.PreflightError{
			Code:    "endpoint_auth_failed",
			Message: "rejected Bearer tok-999",
		}, cmdErrCfg{})
	})
	cleanup()

	if strings.Contains(stdout, "cli_command_failed") || strings.Contains(stderr, "cli_command_failed") {
		t.Fatalf("file-only CLI logging must not pollute stdout/stderr; stdout=%q stderr=%q", stdout, stderr)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read CLI log file: %v", err)
	}
	content := string(raw)
	if !strings.Contains(content, `"msg":"cli_command_failed"`) || strings.Contains(content, "tok-999") {
		t.Fatalf("unexpected CLI log file content: %s", content)
	}
}
