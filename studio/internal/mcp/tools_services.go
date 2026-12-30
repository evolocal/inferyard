package mcp

import (
	"context"
	"strings"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
)

func serviceAndNodeTools() []Tool {
	return []Tool{
		toolDef("services_list", "List managed model services, exit notices, and memory summary on this machine or a remote node. Locally, gateway is the OpenAI-compatible endpoint whose current model follows the one selected in Studio. Optionally include discovered external local OpenAI-compatible services and processes.", annRO("List Services", false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID           string `json:"node_id"`
				IncludeDiscovery bool   `json:"include_discovery" desc:"Local only: also probe external local services and running processes."`
			}) (any, error) {
				if !isLocalNode(a.NodeID) {
					id := normalizeNodeID(a.NodeID)
					snap, err := fetchRemoteNode(svc, id)
					return M{"node_id": id, "online": snap.Online, "services": snap.Services, "exit_notices": snap.ExitNotices, "tunnels": snap.Tunnels}, err
				}
				services := svc.ManagedServices()
				if svc.HasLocalOwner() {
					slice, _, err := svc.ReadNodeRuntime(core.LocalNodeID)
					if err != nil {
						return nil, err
					}
					if services = slice.Services; services == nil {
						services = []core.EngineState{}
					}
				}
				out := M{"node_id": core.LocalNodeID, "services": services, "primary_engine": svc.Engine(), "exit_notices": svc.ExitedServiceNotices(), "memory_summary": svc.CurrentServiceMemorySummary()}
				if gw := svc.GatewayStatus(); gw.Running {
					out["gateway"] = M{"base_url": gw.BaseURL, "current_model": gw.CurrentModel, "current_target": gw.CurrentTarget}
				}
				if a.IncludeDiscovery {
					if d, err := svc.Discover(ctx); err != nil {
						out["discovery_error"] = err
					} else {
						out["discovered"] = d
					}
					if p, err := svc.Processes(ctx); err != nil {
						out["processes_error"] = err
					} else {
						out["processes"] = p
					}
				}
				return out, nil
			}),
		toolDef("service_get", "Get detailed state for a single local managed service by service_id.", annRO("Get Service", false),
			func(_ context.Context, svc *core.Service, a struct {
				ServiceID string `json:"service_id" req:"1" desc:"Managed service ID."`
			}) (any, error) {
				if st, ok := svc.ManagedService(a.ServiceID); ok {
					return st, nil
				}
				if svc.HasLocalOwner() {
					slice, _, err := svc.ReadNodeRuntime(core.LocalNodeID)
					if err != nil {
						return nil, err
					}
					for _, st := range slice.Services {
						if st.ServiceID == strings.TrimSpace(a.ServiceID) {
							return st, nil
						}
					}
				}
				return nil, newToolError("not_found", "managed service not found")
			}),
		toolDef("service_memory_check", "Estimate memory/VRAM budget before starting a local standalone model service.", annRO("Check Service Memory Budget", false),
			func(_ context.Context, svc *core.Service, a struct {
				Model       string   `json:"model" req:"1" desc:"Model name from assets_list."`
				Engine      string   `json:"engine" req:"1" desc:"Engine name from assets_list."`
				ContextSize int64    `json:"context_size" req:"schema" desc:"Requested context window size (e.g. 8192, 32768)."`
				GPULayers   *int     `json:"gpu_layers" desc:"Optional GPU layer count."`
				Threads     *int     `json:"threads" desc:"Optional CPU thread count."`
				ExtraArgs   []string `json:"extra_args" desc:"Optional engine-specific extra CLI arguments."`
			}) (any, error) {
				return svc.CheckServiceMemoryBudgetForRequest(core.StandaloneStartRequest{Model: a.Model, Engine: a.Engine, ContextSize: a.ContextSize, GPULayers: a.GPULayers, Threads: a.Threads, ExtraArgs: a.ExtraArgs}), nil
			}),
		toolDef("service_start", "Start a standalone model service on this machine or a remote node, or start the local benchmark primary engine from a candidate config path.", annW("Start Model Service", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID              string   `json:"node_id"`
				Candidate           string   `json:"candidate" desc:"Local only: start benchmark primary engine using a candidate config path instead of standalone mode."`
				PresetName          string   `json:"preset_name" desc:"Optional preset label to associate with this service."`
				Model               string   `json:"model" desc:"Model name from assets_list (standalone mode)."`
				Engine              string   `json:"engine" desc:"Engine name from assets_list (standalone mode)."`
				ContextSize         int64    `json:"context_size" desc:"Context window size (standalone mode)."`
				Port                int      `json:"port" desc:"Optional explicit port (0 or omit for auto allocation)."`
				LANAccess           bool     `json:"lan_access" desc:"Bind to 0.0.0.0 when true; default false (loopback only)."`
				GPULayers           *int     `json:"gpu_layers" desc:"Optional GPU layers override."`
				Threads             *int     `json:"threads" desc:"Optional CPU threads override."`
				ExtraArgs           []string `json:"extra_args" desc:"Optional extra engine CLI arguments."`
				ForceMemoryOverride bool     `json:"force_memory_override" desc:"Allow overriding memory budget rejection when starting a service."`
			}) (any, error) {
				if strings.TrimSpace(a.Candidate) != "" {
					if !isLocalNode(a.NodeID) {
						return nil, invalidReq("candidate primary engine start is only supported on local node")
					}
					return apiResult(svc.StartEngine(a.Candidate))
				}
				if err := need("model", a.Model, "engine", a.Engine); err != nil {
					return nil, err
				}
				return apiResult(svc.StartTargetService(ctx, normalizeNodeID(a.NodeID), core.StandaloneStartRequest{
					PresetName: a.PresetName, Model: a.Model, Engine: a.Engine, ContextSize: a.ContextSize,
					Port: a.Port, LANAccess: a.LANAccess, GPULayers: a.GPULayers, Threads: a.Threads, ExtraArgs: a.ExtraArgs,
					ForceMemoryOverride: a.ForceMemoryOverride,
				}))
			}),
		toolDef("service_stop", "Stop a managed service (local or remote), stop/discard a local orphan service, or stop/discard the local primary benchmark engine.", annW("Stop Model Service", true, false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID        string `json:"node_id"`
				ServiceID     string `json:"service_id" desc:"Managed or orphan service ID (required unless primary_engine=true)."`
				Wait          bool   `json:"wait" desc:"When true, wait until the service fully exits before returning."`
				Orphan        bool   `json:"orphan" desc:"Local only: stop an orphaned service record."`
				DiscardOrphan bool   `json:"discard_orphan" desc:"Local only: discard an orphaned service record without killing."`
				PrimaryEngine bool   `json:"primary_engine" desc:"Local only: target the legacy primary benchmark engine instead of a managed standalone service."`
			}) (any, error) {
				if a.PrimaryEngine {
					if !isLocalNode(a.NodeID) {
						return nil, invalidReq("primary_engine stop is only supported on local node")
					}
					if a.DiscardOrphan {
						return apiResult(svc.DiscardOrphanRecord())
					}
					if a.Orphan {
						return apiResult(svc.StopOrphanEngine())
					}
					return apiResult(svc.StopEngine())
				}
				if err := need("service_id", a.ServiceID); err != nil {
					return nil, err
				}
				nodeID := normalizeNodeID(a.NodeID)
				if isLocalNode(nodeID) {
					if a.DiscardOrphan {
						return apiResult(svc.DiscardOrphanService(a.ServiceID))
					}
					if a.Orphan {
						return apiResult(svc.StopOrphanService(a.ServiceID))
					}
					if _, ok := svc.ManagedService(a.ServiceID); !ok && svc.HasLocalOwner() {
						rec, err := svc.StopLocalOwnedService(ctx, a.ServiceID)
						if err == nil && a.Wait {
							return M{"stopped": true, "node_id": nodeID, "service_id": a.ServiceID, "state": rec.State}, nil
						}
						return apiResult(rec, err)
					}
				}
				if a.Wait {
					return apiOk(svc.StopTargetServiceAndWait(ctx, nodeID, a.ServiceID), M{"stopped": true, "node_id": nodeID, "service_id": a.ServiceID})
				}
				return apiResult(svc.StopTargetService(ctx, nodeID, a.ServiceID))
			}),
		toolDef("services_stop_all", "Stop all active local services and wait for exit, respecting active benchmark and sweep guards. Destructive: requires confirm=true.", annD("Stop All Local Services", false),
			func(ctx context.Context, svc *core.Service, _ struct {
				Confirm bool `json:"confirm" confirm:"1" desc:"Must be true to stop all running local services."`
			}) (any, error) {
				if err := svc.StopActiveServicesAndWait(ctx); err != nil {
					return nil, apiErr(err)
				}
				if svc.HasLocalOwner() {
					return apiOk(svc.StopAllLocalOwnedServices(ctx), M{"stopped": true})
				}
				return M{"stopped": true}, nil
			}),
		toolDef("service_logs", "Read recent log lines for a local or remote managed service, or the local primary benchmark engine.", annRO("Read Service Logs", false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID        string `json:"node_id"`
				ServiceID     string `json:"service_id" desc:"Service ID (required unless primary_engine=true)."`
				PrimaryEngine bool   `json:"primary_engine" desc:"Local only: read the primary benchmark engine log."`
				Lines         int    `json:"lines" desc:"Maximum log lines to return (default 100, max 1000)."`
			}) (any, error) {
				lines := clampInt(a.Lines, 100, 1000)
				if a.PrimaryEngine {
					if !isLocalNode(a.NodeID) {
						return nil, invalidReq("primary_engine logs are only supported on local node")
					}
					eng := svc.Engine()
					if strings.TrimSpace(eng.LogPath) == "" {
						return nil, newToolError("not_found", "no primary engine log available")
					}
					text, err := svc.EngineLogTail(eng.LogPath, lines)
					return M{"node_id": core.LocalNodeID, "primary_engine": true, "logs": text}, goErr("io_error", err)
				}
				if err := need("service_id", a.ServiceID); err != nil {
					return nil, err
				}
				nodeID := normalizeNodeID(a.NodeID)
				text, err := svc.TargetServiceLogs(ctx, nodeID, a.ServiceID, lines)
				return apiOk(err, M{"node_id": nodeID, "service_id": a.ServiceID, "logs": text})
			}),
		toolDef("service_test_endpoint", "Send a minimal health/inference probe request to a running OpenAI-compatible endpoint and report latency and reply.", annRO("Probe Service Endpoint", true),
			func(ctx context.Context, svc *core.Service, a struct {
				BaseURL string `json:"base_url" req:"1" desc:"Service OpenAI-compatible base URL (e.g. http://127.0.0.1:48857/v1)."`
				Model   string `json:"model" req:"1" desc:"Served model identifier."`
			}) (any, error) {
				return svc.TestServiceEndpoint(ctx, a.BaseURL, a.Model), nil
			}),

		toolDef("service_exit_notice_dismiss", "Dismiss an unexpected-exit service notice on this machine or a remote node.", annW("Dismiss Exit Notice", true, false),
			func(_ context.Context, svc *core.Service, a struct {
				NodeID   string `json:"node_id"`
				NoticeID string `json:"notice_id" desc:"Specific exit notice ID; omit on local node to dismiss all."`
			}) (any, error) {
				id := normalizeNodeID(a.NodeID)
				if isLocalNode(id) && strings.TrimSpace(a.NoticeID) == "" {
					return goOk(svc.DismissExitedServiceNotice(), M{"dismissed": true, "node_id": id})
				}
				return goOk(svc.DismissTargetExitedServiceNotice(id, a.NoticeID), M{"dismissed": true, "node_id": id, "notice_id": a.NoticeID})
			}),
		toolDef("service_presets_list", "List saved or recently used service launch presets for this machine or a remote node.", annRO("List Service Presets", false),
			func(_ context.Context, svc *core.Service, a struct {
				NodeID string `json:"node_id"`
				Model  string `json:"model" desc:"Optional model name filter (use together with engine)."`
				Engine string `json:"engine" desc:"Optional engine name filter (use together with model)."`
			}) (any, error) {
				id := normalizeNodeID(a.NodeID)
				if strings.TrimSpace(a.Model) != "" && strings.TrimSpace(a.Engine) != "" {
					return M{"node_id": id, "presets": svc.NodeServicePresetsFor(id, a.Model, a.Engine)}, nil
				}
				return M{"node_id": id, "presets": svc.RecentNodeServices(id)}, nil
			}),
		toolDef("service_preset_manage", "Save or delete a service launch preset for this machine or a remote node.", annW("Manage Service Preset", false, false),
			func(_ context.Context, svc *core.Service, a struct {
				NodeID         string              `json:"node_id"`
				Action         string              `json:"action" req:"1" enum:"save,delete" desc:"Preset operation."`
				Preset         *core.ServicePreset `json:"preset" when:"action=save" desc:"ServicePreset object (required for action='save')."`
				AllowOverwrite bool                `json:"allow_overwrite" desc:"For action='save': allow overwriting an existing preset of the same name."`
				Model          string              `json:"model" when:"action=delete" desc:"Model name (required for action='delete')."`
				Engine         string              `json:"engine" when:"action=delete" desc:"Engine name (required for action='delete')."`
				PresetName     string              `json:"preset_name" desc:"Preset name to delete (empty string deletes the default preset)."`
			}) (any, error) {
				id := normalizeNodeID(a.NodeID)
				if a.Action == "save" {
					return goOk(svc.SaveNodeServicePresetChecked(id, *a.Preset, a.AllowOverwrite), M{"saved": true, "node_id": id, "preset": a.Preset})
				}
				return goOk(svc.DeleteNodeServicePreset(id, a.Model, a.Engine, a.PresetName), M{"deleted": true, "node_id": id, "model": a.Model, "engine": a.Engine, "preset_name": a.PresetName})
			}),

		toolDef("nodes_list", "List all paired remote nodes with live status, services, jobs, downloads, and tunnels, or inspect one node by node_id.", annRO("List Remote Nodes", false),
			func(_ context.Context, svc *core.Service, a struct {
				NodeID string `json:"node_id" desc:"Optional remote node ID to fetch a single NodeSnapshot."`
			}) (any, error) {
				if strings.TrimSpace(a.NodeID) != "" {
					return fetchRemoteNode(svc, a.NodeID)
				}
				return M{"nodes": svc.Nodes()}, nil
			}),
		toolDef("nodes_probe", "Actively probe one remote node or all paired remote nodes for online status and latency.", annRO("Probe Remote Nodes", true),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID string `json:"node_id" desc:"Optional remote node ID; omit to probe all nodes."`
			}) (any, error) {
				if strings.TrimSpace(a.NodeID) != "" {
					return apiResult(svc.ProbeNode(ctx, a.NodeID))
				}
				res, err := svc.ProbeAllNodes(ctx)
				return apiOk(err, M{"results": res})
			}),
		toolDef("node_manage", "Rename a remote node, upgrade its InferYard CLI, or inspect/update its workspace and model root directories.", annW("Manage Remote Node", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				NodeID      string `json:"node_id" req:"1" desc:"Remote node ID."`
				Action      string `json:"action" req:"1" enum:"rename,upgrade_cli,get_roots,add_model_root,remove_model_root,set_workspace" desc:"Management action."`
				DisplayName string `json:"display_name" when:"action=rename" desc:"New display name (for action='rename')."`
				DirPath     string `json:"dir_path" when:"action=add_model_root,remove_model_root,set_workspace" desc:"Directory path on the remote node (for add_model_root, remove_model_root, set_workspace)."`
			}) (any, error) {
				switch a.Action {
				case "rename":
					return apiResult(svc.RenameNode(a.NodeID, a.DisplayName))
				case "upgrade_cli":
					return apiResult(svc.UpgradeNode(ctx, a.NodeID))
				case "get_roots":
					return apiResult(svc.GetNodeModelRoots(ctx, a.NodeID))
				case "add_model_root":
					return apiResult(svc.AddNodeModelRoot(ctx, a.NodeID, a.DirPath))
				case "remove_model_root":
					return apiResult(svc.RemoveNodeModelRoot(ctx, a.NodeID, a.DirPath))
				default:
					return apiResult(svc.SetNodeWorkspace(ctx, a.NodeID, a.DirPath))
				}
			}),
		toolDef("node_remove", "Unpair and remove a remote node from Studio. Destructive: requires confirm=true.", annD("Remove Remote Node", false),
			func(_ context.Context, svc *core.Service, a struct {
				NodeID             string `json:"node_id" req:"1" desc:"Remote node ID to remove."`
				CleanCachedReports bool   `json:"clean_cached_reports" desc:"When true, also remove locally cached reports imported from this node."`
				Confirm            bool   `json:"confirm" confirm:"1" desc:"Must be true to remove the node."`
			}) (any, error) {
				return apiOk(svc.RemoveNodeWithOptions(a.NodeID, core.NodeRemoveOptions{CleanCachedReports: a.CleanCachedReports}), M{"removed": true, "node_id": a.NodeID})
			}),
		toolDef("node_pairing", "Manage zero-IP remote node pairing sessions: start a session, inspect active session and pending requests, cancel, or decide with explicit option ('approve_pair' or 'reject_pair').", annW("Manage Node Pairing", false, true),
			func(ctx context.Context, svc *core.Service, a struct {
				Action         string `json:"action" req:"1" enum:"start,status,cancel,decide" desc:"Pairing action."`
				TTLSeconds     int    `json:"ttl_seconds" desc:"For action='start': optional pairing TTL in seconds."`
				CLIVersion     string `json:"cli_version" desc:"For action='start': optional target CLI version."`
				DownloadSource string `json:"download_source" desc:"For action='start': optional download source."`
				DownloadProxy  string `json:"download_proxy" desc:"For action='start': optional download proxy URL."`
				Code           string `json:"code" when:"action=cancel" desc:"For action='cancel': pairing code to cancel."`
				RequestID      string `json:"request_id" when:"action=decide" desc:"For action='decide': pending pairing request_id."`
				Option         string `json:"option" when:"action=decide" enum:"approve_pair,reject_pair" desc:"For action='decide': explicit pairing decision."`
				DisplayName    string `json:"display_name" desc:"For action='decide': optional custom node display name."`
			}) (any, error) {
				switch a.Action {
				case "start":
					return apiResult(svc.StartNodePairing(ctx, remote.PairingSessionOptions{
						CLIVersion: a.CLIVersion, DownloadSource: a.DownloadSource, DownloadProxy: a.DownloadProxy, TTL: time.Duration(max(0, a.TTLSeconds)) * time.Second,
					}))
				case "status":
					session, active := svc.ActiveNodePairing()
					out := M{"active": active, "pending_requests": svc.PendingPairingRequests()}
					if active {
						out["session"] = session
					}
					return out, nil
				case "cancel":
					return apiOk(svc.CancelNodePairing(a.Code), M{"cancelled": true, "code": a.Code})
				default:
					return apiResult(svc.DecideNodePairing(remote.PairingDecision{RequestID: a.RequestID, Option: remote.PairingOption(a.Option), DisplayName: a.DisplayName}))
				}
			}),
		noArgTool("tunnels_list", "List active local port-mapping tunnels to remote node services.", annRO("List Local Tunnels", false),
			func(_ context.Context, svc *core.Service) (any, error) { return M{"tunnels": svc.Tunnels()}, nil }),
		toolDef("tunnel_manage", "Open or close a local loopback port-mapping tunnel to a remote node service.", annW("Manage Local Tunnel", false, false),
			func(ctx context.Context, svc *core.Service, a struct {
				Action     string `json:"action" req:"1" enum:"open,close" desc:"Tunnel action."`
				TunnelID   string `json:"tunnel_id" when:"action=close" desc:"Tunnel ID (required for action='close')."`
				NodeID     string `json:"node_id" when:"action=open" desc:"Remote node ID (required for action='open')."`
				NodeName   string `json:"node_name" desc:"Optional display node name."`
				ServiceID  string `json:"service_id" when:"action=open" desc:"Remote service ID (required for action='open')."`
				ModelName  string `json:"model_name" desc:"Optional model name label."`
				EngineName string `json:"engine_name" desc:"Optional engine name label."`
				RemotePort int    `json:"remote_port" desc:"Remote service port (required for action='open')."`
				LocalPort  int    `json:"local_port" desc:"Optional preferred local port (0 for auto)."`
			}) (any, error) {
				if a.Action == "close" {
					return apiOk(svc.CloseNodeTunnel(a.TunnelID), M{"closed": true, "tunnel_id": a.TunnelID})
				}
				if a.RemotePort <= 0 {
					return nil, invalidReq("remote_port must be positive")
				}
				return apiResult(svc.OpenNodeTunnel(ctx, remote.OpenTunnelRequest{
					NodeID: a.NodeID, NodeName: a.NodeName, ServiceID: a.ServiceID, ModelName: a.ModelName, EngineName: a.EngineName, RemotePort: a.RemotePort, LocalPort: a.LocalPort,
				}))
			}),
	}
}
