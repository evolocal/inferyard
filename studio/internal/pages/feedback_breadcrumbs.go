package pages

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"inferyard/studio/internal/core"
)

const maxFeedbackBreadcrumbs = 40

type feedbackBreadcrumbRing struct {
	mu        sync.Mutex
	items     []string
	lastEntry string
}

func (r *feedbackBreadcrumbRing) record(kind, detail string) {
	if r == nil {
		return
	}
	kind = strings.TrimSpace(kind)
	if kind == "" {
		return
	}
	detail = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(detail, "\r", " "), "\n", " "))
	body := kind
	if detail != "" {
		body = kind + ": " + detail
	}
	stamp := time.Now().UTC().Format("15:04:05Z") + " " + body
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastEntry == body {
		return
	}
	r.lastEntry = body
	r.items = append(r.items, stamp)
	if len(r.items) > maxFeedbackBreadcrumbs {
		r.items = append([]string(nil), r.items[len(r.items)-maxFeedbackBreadcrumbs:]...)
	}
}

func (r *feedbackBreadcrumbRing) snapshot() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.items) == 0 {
		return nil
	}
	return append([]string(nil), r.items...)
}

func (s *viewState) recordFeedbackEvent(kind, detail string) {
	if s == nil {
		return
	}
	s.feedbackEvents.record(kind, detail)
}

func (s *viewState) feedbackRecentEventsSnapshot() []string {
	if s == nil {
		return nil
	}
	return s.feedbackEvents.snapshot()
}

func (s *viewState) recordBusEventsForFeedback(events []core.Event) {
	for _, ev := range events {
		if kind, detail, ok := summarizeCoreEventForFeedback(ev); ok {
			s.recordFeedbackEvent(kind, detail)
		}
	}
}

func summarizeCoreEventForFeedback(ev core.Event) (string, string, bool) {
	switch ev.Type {
	case "download.state":
		return summarizeDownloadEventForFeedback(ev.Data)
	case "run.state":
		return summarizeRunEventForFeedback(ev.Data)
	case "engine.state":
		return summarizeEngineEventForFeedback(ev.Data)
	case "service.exit":
		return summarizeServiceExitEventForFeedback(ev.Data)
	case "node.job.updated":
		if nodeJobEventProgressOnly(ev.Data) {
			return "", "", false
		}
		var doc struct {
			Job *feedbackRunEventTask `json:"job"`
		}
		if err := json.Unmarshal(ev.Data, &doc); err != nil || doc.Job == nil {
			return "", "", false
		}
		detail := summarizeRunEventTask(doc.Job)
		if detail == "" {
			return "", "", false
		}
		return "node.job", detail, true
	case "node.switched":
		var doc struct {
			NodeID string `json:"node_id"`
		}
		_ = json.Unmarshal(ev.Data, &doc)
		target := "remote"
		if doc.NodeID == "" || doc.NodeID == core.LocalNodeID {
			target = "local"
		}
		return "node.switched", target, true
	case "node.service.exited", "settings.updated", "assets.updated", "engine.updates":
		return ev.Type, "", true
	default:
		return "", "", false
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

func summarizeServiceExitEventForFeedback(raw json.RawMessage) (string, string, bool) {
	var doc struct {
		Reason   string `json:"reason"`
		ExitCode *int   `json:"exit_code"`
	}
	_ = json.Unmarshal(raw, &doc)
	parts := appendNonEmpty(nil, doc.Reason)
	if doc.ExitCode != nil {
		parts = append(parts, fmt.Sprintf("exit=%d", *doc.ExitCode))
	}
	return "service.exit", strings.Join(parts, " "), true
}
