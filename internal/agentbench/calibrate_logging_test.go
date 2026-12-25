package agentbench

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"inferyard/internal/logging"
)

func TestCalibrateTokenizerLogsHeuristicFallback(t *testing.T) {
	var buf bytes.Buffer
	logger, closer, err := logging.New(logging.Config{
		Level:  slog.LevelDebug,
		Format: logging.FormatJSON,
		Writer: &buf,
	})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	defer closer.Close()
	prev := logging.Default()
	logging.SetDefault(logger)
	defer logging.SetDefault(prev)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("model still loading"))
	}))
	defer srv.Close()

	cal := CalibrateTokenizer(context.Background(), srv.URL, "", "test-model", srv.Client())
	if cal.Source != CalibrationSourceHeuristic || cal.BytesPerToken != defaultBytesPerToken {
		t.Fatalf("expected heuristic fallback 3.2, got %+v", cal)
	}

	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("unmarshal calibration fallback log: %v (%s)", err, buf.String())
	}
	if rec["msg"] != "agentbench_calibration_heuristic_fallback" || rec["level"] != "WARN" {
		t.Fatalf("unexpected fallback log record: %+v", rec)
	}
	if rec["http_status"] != float64(http.StatusServiceUnavailable) {
		t.Fatalf("expected http_status 503 in fallback log, got %+v", rec)
	}
}
