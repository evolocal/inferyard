package core

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"
)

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

func (c *chatStore) ensureTurnSessionLocked(req ChatSendRequest) int {
	idx := c.findSessionIdxLocked(req.SessionID)
	if idx < 0 {
		sess := ChatSession{
			ID:        cmp.Or(strings.TrimSpace(req.SessionID), newChatRandomID("chat")),
			TargetID:  strings.TrimSpace(req.TargetID),
			Params:    normalizeChatParams(req.Params),
			UpdatedAt: time.Now().UTC(),
		}
		c.sessions = append([]ChatSession{sess}, c.sessions...)
		return 0
	}
	c.sessions[idx].Params = normalizeChatParams(req.Params)
	if tid := strings.TrimSpace(req.TargetID); tid != "" {
		c.sessions[idx].TargetID = tid
	}
	return idx
}

func prepareTurnPromptAndSlice(sess *ChatSession, rawPrompt, editMsgID string, regenerate bool) (string, *ApiError) {
	prompt := strings.TrimSpace(rawPrompt)
	if editMsgID != "" {
		for i, m := range sess.Messages {
			if m.ID == editMsgID {
				sess.Messages = sess.Messages[:i]
				return prompt, nil
			}
		}
		return "", &ApiError{Code: "not_found", Message: "message not found"}
	}
	if !regenerate {
		return prompt, nil
	}
	if n := len(sess.Messages); n > 0 && sess.Messages[n-1].Role == "assistant" {
		sess.Messages = sess.Messages[:n-1]
	}
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		if sess.Messages[i].Role == "user" {
			return strings.TrimSpace(sess.Messages[i].Content), nil
		}
	}
	return prompt, nil
}

func cloneChatHistory(msgs []ChatMessage, limit int) []ChatMessage {
	if limit <= 0 {
		return nil
	}
	out := make([]ChatMessage, limit)
	for i := 0; i < limit; i++ {
		out[i] = msgs[i].Clone()
	}
	return out
}

func appendTurnMessages(sess *ChatSession, req ChatSendRequest, prompt string, regenerate bool) ([]ChatMessage, string) {
	now := time.Now().UTC()
	var history []ChatMessage
	if regenerate {
		lastUser := -1
		for i := len(sess.Messages) - 1; i >= 0; i-- {
			if sess.Messages[i].Role == "user" {
				lastUser = i
				break
			}
		}
		history = cloneChatHistory(sess.Messages, lastUser)
	} else {
		history = cloneChatHistory(sess.Messages, len(sess.Messages))
		if len(sess.Messages) == 0 || sess.Title == "" {
			sess.Title = deriveChatSessionTitle(prompt)
		}
		sess.Messages = append(sess.Messages, ChatMessage{
			ID: newChatRandomID("u"), Role: "user", Content: prompt, Status: ChatStatusDone, CreatedAt: now,
		})
	}
	status := ChatStatusStreaming
	if sess.Params.ThinkingMode {
		status = ChatStatusThinking
	}
	msgID := newChatRandomID("a")
	sess.Messages = append(sess.Messages, ChatMessage{
		ID: msgID, Role: "assistant", Status: status,
		ModelLabel:  cmp.Or(strings.TrimSpace(req.ModelLabel), strings.TrimSpace(req.Model)),
		EngineLabel: strings.TrimSpace(req.EngineLabel),
		CreatedAt:   now,
	})
	sess.UpdatedAt = now
	return history, msgID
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
	idx := c.ensureTurnSessionLocked(req)
	prompt, apiErr := prepareTurnPromptAndSlice(&c.sessions[idx], req.Prompt, editMsgID, regenerate)
	if apiErr == nil && prompt == "" {
		apiErr = &ApiError{Code: "invalid_request", Message: "prompt is required"}
	}
	if apiErr != nil {
		snap := c.snapshotLocked()
		c.mu.Unlock()
		return snap, apiErr
	}
	history, msgID := appendTurnMessages(&c.sessions[idx], req, prompt, regenerate)
	if idx > 0 {
		moved := c.sessions[idx]
		copy(c.sessions[1:idx+1], c.sessions[0:idx])
		c.sessions[0] = moved
	}
	sessID, params := c.sessions[0].ID, c.sessions[0].Params
	streamCtx, seq, snap := s.activateChatStreamLocked(sessID, msgID)
	c.mu.Unlock()
	c.publish(snap.Seq)

	reqCopy := req
	reqCopy.SessionID, reqCopy.Prompt, reqCopy.Params = sessID, prompt, params
	go s.runChatStream(streamCtx, seq, sessID, msgID, reqCopy, history)
	return snap, nil
}

func (s *Service) activateChatStreamLocked(sessID, msgID string) (context.Context, uint64, ChatSnapshot) {
	baseCtx := s.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	streamCtx, cancel := context.WithCancel(baseCtx)
	c := s.chat
	c.resetStreamBuffersLocked()
	c.stopFlushTimerLocked()
	c.streamSeq++
	c.streamCancel = cancel
	c.streamingSessionID, c.streamingMessageID = sessID, msgID
	c.seq++
	c.lastEmit = time.Now()
	if idx := c.findSessionIdxLocked(sessID); idx >= 0 {
		c.persistSessionLocked(c.sessions[idx])
	}
	return streamCtx, c.streamSeq, c.snapshotLocked()
}

func (c *chatStore) findMessageLocked(sessID, msgID string) (*ChatSession, *ChatMessage) {
	idx := c.findSessionIdxLocked(sessID)
	if idx < 0 {
		return nil, nil
	}
	sess := &c.sessions[idx]
	for j := range sess.Messages {
		if sess.Messages[j].ID == msgID {
			return sess, &sess.Messages[j]
		}
	}
	return sess, nil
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
			if delta.Status != "" {
				m.Status = delta.Status
			}
			m.Metrics = delta.Metrics.Clone()
			c.seq++
			now := time.Now()
			elapsed := now.Sub(c.lastEmit)
			if prevStatus != m.Status || elapsed >= chatEmitThrottle {
				c.syncStreamBuffersLocked()
				c.stopFlushTimerLocked()
				c.lastEmit = now
				emitSeq = c.seq
				shouldEmit = true
			} else {
				c.pendingEmit = true
				if c.flushTimer == nil {
					delay := chatEmitThrottle - elapsed
					c.flushTimer = time.AfterFunc(delay, func() {
						c.flushPendingDelta(seq)
					})
				}
			}
		}
	}
	c.mu.Unlock()
	if shouldEmit {
		c.publishDelta(emitSeq, sessID)
	}
}

func (c *chatStore) flushPendingDelta(seq uint64) {
	var emitSeq uint64
	var sessID string
	shouldEmit := false
	c.mu.Lock()
	if c.streamSeq == seq && c.pendingEmit {
		c.syncStreamBuffersLocked()
		c.pendingEmit = false
		c.flushTimer = nil
		c.lastEmit = time.Now()
		emitSeq = c.seq
		sessID = c.streamingSessionID
		shouldEmit = true
	}
	c.mu.Unlock()
	if shouldEmit {
		c.publishDelta(emitSeq, sessID)
	}
}

func (s *Service) runChatStream(ctx context.Context, seq uint64, sessID, msgID string, req ChatSendRequest, history []ChatMessage) {
	c := s.chat
	metrics, err := StreamChatCompletion(ctx, c.client, req, history, func(delta ChatStreamDelta) {
		c.applyDelta(seq, sessID, msgID, delta)
	})
	c.finishStream(seq, sessID, msgID, metrics, err)
}

func (c *chatStore) finishStream(seq uint64, sessID, msgID string, metrics ChatTurnMetrics, err error) {
	c.mu.Lock()
	if c.streamSeq != seq {
		c.mu.Unlock()
		return
	}
	c.syncStreamBuffersLocked()
	c.resetStreamBuffersLocked()
	c.stopFlushTimerLocked()
	cancel := c.streamCancel
	c.streamCancel = nil
	c.streamingSessionID, c.streamingMessageID = "", ""
	if sess, m := c.findMessageLocked(sessID, msgID); sess != nil {
		if m != nil {
			m.Metrics = metrics.Clone()
			applyChatFinalStatus(m, err)
		}
		sess.UpdatedAt = time.Now().UTC()
		c.persistSessionLocked(*sess)
	}
	c.seq++
	emitSeq := c.seq
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.publish(emitSeq)
}

func applyChatFinalStatus(m *ChatMessage, err error) {
	switch {
	case err == nil:
		m.Status = ChatStatusDone
	case errors.Is(err, context.Canceled):
		m.Status = ChatStatusStopped
	default:
		m.Status = ChatStatusError
		m.ErrorText = truncateErrorText(err.Error())
	}
}
