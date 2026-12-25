package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/logging"
)

func TestWriteFileAtomicPreservesUnderlyingError(t *testing.T) {
	t.Run("missing temp dir preserves os.ErrNotExist instead of os.ErrInvalid", func(t *testing.T) {
		missingDir := filepath.Join(t.TempDir(), "does-not-exist")
		dest := filepath.Join(missingDir, "out.json")
		err := writeFileAtomic(missingDir, dest, []byte("hello"), 0o600)
		if err == nil {
			t.Fatal("expected error for missing directory")
		}
		if errors.Is(err, os.ErrInvalid) {
			t.Fatalf("writeFileAtomic collapsed error to os.ErrInvalid: %v", err)
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected wrapped os.ErrNotExist, got: %v", err)
		}
	})

	t.Run("rename onto non-empty directory preserves real OS error and removes temp file", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "occupied-dir")
		mustWriteFile(t, filepath.Join(destDir, "keep.txt"), []byte("x"), 0o600)

		err := writeFileAtomic(dir, destDir, []byte("payload"), 0o600)
		if err == nil {
			t.Fatal("expected error renaming file over non-empty directory")
		}
		if errors.Is(err, os.ErrInvalid) {
			t.Fatalf("writeFileAtomic collapsed rename error to os.ErrInvalid: %v", err)
		}
		if !strings.Contains(err.Error(), "atomic write rename") {
			t.Fatalf("expected operation context in error, got: %v", err)
		}
		entries, rErr := os.ReadDir(dir)
		must(t, rErr)
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), ".inferyard-atomic-") {
				t.Fatalf("stale temp file left behind: %s", ent.Name())
			}
		}
	})
}

func TestCorruptSettingsBackupAndStructuredLog(t *testing.T) {
	var buf bytes.Buffer
	logger, closer, err := logging.New(logging.Config{
		Level:  slog.LevelDebug,
		Format: logging.FormatJSON,
		Writer: &buf,
	})
	must(t, err)
	defer closer.Close()
	prev := logging.Default()
	logging.SetDefault(logger)
	defer logging.SetDefault(prev)

	dir := t.TempDir()
	settingsPath := filepath.Join(dir, "settings.json")
	corruptRaw := []byte(`{"workspace_root": [invalid json`)
	mustWriteFile(t, settingsPath, corruptRaw, 0o600)

	o := Options{SettingsPath: settingsPath, EngineStartTimeout: 2 * time.Second}
	o.Update.DisableAutoDownload = true
	o.EngineUpdate.DisableBackgroundCheck = true
	s, err := New(t.Context(), o)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.Shutdown(ctx)
	})

	backupRaw, bErr := os.ReadFile(settingsPath + ".corrupt")
	must(t, bErr)
	if !bytes.Equal(backupRaw, corruptRaw) {
		t.Fatalf("corrupt backup mismatch: got %q want %q", backupRaw, corruptRaw)
	}

	if !strings.Contains(buf.String(), `"msg":"studio_settings_load_failed"`) {
		t.Fatalf("expected studio_settings_load_failed structured log, got:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), `"backup_path"`) {
		t.Fatalf("expected backup_path in structured log, got:\n%s", buf.String())
	}
}

func TestBuildRunFailureErrorPreservesRedactedCause(t *testing.T) {
	var buf bytes.Buffer
	logger, closer, err := logging.New(logging.Config{
		Level:  slog.LevelDebug,
		Format: logging.FormatJSON,
		Writer: &buf,
	})
	must(t, err)
	defer closer.Close()
	prev := logging.Default()
	logging.SetDefault(logger)
	defer logging.SetDefault(prev)

	apiErr := buildRunFailureError(
		"run-42",
		"llama-cpp",
		4,
		errors.New("tail failed: sk-secret12345678"),
		errors.New("exec failed: Bearer topsecret99"),
		250*time.Millisecond,
	)
	if apiErr.Code != "internal_error" {
		t.Fatalf("code = %q, want internal_error", apiErr.Code)
	}
	detail, _ := apiErr.Details["detail"].(string)
	if detail == "" || strings.Contains(detail, "topsecret99") || strings.Contains(detail, "sk-secret12345678") {
		t.Fatalf("unexpected redacted detail: %+v", apiErr.Details)
	}
	if _, ok := apiErr.Details["tail_error"].(string); !ok {
		t.Fatalf("expected tail_error detail, got %+v", apiErr.Details)
	}
	if _, ok := apiErr.Details["exec_error"].(string); !ok {
		t.Fatalf("expected exec_error detail, got %+v", apiErr.Details)
	}

	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("unmarshal log: %v (%s)", err, buf.String())
	}
	if rec["msg"] != "studio_run_failed" || rec["run_id"] != "run-42" {
		t.Fatalf("unexpected log record: %+v", rec)
	}
	if strings.Contains(buf.String(), "sk-secret12345678") || strings.Contains(buf.String(), "topsecret99") {
		t.Fatalf("secret leaked into structured log: %s", buf.String())
	}
}

func TestNewStreamingHTTPClientHasBoundedTransport(t *testing.T) {
	c := newStreamingHTTPClient()
	if c.Timeout != 0 {
		t.Fatalf("streaming client must not set short whole-request Timeout, got %v", c.Timeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("expected *http.Transport, got %T", c.Transport)
	}
	if tr.DialContext == nil || tr.TLSHandshakeTimeout <= 0 || tr.IdleConnTimeout <= 0 {
		t.Fatalf("expected explicit dial/TLS/idle timeouts on transport: %+v", tr)
	}
}
