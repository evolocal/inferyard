package core

import (
	"strings"
	"time"
)

func recordChatFirstOutput(metrics *ChatTurnMetrics, startedAt time.Time, nonStreamJSON bool, thinkChunk, contentChunk string) {
	if metrics == nil || nonStreamJSON {
		return
	}
	ms := max(int64(1), time.Since(startedAt).Milliseconds())
	if metrics.TTFTMs == nil {
		metrics.TTFTMs = ptr(ms)
	}
	if strings.TrimSpace(contentChunk) != "" && metrics.FirstAnswerMs == nil {
		metrics.FirstAnswerMs = ptr(ms)
	}
}
