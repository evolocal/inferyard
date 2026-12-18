package platforms

import (
	"os"

	"inferyard/internal/config"
)

func collectStandaloneCompanionTargets(paths []string) (map[string]bool, map[string]config.ResolvedModelCompanions) {
	targets := map[string]bool{}
	resolved := make(map[string]config.ResolvedModelCompanions, len(paths))
	for _, p := range paths {
		comp := config.ResolveModelCompanions(p)
		resolved[p] = comp
		for _, cp := range comp.PresentPaths {
			targets[safeResolveText(cp)] = true
		}
		for _, rp := range comp.RawPaths {
			targets[safeResolveText(rp)] = true
		}
	}
	return targets, resolved
}

func applyStandaloneCompanionInfo(comp config.ResolvedModelCompanions, resolved string, info map[string]any, files *[]ggufFileSize) {
	if len(comp.Declared) == 0 {
		return
	}
	if comp.HasMissingPLE() {
		info["status"] = "unavailable"
		info["reason"] = "ple_companion_missing"
		delete(info, "chat_template_available")
		return
	}
	if asString(info["status"]) != "available" || len(comp.PresentPaths) == 0 {
		return
	}
	seen := map[string]bool{resolved: true}
	var total int64
	if sz, ok := strictInt(info["size_bytes"]); ok && sz > 0 {
		total = sz
	}
	for _, cp := range comp.PresentPaths {
		key := safeResolveText(cp)
		if seen[key] {
			continue
		}
		seen[key] = true
		st, err := os.Stat(cp)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		total += st.Size()
		*files = append(*files, ggufFileSize{path: key, size: st.Size()})
	}
	info["size_bytes"] = total
}
