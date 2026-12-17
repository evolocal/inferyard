package community

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCategoryScoresProjectionStudioInputAndEventsFallback(t *testing.T) {
	tmp := t.TempDir()

	// 1. ProjectRunDir from report/studio.json carrying dashboard.categories.
	studioDir := filepath.Join(tmp, "run-os-ops-studio")
	writeTestSealedRun(t, studioDir, testSealedRunOpts{
		artifactID:  "model-qwen3-0.6b-q8",
		bundleLabel: "zh-os-ops-v1 · 1.0.0",
		complete:    true,
		passed:      23,
		total:       30,
		dashExtra: map[string]any{
			"categories": []any{
				map[string]any{"id": "os_windows", "rate": map[string]any{"numerator": 6, "denominator": 10}},
				map[string]any{"id": "os_linux", "rate": map[string]any{"numerator": 8, "denominator": 10}},
				map[string]any{"id": "os_macos", "rate": map[string]any{"numerator": 9, "denominator": 10}},
			},
		},
	})
	payload, err := ProjectRunDir(studioDir, ProjectOptions{})
	if err != nil {
		t.Fatalf("ProjectRunDir studio os-ops: %v", err)
	}
	want := map[string]CategoryScore{
		"os_windows": {Passed: 6, Total: 10, PassRate: 0.6},
		"os_linux":   {Passed: 8, Total: 10, PassRate: 0.8},
		"os_macos":   {Passed: 9, Total: 10, PassRate: 0.9},
	}
	if payload.Suite != "zh-os-ops" || !reflect.DeepEqual(payload.CategoryScores, want) {
		t.Fatalf("studio projection suite=%q category_scores=%+v, want zh-os-ops / %+v", payload.Suite, payload.CategoryScores, want)
	}

	// 2. ProjectStudioRun filters invalid keys/bounds and omits category_scores when incomplete.
	num, den := int64(23), int64(30)
	sp, err := ProjectStudioRun(studioDir, StudioRunInput{
		Model:              "model-qwen3-0.6b-q8",
		BundleLabel:        "zh-os-ops-v1 · 1.0.0",
		EngineFamily:       "llama-cpp",
		EngineBackend:      "metal",
		QualityComplete:    true,
		QualityNumerator:   &num,
		QualityDenominator: &den,
		CategoryScores: map[string]CategoryScore{
			"os_windows": {Passed: 6, Total: 10, PassRate: 0},
			"os_linux":   {Passed: 2, Total: 3, PassRate: 0},
			"BAD-KEY":    {Passed: 1, Total: 1, PassRate: 1},
			"overflow":   {Passed: 11, Total: 10, PassRate: 1},
		},
	}, ProjectOptions{TruncateNote: true})
	if err != nil {
		t.Fatalf("ProjectStudioRun: %v", err)
	}
	wantSanitized := map[string]CategoryScore{
		"os_windows": {Passed: 6, Total: 10, PassRate: 0.6},
		"os_linux":   {Passed: 2, Total: 3, PassRate: 0.6667},
	}
	if !reflect.DeepEqual(sp.CategoryScores, wantSanitized) {
		t.Fatalf("sanitized CategoryScores = %+v, want %+v", sp.CategoryScores, wantSanitized)
	}
	incompleteSP, err := ProjectStudioRun(studioDir, StudioRunInput{
		Model:           "model-qwen3-0.6b-q8",
		BundleLabel:     "zh-os-ops · 1.0.0",
		EngineFamily:    "llama-cpp",
		EngineBackend:   "metal",
		QualityComplete: false,
		CategoryScores:  want,
	}, ProjectOptions{TruncateNote: true})
	if err != nil || len(incompleteSP.CategoryScores) != 0 {
		t.Fatalf("incomplete run must omit category_scores: got %+v err=%v", incompleteSP.CategoryScores, err)
	}

	// 3. ProjectRunDir raw events fallback (omit report/studio.json) preserves per-OS category_scores.
	eventsDir := filepath.Join(tmp, "run-os-ops-events")
	writeTestSealedRun(t, eventsDir, testSealedRunOpts{
		artifactID: "model-qwen3-0.6b-q8",
		omitStudio: true,
		inputsDoc: map[string]any{
			"documents": map[string]any{
				"run": map[string]any{"payload": map[string]any{
					"run_id": "run-os-ops-events", "kind": "run", "relation": "initial", "diagnostic": false,
					"definition_versions": map[string]any{"scoring": "phase2.v3"},
				}},
				"config": map[string]any{"payload": map[string]any{
					"generation": map[string]any{"reasoning_mode": "on"},
					"engine":     map[string]any{"family": "llama-cpp", "backend": "metal"},
					"model":      map[string]any{"artifact_id": "model-qwen3-0.6b-q8", "display_name": "model-qwen3-0.6b-q8"},
				}},
				"bundle": map[string]any{"payload": map[string]any{
					"bundle_id": "zh-os-ops-v1", "version": "1.0.0",
					"cases": []any{
						map[string]any{"case_id": "w1", "category": "os_windows"},
						map[string]any{"case_id": "w2", "category": "os_windows"},
						map[string]any{"case_id": "l1", "category": "os_linux"},
						map[string]any{"case_id": "m1", "category": "os_macos"},
					},
				}},
				"selection": map[string]any{"payload": map[string]any{"case_ids": []string{"w1", "w2", "l1", "m1"}}},
			},
		},
		eventsLines: []map[string]any{
			{"event_type": "request_started", "phase": "formal", "request_id": "r0", "data": map[string]any{"plan_index": 0}},
			{"event_type": "request_finished", "phase": "formal", "request_id": "r0", "data": map[string]any{"execution_state": "completed"}},
			{"event_type": "score", "phase": "formal", "request_id": "r0", "data": map[string]any{"quality_state": "pass", "scorer_version": "phase2.v3"}},
			{"event_type": "request_started", "phase": "formal", "request_id": "r1", "data": map[string]any{"plan_index": 1}},
			{"event_type": "request_finished", "phase": "formal", "request_id": "r1", "data": map[string]any{"execution_state": "completed"}},
			{"event_type": "score", "phase": "formal", "request_id": "r1", "data": map[string]any{"quality_state": "fail", "scorer_version": "phase2.v3"}},
			{"event_type": "request_started", "phase": "formal", "request_id": "r2", "data": map[string]any{"plan_index": 2}},
			{"event_type": "request_finished", "phase": "formal", "request_id": "r2", "data": map[string]any{"execution_state": "completed"}},
			{"event_type": "score", "phase": "formal", "request_id": "r2", "data": map[string]any{"quality_state": "pass", "scorer_version": "phase2.v3"}},
			{"event_type": "request_started", "phase": "formal", "request_id": "r3", "data": map[string]any{"plan_index": 3}},
			{"event_type": "request_finished", "phase": "formal", "request_id": "r3", "data": map[string]any{"execution_state": "completed"}},
			{"event_type": "score", "phase": "formal", "request_id": "r3", "data": map[string]any{"quality_state": "pass", "scorer_version": "phase2.v3"}},
			{"event_type": "run_stopped", "phase": "formal", "data": map[string]any{"reason": "plan_finished"}},
		},
	})
	evPayload, err := ProjectRunDir(eventsDir, ProjectOptions{})
	if err != nil {
		t.Fatalf("ProjectRunDir events fallback: %v", err)
	}
	wantEv := map[string]CategoryScore{
		"os_windows": {Passed: 1, Total: 2, PassRate: 0.5},
		"os_linux":   {Passed: 1, Total: 1, PassRate: 1.0},
		"os_macos":   {Passed: 1, Total: 1, PassRate: 1.0},
	}
	if evPayload.Suite != "zh-os-ops" || !reflect.DeepEqual(evPayload.CategoryScores, wantEv) {
		t.Fatalf("events fallback suite=%q category_scores=%+v, want %+v", evPayload.Suite, evPayload.CategoryScores, wantEv)
	}
}

func TestPostgRESTCategoryScoreProjectionsAndFallbacks(t *testing.T) {
	// Case A: migration 0011 applied -> new columns decoded on first request.
	srvNew := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sel := r.URL.Query().Get("select")
		switch r.URL.Path {
		case "/rest/v1/public_community_aggregates":
			if !strings.Contains(sel, "median_category_pass_rates") {
				t.Errorf("expected median_category_pass_rates tried first, got %q", sel)
			}
			w.Header().Set("Content-Range", "0-0/1")
			_, _ = w.Write([]byte(`[{"artifact_id":"m1","hardware_class":"apple-m5","engine":"llama-cpp","backend":"metal","suite":"zh-os-ops","bundle_version":"1.0.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":66.9,"median_pass_rate":0.7667,"median_category_pass_rates":{"os_windows":0.6,"os_linux":0.8,"os_macos":0.9},"sample_count":2,"contributor_count":2,"updated_at":"2026-12-16T00:00:00Z"}]`))
		case "/rest/v1/public_benchmark_submissions":
			if !strings.Contains(sel, "category_scores") {
				t.Errorf("expected category_scores tried first, got %q", sel)
			}
			w.Header().Set("Content-Range", "0-0/1")
			_, _ = w.Write([]byte(`[{"id":5,"artifact_id":"m1","engine":"llama-cpp","backend":"metal","suite":"zh-os-ops","bundle_version":"1.0.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":66.9,"passed":23,"total":30,"pass_rate":0.7667,"category_scores":{"os_windows":{"passed":6,"total":10,"pass_rate":0.6},"os_linux":{"passed":8,"total":10,"pass_rate":0.8},"os_macos":{"passed":9,"total":10,"pass_rate":0.9}},"hardware_label":"Apple M5","hardware_class":"apple-m5","visibility":"public","submitter_login":"alice","verified_at":"2026-12-16T00:00:00Z","created_at":"2026-12-16T00:00:00Z"}]`))
		case "/rest/v1/benchmark_submissions":
			if !strings.Contains(sel, "category_scores") {
				t.Errorf("expected category_scores tried first on my submissions, got %q", sel)
			}
			_, _ = w.Write([]byte(`[{"id":9,"artifact_id":"m1","engine":"llama-cpp","backend":"metal","suite":"zh-os-ops","bundle_version":"1.0.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","passed":23,"total":30,"pass_rate":0.7667,"category_scores":{"os_macos":{"passed":9,"total":10,"pass_rate":0.9}},"visibility":"public","status":"approved","created_at":"2026-12-16T00:00:00Z"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srvNew.Close()

	writeTestCredentials(t, srvNew.URL, "uid-1", "alice", "tok", "ref")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	res, err := FetchPublicBenchmarks(context.Background(), srvNew.Client())
	if err != nil {
		t.Fatalf("FetchPublicBenchmarks new: %v", err)
	}
	if got := res.Aggregates[0].MedianCategoryPassRates; len(got) != 3 || got["os_windows"] != 0.6 || got["os_macos"] != 0.9 {
		t.Fatalf("unexpected MedianCategoryPassRates: %+v", got)
	}
	if got := res.Submissions[0].CategoryScores; len(got) != 3 || got["os_linux"].Passed != 8 {
		t.Fatalf("unexpected PublicSubmission.CategoryScores: %+v", got)
	}
	mySubs, err := FetchMySubmissions(context.Background(), "uid-1", srvNew.Client())
	if err != nil || len(mySubs) != 1 || mySubs[0].CategoryScores["os_macos"].Passed != 9 {
		t.Fatalf("unexpected MySubmission.CategoryScores: %+v err=%v", mySubs, err)
	}

	// Case B: pre-migration 0011 -> missing category columns fall back cleanly.
	var aggCalls, pubCalls, myCalls atomic.Int32
	srvOld := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sel := r.URL.Query().Get("select")
		if strings.Contains(sel, "median_category_pass_rates") || strings.Contains(sel, "category_scores") {
			switch r.URL.Path {
			case "/rest/v1/public_community_aggregates":
				aggCalls.Add(1)
			case "/rest/v1/public_benchmark_submissions":
				pubCalls.Add(1)
			case "/rest/v1/benchmark_submissions":
				myCalls.Add(1)
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"42703","message":"column does not exist"}`))
			return
		}
		w.Header().Set("Content-Range", "0-0/1")
		switch r.URL.Path {
		case "/rest/v1/public_community_aggregates":
			aggCalls.Add(1)
			_, _ = w.Write([]byte(`[{"artifact_id":"m1","hardware_class":"apple-m5","engine":"llama-cpp","backend":"metal","suite":"zh-os-ops","bundle_version":"1.0.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":66.9,"median_pass_rate":0.7667,"sample_count":2,"contributor_count":2,"updated_at":"2026-12-16T00:00:00Z"}]`))
		case "/rest/v1/public_benchmark_submissions":
			pubCalls.Add(1)
			_, _ = w.Write([]byte(`[{"id":5,"artifact_id":"m1","engine":"llama-cpp","backend":"metal","suite":"zh-os-ops","bundle_version":"1.0.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":66.9,"passed":23,"total":30,"pass_rate":0.7667,"hardware_label":"Apple M5","hardware_class":"apple-m5","visibility":"public","submitter_login":"alice","verified_at":"2026-12-16T00:00:00Z","created_at":"2026-12-16T00:00:00Z"}]`))
		case "/rest/v1/benchmark_submissions":
			myCalls.Add(1)
			_, _ = w.Write([]byte(`[{"id":9,"artifact_id":"m1","engine":"llama-cpp","backend":"metal","suite":"zh-os-ops","bundle_version":"1.0.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","visibility":"public","status":"approved","created_at":"2026-12-16T00:00:00Z"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srvOld.Close()

	writeTestCredentials(t, srvOld.URL, "uid-1", "alice", "tok", "ref")
	if _, err := FetchPublicBenchmarks(context.Background(), srvOld.Client()); err != nil {
		t.Fatalf("FetchPublicBenchmarks pre-0011 fallback: %v", err)
	}
	if _, err := FetchMySubmissions(context.Background(), "uid-1", srvOld.Client()); err != nil {
		t.Fatalf("FetchMySubmissions pre-0011 fallback: %v", err)
	}
	if aggCalls.Load() != 2 || pubCalls.Load() != 2 || myCalls.Load() != 2 {
		t.Fatalf("expected clean 2-step fallbacks, got agg=%d pub=%d my=%d", aggCalls.Load(), pubCalls.Load(), myCalls.Load())
	}
}
