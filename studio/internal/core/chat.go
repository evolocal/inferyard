package core

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/studio/internal/inferyard"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type ChatMessageStatus string

const (
	ChatStatusDone      ChatMessageStatus = "done"
	ChatStatusThinking  ChatMessageStatus = "thinking"
	ChatStatusStreaming ChatMessageStatus = "streaming"
	ChatStatusStopped   ChatMessageStatus = "stopped"
	ChatStatusError     ChatMessageStatus = "error"

	chatMaxSSELineBytes   = 2 * 1024 * 1024
	chatMaxErrorBodySize  = 240
	maxChatSessions       = 100
	chatEmitThrottle      = 45 * time.Millisecond
	chatTitleMaxRunes     = 24
	chatDefaultClientIdle = 30 * time.Second
	thinkOpenTag          = "<think>"
	thinkCloseTag         = "</think>"
)

type ChatTurnMetrics struct {
	TTFTMs                    *int64   `json:"ttft_ms,omitempty"`
	DecodeTokPerSec           *float64 `json:"decode_tok_per_sec,omitempty"`
	OutputThroughputTokPerSec *float64 `json:"output_throughput_tok_per_sec,omitempty"`
	PromptTokens              int      `json:"prompt_tokens,omitempty"`
	CompletionTokens          int      `json:"completion_tokens,omitempty"`
	ThinkingMs                int64    `json:"thinking_ms,omitempty"`
}

func (m ChatTurnMetrics) Clone() ChatTurnMetrics { return clone(m) }

type ChatMessage struct {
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

func (m ChatMessage) Clone() ChatMessage { return clone(m) }

type ChatParams struct {
	SystemPrompt string  `json:"system_prompt,omitempty"`
	ThinkingMode bool    `json:"thinking_mode"`
	Temperature  float64 `json:"temperature"`
	TopP         float64 `json:"top_p"`
	MaxTokens    int     `json:"max_tokens"`
}

func DefaultChatParams() ChatParams { return ChatParams{Temperature: 0.7, TopP: 0.9, MaxTokens: 2048} }

func normalizeChatParams(p ChatParams) ChatParams {
	if p.Temperature < 0 || p.Temperature > 2 {
		p.Temperature = 0.7
	}
	if p.TopP <= 0 || p.TopP > 1 {
		p.TopP = 0.9
	}
	if p.MaxTokens < 64 || p.MaxTokens > 65536 {
		p.MaxTokens = 2048
	}
	return p
}

type ChatSession struct {
	ID        string        `json:"id"`
	Title     string        `json:"title"`
	TargetID  string        `json:"target_id,omitempty"`
	Messages  []ChatMessage `json:"messages,omitempty"`
	Params    ChatParams    `json:"params"`
	UpdatedAt time.Time     `json:"updated_at"`
}

func (s ChatSession) Clone() ChatSession { return clone(s) }

type ChatSendRequest struct {
	SessionID, TargetID, Endpoint, Model, ModelLabel, EngineLabel, EngineFamily, Prompt string
	Params                                                                              ChatParams
}

type ChatSnapshot struct {
	Sessions           []ChatSession `json:"sessions"`
	StreamingSessionID string        `json:"streaming_session_id,omitempty"`
	StreamingMessageID string        `json:"streaming_message_id,omitempty"`
	Seq                uint64        `json:"seq"`
}

type ChatStreamDelta struct {
	Thinking, Content string
	Status            ChatMessageStatus
	Metrics           ChatTurnMetrics
}

// --- Chat HTTP / SSE client ---

func buildChatRequestPayload(req ChatSendRequest, history []ChatMessage) ([]byte, error) {
	p := normalizeChatParams(req.Params)
	msgs := make([]map[string]string, 0, len(history)+2)
	if sys := strings.TrimSpace(p.SystemPrompt); sys != "" {
		msgs = append(msgs, map[string]string{"role": "system", "content": sys})
	}
	for _, m := range history {
		if (m.Role == "user" || m.Role == "assistant") && strings.TrimSpace(m.Content) != "" {
			msgs = append(msgs, map[string]string{"role": m.Role, "content": m.Content})
		}
	}
	if prompt := strings.TrimSpace(req.Prompt); prompt != "" {
		msgs = append(msgs, map[string]string{"role": "user", "content": prompt})
	}
	body := map[string]any{
		"model": strings.TrimSpace(req.Model), "messages": msgs, "stream": true,
		"stream_options": map[string]any{"include_usage": true},
		"temperature":    p.Temperature, "top_p": p.TopP, "max_tokens": p.MaxTokens,
	}
	if inferyard.UsesReasoningEffort(req.EngineFamily) {
		body["reasoning_effort"] = pickStr(!p.ThinkingMode, "none", pickStr(strings.Contains(strings.ToLower(req.Model), "qwen4-35b-a3b"), "high", "medium"))
	} else {
		body["chat_template_kwargs"] = map[string]any{"enable_thinking": p.ThinkingMode}
	}
	return json.Marshal(body)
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

func (t *thinkTagSplitter) Feed(chunk string) (string, string) {
	if chunk == "" {
		return "", ""
	}
	s := t.pending + chunk
	t.pending = ""
	var thinkOut, contentOut strings.Builder
	for len(s) > 0 {
		tag, dst := thinkOpenTag, &contentOut
		if t.inThink {
			tag, dst = thinkCloseTag, &thinkOut
		}
		if idx := strings.Index(s, tag); idx >= 0 {
			dst.WriteString(s[:idx])
			s = s[idx+len(tag):]
			t.inThink = !t.inThink
			continue
		}
		hold := 0
		for n := min(len(s), len(tag)-1); n > 0; n-- {
			if strings.HasSuffix(s, tag[:n]) {
				hold = n
				break
			}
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
	if t.inThink {
		return rem, ""
	}
	return "", rem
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
	startedAt, thinkStartedAt     time.Time
	firstTokenRecorded, sawFinish bool
	metrics                       ChatTurnMetrics
	splitter                      thinkTagSplitter
	onDelta                       func(ChatStreamDelta)
}

func validPositiveRate(rate float64) bool {
	return !math.IsNaN(rate) && !math.IsInf(rate, 0) && rate > 0
}

func (a *chatStreamAcc) emit(thinkChunk, contentChunk string) {
	if thinkChunk == "" && contentChunk == "" {
		return
	}
	if !a.firstTokenRecorded {
		a.firstTokenRecorded = true
		a.metrics.TTFTMs = ptr(max(int64(1), time.Since(a.startedAt).Milliseconds()))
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
	if a.onDelta != nil {
		a.onDelta(ChatStreamDelta{Thinking: thinkChunk, Content: contentChunk, Status: status, Metrics: a.metrics.Clone()})
	}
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
	if ev.Timings.PredictedN > 0 && ev.Timings.PredictedMs > 0 {
		if rate := float64(ev.Timings.PredictedN) / (ev.Timings.PredictedMs / 1000.0); validPositiveRate(rate) {
			a.metrics.DecodeTokPerSec = &rate
		}
	} else if ev.Timings.PredictedPerSecond != nil && validPositiveRate(*ev.Timings.PredictedPerSecond) {
		a.metrics.DecodeTokPerSec = ptr(*ev.Timings.PredictedPerSecond)
	}
}

func StreamChatCompletion(ctx context.Context, client *http.Client, req ChatSendRequest, history []ChatMessage, onDelta func(ChatStreamDelta)) (ChatTurnMetrics, error) {
	endpoint, err := normalizeChatEndpoint(req.Endpoint)
	if err != nil {
		return ChatTurnMetrics{}, err
	}
	body, err := buildChatRequestPayload(req, history)
	if err != nil {
		return ChatTurnMetrics{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return ChatTurnMetrics{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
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
		var parsed struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		msg := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if json.Unmarshal(raw, &parsed) == nil && strings.TrimSpace(parsed.Error.Message) != "" {
			msg = truncateErrorText(parsed.Error.Message)
		} else if txt := strings.TrimSpace(string(raw)); txt != "" {
			msg = truncateErrorText(txt)
		}
		return ChatTurnMetrics{}, errors.New(msg)
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, chatMaxSSELineBytes))
		if err != nil {
			return acc.metrics, err
		}
		var single sseChatChunk
		if err := json.Unmarshal(raw, &single); err != nil {
			return acc.metrics, err
		}
		if single.Error != nil && strings.TrimSpace(single.Error.Message) != "" {
			return acc.metrics, fmt.Errorf("%s", strings.TrimSpace(single.Error.Message))
		}
		acc.applyUsageAndTimings(single)
		if len(single.Choices) > 0 {
			msg := single.Choices[0].Message
			tPart, cPart := acc.splitter.Feed(msg.Content)
			ft, fc := acc.splitter.Flush()
			think, content := cmp.Or(msg.ReasoningContent, msg.Reasoning)+tPart+ft, cPart+fc
			if (think != "" || content != "") && acc.onDelta != nil {
				acc.onDelta(ChatStreamDelta{Thinking: think, Content: content, Status: ChatStatusStreaming, Metrics: acc.metrics.Clone()})
			}
		}
	} else {
		scanner := bufio.NewScanner(resp.Body)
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
				acc.sawFinish = true
				break
			}
			var ev sseChatChunk
			if json.Unmarshal([]byte(data), &ev) != nil {
				continue
			}
			if ev.Error != nil && strings.TrimSpace(ev.Error.Message) != "" {
				return acc.metrics, fmt.Errorf("%s", strings.TrimSpace(ev.Error.Message))
			}
			acc.applyUsageAndTimings(ev)
			if len(ev.Choices) > 0 {
				ch := ev.Choices[0]
				if strings.TrimSpace(ch.FinishReason) != "" {
					acc.sawFinish = true
				}
				tPart, cPart := acc.splitter.Feed(ch.Delta.Content)
				acc.emit(cmp.Or(ch.Delta.ReasoningContent, ch.Delta.Reasoning)+tPart, cPart)
			}
		}
		if err := scanner.Err(); err != nil {
			if ctx.Err() != nil {
				return acc.metrics, ctx.Err()
			}
			return acc.metrics, err
		}
		ft, fc := acc.splitter.Flush()
		acc.emit(ft, fc)
		if ctx.Err() != nil {
			return acc.metrics, ctx.Err()
		}
		if !acc.sawFinish {
			return acc.metrics, errors.New("stream ended unexpectedly before completion")
		}
	}
	if acc.metrics.DecodeTokPerSec == nil && acc.metrics.CompletionTokens > 0 {
		if elapsed := time.Since(acc.startedAt).Seconds(); elapsed > 0 {
			if rate := float64(acc.metrics.CompletionTokens) / elapsed; validPositiveRate(rate) {
				acc.metrics.OutputThroughputTokPerSec = &rate
			}
		}
	}
	return acc.metrics, nil
}

func truncateErrorText(s string) string {
	s = strings.TrimSpace(s)
	return pickStr(len(s) > chatMaxErrorBodySize, s[:min(len(s), chatMaxErrorBodySize)]+"…", s)
}

// --- Chat Store (studio.db single source of truth) ---

type chatStore struct {
	service *Service
	hasDB   bool
	client  *http.Client

	mu                                     sync.Mutex
	sessions                               []ChatSession
	streamingSessionID, streamingMessageID string
	streamThinkingBuf, streamContentBuf    strings.Builder
	streamDirty, pendingEmit, loaded       bool
	streamSeq, seq                         uint64
	streamCancel                           context.CancelFunc
	lastEmit                               time.Time
	flushTimer                             *time.Timer
}

func (c *chatStore) stopFlushTimerLocked() {
	if c.flushTimer != nil {
		c.flushTimer.Stop()
		c.flushTimer = nil
	}
	c.pendingEmit = false
}

func (c *chatStore) resetStreamBuffersLocked() {
	c.streamThinkingBuf.Reset()
	c.streamContentBuf.Reset()
	c.streamDirty = false
}

func (c *chatStore) syncStreamBuffersLocked() {
	if !c.streamDirty || c.streamingSessionID == "" || c.streamingMessageID == "" {
		return
	}
	if _, m := c.findMessageLocked(c.streamingSessionID, c.streamingMessageID); m != nil {
		m.Thinking, m.Content = c.streamThinkingBuf.String(), c.streamContentBuf.String()
	}
	c.streamDirty = false
}

func (c *chatStore) cancelStreamStateLocked() context.CancelFunc {
	c.resetStreamBuffersLocked()
	c.stopFlushTimerLocked()
	cancel := c.streamCancel
	c.streamCancel = nil
	c.streamSeq++
	c.streamingSessionID, c.streamingMessageID = "", ""
	return cancel
}

func (c *chatStore) stopActiveStreamLocked() (context.CancelFunc, uint64, bool) {
	if c.streamingMessageID == "" {
		return nil, 0, false
	}
	c.syncStreamBuffersLocked()
	sessID, msgID := c.streamingSessionID, c.streamingMessageID
	cancel := c.cancelStreamStateLocked()
	if idx := c.findSessionIdxLocked(sessID); idx >= 0 {
		for j := range c.sessions[idx].Messages {
			if c.sessions[idx].Messages[j].ID == msgID {
				c.sessions[idx].Messages[j].Status = ChatStatusStopped
				break
			}
		}
		c.sessions[idx].UpdatedAt = time.Now().UTC()
		c.persistSessionLocked(c.sessions[idx], false)
	}
	c.seq++
	return cancel, c.seq, true
}

func (c *chatStore) close() {
	c.mu.Lock()
	cancel, _, _ := c.stopActiveStreamLocked()
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *chatStore) ensureLoadedLocked() {
	if c.loaded {
		return
	}
	c.loaded = true
	if c.service == nil || !c.hasDB {
		return
	}
	_ = c.service.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		if sessions, err := sdb.loadChatSessions(ctx, maxChatSessions); err == nil {
			c.sessions = sessions
		}
		return nil
	})
	if len(c.sessions) == 0 && c.service.settingsPath != "" {
		if raw, err := os.ReadFile(filepath.Join(filepath.Dir(c.service.settingsPath), "chat-sessions.json")); err == nil {
			var doc struct {
				Sessions []ChatSession `json:"sessions"`
			}
			if json.Unmarshal(raw, &doc) == nil && len(doc.Sessions) > 0 {
				c.sessions = doc.Sessions[:min(len(doc.Sessions), maxChatSessions)]
			}
		}
	}
}

func (c *chatStore) persistSessionLocked(sess ChatSession, metaOnly bool) {
	if !metaOnly {
		c.syncStreamBuffersLocked()
	}
	if c.service == nil || !c.hasDB || strings.TrimSpace(sess.ID) == "" {
		return
	}
	if len(c.sessions) > maxChatSessions {
		c.sessions = c.sessions[:maxChatSessions]
	}
	_ = c.service.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
		return sdb.upsertChatSession(ctx, sess, !metaOnly)
	})
}

func (c *chatStore) snapshotLocked() ChatSnapshot {
	c.syncStreamBuffersLocked()
	return ChatSnapshot{Sessions: clone(c.sessions), StreamingSessionID: c.streamingSessionID, StreamingMessageID: c.streamingMessageID, Seq: c.seq}
}

func (c *chatStore) publish(seq uint64, sessionID string) {
	if c.service != nil && c.service.Bus != nil {
		payload := map[string]any{"seq": seq}
		if sessionID != "" {
			payload["session_id"], payload["delta"] = sessionID, true
		}
		_ = c.service.Bus.Publish("chat.updated", payload)
	}
}

func (c *chatStore) findSessionIdxLocked(id string) int {
	return slices.IndexFunc(c.sessions, func(s ChatSession) bool { return s.ID == id })
}

func (c *chatStore) findMessageLocked(sessID, msgID string) (*ChatSession, *ChatMessage) {
	idx := c.findSessionIdxLocked(sessID)
	if idx < 0 {
		return nil, nil
	}
	sess := &c.sessions[idx]
	if j := slices.IndexFunc(sess.Messages, func(m ChatMessage) bool { return m.ID == msgID }); j >= 0 {
		return sess, &sess.Messages[j]
	}
	return sess, nil
}

func newChatRandomID(prefix string) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return prefix + "-" + hex.EncodeToString(buf[:])
}

func (s *Service) ChatSnapshot() ChatSnapshot {
	if s == nil || s.chat == nil {
		return ChatSnapshot{}
	}
	s.chat.mu.Lock()
	defer s.chat.mu.Unlock()
	s.chat.ensureLoadedLocked()
	return s.chat.snapshotLocked()
}

func (s *Service) ChatSessionSnapshot(sessionID string) (ChatSession, string, string, uint64, bool) {
	if s == nil || s.chat == nil || strings.TrimSpace(sessionID) == "" {
		return ChatSession{}, "", "", 0, false
	}
	s.chat.mu.Lock()
	defer s.chat.mu.Unlock()
	s.chat.ensureLoadedLocked()
	s.chat.syncStreamBuffersLocked()
	idx := s.chat.findSessionIdxLocked(sessionID)
	if idx < 0 {
		return ChatSession{}, s.chat.streamingSessionID, s.chat.streamingMessageID, s.chat.seq, false
	}
	return s.chat.sessions[idx].Clone(), s.chat.streamingSessionID, s.chat.streamingMessageID, s.chat.seq, true
}

func (s *Service) CreateChatSession(targetID string, params ChatParams) ChatSession {
	if s == nil || s.chat == nil {
		return ChatSession{}
	}
	s.chat.mu.Lock()
	s.chat.ensureLoadedLocked()
	sess := ChatSession{ID: newChatRandomID("chat"), TargetID: strings.TrimSpace(targetID), Params: normalizeChatParams(params), UpdatedAt: time.Now().UTC()}
	s.chat.sessions = append([]ChatSession{sess}, s.chat.sessions...)
	s.chat.seq++
	seq := s.chat.seq
	s.chat.persistSessionLocked(sess, true)
	s.chat.mu.Unlock()
	s.chat.publish(seq, "")
	return sess.Clone()
}

func (s *Service) UpdateChatSessionParams(sessionID string, params ChatParams) (ChatSession, bool) {
	return s.mutateChatSessionMeta(sessionID, func(sess *ChatSession) { sess.Params = normalizeChatParams(params) })
}

func (s *Service) UpdateChatSessionTarget(sessionID, targetID string) (ChatSession, bool) {
	return s.mutateChatSessionMeta(sessionID, func(sess *ChatSession) { sess.TargetID = strings.TrimSpace(targetID) })
}

func (s *Service) mutateChatSessionMeta(sessionID string, fn func(*ChatSession)) (ChatSession, bool) {
	if s == nil || s.chat == nil {
		return ChatSession{}, false
	}
	s.chat.mu.Lock()
	s.chat.ensureLoadedLocked()
	idx := s.chat.findSessionIdxLocked(sessionID)
	if idx < 0 {
		s.chat.mu.Unlock()
		return ChatSession{}, false
	}
	fn(&s.chat.sessions[idx])
	s.chat.seq++
	seq := s.chat.seq
	s.chat.persistSessionLocked(s.chat.sessions[idx], true)
	updated := s.chat.sessions[idx].Clone()
	s.chat.mu.Unlock()
	s.chat.publish(seq, "")
	return updated, true
}

func (s *Service) resetOrRemoveChatSession(sessionID string, deleteSession bool) bool {
	if s == nil || s.chat == nil {
		return false
	}
	var cancel context.CancelFunc
	s.chat.mu.Lock()
	s.chat.ensureLoadedLocked()
	idx := s.chat.findSessionIdxLocked(sessionID)
	if idx < 0 {
		s.chat.mu.Unlock()
		return false
	}
	if s.chat.streamingSessionID == sessionID {
		cancel = s.chat.cancelStreamStateLocked()
	}
	if deleteSession {
		s.chat.sessions = slices.Delete(s.chat.sessions, idx, idx+1)
	} else {
		s.chat.sessions[idx].Messages, s.chat.sessions[idx].Title, s.chat.sessions[idx].UpdatedAt = nil, "", time.Now().UTC()
	}
	s.chat.seq++
	seq := s.chat.seq
	if s.chat.hasDB {
		_ = s.withStudioDB(!deleteSession, func(ctx context.Context, sdb *studioDB) error {
			if deleteSession {
				return sdb.execWrite(ctx, `DELETE FROM chat_sessions WHERE session_id = ?;`, sessionID)
			}
			return sdb.writeTx(ctx, func(tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE session_id = ?;`, sessionID); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, `UPDATE chat_sessions SET title = '', updated_at = ? WHERE session_id = ?;`, formatTimeUTC(s.chat.sessions[idx].UpdatedAt), sessionID)
				return err
			})
		})
	}
	s.chat.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.chat.publish(seq, "")
	return true
}

func (s *Service) DeleteChatSession(sessionID string) bool {
	return s.resetOrRemoveChatSession(sessionID, true)
}
func (s *Service) ClearChatSession(sessionID string) bool {
	return s.resetOrRemoveChatSession(sessionID, false)
}

func (s *Service) StopChatStream() bool {
	if s == nil || s.chat == nil {
		return false
	}
	s.chat.mu.Lock()
	cancel, seq, ok := s.chat.stopActiveStreamLocked()
	s.chat.mu.Unlock()
	if !ok {
		return false
	}
	if cancel != nil {
		cancel()
	}
	s.chat.publish(seq, "")
	return true
}

func (s *Service) SendChatMessage(req ChatSendRequest) (ChatSnapshot, *ApiError) {
	return s.startChatTurn(req, "", false)
}

func (s *Service) EditAndResendChatMessage(sessionID, msgID string, req ChatSendRequest) (ChatSnapshot, *ApiError) {
	req.SessionID = sessionID
	return s.startChatTurn(req, msgID, false)
}

func (s *Service) RegenerateChatMessage(sessionID string, req ChatSendRequest) (ChatSnapshot, *ApiError) {
	req.SessionID = sessionID
	return s.startChatTurn(req, "", true)
}

func (s *Service) startChatTurn(req ChatSendRequest, editMsgID string, regenerate bool) (ChatSnapshot, *ApiError) {
	if s == nil || s.chat == nil {
		return ChatSnapshot{}, Err("internal_error")
	}
	if _, err := normalizeChatEndpoint(req.Endpoint); err != nil {
		return ChatSnapshot{}, &ApiError{Code: "invalid_request", Message: err.Error()}
	}
	c := s.chat
	c.mu.Lock()
	c.ensureLoadedLocked()
	if c.streamingMessageID != "" {
		snap := c.snapshotLocked()
		c.mu.Unlock()
		return snap, &ApiError{Code: "busy", Message: "chat stream already running"}
	}
	idx := c.findSessionIdxLocked(req.SessionID)
	if idx < 0 {
		c.sessions = append([]ChatSession{{
			ID:       cmp.Or(strings.TrimSpace(req.SessionID), newChatRandomID("chat")),
			TargetID: strings.TrimSpace(req.TargetID), Params: normalizeChatParams(req.Params), UpdatedAt: time.Now().UTC(),
		}}, c.sessions...)
		idx = 0
	} else {
		c.sessions[idx].Params = normalizeChatParams(req.Params)
		if tid := strings.TrimSpace(req.TargetID); tid != "" {
			c.sessions[idx].TargetID = tid
		}
	}
	sess := &c.sessions[idx]
	prompt := strings.TrimSpace(req.Prompt)
	lastUserIdx := -1
	if editMsgID != "" {
		if pos := slices.IndexFunc(sess.Messages, func(m ChatMessage) bool { return m.ID == editMsgID }); pos >= 0 {
			sess.Messages = sess.Messages[:pos]
		} else {
			snap := c.snapshotLocked()
			c.mu.Unlock()
			return snap, &ApiError{Code: "not_found", Message: "message not found"}
		}
	} else if regenerate {
		if n := len(sess.Messages); n > 0 && sess.Messages[n-1].Role == "assistant" {
			sess.Messages = sess.Messages[:n-1]
		}
		for i := len(sess.Messages) - 1; i >= 0; i-- {
			if sess.Messages[i].Role == "user" {
				lastUserIdx, prompt = i, strings.TrimSpace(sess.Messages[i].Content)
				break
			}
		}
	}
	if prompt == "" {
		snap := c.snapshotLocked()
		c.mu.Unlock()
		return snap, &ApiError{Code: "invalid_request", Message: "prompt is required"}
	}
	nowUTC := time.Now().UTC()
	var history []ChatMessage
	if regenerate {
		if lastUserIdx > 0 {
			history = clone(sess.Messages[:lastUserIdx])
		}
	} else {
		history = clone(sess.Messages)
		if len(sess.Messages) == 0 || sess.Title == "" {
			if runes := []rune(prompt); len(runes) <= chatTitleMaxRunes {
				sess.Title = prompt
			} else {
				sess.Title = string(runes[:chatTitleMaxRunes]) + "…"
			}
		}
		sess.Messages = append(sess.Messages, ChatMessage{ID: newChatRandomID("u"), Role: "user", Content: prompt, Status: ChatStatusDone, CreatedAt: nowUTC})
	}
	msgID := newChatRandomID("a")
	sess.Messages = append(sess.Messages, ChatMessage{
		ID: msgID, Role: "assistant", Status: pick(sess.Params.ThinkingMode, ChatStatusThinking, ChatStatusStreaming),
		ModelLabel:  cmp.Or(strings.TrimSpace(req.ModelLabel), strings.TrimSpace(req.Model)),
		EngineLabel: strings.TrimSpace(req.EngineLabel), CreatedAt: nowUTC,
	})
	sess.UpdatedAt = nowUTC
	if idx > 0 {
		moved := c.sessions[idx]
		copy(c.sessions[1:idx+1], c.sessions[0:idx])
		c.sessions[0] = moved
	}
	sessID, params := c.sessions[0].ID, c.sessions[0].Params
	streamCtx, cancel := context.WithCancel(cmp.Or(s.ctx, context.Background()))
	c.resetStreamBuffersLocked()
	c.stopFlushTimerLocked()
	c.streamSeq++
	seq := c.streamSeq
	c.streamCancel, c.streamingSessionID, c.streamingMessageID = cancel, sessID, msgID
	c.seq++
	c.lastEmit = time.Now()
	c.persistSessionLocked(c.sessions[0], false)
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snap.Seq, "")

	reqCopy := req
	reqCopy.SessionID, reqCopy.Prompt, reqCopy.Params = sessID, prompt, params
	go func() {
		metrics, err := StreamChatCompletion(streamCtx, c.client, reqCopy, history, func(delta ChatStreamDelta) {
			c.applyDelta(seq, sessID, msgID, delta)
		})
		c.finishStream(seq, sessID, msgID, metrics, err)
	}()
	return snap, nil
}

func (c *chatStore) applyDelta(seq uint64, sessID, msgID string, delta ChatStreamDelta) {
	var emitSeq uint64
	shouldEmit := false
	c.mu.Lock()
	if c.streamSeq == seq {
		if _, m := c.findMessageLocked(sessID, msgID); m != nil {
			prevStatus := m.Status
			if delta.Thinking != "" {
				c.streamThinkingBuf.WriteString(delta.Thinking)
				c.streamDirty = true
			}
			if delta.Content != "" {
				c.streamContentBuf.WriteString(delta.Content)
				c.streamDirty = true
			}
			m.Status, m.Metrics = cmp.Or(delta.Status, m.Status), delta.Metrics.Clone()
			c.seq++
			nowT := time.Now()
			if elapsed := nowT.Sub(c.lastEmit); prevStatus != m.Status || elapsed >= chatEmitThrottle {
				c.syncStreamBuffersLocked()
				c.stopFlushTimerLocked()
				c.lastEmit, emitSeq, shouldEmit = nowT, c.seq, true
			} else {
				c.pendingEmit = true
				if c.flushTimer == nil {
					c.flushTimer = time.AfterFunc(chatEmitThrottle-elapsed, func() {
						var eSeq uint64
						var sID string
						c.mu.Lock()
						if c.streamSeq == seq && c.pendingEmit {
							c.syncStreamBuffersLocked()
							c.pendingEmit, c.flushTimer, c.lastEmit, eSeq, sID = false, nil, time.Now(), c.seq, c.streamingSessionID
						}
						c.mu.Unlock()
						if sID != "" {
							c.publish(eSeq, sID)
						}
					})
				}
			}
		}
	}
	c.mu.Unlock()
	if shouldEmit {
		c.publish(emitSeq, sessID)
	}
}

func (c *chatStore) finishStream(seq uint64, sessID, msgID string, metrics ChatTurnMetrics, err error) {
	c.mu.Lock()
	if c.streamSeq != seq {
		c.mu.Unlock()
		return
	}
	c.syncStreamBuffersLocked()
	cancel := c.cancelStreamStateLocked()
	if sess, m := c.findMessageLocked(sessID, msgID); sess != nil {
		if m != nil {
			m.Metrics = metrics.Clone()
			switch {
			case err == nil:
				m.Status = ChatStatusDone
			case errors.Is(err, context.Canceled):
				m.Status = ChatStatusStopped
			default:
				m.Status, m.ErrorText = ChatStatusError, truncateErrorText(err.Error())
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
	c.publish(emitSeq, "")
}
