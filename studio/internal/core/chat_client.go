package core

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"inferyard/studio/internal/inferyard"
)

const (
	chatMaxSSELineBytes  = 2 * 1024 * 1024
	chatMaxErrorBodySize = 240
)

func buildChatRequestPayload(req ChatSendRequest, history []ChatMessage) ([]byte, error) {
	p := normalizeChatParams(req.Params)
	msgs := make([]map[string]string, 0, len(history)+2)
	if sys := strings.TrimSpace(p.SystemPrompt); sys != "" {
		msgs = append(msgs, map[string]string{"role": "system", "content": sys})
	}
	for _, m := range history {
		if (m.Role != "user" && m.Role != "assistant") || strings.TrimSpace(m.Content) == "" {
			continue
		}
		msgs = append(msgs, map[string]string{"role": m.Role, "content": m.Content})
	}
	if prompt := strings.TrimSpace(req.Prompt); prompt != "" {
		msgs = append(msgs, map[string]string{"role": "user", "content": prompt})
	}

	body := map[string]any{
		"model":          strings.TrimSpace(req.Model),
		"messages":       msgs,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
		"temperature":    p.Temperature,
		"top_p":          p.TopP,
		"max_tokens":     p.MaxTokens,
	}
	applyThinkingPayloadParams(body, req.EngineFamily, req.Model, p.ThinkingMode)
	return json.Marshal(body)
}

func applyThinkingPayloadParams(body map[string]any, engineFamily, model string, thinkingOn bool) {
	if inferyard.UsesReasoningEffort(engineFamily) {
		if !thinkingOn {
			body["reasoning_effort"] = "none"
			return
		}
		if strings.Contains(strings.ToLower(model), "qwen4-35b-a3b") {
			body["reasoning_effort"] = "high"
		} else {
			body["reasoning_effort"] = "medium"
		}
		return
	}
	body["chat_template_kwargs"] = map[string]any{"enable_thinking": thinkingOn}
}

func normalizeChatEndpoint(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", fmt.Errorf("chat endpoint is required")
	}
	trimmed = localHealthEndpoint(trimmed)
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("invalid chat endpoint")
	}
	if !strings.HasSuffix(trimmed, "/v1") {
		trimmed += "/v1"
	}
	return trimmed + "/chat/completions", nil
}

type thinkTagSplitter struct {
	inThink bool
	pending string
}

const (
	thinkOpenTag  = "<think>"
	thinkCloseTag = "</think>"
)

func (t *thinkTagSplitter) Feed(chunk string) (thinking, content string) {
	if chunk == "" {
		return "", ""
	}
	s := t.pending + chunk
	t.pending = ""
	var thinkOut, contentOut strings.Builder
	for len(s) > 0 {
		if !t.inThink {
			if idx := strings.Index(s, thinkOpenTag); idx >= 0 {
				contentOut.WriteString(s[:idx])
				s = s[idx+len(thinkOpenTag):]
				t.inThink = true
				continue
			}
			hold := partialTagSuffixLen(s, thinkOpenTag)
			contentOut.WriteString(s[:len(s)-hold])
			t.pending = s[len(s)-hold:]
			break
		}
		if idx := strings.Index(s, thinkCloseTag); idx >= 0 {
			thinkOut.WriteString(s[:idx])
			s = s[idx+len(thinkCloseTag):]
			t.inThink = false
			continue
		}
		hold := partialTagSuffixLen(s, thinkCloseTag)
		thinkOut.WriteString(s[:len(s)-hold])
		t.pending = s[len(s)-hold:]
		break
	}
	return thinkOut.String(), contentOut.String()
}

func (t *thinkTagSplitter) Flush() (thinking, content string) {
	rem := t.pending
	t.pending = ""
	if t.inThink {
		return rem, ""
	}
	return "", rem
}

func partialTagSuffixLen(s, tag string) int {
	maxCheck := min(len(s), len(tag)-1)
	for n := maxCheck; n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}

type sseChatChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
		} `json:"delta"`
		Message struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Timings *struct {
		PromptN            int      `json:"prompt_n"`
		PromptMs           float64  `json:"prompt_ms"`
		PredictedN         int      `json:"predicted_n"`
		PredictedMs        float64  `json:"predicted_ms"`
		PredictedPerSecond *float64 `json:"predicted_per_second"`
	} `json:"timings"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type chatStreamAcc struct {
	startedAt          time.Time
	thinkStartedAt     time.Time
	firstTokenRecorded bool
	sawFinish          bool
	metrics            ChatTurnMetrics
	splitter           thinkTagSplitter
	onDelta            func(ChatStreamDelta)
}

func (a *chatStreamAcc) emit(thinkChunk, contentChunk string) {
	if thinkChunk == "" && contentChunk == "" {
		return
	}
	if !a.firstTokenRecorded {
		a.firstTokenRecorded = true
		ms := max(int64(1), time.Since(a.startedAt).Milliseconds())
		a.metrics.TTFTMs = &ms
	}
	status := ChatStatusStreaming
	if thinkChunk != "" {
		if a.thinkStartedAt.IsZero() {
			a.thinkStartedAt = time.Now()
		}
		a.metrics.ThinkingMs = max(int64(1), time.Since(a.thinkStartedAt).Milliseconds())
		if contentChunk == "" {
			status = ChatStatusThinking
		}
	}
	a.deliverDelta(thinkChunk, contentChunk, status)
}

func (a *chatStreamAcc) deliverDelta(thinkChunk, contentChunk string, status ChatMessageStatus) {
	if (thinkChunk == "" && contentChunk == "") || a.onDelta == nil {
		return
	}
	a.onDelta(ChatStreamDelta{
		Thinking: thinkChunk,
		Content:  contentChunk,
		Status:   status,
		Metrics:  a.metrics.Clone(),
	})
}

func (a *chatStreamAcc) applyUsageAndTimings(ev sseChatChunk) {
	if ev.Usage != nil {
		if ev.Usage.PromptTokens > 0 {
			a.metrics.PromptTokens = ev.Usage.PromptTokens
		}
		if ev.Usage.CompletionTokens > 0 {
			a.metrics.CompletionTokens = ev.Usage.CompletionTokens
		}
	}
	if ev.Timings == nil {
		return
	}
	if ev.Timings.PromptN > 0 && a.metrics.PromptTokens == 0 {
		a.metrics.PromptTokens = ev.Timings.PromptN
	}
	if ev.Timings.PredictedN > 0 && a.metrics.CompletionTokens == 0 {
		a.metrics.CompletionTokens = ev.Timings.PredictedN
	}
	if rate, ok := extractDecodeRate(ev.Timings.PredictedN, ev.Timings.PredictedMs, ev.Timings.PredictedPerSecond); ok {
		a.metrics.DecodeTokPerSec = &rate
	}
}

func extractDecodeRate(predictedN int, predictedMs float64, predictedPerSec *float64) (float64, bool) {
	if predictedN > 0 && predictedMs > 0 {
		rate := float64(predictedN) / (predictedMs / 1000.0)
		return rate, validPositiveRate(rate)
	}
	if predictedPerSec != nil && validPositiveRate(*predictedPerSec) {
		return *predictedPerSec, true
	}
	return 0, false
}

func validPositiveRate(rate float64) bool {
	return !math.IsNaN(rate) && !math.IsInf(rate, 0) && rate > 0
}

func (a *chatStreamAcc) readJSONFallback(body io.Reader) error {
	raw, err := io.ReadAll(io.LimitReader(body, chatMaxSSELineBytes))
	if err != nil {
		return err
	}
	var single sseChatChunk
	if err := json.Unmarshal(raw, &single); err != nil {
		return err
	}
	if single.Error != nil && strings.TrimSpace(single.Error.Message) != "" {
		return fmt.Errorf("%s", strings.TrimSpace(single.Error.Message))
	}
	a.applyUsageAndTimings(single)
	if len(single.Choices) > 0 {
		msg := single.Choices[0].Message
		rc := cmp.Or(msg.ReasoningContent, msg.Reasoning)
		tPart, cPart := a.splitter.Feed(msg.Content)
		ft, fc := a.splitter.Flush()
		// Non-streaming JSON responses arrive atomically; omit unmeasurable TTFT and thinking duration.
		a.deliverDelta(rc+tPart+ft, cPart+fc, ChatStatusStreaming)
	}
	return nil
}

func (a *chatStreamAcc) handleSSEData(data string) error {
	var ev sseChatChunk
	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		return nil
	}
	if ev.Error != nil && strings.TrimSpace(ev.Error.Message) != "" {
		return fmt.Errorf("%s", strings.TrimSpace(ev.Error.Message))
	}
	a.applyUsageAndTimings(ev)
	if len(ev.Choices) > 0 {
		ch := ev.Choices[0]
		if strings.TrimSpace(ch.FinishReason) != "" {
			a.sawFinish = true
		}
		d := ch.Delta
		rc := cmp.Or(d.ReasoningContent, d.Reasoning)
		tPart, cPart := a.splitter.Feed(d.Content)
		a.emit(rc+tPart, cPart)
	}
	return nil
}

func (a *chatStreamAcc) readSSEStream(ctx context.Context, body io.Reader) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), chatMaxSSELineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			a.sawFinish = true
			break
		}
		if err := a.handleSSEData(data); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	ft, fc := a.splitter.Flush()
	a.emit(ft, fc)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !a.sawFinish {
		return errors.New("stream ended unexpectedly before completion")
	}
	return nil
}

func buildChatHTTPRequest(ctx context.Context, req ChatSendRequest, history []ChatMessage) (*http.Request, error) {
	endpoint, err := normalizeChatEndpoint(req.Endpoint)
	if err != nil {
		return nil, err
	}
	payload, err := buildChatRequestPayload(req, history)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	return httpReq, nil
}

func StreamChatCompletion(
	ctx context.Context,
	client *http.Client,
	req ChatSendRequest,
	history []ChatMessage,
	onDelta func(ChatStreamDelta),
) (ChatTurnMetrics, error) {
	httpReq, err := buildChatHTTPRequest(ctx, req, history)
	if err != nil {
		return ChatTurnMetrics{}, err
	}
	if client == nil {
		client = &http.Client{}
	}
	acc := &chatStreamAcc{startedAt: time.Now(), onDelta: onDelta}
	resp, err := client.Do(httpReq)
	if err != nil {
		return ChatTurnMetrics{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024))
		return ChatTurnMetrics{}, fmt.Errorf("%s", extractHTTPErrorMessage(raw, resp.StatusCode))
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		if err := acc.readJSONFallback(resp.Body); err != nil {
			return acc.metrics, err
		}
	} else if err := acc.readSSEStream(ctx, resp.Body); err != nil {
		return acc.metrics, err
	}
	finalizeChatMetrics(&acc.metrics, acc.startedAt)
	return acc.metrics, nil
}

func finalizeChatMetrics(m *ChatTurnMetrics, startedAt time.Time) {
	if m.DecodeTokPerSec == nil && m.CompletionTokens > 0 {
		elapsed := time.Since(startedAt).Seconds()
		if elapsed > 0 {
			rate := float64(m.CompletionTokens) / elapsed
			if !math.IsNaN(rate) && !math.IsInf(rate, 0) && rate > 0 {
				m.OutputThroughputTokPerSec = &rate
			}
		}
	}
}

func extractHTTPErrorMessage(raw []byte, statusCode int) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &parsed) == nil && strings.TrimSpace(parsed.Error.Message) != "" {
		return truncateErrorText(parsed.Error.Message)
	}
	if txt := strings.TrimSpace(string(raw)); txt != "" {
		return truncateErrorText(txt)
	}
	return fmt.Sprintf("HTTP %d", statusCode)
}

func truncateErrorText(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > chatMaxErrorBodySize {
		return s[:chatMaxErrorBodySize] + "…"
	}
	return s
}
