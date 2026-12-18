package community

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAggregatesAndLeaderboardCachesDoNotClobberAndReuseClient(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/v1/public_community_aggregates":
			if strings.Contains(r.URL.RawQuery, "suite=neq."+SVGSuite) {
				w.Header().Set("Content-Range", "0-1/2")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte(`[
					{"artifact_id":"lb-model-1","hardware_class":"apple-m4-max","engine":"llama-cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":65.0,"sample_count":10,"contributor_count":5},
					{"artifact_id":"lb-model-2","hardware_class":"rtx-5090","engine":"llama-cpp","backend":"cuda","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":180.0,"sample_count":2,"contributor_count":2}
				]`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[
				{"artifact_id":"svg-model","hardware_class":"apple-m4-max","engine":"llama-cpp","backend":"metal","suite":"zh-svg-pelican","bundle_version":"1.0.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":40.0,"sample_count":3,"contributor_count":3},
				{"artifact_id":"agg-model","hardware_class":"apple-m4-max","engine":"llama-cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":60.0,"sample_count":9,"contributor_count":4}
			]`))
		case "/rest/v1/public_benchmark_submissions":
			w.Header().Set("Content-Range", "0-0/0")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "test-key")

	// 1. FetchAggregates populates community-aggregates.json (including SVG suite).
	aggs, err := FetchAggregates(context.Background(), nil)
	if err != nil || len(aggs) != 2 {
		t.Fatalf("FetchAggregates: len=%d err=%v", len(aggs), err)
	}
	// Before FetchPublicBenchmarks runs, leaderboard cache gracefully falls back to non-SVG rows.
	lbFallback := LoadCachedPublicBenchmarksAggregates()
	if len(lbFallback) != 1 || lbFallback[0].ArtifactID != "agg-model" {
		t.Fatalf("expected non-SVG fallback before leaderboard fetch, got %+v", lbFallback)
	}

	// 2. FetchPublicBenchmarks writes its own cache without clobbering community-aggregates.json.
	lbRes, err := FetchPublicBenchmarks(context.Background(), nil)
	if err != nil || len(lbRes.Aggregates) != 2 {
		t.Fatalf("FetchPublicBenchmarks: len=%d err=%v", len(lbRes.Aggregates), err)
	}
	cachedAggs := LoadCachedAggregates()
	if len(cachedAggs) != 2 || cachedAggs[0].ArtifactID != "svg-model" {
		t.Fatalf("FetchPublicBenchmarks clobbered FetchAggregates cache: %+v", cachedAggs)
	}
	cachedLB := LoadCachedPublicBenchmarksAggregates()
	if len(cachedLB) != 2 || cachedLB[0].ArtifactID != "lb-model-1" || cachedLB[1].ArtifactID != "lb-model-2" {
		t.Fatalf("unexpected leaderboard cache: %+v", cachedLB)
	}

	// 3. Re-running FetchAggregates must not overwrite leaderboard cache.
	if _, err := FetchAggregates(context.Background(), nil); err != nil {
		t.Fatalf("second FetchAggregates: %v", err)
	}
	cachedLB2 := LoadCachedPublicBenchmarksAggregates()
	if len(cachedLB2) != 2 || cachedLB2[0].ArtifactID != "lb-model-1" {
		t.Fatalf("FetchAggregates clobbered leaderboard cache: %+v", cachedLB2)
	}

	// 4. Shared package-level HTTP clients reuse the same pooled Transport when client == nil.
	c1 := resolveCommunityHTTPClient(nil, defaultCommunityHTTPClient)
	c2 := resolveCommunityHTTPClient(nil, defaultCommunityHTTPClient)
	if c1 != c2 || c1 != defaultCommunityHTTPClient {
		t.Fatalf("expected nil client to resolve to shared defaultCommunityHTTPClient")
	}
	if defaultCommunityHTTPClient.Transport != sharedHTTPTransport ||
		defaultStorageHTTPClient.Transport != sharedHTTPTransport ||
		defaultFeedbackHTTPClient.Transport != sharedHTTPTransport {
		t.Fatalf("expected all shared community HTTP clients to share one pooled Transport")
	}
}
