package community

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
)

type publicBenchmarksEdgePayload struct {
	Aggregates           []AggregateEntry   `json:"aggregates"`
	Submissions          []PublicSubmission `json:"submissions"`
	AggregateTotal       *int               `json:"aggregateTotal"`
	SubmissionTotal      *int               `json:"submissionTotal"`
	AggregateTotalSnake  *int               `json:"aggregate_total"`
	SubmissionTotalSnake *int               `json:"submission_total"`
}

type publicBenchmarksEdgeCacheEntry struct {
	endpoint string
	etag     string
	result   PublicBenchmarksResult
}

var (
	publicBenchmarksEdgeCacheMu sync.Mutex
	publicBenchmarksEdgeCache   *publicBenchmarksEdgeCacheEntry
)

func isNewSupabaseAPIKey(key string) bool {
	return strings.HasPrefix(key, "sb_publishable_") || strings.HasPrefix(key, "sb_secret_")
}

func projectionOrderQuery(query, cols string) string {
	if strings.Contains(query, ",context_tier.asc") && !strings.Contains(cols, "context_tier") {
		query = strings.ReplaceAll(query, ",context_tier.asc", "")
	}
	if strings.Contains(query, ",agent_id.asc") && !strings.Contains(cols, "agent_id") {
		query = strings.ReplaceAll(query, ",agent_id.asc", "")
	}
	return query
}

func resetPublicBenchmarksEdgeCache() {
	publicBenchmarksEdgeCacheMu.Lock()
	publicBenchmarksEdgeCache = nil
	publicBenchmarksEdgeCacheMu.Unlock()
}

func clonePublicBenchmarksResult(in PublicBenchmarksResult) PublicBenchmarksResult {
	return PublicBenchmarksResult{
		Aggregates:      slices.Clone(in.Aggregates),
		Submissions:     slices.Clone(in.Submissions),
		AggregateTotal:  in.AggregateTotal,
		SubmissionTotal: in.SubmissionTotal,
	}
}

func parsePublicBenchmarksEdgeResponse(raw []byte) (PublicBenchmarksResult, bool) {
	var payload publicBenchmarksEdgePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return PublicBenchmarksResult{}, false
	}
	if payload.Aggregates == nil || payload.Submissions == nil {
		return PublicBenchmarksResult{}, false
	}
	aggTotal := payload.AggregateTotal
	if aggTotal == nil {
		aggTotal = payload.AggregateTotalSnake
	}
	subTotal := payload.SubmissionTotal
	if subTotal == nil {
		subTotal = payload.SubmissionTotalSnake
	}
	if aggTotal == nil || subTotal == nil || *aggTotal < 0 || *subTotal < 0 {
		return PublicBenchmarksResult{}, false
	}
	if (len(payload.Aggregates) == 0 && *aggTotal > 0) ||
		(len(payload.Submissions) == 0 && *subTotal > 0) ||
		len(payload.Aggregates) > *aggTotal ||
		len(payload.Submissions) > *subTotal {
		return PublicBenchmarksResult{}, false
	}
	for _, entry := range payload.Aggregates {
		if strings.TrimSpace(entry.ArtifactID) == "" {
			return PublicBenchmarksResult{}, false
		}
	}
	for _, entry := range payload.Submissions {
		if strings.TrimSpace(entry.ArtifactID) == "" {
			return PublicBenchmarksResult{}, false
		}
	}
	return PublicBenchmarksResult{
		Aggregates:      payload.Aggregates,
		Submissions:     payload.Submissions,
		AggregateTotal:  *aggTotal,
		SubmissionTotal: *subTotal,
	}, true
}

func fetchPublicBenchmarksFromEdge(ctx context.Context, client *http.Client, endpoint string) (PublicBenchmarksResult, bool, error) {
	var cached *publicBenchmarksEdgeCacheEntry
	publicBenchmarksEdgeCacheMu.Lock()
	if publicBenchmarksEdgeCache != nil && publicBenchmarksEdgeCache.endpoint == endpoint {
		cp := *publicBenchmarksEdgeCache
		cached = &cp
	}
	publicBenchmarksEdgeCacheMu.Unlock()

	headers := map[string]string{
		"Accept":     "application/json",
		"User-Agent": studioUserAgent,
	}
	if cached != nil && cached.etag != "" {
		headers["If-None-Match"] = cached.etag
	}

	status, raw, rh, err := doHTTP(ctx, client, defaultCommunityHTTPClient, http.MethodGet, endpoint, headers, nil, postgRESTMaxBodyBytes)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return PublicBenchmarksResult{}, false, ctx.Err()
		}
		return PublicBenchmarksResult{}, true, nil
	}
	if status == http.StatusNotModified {
		if cached == nil || cached.etag == "" {
			return PublicBenchmarksResult{}, true, nil
		}
		if respEtag := strings.TrimSpace(rh.Get("ETag")); respEtag != "" && respEtag != cached.etag {
			return PublicBenchmarksResult{}, true, nil
		}
		return clonePublicBenchmarksResult(cached.result), false, nil
	}
	if status == http.StatusNotFound || status >= http.StatusInternalServerError {
		return PublicBenchmarksResult{}, true, nil
	}
	if status != http.StatusOK {
		return PublicBenchmarksResult{}, false, parsePostgRESTError(status, raw)
	}
	res, ok := parsePublicBenchmarksEdgeResponse(raw)
	if !ok {
		return PublicBenchmarksResult{}, true, nil
	}
	etag := strings.TrimSpace(rh.Get("ETag"))
	publicBenchmarksEdgeCacheMu.Lock()
	if etag != "" {
		publicBenchmarksEdgeCache = &publicBenchmarksEdgeCacheEntry{
			endpoint: endpoint,
			etag:     etag,
			result:   clonePublicBenchmarksResult(res),
		}
	} else if publicBenchmarksEdgeCache != nil && publicBenchmarksEdgeCache.endpoint == endpoint {
		publicBenchmarksEdgeCache = nil
	}
	publicBenchmarksEdgeCacheMu.Unlock()
	return res, false, nil
}

func fetchPublicBenchmarksPostgREST(ctx context.Context, client *http.Client) (PublicBenchmarksResult, error) {
	var res PublicBenchmarksResult
	var aggErr, subErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		res.Aggregates, res.AggregateTotal, aggErr = fetchPostgRESTPaged[AggregateEntry](ctx, client, "public_community_aggregates", publicAggregateOrderQuery, aggregateProjections)
	}()
	go func() {
		defer wg.Done()
		res.Submissions, res.SubmissionTotal, subErr = fetchPostgRESTPaged[PublicSubmission](ctx, client, "public_benchmark_submissions", publicSubmissionOrderQuery, publicSubmissionProjections)
	}()
	wg.Wait()
	if err := cmp.Or(aggErr, subErr); err != nil {
		return PublicBenchmarksResult{}, err
	}
	return res, nil
}
