package pages

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/catalog"
	"inferyard/internal/community"
)

func TestCommunityAggregateRowKeyCoversAllTwelvePKColumns(t *testing.T) {
	base := community.AggregateEntry{
		ArtifactID:    "qwen3-coder-30b-q4",
		HardwareClass: "apple-m4-max-64gb",
		Engine:        "llama-cpp",
		Backend:       "metal",
		Suite:         agentbench.SuiteID,
		BundleVersion: "2.0.0",
		ScorerVersion: "phase2.v3",
		ReasoningMode: "off",
		SpeedMetric:   "decode_tps",
		AgentID:       "dima",
		ContextTier:   204800,
		ScenarioID:    agentbench.ScenarioIDRadixKVv2,
	}

	metaIdx := map[string]leaderboardArtifactMeta{}
	hw := buildHardwareIndex(nil, nil, []community.AggregateEntry{base})
	baseKey := communityAggregateRowKey(base)
	baseRowKey := aggregateToLeaderboardRow(base, metaIdx, hw).Key
	baseDrawerKey := "comm-agg-" + baseKey

	mutations := []struct {
		name  string
		apply func(*community.AggregateEntry)
	}{
		{"artifact_id", func(a *community.AggregateEntry) { a.ArtifactID = "qwen3-coder-30b-q8" }},
		{"hardware_class", func(a *community.AggregateEntry) { a.HardwareClass = "nvidia-rtx-4090-24gb" }},
		{"engine", func(a *community.AggregateEntry) { a.Engine = "vllm" }},
		{"backend", func(a *community.AggregateEntry) { a.Backend = "cuda" }},
		{"suite", func(a *community.AggregateEntry) { a.Suite = "zh-core" }},
		{"bundle_version", func(a *community.AggregateEntry) { a.BundleVersion = "2.1.0" }},
		{"scorer_version", func(a *community.AggregateEntry) { a.ScorerVersion = "phase2.v4" }},
		{"reasoning_mode", func(a *community.AggregateEntry) { a.ReasoningMode = "on" }},
		{"speed_metric", func(a *community.AggregateEntry) { a.SpeedMetric = "output_tps" }},
		{"agent_id", func(a *community.AggregateEntry) { a.AgentID = "codex" }},
		{"context_tier", func(a *community.AggregateEntry) { a.ContextTier = 131072 }},
		{"scenario_id", func(a *community.AggregateEntry) { a.ScenarioID = "agent-repo-debug-v3" }},
	}

	seenRowKeys := map[string]string{baseRowKey: "base"}
	seenDrawerKeys := map[string]string{baseDrawerKey: "base"}
	for _, tc := range mutations {
		variant := base
		tc.apply(&variant)
		vKey := communityAggregateRowKey(variant)
		vRowKey := aggregateToLeaderboardRow(variant, metaIdx, hw).Key
		vDrawerKey := "comm-agg-" + vKey
		if vKey == baseKey {
			t.Fatalf("%s mutation collided on communityAggregateRowKey: %q", tc.name, vKey)
		}
		if prev, dup := seenRowKeys[vRowKey]; dup {
			t.Fatalf("%s mutation collided on leaderboardRow.Key with %s: %q", tc.name, prev, vRowKey)
		}
		if prev, dup := seenDrawerKeys[vDrawerKey]; dup {
			t.Fatalf("%s mutation collided on drawer key with %s: %q", tc.name, prev, vDrawerKey)
		}
		seenRowKeys[vRowKey] = tc.name
		seenDrawerKeys[vDrawerKey] = tc.name
	}

	fallback := base
	fallback.ReasoningMode = ""
	fallback.AgentID = ""
	fallback.ContextTier = 0
	fallback.ScenarioID = ""
	fallback.MedianAgentMetrics = &agentbench.CommunityAgentMetrics{
		AgentID:     "dima",
		ContextTier: 204800,
		ScenarioID:  agentbench.ScenarioIDRadixKVv2,
	}
	if got := communityAggregateRowKey(fallback); got != baseKey {
		t.Fatalf("fallback key = %q, want %q", got, baseKey)
	}

	fallbackOtherScenario := fallback
	fallbackOtherScenario.MedianAgentMetrics = &agentbench.CommunityAgentMetrics{
		AgentID:     "dima",
		ContextTier: 204800,
		ScenarioID:  "agent-repo-debug-v3",
	}
	if got := communityAggregateRowKey(fallbackOtherScenario); got == baseKey {
		t.Fatalf("fallback different scenario_id collided: %q", got)
	}
}

func TestLeaderboardAndDrawerRenderDistinctAggregatesWithoutDuplicateKeys(t *testing.T) {
	origWriter := log.Writer()
	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	defer log.SetOutput(origWriter)

	makeAgg := func(tps float64, mutate func(*community.AggregateEntry)) community.AggregateEntry {
		a := community.AggregateEntry{
			ArtifactID:       "qwen3-coder-30b-q4",
			HardwareClass:    "apple-m4-max-64gb",
			Engine:           "llama-cpp",
			Backend:          "metal",
			Suite:            agentbench.SuiteID,
			BundleVersion:    "2.0.0",
			ScorerVersion:    "phase2.v3",
			ReasoningMode:    catalog.RecommendationReasoningMode,
			SpeedMetric:      "decode_tps",
			MedianTPS:        ptr(tps),
			MedianPassRate:   ptr(0.9),
			SampleCount:      3,
			ContributorCount: 2,
			UpdatedAt:        "2026-12-30T00:00:00Z",
			AgentID:          "dima",
			ContextTier:      204800,
			ScenarioID:       agentbench.ScenarioIDRadixKVv2,
		}
		if mutate != nil {
			mutate(&a)
		}
		return a
	}

	aggs := []community.AggregateEntry{
		makeAgg(60.0, nil),
		makeAgg(61.1, func(a *community.AggregateEntry) { a.ScenarioID = "agent-repo-debug-v3" }),
		makeAgg(62.2, func(a *community.AggregateEntry) { a.AgentID = "codex" }),
		makeAgg(63.3, func(a *community.AggregateEntry) { a.ContextTier = 131072 }),
		makeAgg(64.4, func(a *community.AggregateEntry) { a.ScorerVersion = "phase2.v4" }),
		makeAgg(65.5, func(a *community.AggregateEntry) { a.SpeedMetric = "output_tps" }),
	}

	s := readyState("leaderboard")
	s.ctx = t.Context()
	lb := s.ensureLeaderboardInited()
	lb.officialLoaded = true
	lb.publicLoaded = true
	lb.tab = leaderboardTabAggregates
	lb.aggregates = aggs
	lb.filters = defaultLeaderboardFilters()
	lb.filters.GroupBy = leaderboardGroupNone

	tt := renderThemed(s.reactiveSection(s.leaderboardView), 1280, 1100)
	defer tt.Close()
	settleFrames(tt)
	requireTexts(t, tt, "60.0 tok/s", "61.1 tok/s", "62.2 tok/s", "63.3 tok/s", "64.4 tok/s", "65.5 tok/s")

	lb.filters.GroupBy = leaderboardGroupModel
	lb.expandedGroups["qwen3-coder-30b-q4"] = true
	s.notify()
	settleFrames(tt)
	requireTexts(t, tt, "60.0 tok/s", "61.1 tok/s", "62.2 tok/s", "63.3 tok/s", "64.4 tok/s", "65.5 tok/s")

	drawerState := readyState("models")
	drawerState.ctx = t.Context()
	drawerState.community.aggregatesLoaded = true
	drawerState.community.aggregatesFetched = true
	drawerState.community.aggregates = aggs[:4]

	ttDrawer := renderThemed(func() {
		drawerState.renderDrawerCommunityBenchmarks("qwen3-coder-30b-q4", "apple-m4-max-64gb")
	}, 640, 800)
	defer ttDrawer.Close()
	settleFrames(ttDrawer)
	requireTexts(t, ttDrawer, "60.0 tok/s", "61.1 tok/s", "62.2 tok/s", "63.3 tok/s")

	if strings.Contains(logBuf.String(), "given twice") {
		t.Fatalf("duplicate UI reconciliation key warning detected:\n%s", logBuf.String())
	}
}
