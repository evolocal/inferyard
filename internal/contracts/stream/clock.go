package stream

import "strings"

type Channel string

const (
	ChannelReasoning Channel = "reasoning"
	ChannelContent   Channel = "content"
	ChannelToolCall  Channel = "tool_call"
)

type TimingPolicy struct {
	Streaming            bool
	MarkNonStreaming     bool
	RequireNonWhitespace bool
	ToolCallMarksAnswer  bool
}

type TimingSummary struct {
	StartNS         int64
	EndNS           int64
	TotalMS         *float64
	TTFTMS          *float64
	FirstAnswerMS   *float64
	GenerationMS    *float64
	ClientDecodeTPS *float64
}

type TimingTracker struct {
	sendNS        int64
	policy        TimingPolicy
	firstTokenNS  *int64
	firstAnswerNS *int64
	endNS         int64
}

func NewTimingTracker(sendNS int64, policy TimingPolicy) *TimingTracker {
	return &TimingTracker{
		sendNS: sendNS,
		policy: policy,
	}
}

func (t *TimingTracker) SetStreaming(streaming bool) {
	if t == nil {
		return
	}
	t.policy.Streaming = streaming
}

func (t *TimingTracker) marksTiming() bool {
	return t != nil && (t.policy.Streaming || t.policy.MarkNonStreaming)
}

func (t *TimingTracker) QualifiesText(text string) bool {
	if text == "" {
		return false
	}
	if t != nil && t.policy.RequireNonWhitespace {
		return strings.TrimSpace(text) != ""
	}
	return true
}

func (t *TimingTracker) ObserveText(ch Channel, text string, nowNS int64) bool {
	if !t.QualifiesText(text) {
		return false
	}
	switch ch {
	case ChannelContent:
		t.MarkFirstAnswer(nowNS)
	case ChannelReasoning:
		t.MarkFirstToken(nowNS)
	case ChannelToolCall:
		t.ObserveToolCall(nowNS)
	}
	return true
}

func (t *TimingTracker) ObserveToolCall(nowNS int64) {
	if t == nil {
		return
	}
	if t.policy.ToolCallMarksAnswer {
		t.MarkFirstAnswer(nowNS)
		return
	}
	t.MarkFirstToken(nowNS)
}

func (t *TimingTracker) MarkFirstToken(nowNS int64) {
	if !t.marksTiming() {
		return
	}
	if t.firstTokenNS == nil {
		t.firstTokenNS = int64Ptr(nowNS)
	}
}

func (t *TimingTracker) MarkFirstAnswer(nowNS int64) {
	if !t.marksTiming() {
		return
	}
	if t.firstTokenNS == nil {
		t.firstTokenNS = int64Ptr(nowNS)
	}
	if t.firstAnswerNS == nil {
		t.firstAnswerNS = int64Ptr(nowNS)
	}
}

func (t *TimingTracker) MarkEnd(nowNS int64) {
	if t == nil {
		return
	}
	if t.endNS == 0 {
		t.endNS = nowNS
	}
}

func (t *TimingTracker) SetEnd(nowNS int64) {
	if t == nil {
		return
	}
	t.endNS = nowNS
}

func (t *TimingTracker) SendNS() int64 {
	if t == nil {
		return 0
	}
	return t.sendNS
}

func (t *TimingTracker) FirstTokenNS() *int64 {
	if t == nil {
		return nil
	}
	return cloneInt64Ptr(t.firstTokenNS)
}

func (t *TimingTracker) FirstAnswerNS() *int64 {
	if t == nil {
		return nil
	}
	return cloneInt64Ptr(t.firstAnswerNS)
}

func (t *TimingTracker) EndNS() int64 {
	if t == nil {
		return 0
	}
	return t.endNS
}

func (t *TimingTracker) Finalize(fallbackEndNS int64, completionTokens *int64) TimingSummary {
	var sendNS, endNS int64
	var firstTokenNS, firstAnswerNS *int64
	if t != nil {
		sendNS = t.sendNS
		endNS = t.endNS
		firstTokenNS = t.firstTokenNS
		firstAnswerNS = t.firstAnswerNS
	}
	if endNS == 0 {
		endNS = fallbackEndNS
	}
	if endNS < sendNS {
		endNS = sendNS
	}
	summary := TimingSummary{
		StartNS: sendNS,
		EndNS:   endNS,
		TotalMS: float64Ptr(float64(endNS-sendNS) / 1e6),
	}
	if firstTokenNS != nil {
		summary.TTFTMS = float64Ptr(max(float64(*firstTokenNS-sendNS)/1e6, 0))
		summary.GenerationMS = float64Ptr(max(float64(endNS-*firstTokenNS)/1e6, 0))
	}
	if firstAnswerNS != nil {
		summary.FirstAnswerMS = float64Ptr(max(float64(*firstAnswerNS-sendNS)/1e6, 0))
	}
	if completionTokens != nil && *completionTokens >= 2 && summary.GenerationMS != nil && *summary.GenerationMS > 0 {
		summary.ClientDecodeTPS = float64Ptr(float64(*completionTokens-1) / (*summary.GenerationMS / 1000.0))
	}
	return summary
}

func int64Ptr(v int64) *int64       { return &v }
func float64Ptr(v float64) *float64 { return &v }

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
