package community

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestFetchPostgRESTPagedServerMaxRowsCapAndTruncation(t *testing.T) {
	setupEnv := func(t *testing.T, url string) {
		t.Helper()
		t.Setenv("INFERYARD_SUPABASE_URL", url)
		t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	}

	makeRows := func(start, count int) []AggregateEntry {
		rows := make([]AggregateEntry, count)
		for i := range rows {
			rows[i] = AggregateEntry{
				ArtifactID:    fmt.Sprintf("art-%04d", start+i),
				HardwareClass: "apple-m4",
				Engine:        "llama-cpp",
				Backend:       "metal",
				Suite:         "zh-core",
				SampleCount:   10,
			}
		}
		return rows
	}

	t.Run("paginates_when_server_max_rows_below_page_size", func(t *testing.T) {
		const totalRows = 1200
		const serverMaxRows = 500
		var mu sync.Mutex
		var seenRanges []string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rng := r.Header.Get("Range")
			mu.Lock()
			seenRanges = append(seenRanges, rng)
			mu.Unlock()

			parts := strings.SplitN(rng, "-", 2)
			from, _ := strconv.Atoi(parts[0])
			to, _ := strconv.Atoi(parts[1])
			count := min(serverMaxRows, min(to-from+1, totalRows-from))
			if count < 0 {
				count = 0
			}
			rows := makeRows(from, count)
			w.Header().Set("Content-Type", "application/json")
			if from == 0 {
				w.Header().Set("Content-Range", fmt.Sprintf("%d-%d/%d", from, from+count-1, totalRows))
			} else {
				w.Header().Set("Content-Range", fmt.Sprintf("%d-%d/*", from, from+count-1))
			}
			if from+count < totalRows {
				w.WriteHeader(http.StatusPartialContent)
			}
			_ = json.NewEncoder(w).Encode(rows)
		}))
		defer srv.Close()

		setupEnv(t, srv.URL)
		rows, total, err := fetchPostgRESTPaged[AggregateEntry](context.Background(), srv.Client(), "public_community_aggregates", "suite=neq.zh-svg-pelican", []string{aggBaseCols})
		if err != nil {
			t.Fatalf("fetchPostgRESTPaged: %v", err)
		}
		if len(rows) != totalRows || total != totalRows {
			t.Fatalf("got len=%d total=%d, want %d/%d", len(rows), total, totalRows, totalRows)
		}
		if rows[0].ArtifactID != "art-0000" || rows[500].ArtifactID != "art-0500" || rows[1199].ArtifactID != "art-1199" {
			t.Fatalf("unexpected boundary rows: [0]=%s [500]=%s [1199]=%s", rows[0].ArtifactID, rows[500].ArtifactID, rows[1199].ArtifactID)
		}
		wantRanges := []string{"0-999", "500-1499", "1000-1999"}
		if !slices.Equal(seenRanges, wantRanges) {
			t.Fatalf("seen Range headers = %v, want %v", seenRanges, wantRanges)
		}
	})

	t.Run("paginates_206_without_exact_total_until_200", func(t *testing.T) {
		const totalRows = 1200
		const serverMaxRows = 500
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			parts := strings.SplitN(r.Header.Get("Range"), "-", 2)
			from, _ := strconv.Atoi(parts[0])
			count := min(serverMaxRows, totalRows-from)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Range", fmt.Sprintf("%d-%d/*", from, from+count-1))
			if from+count < totalRows {
				w.WriteHeader(http.StatusPartialContent)
			}
			_ = json.NewEncoder(w).Encode(makeRows(from, count))
		}))
		defer srv.Close()

		setupEnv(t, srv.URL)
		rows, total, err := fetchPostgRESTPaged[AggregateEntry](context.Background(), srv.Client(), "public_community_aggregates", "", []string{aggBaseCols})
		if err != nil || len(rows) != totalRows || total != totalRows {
			t.Fatalf("got len=%d total=%d err=%v, want %d/%d/nil", len(rows), total, err, totalRows, totalRows)
		}
	})

	t.Run("errors_on_premature_empty_page_before_total", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasPrefix(r.Header.Get("Range"), "0-") {
				w.Header().Set("Content-Range", "0-499/1200")
				w.WriteHeader(http.StatusPartialContent)
				_ = json.NewEncoder(w).Encode(makeRows(0, 500))
				return
			}
			_, _ = io.WriteString(w, `[]`)
		}))
		defer srv.Close()

		setupEnv(t, srv.URL)
		if _, _, err := fetchPostgRESTPaged[AggregateEntry](context.Background(), srv.Client(), "public_community_aggregates", "", []string{aggBaseCols}); err == nil || !strings.Contains(err.Error(), "postgrest_incomplete_pagination") {
			t.Fatalf("expected postgrest_incomplete_pagination error, got %v", err)
		}
	})

	t.Run("errors_when_server_ignores_range_offset", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Range", "0-499/1200")
			w.WriteHeader(http.StatusPartialContent)
			_ = json.NewEncoder(w).Encode(makeRows(0, 500))
		}))
		defer srv.Close()

		setupEnv(t, srv.URL)
		if _, _, err := fetchPostgRESTPaged[AggregateEntry](context.Background(), srv.Client(), "public_community_aggregates", "", []string{aggBaseCols}); err == nil || !strings.Contains(err.Error(), "postgrest_range_mismatch") {
			t.Fatalf("expected postgrest_range_mismatch error, got %v", err)
		}
	})
}

func TestEnsureAndFetchMyProfileErrorHandlingAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rpcStatus  int
		rpcBody    string
		rowsBody   string
		wantErr    bool
		wantUserID string
	}{
		{"rpc_500_surfaces_error", http.StatusInternalServerError, `{"code":"500","message":"database trigger failed"}`, `[]`, true, ""},
		{"rpc_403_surfaces_error", http.StatusForbidden, `{"message":"forbidden"}`, `[]`, true, ""},
		{"rpc_200_corrupt_html_surfaces_error", http.StatusOK, `<html>502 Bad Gateway</html>`, `[]`, true, ""},
		{"rpc_404_falls_back_to_user_profiles", http.StatusNotFound, `{"code":"PGRST202","message":"not found"}`, `[{"id":2,"user_id":"uid-1","github_login":"alice"}]`, false, "uid-1"},
		{"rpc_204_falls_back_to_user_profiles", http.StatusNoContent, ``, `[{"id":3,"user_id":"uid-1","github_login":"alice"}]`, false, "uid-1"},
		{"rpc_200_array_decoded_directly", http.StatusOK, `[{"id":4,"user_id":"uid-1","github_login":"alice"}]`, `[]`, false, "uid-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.Contains(r.URL.Path, "/rpc/ensure_my_profile"):
					w.WriteHeader(tc.rpcStatus)
					_, _ = io.WriteString(w, tc.rpcBody)
				case strings.Contains(r.URL.Path, "/user_profiles"):
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, tc.rowsBody)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			writeTestCredentials(t, srv.URL, "uid-1", "alice", "tok-1", "ref-1")
			prof, err := EnsureAndFetchMyProfile(context.Background(), "uid-1", srv.Client())
			if tc.wantErr {
				if err == nil {
					t.Fatalf("EnsureAndFetchMyProfile(%s) = (%+v, nil), want error", tc.name, prof)
				}
				return
			}
			if err != nil || prof == nil || prof.UserID != tc.wantUserID {
				t.Fatalf("EnsureAndFetchMyProfile(%s) = (%+v, %v), want user_id=%q", tc.name, prof, err, tc.wantUserID)
			}
		})
	}
}

func TestScanRunJSONLLongLineAndReadErrorFailClosed(t *testing.T) {
	writeSealedDir := func(t *testing.T, eventsName string, eventsBody []byte) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "run-1")
		if err := os.MkdirAll(filepath.Join(dir, "report"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, eventsName), eventsBody, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(eventsBody)
		manifest := map[string]any{
			"schema_version": 3,
			"sealed":         true,
			"files": map[string]any{
				eventsName: map[string]any{
					"sha256":  hex.EncodeToString(sum[:]),
					"bytes":   int64(len(eventsBody)),
					"derived": false,
				},
			},
		}
		mRaw, _ := json.Marshal(manifest)
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), mRaw, 0o644); err != nil {
			t.Fatal(err)
		}
		studio := map[string]any{
			"kind": "studio-report.v1",
			"runs": []any{
				map[string]any{
					"source": map[string]any{"run_id": "run-1"},
					"model":  "qwen3-8b-q4",
					"facets": map[string]any{"bundle_label": "zh-core · 3.0"},
					"profile": map[string]any{
						"engine":  map[string]any{"family": "llama-cpp", "backend": "metal"},
						"machine": map[string]any{"gpu": "Apple M4 Max", "memory_total_bytes": int64(64) << 30},
					},
					"dashboard": map[string]any{
						"quality":                map[string]any{"numerator": 100, "denominator": 120, "excluded": 0, "complete": true},
						"throughput":             map[string]any{"decode_tokens_per_second": 72.4},
						"sampled_peak_rss_bytes": 4_200_000_000,
					},
				},
			},
		}
		sRaw, _ := json.Marshal(studio)
		if err := os.WriteFile(filepath.Join(dir, "report", "studio.json"), sRaw, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	buildLongEvents := func(scorerVersion string) []byte {
		var buf bytes.Buffer
		buf.WriteString(`{"event_type":"content","data":{"text":"`)
		buf.Write(bytes.Repeat([]byte("a"), 16*1024*1024+1024))
		buf.WriteString("\"}}\n")
		fmt.Fprintf(&buf, "{\"event_type\":\"score\",\"data\":{\"scorer_version\":%q}}\n", scorerVersion)
		return buf.Bytes()
	}

	t.Run("long_line_does_not_bypass_external_scorer_rejection", func(t *testing.T) {
		dir := writeSealedDir(t, "events.jsonl", buildLongEvents("ext:custom-scorer.v1"))
		_, err := ProjectRunDir(dir, ProjectOptions{})
		if err == nil || !strings.Contains(err.Error(), "external_extension_not_submittable") {
			t.Fatalf("expected external_extension_not_submittable, got err=%v", err)
		}
	})

	t.Run("long_line_with_builtin_scorer_reads_actual_version", func(t *testing.T) {
		dir := writeSealedDir(t, "events.jsonl", buildLongEvents("phase2.v1"))
		payload, err := ProjectRunDir(dir, ProjectOptions{})
		if err != nil || payload.ScorerVersion != "phase2.v1" {
			t.Fatalf("ProjectRunDir = (%q, %v), want phase2.v1/nil", payload.ScorerVersion, err)
		}
	})

	t.Run("corrupt_compressed_events_fails_closed", func(t *testing.T) {
		dir := writeSealedDir(t, "events.jsonl.gz", []byte("not-valid-gzip-bytes"))
		_, err := ProjectRunDir(dir, ProjectOptions{})
		if err == nil || !strings.Contains(err.Error(), "read_run_scorer_version") {
			t.Fatalf("expected read_run_scorer_version fail-closed error, got err=%v", err)
		}
	})
}
