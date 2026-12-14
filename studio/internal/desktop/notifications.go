package desktop

import (
	"context"
	"encoding/json"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type Message struct{ Title, Body string }

func Subscribe(ctx context.Context, bus *core.EventBus, show func(Message) error, logf func(string, ...any)) {
	SubscribeWithFilter(ctx, bus, nil, show, logf)
}

func SubscribeWithFilter(ctx context.Context, bus *core.EventBus, suppress func(core.Event) bool, show func(Message) error, logf func(string, ...any)) {
	wake, unsubscribe, cursor := bus.Subscribe()
	go func() {
		defer unsubscribe()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				events, gap, current := bus.After(cursor)
				cursor = current
				if gap {
					logf("desktop notification events exceeded replay buffer")
					continue
				}
				for _, event := range events {
					if ctx.Err() != nil {
						return
					}
					if suppress != nil && suppress(event) {
						continue
					}
					if message, ok := messageFor(event); ok {
						if err := show(message); err != nil {
							logf("desktop notification delivery failed: %v", err)
						}
					}
				}
			}
		}
	}()
}

func messageFor(event core.Event) (Message, bool) {
	switch event.Type {
	case "report.created":
		return reportCreatedMessage(event.Data)
	case "run.state":
		return runStateMessage(event.Data)
	case "sweep.updated":
		return sweepStateMessage(event.Data)
	case "download.state":
		return downloadStateMessage(event.Data)
	case "engine.state":
		return engineStateMessage(event.Data)
	default:
		return Message{}, false
	}
}

func reportCreatedMessage(data json.RawMessage) (Message, bool) {
	var payload struct {
		Source string `json:"source"`
		Report struct {
			ReportId string `json:"report_id"`
		} `json:"report"`
	}
	if json.Unmarshal(data, &payload) == nil {
		if payload.Source == core.ReportEventSourceSweep || payload.Source == core.ReportEventSourceManual {
			return Message{}, false
		}
		if strings.TrimSpace(payload.Report.ReportId) != "" {
			return Message{
				Title: l10n.TR("desktop.notif.report_created.title"),
				Body:  l10n.TRf("desktop.notif.report_created.body_id", "id", payload.Report.ReportId),
			}, true
		}
	}
	return Message{
		Title: l10n.TR("desktop.notif.report_created.title"),
		Body:  l10n.TR("desktop.notif.report_created.body"),
	}, true
}

func runTaskCompletedCleanly(errVal *core.ApiError, exit *core.RunExit) bool {
	if errVal != nil {
		return false
	}
	if exit == nil {
		return true
	}
	if exit.ExitCode != 0 {
		return false
	}
	return exit.Completeness == nil || *exit.Completeness == "complete"
}

func runStateMessage(data json.RawMessage) (Message, bool) {
	var payload struct {
		Task struct {
			Kind       string         `json:"kind"`
			State      string         `json:"state"`
			Bundle     *string        `json:"bundle"`
			SweepID    string         `json:"sweep_id"`
			AutoReport bool           `json:"auto_report"`
			Exit       *core.RunExit  `json:"exit"`
			Error      *core.ApiError `json:"error"`
		} `json:"task"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return Message{}, false
	}
	if strings.TrimSpace(payload.Task.SweepID) != "" {
		return Message{}, false
	}
	cleanDone := runTaskCompletedCleanly(payload.Task.Error, payload.Task.Exit)
	if payload.Task.State == "done" && payload.Task.AutoReport && cleanDone {
		return Message{}, false
	}
	name := l10n.TR("desktop.notif.run.name_default")
	if payload.Task.Kind == "context_speed" {
		name = l10n.TR("desktop.notif.run.name_context_speed")
	} else if payload.Task.Bundle != nil && strings.TrimSpace(*payload.Task.Bundle) != "" {
		name = l10n.TRf("desktop.notif.run.name_bundle", "bundle", *payload.Task.Bundle)
	}
	switch payload.Task.State {
	case "done":
		if !cleanDone {
			return Message{
				Title: l10n.TRf("desktop.notif.run.failed.title", "name", name),
				Body:  l10n.TR("desktop.notif.run.failed.body"),
			}, true
		}
		return Message{
			Title: l10n.TRf("desktop.notif.run.done.title", "name", name),
			Body:  l10n.TR("desktop.notif.run.done.body"),
		}, true
	case "failed":
		return Message{
			Title: l10n.TRf("desktop.notif.run.failed.title", "name", name),
			Body:  l10n.TR("desktop.notif.run.failed.body"),
		}, true
	default:
		return Message{}, false
	}
}

func sweepStateMessage(data json.RawMessage) (Message, bool) {
	var payload struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Label string `json:"label"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return Message{}, false
	}
	label := strings.TrimSpace(payload.Label)
	switch payload.State {
	case core.SweepStateCompleted:
		body := l10n.TR("desktop.notif.sweep.done.body")
		if label != "" {
			body = l10n.TRf("desktop.notif.sweep.done.body_label", "label", label)
		}
		return Message{
			Title: l10n.TR("desktop.notif.sweep.done.title"),
			Body:  body,
		}, true
	case core.SweepStateInterrupted:
		body := l10n.TR("desktop.notif.sweep.interrupted.body")
		if label != "" {
			body = l10n.TRf("desktop.notif.sweep.interrupted.body_label", "label", label)
		}
		return Message{
			Title: l10n.TR("desktop.notif.sweep.interrupted.title"),
			Body:  body,
		}, true
	default:
		return Message{}, false
	}
}

func downloadStateMessage(data json.RawMessage) (Message, bool) {
	var payload struct {
		Task struct {
			Kind        string `json:"kind"`
			State       string `json:"state"`
			DisplayName string `json:"display_name"`
			OutName     string `json:"out_name"`
		} `json:"task"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return Message{}, false
	}
	if payload.Task.Kind == "engine_update" {
		target := strings.TrimSpace(payload.Task.DisplayName)
		if target == "" {
			target = strings.TrimSpace(payload.Task.OutName)
		}
		if target == "" {
			target = l10n.TR("desktop.notif.download.kind_engine")
		}
		switch payload.Task.State {
		case "done":
			return Message{
				Title: l10n.TR("notif.engine_update.done.title"),
				Body:  l10n.TRf("notif.engine_update.done.body", "target", target),
			}, true
		case "failed":
			return Message{
				Title: l10n.TR("notif.engine_update.failed.title"),
				Body:  l10n.TRf("notif.engine_update.failed.body", "target", target),
			}, true
		default:
			return Message{}, false
		}
	}
	if payload.Task.Kind == "polystrata" {
		label := strings.TrimSpace(payload.Task.DisplayName)
		if label == "" {
			label = "PolyStrata"
		}
		switch payload.Task.State {
		case "done":
			return Message{
				Title: l10n.TR("desktop.notif.download.polystrata.done.title"),
				Body:  l10n.TRf("desktop.notif.download.polystrata.done.body", "label", label),
			}, true
		case "failed":
			return Message{
				Title: l10n.TR("desktop.notif.download.polystrata.failed.title"),
				Body:  l10n.TRf("desktop.notif.download.polystrata.failed.body", "label", label),
			}, true
		default:
			return Message{}, false
		}
	}
	kind := l10n.TR("desktop.notif.download.kind_model")
	if core.IsEngineDownloadKind(payload.Task.Kind) {
		kind = l10n.TR("desktop.notif.download.kind_engine")
	}
	target := kind
	if strings.TrimSpace(payload.Task.OutName) != "" {
		target = l10n.TRf("desktop.notif.download.target", "kind", kind, "name", payload.Task.OutName)
	}
	switch payload.Task.State {
	case "done":
		return Message{
			Title: l10n.TRf("desktop.notif.download.done.title", "kind", kind),
			Body:  l10n.TRf("desktop.notif.download.done.body", "target", target),
		}, true
	case "failed":
		return Message{
			Title: l10n.TRf("desktop.notif.download.failed.title", "kind", kind),
			Body:  l10n.TRf("desktop.notif.download.failed.body", "target", target),
		}, true
	default:
		return Message{}, false
	}
}

func engineStateMessage(data json.RawMessage) (Message, bool) {
	var payload struct {
		Engine struct {
			State   string `json:"state"`
			SweepID string `json:"sweep_id"`
		} `json:"engine"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return Message{}, false
	}
	switch payload.Engine.State {
	case "failed":
		if strings.TrimSpace(payload.Engine.SweepID) != "" {
			return Message{}, false
		}
		return Message{
			Title: l10n.TR("desktop.notif.engine.failed.title"),
			Body:  l10n.TR("desktop.notif.engine.failed.body"),
		}, true
	case "orphaned":
		return Message{
			Title: l10n.TR("desktop.notif.engine.orphaned.title"),
			Body:  l10n.TR("desktop.notif.engine.orphaned.body"),
		}, true
	default:
		return Message{}, false
	}
}
