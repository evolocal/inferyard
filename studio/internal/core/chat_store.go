package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	chatStoreVersion      = 1
	maxChatSessions       = 100
	chatEmitThrottle      = 45 * time.Millisecond
	chatTitleMaxRunes     = 24
	chatDefaultClientIdle = 30 * time.Second
)

type chatStoreFile struct {
	Version  int           `json:"version"`
	Sessions []ChatSession `json:"sessions"`
}

type chatStore struct {
	service   *Service
	storePath string
	client    *http.Client

	mu                 sync.Mutex
	sessions           []ChatSession
	streamingSessionID string
	streamingMessageID string
	streamThinkingBuf  strings.Builder
	streamContentBuf   strings.Builder
	streamDirty        bool
	streamSeq          uint64
	streamCancel       context.CancelFunc
	seq                uint64
	lastEmit           time.Time
	flushTimer         *time.Timer
	pendingEmit        bool
	loaded             bool
}

func newChatStore(s *Service, settingsPath string) *chatStore {
	path := ""
	if strings.TrimSpace(settingsPath) != "" {
		path = filepath.Join(filepath.Dir(settingsPath), "chat-sessions.json")
	}
	return &chatStore{
		service:   s,
		storePath: path,
		client:    &http.Client{Transport: &http.Transport{IdleConnTimeout: chatDefaultClientIdle}},
	}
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
		m.Thinking = c.streamThinkingBuf.String()
		m.Content = c.streamContentBuf.String()
	}
	c.streamDirty = false
}

func (c *chatStore) stopActiveStreamLocked() (context.CancelFunc, uint64, bool) {
	if c.streamingMessageID == "" {
		return nil, 0, false
	}
	c.syncStreamBuffersLocked()
	c.resetStreamBuffersLocked()
	c.stopFlushTimerLocked()
	cancel := c.streamCancel
	c.streamCancel = nil
	c.streamSeq++
	sessID, msgID := c.streamingSessionID, c.streamingMessageID
	c.streamingSessionID, c.streamingMessageID = "", ""
	if idx := c.findSessionIdxLocked(sessID); idx >= 0 {
		for j := range c.sessions[idx].Messages {
			if c.sessions[idx].Messages[j].ID == msgID {
				c.sessions[idx].Messages[j].Status = ChatStatusStopped
				break
			}
		}
		c.sessions[idx].UpdatedAt = time.Now().UTC()
		c.persistSessionLocked(c.sessions[idx])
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

func (c *chatStore) readLegacyChatSessionsFile() []ChatSession {
	if c.storePath == "" {
		return nil
	}
	info, err := os.Lstat(c.storePath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	raw, err := os.ReadFile(c.storePath)
	if err != nil {
		return nil
	}
	var doc chatStoreFile
	if json.Unmarshal(raw, &doc) != nil || len(doc.Sessions) == 0 {
		return nil
	}
	sessions := make([]ChatSession, 0, min(len(doc.Sessions), maxChatSessions))
	for _, sess := range doc.Sessions {
		if strings.TrimSpace(sess.ID) == "" {
			continue
		}
		sess.Params = normalizeChatParams(sess.Params)
		for i := range sess.Messages {
			if sess.Messages[i].Status == ChatStatusThinking || sess.Messages[i].Status == ChatStatusStreaming {
				sess.Messages[i].Status = ChatStatusStopped
			}
		}
		sessions = append(sessions, sess)
		if len(sessions) >= maxChatSessions {
			break
		}
	}
	return sessions
}

func (c *chatStore) ensureLoadedLocked() {
	if c.loaded {
		return
	}
	c.loaded = true
	if c.service == nil || c.storePath == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hasLegacy := false
	if info, err := os.Lstat(c.storePath); err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		hasLegacy = true
	}
	sdb, err := c.service.studioDB(hasLegacy)
	if err != nil || sdb == nil {
		if hasLegacy {
			c.sessions = c.readLegacyChatSessionsFile()
		}
		return
	}
	if hasLegacy {
		if done, ok, mErr := sdb.getMeta(ctx, "migrated:chat_sessions"); mErr == nil && (!ok || done != "1") {
			legacy := c.readLegacyChatSessionsFile()
			_ = sdb.importChatSessionsIfAbsent(ctx, legacy, "migrated:chat_sessions")
		}
	}
	if sessions, lErr := sdb.loadChatSessions(ctx, maxChatSessions); lErr == nil {
		c.sessions = sessions
	}
}

func (c *chatStore) persistSessionLocked(sess ChatSession) {
	c.syncStreamBuffersLocked()
	if c.service == nil || c.storePath == "" || strings.TrimSpace(sess.ID) == "" {
		return
	}
	if len(c.sessions) > maxChatSessions {
		c.sessions = c.sessions[:maxChatSessions]
	}
	sdb, err := c.service.studioDB(true)
	if err != nil || sdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = sdb.upsertChatSession(ctx, sess)
}

func (c *chatStore) persistSessionMetaLocked(sess ChatSession) {
	if c.service == nil || c.storePath == "" || strings.TrimSpace(sess.ID) == "" {
		return
	}
	if len(c.sessions) > maxChatSessions {
		c.sessions = c.sessions[:maxChatSessions]
	}
	sdb, err := c.service.studioDB(true)
	if err != nil || sdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = sdb.upsertChatSessionMeta(ctx, sess)
}

func (c *chatStore) persistDeleteSessionLocked(sessionID string) {
	if c.service == nil || c.storePath == "" || strings.TrimSpace(sessionID) == "" {
		return
	}
	sdb, err := c.service.studioDB(false)
	if err != nil || sdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = sdb.deleteChatSession(ctx, sessionID)
}

func (c *chatStore) persistClearSessionLocked(sessionID string, updatedAt time.Time) {
	if c.service == nil || c.storePath == "" || strings.TrimSpace(sessionID) == "" {
		return
	}
	sdb, err := c.service.studioDB(true)
	if err != nil || sdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = sdb.clearChatSession(ctx, sessionID, updatedAt)
}

func (c *chatStore) snapshotLocked() ChatSnapshot {
	c.syncStreamBuffersLocked()
	out := make([]ChatSession, len(c.sessions))
	for i := range c.sessions {
		out[i] = c.sessions[i].Clone()
	}
	return ChatSnapshot{
		Sessions:           out,
		StreamingSessionID: c.streamingSessionID,
		StreamingMessageID: c.streamingMessageID,
		Seq:                c.seq,
	}
}

func (c *chatStore) publish(seq uint64) {
	if c.service != nil && c.service.Bus != nil {
		_ = c.service.Bus.Publish("chat.updated", map[string]any{"seq": seq})
	}
}

func (c *chatStore) publishDelta(seq uint64, sessionID string) {
	if c.service != nil && c.service.Bus != nil {
		_ = c.service.Bus.Publish("chat.updated", map[string]any{"seq": seq, "session_id": sessionID, "delta": true})
	}
}

func (c *chatStore) findSessionIdxLocked(id string) int {
	for i := range c.sessions {
		if c.sessions[i].ID == id {
			return i
		}
	}
	return -1
}

func newChatRandomID(prefix string) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return prefix + "-" + hex.EncodeToString(buf[:])
}

func deriveChatSessionTitle(prompt string) string {
	runes := []rune(strings.TrimSpace(prompt))
	if len(runes) <= chatTitleMaxRunes {
		return string(runes)
	}
	return string(runes[:chatTitleMaxRunes]) + "…"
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

// ChatSessionSnapshot returns a deep clone of a single chat session along with
// current streaming metadata, avoiding cloning all persisted sessions on delta ticks.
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
	sess := ChatSession{
		ID:        newChatRandomID("chat"),
		Title:     "",
		TargetID:  strings.TrimSpace(targetID),
		Params:    normalizeChatParams(params),
		UpdatedAt: time.Now().UTC(),
	}
	s.chat.sessions = append([]ChatSession{sess}, s.chat.sessions...)
	s.chat.seq++
	seq := s.chat.seq
	s.chat.persistSessionMetaLocked(sess)
	s.chat.mu.Unlock()
	s.chat.publish(seq)
	return sess.Clone()
}

func (s *Service) UpdateChatSessionParams(sessionID string, params ChatParams) (ChatSession, bool) {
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
	s.chat.sessions[idx].Params = normalizeChatParams(params)
	s.chat.seq++
	seq := s.chat.seq
	s.chat.persistSessionMetaLocked(s.chat.sessions[idx])
	updated := s.chat.sessions[idx].Clone()
	s.chat.mu.Unlock()
	s.chat.publish(seq)
	return updated, true
}

func (s *Service) UpdateChatSessionTarget(sessionID, targetID string) (ChatSession, bool) {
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
	s.chat.sessions[idx].TargetID = strings.TrimSpace(targetID)
	s.chat.seq++
	seq := s.chat.seq
	s.chat.persistSessionMetaLocked(s.chat.sessions[idx])
	updated := s.chat.sessions[idx].Clone()
	s.chat.mu.Unlock()
	s.chat.publish(seq)
	return updated, true
}

func (s *Service) DeleteChatSession(sessionID string) bool {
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
		s.chat.resetStreamBuffersLocked()
		s.chat.stopFlushTimerLocked()
		cancel = s.chat.streamCancel
		s.chat.streamCancel = nil
		s.chat.streamSeq++
		s.chat.streamingSessionID, s.chat.streamingMessageID = "", ""
	}
	s.chat.sessions = append(s.chat.sessions[:idx], s.chat.sessions[idx+1:]...)
	s.chat.seq++
	seq := s.chat.seq
	s.chat.persistDeleteSessionLocked(sessionID)
	s.chat.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.chat.publish(seq)
	return true
}

func (s *Service) ClearChatSession(sessionID string) bool {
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
		s.chat.resetStreamBuffersLocked()
		s.chat.stopFlushTimerLocked()
		cancel = s.chat.streamCancel
		s.chat.streamCancel = nil
		s.chat.streamSeq++
		s.chat.streamingSessionID, s.chat.streamingMessageID = "", ""
	}
	s.chat.sessions[idx].Messages = nil
	s.chat.sessions[idx].Title = ""
	s.chat.sessions[idx].UpdatedAt = time.Now().UTC()
	s.chat.seq++
	seq := s.chat.seq
	s.chat.persistClearSessionLocked(sessionID, s.chat.sessions[idx].UpdatedAt)
	s.chat.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.chat.publish(seq)
	return true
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
	s.chat.publish(seq)
	return true
}
