package platforms

import "inferyard/internal/config"

func missingCompanionReason(comp config.ResolvedModelCompanions) string {
	if comp.HasMissingPLE() {
		return "ple_companion_missing"
	}
	if comp.HasMissingMMProj() {
		return "mmproj_companion_missing"
	}
	return ""
}
