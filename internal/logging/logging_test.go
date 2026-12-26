package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("broken stderr pipe")
}

func decodeJSONLines(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		out = append(out, obj)
	}
	return out
}

func TestRedactingHandlerStringsErrorsAndSecretKeys(t *testing.T) {
	var buf bytes.Buffer
	logger, closer, err := New(Config{
		Component: "test.redaction",
		Level:     slog.LevelDebug,
		Format:    FormatJSON,
		Writer:    &buf,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closer.Close()

	logger.Error("auth failed for https://alice:superpass@example.com with sk-live1234567890",
		"url", "https://bob:hunter2@api.internal/v1?api_key=abc12345",
		"error", errors.New("Authorization: Bearer eyJsecret999 failed for hf_AbCdEf1234567890"),
		"token", "raw-token-value",
		"auth_token", "raw-auth-token",
		"authToken", "camel-auth-token",
		"secret", "s3cr3t",
		"client_secret", "client-sec",
		"password", "p@ss",
		"passwd", "p@sswd",
		"Authorization", "Bearer my-jwt",
		"api_key", "key-1",
		"apikey", "key-2",
		"X-API-Key", "key-3",
		"credential", "cred-1",
		"bearer", "bearer-1",
		"prompt_tokens", 4096,
		"completion_tokens", 512,
		"bytes_per_token", 3.2,
		"token_count", 128,
		slog.Group("nested",
			"api_key", "nested-key",
			"detail", "Bearer nested-bearer-secret",
		),
	)

	lines := decodeJSONLines(t, buf.String())
	if len(lines) != 1 {
		t.Fatalf("expected 1 log line, got %d", len(lines))
	}
	rec := lines[0]
	raw := buf.String()

	for _, leaked := range []string{
		"superpass", "sk-live1234567890", "hunter2", "abc12345",
		"eyJsecret999", "hf_AbCdEf1234567890",
		"raw-token-value", "raw-auth-token", "camel-auth-token",
		"s3cr3t", "client-sec", "p@ss", "p@sswd", "my-jwt",
		"key-1", "key-2", "key-3", "cred-1", "bearer-1",
		"nested-key", "nested-bearer-secret",
	} {
		if strings.Contains(raw, leaked) {
			t.Fatalf("secret %q leaked in log output: %s", leaked, raw)
		}
	}

	for _, k := range []string{
		"token", "auth_token", "authToken", "secret", "client_secret",
		"password", "passwd", "Authorization", "api_key", "apikey",
		"X-API-Key", "credential", "bearer",
	} {
		if got := rec[k]; got != maskedSecretValue {
			t.Errorf("key %q = %v, want %q", k, got, maskedSecretValue)
		}
	}

	if rec["prompt_tokens"] != float64(4096) {
		t.Errorf("prompt_tokens = %v, want 4096", rec["prompt_tokens"])
	}
	if rec["completion_tokens"] != float64(512) {
		t.Errorf("completion_tokens = %v, want 512", rec["completion_tokens"])
	}
	if rec["bytes_per_token"] != 3.2 {
		t.Errorf("bytes_per_token = %v, want 3.2", rec["bytes_per_token"])
	}
	if rec["token_count"] != float64(128) {
		t.Errorf("token_count = %v, want 128", rec["token_count"])
	}
	nested, ok := rec["nested"].(map[string]any)
	if !ok || nested["api_key"] != maskedSecretValue {
		t.Errorf("nested group = %#v, expected masked api_key", rec["nested"])
	}
}

func TestFromEnvLevelAndFormatParsing(t *testing.T) {
	t.Setenv(EnvLogLevel, "")
	t.Setenv(EnvLogFormat, "")
	t.Setenv(EnvLogFile, "")
	if EnvConfigured() {
		t.Fatal("EnvConfigured() should be false when env vars are unset")
	}
	defCfg := FromEnv("cli")
	if defCfg.Level != slog.LevelInfo || defCfg.Format != FormatJSON || defCfg.Component != "cli" {
		t.Fatalf("unexpected default FromEnv: %+v", defCfg)
	}

	t.Setenv(EnvLogLevel, "DEBUG")
	t.Setenv(EnvLogFormat, "text")
	t.Setenv(EnvLogFile, "/tmp/test.log")
	if !EnvConfigured() {
		t.Fatal("EnvConfigured() should be true when env vars are set")
	}
	cfg := FromEnv("daemon")
	if cfg.Level != slog.LevelDebug || cfg.Format != FormatText || cfg.FilePath != "/tmp/test.log" {
		t.Fatalf("unexpected FromEnv: %+v", cfg)
	}

	var buf bytes.Buffer
	cfg.FilePath = ""
	cfg.Writer = &buf
	logger, closer, err := New(cfg)
	if err != nil {
		t.Fatalf("New text logger: %v", err)
	}
	defer closer.Close()
	logger.Debug("hello_text", "k", "v")
	out := buf.String()
	if !strings.Contains(out, "level=DEBUG") || !strings.Contains(out, "msg=hello_text") || !strings.Contains(out, "component=daemon") {
		t.Fatalf("unexpected text output: %q", out)
	}
}

func TestContextCorrelationIDAndDuration(t *testing.T) {
	var buf bytes.Buffer
	logger, closer, err := New(Config{
		Component: "test.ctx",
		Level:     slog.LevelDebug,
		Format:    FormatJSON,
		Writer:    &buf,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closer.Close()

	runID := NewID("run_")
	if !strings.HasPrefix(runID, "run_") || len(runID) != len("run_")+16 {
		t.Fatalf("unexpected run ID: %q", runID)
	}
	reqID := NewID("req")
	if !strings.HasPrefix(reqID, "req_") || len(reqID) != len("req_")+16 {
		t.Fatalf("unexpected req ID: %q", reqID)
	}
	if runID == NewID("run_") {
		t.Fatal("expected distinct IDs")
	}

	ctx := WithLogger(context.Background(), logger)
	ctx = WithFields(ctx, "run_id", runID)

	finishOK := LogDuration(ctx, nil, "op_ok", "stage", "init")
	time.Sleep(2 * time.Millisecond)
	finishOK(nil)

	finishErr := LogDuration(ctx, nil, "op_fail", "stage", "run")
	finishErr(errors.New("dial failed with sk-secret12345678"))

	lines := decodeJSONLines(t, buf.String())
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d: %s", len(lines), buf.String())
	}
	if lines[0]["msg"] != "op_ok" || lines[0]["run_id"] != runID || lines[0]["level"] != "INFO" {
		t.Errorf("unexpected op_ok record: %+v", lines[0])
	}
	if _, ok := lines[0]["elapsed_ms"].(float64); !ok {
		t.Errorf("missing elapsed_ms in op_ok: %+v", lines[0])
	}
	if lines[1]["msg"] != "op_fail" || lines[1]["run_id"] != runID || lines[1]["level"] != "ERROR" {
		t.Errorf("unexpected op_fail record: %+v", lines[1])
	}
	errStr, _ := lines[1]["error"].(string)
	if strings.Contains(errStr, "sk-secret12345678") || !strings.Contains(errStr, "***") {
		t.Errorf("expected redacted error in op_fail, got %q", errStr)
	}
}

func TestRotatingFileWriterAndFanoutResilience(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "logs", "studio.log")

	logger, closer, err := New(Config{
		Component:    "studio",
		Level:        slog.LevelInfo,
		Format:       FormatJSON,
		Writer:       failingWriter{},
		FilePath:     logPath,
		MaxFileBytes: 512,
	})
	if err != nil {
		t.Fatalf("New rotating logger: %v", err)
	}
	for i := range 20 {
		logger.Info("rotation_entry", "index", i, "payload", strings.Repeat("x", 60))
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	curInfo, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat %s: %v", logPath, err)
	}
	bakInfo, err := os.Stat(logPath + ".1")
	if err != nil {
		t.Fatalf("expected rotated backup %s.1: %v", logPath, err)
	}
	if curInfo.Size() == 0 || bakInfo.Size() == 0 {
		t.Fatalf("expected non-empty log and backup: cur=%d bak=%d", curInfo.Size(), bakInfo.Size())
	}
	if curInfo.Size() > 512+256 {
		t.Fatalf("active log file exceeded bounded cap: %d", curInfo.Size())
	}
	if runtime.GOOS != "windows" {
		if perm := curInfo.Mode().Perm(); perm != 0o600 {
			t.Fatalf("log file mode = %o, want 0600", perm)
		}
	}
}

func TestConcurrentLoggingAndRotationRace(t *testing.T) {
	prev := Default()
	defer SetDefault(prev)

	dir := t.TempDir()
	logPath := filepath.Join(dir, "concurrent.log")
	logger, closer, err := New(Config{
		Component:    "race",
		Level:        slog.LevelDebug,
		Format:       FormatJSON,
		FilePath:     logPath,
		MaxFileBytes: 1024,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closer.Close()
	SetDefault(logger)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			cl := Component(fmt.Sprintf("worker-%d", worker))
			for i := range 50 {
				cl.Info("concurrent_event",
					"worker", worker,
					"iter", i,
					"api_key", "secret-val",
					"msg_text", "token=sk-1234567890",
				)
			}
		}(g)
	}
	wg.Wait()
}

func TestComponentOverrideHasNoDuplicateJSONKey(t *testing.T) {
	prev := Default()
	defer SetDefault(prev)

	var buf bytes.Buffer
	base, closer, err := New(Config{
		Component: "studio",
		Level:     slog.LevelDebug,
		Format:    FormatJSON,
		Writer:    &buf,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closer.Close()
	SetDefault(base)

	Component("studio").Info("studio_stopped")
	Component("studio.core").Info("studio_run_failed")
	Component("remotenode").WithGroup("meta").Info("grouped_event", "k", "v")

	rawLines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(rawLines) != 3 {
		t.Fatalf("expected 3 log lines, got %d: %s", len(rawLines), buf.String())
	}
	wantComps := []string{"studio", "studio.core", "remotenode"}
	for i, line := range rawLines {
		if count := strings.Count(line, `"component":`); count != 1 {
			t.Fatalf("line %d has %d component keys, want 1: %s", i, count, line)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("unmarshal line %d: %v", i, err)
		}
		if obj["component"] != wantComps[i] {
			t.Fatalf("line %d component = %v, want %q", i, obj["component"], wantComps[i])
		}
	}
	var grouped map[string]any
	if err := json.Unmarshal([]byte(rawLines[2]), &grouped); err != nil {
		t.Fatalf("unmarshal grouped line: %v", err)
	}
	meta, ok := grouped["meta"].(map[string]any)
	if !ok || meta["k"] != "v" {
		t.Fatalf("expected top-level component and nested meta group, got: %s", rawLines[2])
	}
}

func TestSharedFileReopensAfterPeerRotations(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "shared.log")
	l1, c1, err := New(Config{
		Component:    "writer-1",
		Level:        slog.LevelInfo,
		Format:       FormatJSON,
		FilePath:     logPath,
		MaxFileBytes: 512,
	})
	if err != nil {
		t.Fatalf("New writer-1: %v", err)
	}
	defer c1.Close()

	l2, c2, err := New(Config{
		Component:    "writer-2",
		Level:        slog.LevelInfo,
		Format:       FormatJSON,
		FilePath:     logPath,
		MaxFileBytes: 512,
	})
	if err != nil {
		t.Fatalf("New writer-2: %v", err)
	}
	defer c2.Close()

	for i := range 6 {
		l2.Info("peer_fill", "i", i, "pad", strings.Repeat("x", 240))
	}
	l1.Error("after_peer_rotations")

	cur, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read active log: %v", err)
	}
	bak, _ := os.ReadFile(logPath + ".1")
	if !strings.Contains(string(cur), "after_peer_rotations") && !strings.Contains(string(bak), "after_peer_rotations") {
		t.Fatalf("event after peer rotations lost; active=%q backup=%q", string(cur), string(bak))
	}
}

func TestPostRotationWritesAlwaysAppendWithoutClobberingPeer(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "shared.log")
	l1, c1, err := New(Config{
		Component:    "rotator",
		Level:        slog.LevelInfo,
		Format:       FormatJSON,
		FilePath:     logPath,
		MaxFileBytes: 1024,
	})
	if err != nil {
		t.Fatalf("New rotator: %v", err)
	}
	defer c1.Close()

	l2, c2, err := New(Config{
		Component:    "peer",
		Level:        slog.LevelInfo,
		Format:       FormatJSON,
		FilePath:     logPath,
		MaxFileBytes: 1024,
	})
	if err != nil {
		t.Fatalf("New peer: %v", err)
	}
	defer c2.Close()

	l1.Info("seed", "pad", strings.Repeat("a", 700))
	l1.Info("trigger_rotate", "pad", strings.Repeat("b", 400))

	l2.Info("peer_unique_event")
	l1.Info("rotator_follow_up")

	cur, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read active log: %v", err)
	}
	text := string(cur)
	if !strings.Contains(text, "peer_unique_event") || !strings.Contains(text, "rotator_follow_up") {
		t.Fatalf("expected both peer and rotator events intact in active log, got:\n%s", text)
	}
}

func TestRedactingHandlerExtendedCredentialTokensAndKeys(t *testing.T) {
	var buf bytes.Buffer
	logger, closer, err := New(Config{
		Component: "test.sec04",
		Level:     slog.LevelDebug,
		Format:    FormatJSON,
		Writer:    &buf,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closer.Close()

	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.sig12345"
	plainB64 := "eyJhbGciOiJIUzI1NiJ9"
	logger.Warn("leaked sb_publishable_1234567890 sb_secret_1234567890 tskey-auth-12345678 AKIAIOSFODNN7EXAMPLE "+jwt,
		"plain_b64", plainB64,
		"aws_access_key_id", "raw-access",
		"private_key", "raw-private",
		"publishable_key", "raw-pub",
		"jwt", "raw-jwt",
		"tskey", "raw-tskey",
		"cookie", "raw-cookie",
	)
	raw := buf.String()
	for _, leaked := range []string{
		"sb_publishable_1234567890", "sb_secret_1234567890", "tskey-auth-12345678",
		"AKIAIOSFODNN7EXAMPLE", jwt, "raw-access", "raw-private", "raw-pub", "raw-jwt", "raw-tskey", "raw-cookie",
	} {
		if strings.Contains(raw, leaked) {
			t.Fatalf("leaked %q in log: %s", leaked, raw)
		}
	}
	if !strings.Contains(raw, plainB64) {
		t.Fatalf("expected plain base64 %q preserved in log: %s", plainB64, raw)
	}
}
