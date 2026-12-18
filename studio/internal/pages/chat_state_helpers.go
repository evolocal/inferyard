package pages

import (
	"fmt"
	"strings"
	"time"
)

func (s *viewState) chatIsCopied(key string) bool {
	if s.chat.copiedKey != key || s.chat.copiedUntil.IsZero() {
		return false
	}
	return time.Now().Before(s.chat.copiedUntil)
}

func (s *viewState) chatMarkCopiedLocal(key string) {
	s.chat.copiedKey = key
	s.chat.copiedUntil = time.Now().Add(1500 * time.Millisecond)
	s.chat.copyTimerSeq++
	seq := s.chat.copyTimerSeq
	time.AfterFunc(1500*time.Millisecond, func() {
		s.updateViewIfActive(func() {
			if s.chat.copyTimerSeq == seq && s.chat.copiedKey == key {
				s.chat.copiedKey = ""
				s.chat.copiedUntil = time.Time{}
			}
		})
	})
}

func (s *viewState) chatCopyText(key, text string) {
	s.copyToClipboard(text, tr("chat.toast.copied"), tr("chat.toast.copy_failed"), func() {
		s.chatMarkCopiedLocal(key)
	})
}

func formatChatCodeBody(raw string) string {
	return strings.ReplaceAll(raw, "\t", "    ")
}

func formatContextK(tokens int) string {
	if tokens >= 1024 {
		k := float64(tokens) / 1024.0
		if tokens%1024 == 0 {
			return fmt.Sprintf("%dK", tokens/1024)
		}
		return fmt.Sprintf("%.1fK", k)
	}
	return fmt.Sprintf("%d", tokens)
}
