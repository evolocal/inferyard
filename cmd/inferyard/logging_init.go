package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"inferyard/internal/logging"
	"inferyard/internal/redaction"
)

// initCLILogging enables structured logging ONLY when INFERYARD_LOG_LEVEL or
// INFERYARD_LOG_FILE is explicitly set. Logs never go to os.Stdout, preserving
// default CLI stdout/stderr contract purity.
func initCLILogging() func() {
	if !logging.EnvConfigured() {
		return func() {}
	}
	cfg := logging.FromEnv("cli")
	// When only INFERYARD_LOG_FILE is configured (without INFERYARD_LOG_LEVEL),
	// write strictly to the file so CLI stderr stays pure for live event streams and parsers.
	if cfg.FilePath != "" && strings.TrimSpace(os.Getenv(logging.EnvLogLevel)) == "" {
		cfg.Writer = nil
	} else {
		cfg.Writer = os.Stderr
	}
	logger, closer, err := logging.New(cfg)
	if err != nil {
		// Fall back to stderr-only structured logger if the configured file cannot be opened.
		fallbackCfg := cfg
		fallbackCfg.Writer = os.Stderr
		fallbackCfg.FilePath = ""
		if fb, fbCloser, fbErr := logging.New(fallbackCfg); fbErr == nil {
			fb.Warn("cli_log_file_open_failed", "path", cfg.FilePath, "error", err)
			logger, closer = fb, fbCloser
		} else {
			return func() {}
		}
	}
	prev := logging.Default()
	logging.SetDefault(logger)
	return func() {
		logging.SetDefault(prev)
		_ = closer.Close()
	}
}

func logCLIFailure(cmd string, exitCode int, status, reason string, err error) {
	attrs := []any{
		"command", cmd,
		"exit_code", exitCode,
		"status", status,
		"reason", reason,
	}
	if err != nil {
		attrs = append(attrs, "error_type", fmt.Sprintf("%T", err), "error", err)
	}
	if errors.Is(err, context.Canceled) || exitCode == exitInterrupted {
		logging.Component("cli").Warn("cli_command_failed", attrs...)
		return
	}
	logging.Component("cli").Error("cli_command_failed", attrs...)
}

func safeCauseDetails(reason, rawDetail string) map[string]any {
	det := map[string]any{}
	if r := strings.TrimSpace(reason); r != "" {
		det["reason"] = r
	}
	if clean := redaction.SanitizeText(rawDetail, 512, true); clean != "" && clean != reason {
		det["cause"] = clean
	}
	if len(det) == 0 {
		return nil
	}
	return det
}
