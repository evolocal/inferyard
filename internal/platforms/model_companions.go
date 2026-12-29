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

func applyCompanionsToGGUFEntry(info map[string]any, files []ggufFileSize, comp config.ResolvedModelCompanions) []ggufFileSize {
	if len(comp.Declared) == 0 {
		return files
	}
	if reason := missingCompanionReason(comp); reason != "" {
		if asString(info["reason"]) != "split_gguf_incomplete" {
			info["status"], info["reason"] = "unavailable", reason
			delete(info, "chat_template_available")
		}
		return files
	}
	if asString(info["status"]) != "available" || len(comp.PresentPaths) == 0 {
		return files
	}
	seen := make(map[string]bool, len(files)+len(comp.PresentPaths))
	for _, f := range files {
		seen[f.path] = true
	}
	total := asInt64Default(info["size_bytes"], 0)
	for _, cp := range comp.PresentPaths {
		if k := safeResolveText(cp); !seen[k] {
			seen[k] = true
			if st, ok := isRegFile(cp); ok {
				total, files = total+st.Size(), append(files, ggufFileSize{k, st.Size()})
			}
		}
	}
	info["size_bytes"] = total
	return files
}
