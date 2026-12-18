package inferyard

import (
	"bytes"
	"encoding/json"

	"inferyard/internal/progress"
)

// Keep Studio's workspace progress types on the same definitions as internal/progress.
type (
	WorkspaceProgress = progress.WorkspaceProgress
	ProgressPreflight = progress.ProgressPreflight
	ProgressRun       = progress.ProgressRun
	BundleProgress    = progress.BundleProgress
	ProgressReport    = progress.ProgressReport
)

func ResolveLocalizedText(raw json.RawMessage, lang string) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || isJSONNull(trimmed) {
		return ""
	}
	var plain string
	if json.Unmarshal(trimmed, &plain) == nil {
		return plain
	}
	var localized map[string]string
	if json.Unmarshal(trimmed, &localized) != nil || len(localized) == 0 {
		return ""
	}
	for _, key := range []string{lang, "en"} {
		if v := localized[key]; v != "" {
			return v
		}
	}
	for _, v := range localized {
		if v != "" {
			return v
		}
	}
	return ""
}
