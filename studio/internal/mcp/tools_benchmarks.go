package mcp

import (
	"context"
	"strings"

	"inferyard/studio/internal/core"
)

func benchmarkAndReportTools() []Tool {
	return []Tool{
		toolDef("runs_list", "List active/queued benchmark runs (local or remote), plus optional local run history and workspace progress.", annRO("List Benchmark Runs", false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID          string `json:"node_id"`
				IncludeHistory  bool   `json:"include_history" desc:"Local only: include scanned run history batches and standalone runs."`
				IncludeProgress bool   `json:"include_progress" desc:"Local only: include CLI workspace progress check."`
			}) (any, error) {
				if !isLocalNode(a.NodeID) {
					id := normalizeNodeID(a.NodeID)
					snap, err := fetchRemoteNode(svc, id)
					return M{"node_id": id, "online": snap.Online, "jobs": snap.Jobs}, err
				}
				out := M{"node_id": core.LocalNodeID, "tasks": svc.RunTasks()}
				if a.IncludeHistory {
					h, err := svc.History()
					if err != nil {
						return nil, apiErr(err)
					}
					out["history"] = h
				}
				if a.IncludeProgress {
					p, err := svc.Progress(ctx)
					if err != nil {
						return nil, apiErr(err)
					}
					out["progress"] = p
				}
				return out, nil
			}),
		toolDef("run_detail", "Get live task status, case progress, and resource telemetry samples for a local or remote benchmark task.", annRO("Get Run Detail", false),
			func(_ context.Context, svc *core.Service, a struct {
				NodeID string `json:"node_id"`
				TaskID string `json:"task_id" req:"1" desc:"Run task ID."`
			}) (any, error) {
				if isLocalNode(a.NodeID) {
					return apiResult(svc.RunDetail(a.TaskID))
				}
				return apiResult(svc.NodeRunDetail(normalizeNodeID(a.NodeID), a.TaskID))
			}),
		toolDef("benchmark_start", "Start benchmark runs on this machine or a remote node, either by (model_name + engine_name + bundles) or by explicit config_paths.", annW("Start Benchmark", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID              string   `json:"node_id"`
				ModelName           string   `json:"model_name" desc:"Model name for candidate benchmark mode."`
				EngineName          string   `json:"engine_name" desc:"Engine name for candidate benchmark mode."`
				Bundles             []string `json:"bundles" desc:"Benchmark bundle names (e.g. ['zh-core', 'zh-svg-pelican', 'zh-os-ops'])."`
				ContextSize         int64    `json:"context_size" desc:"Optional context window override (remote candidate mode)."`
				ReasoningMode       string   `json:"reasoning_mode" enum:"off,on" desc:"Optional reasoning/thinking mode."`
				ServiceID           string   `json:"service_id" desc:"Optional running service ID to reuse for benchmarking."`
				Endpoint            string   `json:"endpoint" desc:"Local only: explicit endpoint URL to reuse."`
				ServicePID          int64    `json:"service_pid" desc:"Local only: explicit service PID paired with endpoint."`
				ConfigPaths         []string `json:"config_paths" desc:"Explicit candidate config paths (alternative to model_name/engine_name)."`
				AllowSingleBundle   *bool    `json:"allow_single_bundle" desc:"Allow starting a single bundle without the full default suite."`
				InitialExclusivity  string   `json:"initial_exclusivity" desc:"Optional exclusivity marker."`
				ForceMemoryOverride bool     `json:"force_memory_override" desc:"Allow overriding memory budget rejection and mark run evidence with memory_override=true."`
			}) (any, error) {
				id := normalizeNodeID(a.NodeID)
				if len(a.ConfigPaths) > 0 {
					req := core.StartRunsRequest{ConfigPaths: a.ConfigPaths, AllowSingleBundle: a.AllowSingleBundle, InitialExclusivity: a.InitialExclusivity}
					if isLocalNode(id) {
						t, err := svc.StartRuns(req)
						return apiNodeEnv(id, "tasks", t, err)
					}
					t, err := svc.StartNodeBenchmark(ctx, id, req)
					return apiNodeEnv(id, "tasks", t, err)
				}
				if err := need("model_name", a.ModelName, "engine_name", a.EngineName); err != nil {
					return nil, err
				}
				if !isLocalNode(id) {
					return apiResult(svc.StartNodeCandidateBenchmark(ctx, id, core.RemoteCandidateBenchmarkRequest{
						ModelName: a.ModelName, EngineName: a.EngineName, Bundles: a.Bundles, ContextSize: a.ContextSize,
						ReasoningMode: a.ReasoningMode, ReuseServiceID: a.ServiceID, InitialExclusivity: a.InitialExclusivity,
						ForceMemoryOverride: a.ForceMemoryOverride,
					}))
				}
				endpoint, pid := a.Endpoint, a.ServicePID
				var existing *core.EngineState
				if strings.TrimSpace(a.ServiceID) != "" {
					st, ok := svc.ManagedService(a.ServiceID)
					if !ok {
						return nil, newToolError("not_found", "specified service_id not found")
					}
					existing = &st
					if endpoint == "" {
						endpoint = st.Endpoint
					}
					if pid == 0 {
						pid = st.Pid
					}
				}
				cands, err := svc.PrepareLocalCandidates(ctx, core.LocalCandidateRequest{
					ModelName: a.ModelName, EngineName: a.EngineName, Bundles: a.Bundles, ServicePID: pid, Endpoint: endpoint,
					ReasoningMode: a.ReasoningMode, ForceMemoryOverride: a.ForceMemoryOverride,
				})
				if err != nil {
					return nil, apiErr(err)
				}
				tasks, err := svc.StartCandidateRuns(core.CandidateRunsRequest{
					Candidates: cands, AllowSingleBundle: a.AllowSingleBundle != nil && *a.AllowSingleBundle,
					ExistingService: existing, InitialExclusivity: a.InitialExclusivity, ForceMemoryOverride: a.ForceMemoryOverride,
				})
				return apiNodeEnv(id, "tasks", tasks, err)
			}),
		toolDef("eval_url_start", "Start the end-to-end URL workflow from a Hugging Face or ModelScope URL: zero-download preflight, download, optional service start, and optional benchmark (default suites ['zh-core']; mode 'download', 'run', or 'eval'). Progress is shown live in the Studio UI on this machine or a remote node_id. Never pass a raw token; pass only the token_env environment variable name. Security advisory blocks cannot be bypassed.", annW("Evaluate Model from URL", false, true),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID              string   `json:"node_id"`
				SourceURL           string   `json:"source_url" req:"1" desc:"Hugging Face or ModelScope model URL."`
				Variant             string   `json:"variant" desc:"Optional variant ID, quantization, or filename from model_resolve_url; omit or 'auto' for the recommended variant."`
				Mode                string   `json:"mode" enum:"download,run,eval" desc:"Workflow mode: download only, download and start service, or download and run evaluation (default 'eval')."`
				Suites              []string `json:"suites" desc:"Optional eval suites (default ['zh-core'])."`
				ContextSize         int64    `json:"context_size" desc:"Optional context window override for service start or benchmark."`
				Engine              string   `json:"engine" desc:"Optional engine name override; omit to auto-select."`
				TokenEnv            string   `json:"token_env" desc:"Optional environment variable name holding an auth token (never pass raw secrets)."`
				OutName             string   `json:"out_name" desc:"Optional model output name."`
				AllowUnsafeModel    bool     `json:"allow_unsafe_model" desc:"Allow overriding a heuristic security block when can_override is true; confirmed advisories can never be overridden."`
				ForceMemoryOverride bool     `json:"force_memory_override" desc:"Allow overriding memory budget soft blocks and mark resulting benchmark runs with memory_override=true."`
			}) (any, error) {
				return apiResult(svc.StartURLEval(ctx, core.URLEvalRequest{
					NodeID: a.NodeID, SourceURL: a.SourceURL, Variant: a.Variant, Mode: a.Mode, Suites: a.Suites,
					ContextSize: a.ContextSize, Engine: a.Engine, TokenEnv: a.TokenEnv, OutName: a.OutName,
					AllowUnsafeModel: a.AllowUnsafeModel, ForceMemoryOverride: a.ForceMemoryOverride,
				}))
			}),
		toolDef("benchmark_control", "Cancel, resume, or rerun a benchmark task on this machine or a remote node.", annW("Control Benchmark", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID            string   `json:"node_id"`
				Action            string   `json:"action" req:"1" enum:"cancel,resume,rerun" desc:"Control action."`
				TaskID            string   `json:"task_id" when:"action=cancel" desc:"Task/job ID (for action='cancel')."`
				FromRun           string   `json:"from_run" when:"action=resume" desc:"Run path or run ID to resume (for action='resume')."`
				EndpointURL       *string  `json:"endpoint_url" desc:"Optional endpoint URL override for resume."`
				ServerPID         *int64   `json:"server_pid" desc:"Optional server PID override for resume."`
				ConfigPaths       []string `json:"config_paths" desc:"Config paths for remote action='rerun'."`
				AllowSingleBundle *bool    `json:"allow_single_bundle" desc:"Allow single bundle for remote rerun."`
			}) (any, error) {
				id := normalizeNodeID(a.NodeID)
				switch a.Action {
				case "cancel":
					if isLocalNode(id) {
						return apiResult(svc.CancelRun(a.TaskID))
					}
					return apiResult(svc.CancelNodeBenchmark(ctx, id, a.TaskID))
				case "resume":
					req := core.ResumeRunRequest{FromRun: a.FromRun, EndpointUrl: a.EndpointURL, ServerPid: a.ServerPID}
					if isLocalNode(id) {
						return apiResult(svc.Resume(req))
					}
					t, err := svc.ResumeNodeBenchmark(ctx, id, req)
					return apiNodeEnv(id, "tasks", t, err)
				default:
					if isLocalNode(id) {
						return nil, invalidReq("use benchmark_start for local reruns; action='rerun' is for remote nodes")
					}
					t, err := svc.RerunNodeBenchmark(ctx, id, core.NodeBenchmarkStartRequest{ConfigPaths: a.ConfigPaths, AllowSingleBundle: a.AllowSingleBundle})
					return apiNodeEnv(id, "tasks", t, err)
				}
			}),
		toolDef("agent_bench_drivers", "List detected coding-agent CLI drivers (dima, codex, pi, dsh, or external extensions), versions, and availability on this machine or a remote node.", annRO("List Agent Benchmark Drivers", false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID string `json:"node_id"`
			}) (any, error) {
				id := normalizeNodeID(a.NodeID)
				drivers, err := svc.DetectNodeAgentDrivers(ctx, id)
				return apiNodeEnv(id, "drivers", drivers, err)
			}),
		toolDef("agent_bench_start", "Start a 128K–256K Agent Interaction benchmark with any built-in or external coding-agent CLI driver (dima, codex, pi, dsh, or external extensions) on this machine or a remote node.", annW("Start Agent Interaction Benchmark", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID        string `json:"node_id"`
				Model         string `json:"model" req:"1" desc:"Model name."`
				Engine        string `json:"engine" req:"1" desc:"Engine name."`
				AgentID       string `json:"agent_id" req:"1" desc:"Coding-agent CLI driver ID (dima, codex, pi, dsh, or an installed external extension ID from agent_bench_drivers)."`
				Context       int    `json:"context" desc:"Target context tier (131072, 204800 default, or 262144)."`
				Scenario      string `json:"scenario" desc:"Optional scenario ID (default agent-repo-debug-v1)."`
				ReasoningMode string `json:"reasoning_mode" enum:"off" desc:"Thinking/reasoning mode (only 'off' is supported; agent-interaction does not override per-request thinking mode)."`
				Repeats       int    `json:"repeats" desc:"Optional repeat count (only 1 is supported; omit or pass 1)."`
			}) (any, error) {
				req := core.StartAgentBenchRequest{
					Model:         a.Model,
					Engine:        a.Engine,
					AgentID:       a.AgentID,
					Context:       a.Context,
					Scenario:      a.Scenario,
					ReasoningMode: a.ReasoningMode,
					Repeats:       a.Repeats,
				}
				if isLocalNode(a.NodeID) {
					return apiResult(svc.StartAgentBench(req))
				}
				return apiResult(svc.StartNodeAgentBench(ctx, normalizeNodeID(a.NodeID), req))
			}),
		toolDef("agent_bench_get", "Read a specific Agent Interaction benchmark result by task_id (local or remote), or list local Agent Interaction history when task_id is omitted.", annRO("Get Agent Interaction Result", false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID string `json:"node_id"`
				TaskID string `json:"task_id" desc:"Agent Interaction task ID; omit on local node to list history."`
			}) (any, error) {
				if strings.TrimSpace(a.TaskID) == "" {
					if !isLocalNode(a.NodeID) {
						return nil, invalidReq("task_id is required for remote nodes")
					}
					t, err := svc.AgentBenchHistory()
					return apiNodeEnv(core.LocalNodeID, "tasks", t, err)
				}
				if isLocalNode(a.NodeID) {
					return apiResult(svc.ReadAgentBench(ctx, a.TaskID))
				}
				return apiResult(svc.ReadNodeAgentBench(ctx, normalizeNodeID(a.NodeID), a.TaskID))
			}),

		toolDef("sweep_plan", "Plan a Config Sweep (parameter grid) or Combo Sweep (multi model/engine matrix) without starting any services.", annRO("Plan Config Sweep", false),
			func(_ context.Context, svc *core.Service, a struct {
				NodeID string                      `json:"node_id"`
				Mode   string                      `json:"mode" req:"1" enum:"params,combo" desc:"Plan mode."`
				Base   core.StandaloneStartRequest `json:"base" desc:"StandaloneStartRequest base config (for mode='params')."`
				Axes   []core.SweepAxis            `json:"axes" desc:"SweepAxis array [{field, values}] (for mode='params')."`
				Combo  *core.SweepComboRequest     `json:"combo" when:"mode=combo" desc:"SweepComboRequest {engines, models, context_size, promote_k, round2_axes} (for mode='combo')."`
			}) (any, error) {
				id := normalizeNodeID(a.NodeID)
				if a.Mode == "params" {
					return apiResult(svc.PlanSweepOn(id, core.SweepPlanRequest{Base: a.Base, Axes: a.Axes}))
				}
				return apiResult(svc.PlanSweepCombosOn(id, *a.Combo))
			}),
		toolDef("sweep_start", "Start a Config Sweep or Combo Sweep batch on this machine or a remote node. Optionally screen each candidate with zh-smoke via smoke_enabled and smoke_min_pass_rate in (0, 1] (omit or pass 0 for default 0.75) before running zh-core on the same service.", annW("Start Config Sweep", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID                string                      `json:"node_id"`
				Base                  core.StandaloneStartRequest `json:"base" desc:"StandaloneStartRequest base config (parameter sweep)."`
				Axes                  []core.SweepAxis            `json:"axes" desc:"SweepAxis array [{field, values}]."`
				Combo                 *core.SweepComboRequest     `json:"combo" desc:"Optional SweepComboRequest for combo sweep mode."`
				ReasoningMode         string                      `json:"reasoning_mode" enum:"off,on" desc:"Optional reasoning mode."`
				SpeedFloorTPS         float64                     `json:"speed_floor_tps" desc:"Optional minimum decode speed floor in tokens/sec."`
				SmokeEnabled          bool                        `json:"smoke_enabled" desc:"When true, screen each candidate with zh-smoke before running zh-core on the same service."`
				SmokeMinPassRate      float64                     `json:"smoke_min_pass_rate" desc:"Optional zh-smoke minimum pass rate in (0, 1] when smoke_enabled is true; omit or pass 0 to use default 0.75."`
				StopRunningServices   bool                        `json:"stop_running_services" desc:"When true, allow stopping conflicting running services."`
				ConfirmedStopServices []string                    `json:"confirmed_stop_services" desc:"Service IDs explicitly confirmed to stop before starting sweep."`
			}) (any, error) {
				return apiResult(svc.StartSweep(ctx, core.SweepStartRequest{
					NodeID: a.NodeID, Base: a.Base, Axes: a.Axes, Combo: a.Combo, ReasoningMode: a.ReasoningMode,
					SpeedFloorTPS: a.SpeedFloorTPS, SmokeEnabled: a.SmokeEnabled, SmokeMinPassRate: a.SmokeMinPassRate,
					StopRunningServices: a.StopRunningServices, ConfirmedStopServices: a.ConfirmedStopServices,
				}))
			}),
		toolDef("sweep_control", "Continue an interrupted Config Sweep batch or cancel a running sweep.", annW("Control Config Sweep", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				Action                string   `json:"action" req:"1" enum:"continue,cancel" desc:"Control action."`
				SweepID               string   `json:"sweep_id" req:"1" desc:"Sweep ID."`
				StopRunningServices   bool     `json:"stop_running_services" desc:"For action='continue': allow stopping conflicting running services."`
				ConfirmedStopServices []string `json:"confirmed_stop_services" desc:"For action='continue': service IDs explicitly confirmed to stop."`
			}) (any, error) {
				if a.Action == "continue" {
					return apiResult(svc.ContinueSweep(ctx, a.SweepID, a.StopRunningServices, a.ConfirmedStopServices...))
				}
				return apiOk(svc.CancelSweep(a.SweepID), M{"cancelled": true, "sweep_id": a.SweepID})
			}),
		toolDef("sweep_get", "Load a single Config Sweep record by sweep_id, or list all sweeps plus active_sweep_id when sweep_id is omitted.", annRO("Get Config Sweep", false),
			func(_ context.Context, svc *core.Service, a struct {
				SweepID string `json:"sweep_id" desc:"Sweep ID; omit to list all sweep records."`
			}) (any, error) {
				if strings.TrimSpace(a.SweepID) != "" {
					return apiResult(svc.LoadSweep(a.SweepID))
				}
				sweeps, unreadable, err := svc.ListSweepsStatus()
				return apiOk(err, M{"active_sweep_id": svc.ActiveSweepID(), "unreadable_count": unreadable, "sweeps": sweeps})
			}),

		toolDef("reports_list", "List all local and imported remote benchmark reports.", annRO("List Reports", false),
			func(_ context.Context, svc *core.Service, a struct {
				LocalOnly bool `json:"local_only" desc:"When true, list only local reports along with reports_root."`
			}) (any, error) {
				if a.LocalOnly {
					root, reports, err := svc.Reports()
					return apiOk(err, M{"reports_root": root, "reports": reports})
				}
				reports, err := svc.AllReports()
				return apiOk(err, M{"reports": reports})
			}),
		toolDef("report_get", "Read a full studio.json report index by report_ref (local) or by node_id + remote_report_id (imported remote).", annRO("Get Report Detail", false),
			func(_ context.Context, svc *core.Service, a struct {
				ReportRef      string `json:"report_ref" desc:"Local report reference/ID/path from reports_list."`
				NodeID         string `json:"node_id" desc:"Remote node ID (paired with remote_report_id)."`
				RemoteReportID string `json:"remote_report_id" desc:"Remote report ID (paired with node_id)."`
			}) (any, error) {
				if !isLocalNode(a.NodeID) && strings.TrimSpace(a.RemoteReportID) != "" {
					report, err := svc.RemoteReportIndex(a.NodeID, a.RemoteReportID)
					meta, _ := svc.RemoteReportMetadata(a.NodeID, a.RemoteReportID)
					return apiOk(err, M{"node_id": a.NodeID, "remote_report_id": a.RemoteReportID, "metadata": meta, "report": report})
				}
				if err := need("report_ref", a.ReportRef); err != nil {
					return nil, err
				}
				report, err := svc.ReportIndex(a.ReportRef)
				return apiOk(err, M{"report_ref": a.ReportRef, "exclusivity": svc.ReportExclusivity(a.ReportRef), "report": report})
			}),
		toolDef("report_create", "Generate a studio.json report from one or more local benchmark run paths.", annW("Create Report", false, false),
			func(_ context.Context, svc *core.Service, a struct {
				RunPaths []string `json:"run_paths" req:"1" desc:"Run directory paths to aggregate into a report."`
			}) (any, error) {
				return apiResult(svc.CreateReport(core.CreateReportRequest{RunPaths: a.RunPaths}))
			}),
		toolDef("report_compare", "Compare two local or remote reports side-by-side by report_ref.", annRO("Compare Reports", false),
			func(_ context.Context, svc *core.Service, a struct {
				LeftRef  string `json:"left_ref" req:"1" desc:"First report_ref from reports_list."`
				RightRef string `json:"right_ref" req:"1" desc:"Second report_ref from reports_list."`
			}) (any, error) {
				return apiResult(svc.CompareReports(a.LeftRef, a.RightRef))
			}),
		toolDef("report_remote_action", "Sync a report from a remote node, or resume/rerun the remote benchmark runs referenced by a remote report.", annW("Remote Report Action", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				Action         string `json:"action" req:"1" enum:"sync,resume,rerun" desc:"Remote report action."`
				NodeID         string `json:"node_id" req:"1" desc:"Remote node ID."`
				RemoteReportID string `json:"remote_report_id" req:"1" desc:"Remote report ID."`
			}) (any, error) {
				switch a.Action {
				case "sync":
					return apiResult(svc.SyncNodeReport(ctx, a.NodeID, a.RemoteReportID))
				case "resume":
					t, err := svc.ResumeRemoteReport(ctx, a.NodeID, a.RemoteReportID)
					return apiNodeEnv(a.NodeID, "tasks", t, err)
				default:
					t, err := svc.RerunRemoteReport(ctx, a.NodeID, a.RemoteReportID)
					return apiNodeEnv(a.NodeID, "tasks", t, err)
				}
			}),
	}
}
