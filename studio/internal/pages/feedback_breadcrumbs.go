package pages

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"inferyard/studio/internal/core"
)

const (
	maxFeedbackBreadcrumbs      = 40
	maxFeedbackBreadcrumbScopes = 16
)

type feedbackBreadcrumbRing struct {
	mu         sync.Mutex
	byNode     map[string][]string
	lastByNode map[string]string
	nodeOrder  []string
}

func (r *feedbackBreadcrumbRing) record(nodeID, kind, detail string) {
	if r == nil {
		return
	}
	kind = strings.TrimSpace(kind)
	if kind == "" {
		return
	}
	scope := core.CanonicalNodeID(nodeID)
	detail = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(detail, "\r", " "), "\n", " "))
	body := kind
	if detail != "" {
		body = kind + ": " + detail
	}
	stamp := time.Now().UTC().Format("15:04:05Z") + " " + body
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byNode == nil {
		r.byNode = map[string][]string{}
		r.lastByNode = map[string]string{}
	}
	if r.lastByNode[scope] == body {
		return
	}
	if _, exists := r.byNode[scope]; !exists {
		r.nodeOrder = append(r.nodeOrder, scope)
		for len(r.nodeOrder) > maxFeedbackBreadcrumbScopes {
			evict := r.nodeOrder[0]
			r.nodeOrder = r.nodeOrder[1:]
			delete(r.byNode, evict)
			delete(r.lastByNode, evict)
		}
	}
	r.lastByNode[scope] = body
	items := append(r.byNode[scope], stamp)
	if len(items) > maxFeedbackBreadcrumbs {
		items = append([]string(nil), items[len(items)-maxFeedbackBreadcrumbs:]...)
	}
	r.byNode[scope] = items
}

func (r *feedbackBreadcrumbRing) snapshot(nodeID string) []string {
	if r == nil {
		return nil
	}
	scope := core.CanonicalNodeID(nodeID)
	r.mu.Lock()
	defer r.mu.Unlock()
	items := r.byNode[scope]
	if len(items) == 0 {
		return nil
	}
	return append([]string(nil), items...)
}

func (s *viewState) recordFeedbackEventForNode(nodeID, kind, detail string) {
	if s == nil {
		return
	}
	s.feedbackEvents.record(nodeID, kind, detail)
}

func (s *viewState) feedbackRecentEventsSnapshot(nodeID string) []string {
	if s == nil {
		return nil
	}
	return s.feedbackEvents.snapshot(nodeID)
}

func (s *viewState) recordBusEventsForFeedback(events []core.Event) {
	for _, ev := range events {
		if nodeID, kind, detail, ok := summarizeCoreEventForFeedback(ev); ok {
			s.recordFeedbackEventForNode(nodeID, kind, detail)
		}
	}
}

func summarizeCoreEventForFeedback(ev core.Event) (nodeID, kind, detail string, ok bool) {
	switch ev.Type {
	case "download.state":
		kind, detail, ok = summarizeDownloadEventForFeedback(ev.Data)
		return core.LocalNodeID, kind, detail, ok
	case "run.state":
		kind, detail, ok = summarizeRunEventForFeedback(ev.Data)
		return core.LocalNodeID, kind, detail, ok
	case "engine.state":
		kind, detail, ok = summarizeEngineEventForFeedback(ev.Data)
		return core.LocalNodeID, kind, detail, ok
	case "service.exited":
		kind, detail, ok = summarizeServiceExitedEventForFeedback(ev.Data)
		return core.LocalNodeID, kind, detail, ok
	case "node.job.updated":
		return summarizeRemoteJobEventForFeedback(ev.Data)
	case "node.service.exited":
		return summarizeRemoteServiceExitedEventForFeedback(ev.Data)
	case "settings.updated", "assets.updated", "engine.updates":
		return core.LocalNodeID, ev.Type, "", true
	default:
		return "", "", "", false
	}
}

func summarizeDownloadEventForFeedback(raw json.RawMessage) (string, string, bool) {
	var doc struct {
		Task *struct {
			Kind  string `json:"kind"`
			State string `json:"state"`
			Stage string `json:"stage"`
			Error *struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"task"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Task == nil {
		return "", "", false
	}
	parts := appendNonEmpty(nil, doc.Task.Kind, doc.Task.State, doc.Task.Stage)
	if doc.Task.Error != nil && strings.TrimSpace(doc.Task.Error.Code) != "" {
		parts = append(parts, "err="+strings.TrimSpace(doc.Task.Error.Code))
	}
	if len(parts) == 0 {
		return "", "", false
	}
	return "download", strings.Join(parts, " "), true
}

type feedbackRunEventTask struct {
	Kind         string `json:"kind"`
	State        string `json:"state"`
	ContextSpeed *struct {
		Stage string `json:"stage"`
	} `json:"context_speed"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

func summarizeRunEventTask(task *feedbackRunEventTask) string {
	if task == nil {
		return ""
	}
	parts := appendNonEmpty(nil, task.Kind, task.State)
	if task.ContextSpeed != nil && strings.TrimSpace(task.ContextSpeed.Stage) != "" {
		parts = append(parts, strings.TrimSpace(task.ContextSpeed.Stage))
	}
	if task.Error != nil && strings.TrimSpace(task.Error.Code) != "" {
		parts = append(parts, "err="+strings.TrimSpace(task.Error.Code))
	}
	return strings.Join(parts, " ")
}

func summarizeRunEventForFeedback(raw json.RawMessage) (string, string, bool) {
	var doc struct {
		Task *feedbackRunEventTask `json:"task"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Task == nil {
		return "", "", false
	}
	detail := summarizeRunEventTask(doc.Task)
	if detail == "" {
		return "", "", false
	}
	return "run", detail, true
}

func summarizeRemoteJobEventForFeedback(raw json.RawMessage) (string, string, string, bool) {
	if nodeJobEventProgressOnly(raw) {
		return "", "", "", false
	}
	var doc struct {
		NodeID string                `json:"node_id"`
		Job    *feedbackRunEventTask `json:"job"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || strings.TrimSpace(doc.NodeID) == "" || doc.Job == nil {
		return "", "", "", false
	}
	detail := summarizeRunEventTask(doc.Job)
	if detail == "" {
		return "", "", "", false
	}
	return core.CanonicalNodeID(doc.NodeID), "node.job", detail, true
}

func summarizeEngineEventForFeedback(raw json.RawMessage) (string, string, bool) {
	var doc struct {
		Engine *struct {
			Family string `json:"family"`
			State  string `json:"state"`
			Error  *struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"engine"`
		Family string `json:"family"`
		State  string `json:"state"`
		Error  *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", "", false
	}
	fam, st, errObj := doc.Family, doc.State, doc.Error
	if doc.Engine != nil {
		fam, st, errObj = doc.Engine.Family, doc.Engine.State, doc.Engine.Error
	}
	parts := appendNonEmpty(nil, fam, st)
	if errObj != nil && strings.TrimSpace(errObj.Code) != "" {
		parts = append(parts, "err="+strings.TrimSpace(errObj.Code))
	}
	if len(parts) == 0 {
		return "", "", false
	}
	return "engine", strings.Join(parts, " "), true
}

type feedbackExitNotice struct {
	Hint      string `json:"hint"`
	ExitCode  *int   `json:"exit_code"`
	WhileAway bool   `json:"while_away"`
}

func summarizeExitNoticeFields(n *feedbackExitNotice) string {
	if n == nil {
		return ""
	}
	parts := appendNonEmpty(nil, n.Hint)
	if n.ExitCode != nil {
		parts = append(parts, fmt.Sprintf("exit=%d", *n.ExitCode))
	}
	if n.WhileAway {
		parts = append(parts, "while_away")
	}
	return strings.Join(parts, " ")
}

func summarizeServiceExitedEventForFeedback(raw json.RawMessage) (string, string, bool) {
	var doc struct {
		Notice *feedbackExitNotice `json:"notice"`
	}
	_ = json.Unmarshal(raw, &doc)
	return "service.exited", summarizeExitNoticeFields(doc.Notice), true
}

func summarizeRemoteServiceExitedEventForFeedback(raw json.RawMessage) (string, string, string, bool) {
	var doc struct {
		NodeID string              `json:"node_id"`
		Notice *feedbackExitNotice `json:"notice"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || strings.TrimSpace(doc.NodeID) == "" {
		return "", "", "", false
	}
	return core.CanonicalNodeID(doc.NodeID), "node.service.exited", summarizeExitNoticeFields(doc.Notice), true
}
