package core

import (
	"encoding/json"
	"errors"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
	"strings"
	"sync"
	"time"
)

const (
	LocalNodeID        = "local"
	NodeTransportLocal = "local"
	NodeTransportMTLS  = "mtls"
	NodeTransportSSH   = "ssh_reverse"

	CLIUpgradeIdle      = "idle"
	CLIUpgradeChecking  = "checking"
	CLIUpgradeUpgrading = "upgrading"
	CLIUpgradeFailed    = "failed"
)

type CLIUpgradeState struct {
	Seq           uint64    `json:"seq,omitempty"`
	State         string    `json:"state"`
	TargetVersion string    `json:"target_version,omitempty"`
	Message       string    `json:"message,omitempty"`
	Error         *ApiError `json:"error,omitempty"`
}

type NodeRecord struct {
	NodeID                 string          `json:"node_id"`
	DisplayName            string          `json:"display_name"`
	Hostname               string          `json:"hostname"`
	OS                     string          `json:"os"`
	Arch                   string          `json:"arch"`
	Platform               string          `json:"platform"`
	CLIVersion             string          `json:"cli_version"`
	HardwareSummary        string          `json:"hardware_summary"`
	Transport              string          `json:"transport"`
	SSHCommandSafe         string          `json:"ssh_command_safe,omitempty"`
	LastRemoteAddr         string          `json:"last_remote_addr,omitempty"`
	NetworkHint            string          `json:"network_hint,omitempty"`
	AutostartInstalled     *bool           `json:"autostart_installed,omitempty"`
	PairedAt               time.Time       `json:"paired_at"`
	LastSeenAt             *time.Time      `json:"last_seen_at,omitempty"`
	Revoked                bool            `json:"revoked"`
	CachedDeviceSnapshot   json.RawMessage `json:"cached_device_snapshot,omitempty"`
	CachedDeviceCapturedAt *string         `json:"cached_device_captured_at,omitempty"`
	CachedAssetsSnapshot   json.RawMessage `json:"cached_assets_snapshot,omitempty"`
	CachedAssetsCapturedAt *string         `json:"cached_assets_captured_at,omitempty"`
	ModelsRoot             string          `json:"models_root,omitempty"`
	ExtraModelsRoots       []string        `json:"extra_models_roots,omitempty"`
	WorkspaceRoot          string          `json:"workspace_root,omitempty"`
}

type NodeProbeResult struct {
	NodeID     string     `json:"node_id"`
	Online     bool       `json:"online"`
	LatencyMS  *int       `json:"latency_ms,omitempty"`
	CheckedAt  time.Time  `json:"checked_at"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
	Error      *ApiError  `json:"error,omitempty"`
}

type NodeRemoveOptions struct {
	CleanCachedReports bool `json:"clean_cached_reports"`
}

type NodeModelRoots struct {
	PrimaryRoot   string   `json:"primary_root"`
	ExtraRoots    []string `json:"extra_roots"`
	WorkspaceRoot string   `json:"workspace_root,omitempty"`
}

type RemoteDownloadTask struct {
	TaskID          string    `json:"task_id"`
	Kind            string    `json:"kind"`
	Title           string    `json:"title"`
	Format          string    `json:"format,omitempty"`
	Source          string    `json:"source,omitempty"`
	SourceURL       string    `json:"source_url,omitempty"`
	State           string    `json:"state"`
	Stage           string    `json:"stage,omitempty"`
	DownloadedBytes int64     `json:"downloaded_bytes"`
	TotalBytes      int64     `json:"total_bytes"`
	BytesPerSecond  float64   `json:"bytes_per_second"`
	Percent         *float64  `json:"percent,omitempty"`
	OutPath         string    `json:"out_path,omitempty"`
	Error           *ApiError `json:"error,omitempty"`
	StartedAt       string    `json:"started_at,omitempty"`
	FinishedAt      *string   `json:"finished_at,omitempty"`
}

type NodeRuntimeArchive struct {
	SourceURL      string `json:"source_url"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
	Bytes          int64  `json:"bytes,omitempty"`
}

type NodeDownloadStartRequest struct {
	Kind                  string               `json:"kind"`
	Title                 string               `json:"title"`
	Format                string               `json:"format,omitempty"`
	Source                string               `json:"source,omitempty"`
	SourceURL             string               `json:"source_url,omitempty"`
	OutName               string               `json:"out_name,omitempty"`
	TotalBytes            int64                `json:"total_bytes,omitempty"`
	Resume                bool                 `json:"resume,omitempty"`
	Family                string               `json:"family,omitempty"`
	ReleaseID             string               `json:"release_id,omitempty"`
	BuildID               string               `json:"build_id,omitempty"`
	TargetPlatform        string               `json:"target_platform,omitempty"`
	InstallMode           string               `json:"install_mode,omitempty"`
	ExpectedSHA256        string                            `json:"expected_sha256,omitempty"`
	Companions            []provisioning.ModelCompanionSpec `json:"companions,omitempty"`
	RuntimeProfile        string                            `json:"runtime_profile,omitempty"`
	RuntimeSourceURL      string               `json:"runtime_source_url,omitempty"`
	RuntimeExpectedSHA256 string               `json:"runtime_expected_sha256,omitempty"`
	RuntimeSources        []NodeRuntimeArchive `json:"runtime_sources,omitempty"`
	Python                string               `json:"python,omitempty"`
	Packages              []string             `json:"packages,omitempty"`
	WheelURLs             []string             `json:"wheel_urls,omitempty"`
	Upgrade               bool                 `json:"upgrade,omitempty"`
	ReplacePath           string               `json:"replace_path,omitempty"`
}

type RemoteNodeJob struct {
	Task           RunTask          `json:"task"`
	Progress       *RunProgress     `json:"progress,omitempty"`
	Resources      []ResourceSample `json:"resources,omitempty"`
	RemoteReportID string           `json:"remote_report_id,omitempty"`
	Completeness   string           `json:"completeness,omitempty"`
}

type completingRemoteDownload struct {
	task       RemoteDownloadTask
	minScanSeq uint64
	order      uint64
}

type RemoteNodeRuntime struct {
	mu                    sync.RWMutex
	NodeID                string                              `json:"node_id"`
	Online                bool                                `json:"online"`
	Refreshing            bool                                `json:"refreshing"`
	LatencyMS             *int                                `json:"latency_ms,omitempty"`
	LastChecked           *time.Time                          `json:"last_checked,omitempty"`
	LastProbeErr          *ApiError                           `json:"last_probe_error,omitempty"`
	DeviceSnapshot        DeviceResponse                      `json:"device_snapshot"`
	AssetsSnapshot        AssetsState                         `json:"assets_snapshot"`
	Services              []EngineState                       `json:"services"`
	ExitNotices           []ServiceExitNotice                 `json:"exit_notices"`
	Jobs                  []RemoteNodeJob                     `json:"jobs"`
	Downloads             []RemoteDownloadTask                `json:"downloads"`
	Tunnels               []remote.TunnelInfo                 `json:"tunnels"`
	CLIUpgrade            CLIUpgradeState                     `json:"cli_upgrade"`
	EngineUpdateState     string                              `json:"-"`
	EngineUpdateCheckedAt *string                             `json:"-"`
	EngineUpdateErr       *ApiError                           `json:"-"`
	completingDownloads   map[string]completingRemoteDownload `json:"-"`
	completingOrder       uint64                              `json:"-"`
	downloadTouchSeq      uint64                              `json:"-"`
	downloadTouched       map[string]uint64                   `json:"-"`
	librarySyncPending    int                                 `json:"-"`
	downloadRefreshQueued bool                                `json:"-"`
	assetsScanSeq         uint64                              `json:"-"`
	appliedAssetsSeq      uint64                              `json:"-"`
	deviceRefreshSeq      uint64                              `json:"-"`
	appliedDeviceSeq      uint64                              `json:"-"`
}

type NodeSnapshot struct {
	Record                NodeRecord           `json:"record"`
	Online                bool                 `json:"online"`
	ProtocolVersion       int                  `json:"protocol_version,omitempty"`
	Refreshing            bool                 `json:"refreshing"`
	LatencyMS             *int                 `json:"latency_ms,omitempty"`
	LastChecked           *time.Time           `json:"last_checked,omitempty"`
	LastProbeErr          *ApiError            `json:"last_probe_error,omitempty"`
	DeviceSnapshot        DeviceResponse       `json:"device_snapshot"`
	AssetsSnapshot        AssetsState          `json:"assets_snapshot"`
	Services              []EngineState        `json:"services"`
	ExitNotices           []ServiceExitNotice  `json:"exit_notices"`
	Jobs                  []RemoteNodeJob      `json:"jobs"`
	Downloads             []RemoteDownloadTask `json:"downloads"`
	Tunnels               []remote.TunnelInfo  `json:"tunnels"`
	CLIUpgrade            CLIUpgradeState      `json:"cli_upgrade"`
	EngineUpdateState     string               `json:"-"`
	EngineUpdateCheckedAt *string              `json:"-"`
	EngineUpdateErr       *ApiError            `json:"-"`
}

type NodeServiceStartRequest = StandaloneStartRequest
type NodeBenchmarkStartRequest = StartRunsRequest

func validNodeID(nodeID string) bool { return validRemoteCacheID(nodeID) && nodeID != LocalNodeID }

func validRemoteCacheID(value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > 128 {
		return false
	}
	for i, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || i > 0 && r == '.') {
			return false
		}
	}
	return true
}

func validOpaqueRemotePath(value string) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0)
}

func snapshotRemoteRuntime(runtime *RemoteNodeRuntime) NodeSnapshot {
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	return NodeSnapshot{
		Online: runtime.Online, Refreshing: runtime.Refreshing,
		LatencyMS: clone(runtime.LatencyMS), LastChecked: clone(runtime.LastChecked), LastProbeErr: clone(runtime.LastProbeErr),
		DeviceSnapshot: clone(runtime.DeviceSnapshot), AssetsSnapshot: clone(runtime.AssetsSnapshot),
		Services: clone(runtime.Services), ExitNotices: clone(runtime.ExitNotices), Jobs: clone(runtime.Jobs),
		Downloads: clone(runtime.Downloads), Tunnels: clone(runtime.Tunnels), CLIUpgrade: clone(runtime.CLIUpgrade),
		EngineUpdateState: runtime.EngineUpdateState, EngineUpdateCheckedAt: clone(runtime.EngineUpdateCheckedAt), EngineUpdateErr: clone(runtime.EngineUpdateErr),
	}
}

func sanitizeRemoteDetailValue(key string, v any) any {
	switch val := v.(type) {
	case string:
		if key == "log_tail" || key == "output_tail" || key == "stderr_tail" {
			return summarizeLogTail(val, 8)
		}
		return sanitizeErrorDetail(val)
	case []string:
		out := make([]string, 0, len(val))
		for _, item := range val {
			if clean := sanitizeErrorDetail(item); clean != "" {
				out = append(out, clean)
			}
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = sanitizeRemoteDetailValue("", item)
		}
		return out
	case map[string]any:
		return sanitizeRemoteDetails(val)
	default:
		return val
	}
}

func sanitizeRemoteDetails(raw map[string]any) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		cleanKey := sanitizeErrorDetail(k)
		if cleanKey == "" {
			continue
		}
		sanitized := sanitizeRemoteDetailValue(cleanKey, v)
		if strVal, ok := sanitized.(string); ok && strVal == "" {
			continue
		}
		out[cleanKey] = sanitized
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isCleanSnakeCaseCode(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func normalizeRemoteErrorValue(raw any) (any, bool) {
	switch val := raw.(type) {
	case string:
		errStr := strings.TrimSpace(val)
		if errStr == "" {
			return nil, false
		}
		if isCleanSnakeCaseCode(errStr) {
			apiErr := Err(errStr)
			return map[string]any{"code": apiErr.Code, "message": apiErr.Message}, true
		}
		apiErr := Err("remote_rpc_failed")
		errObj := map[string]any{"code": apiErr.Code, "message": apiErr.Message}
		if detail := summarizeStderr([]byte(errStr)); detail != "" {
			errObj["details"] = map[string]any{"detail": detail}
		}
		return errObj, true
	case map[string]any:
		if msg, ok := val["message"].(string); ok {
			val["message"] = sanitizeErrorDetail(msg)
		}
		if details, ok := val["details"].(map[string]any); ok {
			if clean := sanitizeRemoteDetails(details); clean != nil {
				val["details"] = clean
			} else {
				delete(val, "details")
			}
		}
		return val, true
	default:
		return raw, true
	}
}

func nodeEventError(err error) *ApiError {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, remote.ErrPeerOffline), errors.Is(err, remote.ErrNodeOffline):
		return Err("node_offline")
	case errors.Is(err, remote.ErrTunnelNotFound):
		return Err("not_found")
	case errors.Is(err, remote.ErrUnauthorized):
		e := Err("unauthorized")
		if strings.TrimSpace(err.Error()) != remote.ErrUnauthorized.Error() {
			if detail := summarizeStderr([]byte(err.Error())); detail != "" {
				e.Details = map[string]any{"detail": detail}
			}
		}
		return e
	case errors.Is(err, remote.ErrCLIOutdated):
		return Err("cli_outdated")
	case errors.Is(err, remote.ErrPlatformUnknown):
		return Err("node_platform_unknown")
	case errors.Is(err, remote.ErrTunnelPortExhaust):
		return Err("tunnel_port_exhausted")
	case errors.Is(err, remote.ErrInvalidOption), errors.Is(err, remote.ErrInvalidNodeEndpoint), errors.Is(err, remote.ErrInvalidWorkspace):
		return apiErrorWithDetail("invalid_request", err.Error())
	case errors.Is(err, remote.ErrPairingExpired), errors.Is(err, remote.ErrPairingRejected):
		return Conflict("request_rejected")
	}
	var rpc *remote.RPCError
	if errors.As(err, &rpc) && rpc != nil {
		code := sanitizeErrorDetail(rpc.Code)
		if code == "" {
			code = "remote_rpc_failed"
		}
		return &ApiError{Code: code, Message: sanitizeErrorDetail(rpc.Message), Details: sanitizeRemoteDetails(rpc.Details), Limitations: []string{}}
	}
	e := Err("remote_rpc_failed")
	if detail := summarizeStderr([]byte(err.Error())); detail != "" {
		e.Details = map[string]any{"detail": detail}
	}
	return e
}
