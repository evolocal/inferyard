package desktop

import (
	"context"
	"encoding/json"
	"strings"

	"inferyard/internal/engine"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type Message struct{ Title, Body string }

func SubscribeWithFilter(ctx context.Context, bus *core.EventBus, suppress func(core.Event) bool, show func(Message) error, logf func(string, ...any)) {
	wake, unsub, cursor := bus.Subscribe()
	go func() {
		defer unsub()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				events, gap, next := bus.After(cursor)
				cursor = next
				if gap {
					logf("desktop notification events exceeded replay buffer")
					continue
				}
				for _, ev := range events {
					if ctx.Err() != nil {
						return
					}
					if suppress != nil && suppress(ev) {
						continue
					}
					if msg, ok := messageFor(ev); ok {
						if err := show(msg); err != nil {
							logf("desktop notification delivery failed: %v", err)
						}
					}
				}
			}
		}
	}()
}

func decodeEvent[T any](raw json.RawMessage) (out T, ok bool) {
	return out, json.Unmarshal(raw, &out) == nil
}

func messageFor(event core.Event) (Message, bool) {
	switch event.Type {
	case "report.created":
		if p, ok := decodeEvent[struct {
			Source string `json:"source"`
			Report struct {
				ReportId string `json:"report_id"`
			} `json:"report"`
		}](event.Data); ok {
			if p.Source == core.ReportEventSourceSweep || p.Source == core.ReportEventSourceManual {
				return Message{}, false
			}
			if strings.TrimSpace(p.Report.ReportId) != "" {
				return Message{l10n.TR("desktop.notif.report_created.title"), l10n.TRf("desktop.notif.report_created.body_id", "id", p.Report.ReportId)}, true
			}
		}
		return Message{l10n.TR("desktop.notif.report_created.title"), l10n.TR("desktop.notif.report_created.body")}, true

	case "run.state":
		p, ok := decodeEvent[struct {
			Task struct {
				Kind       string         `json:"kind"`
				State      string         `json:"state"`
				SweepID    string         `json:"sweep_id"`
				Bundle     *string        `json:"bundle"`
				AutoReport bool           `json:"auto_report"`
				Exit       *core.RunExit  `json:"exit"`
				Error      *core.ApiError `json:"error"`
			} `json:"task"`
		}](event.Data)
		t := p.Task
		clean := t.Error == nil && (t.Exit == nil || (t.Exit.ExitCode == 0 && (t.Exit.Completeness == nil || *t.Exit.Completeness == "complete")))
		if !ok || strings.TrimSpace(t.SweepID) != "" || (t.State != "done" && t.State != "failed") || (t.State == "done" && t.AutoReport && clean) {
			return Message{}, false
		}
		name := l10n.TR("desktop.notif.run.name_default")
		if t.Kind == "context_speed" {
			name = l10n.TR("desktop.notif.run.name_context_speed")
		} else if t.Bundle != nil && strings.TrimSpace(*t.Bundle) != "" {
			name = l10n.TRf("desktop.notif.run.name_bundle", "bundle", *t.Bundle)
		}
		st := "failed"
		if t.State == "done" && clean {
			st = "done"
		}
		return Message{l10n.TRf("desktop.notif.run."+st+".title", "name", name), l10n.TR("desktop.notif.run." + st + ".body")}, true

	case "sweep.updated":
		p, ok := decodeEvent[struct{ State, Label string }](event.Data)
		prefix := map[string]string{core.SweepStateCompleted: "desktop.notif.sweep.done", core.SweepStateInterrupted: "desktop.notif.sweep.interrupted"}[p.State]
		if !ok || prefix == "" {
			return Message{}, false
		}
		if label := strings.TrimSpace(p.Label); label != "" {
			return Message{l10n.TR(prefix + ".title"), l10n.TRf(prefix+".body_label", "label", label)}, true
		}
		return Message{l10n.TR(prefix + ".title"), l10n.TR(prefix + ".body")}, true

	case "download.state":
		p, ok := decodeEvent[struct {
			Task struct {
				Kind        string `json:"kind"`
				State       string `json:"state"`
				DisplayName string `json:"display_name"`
				OutName     string `json:"out_name"`
			} `json:"task"`
		}](event.Data)
		t := p.Task
		if !ok || (t.State != "done" && t.State != "failed") {
			return Message{}, false
		}
		switch t.Kind {
		case "engine_update":
			return Message{l10n.TR("notif.engine_update." + t.State + ".title"), l10n.TRf("notif.engine_update."+t.State+".body", "target", firstNonEmpty(t.DisplayName, t.OutName, l10n.TR("desktop.notif.download.kind_engine")))}, true
		case "polystrata":
			return Message{l10n.TR("desktop.notif.download.polystrata." + t.State + ".title"), l10n.TRf("desktop.notif.download.polystrata."+t.State+".body", "label", firstNonEmpty(t.DisplayName, engine.DisplayName(t.Kind)))}, true
		default:
			kind := l10n.TR("desktop.notif.download.kind_model")
			if core.IsEngineDownloadKind(t.Kind) {
				kind = l10n.TR("desktop.notif.download.kind_engine")
			}
			target := kind
			if strings.TrimSpace(t.OutName) != "" {
				target = l10n.TRf("desktop.notif.download.target", "kind", kind, "name", t.OutName)
			}
			return Message{l10n.TRf("desktop.notif.download."+t.State+".title", "kind", kind), l10n.TRf("desktop.notif.download."+t.State+".body", "target", target)}, true
		}

	case "engine.state":
		p, ok := decodeEvent[struct {
			Engine struct {
				State   string `json:"state"`
				SweepID string `json:"sweep_id"`
			} `json:"engine"`
		}](event.Data)
		if !ok {
			return Message{}, false
		}
		if p.Engine.State == "failed" && strings.TrimSpace(p.Engine.SweepID) == "" {
			return Message{l10n.TR("desktop.notif.engine.failed.title"), l10n.TR("desktop.notif.engine.failed.body")}, true
		}
		if p.Engine.State == "orphaned" {
			return Message{l10n.TR("desktop.notif.engine.orphaned.title"), l10n.TR("desktop.notif.engine.orphaned.body")}, true
		}
	}
	return Message{}, false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
