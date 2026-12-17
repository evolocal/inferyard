package mcp

import (
	"context"
	"encoding/json"
	"strings"

	"inferyard/studio/internal/core"
)

func sweepTools() []Tool {
	return []Tool{
		{
			Meta: ToolMeta{
				Name:        "sweep_plan",
				Description: "Plan a Config Sweep (parameter grid) or Combo Sweep (multi model/engine matrix) without starting any services.",
				InputSchema: objSchema(map[string]any{
					"node_id": strProp("Target node ID; omit or 'local' for this machine."),
					"mode":    enumProp("Plan mode.", "params", "combo"),
					"base":    objProp("StandaloneStartRequest base config (for mode='params')."),
					"axes":    arrayProp("SweepAxis array [{field, values}] (for mode='params').", objProp("SweepAxis")),
					"combo":   objProp("SweepComboRequest {engines, models, context_size, promote_k, round2_axes} (for mode='combo')."),
				}, "mode"),
				Annotations: readOnlyAnnotations("Plan Config Sweep", false),
			},
			Handler: handleSweepPlan,
		},
		{
			Meta: ToolMeta{
				Name:        "sweep_start",
				Description: "Start a Config Sweep or Combo Sweep batch on this machine or a remote node. Optionally screen each candidate with zh-smoke via smoke_enabled and smoke_min_pass_rate in (0, 1] (omit or pass 0 for default 0.75) before running zh-core on the same service.",
				InputSchema: objSchema(map[string]any{
					"node_id":                 strProp("Target node ID; omit or 'local' for this machine."),
					"base":                    objProp("StandaloneStartRequest base config (parameter sweep)."),
					"axes":                    arrayProp("SweepAxis array [{field, values}].", objProp("SweepAxis")),
					"combo":                   objProp("Optional SweepComboRequest for combo sweep mode."),
					"reasoning_mode":          enumProp("Optional reasoning mode.", "off", "on"),
					"speed_floor_tps":         numProp("Optional minimum decode speed floor in tokens/sec."),
					"smoke_enabled":           boolProp("When true, screen each candidate with zh-smoke before running zh-core on the same service."),
					"smoke_min_pass_rate":     numProp("Optional zh-smoke minimum pass rate in (0, 1] when smoke_enabled is true; omit or pass 0 to use default 0.75."),
					"stop_running_services":   boolProp("When true, allow stopping conflicting running services."),
					"confirmed_stop_services": strArrayProp("Service IDs explicitly confirmed to stop before starting sweep."),
				}),
				Annotations: writeAnnotations("Start Config Sweep", false, false),
			},
			Handler: handleSweepStart,
		},
		{
			Meta: ToolMeta{
				Name:        "sweep_control",
				Description: "Continue an interrupted Config Sweep batch or cancel a running sweep.",
				InputSchema: objSchema(map[string]any{
					"action":                  enumProp("Control action.", "continue", "cancel"),
					"sweep_id":                strProp("Sweep ID."),
					"stop_running_services":   boolProp("For action='continue': allow stopping conflicting running services."),
					"confirmed_stop_services": strArrayProp("For action='continue': service IDs explicitly confirmed to stop."),
				}, "action", "sweep_id"),
				Annotations: writeAnnotations("Control Config Sweep", false, false),
			},
			Handler: handleSweepControl,
		},
		{
			Meta: ToolMeta{
				Name:        "sweep_get",
				Description: "Load a single Config Sweep record by sweep_id, or list all sweeps plus active_sweep_id when sweep_id is omitted.",
				InputSchema: objSchema(map[string]any{
					"sweep_id": strProp("Sweep ID; omit to list all sweep records."),
				}),
				Annotations: readOnlyAnnotations("Get Config Sweep", false),
			},
			Handler: handleSweepGet,
		},
	}
}

func handleSweepPlan(_ context.Context, svc *core.Service, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[struct {
		NodeID string                      `json:"node_id"`
		Mode   string                      `json:"mode"`
		Base   core.StandaloneStartRequest `json:"base"`
		Axes   []core.SweepAxis            `json:"axes"`
		Combo  *core.SweepComboRequest     `json:"combo"`
	}](raw)
	if err != nil {
		return nil, err
	}
	nodeID := normalizeNodeID(args.NodeID)
	switch args.Mode {
	case "params":
		plan, apiE := svc.PlanSweepOn(nodeID, core.SweepPlanRequest{Base: args.Base, Axes: args.Axes})
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		return plan, nil
	case "combo":
		if args.Combo == nil {
			return nil, newToolError("invalid_request", "combo payload is required for mode='combo'")
		}
		plan, apiE := svc.PlanSweepCombosOn(nodeID, *args.Combo)
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		return plan, nil
	default:
		return nil, newToolError("invalid_request", "mode must be params or combo")
	}
}

func handleSweepStart(ctx context.Context, svc *core.Service, raw json.RawMessage) (any, error) {
	req, err := decodeArgs[core.SweepStartRequest](raw)
	if err != nil {
		return nil, err
	}
	rec, apiE := svc.StartSweep(ctx, req)
	if apiE != nil {
		return nil, apiErr(apiE)
	}
	return rec, nil
}

func handleSweepControl(ctx context.Context, svc *core.Service, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[struct {
		Action                string   `json:"action"`
		SweepID               string   `json:"sweep_id"`
		StopRunningServices   bool     `json:"stop_running_services"`
		ConfirmedStopServices []string `json:"confirmed_stop_services"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := requireNonEmpty(args.SweepID, "sweep_id"); err != nil {
		return nil, err
	}
	switch args.Action {
	case "continue":
		rec, apiE := svc.ContinueSweep(ctx, args.SweepID, args.StopRunningServices, args.ConfirmedStopServices...)
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		return rec, nil
	case "cancel":
		if apiE := svc.CancelSweep(args.SweepID); apiE != nil {
			return nil, apiErr(apiE)
		}
		return map[string]any{"cancelled": true, "sweep_id": args.SweepID}, nil
	default:
		return nil, newToolError("invalid_request", "action must be continue or cancel")
	}
}

func handleSweepGet(_ context.Context, svc *core.Service, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[struct {
		SweepID string `json:"sweep_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(args.SweepID) != "" {
		rec, apiE := svc.LoadSweep(args.SweepID)
		if apiE != nil {
			return nil, apiErr(apiE)
		}
		return rec, nil
	}
	sweeps, unreadable, apiE := svc.ListSweepsStatus()
	if apiE != nil {
		return nil, apiErr(apiE)
	}
	return map[string]any{
		"active_sweep_id":  svc.ActiveSweepID(),
		"unreadable_count": unreadable,
		"sweeps":           sweeps,
	}, nil
}
