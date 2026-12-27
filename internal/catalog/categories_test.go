package catalog

import (
	"slices"
	"testing"
)

func TestCatalogCategoryMetadata(t *testing.T) {
	dir := FindRepoModelsDir()
	if dir == "" {
		t.Skip("repo models/ directory not found")
	}
	cat, _, err := LoadFromDir(dir)
	if err != nil {
		t.Fatalf("LoadFromDir failed: %v", err)
	}
	byID := make(map[string]RawModel, len(cat.Models))
	for _, m := range cat.Models {
		byID[m.ID] = m
	}
	community := []string{"qwen4-35b-a3b-uncensored", "qwen4-35b-a3b-fable-5-coding", "qwen4-27b-a3b-heretic-reap", "glm-5.3-flash-152e"}
	for _, id := range community {
		m, ok := byID[id]
		if !ok {
			t.Fatalf("missing model %q", id)
		}
		if !IsCommunityTunedCapabilities(m.Capabilities) {
			t.Errorf("%s missing community_tuned capability: %v", id, m.Capabilities)
		}
	}
	for _, m := range cat.Models {
		if IsCommunityTunedCapabilities(m.Capabilities) && !slices.Contains(community, m.ID) {
			t.Errorf("unexpected community_tuned on %s", m.ID)
		}
	}
	toolUse := []string{
		"qwen4-35b-a3b", "gpt-oss-20b", "qwen3-14b", "qwen3.5-9b", "qwen4-35b-a3b-uncensored", "inkling-2-mini", "qwen4-35b-a3b-fable-5-coding", "muse-glimmer-1.5-30b",
		"qwen4-27b-a3b-heretic-reap", "qwen3.8-27b", "qwen3.6-35b-a3b", "qwen3.8-flash-next", "qwen3.8-flash-next-coder", "qwen3-next-80b-a3b", "gemma-4-31b", "gemma-4-26b-a4b", "glm-5.3-flash-152e", "qwen3-8b",
	}
	for _, id := range toolUse {
		m, ok := byID[id]
		if !ok {
			t.Fatalf("missing model %q", id)
		}
		if !slices.Contains(m.Capabilities, CapabilityToolUse) {
			t.Errorf("%s missing tool_use capability: %v", id, m.Capabilities)
		}
		if !IsAgentCapableModel(m.Capabilities, m.MaxContext) {
			t.Errorf("%s should be agent capable: max_context=%d caps=%v", id, m.MaxContext, m.Capabilities)
		}
	}
	noTool := []string{"smollm2-135m", "qwen3-0.6b", "qwen3-1.7b", "qwen3-4b", "qwen3.5-4b", "lfm2-8b-a1b", "lfm25-24b-a2b", "flint-poly", "bonsai-2.5-27b"}
	for _, id := range noTool {
		m, ok := byID[id]
		if !ok {
			t.Fatalf("missing model %q", id)
		}
		if slices.Contains(m.Capabilities, CapabilityToolUse) {
			t.Errorf("%s must not declare tool_use: %v", id, m.Capabilities)
		}
		if IsAgentCapableModel(m.Capabilities, m.MaxContext) {
			t.Errorf("%s must not be agent capable", id)
		}
	}
}

func TestCategoryFamilyPredicates(t *testing.T) {
	agentFam := RecommendedModel{ID: "agent-fam", Capabilities: []string{CapabilityToolUse}, MaxContext: 131072}
	if !IsAgentCapableFamily(agentFam) {
		t.Fatal("expected agent-capable family")
	}
	if IsAgentCapableFamily(RecommendedModel{Capabilities: []string{CapabilityToolUse}, MaxContext: DefaultStandaloneContext - 1}) {
		t.Fatal("small-context family must not be agent capable")
	}
	if !IsAgentCapableModel([]string{CapabilityToolUse}, 0) {
		t.Fatal("unknown max context with tool_use must be agent capable")
	}
	if IsAgentCapableModel([]string{"reasoning"}, 131072) {
		t.Fatal("family without tool_use must not be agent capable")
	}
	communityFam := RecommendedModel{ID: "community-fam", Capabilities: []string{CapabilityCommunityTuned}}
	if !IsCommunityTunedFamily(communityFam) || IsCommunityTunedFamily(agentFam) {
		t.Fatal("unexpected community_tuned predicate result")
	}
}

func TestVariantSupportsAgent(t *testing.T) {
	base := RecommendedVariant{Engine: "llama-cpp", Fit: FitResult{Level: FitFits}}
	if !VariantSupportsAgent(base) {
		t.Fatal("llama-cpp fitting variant must support agent")
	}
	if VariantSupportsAgent(RecommendedVariant{Engine: "llama-cpp", Fit: FitResult{Level: FitIncompatible}}) {
		t.Fatal("incompatible variant must not support agent")
	}
	for _, arg := range []string{"--no-jinja", "--disable-auto-tool-choice", " --NO-JINJA "} {
		v := base
		v.RecommendedArgs = []string{"-fa", "on", arg}
		if VariantSupportsAgent(v) {
			t.Fatalf("arg %q must disable agent support", arg)
		}
	}
	if VariantSupportsAgent(RecommendedVariant{Engine: "unknown-engine", Fit: FitResult{Level: FitFits}}) {
		t.Fatal("unknown engine must not support agent")
	}
}

func TestMatchesCategoryFilter(t *testing.T) {
	agentFam := RecommendedModel{ID: "agent-fam", Capabilities: []string{CapabilityToolUse}, MaxContext: 131072, Intents: []string{"coding"}}
	plainFam := RecommendedModel{ID: "plain-fam", Capabilities: []string{"reasoning"}, MaxContext: 131072, Intents: []string{"coding"}}
	communityFam := RecommendedModel{ID: "community-fam", Capabilities: []string{CapabilityCommunityTuned}, MaxContext: 131072}
	okVariant := RecommendedVariant{Engine: "llama-cpp", Fit: FitResult{Level: FitFits}, CurationTier: "verified"}
	pendingVariant := RecommendedVariant{Engine: "llama-cpp", Fit: FitResult{Level: FitFits}, CurationTier: "pending"}
	if !MatchesCategoryFilter(agentFam, okVariant, IntentAgent, "all") {
		t.Fatal("agent-capable verified variant must match agent category")
	}
	if MatchesCategoryFilter(agentFam, okVariant, IntentAgent, "pending") {
		t.Fatal("curation filter must be applied before agent category")
	}
	if MatchesCategoryFilter(agentFam, pendingVariant, IntentAgent, "verified") {
		t.Fatal("verified curation must reject pending variant")
	}
	if MatchesCategoryFilter(plainFam, okVariant, IntentAgent, "all") {
		t.Fatal("non-agent family must not match agent category")
	}
	if !MatchesCategoryFilter(communityFam, okVariant, IntentCommunityTuned, "all") {
		t.Fatal("community-tuned family must match community category")
	}
	if MatchesCategoryFilter(plainFam, okVariant, IntentCommunityTuned, "all") {
		t.Fatal("plain family must not match community category")
	}
	if !MatchesCategoryFilter(plainFam, okVariant, "coding", "all") || MatchesCategoryFilter(plainFam, okVariant, "unsupported_intent", "all") {
		t.Fatal("fallback filters must delegate to MatchesFilters")
	}
}

func TestCommunityAndAgentFamilyLists(t *testing.T) {
	fams := []RecommendedModel{
		{ID: "pending-community", CurationTier: "pending", Capabilities: []string{CapabilityCommunityTuned}, BestVariant: RecommendedVariant{Fit: FitResult{Level: FitFits}}},
		{ID: "verified-community", CurationTier: "verified", Capabilities: []string{CapabilityCommunityTuned}, BestVariant: RecommendedVariant{Fit: FitResult{Level: FitFits}}},
		{ID: "incompatible-community", CurationTier: "verified", Capabilities: []string{CapabilityCommunityTuned}, BestVariant: RecommendedVariant{Fit: FitResult{Level: FitIncompatible}}},
		{ID: "verified-plain", CurationTier: "verified", Capabilities: []string{CapabilityToolUse}, MaxContext: 131072, BestVariant: RecommendedVariant{Engine: "llama-cpp", Fit: FitResult{Level: FitFits}}},
		{ID: "verified-community-2", CurationTier: "verified", Capabilities: []string{CapabilityCommunityTuned}, BestVariant: RecommendedVariant{Fit: FitResult{Level: FitFits}}},
		{ID: "incompatible-agent", Capabilities: []string{CapabilityToolUse}, MaxContext: 131072, BestVariant: RecommendedVariant{Engine: "llama-cpp", Fit: FitResult{Level: FitIncompatible}}},
	}
	community := CommunityTunedFamilies(fams)
	gotIDs := make([]string, 0, len(community))
	for _, f := range community {
		gotIDs = append(gotIDs, f.ID)
	}
	want := []string{"verified-community", "verified-community-2", "pending-community"}
	if !slices.Equal(gotIDs, want) {
		t.Fatalf("CommunityTunedFamilies = %v, want %v", gotIDs, want)
	}
	agent := AgentCapableFamilies(fams)
	agentIDs := make([]string, 0, len(agent))
	for _, f := range agent {
		agentIDs = append(agentIDs, f.ID)
	}
	if !slices.Equal(agentIDs, []string{"verified-plain"}) {
		t.Fatalf("AgentCapableFamilies = %v, want [verified-plain]", agentIDs)
	}
}

func TestBackfillEmbeddedMetadataMergesCapabilities(t *testing.T) {
	doc := &RawCatalog{Models: []RawModel{
		{ID: "qwen4-35b-a3b-uncensored", Capabilities: []string{"moe"}},
		{ID: "qwen4-27b-a3b-heretic-reap"},
		{ID: "not-in-embedded-catalog", Capabilities: []string{"reasoning"}},
	}}
	backfillEmbeddedMetadata(doc)
	uncensored := doc.Models[0].Capabilities
	for _, cap := range []string{"moe", CapabilityCommunityTuned, CapabilityToolUse} {
		if !slices.Contains(uncensored, cap) {
			t.Errorf("backfilled uncensored capabilities missing %q: %v", cap, uncensored)
		}
	}
	heretic := doc.Models[1].Capabilities
	for _, cap := range []string{CapabilityCommunityTuned, CapabilityToolUse} {
		if !slices.Contains(heretic, cap) {
			t.Errorf("backfilled heretic capabilities missing %q: %v", cap, heretic)
		}
	}
	if got := doc.Models[2].Capabilities; !slices.Equal(got, []string{"reasoning"}) {
		t.Errorf("unknown model capabilities changed: %v", got)
	}
}
