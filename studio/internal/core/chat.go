package core

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/studio/internal/inferyard"
	"io"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	ChatStatusDone, ChatStatusThinking, ChatStatusStreaming, ChatStatusStopped, ChatStatusError ChatMessageStatus = "done", "thinking", "streaming", "stopped", "error"
	chatMaxSSELineBytes, maxChatSessions, chatEmitThrottle, chatDefaultClientIdle                                 = 2 * 1024 * 1024, 100, 45 * time.Millisecond, 30 * time.Second
)

type (
	ChatMessageStatus string
	ChatTurnMetrics   struct {
		TTFTMs                    *int64   `json:"ttft_ms,omitempty"`
		DecodeTokPerSec           *float64 `json:"decode_tok_per_sec,omitempty"`
		OutputThroughputTokPerSec *float64 `json:"output_throughput_tok_per_sec,omitempty"`
		PromptTokens              int      `json:"prompt_tokens,omitempty"`
		CompletionTokens          int      `json:"completion_tokens,omitempty"`
		ThinkingMs                int64    `json:"thinking_ms,omitempty"`
	}
	ChatMessage struct {
		ID          string            `json:"id"`
		Role        string            `json:"role"`
		Content     string            `json:"content"`
		Thinking    string            `json:"thinking,omitempty"`
		Status      ChatMessageStatus `json:"status"`
		ErrorText   string            `json:"error_text,omitempty"`
		Metrics     ChatTurnMetrics   `json:"metrics,omitempty"`
		ModelLabel  string            `json:"model_label,omitempty"`
		EngineLabel string            `json:"engine_label,omitempty"`
		CreatedAt   time.Time         `json:"created_at"`
	}
	ChatParams struct {
		SystemPrompt string  `json:"system_prompt,omitempty"`
		ThinkingMode bool    `json:"thinking_mode"`
		Temperature  float64 `json:"temperature"`
		TopP         float64 `json:"top_p"`
		MaxTokens    int     `json:"max_tokens"`
	}
	ChatSession struct {
		ID        string        `json:"id"`
		Title     string        `json:"title"`
		TargetID  string        `json:"target_id,omitempty"`
		Messages  []ChatMessage `json:"messages,omitempty"`
		Params    ChatParams    `json:"params"`
		UpdatedAt time.Time     `json:"updated_at"`
	}
	ChatSendRequest struct {
		SessionID, TargetID, Endpoint, Model, ModelLabel, EngineLabel, EngineFamily, Prompt string
		Params                                                                              ChatParams
	}
	ChatSnapshot struct {
		Sessions           []ChatSession `json:"sessions"`
		StreamingSessionID string        `json:"streaming_session_id,omitempty"`
		StreamingMessageID string        `json:"streaming_message_id,omitempty"`
		Seq                uint64        `json:"seq"`
	}
	ChatStreamDelta struct {
		Thinking, Content string
		Status            ChatMessageStatus
		Metrics           ChatTurnMetrics
	}
	thinkTagSplitter struct {
		inThink bool
		pending string
	}
	sseChatMsg struct {
		Content          string            `json:"content"`
		ReasoningContent string            `json:"reasoning_content"`
		Reasoning        string            `json:"reasoning"`
		ToolCalls        []json.RawMessage `json:"tool_calls"`
	}
	sseChatChunk struct {
		Choices []struct {
			Delta, Message sseChatMsg
			FinishReason   string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
		Timings *struct {
			PromptN            int      `json:"prompt_n"`
			PredictedN         int      `json:"predicted_n"`
			PredictedMs        float64  `json:"predicted_ms"`
			PredictedPerSecond *float64 `json:"predicted_per_second"`
		} `json:"timings"`
		Error  json.RawMessage `json:"error"`
		Detail json.RawMessage `json:"detail"`
	}
	chatStore struct {
		service                                *Service
		hasDB, pendingEmit, loaded             bool
		client                                 *http.Client
		mu                                     sync.Mutex
		sessions                               []ChatSession
		streamingSessionID, streamingMessageID string
		streamSeq, seq                         uint64
		streamCancel                           context.CancelFunc
		lastEmit                               time.Time
		flushTimer                             *time.Timer
	}
)

func (m ChatTurnMetrics) Clone() ChatTurnMetrics { return clone(m) }
func (m ChatMessage) Clone() ChatMessage         { return clone(m) }
func (s ChatSession) Clone() ChatSession         { return clone(s) }
func DefaultChatParams() ChatParams              { return ChatParams{Temperature: 0.7, TopP: 0.9, MaxTokens: 2048} }
func validPositiveRate(r float64) bool           { return !math.IsNaN(r) && !math.IsInf(r, 0) && r > 0 }
func truncateErrorText(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 240 {
		return string(r[:240]) + "…"
	}
	return s
}
func normalizeChatParams(p ChatParams) ChatParams {
	tempInvalid := math.IsNaN(p.Temperature) || math.IsInf(p.Temperature, 0) || p.Temperature < 0 || p.Temperature > 2
	topPInvalid := math.IsNaN(p.TopP) || math.IsInf(p.TopP, 0) || p.TopP <= 0 || p.TopP > 1
	return ChatParams{
		SystemPrompt: p.SystemPrompt,
		ThinkingMode: p.ThinkingMode,
		Temperature:  pick(tempInvalid, 0.7, p.Temperature),
		TopP:         pick(topPInvalid, 0.9, p.TopP),
		MaxTokens:    pick(p.MaxTokens < 64 || p.MaxTokens > 65536, 2048, p.MaxTokens),
	}
}
func extractJSONErrorText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("false")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		Message string `json:"message"`
		Detail  string `json:"detail"`
		Error   string `json:"error"`
		Code    any    `json:"code"`
		Type    string `json:"type"`
	}
	if json.Unmarshal(trimmed, &obj) == nil {
		if msg := cmp.Or(strings.TrimSpace(obj.Message), strings.TrimSpace(obj.Detail), strings.TrimSpace(obj.Error)); msg != "" {
			return msg
		}
		var parts []string
		if t := strings.TrimSpace(obj.Type); t != "" {
			parts = append(parts, t)
		}
		if obj.Code != nil {
			if c := strings.TrimSpace(fmt.Sprint(obj.Code)); c != "" && c != "<nil>" {
				parts = append(parts, c)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, ": ")
		}
	}
	if string(trimmed) == "{}" || string(trimmed) == "[]" {
		return ""
	}
	return string(trimmed)
}
func (t *thinkTagSplitter) Feed(chunk string) (string, string) {
	s := t.pending + chunk
	t.pending = ""
	var thinkOut, contentOut strings.Builder
	for len(s) > 0 {
		tag, dst := pickStr(t.inThink, "</think>", "<think>"), pick(t.inThink, &thinkOut, &contentOut)
		if idx := strings.Index(s, tag); idx >= 0 {
			dst.WriteString(s[:idx])
			s, t.inThink = s[idx+len(tag):], !t.inThink
			continue
		}
		hold := 0
		for n := min(len(s), len(tag)-1); n > 0 && hold == 0; n-- {
			hold = pick(strings.HasSuffix(s, tag[:n]), n, 0)
		}
		dst.WriteString(s[:len(s)-hold])
		t.pending = s[len(s)-hold:]
		break
	}
	return thinkOut.String(), contentOut.String()
}
func (t *thinkTagSplitter) Flush() (string, string) {
	rem := t.pending
	t.pending = ""
	return pickStr(t.inThink, rem, ""), pickStr(t.inThink, "", rem)
}
func normalizeChatEndpoint(raw string) (string, error) {
	trimmed := localHealthEndpoint(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if parsed, err := url.Parse(trimmed); trimmed == "" || err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New(pickStr(strings.TrimSpace(raw) == "", "chat endpoint is required", "invalid chat endpoint"))
	}
	return strings.TrimSuffix(trimmed, "/v1") + "/v1/chat/completions", nil
}

func StreamChatCompletion(ctx context.Context, client *http.Client, req ChatSendRequest, history []ChatMessage, onDelta func(ChatStreamDelta)) (ChatTurnMetrics, error) {
	endpoint, err := normalizeChatEndpoint(req.Endpoint)
	if err != nil {
		return ChatTurnMetrics{}, err
	}
	p, msgs := normalizeChatParams(req.Params), make([]map[string]string, 0, len(history)+2)
	if s := strings.TrimSpace(p.SystemPrompt); s != "" {
		msgs = append(msgs, map[string]string{"role": "system", "content": s})
	}
	for _, m := range history {
		if (m.Role == "user" || m.Role == "assistant") && strings.TrimSpace(m.Content) != "" {
			msgs = append(msgs, map[string]string{"role": m.Role, "content": m.Content})
		}
	}
	if u := strings.TrimSpace(req.Prompt); u != "" {
		msgs = append(msgs, map[string]string{"role": "user", "content": u})
	}
	payload := map[string]any{"model": strings.TrimSpace(req.Model), "messages": msgs, "stream": true, "stream_options": map[string]any{"include_usage": true}, "temperature": p.Temperature, "top_p": p.TopP, "max_tokens": p.MaxTokens}
	if inferyard.UsesReasoningEffort(req.EngineFamily) {
		payload["reasoning_effort"] = pickStr(!p.ThinkingMode, "none", pickStr(strings.Contains(strings.ToLower(req.Model), "qwen4-35b-a3b"), "high", "medium"))
	} else {
		payload["chat_template_kwargs"] = map[string]any{"enable_thinking": p.ThinkingMode}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return ChatTurnMetrics{}, fmt.Errorf("encode chat request: %w", err)
	}
	var resp *http.Response
	if httpReq, rErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body)); rErr != nil {
		return ChatTurnMetrics{}, rErr
	} else {
		httpReq.Header = http.Header{"Content-Type": {"application/json"}, "Accept": {"text/event-stream"}}
		httpClient := client
		if httpClient == nil {
			httpClient = newStreamingHTTPClient()
		}
		resp, err = httpClient.Do(httpReq)
	}
	startedAt := time.Now()
	if err != nil {
		coreLog().Warn("studio_chat_transport_failed", "endpoint", endpoint, "model", strings.TrimSpace(req.Model), "error", err)
		return ChatTurnMetrics{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024))
		var parsed struct {
			Error  json.RawMessage `json:"error"`
			Detail json.RawMessage `json:"detail"`
		}
		_ = json.Unmarshal(raw, &parsed)
		errMsg := truncateErrorText(cmp.Or(extractJSONErrorText(parsed.Error), extractJSONErrorText(parsed.Detail), strings.TrimSpace(string(raw)), fmt.Sprintf("HTTP %d", resp.StatusCode)))
		coreLog().Warn("studio_chat_http_error",
			"endpoint", endpoint,
			"model", strings.TrimSpace(req.Model),
			"http_status", resp.StatusCode,
			"body_bytes", len(raw),
		)
		return ChatTurnMetrics{}, errors.New(errMsg)
	}
	metrics, splitter, thinkStartedAt := ChatTurnMetrics{}, thinkTagSplitter{}, time.Time{}
	firstTokenRecorded, sawFinish, sawOutput, isJSON := false, false, false, strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json")
	emit := func(thinkChunk, contentChunk string) {
		if thinkChunk == "" && contentChunk == "" {
			return
		}
		if !isJSON && !firstTokenRecorded {
			firstTokenRecorded, metrics.TTFTMs = true, ptr(max(int64(1), time.Since(startedAt).Milliseconds()))
		}
		status := ChatStatusStreaming
		if !isJSON && thinkChunk != "" {
			thinkStartedAt = pick(thinkStartedAt.IsZero(), time.Now(), thinkStartedAt)
			metrics.ThinkingMs, status = max(int64(1), time.Since(thinkStartedAt).Milliseconds()), pick(contentChunk == "", ChatStatusThinking, ChatStatusStreaming)
		}
		if onDelta != nil {
			onDelta(ChatStreamDelta{Thinking: thinkChunk, Content: contentChunk, Status: status, Metrics: metrics.Clone()})
		}
	}
	applyChunk := func(ev sseChatChunk) error {
		if errMsg := extractJSONErrorText(ev.Error); errMsg != "" {
			return errors.New(errMsg)
		}
		if len(ev.Choices) == 0 {
			if detailMsg := extractJSONErrorText(ev.Detail); detailMsg != "" {
				return errors.New(detailMsg)
			}
		}
		if ev.Usage != nil {
			metrics.PromptTokens, metrics.CompletionTokens = pick(ev.Usage.PromptTokens > 0, ev.Usage.PromptTokens, metrics.PromptTokens), pick(ev.Usage.CompletionTokens > 0, ev.Usage.CompletionTokens, metrics.CompletionTokens)
		}
		if tm := ev.Timings; tm != nil {
			metrics.PromptTokens, metrics.CompletionTokens = pick(tm.PromptN > 0 && metrics.PromptTokens == 0, tm.PromptN, metrics.PromptTokens), pick(tm.PredictedN > 0 && metrics.CompletionTokens == 0, tm.PredictedN, metrics.CompletionTokens)
			if rate := pick(tm.PredictedN > 0 && tm.PredictedMs > 0, float64(tm.PredictedN)/(tm.PredictedMs/1000.0), 0.0); validPositiveRate(rate) {
				metrics.DecodeTokPerSec = &rate
			} else if tm.PredictedPerSecond != nil && validPositiveRate(*tm.PredictedPerSecond) {
				metrics.DecodeTokPerSec = ptr(*tm.PredictedPerSecond)
			}
		}
		if len(ev.Choices) > 0 {
			ch := ev.Choices[0]
			msg := pick(isJSON, ch.Message, ch.Delta)
			if msg.Content != "" || msg.ReasoningContent != "" || msg.Reasoning != "" || len(msg.ToolCalls) > 0 {
				sawOutput = true
			}
			tPart, cPart := splitter.Feed(msg.Content)
			if isJSON {
				ft, fc := splitter.Flush()
				tPart, cPart = tPart+ft, cPart+fc
			}
			sawFinish = sawFinish || isJSON || strings.TrimSpace(ch.FinishReason) != ""
			emit(cmp.Or(msg.ReasoningContent, msg.Reasoning)+tPart, cPart)
		}
		return nil
	}
	if isJSON {
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, chatMaxSSELineBytes))
		var single sseChatChunk
		if err = cmp.Or(rErr, json.Unmarshal(raw, &single)); err == nil {
			err = applyChunk(single)
			if err == nil && (len(single.Choices) == 0 || !sawOutput) {
				err = errors.New("empty chat completion response")
			}
		}
	} else {
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), chatMaxSSELineBytes)
		var eventData []string
		flushEvent := func() bool {
			if len(eventData) == 0 {
				return true
			}
			data := strings.TrimSpace(strings.Join(eventData, "\n"))
			eventData = eventData[:0]
			if data == "" {
				return true
			}
			if data == "[DONE]" {
				sawFinish = true
				return false
			}
			var ev sseChatChunk
			if uErr := json.Unmarshal([]byte(data), &ev); uErr != nil {
				err = fmt.Errorf("invalid SSE chunk JSON: %w", uErr)
				return false
			}
			if err = applyChunk(ev); err != nil {
				return false
			}
			return true
		}
		for scanner.Scan() {
			line := strings.TrimRight(scanner.Text(), "\r")
			if line == "" {
				if !flushEvent() {
					break
				}
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if raw, ok := strings.CutPrefix(line, "data:"); ok {
				eventData = append(eventData, strings.TrimPrefix(raw, " "))
			}
		}
		if err == nil && ctx.Err() == nil && scanner.Err() == nil && len(eventData) > 0 {
			flushEvent()
		}
		if err = cmp.Or(err, ctx.Err(), scanner.Err()); err == nil {
			ft, fc := splitter.Flush()
			emit(ft, fc)
			if !sawFinish {
				err = errors.New("stream ended unexpectedly before completion")
			} else if !sawOutput {
				err = errors.New("stream completed with empty response")
			}
		}
	}
	if err == nil && metrics.DecodeTokPerSec == nil && metrics.CompletionTokens > 0 {
		if rate := float64(metrics.CompletionTokens) / max(time.Since(startedAt).Seconds(), 0); validPositiveRate(rate) {
			metrics.OutputThroughputTokPerSec = &rate
		}
	}
	return metrics, err
}

func (c *chatStore) stopTimerLocked() {
	if c.flushTimer != nil {
		c.flushTimer.Stop()
		c.flushTimer = nil
	}
}
func (c *chatStore) cancelStreamStateLocked() context.CancelFunc {
	c.stopTimerLocked()
	cancel := c.streamCancel
	c.pendingEmit, c.streamCancel, c.streamingSessionID, c.streamingMessageID = false, nil, "", ""
	c.streamSeq++
	return cancel
}
func (c *chatStore) endStream(reqSeq uint64, sessID, msgID string, status ChatMessageStatus, errText string, metrics *ChatTurnMetrics, emit bool) bool {
	c.mu.Lock()
	if (reqSeq > 0 && c.streamSeq != reqSeq) || (reqSeq == 0 && c.streamingMessageID == "") {
		c.mu.Unlock()
		return false
	}
	sessID, msgID = cmp.Or(sessID, c.streamingSessionID), cmp.Or(msgID, c.streamingMessageID)
	cancel := c.cancelStreamStateLocked()
	if sess, m := c.findMessageLocked(sessID, msgID); sess != nil {
		if m != nil {
			m.Status, m.ErrorText = status, cmp.Or(errText, m.ErrorText)
			if metrics != nil {
				m.Metrics = metrics.Clone()
			}
		}
		sess.UpdatedAt = time.Now().UTC()
		c.persistSessionLocked(*sess, false)
	}
	c.seq++
	emitSeq := c.seq
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.publish(pick(emit, emitSeq, 0), "")
	return true
}
func (c *chatStore) close() { c.endStream(0, "", "", ChatStatusStopped, "", nil, false) }
func (c *chatStore) ensureLoadedLocked() {
	if c.loaded || c.service == nil || !c.hasDB {
		c.loaded = true
		return
	}
	c.loaded = true
	_ = c.service.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		if sessions, err := sdb.loadChatSessions(ctx, maxChatSessions); err == nil {
			c.sessions = sessions
		}
		return nil
	})
	var doc struct{ Sessions []ChatSession }
	if len(c.sessions) == 0 && c.service.settingsPath != "" && readJSONFile(filepath.Join(filepath.Dir(c.service.settingsPath), "chat-sessions.json"), &doc) && len(doc.Sessions) > 0 {
		c.sessions = doc.Sessions[:min(len(doc.Sessions), maxChatSessions)]
	}
}
func (c *chatStore) persistSessionLocked(sess ChatSession, metaOnly bool) {
	if c.service != nil && c.hasDB && strings.TrimSpace(sess.ID) != "" {
		c.sessions = c.sessions[:min(len(c.sessions), maxChatSessions)]
		_ = c.service.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error { return sdb.upsertChatSession(ctx, sess, !metaOnly) })
	}
}
func (c *chatStore) snapshotLocked() ChatSnapshot {
	return ChatSnapshot{Sessions: clone(c.sessions), StreamingSessionID: c.streamingSessionID, StreamingMessageID: c.streamingMessageID, Seq: c.seq}
}
func (c *chatStore) publish(seq uint64, sessionID string) {
	if seq == 0 || c.service == nil || c.service.Bus == nil {
		return
	}
	p := map[string]any{"seq": seq}
	if sessionID != "" {
		p["session_id"], p["delta"] = sessionID, true
	}
	_ = c.service.Bus.Publish("chat.updated", p)
}
func (c *chatStore) sessIdx(id string) int {
	return slices.IndexFunc(c.sessions, func(s ChatSession) bool { return s.ID == id })
}
func (c *chatStore) findMessageLocked(sessID, msgID string) (*ChatSession, *ChatMessage) {
	if idx := c.sessIdx(sessID); idx >= 0 {
		sess := &c.sessions[idx]
		if j := slices.IndexFunc(sess.Messages, func(m ChatMessage) bool { return m.ID == msgID }); j >= 0 {
			return sess, &sess.Messages[j]
		}
		return sess, nil
	}
	return nil, nil
}
func (s *Service) withChat(fn func(*chatStore) (uint64, context.CancelFunc)) {
	if s == nil || s.chat == nil {
		return
	}
	c := s.chat
	c.mu.Lock()
	c.ensureLoadedLocked()
	seq, cancel := fn(c)
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.publish(seq, "")
}
func (s *Service) ChatSnapshot() (snap ChatSnapshot) {
	s.withChat(func(c *chatStore) (uint64, context.CancelFunc) { snap = c.snapshotLocked(); return 0, nil })
	return snap
}
func (s *Service) ChatSessionSnapshot(sessionID string) (sess ChatSession, sSess, sMsg string, seq uint64, ok bool) {
	if strings.TrimSpace(sessionID) != "" {
		s.withChat(func(c *chatStore) (uint64, context.CancelFunc) {
			sSess, sMsg, seq = c.streamingSessionID, c.streamingMessageID, c.seq
			if idx := c.sessIdx(sessionID); idx >= 0 {
				sess, ok = c.sessions[idx].Clone(), true
			}
			return 0, nil
		})
	}
	return
}
func (s *Service) CreateChatSession(targetID string, params ChatParams) (out ChatSession) {
	s.withChat(func(c *chatStore) (uint64, context.CancelFunc) {
		sess := ChatSession{ID: "chat-" + uuid()[:12], TargetID: strings.TrimSpace(targetID), Params: normalizeChatParams(params), UpdatedAt: time.Now().UTC()}
		c.sessions = append([]ChatSession{sess}, c.sessions...)
		c.seq++
		c.persistSessionLocked(sess, true)
		out = sess.Clone()
		return c.seq, nil
	})
	return out
}
func (s *Service) mutateSession(id, mode, targetID string, params *ChatParams) (updated ChatSession, ok bool) {
	s.withChat(func(c *chatStore) (uint64, context.CancelFunc) {
		idx := c.sessIdx(id)
		if idx < 0 {
			return 0, nil
		}
		var cancel context.CancelFunc
		if mode == "params" || mode == "target" {
			if params != nil {
				c.sessions[idx].Params = normalizeChatParams(*params)
			} else {
				c.sessions[idx].TargetID = strings.TrimSpace(targetID)
			}
			c.persistSessionLocked(c.sessions[idx], true)
		} else {
			if c.streamingSessionID == id {
				cancel = c.cancelStreamStateLocked()
			}
			if mode == "delete" {
				c.sessions = slices.Delete(c.sessions, idx, idx+1)
				if c.hasDB {
					_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
						return sdb.execWrite(ctx, `DELETE FROM chat_sessions WHERE session_id = ?;`, id)
					})
				}
			} else {
				c.sessions[idx].Messages, c.sessions[idx].Title, c.sessions[idx].UpdatedAt = nil, "", time.Now().UTC()
				c.persistSessionLocked(c.sessions[idx], false)
			}
		}
		c.seq++
		ok = true
		if mode != "delete" {
			updated = c.sessions[idx].Clone()
		}
		return c.seq, cancel
	})
	return updated, ok
}
func (s *Service) UpdateChatSessionParams(id string, p ChatParams) (ChatSession, bool) {
	return s.mutateSession(id, "params", "", &p)
}
func (s *Service) UpdateChatSessionTarget(id, t string) (ChatSession, bool) {
	return s.mutateSession(id, "target", t, nil)
}
func (s *Service) DeleteChatSession(id string) bool {
	_, ok := s.mutateSession(id, "delete", "", nil)
	return ok
}
func (s *Service) ClearChatSession(id string) bool {
	_, ok := s.mutateSession(id, "clear", "", nil)
	return ok
}
func (s *Service) StopChatStream() bool {
	return s != nil && s.chat != nil && s.chat.endStream(0, "", "", ChatStatusStopped, "", nil, true)
}
func (s *Service) SendChatMessage(r ChatSendRequest) (ChatSnapshot, *ApiError) {
	return s.startChatTurn(r, "", false)
}
func (s *Service) EditAndResendChatMessage(id, msg string, r ChatSendRequest) (ChatSnapshot, *ApiError) {
	r.SessionID = id
	return s.startChatTurn(r, msg, false)
}
func (s *Service) RegenerateChatMessage(id string, r ChatSendRequest) (ChatSnapshot, *ApiError) {
	r.SessionID = id
	return s.startChatTurn(r, "", true)
}

func (s *Service) startChatTurn(req ChatSendRequest, editMsgID string, regenerate bool) (snap ChatSnapshot, apiErr *ApiError) {
	if s == nil || s.chat == nil {
		return ChatSnapshot{}, Err("internal_error")
	}
	if _, err := normalizeChatEndpoint(req.Endpoint); err != nil {
		return ChatSnapshot{}, &ApiError{Code: "invalid_request", Message: err.Error()}
	}
	var launch func()
	s.withChat(func(c *chatStore) (uint64, context.CancelFunc) {
		fail := func(code, msg string) (uint64, context.CancelFunc) {
			snap, apiErr = c.snapshotLocked(), &ApiError{Code: code, Message: msg}
			return 0, nil
		}
		if c.streamingMessageID != "" {
			return fail("busy", "chat stream already running")
		}
		idx := c.sessIdx(req.SessionID)
		var existingMsgs []ChatMessage
		if idx >= 0 {
			existingMsgs = c.sessions[idx].Messages
		}
		prompt, editPos, regenLen, lastUserIdx := strings.TrimSpace(req.Prompt), -1, len(existingMsgs), -1
		if editMsgID != "" {
			if editPos = slices.IndexFunc(existingMsgs, func(m ChatMessage) bool { return m.ID == editMsgID }); editPos < 0 {
				return fail("not_found", "message not found")
			}
		} else if regenerate {
			if regenLen > 0 && existingMsgs[regenLen-1].Role == "assistant" {
				regenLen--
			}
			for i := regenLen - 1; i >= 0 && lastUserIdx < 0; i-- {
				if existingMsgs[i].Role == "user" {
					lastUserIdx, prompt = i, strings.TrimSpace(existingMsgs[i].Content)
				}
			}
		}
		if prompt == "" {
			return fail("invalid_request", "prompt is required")
		}
		if idx < 0 {
			c.sessions, idx = append([]ChatSession{{ID: cmp.Or(strings.TrimSpace(req.SessionID), "chat-"+uuid()[:12]), TargetID: strings.TrimSpace(req.TargetID), Params: normalizeChatParams(req.Params), UpdatedAt: time.Now().UTC()}}, c.sessions...), 0
		} else {
			c.sessions[idx].Params, c.sessions[idx].TargetID = normalizeChatParams(req.Params), cmp.Or(strings.TrimSpace(req.TargetID), c.sessions[idx].TargetID)
		}
		sess := &c.sessions[idx]
		if editPos >= 0 {
			sess.Messages = sess.Messages[:editPos]
		} else if regenerate {
			sess.Messages = sess.Messages[:regenLen]
		}
		nowUTC, history := time.Now().UTC(), clone(sess.Messages[:pick(regenerate, max(lastUserIdx, 0), len(sess.Messages))])
		if !regenerate {
			r := []rune(prompt)
			sess.Title = cmp.Or(pickStr(len(sess.Messages) == 0, "", sess.Title), pickStr(len(r) <= 24, prompt, string(r[:min(len(r), 24)])+"…"))
			sess.Messages = append(sess.Messages, ChatMessage{ID: "u-" + uuid()[:12], Role: "user", Content: prompt, Status: ChatStatusDone, CreatedAt: nowUTC})
		}
		msgID := "a-" + uuid()[:12]
		sess.Messages, sess.UpdatedAt = append(sess.Messages, ChatMessage{ID: msgID, Role: "assistant", Status: pick(sess.Params.ThinkingMode, ChatStatusThinking, ChatStatusStreaming), ModelLabel: cmp.Or(strings.TrimSpace(req.ModelLabel), strings.TrimSpace(req.Model)), EngineLabel: strings.TrimSpace(req.EngineLabel), CreatedAt: nowUTC}), nowUTC
		if idx > 0 {
			moved := c.sessions[idx]
			c.sessions = append([]ChatSession{moved}, slices.Delete(c.sessions, idx, idx+1)...)
		}
		sessID, params := c.sessions[0].ID, c.sessions[0].Params
		streamCtx, cancel := context.WithCancel(cmp.Or(s.ctx, context.Background()))
		_ = c.cancelStreamStateLocked()
		seq := c.streamSeq
		c.streamCancel, c.streamingSessionID, c.streamingMessageID, c.lastEmit = cancel, sessID, msgID, time.Now()
		c.seq++
		c.persistSessionLocked(c.sessions[0], false)
		snap, req.SessionID, req.Prompt, req.Params = c.snapshotLocked(), sessID, prompt, params
		launch = func() {
			metrics, err := StreamChatCompletion(streamCtx, c.client, req, history, func(delta ChatStreamDelta) { c.applyDelta(seq, sessID, msgID, delta) })
			status := pick(err == nil, ChatStatusDone, pick(errors.Is(err, context.Canceled), ChatStatusStopped, ChatStatusError))
			c.endStream(seq, sessID, msgID, status, pickStr(status == ChatStatusError, truncateErrorText(fmt.Sprint(err)), ""), &metrics, true)
		}
		return snap.Seq, nil
	})
	if launch != nil {
		go launch()
	}
	return snap, apiErr
}
func (c *chatStore) applyDelta(seq uint64, sessID, msgID string, delta ChatStreamDelta) {
	var emitSeq uint64
	c.mu.Lock()
	if _, m := c.findMessageLocked(sessID, msgID); c.streamSeq == seq && m != nil {
		prevStatus := m.Status
		m.Thinking, m.Content, m.Status, m.Metrics = m.Thinking+delta.Thinking, m.Content+delta.Content, cmp.Or(delta.Status, m.Status), delta.Metrics.Clone()
		c.seq++
		if nowT, elapsed := time.Now(), time.Since(c.lastEmit); prevStatus != m.Status || elapsed >= chatEmitThrottle {
			c.stopTimerLocked()
			c.pendingEmit, c.lastEmit, emitSeq = false, nowT, c.seq
		} else if c.pendingEmit = true; c.flushTimer == nil {
			c.flushTimer = time.AfterFunc(chatEmitThrottle-elapsed, func() {
				eSeq, sID := uint64(0), ""
				c.mu.Lock()
				if c.streamSeq == seq && c.pendingEmit {
					c.pendingEmit, c.flushTimer, c.lastEmit, eSeq, sID = false, nil, time.Now(), c.seq, c.streamingSessionID
				}
				c.mu.Unlock()
				c.publish(eSeq, sID)
			})
		}
	}
	c.mu.Unlock()
	c.publish(emitSeq, sessID)
}
