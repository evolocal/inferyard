package mcp

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"inferyard/studio/internal/core"
)

type nodeArg struct {
	NodeID string `json:"node_id"`
}
type nodeRefreshArg struct {
	NodeID  string `json:"node_id"`
	Refresh bool   `json:"refresh" desc:"When true, trigger a fresh probe/rescan."`
}

func studioTools() []Tool {
	return []Tool{
		noArgTool("studio_status", "Get InferYard Studio health, version, CLI readiness, active task/download/sweep summary, and bound paths.", annRO("Studio Status", false),
			func(_ context.Context, svc *core.Service) (any, error) {
				return M{"status": svc.Status(), "readiness": svc.Readiness(), "environment": svc.EnvironmentStatus(), "active_sweep_id": svc.ActiveSweepID(), "bound_paths": svc.BoundPaths()}, nil
			}),
		toolDef("studio_device", "Get local or remote node hardware/device snapshot. Pass refresh=true to trigger a fresh hardware probe.", annRO("Studio Device", false),
			func(ctx context.Context, svc *core.Service, a nodeRefreshArg) (any, error) {
				if isLocalNode(a.NodeID) {
					if a.Refresh {
						if err := svc.RefreshDevice(); err != nil {
							return nil, apiErr(err)
						}
					}
					return svc.Device(), nil
				}
				id := normalizeNodeID(a.NodeID)
				if a.Refresh {
					return apiResult(svc.RefreshNodeDevice(ctx, id))
				}
				snap, err := fetchRemoteNode(svc, id)
				return snap.DeviceSnapshot, err
			}),
		noArgTool("studio_recommendation", "Get hardware-aware 3D Pareto frontier (quality, speed, memory) model and engine recommendations above the quality floor for this machine.", annRO("Pareto Frontier Recommendations", false),
			func(_ context.Context, svc *core.Service) (any, error) { return svc.RecommendedStarter(), nil }),
		toolDef("studio_events", "Read recent Studio EventBus events or poll incrementally after a previous cursor ID string.", annRO("Studio Events", false),
			func(_ context.Context, svc *core.Service, a struct {
				AfterID json.RawMessage `json:"after_id" desc:"Return events strictly newer than this event ID string (from latest_id). Omit to fetch recent events."`
				Limit   int             `json:"limit" desc:"Maximum number of events to return (default 50, max 200)."`
			}) (any, error) {
				limit, trimmed := clampInt(a.Limit, 50, 200), strings.TrimSpace(string(a.AfterID))
				hasCursor := trimmed != "" && trimmed != "null"
				var events []core.Event
				var resync, hasMore bool
				var cursor uint64
				if !hasCursor {
					events, cursor = svc.Bus.Recent(limit)
				} else {
					afterStr := trimmed
					if trimmed[0] == '"' && json.Unmarshal(a.AfterID, &afterStr) != nil {
						return nil, invalidReq("invalid after_id string")
					}
					afterVal, err := strconv.ParseUint(strings.TrimSpace(afterStr), 10, 64)
					if err != nil {
						return nil, invalidReq("after_id must be an unsigned integer or decimal string")
					}
					events, resync, cursor = svc.Bus.After(afterVal)
					if hasMore = len(events) > limit; hasMore {
						events, cursor = events[:limit], events[limit-1].ID
					} else if len(events) > 0 {
						cursor = events[len(events)-1].ID
					}
				}
				wire := make([]M, len(events))
				for i, ev := range events {
					wire[i] = M{"id": strconv.FormatUint(ev.ID, 10), "type": ev.Type, "data": ev.Data}
				}
				out := M{"events": wire, "resync": resync, "latest_id": strconv.FormatUint(cursor, 10)}
				if hasCursor {
					out["has_more"] = hasMore
				}
				return out, nil
			}),
		noArgTool("studio_settings_get", "Read current Studio user settings and effective resolved settings.", annRO("Get Studio Settings", false),
			func(_ context.Context, svc *core.Service) (any, error) { return svc.Settings(), nil }),
		noArgTool("hf_mirror_probe", "Probe direct connectivity to the configured Hugging Face mirror endpoint (bypassing download and system proxies).", annRO("Probe Hugging Face Mirror", true),
			func(ctx context.Context, svc *core.Service) (any, error) { return apiResult(svc.ProbeHFMirror(ctx)) }),
		toolDef("studio_settings_update", "Update Studio settings via patch keys (download_source, download_proxy, use_hf_mirror, theme, accent, font_size, language, reasoning_mode, minimize_to_tray, keep_services_on_quit, workspace_root, extra_models_roots) or add/remove an extra models root.", annW("Update Studio Settings", true, false),
			func(_ context.Context, svc *core.Service, a struct {
				Patch                 map[string]json.RawMessage `json:"patch" desc:"Partial settings object passed to UpdateSettings."`
				AddExtraModelsRoot    string                     `json:"add_extra_models_root" desc:"Optional absolute directory path to add as an extra models root."`
				RemoveExtraModelsRoot string                     `json:"remove_extra_models_root" desc:"Optional directory path to remove from extra models roots."`
			}) (any, error) {
				var resp core.SettingsResponse
				var err *core.ApiError
				var updated bool
				if len(a.Patch) > 0 {
					resp, err = svc.UpdateSettings(a.Patch)
					updated = true
				}
				if err == nil && strings.TrimSpace(a.AddExtraModelsRoot) != "" {
					resp, err = svc.AddExtraModelsRoot(strings.TrimSpace(a.AddExtraModelsRoot))
					updated = true
				}
				if err == nil && strings.TrimSpace(a.RemoveExtraModelsRoot) != "" {
					resp, err = svc.RemoveExtraModelsRoot(strings.TrimSpace(a.RemoveExtraModelsRoot))
					updated = true
				}
				if !updated {
					return nil, invalidReq("provide patch, add_extra_models_root, or remove_extra_models_root")
				}
				return apiResult(resp, err)
			}),
		toolDef("studio_provision", "Ensure the local Studio environment is ready (directories, workspace init, hardware scan) or cancel an active setup.", annW("Provision Studio", false, true),
			func(ctx context.Context, svc *core.Service, a struct {
				Action string `json:"action" req:"1" enum:"ensure,cancel" desc:"Environment setup action to perform."`
			}) (any, error) {
				if a.Action == "cancel" {
					return M{"action": "cancel", "environment": svc.CancelEnvironmentSetup()}, nil
				}
				st, err := svc.EnsureEnvironment(ctx)
				return apiOk(err, M{"action": "ensure", "environment": st})
			}),
		toolDef("workspace_cleanup", "Clean workspace artifacts on this machine or a remote node, or clean cached remote reports. Destructive: requires confirm=true.", annD("Clean Workspace", false),
			func(ctx context.Context, svc *core.Service, a struct {
				Scope   string   `json:"scope" req:"1" enum:"local_workspace,remote_report_cache,node_workspace" desc:"Cleanup target scope."`
				NodeID  string   `json:"node_id" when:"scope=node_workspace" desc:"Required when scope='node_workspace'."`
				NodeIDs []string `json:"node_ids" desc:"Optional node IDs to filter when scope='remote_report_cache'."`
				Confirm bool     `json:"confirm" confirm:"1" desc:"Must be true to execute cleanup."`
			}) (any, error) {
				switch a.Scope {
				case "local_workspace":
					return apiResult(svc.CleanWorkspaceArtifacts())
				case "remote_report_cache":
					return apiResult(svc.CleanRemoteReportCache(a.NodeIDs...))
				default:
					return apiResult(svc.CleanNodeWorkspace(ctx, a.NodeID))
				}
			}),

		toolDef("assets_list", "List installed models, engines, model roots, and disk space for this machine or a remote node. Pass refresh=true to rescan assets.", annRO("List Assets", false),
			func(ctx context.Context, svc *core.Service, a nodeRefreshArg) (any, error) {
				if isLocalNode(a.NodeID) {
					if a.Refresh {
						if err := svc.RefreshAssets(); err != nil {
							return nil, apiErr(err)
						}
					}
					return M{"node_id": core.LocalNodeID, "registry": svc.Registry(), "assets": svc.Assets()}, nil
				}
				id := normalizeNodeID(a.NodeID)
				if a.Refresh {
					if _, err := svc.RefreshNodeAssets(ctx, id); err != nil {
						return nil, apiErr(err)
					}
				}
				reg, err := svc.NodeRegistry(id)
				return apiNodeEnv(id, "registry", reg, err)
			}),
		toolDef("model_evidence", "Get benchmark-backed model speed evidence across engines, or the best measured speed for a specific model and engine.", annRO("Model Benchmark Evidence", false),
			func(_ context.Context, svc *core.Service, a struct {
				Model  string `json:"model" desc:"Optional model name for best-speed lookup."`
				Engine string `json:"engine" desc:"Optional engine name (used together with model)."`
			}) (any, error) {
				if strings.TrimSpace(a.Model) != "" && strings.TrimSpace(a.Engine) != "" {
					rec, ok := svc.BestSpeedFor(a.Model, a.Engine)
					return M{"found": ok, "record": rec}, nil
				}
				return M{"evidence": svc.ModelBenchmarkEvidence()}, nil
			}),
		toolDef("engines_detect", "Detect local unregistered engine binaries and inspect current engine eligibility checks. Pass verify=true to trigger engine re-verification.", annRO("Detect & Check Engines", false),
			func(ctx context.Context, svc *core.Service, a struct {
				Detect *bool `json:"detect" desc:"When true (default), run local engine detection."`
				Verify bool  `json:"verify" desc:"When true, trigger VerifyEngines asynchronously."`
			}) (any, error) {
				if a.Verify {
					svc.VerifyEngines()
				}
				out := M{"checks": svc.EngineChecks()}
				if a.Detect == nil || *a.Detect {
					det, err := svc.DetectLocalEngines(ctx)
					if err != nil {
						return nil, apiErr(err)
					}
					out["detected"] = det
				}
				return out, nil
			}),
		toolDef("engines_catalog", "List downloadable engine catalog and update status for this machine or a remote node.", annRO("Engine Catalog & Updates", true),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID       string `json:"node_id"`
				CheckUpdates bool   `json:"check_updates" desc:"When true, actively check online for engine updates."`
			}) (any, error) {
				id := normalizeNodeID(a.NodeID)
				catalog, err := svc.EngineCatalogForNode(id)
				if err != nil {
					return nil, apiErr(err)
				}
				var updates any
				switch {
				case isLocalNode(id) && a.CheckUpdates:
					updates, err = svc.CheckEngineUpdates(ctx)
				case isLocalNode(id):
					updates = svc.EngineUpdates()
				case a.CheckUpdates:
					updates, err = svc.CheckNodeEngineUpdates(ctx, id)
				default:
					updates = svc.NodeEngineUpdates(id)
				}
				return apiOk(err, M{"node_id": id, "catalog": catalog, "updates": updates})
			}),
		toolDef("engine_register", "Register an existing local engine installation, initialize and register a raw executable, or unregister an external engine installation.", annW("Manage Engine Registration", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				Action           string   `json:"action" req:"1" enum:"register,init_and_register,unregister" desc:"Registration action."`
				Path             string   `json:"path" when:"action=register,unregister" desc:"Engine installation path (for register/unregister)."`
				Family           string   `json:"family" when:"action=init_and_register" desc:"Engine family (for init_and_register)."`
				Executable       string   `json:"executable" when:"action=init_and_register" desc:"Engine binary path (for init_and_register)."`
				WorkingDirectory string   `json:"working_directory" desc:"Optional working directory (for init_and_register)."`
				RuntimeRoots     []string `json:"runtime_roots" desc:"Optional runtime library roots (for init_and_register)."`
				DataDir          string   `json:"data_dir" desc:"Optional engine data directory (for init_and_register)."`
			}) (any, error) {
				switch a.Action {
				case "init_and_register":
					return apiResult(svc.InitAndRegisterLocalEngine(ctx, core.InitLocalEngineRequest{
						Family: a.Family, Executable: a.Executable, WorkingDirectory: a.WorkingDirectory, RuntimeRoots: a.RuntimeRoots, DataDir: a.DataDir,
					}))
				case "register":
					return apiResult(svc.RegisterEngineInstallation(ctx, a.Path))
				default:
					return apiResult(svc.RemoveEngineInstallation(a.Path))
				}
			}),
		toolDef("engine_update", "Start a managed engine update on this machine or a remote node.", annW("Update Engine", false, true),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID     string `json:"node_id"`
				EngineName string `json:"engine_name" req:"1" desc:"Installed engine name to update."`
			}) (any, error) {
				if isLocalNode(a.NodeID) {
					return apiResult(svc.UpdateEngine(a.EngineName))
				}
				id := normalizeNodeID(a.NodeID)
				req, err := svc.BuildNodeEngineUpdateRequest(id, a.EngineName)
				if err != nil {
					return nil, apiErr(err)
				}
				return apiResult(svc.StartNodeDownload(ctx, id, req))
			}),
		toolDef("asset_inspect_delete", "Inspect what deleting a local model or engine asset will remove, returning target_path, fingerprint, and reclaimable bytes.", annRO("Inspect Asset Deletion", false),
			func(_ context.Context, svc *core.Service, a struct {
				Kind string `json:"kind" req:"1" enum:"model,engine" desc:"Asset kind."`
				Name string `json:"name" req:"1" desc:"Asset name from assets_list."`
			}) (any, error) {
				info, err := svc.InspectDeleteAsset(a.Kind, a.Name)
				return apiOk(err, M{
					"kind": info.Kind, "name": info.Name, "target_path": info.TargetPath, "fingerprint": info.Fingerprint,
					"reclaimable_bytes": info.ReclaimableBytes, "scope": info.Scope, "preserved_shared": info.PreservedShared,
					"preserved_external": info.PreservedExternal, "keeps_model_data": info.KeepsModelData,
				})
			}),
		toolDef("asset_delete", "Delete a managed model or engine asset on this machine or a remote node. Destructive: requires confirm=true. For local assets, passing expected_target_path and expected_fingerprint from asset_inspect_delete verifies target safety.", annD("Delete Asset", false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID              string `json:"node_id"`
				Kind                string `json:"kind" req:"1" enum:"model,engine" desc:"Asset kind."`
				Name                string `json:"name" desc:"Local asset name (required when local)."`
				TargetPath          string `json:"target_path" desc:"Remote asset target path (required when node_id is remote)."`
				ExpectedTargetPath  string `json:"expected_target_path" desc:"Optional verified local target path from asset_inspect_delete."`
				ExpectedFingerprint string `json:"expected_fingerprint" desc:"Optional verified local fingerprint from asset_inspect_delete."`
				Confirm             bool   `json:"confirm" confirm:"1" desc:"Must be true to delete the asset."`
			}) (any, error) {
				if isLocalNode(a.NodeID) {
					if err := need("name", a.Name); err != nil {
						return nil, err
					}
					var err *core.ApiError
					if strings.TrimSpace(a.ExpectedTargetPath) != "" || strings.TrimSpace(a.ExpectedFingerprint) != "" {
						err = svc.DeleteManagedAssetVerified(a.Kind, a.Name, a.ExpectedTargetPath, a.ExpectedFingerprint)
					} else {
						err = svc.DeleteManagedAsset(a.Kind, a.Name)
					}
					return apiOk(err, M{"deleted": true, "node_id": core.LocalNodeID, "kind": a.Kind, "name": a.Name})
				}
				if err := need("target_path", a.TargetPath); err != nil {
					return nil, err
				}
				id := normalizeNodeID(a.NodeID)
				return apiOk(svc.DeleteNodeAsset(ctx, id, a.TargetPath, a.Kind), M{"deleted": true, "node_id": id, "kind": a.Kind, "target_path": a.TargetPath})
			}),

		toolDef("model_resolve_url", "Run a zero-weight-download preflight for a Hugging Face or ModelScope model URL without downloading weights. Returns pinned_url, download_url, filename, bytes, revision, platform, repository, variants, recommended_variant, needs_variant_select, security, engine, suites, human_summary, and next_command.", annRO("Resolve Model URL", true),
			func(ctx context.Context, svc *core.Service, a struct {
				URL      string   `json:"url" req:"1" desc:"Raw model URL or repository reference."`
				TokenEnv string   `json:"token_env" desc:"Optional environment variable name holding an auth token (never pass raw secrets)."`
				Suites   []string `json:"suites" desc:"Optional eval suites (default ['zh-core'])."`
			}) (any, error) {
				return apiResult(svc.InspectModelURL(ctx, a.URL, a.TokenEnv, a.Suites))
			}),
		toolDef("downloads_list", "List active and recent download/install tasks on this machine or a remote node.", annRO("List Downloads", false),
			func(_ context.Context, svc *core.Service, a nodeArg) (any, error) {
				if isLocalNode(a.NodeID) {
					return M{"node_id": core.LocalNodeID, "downloads": svc.Downloads()}, nil
				}
				id := normalizeNodeID(a.NodeID)
				snap, err := fetchRemoteNode(svc, id)
				return M{"node_id": id, "downloads": snap.Downloads}, err
			}),
		toolDef("download_start", "Start a model download or engine installation task locally or on a remote node.", annW("Start Download or Install", false, true),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID          string                            `json:"node_id" desc:"Target node ID; omit or 'local' for this machine. When remote, pass node_request."`
				Mode            string                            `json:"mode" req:"1" enum:"model,engine,managed_engine,polystrata_setup,polystrata_model,strata_setup,node" desc:"Local install/download mode."`
				SourceURL       string                            `json:"source_url" desc:"Source URL (for mode=model or mode=engine)."`
				OutName         string                            `json:"out_name" desc:"Output name (for mode=model or mode=engine)."`
				Resolve         *bool                             `json:"resolve" desc:"For mode=model: resolve URL first (default true)."`
				TokenEnv        string                            `json:"token_env" desc:"Optional environment variable name for download auth token."`
				ManagedEngine   *core.ManagedEngineInstallRequest `json:"managed_engine" desc:"ManagedEngineInstallRequest JSON object (for mode=managed_engine)."`
				PolystrataSetup *core.PolystrataSetupRequest      `json:"polystrata_setup" desc:"PolystrataSetupRequest JSON object (for mode=polystrata_setup)."`
				PolystrataModel *core.PolystrataModelRequest      `json:"polystrata_model" desc:"PolystrataModelRequest JSON object (for mode=polystrata_model)."`
				StrataSetup     *core.StrataSetupRequest          `json:"strata_setup" desc:"StrataSetupRequest JSON object (for mode=strata_setup)."`
				NodeRequest     *core.NodeDownloadStartRequest    `json:"node_request" desc:"NodeDownloadStartRequest JSON object (for remote node downloads)."`
			}) (any, error) {
				if !isLocalNode(a.NodeID) || a.Mode == "node" {
					if isLocalNode(a.NodeID) || a.NodeRequest == nil {
						return nil, invalidReq("remote node_id and node_request are required for remote node downloads")
					}
					return apiResult(svc.StartNodeDownload(ctx, normalizeNodeID(a.NodeID), *a.NodeRequest))
				}
				switch a.Mode {
				case "model", "engine":
					if err := need("source_url", a.SourceURL); err != nil {
						return nil, err
					}
					if a.Mode == "engine" {
						return apiResult(svc.CreateEngineDownload(a.SourceURL, a.OutName))
					}
					req := core.CreateDownloadRequest{SourceUrl: a.SourceURL, OutName: a.OutName}
					if a.Resolve == nil || *a.Resolve {
						return apiResult(svc.CreateOrResolveModelDownload(ctx, req, a.TokenEnv))
					}
					return apiResult(svc.CreateModelDownload(req, a.TokenEnv))
				case "managed_engine":
					return callPtr("managed_engine", a.ManagedEngine, func(r core.ManagedEngineInstallRequest) (core.DownloadTask, *core.ApiError) {
						return svc.CreateManagedEngineInstall(ctx, r)
					})
				case "polystrata_setup":
					return callPtr("polystrata_setup", a.PolystrataSetup, svc.CreatePolystrataSetup)
				case "polystrata_model":
					return callPtr("polystrata_model", a.PolystrataModel, svc.CreatePolystrataModelAcquire)
				default:
					return callPtr("strata_setup", a.StrataSetup, func(r core.StrataSetupRequest) (core.DownloadTask, *core.ApiError) {
						return svc.CreateStrataSetup(r, nil)
					})
				}
			}),
		toolDef("download_control", "Cancel or retry a download task on this machine or cancel a download task on a remote node.", annW("Control Download", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID string `json:"node_id"`
				Action string `json:"action" req:"1" enum:"cancel,retry" desc:"Control action."`
				TaskID string `json:"task_id" req:"1" desc:"Download task ID."`
			}) (any, error) {
				if !isLocalNode(a.NodeID) {
					if a.Action != "cancel" {
						return nil, invalidReq("remote node downloads only support action='cancel'")
					}
					return apiResult(svc.CancelNodeDownload(ctx, normalizeNodeID(a.NodeID), a.TaskID))
				}
				if a.Action == "retry" {
					return apiResult(svc.RetryDownload(a.TaskID))
				}
				return apiResult(svc.CancelDownload(a.TaskID))
			}),
	}
}
