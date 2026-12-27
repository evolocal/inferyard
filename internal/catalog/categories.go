package catalog

import (
	"slices"
	"strings"

	"inferyard/internal/engine"
)

const (
	CapabilityToolUse        = "tool_use"
	CapabilityCommunityTuned = "community_tuned"
	IntentAgent              = "agent"
	IntentCommunityTuned     = "community_tuned"
)

func IsCommunityTunedCapabilities(caps []string) bool {
	return slices.Contains(caps, CapabilityCommunityTuned)
}

func IsAgentCapableModel(caps []string, maxContext int64) bool {
	return slices.Contains(caps, CapabilityToolUse) && (maxContext == 0 || maxContext >= DefaultStandaloneContext)
}

func IsCommunityTunedFamily(fam RecommendedModel) bool {
	return IsCommunityTunedCapabilities(fam.Capabilities)
}

func IsAgentCapableFamily(fam RecommendedModel) bool {
	return IsAgentCapableModel(fam.Capabilities, fam.MaxContext)
}

func VariantSupportsAgent(v RecommendedVariant) bool {
	if v.Fit.Level == FitIncompatible {
		return false
	}
	caps, ok := engine.CapabilitiesOf(v.Engine)
	if !ok || !caps.SupportsAgentBench {
		return false
	}
	for _, raw := range v.RecommendedArgs {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "--no-jinja", "--disable-auto-tool-choice":
			return false
		}
	}
	return true
}

func MatchesCategoryFilter(fam RecommendedModel, v RecommendedVariant, intent, curation string) bool {
	if curation != "" && curation != "all" && v.CurationTier != curation {
		return false
	}
	switch intent {
	case IntentAgent:
		return IsAgentCapableFamily(fam) && VariantSupportsAgent(v)
	case IntentCommunityTuned:
		return IsCommunityTunedFamily(fam)
	}
	return v.MatchesFilters(fam.Intents, fam.MaxContext, intent, curation)
}

func CommunityTunedFamilies(families []RecommendedModel) []RecommendedModel {
	var verified, pending []RecommendedModel
	for _, fam := range families {
		if fam.BestVariant.Fit.Level == FitIncompatible || !IsCommunityTunedFamily(fam) {
			continue
		}
		if fam.CurationTier == "verified" {
			verified = append(verified, fam)
		} else {
			pending = append(pending, fam)
		}
	}
	return append(verified, pending...)
}

func AgentCapableFamilies(families []RecommendedModel) []RecommendedModel {
	var out []RecommendedModel
	for _, fam := range families {
		if IsAgentCapableFamily(fam) && VariantSupportsAgent(fam.BestVariant) {
			out = append(out, fam)
		}
	}
	return out
}
