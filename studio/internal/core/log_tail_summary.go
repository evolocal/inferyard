package core

import "slices"

const maxLogTailSummaryBytes = 2048

func summarizeLogTailLines(raw string, maxLines int) []string {
	lines := extractCleanTailLines(raw, maxLines)
	if len(lines) == 0 {
		return nil
	}
	kept, total := make([]string, 0, len(lines)), 0
	for i := len(lines) - 1; i >= 0; i-- {
		line := truncateUTF8(lines[i], maxErrorDetailBytes, false)
		add := len(line)
		if len(kept) > 0 {
			add++
		}
		if total+add > maxLogTailSummaryBytes {
			break
		}
		kept, total = append(kept, line), total+add
	}
	slices.Reverse(kept)
	return kept
}
