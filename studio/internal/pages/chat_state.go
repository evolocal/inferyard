package pages

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type chatTargetKind string

const (
	chatTargetLocalManaged chatTargetKind = "local_managed"
	chatTargetDiscovered   chatTargetKind = "discovered"
	chatTargetRemote       chatTargetKind = "remote"
)

type chatTarget struct {
	ID                   string
	Kind                 chatTargetKind
	NodeID               string
	ServiceID            string
	MachineName          string
	ModelName            string
	ServedModel          string
	EngineName           string
	EngineFamily         string
	ContextLength        int
	Endpoint             string
	IsRemote             bool
	NeedsTunnel          bool
	TunnelOpened         bool
	TunnelLocalPort      int
	WebUIUnavailable     bool
	SupportsDecodeTiming bool
	BusyBenchmark        bool
}

func (t chatTarget) ready() bool {
	if t.ID == "" {
		return false
	}
	if t.IsRemote && t.NeedsTunnel && !t.TunnelOpened {
		return false
	}
	return strings.TrimSpace(t.Endpoint) != ""
}

func (t chatTarget) wireModel() string {
	return cmp.Or(strings.TrimSpace(t.ServedModel), strings.TrimSpace(t.ModelName))
}

func (t chatTarget) displayLabel() string {
	base := t.ModelName
	if t.EngineName != "" {
		base += " · " + t.EngineName
	}
	if t.IsRemote {
		if t.TunnelOpened && t.TunnelLocalPort > 0 {
			return fmt.Sprintf("%s · %s (:%d)", t.MachineName, base, t.TunnelLocalPort)
		}
		return fmt.Sprintf("%s · %s (%s)", t.MachineName, base, tr("chat.target.unmapped"))
	}
	if t.Kind == chatTargetDiscovered {
		return fmt.Sprintf("%s · %s", base, tr("chat.target.external"))
	}
	return base
}

type chatViewState struct {
	sessions           []core.ChatSession
	blankSession       core.ChatSession
	blankActive        bool
	activeSessionID    string
	selectedTargetID   string
	streamingSessionID string
	streamingMsgID     string
	appliedSeq         uint64
	expandedThinking   map[string]bool
	draft              string
	editingMsgID       string
	editingDraft       string
	historyOpen        bool
	historyQuery       string
	paramsOpen         bool
	samplingPreset     string
	tempInput          string
	topPInput          string
	maxTokensInput     string
	scroll             *ui.ScrollState
	autoFollow         bool
	followSettleUntil  time.Time
	lastScrollY        float32
	lastScrollMaxY     float32
	lastTrackSessionID string
	lastStreamMsgID    string
	lastStreamStatus   core.ChatMessageStatus
	copiedKey          string
	copiedUntil        time.Time
	copyTimerSeq       uint64
}

func (st *chatViewState) scrollState() *ui.ScrollState {
	if st.scroll == nil {
		st.scroll = ui.NewScrollState()
	}
	return st.scroll
}

func (s *viewState) chatResetTransientUI() {
	s.chat.historyOpen, s.chat.paramsOpen = false, false
	s.chat.historyQuery = ""
	s.chat.editingMsgID, s.chat.editingDraft = "", ""
	s.chat.autoFollow = true
	s.chat.followSettleUntil = time.Time{}
}

func (st *chatViewState) ensureBlankSession() {
	if st.blankSession.Params.MaxTokens <= 0 {
		st.blankSession.Params = core.DefaultChatParams()
	}
}

func chatContextLengthOrDefault(size int64) int {
	if size > 0 {
		return int(size)
	}
	return 32768
}

func chatSupportsDecodeTiming(family string) bool {
	return family == "llama-cpp" || family == "polystrata" || family == "ninfer"
}

func (s *viewState) chatTargets() []chatTarget {
	localName := l10n.TR("chat.machine.local")
	seen := map[string]bool{}
	var out []chatTarget
	out = s.appendManagedChatTargets(out, seen, localName)
	out = s.appendDiscoveredChatTargets(out, seen, localName)
	out = s.appendRemoteChatTargets(out, seen)
	return out
}

func chatManagedTargetID(svc core.EngineState) string {
	return "svc-" + cmp.Or(svc.ServiceID, svc.ModelName, svc.Model)
}

func chatDiscoveredTargetID(endpointURL string) string {
	return "disc-" + endpointURL
}

func chatRemoteTargetID(nodeID, serviceID string) string {
	return "remote-" + nodeID + "-" + serviceID
}

func (s *viewState) appendManagedChatTargets(out []chatTarget, seen map[string]bool, localName string) []chatTarget {
	localBusy := s.queueActivity().active() || (s.localSpeedCurrent() != nil && s.localSpeedCurrent().active())
	for _, svc := range s.managedServices {
		if svc.State != "running" {
			continue
		}
		ep, ok := serviceLocalURL(svc)
		if !ok {
			continue
		}
		id := chatManagedTargetID(svc)
		if seen[id] {
			continue
		}
		seen[id] = true
		modelName := cmp.Or(svc.ModelName, displayName(svc.Model))
		out = append(out, chatTarget{
			ID: id, Kind: chatTargetLocalManaged, ServiceID: svc.ServiceID, MachineName: localName,
			ModelName: modelName, ServedModel: cmp.Or(strings.TrimSpace(svc.ServedModel), modelName),
			EngineName: cmp.Or(svc.EngineName, svc.Family), EngineFamily: svc.Family,
			ContextLength: chatContextLengthOrDefault(svc.ContextSize), Endpoint: normalizeOpenAIBaseURL(ep),
			WebUIUnavailable:     svc.WebUIDisabled || svc.Family == "mlx-lm",
			SupportsDecodeTiming: chatSupportsDecodeTiming(svc.Family), BusyBenchmark: localBusy,
		})
	}
	return out
}

func (s *viewState) appendDiscoveredChatTargets(out []chatTarget, seen map[string]bool, localName string) []chatTarget {
	for _, disc := range s.discovery.Services {
		for _, ep := range disc.Endpoints {
			if strings.TrimSpace(ep.URL) == "" || len(ep.Models) == 0 || s.managedEndpoint(disc, ep) {
				continue
			}
			id := chatDiscoveredTargetID(ep.URL)
			if seen[id] {
				continue
			}
			seen[id] = true
			model := strings.TrimSpace(ep.Models[0])
			if model == "" {
				continue
			}
			family := strings.TrimSpace(emptyText(ep.EngineFamily))
			ctxLen := 32768
			if ep.MaxContext != nil && *ep.MaxContext > 0 {
				ctxLen = int(*ep.MaxContext)
			}
			out = append(out, chatTarget{
				ID: id, Kind: chatTargetDiscovered, MachineName: localName,
				ModelName: model, ServedModel: model,
				EngineName:           cmp.Or(disc.ProcessName, family, "OpenAI API"),
				EngineFamily:         family,
				ContextLength:        ctxLen,
				Endpoint:             normalizeOpenAIBaseURL(ep.URL),
				SupportsDecodeTiming: chatSupportsDecodeTiming(family),
			})
		}
	}
	return out
}

func (s *viewState) appendRemoteChatTargets(out []chatTarget, seen map[string]bool) []chatTarget {
	for _, node := range s.nodes.snapshots {
		if !node.Online {
			continue
		}
		remoteBusy := slices.ContainsFunc(node.Jobs, func(j core.RemoteNodeJob) bool {
			return !terminal(j.Task.State)
		})
		for _, svc := range node.Services {
			if svc.State != "running" {
				continue
			}
			id := chatRemoteTargetID(node.Record.NodeID, svc.ServiceID)
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, s.buildRemoteChatTarget(id, node, svc, remoteBusy))
		}
	}
	return out
}

func (s *viewState) buildRemoteChatTarget(id string, node core.NodeSnapshot, svc core.EngineState, remoteBusy bool) chatTarget {
	tunnel := s.tunnelForService(node.Record.NodeID, svc.ServiceID)
	endpoint, localPort := "", 0
	if tunnel != nil {
		endpoint, localPort = normalizeOpenAIBaseURL(tunnel.LocalURL), tunnel.LocalPort
	}
	modelName := cmp.Or(svc.ModelName, displayName(svc.Model))
	return chatTarget{
		ID: id, Kind: chatTargetRemote, NodeID: node.Record.NodeID, ServiceID: svc.ServiceID,
		MachineName: cmp.Or(node.Record.DisplayName, node.Record.NodeID),
		ModelName:   modelName, ServedModel: cmp.Or(strings.TrimSpace(svc.ServedModel), modelName),
		EngineName: cmp.Or(svc.EngineName, svc.Family), EngineFamily: svc.Family,
		ContextLength: chatContextLengthOrDefault(svc.ContextSize), Endpoint: endpoint,
		IsRemote: true, NeedsTunnel: true, TunnelOpened: tunnel != nil, TunnelLocalPort: localPort,
		SupportsDecodeTiming: chatSupportsDecodeTiming(svc.Family), BusyBenchmark: remoteBusy,
	}
}

func (s *viewState) hasRunningChatTargets() bool {
	return len(s.chatTargets()) > 0
}

func findChatTargetByID(targets []chatTarget, id string) (*chatTarget, bool) {
	if id == "" {
		return nil, false
	}
	for i := range targets {
		if targets[i].ID == id {
			cp := targets[i]
			return &cp, true
		}
	}
	return nil, false
}

func (s *viewState) activeChatTarget() *chatTarget {
	targets := s.chatTargets()
	if len(targets) == 0 {
		return nil
	}
	if sess := s.activeChatSession(); sess != nil {
		if tgt, ok := findChatTargetByID(targets, sess.TargetID); ok {
			s.chat.selectedTargetID = tgt.ID
			return tgt
		}
	}
	if tgt, ok := findChatTargetByID(targets, s.chat.selectedTargetID); ok {
		return tgt
	}
	s.chat.selectedTargetID = targets[0].ID
	cp := targets[0]
	return &cp
}

func (s *viewState) activeChatSession() *core.ChatSession {
	if s.chat.blankActive {
		s.chat.ensureBlankSession()
		return &s.chat.blankSession
	}
	for i := range s.chat.sessions {
		if s.chat.sessions[i].ID == s.chat.activeSessionID {
			return &s.chat.sessions[i]
		}
	}
	if len(s.chat.sessions) > 0 {
		s.chat.activeSessionID = s.chat.sessions[0].ID
		return &s.chat.sessions[0]
	}
	s.chat.ensureBlankSession()
	return &s.chat.blankSession
}

func (s *viewState) chatSessionTitle(sess core.ChatSession) string {
	if title := strings.TrimSpace(sess.Title); title != "" {
		return title
	}
	return tr("chat.new_session_title")
}

func (s *viewState) chatIsStreaming() bool {
	return s.chat.streamingMsgID != ""
}

func (s *viewState) chatActiveSessionStreaming() bool {
	return s.chat.streamingMsgID != "" && s.chat.streamingSessionID == s.chat.activeSessionID
}

func (s *viewState) chatThinkingExpanded(msgID string) bool {
	if s.chat.expandedThinking == nil {
		return false
	}
	return s.chat.expandedThinking[msgID]
}

func (s *viewState) toggleChatThinkingExpanded(msgID string) {
	if s.chat.expandedThinking == nil {
		s.chat.expandedThinking = map[string]bool{}
	}
	s.chat.expandedThinking[msgID] = !s.chat.expandedThinking[msgID]
}

func (s *viewState) chatEstimatedContextTokens() int {
	sess := s.activeChatSession()
	if sess == nil {
		return 0
	}
	lastUsageIdx := -1
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		if sess.Messages[i].Metrics.PromptTokens > 0 || sess.Messages[i].Metrics.CompletionTokens > 0 {
			lastUsageIdx = i
			break
		}
	}
	total := 0
	startIdx := 0
	if lastUsageIdx >= 0 {
		m := sess.Messages[lastUsageIdx]
		total = m.Metrics.PromptTokens + m.Metrics.CompletionTokens
		startIdx = lastUsageIdx + 1
	} else {
		total = len([]rune(sess.Params.SystemPrompt)) / 2
	}
	for i := startIdx; i < len(sess.Messages); i++ {
		m := sess.Messages[i]
		total += max(12, (len([]rune(m.Content))+len([]rune(m.Thinking)))/2)
	}
	return total
}

func (s *viewState) syncChatParamInputs() {
	sess := s.activeChatSession()
	if sess == nil {
		return
	}
	s.chat.tempInput = fmt.Sprintf("%.2g", sess.Params.Temperature)
	s.chat.topPInput = fmt.Sprintf("%.2g", sess.Params.TopP)
	s.chat.maxTokensInput = fmt.Sprintf("%d", sess.Params.MaxTokens)
}

func (s *viewState) applyChatSnapshot(snap core.ChatSnapshot) {
	if snap.Seq > 0 && snap.Seq < s.chat.appliedSeq {
		return
	}
	if snap.Seq > 0 {
		s.chat.appliedSeq = snap.Seq
	}
	wasStreaming := s.chat.streamingMsgID != ""
	wasActiveStreaming := s.chatActiveSessionStreaming()
	s.chat.sessions = snap.Sessions
	s.chat.streamingSessionID = snap.StreamingSessionID
	s.chat.streamingMsgID = snap.StreamingMessageID
	s.reconcileActiveChatSession()
	sc := s.chat.scrollState()
	curY, curMaxY := ui.Untrack(sc.Y), ui.Untrack(sc.MaxY)
	pinned := s.chat.autoFollow || !wasStreaming || (!wasActiveStreaming && (curMaxY <= 4 || curMaxY-curY <= 4))
	if (s.chatActiveSessionStreaming() || wasActiveStreaming) && pinned {
		s.chat.autoFollow = true
		s.chat.followSettleUntil = time.Time{}
	}
	s.bumpUIRev()
}

func (s *viewState) syncChatTargetForSession(sess *core.ChatSession) {
	if sess == nil || sess.TargetID == "" {
		return
	}
	for _, t := range s.chatTargets() {
		if t.ID == sess.TargetID {
			s.chat.selectedTargetID = sess.TargetID
			return
		}
	}
}

func (s *viewState) reconcileActiveChatSession() {
	if len(s.chat.sessions) == 0 {
		s.chat.activeSessionID = ""
		s.chat.ensureBlankSession()
		return
	}
	if s.chat.blankActive {
		s.chat.activeSessionID = ""
		s.chat.ensureBlankSession()
		return
	}
	if slices.ContainsFunc(s.chat.sessions, func(sess core.ChatSession) bool { return sess.ID == s.chat.activeSessionID }) {
		return
	}
	s.chat.activeSessionID = s.chat.sessions[0].ID
	s.syncChatTargetForSession(&s.chat.sessions[0])
	if !s.chat.paramsOpen {
		s.syncChatParamInputs()
	}
}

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
