package mcp

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"inferyard/studio/internal/core"
)

func systemTools() []Tool {
	return append(systemReadTools(), systemWriteTools()...)
}

func systemReadTools() []Tool {
	return []Tool{
		{
			Meta: ToolMeta{
				Name:        "studio_status",
				Description: "Get InferYard Studio health, version, CLI readiness, active task/download/sweep summary, and bound paths.",
				InputSchema: objSchema(nil),
				Annotations: readOnlyAnnotations("Studio Status", false),
			},
			Handler: handleStudioStatus,
		},
		{
			Meta: ToolMeta{
				Name:        "studio_device",
				Description: "Get local or remote node hardware/device snapshot. Pass refresh=true to trigger a fresh hardware probe.",
				InputSchema: objSchema(map[string]any{
					"node_id": strProp("Target node ID; omit or 'local' for this machine."),
					"refresh": boolProp("When true, trigger a fresh hardware probe."),
				}),
				Annotations: readOnlyAnnotations("Studio Device", false),
			},
			Handler: handleStudioDevice,
		},
		{
			Meta: ToolMeta{
				Name:        "studio_recommendation",
				Description: "Get hardware-aware starter model and engine recommendation for this machine.",
				InputSchema: objSchema(nil),
				Annotations: readOnlyAnnotations("Starter Recommendation", false),
			},
			Handler: func(_ context.Context, svc *core.Service, _ json.RawMessage) (any, error) {
				return svc.RecommendedStarter(), nil
			},
		},
		{
			Meta: ToolMeta{
				Name:        "studio_events",
				Description: "Read recent Studio EventBus events or poll incrementally after a previous cursor ID string.",
				InputSchema: objSchema(map[string]any{
					"after_id": strProp("Return events strictly newer than this event ID string (from latest_id). Omit to fetch recent events."),
					"limit":    intProp("Maximum number of events to return (default 50, max 200)."),
				}),
				Annotations: readOnlyAnnotations("Studio Events", false),
			},
			Handler: handleStudioEvents,
		},
		{
			Meta: ToolMeta{
				Name:        "studio_settings_get",
				Description: "Read current Studio user settings and effective resolved settings.",
				InputSchema: objSchema(nil),
				Annotations: readOnlyAnnotations("Get Studio Settings", false),
			},
			Handler: func(_ context.Context, svc *core.Service, _ json.RawMessage) (any, error) {
				return svc.Settings(), nil
			},
		},
		{
			Meta: ToolMeta{
				Name:        "hf_mirror_probe",
				Description: "Probe whether the configured Hugging Face mirror endpoint serves metadata and weight downloads directly or redirects to Hugging Face origin hosts.",
				InputSchema: objSchema(nil),
				Annotations: readOnlyAnnotations("Probe Hugging Face Mirror", true),
			},
			Handler: func(ctx context.Context, svc *core.Service, _ json.RawMessage) (any, error) {
				return apiResult(svc.ProbeHFMirror(ctx))
			},
		},
	}
}

func systemWriteTools() []Tool {
	return []Tool{
		{
			Meta: ToolMeta{
				Name:        "studio_settings_update",
				Description: "Update Studio settings via patch keys (download_source, download_proxy, use_hf_mirror, theme, accent, font_size, language, reasoning_mode, minimize_to_tray, keep_services_on_quit, workspace_root, extra_models_roots) or add/remove an extra models root.",
				InputSchema: objSchema(map[string]any{
					"patch":                    objProp("Partial settings object passed to UpdateSettings."),
					"add_extra_models_root":    strProp("Optional absolute directory path to add as an extra models root."),
					"remove_extra_models_root": strProp("Optional directory path to remove from extra models roots."),
				}),
				Annotations: writeAnnotations("Update Studio Settings", true, false),
			},
			Handler: handleStudioSettingsUpdate,
		},
		{
			Meta: ToolMeta{
				Name:        "studio_provision",
				Description: "Ensure the local Studio environment is ready (directories, workspace init, hardware scan) or cancel an active setup.",
				InputSchema: objSchema(map[string]any{
					"action": enumProp("Environment setup action to perform.", "ensure", "cancel"),
				}, "action"),
				Annotations: writeAnnotations("Provision Studio", false, true),
			},
			Handler: handleStudioProvision,
		},
		{
			Meta: ToolMeta{
				Name:        "workspace_cleanup",
				Description: "Clean workspace artifacts on this machine or a remote node, or clean cached remote reports. Destructive: requires confirm=true.",
				InputSchema: objSchema(map[string]any{
					"scope":    enumProp("Cleanup target scope.", "local_workspace", "remote_report_cache", "node_workspace"),
					"node_id":  strProp("Required when scope='node_workspace'."),
					"node_ids": strArrayProp("Optional node IDs to filter when scope='remote_report_cache'."),
					"confirm":  boolProp("Must be true to execute cleanup."),
				}, "scope", "confirm"),
				Annotations: destructiveAnnotations("Clean Workspace", false),
			},
			Handler: handleWorkspaceCleanup,
		},
	}
}

func handleStudioStatus(_ context.Context, svc *core.Service, _ json.RawMessage) (any, error) {
	return map[string]any{
		"status":          svc.Status(),
		"readiness":       svc.Readiness(),
		"environment":     svc.EnvironmentStatus(),
		"active_sweep_id": svc.ActiveSweepID(),
		"bound_paths":     svc.BoundPaths(),
	}, nil
}

func handleStudioDevice(ctx context.Context, svc *core.Service, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[struct {
		NodeID  string `json:"node_id"`
		Refresh bool   `json:"refresh"`
	}](raw)
	if err != nil {
		return nil, err
	}
	return routeNodeResult(args.NodeID, func() (any, error) {
		if args.Refresh {
			if apiE := svc.RefreshDevice(); apiE != nil {
				return nil, apiErr(apiE)
			}
		}
		return svc.Device(), nil
	}, func(nodeID string) (any, error) {
		if args.Refresh {
			return apiResult(svc.RefreshNodeDevice(ctx, nodeID))
		}
		snap, err := fetchRemoteNode(svc, nodeID)
		if err != nil {
			return nil, err
		}
		return snap.DeviceSnapshot, nil
	})
}

func handleStudioEvents(_ context.Context, svc *core.Service, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[struct {
		AfterID json.RawMessage `json:"after_id"`
		Limit   int             `json:"limit"`
	}](raw)
	if err != nil {
		return nil, err
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	type eventWire struct {
		ID   string          `json:"id"`
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	toWire := func(in []core.Event) []eventWire {
		out := make([]eventWire, len(in))
		for i, ev := range in {
			out[i] = eventWire{ID: strconv.FormatUint(ev.ID, 10), Type: ev.Type, Data: ev.Data}
		}
		return out
	}
	trimmedAfter := strings.TrimSpace(string(args.AfterID))
	if trimmedAfter != "" && trimmedAfter != "null" {
		var afterStr string
		if trimmedAfter[0] == '"' {
			if err := json.Unmarshal(args.AfterID, &afterStr); err != nil {
				return nil, newToolError("invalid_request", "invalid after_id string")
			}
		} else {
			afterStr = trimmedAfter
		}
		afterVal, parseErr := strconv.ParseUint(strings.TrimSpace(afterStr), 10, 64)
		if parseErr != nil {
			return nil, newToolError("invalid_request", "after_id must be an unsigned integer or decimal string")
		}
		events, resync, latest := svc.Bus.After(afterVal)
		hasMore := false
		pageCursor := latest
		if len(events) > limit {
			events = events[:limit]
			hasMore = true
			pageCursor = events[len(events)-1].ID
		} else if len(events) > 0 {
			pageCursor = events[len(events)-1].ID
		}
		return map[string]any{
			"events":    toWire(events),
			"resync":    resync,
			"has_more":  hasMore,
			"latest_id": strconv.FormatUint(pageCursor, 10),
		}, nil
	}
	events, latest := svc.Bus.Recent(limit)
	return map[string]any{
		"events":    toWire(events),
		"resync":    false,
		"latest_id": strconv.FormatUint(latest, 10),
	}, nil
}

func handleStudioSettingsUpdate(_ context.Context, svc *core.Service, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[struct {
		Patch                 map[string]json.RawMessage `json:"patch"`
		AddExtraModelsRoot    string                     `json:"add_extra_models_root"`
		RemoveExtraModelsRoot string                     `json:"remove_extra_models_root"`
	}](raw)
	if err != nil {
		return nil, err
	}
	var resp core.SettingsResponse
	updated := false
	if len(args.Patch) > 0 {
		r, apiE := svc.UpdateSettings(args.Patch)
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		resp, updated = r, true
	}
	if dir := strings.TrimSpace(args.AddExtraModelsRoot); dir != "" {
		r, apiE := svc.AddExtraModelsRoot(dir)
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		resp, updated = r, true
	}
	if dir := strings.TrimSpace(args.RemoveExtraModelsRoot); dir != "" {
		r, apiE := svc.RemoveExtraModelsRoot(dir)
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		resp, updated = r, true
	}
	if !updated {
		return nil, newToolError("invalid_request", "provide patch, add_extra_models_root, or remove_extra_models_root")
	}
	return resp, nil
}

func handleStudioProvision(ctx context.Context, svc *core.Service, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[struct {
		Action string `json:"action"`
	}](raw)
	if err != nil {
		return nil, err
	}
	switch args.Action {
	case "ensure":
		state, apiE := svc.EnsureEnvironment(ctx)
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		return map[string]any{"action": "ensure", "environment": state}, nil
	case "cancel":
		state := svc.CancelEnvironmentSetup()
		return map[string]any{"action": "cancel", "environment": state}, nil
	default:
		return nil, newToolError("invalid_request", "action must be ensure or cancel")
	}
}

func handleWorkspaceCleanup(ctx context.Context, svc *core.Service, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[struct {
		Scope   string   `json:"scope"`
		NodeID  string   `json:"node_id"`
		NodeIDs []string `json:"node_ids"`
		Confirm bool     `json:"confirm"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := requireConfirm(args.Confirm, "workspace_cleanup"); err != nil {
		return nil, err
	}
	switch args.Scope {
	case "local_workspace":
		res, apiE := svc.CleanWorkspaceArtifacts()
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		return res, nil
	case "remote_report_cache":
		res, apiE := svc.CleanRemoteReportCache(args.NodeIDs...)
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		return res, nil
	case "node_workspace":
		if err := requireNonEmpty(args.NodeID, "node_id"); err != nil {
			return nil, err
		}
		res, apiE := svc.CleanNodeWorkspace(ctx, args.NodeID)
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		return res, nil
	default:
		return nil, newToolError("invalid_request", "scope must be local_workspace, remote_report_cache, or node_workspace")
	}
}
