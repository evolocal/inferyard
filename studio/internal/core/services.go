package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/catalog"
	"inferyard/internal/clientconnect"
	"inferyard/internal/engines"
	"inferyard/internal/logging"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/proxy"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const primaryEngineServiceKey = "__primary__"

func ServiceIDFor(model, engine string) string {
	m, e := strings.TrimSpace(model), strings.TrimSpace(engine)
	sum := sha256.Sum256([]byte(m + "\x00" + e))
	return fmt.Sprintf("%s-%s-%s", sanitizeSlugPart(m, 32), sanitizeSlugPart(e, 24), hex.EncodeToString(sum[:4]))
}
func isActiveServiceState(st string) bool {
	return st == "starting" || st == "running" || st == "stopping"
}
func entryEffectivePort(e *engineEntry) int {
	if e == nil || !isActiveServiceState(e.state.State) {
		return 0
	}
	return cmp.Or(e.state.Port, portFromEndpoint(e.state.Endpoint))
}
func (s *Service) primaryEngineLocked() *engineEntry { return s.services[primaryEngineServiceKey] }
func (s *Service) primaryOrphanLocked() *orphanEngine {
	return s.orphanedServices[primaryEngineServiceKey]
}
func (s *Service) setPrimaryEngineLocked(e *engineEntry) {
	if e == nil {
		delete(s.services, primaryEngineServiceKey)
	} else {
		mapPut(&s.services, primaryEngineServiceKey, e)
	}
}
func (s *Service) publishServicesStateLocked() {
	s.pub("services.state", map[string]any{"services": s.managedServicesLocked()})
}
func (s *Service) hasActiveServicesLocked() bool {
	for _, e := range s.services {
		if e != nil && isActiveServiceState(e.state.State) {
			return true
		}
	}
	return false
}
func (s *Service) findManagedEntryLocked(id string) *engineEntry {
	if id == "" || id == primaryEngineServiceKey {
		return nil
	}
	if e := s.services[id]; e != nil {
		return e
	}
	if p := s.primaryEngineLocked(); p != nil && p.state.ServiceID == id {
		return p
	}
	return nil
}
func (s *Service) ManagedServices() []EngineState { return withMu(&s.mu, s.managedServicesLocked) }
func (s *Service) managedServicesLocked() []EngineState {
	out, seen := make([]EngineState, 0, len(s.services)+len(s.orphanedServices)), map[string]bool{}
	for id, e := range s.services {
		if e == nil || !isActiveServiceState(e.state.State) || (id == primaryEngineServiceKey && normalizeEngineOrigin(e.state.Origin) != EngineOriginStandalone) {
			continue
		}
		if key := cmp.Or(e.state.ServiceID, id); id != primaryEngineServiceKey || e.state.ServiceID != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		out = append(out, clone(e.state))
	}
	for id, o := range s.orphanedServices {
		if id != primaryEngineServiceKey && o != nil && !seen[id] {
			out, seen[id] = append(out, clone(o.state)), true
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt != "" && (out[j].StartedAt == "" || out[i].StartedAt < out[j].StartedAt)
		}
		return out[i].ServiceID < out[j].ServiceID
	})
	return out
}
func (s *Service) ManagedService(serviceID string) (EngineState, bool) {
	id := strings.TrimSpace(serviceID)
	if id == "" || id == primaryEngineServiceKey {
		return EngineState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.orphanedServices[id]; o != nil {
		return clone(o.state), true
	}
	if e := s.findManagedEntryLocked(id); e != nil {
		return clone(e.state), true
	}
	return EngineState{}, false
}
func (s *Service) StopManagedService(serviceID string) (EngineState, *ApiError) {
	if id := strings.TrimSpace(serviceID); id == "" || id == primaryEngineServiceKey {
		return EngineState{}, Err("invalid_request")
	} else {
		return s.stopEntryAsync(id)
	}
}
func (s *Service) StopOrphanService(id string) (EngineState, *ApiError) {
	return s.orphanServiceOp(id, true)
}
func (s *Service) DiscardOrphanService(id string) (EngineState, *ApiError) {
	return s.orphanServiceOp(id, false)
}
func (s *Service) orphanServiceOp(id string, stop bool) (EngineState, *ApiError) {
	if strings.TrimSpace(id) == "" {
		return EngineState{}, Err("invalid_request")
	}
	return s.mutateOrphanByID(id, Err("not_found"), stop)
}
func (s *Service) ServiceLogTail(serviceID string, lines int) ([]string, *ApiError) {
	st, ok := s.ManagedService(serviceID)
	switch {
	case !ok:
		return nil, Err("not_found")
	case strings.TrimSpace(st.LogPath) == "":
		return []string{}, nil
	}
	tail, err := s.EngineLogTail(st.LogPath, lines)
	if err != nil {
		return nil, Err("not_found")
	}
	return pick(strings.TrimSpace(tail) == "", []string{}, strings.Split(tail, "\n")), nil
}
func (s *Service) firstOrphanServiceLocked() *orphanEngine {
	var minID string
	for id := range s.orphanedServices {
		if id != primaryEngineServiceKey && (minID == "" || id < minID) {
			minID = id
		}
	}
	return s.orphanedServices[minID]
}
func (s *Service) primaryManagedServiceLocked() EngineState {
	if o := s.firstOrphanServiceLocked(); o != nil {
		return clone(o.state)
	}
	if active := s.managedServicesLocked(); len(active) > 0 {
		return active[0]
	}
	var latest *engineEntry
	for id, e := range s.services {
		if id != primaryEngineServiceKey && e != nil && (latest == nil || e.state.StartedAt > latest.state.StartedAt) {
			latest = e
		}
	}
	if latest != nil {
		return clone(latest.state)
	}
	return EngineState{State: "stopped"}
}
func (s *Service) recordOrphanFromEntryLocked(e *engineEntry, err *ApiError) {
	st := clone(e.state)
	st.State, st.Error = "orphaned", err
	key := cmp.Or(e.state.ServiceID, primaryEngineServiceKey)
	mapPut(&s.orphanedServices, key, &orphanEngine{owner: e.owner, ref: e.ownerRef, state: st})
	s.pub("engine.state", map[string]any{"engine": clone(st)})
	if key != primaryEngineServiceKey {
		s.publishServicesStateLocked()
	}
}
func (s *Service) occupiedPortsLocked() map[int]bool {
	ports := map[int]bool{}
	for _, e := range s.services {
		if p := entryEffectivePort(e); p > 0 {
			ports[p] = true
		}
	}
	for p := range s.reservedPorts {
		if p > 0 {
			ports[p] = true
		}
	}
	return ports
}
func (s *Service) activePortInUseLocked(port int) bool {
	for _, e := range s.services {
		if entryEffectivePort(e) == port {
			return true
		}
	}
	return false
}

const (
	defaultAdoptPollInterval, exitNoticeLogTailLines = time.Second, 12
	ExitHintOOM, ExitHintPortInUse                   = "oom", "port_in_use"
)

type ServiceExitNotice struct {
	ID            string   `json:"id"`
	ServiceID     string   `json:"service_id,omitempty"`
	PresetName    string   `json:"preset_name,omitempty"`
	Model         string   `json:"model"`
	Engine        string   `json:"engine"`
	Port          int      `json:"port,omitempty"`
	RequestedPort int      `json:"requested_port,omitempty"`
	LANAccess     bool     `json:"lan_access,omitempty"`
	ContextSize   int64    `json:"context_size,omitempty"`
	GPULayers     *int     `json:"gpu_layers,omitempty"`
	Threads       *int     `json:"threads,omitempty"`
	ExtraArgs     []string `json:"extra_args,omitempty"`
	LogPath       string   `json:"log_path,omitempty"`
	ExitedAt      string   `json:"exited_at,omitempty"`
	DetectedAt    string   `json:"detected_at,omitempty"`
	ExitCode      *int     `json:"exit_code,omitempty"`
	WhileAway     bool     `json:"while_away"`
	LogTail       []string `json:"log_tail,omitempty"`
	Hint          string   `json:"hint,omitempty"`
	Dismissed     bool     `json:"dismissed,omitempty"`
}

func (s *Service) prepareAdoptedStandaloneService(workspace string, ref engineOwnerRef, owner engineOwner, migrate bool) *engineEntry {
	if owner.ServiceID == "" {
		if m, e := cmp.Or(owner.ModelName, owner.Model), cmp.Or(owner.Engine, owner.Family); m != "" && e != "" {
			owner.ServiceID = ServiceIDFor(m, e)
		} else {
			owner.ServiceID = sanitizeSlugPart(owner.Candidate, 48)
		}
	}
	if migrate && workspace != "" && owner.ServiceID != "" {
		if nextRef := serviceOwnerRef(workspace, owner.ServiceID); s.writeEngineOwnerRef(nextRef, owner) == nil {
			if ref.isPrimary {
				_ = s.removeEngineOwnerRef(ref, owner)
			}
			ref = nextRef
		}
	}
	port, logPath := cmp.Or(owner.Port, portFromEndpoint(owner.Endpoint)), owner.LogFile
	if logPath != "" && !filepath.IsAbs(logPath) {
		logPath = filepath.Join(workspace, "logs", logPath)
	}
	var pr engineProbeOutcome
	if owner.Endpoint != "" {
		pr = probeEngineHealthWithMetadata(context.Background(), &http.Client{Timeout: 500 * time.Millisecond}, supervisor.HealthProbeOptions{Endpoint: owner.Endpoint, Family: owner.Family, AllowModelsFallback: owner.Local, RequireMLXVLM: ownerUsesMLXVLMServer(owner)})
		if !pr.health.Ready {
			coreLog().Debug("adopted_engine_probe_not_ready",
				"service_id", owner.ServiceID,
				"engine", owner.Family,
				"endpoint", owner.Endpoint,
				"probe_url", pr.health.ProbeURL,
				"http_status", pr.health.HTTPStatus,
				"failure_reason", pr.health.FailureReason,
				"detail", pr.health.Detail,
			)
		}
	}
	st := ownerToEngineState(owner, pickStr(pr.health.Ready, "running", "starting"), EngineOriginStandalone, owner.ServiceID, logPath, port, true, nil)
	if pr.health.Ready {
		applyObservedEngineState(&st, pr.servedModel, pr.contextWindow)
	}
	return &engineEntry{ownerRef: ref, owner: owner, pidSnapshot: buildOwnerPIDSnapshot(owner.PID, owner), family: owner.Family, wasHealthy: pr.health.Ready, adopted: true, stop: make(chan struct{}), detach: make(chan struct{}), done: make(chan struct{}), state: st}
}
func (s *Service) installAdoptedStandaloneServiceLocked(e *engineEntry) bool {
	if e == nil || e.state.ServiceID == "" || e.state.ServiceID == primaryEngineServiceKey || s.services[e.state.ServiceID] != nil || s.orphanedServices[e.state.ServiceID] != nil {
		return false
	}
	mapPut(&s.services, e.state.ServiceID, e)
	s.publishEngineLocked(e)
	go s.monitorEngine(e, e.state.Endpoint)
	return true
}
func ownerUsesMLXVLMServer(o engineOwner) bool {
	if strings.TrimSpace(o.Family) != "mlx-lm" {
		return false
	}
	if s := strings.TrimSpace(o.ServedModel); s != "" && s != "default_model" && o.Model != "" && normalizedPath(s) == normalizedPath(o.Model) {
		return true
	}
	return o.Model != "" && engines.ResolveMLXStandaloneServer(o.Model, o.Executable).Module == "mlx_vlm.server"
}
func containsASCIIWord(lower, word string) bool {
	for start := 0; ; {
		i := strings.Index(lower[start:], word)
		if i < 0 {
			return false
		}
		if p, end := start+i, start+i+len(word); (p == 0 || lower[p-1] < 'a' || lower[p-1] > 'z') && (end == len(lower) || lower[end] < 'a' || lower[end] > 'z') {
			return true
		}
		start += i + 1
	}
}
func detectServiceExitHint(lines []string) string {
	joined := strings.ToLower(strings.Join(lines, "\n"))
	switch {
	case containsAnySub(joined, "out of memory", "outofmemory", "sigkill", "cudamalloc", "cudaerrormemoryallocation", "failed to allocate", "can't allocate", "cannot allocate", "insufficient memory", "vk_error_out_of_device_memory") ||
		containsASCIIWord(joined, "oom") ||
		slices.ContainsFunc(lines, func(line string) bool {
			l := strings.ToLower(line)
			return strings.Contains(l, "metal") && ((strings.Contains(l, "failed") && containsAnySub(l, "buffer", "alloc", "memory")) || (strings.Contains(l, "attempting to allocate") && strings.Contains(l, "maximum allowed")))
		}):
		return ExitHintOOM
	case containsAnySub(joined, "address already in use", "only one usage of each socket address") || containsASCIIWord(joined, "eaddrinuse") || containsASCIIWord(joined, "wsaeaddrinuse"):
		return ExitHintPortInUse
	}
	return ""
}
func (s *Service) exitNoticeScopeKeyLocked(ws string) string {
	return normalizeStudioScopeKey(cmp.Or(strings.TrimSpace(ws), str(workspaceRoot(s.settings))))
}
func (s *Service) ensureExitNoticesLoadedLocked() {
	if s.exitNoticesLoaded {
		return
	}
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		if notices, err := sdb.listServiceExits(ctx, s.exitNoticeScopeKeyLocked("")); err == nil {
			s.exitNotices = notices
		}
		return nil
	})
	s.exitNoticesLoaded = true
}
func (s *Service) recordExitNotice(ws string, n ServiceExitNotice, fbModel, fbEngine, endpoint string, publishOnErr bool) error {
	n.ID, n.Model, n.Engine, n.Port = uuid(), cmp.Or(n.Model, fbModel), cmp.Or(n.Engine, fbEngine), cmp.Or(n.Port, portFromEndpoint(endpoint))
	n.GPULayers, n.Threads, n.ExtraArgs = cloneValPtr(n.GPULayers), cloneValPtr(n.Threads), slices.Clone(n.ExtraArgs)
	if strings.TrimSpace(n.LogPath) != "" {
		if rawTail, err := readLogTailWindow(n.LogPath); err == nil && strings.TrimSpace(rawTail) != "" {
			if clean := extractCleanTailLines(rawTail, exitNoticeLogTailLines); len(clean) > 0 {
				n.LogTail, n.Hint = summarizeLogTailLines(rawTail, exitNoticeLogTailLines), detectServiceExitHint(clean)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureExitNoticesLoadedLocked()
	s.exitNotices = append([]ServiceExitNotice{clone(n)}, slices.DeleteFunc(slices.Clone(s.exitNotices), func(x ServiceExitNotice) bool { return x.ID == n.ID })...)
	raw, err := json.Marshal(n)
	if err == nil {
		err = s.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
			return sdb.execWrite(ctx, `INSERT INTO service_exits (scope_key, notice_id, service_id, model, engine, created_ord, payload_json, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(scope_key, notice_id) DO UPDATE SET service_id=excluded.service_id, model=excluded.model, engine=excluded.engine, created_ord=excluded.created_ord, payload_json=excluded.payload_json, updated_at=excluded.updated_at;`,
				s.exitNoticeScopeKeyLocked(ws), n.ID, n.ServiceID, n.Model, n.Engine, time.Now().UTC().UnixNano(), string(raw), now())
		})
	}
	if err == nil || publishOnErr {
		s.pub("service.exited", map[string]any{"notice": clone(n)})
	}
	return err
}
func (s *Service) recordExitedWhileAway(ws string, o engineOwner) error {
	return s.recordExitNotice(ws, ServiceExitNotice{ServiceID: o.ServiceID, Model: o.ModelName, Engine: o.Engine, Port: o.Port, RequestedPort: o.RequestedPort, LANAccess: o.LANAccess, ContextSize: o.ContextSize, GPULayers: o.GPULayers, Threads: o.Threads, ExtraArgs: o.ExtraArgs, LogPath: pickStr(o.LogFile != "", filepath.Join(ws, "logs", o.LogFile), ""), DetectedAt: now(), WhileAway: true}, o.Model, o.Family, o.Endpoint, false)
}
func (s *Service) recordUnexpectedStandaloneExit(e *engineEntry, exitCode *int) error {
	if normalizeEngineOrigin(e.state.Origin) != EngineOriginStandalone {
		return nil
	}
	st := e.state
	return s.recordExitNotice(str(workspaceRoot(s.userSettings())), ServiceExitNotice{ServiceID: st.ServiceID, PresetName: st.PresetName, Model: st.ModelName, Engine: st.EngineName, Port: st.Port, RequestedPort: st.RequestedPort, LANAccess: st.LANAccess, ContextSize: st.ContextSize, GPULayers: st.GPULayers, Threads: st.Threads, ExtraArgs: st.ExtraArgs, LogPath: st.LogPath, ExitedAt: now(), ExitCode: cloneValPtr(exitCode)}, st.Model, st.Family, st.Endpoint, true)
}
func (s *Service) clearExitNoticesForServiceLocked(serviceID, model, engine string) {
	s.ensureExitNoticesLoadedLocked()
	if rem := slices.DeleteFunc(slices.Clone(s.exitNotices), func(n ServiceExitNotice) bool {
		return (serviceID != "" && n.ServiceID == serviceID) || (model != "" && engine != "" && n.Model == model && n.Engine == engine)
	}); len(rem) != len(s.exitNotices) {
		s.exitNotices = rem
		_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
			return sdb.deleteServiceExitsByService(ctx, s.exitNoticeScopeKeyLocked(""), serviceID, model, engine)
		})
	}
}
func (s *Service) ExitedServiceNotices() []ServiceExitNotice {
	return withMu(&s.mu, func() []ServiceExitNotice {
		s.ensureExitNoticesLoadedLocked()
		return pick(len(s.exitNotices) == 0, []ServiceExitNotice{}, clone(s.exitNotices))
	})
}
func (s *Service) dismissExitNotices(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureExitNoticesLoadedLocked()
	q, args := `DELETE FROM service_exits WHERE scope_key = ?;`, []any{s.exitNoticeScopeKeyLocked("")}
	if id != "" {
		q, args = `DELETE FROM service_exits WHERE scope_key = ? AND notice_id = ?;`, append(args, id)
	}
	if err := s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error { return sdb.execWrite(ctx, q, args...) }); err != nil {
		return err
	}
	payload := map[string]any{}
	if id != "" {
		s.exitNotices, payload["id"] = slices.DeleteFunc(slices.Clone(s.exitNotices), func(n ServiceExitNotice) bool { return n.ID == id }), id
	} else {
		s.exitNotices = nil
	}
	s.pub("service.exit_notice_cleared", payload)
	return nil
}
func (s *Service) DismissExitedServiceNoticeByID(id string) error { return s.dismissExitNotices(id) }
func (s *Service) DismissExitedServiceNotice() error              { return s.dismissExitNotices("") }

const defaultRuntimeMemSampleInterval, localServiceMemPublishDeltaGB = 4 * time.Second, 16.0 / 1024.0

var (
	sampleProcessTreeRSSFunc = func(pids []int) *float64 {
		return supervisor.SampleProcessTreeMemoryGB(context.Background(), pids, true)
	}
	sampleHostAvailableMemoryBytesFunc = platforms.HostAvailableMemoryBytes
	hostMemorySamplerStubbed           bool
)

func SetTestHostAvailableMemoryBytes(fn func() (int64, bool)) func() {
	prev, prevStub := sampleHostAvailableMemoryBytesFunc, hostMemorySamplerStubbed
	sampleHostAvailableMemoryBytesFunc, hostMemorySamplerStubbed = pick(fn != nil, fn, platforms.HostAvailableMemoryBytes), fn != nil
	return func() { sampleHostAvailableMemoryBytesFunc, hostMemorySamplerStubbed = prev, prevStub }
}
func (s *Service) RefreshHostMemorySnapshot() bool {
	if s == nil || (!hostMemorySamplerStubbed && inspectDeviceStubbed) {
		return false
	}
	avail, ok := sampleHostAvailableMemoryBytesFunc()
	if !ok || avail < 0 {
		return false
	}
	var snapCopy []byte
	var ts *string
	var needRefresh bool
	s.withLock(func() {
		if len(s.device.Snapshot) == 0 {
			needRefresh = true
			return
		}
		doc, ok := unjson[map[string]any](s.device.Snapshot)
		if !ok || doc == nil {
			return
		}
		target := pick(obj(doc["hardware"]) != nil, obj(doc["hardware"]), doc)
		if total := integer(target["memory_total_bytes"]); total != nil && *total > 0 && avail > *total {
			return
		}
		target["memory_available_bytes"] = avail
		if patched, err := json.Marshal(doc); err == nil {
			ts = ptr(now())
			s.device.Snapshot, s.device.HostMemoryCapturedAt, snapCopy = json.RawMessage(patched), ts, slices.Clone(patched)
		}
	})
	if needRefresh {
		_ = s.RefreshDevice()
		return false
	}
	if snapCopy == nil {
		return false
	}
	s.pub("device.memory", map[string]any{"snapshot": json.RawMessage(snapCopy), "host_memory_captured_at": ts})
	return true
}

type ServiceMemoryBudget struct {
	TotalGB     float64 `json:"total_gb"`
	AvailableGB float64 `json:"available_gb"`
	UsedGB      float64 `json:"used_gb"`
	EstimatedGB float64 `json:"estimated_gb"`
	RemainingGB float64 `json:"remaining_gb"`
	Enough      bool    `json:"enough"`
	Known       bool    `json:"known"`
}

func devicePoolCapturedAt(d DeviceResponse, hw catalog.MemoryPool) *string {
	return pick(hw.UsingHostPool && d.HostMemoryCapturedAt != nil, d.HostMemoryCapturedAt, d.CapturedAt)
}
func roundMemoryGB(v float64) float64 { return pick(v <= 0, 0.0, math.Round(v*100)/100) }
func isCPUOnlyGPULayers(g *int) bool  { return g != nil && *g == 0 }
func serviceUsesMemoryPool(hw catalog.MemoryPool, g *int) bool {
	return hw.Unified || isCPUOnlyGPULayers(g) == hw.UsingHostPool
}
func parseHardwareMemoryBudget(snap json.RawMessage, forceHost bool) catalog.MemoryPool {
	h, p := catalog.LaunchMemoryPools(snap)
	return pick(forceHost, h, p)
}
func EstimateModelWeightsAndKVGB(sz, ctx int64, kv float64) (float64, float64, float64, bool) {
	return catalog.EstimateModelWeightsAndKVGB(sz, ctx, kv)
}
func EstimateModelWeightsAndKVGBWithArch(sz, ctx int64, kv float64, a catalog.ModelKVArch) (float64, float64, float64, bool) {
	return catalog.EstimateModelMemoryWithArch(sz, ctx, kv, a)
}
func ExtraArgsKVFactor(fam string, extra []string) float64 {
	if strings.TrimSpace(fam) == "splash" {
		if spans := collectRunParamSpans(extra, splashSpecs); len(spans["--kv-format"]) > 0 {
			if raw, ok := effectiveRunParamValue(spans["--kv-format"]); ok {
				switch strings.ToLower(strings.TrimSpace(raw)) {
				case "int8":
					return 0.55
				case "nvfp4", "q4_gs32_zpf16":
					return 0.32
				case "bf16":
					return 1.0
				}
			}
		}
		return 0.55
	}
	return catalog.ExtraArgsKVFactor(fam, extra)
}
func (m ModelAsset) EffectiveMemoryBytes() *int64 {
	return pick(m.ResidentBytes != nil && *m.ResidentBytes > 0, m.ResidentBytes, m.SizeBytes)
}
func int64Val(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}
func (m ModelAsset) KVArch() catalog.ModelKVArch {
	return catalog.ModelKVArch{BlockCount: max(int64(0), int64Val(m.BlockCount)), KVHeadCount: max(int64(0), int64Val(m.HeadCountKV)), HeadDim: max(int64(0), int64Val(m.HeadDim)), KVElementsPerToken: max(int64(0), int64Val(m.KVElementsPerToken))}
}
func modelAssetFromRegistry(reg registryData, model string) (ModelAsset, bool) {
	target, norm := strings.TrimSpace(model), normalizedPath(strings.TrimSpace(model))
	for _, e := range reg.models {
		if target != "" && (e.model.Name == target || e.path == target || (norm != "" && normalizedPath(e.path) == norm)) {
			return e.model, true
		}
	}
	return ModelAsset{}, false
}
func effectiveAvailableMemoryGB(hw catalog.MemoryPool, reflected, excluded float64) float64 {
	if !hw.Known {
		return 0
	}
	return roundMemoryGB(pick(hw.HasSnapshotFree, min(hw.CapGB, hw.SnapshotFreeGB+reflected+excluded), hw.CapGB))
}
func (s *Service) activeServicesMemoryForPoolLocked(reg registryData, hw catalog.MemoryPool, excludeID string, capturedAt *string) (used, reflected, exclReflected float64) {
	capTime, capErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(str(capturedAt)))
	seen := map[*engineEntry]bool{}
	for _, e := range s.services {
		if e == nil || seen[e] || (e.state.State != "starting" && e.state.State != "running") || (hw.Known && !serviceUsesMemoryPool(hw, e.state.GPULayers)) {
			continue
		}
		seen[e] = true
		usage, _, _ := ServiceMemoryUsage(e.state)
		if usage <= 0 {
			if ma, ok := modelAssetFromRegistry(reg, cmp.Or(e.state.ModelName, e.state.Model)); ok {
				_, _, usage, _ = EstimateModelAssetMemory(ma, e.state.Family, e.state.ContextSize, 1.0)
			}
		}
		if usage <= 0 {
			continue
		}
		startTime, startErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(e.state.StartedAt))
		ref := e.state.State == "running" && capErr == nil && startErr == nil && !startTime.After(capTime)
		if excludeID != "" && e.state.ServiceID == excludeID {
			if ref {
				exclReflected += usage
			}
			continue
		}
		used += usage
		if ref {
			reflected += usage
		}
	}
	for id, prep := range s.preparingServices {
		if (excludeID != "" && id == excludeID) || (hw.Known && !serviceUsesMemoryPool(hw, prep.gpuLayers)) || (s.services[id] != nil && (s.services[id].state.State == "starting" || s.services[id].state.State == "running")) {
			continue
		}
		used += max(0, prep.estimatedMemoryGB)
	}
	return roundMemoryGB(used), roundMemoryGB(reflected), roundMemoryGB(exclReflected)
}
func (s *Service) CheckServiceMemoryBudget(model, engine string, ctx int64) ServiceMemoryBudget {
	return s.CheckServiceMemoryBudgetForRequest(StandaloneStartRequest{Model: model, Engine: engine, ContextSize: ctx})
}
func (s *Service) CheckServiceMemoryBudgetForRequest(req StandaloneStartRequest) ServiceMemoryBudget {
	reg := s.registry()
	return withMu(&s.mu, func() ServiceMemoryBudget {
		return s.checkServiceMemoryBudgetWithArgsLocked(req.Model, req.Engine, req.ContextSize, req.GPULayers, req.ExtraArgs, reg)
	})
}
func (s *Service) checkServiceMemoryBudgetWithArgsLocked(model, engine string, contextSize int64, gpuLayers *int, extraArgs []string, reg registryData) ServiceMemoryBudget {
	model, engine = strings.TrimSpace(model), strings.TrimSpace(engine)
	hw := parseHardwareMemoryBudget(s.device.Snapshot, isCPUOnlyGPULayers(gpuLayers))
	used, ref, excl := s.activeServicesMemoryForPoolLocked(reg, hw, pickStr(model != "" && engine != "", ServiceIDFor(model, engine), ""), devicePoolCapturedAt(s.device, hw))
	avail := effectiveAvailableMemoryGB(hw, ref, excl)
	var est float64
	var estOK bool
	if ma, ok := modelAssetFromRegistry(reg, model); ok {
		fam := "llama-cpp"
		if i := slices.IndexFunc(reg.engines, func(e registryEntry) bool { return e.engine.Name == engine || e.path == engine }); i >= 0 {
			fam = cmp.Or(reg.engines[i].family, reg.engines[i].engine.Family, "llama-cpp")
		}
		_, _, est, estOK = EstimateModelAssetMemory(ma, fam, contextSize, ExtraArgsKVFactor(fam, extraArgs))
	}
	rem, known := roundMemoryGB(max(0, avail-used)), hw.Known && estOK
	return ServiceMemoryBudget{hw.TotalGB, avail, used, est, rem, !known || est <= rem+1e-6, known}
}
func ServiceMemoryUsage(st EngineState) (float64, bool, bool) {
	switch {
	case st.RuntimeMemoryGB != nil && *st.RuntimeMemoryGB > 0:
		return roundMemoryGB(*st.RuntimeMemoryGB), true, true
	case st.EstimatedMemoryGB > 0:
		return roundMemoryGB(st.EstimatedMemoryGB), false, true
	}
	return 0, false, false
}
func (s *Service) CurrentServiceMemorySummary() ServiceMemoryBudget {
	var hasActive bool
	var hw catalog.MemoryPool
	s.withLock(func() {
		hasActive = len(s.preparingServices) > 0 || slices.ContainsFunc(s.managedServicesLocked(), func(st EngineState) bool { return st.State == "starting" || st.State == "running" })
		hw = parseHardwareMemoryBudget(s.device.Snapshot, false)
	})
	var used, ref float64
	if hasActive {
		reg := s.registry()
		s.withLock(func() {
			hw = parseHardwareMemoryBudget(s.device.Snapshot, false)
			used, ref, _ = s.activeServicesMemoryForPoolLocked(reg, hw, "", devicePoolCapturedAt(s.device, hw))
		})
	}
	if !hw.Known {
		return ServiceMemoryBudget{UsedGB: used, Enough: true}
	}
	avail := effectiveAvailableMemoryGB(hw, ref, 0)
	rem := roundMemoryGB(max(0, avail-used))
	return ServiceMemoryBudget{hw.TotalGB, avail, used, 0, rem, rem > 0, true}
}
func entryProcessPIDsLocked(e *engineEntry) []int {
	switch {
	case e == nil:
		return nil
	case len(e.pidSnapshot) > 0:
		return e.pidSnapshot
	case e.state.Pid > 0:
		return []int{int(e.state.Pid)}
	}
	return nil
}
func (s *Service) maybeSampleRuntimeMemory(e *engineEntry, last *time.Time, force bool) {
	if e == nil || (!force && last != nil && !last.IsZero() && time.Since(*last) < cmp.Or(s.runtimeMemInterval, defaultRuntimeMemSampleInterval)) {
		return
	}
	var running bool
	var pids []int
	s.withLock(func() { running, pids = e.state.State == "running", entryProcessPIDsLocked(e) })
	if !running || len(pids) == 0 {
		return
	}
	sampled := sampleProcessTreeRSSFunc(pids)
	if last != nil {
		*last = time.Now()
	}
	s.withLock(func() {
		prev := e.state.RuntimeMemoryGB
		if e.state.State != "running" || ((prev == nil) == (sampled == nil) && (prev == nil || math.Abs(*sampled-*prev) < localServiceMemPublishDeltaGB)) {
			return
		}
		e.state.RuntimeMemoryGB = sampled
		s.pub("services.memory", map[string]any{"services": s.managedServicesLocked(), "engine": clone(e.state)})
	})
}

func claimProcessPort(port int) bool {
	return port > 0 && port <= 65535 && withMu(&processReservedPortsMu, func() bool {
		if processReservedPorts[port] {
			return false
		}
		processReservedPorts[port] = true
		return true
	})
}
func releaseProcessPort(port int) {
	if port > 0 {
		processReservedPortsMu.Lock()
		delete(processReservedPorts, port)
		processReservedPortsMu.Unlock()
	}
}
func addProcessReservedPorts(exclude map[int]bool) {
	processReservedPortsMu.Lock()
	maps.Copy(exclude, processReservedPorts)
	processReservedPortsMu.Unlock()
}
func listenTCPPort(host string, port int) (int, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(cmp.Or(host, "127.0.0.1"), strconv.Itoa(port)))
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	if addr, ok := ln.Addr().(*net.TCPAddr); ok && addr.Port > 0 {
		return addr.Port, nil
	}
	return 0, errors.New("unexpected listener address")
}
func listenPortOnHost(host string, port int) (int, error) {
	if host == "" || host == "127.0.0.1" || host == "localhost" {
		return reservePortFunc(port)
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		if port > 0 {
			if _, err := reservePortFunc(port); err != nil {
				return 0, err
			}
			return listenTCPPort(host, port)
		}
		p, err := listenTCPPort(host, 0)
		if err == nil {
			_, err = reservePortFunc(p)
		}
		return p, err
	}
	return listenTCPPort(host, port)
}
func ChooseFreeLoopbackPort(preferred int) (int, error) {
	return ChooseFreePortExcluding("127.0.0.1", preferred, nil)
}
func portAvailableForChoice(port int, exclude map[int]bool) bool {
	return port > 0 && !exclude[port] && withMu(&processReservedPortsMu, func() bool { return !processReservedPorts[port] })
}
func ChooseFreePortExcluding(host string, preferred int, exclude map[int]bool) (int, error) {
	host = cmp.Or(host, "127.0.0.1")
	if preferred <= 65535 && portAvailableForChoice(preferred, exclude) {
		if p, err := reservePortOnHostFunc(host, preferred); err == nil && portAvailableForChoice(p, exclude) {
			return p, nil
		}
	}
	for range 32 {
		if p, err := reservePortOnHostFunc(host, 0); err != nil {
			return 0, err
		} else if portAvailableForChoice(p, exclude) {
			return p, nil
		}
	}
	return 0, errors.New("no free port available")
}
func checkBindPortAvailable(host string, port int) error {
	_, err := reservePortOnHostFunc(cmp.Or(host, "127.0.0.1"), port)
	return err
}
func localHealthEndpoint(ep string) string { return supervisor.LoopbackEndpoint(ep) }
func applyLANAccess(startup Startup, serveDir string, lanAccess bool) (Startup, *ApiError) {
	startup.LANAccess = lanAccess
	targetHost, port := pickStr(lanAccess, "0.0.0.0", "127.0.0.1"), portFromEndpoint(startup.Endpoint)
	if port <= 0 {
		_, port = startupAddress(startup.Args)
	}
	if port > 0 {
		startup.Endpoint = "http://" + net.JoinHostPort(targetHost, strconv.Itoa(port))
	}
	if !lanAccess {
		return startup, nil
	}
	if inferyard.SupportsRuntimeConfig(startup.Family) {
		for i, arg := range startup.Args {
			key, val, inline := strings.Cut(arg, "=")
			if key != "--config" || (!inline && i+1 >= len(startup.Args)) {
				continue
			}
			cfgPath := strings.TrimSpace(pickStr(inline, val, startup.Args[min(i+1, len(startup.Args)-1)]))
			if cfgPath == "" {
				break
			}
			raw, err := os.ReadFile(cfgPath)
			doc, ok := unjson[map[string]any](raw)
			if err != nil || !ok {
				return Startup{}, Err("internal_error")
			}
			doc["host"] = targetHost
			if srv := obj(doc["server"]); srv != nil {
				srv["host"] = targetHost
			}
			dst := filepath.Join(cmp.Or(serveDir, filepath.Dir(cfgPath)), "polystrata-lan.json")
			if enc, err := json.MarshalIndent(doc, "", "  "); err != nil || writeFileAtomicPath(dst, enc, 0o700, 0) != nil {
				return Startup{}, Err("internal_error")
			}
			args := slices.Clone(startup.Args)
			if inline {
				args[i] = "--config=" + dst
			} else {
				args[i+1] = dst
			}
			startup.Args = args
			break
		}
		if !slices.ContainsFunc(startup.Args, func(a string) bool { k, _, _ := strings.Cut(a, "="); return k == "--host" }) {
			return startup, nil
		}
	}
	startup.Args = replaceOrAppendFlag(startup.Args, []string{"--host"}, "--host", targetHost)
	return startup, nil
}

type ServicePreset struct {
	NodeID        string                    `json:"node_id,omitempty"`
	PresetName    string                    `json:"preset_name,omitempty"`
	Model         string                    `json:"model"`
	Engine        string                    `json:"engine"`
	Port          int                       `json:"port,omitempty"`
	LANAccess     bool                      `json:"lan_access,omitempty"`
	ContextSize   int64                     `json:"context_size"`
	GPULayers     *int                      `json:"gpu_layers,omitempty"`
	Threads       *int                      `json:"threads,omitempty"`
	ExtraArgs     []string                  `json:"extra_args,omitempty"`
	Formal        bool                      `json:"formal,omitempty"`
	StrataTuning  *tuning.StrataTuneOverlay `json:"strata_tuning,omitempty"`
	LastStartedAt string                    `json:"last_started_at,omitempty"`
}
type ServicePresetKey struct{ Model, Engine, PresetName string }

func normalizePresetNodeID(id string) string {
	t := strings.TrimSpace(id)
	return pickStr(t == "" || t == LocalNodeID, "", t)
}
func (s *Service) RecentServices() []ServicePreset         { return s.RecentNodeServices(LocalNodeID) }
func (s *Service) SaveServicePreset(p ServicePreset) error { return s.saveServicePreset(p, true) }
func (s *Service) SaveServicePresetChecked(p ServicePreset, ow bool) error {
	return s.saveServicePreset(p, ow)
}
func (s *Service) presetScopeKey() string { return normalizeStudioScopeKey(s.currentWorkspaceRoot()) }
func (s *Service) saveServicePreset(p ServicePreset, allowOverwrite bool) error {
	p.NodeID, p.PresetName, p.Model, p.Engine = normalizePresetNodeID(p.NodeID), strings.TrimSpace(p.PresetName), strings.TrimSpace(p.Model), strings.TrimSpace(p.Engine)
	if len([]rune(p.PresetName)) > 64 || strings.ContainsRune(p.PresetName, 0) || p.Model == "" || p.Engine == "" {
		return Err("invalid_input")
	}
	cleaned, apiErr := validateServiceLaunchParams(p.Port, p.GPULayers, p.Threads, p.ExtraArgs)
	if apiErr != nil {
		return apiErr
	}
	if p.Formal {
		cleaned = preparation.StripFormalMLXStandaloneArgs(cleaned)
	}
	if p.StrataTuning != nil && !p.StrataTuning.IsEmpty() {
		sanitized, err := tuning.SanitizeStrataTuneOverlay(*p.StrataTuning)
		if err != nil {
			return Err("invalid_input")
		}
		p.StrataTuning = &sanitized
	} else {
		p.StrataTuning = nil
	}
	p.LastStartedAt, p.GPULayers, p.Threads, p.ExtraArgs = cmp.Or(p.LastStartedAt, now()), cloneValPtr(p.GPULayers), cloneValPtr(p.Threads), cleaned
	s.presetsMu.Lock()
	defer s.presetsMu.Unlock()
	var existed, ran bool
	if err := s.withStudioDB(true, func(ctx context.Context, sdb *studioDB) (e error) {
		ran = true
		existed, e = sdb.saveServicePreset(ctx, s.presetScopeKey(), p, allowOverwrite)
		return e
	}); err != nil || !ran {
		return Err("io_error")
	}
	return pick[error](existed && !allowOverwrite, Conflict("preset_exists"), nil)
}
func (s *Service) deleteNodeServicePresets(nodeID string, keys []ServicePresetKey) (int, error) {
	cleanKeys, seen := make([]ServicePresetKey, 0, len(keys)), make(map[ServicePresetKey]bool, len(keys))
	for _, k := range keys {
		n := ServicePresetKey{strings.TrimSpace(k.Model), strings.TrimSpace(k.Engine), strings.TrimSpace(k.PresetName)}
		if n.Model != "" && n.Engine != "" && !seen[n] {
			seen[n], cleanKeys = true, append(cleanKeys, n)
		}
	}
	if len(cleanKeys) == 0 {
		return 0, nil
	}
	s.presetsMu.Lock()
	defer s.presetsMu.Unlock()
	var removed int
	if err := s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) (e error) {
		removed, e = sdb.deleteServicePresets(ctx, s.presetScopeKey(), normalizePresetNodeID(nodeID), cleanKeys)
		return e
	}); err != nil {
		return 0, Err("io_error")
	}
	return removed, nil
}
func SanitizeExtraArgs(raw []string) ([]string, bool) {
	var out []string
	for _, arg := range raw {
		if strings.ContainsRune(arg, 0) {
			return nil, false
		}
		if t := strings.TrimSpace(arg); t != "" {
			out = append(out, t)
		}
	}
	return out, true
}
func HasForbiddenStandaloneExtraArgs(a []string) bool {
	return hasForbiddenExtraArgs(a, true, true, false)
}
func HasForbiddenRemoteExtraArgs(a []string) bool { return hasForbiddenExtraArgs(a, true, true, true) }
func hasForbiddenExtraArgs(args []string, blockHost, blockModel, remoteCLI bool) bool {
	return slices.ContainsFunc(args, func(tok string) bool {
		raw, _, _ := strings.Cut(strings.TrimSpace(tok), "=")
		n := pickStr(strings.HasPrefix(raw, "--"), strings.ReplaceAll(strings.ToLower(raw), "_", "-"), raw)
		return (remoteCLI && raw == "-C") ||
			slices.Contains([]string{"--port", "-p", "-c", "--ctx-size", "--context-length", "--max-model-len", "--max-context"}, n) ||
			(blockModel && slices.Contains([]string{"--model", "-m", "--model-dir"}, n)) ||
			(blockHost && (n == "--host" || n == "-H"))
	})
}
func validateServiceLaunchParams(port int, gpuLayers, threads *int, extraArgs []string) ([]string, *ApiError) {
	cleaned, ok := SanitizeExtraArgs(extraArgs)
	if port < 0 || port > 65535 || (gpuLayers != nil && *gpuLayers < -1) || (threads != nil && *threads <= 0) || !ok {
		return nil, Err("invalid_input")
	}
	return cleaned, validateEngineArgsCredentials(cleaned)
}
func validateStoredSweepRequest(req StandaloneStartRequest) *ApiError {
	if strings.TrimSpace(req.Model) == "" || strings.TrimSpace(req.Engine) == "" || req.ContextSize <= 0 {
		return Err("invalid_input")
	}
	if req.StrataTuning != nil && !req.StrataTuning.IsEmpty() {
		if _, err := tuning.SanitizeStrataTuneOverlay(*req.StrataTuning); err != nil {
			return Err("invalid_input")
		}
	}
	_, err := validateServiceLaunchParams(req.Port, req.GPULayers, req.Threads, req.ExtraArgs)
	return err
}
func validateStandaloneStartRequest(req StandaloneStartRequest) *ApiError {
	if err := validateStoredSweepRequest(req); err != nil {
		return err
	}
	cleaned, _ := SanitizeExtraArgs(req.ExtraArgs)
	return pick(hasForbiddenExtraArgs(cleaned, false, true, false), Err("invalid_input"), (*ApiError)(nil))
}
func isExtraValueToken(tok string) bool {
	return !strings.HasPrefix(tok, "-") || (len(tok) >= 2 && tok[1] >= '0' && tok[1] <= '9')
}
func replaceOrAppendFlag(args, names []string, flag, value string) []string {
	return setFlagArg(args, names, flag, value, true)
}
func setFlagArg(args, names []string, flag, value string, hasValue bool) []string {
	out, emitted := make([]string, 0, len(args)+2), false
	emit := func() {
		if !emitted {
			out, emitted = append(out, pick(hasValue, []string{flag, value}, []string{flag})...), true
		}
	}
	for i := 0; i < len(args); i++ {
		raw, _, hasEq := strings.Cut(args[i], "=")
		if slices.Contains(names, canonicalParamFlag(raw)) {
			emit()
			if hasValue && !hasEq && i+1 < len(args) {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	emit()
	return out
}

var (
	llamaPLEExtraSpec = runParamSpec{key: "--ple", names: []string{"--ple", "--shard"}}
	ninferExtraSpecs  = []runParamSpec{{key: "--kv-dtype", names: []string{"--kv-dtype"}}, {key: "--spec", names: []string{"--spec"}}, {key: "--draft-tokens", names: []string{"--draft-tokens"}}, {key: "--host-cache-mib", names: []string{"--host-cache-mib"}}, {key: "--max-concurrency", names: []string{"--max-concurrency"}}}
)

func MergeExtraFlags(family string, args, extra []string) []string {
	fam, specs := strings.TrimSpace(family), ninferExtraSpecs
	if fam != "ninfer" {
		specs = runParamSpecsForFamily(fam)
		if isLlamaFamily(fam) {
			specs = append(slices.Clone(specs), llamaPLEExtraSpec)
		}
	}
	var pass []string
	for i := 0; i < len(extra); i++ {
		raw, eqVal, hasEq := strings.Cut(extra[i], "=")
		norm, replaced := canonicalParamFlag(raw), false
		for _, sp := range specs {
			if !slices.Contains(sp.names, norm) {
				continue
			}
			switch {
			case sp.flagOnly && !hasEq:
				args, replaced = setFlagArg(args, sp.names, sp.names[0], "", false), true
			case !sp.flagOnly && !hasEq && i+1 < len(extra) && isExtraValueToken(extra[i+1]):
				args, i, replaced = replaceOrAppendFlag(args, sp.names, sp.names[0], extra[i+1]), i+1, true
			case !sp.flagOnly && hasEq:
				args, replaced = replaceOrAppendFlag(args, sp.names, sp.names[0], eqVal), true
			}
			if replaced {
				break
			}
		}
		if !replaced {
			pass = append(pass, extra[i])
		}
	}
	return append(args, pass...)
}
func applyStandaloneArgs(startup Startup, req StandaloneStartRequest) Startup {
	args := slices.Clone(startup.Args)
	if isLlamaFamily(strings.TrimSpace(startup.Family)) {
		if req.GPULayers != nil {
			args = replaceOrAppendFlag(args, []string{"--n-gpu-layers", "-ngl", "--gpu-layers"}, "--n-gpu-layers", strconv.Itoa(*req.GPULayers))
		}
		if req.Threads != nil {
			args = replaceOrAppendFlag(args, []string{"--threads", "-t"}, "--threads", strconv.Itoa(*req.Threads))
		}
	}
	cleaned, ok := SanitizeExtraArgs(req.ExtraArgs)
	if ok && len(cleaned) > 0 {
		args = MergeExtraFlags(startup.Family, args, cleaned)
	}
	startup.Args, startup.EngineName, startup.ModelName, startup.PresetName, startup.RequestedPort = args, req.Engine, req.Model, strings.TrimSpace(req.PresetName), req.Port
	startup.GPULayers, startup.Threads = cloneValPtr(req.GPULayers), cloneValPtr(req.Threads)
	startup.StrataTuning = cloneStrataTuneOverlay(req.StrataTuning)
	if ok {
		startup.ExtraArgs = cleaned
	}
	startup.ServedModel = cmp.Or(defaultServedModelForFamily(startup.Family, startup.ModelPath, startup.Args), startup.ServedModel)
	return startup
}
func portFromEndpoint(endpoint string) int {
	if u, err := url.Parse(strings.TrimSpace(endpoint)); err == nil {
		if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 && p <= 65535 {
			return p
		}
	}
	return 0
}

const serviceProbeTimeout = 15 * time.Second

type ServiceTestResult struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code"`
	LatencyMs  int64  `json:"latency_ms"`
	Reply      string `json:"reply,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (s *Service) TestServiceEndpoint(ctx context.Context, baseURL, model string) ServiceTestResult {
	return TestServiceEndpoint(ctx, baseURL, model)
}
func TestServiceEndpoint(ctx context.Context, baseURL, model string) ServiceTestResult {
	trimmed := supervisor.LoopbackEndpoint(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	switch u, err := url.Parse(trimmed); {
	case trimmed == "":
		return ServiceTestResult{Error: "base URL is required"}
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		return ServiceTestResult{Error: "invalid base URL"}
	}
	body, err := json.Marshal(map[string]any{"model": strings.TrimSpace(model), "messages": []map[string]string{{"role": "user", "content": "Reply OK"}}, "max_tokens": 16, "temperature": 0})
	if err != nil {
		return ServiceTestResult{Error: err.Error()}
	}
	reqCtx, cancel := context.WithTimeout(ctx, serviceProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, trimmed+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return ServiceTestResult{Error: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	resp, err := (&http.Client{Timeout: serviceProbeTimeout}).Do(req)
	lat := time.Since(start).Milliseconds()
	if err != nil {
		return ServiceTestResult{LatencyMs: lat, Error: err.Error()}
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	switch {
	case readErr != nil:
		return ServiceTestResult{StatusCode: resp.StatusCode, LatencyMs: lat, Error: readErr.Error()}
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		msg := strings.TrimSpace(string(raw))
		return ServiceTestResult{StatusCode: resp.StatusCode, LatencyMs: lat, Error: cmp.Or(msg[:min(len(msg), 240)], fmt.Sprintf("HTTP %d", resp.StatusCode))}
	}
	reply := ""
	if parsed, ok := unjson[struct {
		Choices []struct {
			Text    string                                                `json:"text"`
			Message struct{ Content, ReasoningContent, Reasoning string } `json:"message"`
		} `json:"choices"`
	}](raw); ok && len(parsed.Choices) > 0 {
		m := parsed.Choices[0].Message
		if cand := cmp.Or(strings.TrimSpace(m.Content), strings.TrimSpace(parsed.Choices[0].Text), strings.TrimSpace(m.ReasoningContent), strings.TrimSpace(m.Reasoning)); cand != "" {
			r := []rune(cand)
			reply = pickStr(len(r) > 160, string(r[:min(len(r), 160)])+"…", cand)
		}
	}
	return ServiceTestResult{true, resp.StatusCode, lat, reply, ""}
}
func (s *Service) ServeSupported(_ context.Context) bool { return true }
func normalizedPath(p string) string {
	if p == "" {
		return ""
	}
	if eval, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(eval)
	}
	return filepath.Clean(p)
}
func expectedEngineExecutable(eng registryEntry) (string, bool) {
	if eng.installation != "" {
		decl, ok := readInstallationDecl(eng.installation)
		return decl.Executable, ok && decl.Executable != ""
	}
	if runtime.GOOS == "windows" {
		raw, err := os.ReadFile(eng.receipt)
		rec, ok := unjson[struct {
			EngineBinary string `json:"engine_binary"`
		}](raw)
		if eng.receipt == "" || err != nil || !ok || rec.EngineBinary == "" {
			return "", false
		}
		return filepath.Join(filepath.Dir(eng.receipt), rec.EngineBinary), true
	}
	return eng.path, eng.path != ""
}
func portInUseError(port int) *ApiError {
	if port > 0 {
		return &ApiError{Code: "engine_port_in_use", Message: l10n.TRf("core.engine.err.port_in_use_numbered", "port", strconv.Itoa(port)), Details: map[string]any{"port": port}}
	}
	return apiErrTR("engine_port_in_use", "core.engine.err.port_in_use")
}
func rewriteStartupPort(startup Startup, newPort int) (Startup, bool) {
	host, _, err := validateStartup(startup)
	if newPort <= 0 || newPort > 65535 || err != nil {
		return Startup{}, false
	}
	startup.Args, startup.Endpoint = replaceOrAppendFlag(startup.Args, []string{"--port"}, "--port", strconv.Itoa(newPort)), "http://"+net.JoinHostPort(host, strconv.Itoa(newPort))
	_, port, vErr := validateStartup(startup)
	return startup, vErr == nil && port == newPort
}
func (s *Service) releaseReservedPort(port int) {
	if port > 0 && withMu(&s.mu, func() bool { owned := s.reservedPorts[port]; delete(s.reservedPorts, port); return owned }) {
		releaseProcessPort(port)
	}
}
func (s *Service) reserveStandalonePort(bindHost string, requestedPort int) (int, *ApiError) {
	tryClaim := func(p int, checkBind bool) bool {
		if !claimProcessPort(p) {
			return false
		}
		if ok := withMu(&s.mu, func() bool {
			if s.occupiedPortsLocked()[p] || (checkBind && checkBindPortAvailable(bindHost, p) != nil) {
				return false
			}
			mapPut(&s.reservedPorts, p, true)
			return true
		}); ok {
			return true
		}
		releaseProcessPort(p)
		return false
	}
	if requestedPort > 0 {
		if requestedPort > 65535 || !tryClaim(requestedPort, true) {
			return 0, portInUseError(requestedPort)
		}
		return requestedPort, nil
	}
	exclude := map[int]bool{}
	for range 16 {
		s.withLock(func() { maps.Copy(exclude, s.occupiedPortsLocked()) })
		addProcessReservedPorts(exclude)
		port, err := ChooseFreePortExcluding(bindHost, DefaultBenchmarkPort, exclude)
		if err != nil {
			return 0, portInUseError(0)
		}
		if tryClaim(port, false) {
			return port, nil
		}
		exclude[port] = true
	}
	return 0, portInUseError(0)
}

const (
	ExclusivityExclusive, ExclusivityExternal, ExclusivityUnknown = "exclusive", "external", "unknown"
	maxExclusivityDetailConns                                     = 32
)

type ExternalConnDetail struct {
	PID      int    `json:"pid,omitempty"`
	Command  string `json:"command,omitempty"`
	Address  string `json:"address,omitempty"`
	Excluded bool   `json:"excluded,omitempty"`
}
type ExternalConnProbe struct {
	Status      string               `json:"status"`
	DetectedAt  string               `json:"detected_at,omitempty"`
	Clients     []string             `json:"clients,omitempty"`
	Count       int                  `json:"count,omitempty"`
	Port        int                  `json:"port,omitempty"`
	SelfPID     int                  `json:"self_pid,omitempty"`
	ExcludePIDs []int                `json:"exclude_pids,omitempty"`
	Connections []ExternalConnDetail `json:"connections,omitempty"`
}

func InitialExclusivityEvidenceFromProbe(r ExternalConnProbe) *ExclusivityEvidence {
	if r.Status != ExclusivityExternal {
		return nil
	}
	return &ExclusivityEvidence{cmp.Or(r.DetectedAt, now()), "initial", r.Port, r.SelfPID, slices.Clone(r.ExcludePIDs), slices.Clone(r.Clients), slices.Clone(r.Connections)}
}

var (
	probePortFunc = func(ctx context.Context, port int, excludePIDs []int) ExternalConnProbe {
		if ctx == nil || ctx.Err() == nil {
			if p, resolved, hasExt := probeServerPortNative(port, excludePIDs); resolved || hasExt {
				return p
			}
		}
		return ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	}
	descendantPIDsFunc              = descendantPIDsOf
	listProcessTreeTCPSocketsFunc   = platforms.ListProcessTreeTCPSockets
	findLoopbackTCPClientOwnersFunc = platforms.FindLoopbackTCPClientOwners
	closeInterferenceProcesses      = platforms.CloseInterferenceProcesses
)

func ProbePortExternalConnections(ctx context.Context, port int, excludePIDs []int) ExternalConnProbe {
	if port <= 0 || port > 65535 {
		return ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	}
	return probePortFunc(ctx, port, excludePIDs)
}
func formatNativeTCPPair(lIP netip.Addr, lPort int, rIP netip.Addr, rPort int) string {
	h := func(ip netip.Addr) string { return pickStr(ip.IsValid(), ip.Unmap().String(), "") }
	return net.JoinHostPort(h(lIP), strconv.Itoa(lPort)) + "->" + net.JoinHostPort(h(rIP), strconv.Itoa(rPort))
}
func probeServerPortNative(port int, excludePIDs []int) (ExternalConnProbe, bool, bool) {
	type connKey struct {
		is6  bool
		port int
	}
	serverPIDs := proctree.UniquePositivePIDs(excludePIDs)
	if port <= 0 || port > 65535 || len(serverPIDs) == 0 {
		return ExternalConnProbe{}, false, false
	}
	socks, err := listProcessTreeTCPSocketsFunc(serverPIDs)
	if err != nil {
		return ExternalConnProbe{}, false, false
	}
	sawListen, established := false, []platforms.TCPSocket(nil)
	for _, s := range socks {
		if s.LocalPort == port {
			if s.State == platforms.TCPSocketListen {
				sawListen = true
			} else if s.State == platforms.TCPSocketEstablished && s.RemotePort > 0 && s.RemoteIP.IsValid() {
				established = append(established, s)
			}
		}
	}
	if len(established) == 0 {
		return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}, sawListen, false
	}
	selfPID, exclude, ownPorts := os.Getpid(), map[int]bool{os.Getpid(): true}, map[connKey]bool{}
	for _, pid := range serverPIDs {
		exclude[pid] = true
	}
	collectOwn := func(pids []int) error {
		if len(pids) == 0 {
			return nil
		}
		ss, err := listProcessTreeTCPSocketsFunc(pids)
		for _, s := range ss {
			if s.State == platforms.TCPSocketEstablished && s.RemotePort == port && platforms.IsLoopbackAddr(s.RemoteIP) {
				ownPorts[connKey{s.RemoteIP.Unmap().Is6(), s.LocalPort}] = true
			}
		}
		return err
	}
	classify := func() (lan, lb []platforms.TCPSocket) {
		for _, c := range established {
			if !platforms.IsLoopbackAddr(c.RemoteIP) {
				if !c.RemoteIP.Unmap().IsUnspecified() {
					lan = append(lan, c)
				}
			} else if !ownPorts[connKey{c.RemoteIP.Unmap().Is6(), c.RemotePort}] {
				lb = append(lb, c)
			}
		}
		return lan, lb
	}
	if collectOwn(proctree.UniquePositivePIDs(append([]int{selfPID}, serverPIDs...))) != nil {
		return ExternalConnProbe{}, false, false
	}
	lanConns, unmatchedLB := classify()
	if len(unmatchedLB) > 0 && descendantPIDsFunc != nil {
		var added []int
		for _, pid := range descendantPIDsFunc(selfPID) {
			if pid > 0 && !exclude[pid] {
				exclude[pid], added = true, append(added, pid)
			}
		}
		if len(added) > 0 && collectOwn(added) == nil {
			lanConns, unmatchedLB = classify()
		}
	}
	if len(lanConns) == 0 && len(unmatchedLB) == 0 {
		return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}, true, false
	}
	var owners []platforms.LoopbackClientOwner
	allAttr := len(unmatchedLB) == 0
	if len(unmatchedLB) > 0 {
		want := make(map[int]bool, len(unmatchedLB))
		for _, c := range unmatchedLB {
			want[c.RemotePort] = true
		}
		owners, allAttr = findLoopbackTCPClientOwnersFunc(port, want, exclude)
	}
	byPID, remoteHosts, details := map[int]string{}, map[string]bool{}, []ExternalConnDetail(nil)
	addDetail := func(d ExternalConnDetail) {
		if len(details) < maxExclusivityDetailConns {
			details = append(details, d)
		}
	}
	for _, o := range owners {
		if o.PID > 0 && byPID[o.PID] == "" {
			byPID[o.PID] = o.Command
		}
		addDetail(ExternalConnDetail{PID: o.PID, Command: o.Command, Address: formatNativeTCPPair(o.LocalIP, o.LocalPort, o.RemoteIP, o.RemotePort)})
	}
	for _, c := range lanConns {
		remoteHosts[c.RemoteIP.Unmap().String()] = true
		addDetail(ExternalConnDetail{PID: c.PID, Address: formatNativeTCPPair(c.LocalIP, c.LocalPort, c.RemoteIP, c.RemotePort), Excluded: true})
	}
	var clients []string
	for _, pid := range slices.Sorted(maps.Keys(byPID)) {
		n := strings.TrimSpace(byPID[pid])
		clients = append(clients, pickStr(n == "", fmt.Sprintf("PID %d", pid), fmt.Sprintf("%s (PID %d)", n, pid)))
	}
	for _, host := range slices.Sorted(maps.Keys(remoteHosts)) {
		clients = append(clients, fmt.Sprintf("LAN (%s)", host))
	}
	if len(clients) == 0 {
		for _, c := range unmatchedLB {
			addDetail(ExternalConnDetail{PID: c.PID, Address: formatNativeTCPPair(c.LocalIP, c.LocalPort, c.RemoteIP, c.RemotePort)})
			clients = append(clients, net.JoinHostPort(c.RemoteIP.Unmap().String(), strconv.Itoa(c.RemotePort)))
		}
	}
	excPIDs := slices.DeleteFunc(slices.Sorted(maps.Keys(exclude)), func(pid int) bool { return pid <= 0 || !exclude[pid] })
	return ExternalConnProbe{ExclusivityExternal, now(), clients, len(clients), port, selfPID, excPIDs, details}, allAttr, !allAttr
}
func (s *Service) ProbeServiceConnections(ctx context.Context, serviceID string) ExternalConnProbe {
	var port int
	var exclude []int
	s.withLock(func() {
		if e := s.findManagedEntryLocked(strings.TrimSpace(serviceID)); e != nil {
			port, exclude = cmp.Or(e.state.Port, portFromEndpoint(e.state.Endpoint)), entryProcessPIDsLocked(e)
		}
	})
	if port <= 0 {
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	return ProbePortExternalConnections(ctx, port, exclude)
}
func (s *Service) managedPIDsOnPort(port int) []int {
	if port <= 0 {
		return nil
	}
	return withMu(&s.mu, func() []int {
		var pids []int
		for _, e := range s.services {
			if entryEffectivePort(e) == port {
				pids = append(pids, entryProcessPIDsLocked(e)...)
			}
		}
		return pids
	})
}
func (s *Service) ProbeEndpointConnections(ctx context.Context, endpoint string, extra ...int) ExternalConnProbe {
	if port := portFromEndpoint(endpoint); port > 0 {
		return ProbePortExternalConnections(ctx, port, append(s.managedPIDsOnPort(port), proctree.UniquePositivePIDs(extra)...))
	}
	return ExternalConnProbe{Status: ExclusivityUnknown}
}
func (s *Service) CloseInterferenceProcess(ctx context.Context, req platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *ApiError) {
	ctx = cmp.Or[context.Context](ctx, s.ctx)
	if len(req.Targets) == 0 {
		return platforms.ProcessCloseResult{Status: "blocked"}, Err("invalid_request")
	}
	type closeTgt struct {
		serviceID  string
		primary    bool
		startTicks int64
	}
	byPID := map[int]closeTgt{}
	s.withLock(func() {
		record := func(id string, st EngineState, checkFind bool) {
			if st.Pid <= 0 {
				return
			}
			if svcID := strings.TrimSpace(st.ServiceID); svcID != "" && (id != primaryEngineServiceKey || (checkFind && s.findManagedEntryLocked(svcID) != nil)) {
				byPID[int(st.Pid)] = closeTgt{serviceID: svcID, startTicks: st.StartTicks}
			} else if id == primaryEngineServiceKey {
				byPID[int(st.Pid)] = closeTgt{primary: true, startTicks: st.StartTicks}
			}
		}
		for id, e := range s.services {
			if e != nil && isActiveServiceState(e.state.State) {
				record(id, e.state, true)
			}
		}
		for id, o := range s.orphanedServices {
			if o != nil {
				record(id, o.state, false)
			}
		}
	})
	var managedStopped []int
	var extTargets []platforms.ProcessCloseTarget
	stoppedIDs, stoppedPrimary := map[string]bool{}, false
	for _, tgt := range req.Targets {
		m, ok := byPID[tgt.PID]
		if !ok || (m.startTicks > 0 && m.startTicks != tgt.StartTicks) {
			extTargets = append(extTargets, tgt)
			continue
		}
		var err *ApiError
		if m.primary && !stoppedPrimary {
			stoppedPrimary, err = true, s.StopPrimaryEngineAndWait(ctx)
		} else if !m.primary && !stoppedIDs[m.serviceID] {
			stoppedIDs[m.serviceID], err = true, s.StopManagedServiceAndWait(ctx, m.serviceID)
		}
		if err != nil {
			return platforms.ProcessCloseResult{Status: "blocked"}, err
		}
		managedStopped = append(managedStopped, tgt.PID)
	}
	res := platforms.ProcessCloseResult{Status: "closed", ClosedPIDs: managedStopped}
	if len(extTargets) > 0 {
		extRes, err := closeInterferenceProcesses(ctx, platforms.ProcessCloseRequest{Name: strings.TrimSpace(req.Name), Targets: extTargets})
		if err != nil {
			return platforms.ProcessCloseResult{Status: "blocked"}, Err("invalid_request")
		}
		res = extRes
		if len(managedStopped) > 0 {
			res.ClosedPIDs = append(res.ClosedPIDs, managedStopped...)
			if res.Status == "already_exited" && len(res.SkippedReasons) == 0 {
				res.Status = "closed"
			}
		}
	}
	sort.Ints(res.ClosedPIDs)
	_ = s.RefreshDevice()
	return res, nil
}

const (
	LocalGatewayDefaultPort, localGatewayMaxPort, LocalGatewayCurrentModel, localGatewayMaxBodyBytes = 11435, 11445, "current", 32 << 20
	localGatewayReadHeaderTimeout, localGatewayIdleTimeout, localGatewayDialTimeout                  = 10 * time.Second, 60 * time.Second, 2 * time.Second
)

type LocalGatewayOptions struct{ ListenAddr string }
type GatewayRoute struct {
	ModelID       string `json:"model_id"`
	TargetKey     string `json:"target_key"`
	Scope         string `json:"scope"`
	ServiceID     string `json:"service_id"`
	NodeID        string `json:"node_id,omitempty"`
	NodeName      string `json:"node_name,omitempty"`
	DisplayName   string `json:"display_name"`
	EngineName    string `json:"engine_name,omitempty"`
	BaseURL       string `json:"base_url"`
	UpstreamModel string `json:"upstream_model"`
	ContextWindow int64  `json:"context_window,omitempty"`
	AgentReady    *bool  `json:"agent_ready,omitempty"`
	AgentReason   string `json:"agent_reason,omitempty"`
	StartedAt     string `json:"started_at,omitempty"`
	IsCurrent     bool   `json:"is_current"`
}
type GatewayStatus struct {
	Running       bool           `json:"running"`
	Port          int            `json:"port"`
	BaseURL       string         `json:"base_url"`
	CurrentModel  string         `json:"current_model"`
	CurrentTarget *GatewayRoute  `json:"current_target,omitempty"`
	Routes        []GatewayRoute `json:"routes"`
	Error         string         `json:"error,omitempty"`
}
type LocalGateway struct {
	service         *Service
	httpServer      *http.Server
	transport       *http.Transport
	responsesBridge *proxy.ResponsesGatewayBridge
	listener        net.Listener
	port            int
	baseURL         string
	running         atomic.Bool
	closeOnce       sync.Once
}

func GatewayTargetKeyLocal(id string, port int) string {
	return pickStr(strings.TrimSpace(id) != "", "local:"+strings.TrimSpace(id), fmt.Sprintf("local:port-%d", port))
}
func GatewayTargetKeyTunnel(nID, sID string) string {
	return fmt.Sprintf("tunnel:%s:%s", strings.TrimSpace(nID), strings.TrimSpace(sID))
}
func normalizeGatewayURL(raw string, requireLoopback, allowWildcard bool) (string, bool) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if requireLoopback {
		if !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", false
		}
		if allowWildcard && (host == "0.0.0.0" || host == "::") {
			host = "127.0.0.1"
		}
		if port, pErr := strconv.Atoi(u.Port()); !isAllowedBindHost(host, false) || pErr != nil || port < 1 || port > 65535 {
			return "", false
		}
	}
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(p, "/v1") {
		p += "/v1"
	}
	u.Scheme, u.Host, u.Path, u.RawPath = strings.ToLower(u.Scheme), pickStr(u.Port() != "", net.JoinHostPort(host, u.Port()), host), p, ""
	return u.String(), true
}
func normalizeGatewayBaseURL(raw string) string {
	s, _ := normalizeGatewayURL(raw, false, false)
	return s
}
func defaultGatewayBaseURL(raw string) string {
	return cmp.Or(normalizeGatewayBaseURL(raw), fmt.Sprintf("http://127.0.0.1:%d/v1", LocalGatewayDefaultPort))
}
func assignGatewayModelIDs(routes []GatewayRoute) {
	bases, counts, used := make([]string, len(routes)), make(map[string]int, len(routes)), map[string]bool{LocalGatewayCurrentModel: true}
	for i, r := range routes {
		b := strings.TrimSpace(r.UpstreamModel)
		if strings.EqualFold(b, LocalGatewayCurrentModel) {
			b = "model-current"
		}
		bases[i] = b
		counts[strings.ToLower(b)]++
	}
	for i, b := range bases {
		if k := strings.ToLower(b); counts[k] == 1 && !used[k] {
			routes[i].ModelID, used[k] = b, true
		}
	}
	for i, b := range bases {
		if routes[i].ModelID != "" {
			continue
		}
		cand := b
		if routes[i].Scope == "remote" && routes[i].NodeName != "" {
			cand = fmt.Sprintf("%s (%s)", b, routes[i].NodeName)
		} else if routes[i].EngineName != "" {
			cand = fmt.Sprintf("%s (%s)", b, routes[i].EngineName)
		}
		id := cand
		for n := 2; used[strings.ToLower(id)]; n++ {
			id = fmt.Sprintf("%s #%d", cand, n)
		}
		routes[i].ModelID, used[strings.ToLower(id)] = id, true
	}
}
func (s *Service) GatewayRoutes() []GatewayRoute {
	if s == nil {
		return []GatewayRoute{}
	}
	routes, seen := []GatewayRoute{}, map[string]bool{}
	for _, st := range s.ManagedServices() {
		if st.State != "running" {
			continue
		}
		rawURL := strings.TrimSpace(st.Endpoint)
		if rawURL == "" && st.Port >= 1 && st.Port <= 65535 {
			rawURL = fmt.Sprintf("http://127.0.0.1:%d", st.Port)
		}
		baseURL, ok := normalizeGatewayURL(rawURL, true, true)
		up, key := cmp.Or(strings.TrimSpace(st.ServedModel), strings.TrimSpace(st.ModelName), strings.TrimSpace(st.Model)), GatewayTargetKeyLocal(st.ServiceID, cmp.Or(st.Port, portFromEndpoint(baseURL)))
		if ok && up != "" && !seen[key] {
			seen[key] = true
			ar := AssessServiceAgentReadiness(st)
			routes = append(routes, GatewayRoute{TargetKey: key, Scope: "local", ServiceID: strings.TrimSpace(st.ServiceID), DisplayName: cmp.Or(strings.TrimSpace(st.ModelName), up), EngineName: strings.TrimSpace(st.EngineName), BaseURL: baseURL, UpstreamModel: up, ContextWindow: st.ContextSize, AgentReady: ptr(ar.Ready), AgentReason: ar.Reason, StartedAt: strings.TrimSpace(st.StartedAt)})
		}
	}
	if tunnels := s.Tunnels(); len(tunnels) > 0 && s.nodes != nil {
		nodesByID := map[string]NodeSnapshot{}
		for _, n := range s.Nodes() {
			if n.Online && !n.Record.Revoked {
				nodesByID[n.Record.NodeID] = n
			}
		}
		var remoteRoutes []GatewayRoute
		for _, t := range tunnels {
			baseURL, ok := normalizeGatewayURL(t.LocalURL, true, false)
			snap, online := nodesByID[t.NodeID]
			if !ok || !online {
				continue
			}
			idx := slices.IndexFunc(snap.Services, func(svc EngineState) bool { return svc.ServiceID == t.ServiceID && svc.State == "running" })
			if idx < 0 {
				continue
			}
			svc := snap.Services[idx]
			up, key := cmp.Or(strings.TrimSpace(svc.ServedModel), strings.TrimSpace(svc.ModelName), strings.TrimSpace(svc.Model)), GatewayTargetKeyTunnel(t.NodeID, t.ServiceID)
			if up == "" || seen[key] {
				continue
			}
			seen[key] = true
			startedAt := strings.TrimSpace(svc.StartedAt)
			if startedAt == "" && !t.CreatedAt.IsZero() {
				startedAt = t.CreatedAt.UTC().Format(time.RFC3339)
			}
			ar := AssessServiceAgentReadiness(svc)
			remoteRoutes = append(remoteRoutes, GatewayRoute{
				TargetKey: key, Scope: "remote", ServiceID: t.ServiceID, NodeID: t.NodeID,
				NodeName:    cmp.Or(strings.TrimSpace(snap.Record.DisplayName), strings.TrimSpace(t.NodeName), strings.TrimSpace(snap.Record.Hostname), t.NodeID),
				DisplayName: cmp.Or(strings.TrimSpace(svc.ModelName), strings.TrimSpace(t.ModelName), up),
				EngineName:  cmp.Or(strings.TrimSpace(svc.EngineName), strings.TrimSpace(t.EngineName)),
				BaseURL:     baseURL, UpstreamModel: up, ContextWindow: svc.ContextSize, AgentReady: ptr(ar.Ready), AgentReason: ar.Reason, StartedAt: startedAt,
			})
		}
		sort.SliceStable(remoteRoutes, func(i, j int) bool {
			return cmp.Or(cmp.Compare(remoteRoutes[i].NodeID, remoteRoutes[j].NodeID), cmp.Compare(remoteRoutes[i].ServiceID, remoteRoutes[j].ServiceID), cmp.Compare(remoteRoutes[i].TargetKey, remoteRoutes[j].TargetKey)) < 0
		})
		routes = append(routes, remoteRoutes...)
	}
	if len(routes) == 0 {
		return []GatewayRoute{}
	}
	assignGatewayModelIDs(routes)
	preferred := withMu(&s.mu, func() string { return s.preferredCurrentTarget })
	cur := slices.IndexFunc(routes, func(r GatewayRoute) bool { return preferred != "" && r.TargetKey == preferred })
	if cur < 0 {
		for i, a := range routes {
			if a.Scope == "local" && (cur < 0 || compareRFC3339(a.StartedAt, routes[cur].StartedAt) > 0 || (compareRFC3339(a.StartedAt, routes[cur].StartedAt) == 0 && cmp.Or(cmp.Compare(a.ServiceID, routes[cur].ServiceID), cmp.Compare(a.TargetKey, routes[cur].TargetKey)) < 0)) {
				cur = i
			}
		}
	}
	routes[max(cur, 0)].IsCurrent = true
	return routes
}
func (s *Service) SetCurrentGatewayTarget(targetKey string) bool {
	if s == nil {
		return false
	}
	t := strings.TrimSpace(targetKey)
	if t != "" && !slices.ContainsFunc(s.GatewayRoutes(), func(r GatewayRoute) bool { return r.TargetKey == t }) {
		return false
	}
	s.withLock(func() { s.preferredCurrentTarget = t })
	s.publishGatewayState()
	return true
}
func (s *Service) ResolveGatewayRoute(requestedModel string) (GatewayRoute, bool) {
	if m := strings.TrimSpace(requestedModel); s != nil && m != "" {
		for _, r := range s.GatewayRoutes() {
			if (m == LocalGatewayCurrentModel && r.IsCurrent) || (m != LocalGatewayCurrentModel && r.ModelID == m) {
				return r, true
			}
		}
	}
	return GatewayRoute{}, false
}
func (s *Service) GatewayStatus() GatewayStatus {
	st := GatewayStatus{Port: LocalGatewayDefaultPort, BaseURL: fmt.Sprintf("http://127.0.0.1:%d/v1", LocalGatewayDefaultPort), CurrentModel: LocalGatewayCurrentModel, Routes: []GatewayRoute{}}
	if s == nil {
		return st
	}
	st.Routes = s.GatewayRoutes()
	if i := slices.IndexFunc(st.Routes, func(r GatewayRoute) bool { return r.IsCurrent }); i >= 0 {
		st.CurrentTarget = ptr(st.Routes[i])
	}
	var gw *LocalGateway
	var gwErr string
	s.withLock(func() { gw, gwErr = s.localGateway, s.localGatewayErr })
	if gw != nil && gw.Running() {
		st.Running, st.Port, st.BaseURL, st.Error = true, gw.Port(), gw.BaseURL(), ""
	} else if gwErr != "" {
		st.Running, st.Port, st.BaseURL, st.Error = false, 0, "", gwErr
	}
	return st
}
func (s *Service) RecordLocalGatewayError(err error) {
	if s == nil {
		return
	}
	msg := ""
	if err != nil {
		msg = strings.TrimSpace(err.Error())
	}
	s.withLock(func() { s.localGatewayErr = msg })
	s.publishGatewayState()
}
func (s *Service) setLocalGateway(next, match *LocalGateway) {
	if s == nil {
		return
	}
	s.withLock(func() {
		if next != nil {
			s.localGateway, s.localGatewayErr = next, ""
		} else if s.localGateway == match {
			s.localGateway = nil
		}
	})
	s.publishGatewayState()
}
func (s *Service) publishGatewayState() {
	if s != nil {
		s.pub("gateway.state", s.GatewayStatus())
	}
}
func listenLocalGateway(listenAddr string) (net.Listener, error) {
	if t := strings.TrimSpace(listenAddr); t != "" {
		if host, _, err := net.SplitHostPort(t); err != nil || !isAllowedBindHost(host, false) {
			return nil, fmt.Errorf("local gateway listen address must be loopback: %q", listenAddr)
		}
		return net.Listen("tcp", t)
	}
	var lastErr error
	for port := LocalGatewayDefaultPort; port <= localGatewayMaxPort; port++ {
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			return ln, nil
		} else if lastErr = err; !errors.Is(err, syscall.EADDRINUSE) && !containsAnySub(strings.ToLower(err.Error()), "address already in use", "only one usage of each socket address") {
			return nil, fmt.Errorf("listen local gateway 127.0.0.1:%d: %w", port, err)
		}
	}
	return nil, fmt.Errorf("listen local gateway: ports %d-%d unavailable: %w", LocalGatewayDefaultPort, localGatewayMaxPort, lastErr)
}
func StartLocalGateway(svc *Service, opts LocalGatewayOptions) (*LocalGateway, error) {
	if svc == nil {
		return nil, errors.New("core service is required")
	}
	ln, err := listenLocalGateway(opts.ListenAddr)
	if err != nil {
		return nil, err
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.IP == nil || !tcpAddr.IP.IsLoopback() {
		_ = ln.Close()
		return nil, errors.New("local gateway listener did not bind a loopback TCP address")
	}
	transport := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: localGatewayDialTimeout, KeepAlive: 30 * time.Second}).DialContext, MaxIdleConns: 16, IdleConnTimeout: localGatewayIdleTimeout}
	gw := &LocalGateway{
		service: svc, listener: ln, port: tcpAddr.Port,
		baseURL:         fmt.Sprintf("http://%s/v1", net.JoinHostPort(pickStr(tcpAddr.IP.To4() == nil, "::1", "127.0.0.1"), strconv.Itoa(tcpAddr.Port))),
		transport:       transport,
		responsesBridge: proxy.NewResponsesGatewayBridge(transport),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if requireGatewayMethod(w, r, http.MethodGet) {
			st := gw.service.GatewayStatus()
			writeGatewayJSON(w, http.StatusOK, map[string]any{"status": "ok", "running": true, "port": gw.port, "base_url": gw.baseURL, "current_model": LocalGatewayCurrentModel, "current_ready": st.CurrentTarget != nil, "current_target": st.CurrentTarget, "route_count": len(st.Routes)})
		}
	})
	mux.HandleFunc("/v1/models", gw.handleModels)
	mux.HandleFunc("/models", gw.handleModels)
	mux.HandleFunc("/v1/responses", gw.handleResponses)
	for _, ep := range []string{"/chat/completions", "/completions", "/embeddings"} {
		mux.HandleFunc("/v1"+ep, gw.handleProxy(ep))
	}
	gw.httpServer = &http.Server{Handler: gw.guardLoopback(mux), ReadHeaderTimeout: localGatewayReadHeaderTimeout, IdleTimeout: localGatewayIdleTimeout}
	gw.running.Store(true)
	svc.setLocalGateway(gw, nil)
	listenAddr := ln.Addr().String()
	go func() {
		if err := gw.httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.Component("studio.gateway").Error("http_server_failed", "addr", listenAddr, "error", err)
		}
	}()
	return gw, nil
}
func (g *LocalGateway) Port() int {
	if g == nil {
		return 0
	}
	return g.port
}
func (g *LocalGateway) BaseURL() string {
	if g == nil {
		return ""
	}
	return g.baseURL
}
func (g *LocalGateway) Running() bool { return g != nil && g.running.Load() }
func (g *LocalGateway) Close(ctx context.Context) error {
	if g == nil {
		return nil
	}
	var closeErr error
	g.closeOnce.Do(func() {
		g.running.Store(false)
		g.service.setLocalGateway(nil, g)
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
		}
		if err := g.httpServer.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = g.httpServer.Close()
			closeErr = err
		}
		if g.transport != nil {
			g.transport.CloseIdleConnections()
		}
	})
	return closeErr
}
func (g *LocalGateway) guardLoopback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, portStr, err := net.SplitHostPort(strings.TrimSpace(r.Host))
		if port, pErr := strconv.Atoi(portStr); err != nil || pErr != nil || port != g.port || !isAllowedBindHost(host, false) {
			writeGatewayError(w, http.StatusForbidden, "invalid_request_error", "forbidden_host", "forbidden host")
			return
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			u, uErr := url.Parse(origin)
			var p int
			var pErr error
			if uErr == nil && u.Port() != "" {
				p, pErr = strconv.Atoi(u.Port())
			}
			if uErr != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || !isAllowedBindHost(u.Hostname(), false) || (u.Port() != "" && (pErr != nil || p < 1 || p > 65535)) {
				writeGatewayError(w, http.StatusForbidden, "invalid_request_error", "origin_not_allowed", "origin not allowed")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
func writeGatewayJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
func writeGatewayError(w http.ResponseWriter, status int, errType, code, msg string) {
	writeGatewayJSON(w, status, map[string]any{"error": map[string]any{"message": msg, "type": errType, "code": code}})
}
func requireGatewayMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeGatewayError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "method not allowed")
	return false
}
func (g *LocalGateway) handleModels(w http.ResponseWriter, r *http.Request) {
	if !requireGatewayMethod(w, r, http.MethodGet) {
		return
	}
	writeGatewayJSON(w, http.StatusOK, map[string]any{"object": "list", "data": buildGatewayModelsPayload(g.service.GatewayRoutes())})
}
func (g *LocalGateway) shouldStripHeader(canonicalKey string) bool {
	switch canonicalKey {
	case "Authorization", "X-Api-Key", "Origin":
		return true
	}
	lower := strings.ToLower(canonicalKey)
	for _, prefix := range clientconnect.AllStripHeaderPrefixes() {
		if prefix != "" && strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}
func (g *LocalGateway) prepareGatewayRoute(w http.ResponseWriter, r *http.Request) ([]byte, map[string]json.RawMessage, GatewayRoute, string, bool) {
	if !requireGatewayMethod(w, r, http.MethodPost) {
		return nil, nil, GatewayRoute{}, "", false
	}
	r.Body = http.MaxBytesReader(w, r.Body, localGatewayMaxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if maxErr := (*http.MaxBytesError)(nil); errors.As(err, &maxErr) {
			writeGatewayError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request_too_large", "request body exceeds 32 MiB limit")
		} else {
			writeGatewayError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request_body", "failed to read request body")
		}
		return nil, nil, GatewayRoute{}, "", false
	}
	payload, ok := unjson[map[string]json.RawMessage](body)
	if !ok || payload == nil {
		writeGatewayError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body must be a JSON object")
		return nil, nil, GatewayRoute{}, "", false
	}
	reqModel, mOK := unjson[string](payload["model"])
	if !mOK || strings.TrimSpace(reqModel) == "" {
		writeGatewayError(w, http.StatusBadRequest, "invalid_request_error", "missing_model", "request must include a non-empty model string")
		return nil, nil, GatewayRoute{}, "", false
	}
	route, ok := g.service.ResolveGatewayRoute(reqModel)
	if !ok {
		msg := pickStr(strings.TrimSpace(reqModel) == LocalGatewayCurrentModel,
			"No model service is currently running in InferYard Studio. Start a model in InferYard Studio and retry.",
			fmt.Sprintf("Model %q is not running in InferYard Studio. Start it in InferYard Studio or request %q.", strings.TrimSpace(reqModel), LocalGatewayCurrentModel))
		writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "model_not_running", msg)
		return nil, nil, GatewayRoute{}, "", false
	}
	upBase, ok := normalizeGatewayURL(route.BaseURL, true, false)
	if !ok {
		writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "invalid_upstream", "upstream service endpoint must be loopback HTTP")
		return nil, nil, GatewayRoute{}, "", false
	}
	return body, payload, route, upBase, true
}
func (g *LocalGateway) handleResponses(w http.ResponseWriter, r *http.Request) {
	body, _, route, upBase, ok := g.prepareGatewayRoute(w, r)
	if !ok {
		return
	}
	g.responsesBridge.ServeHTTP(w, r, upBase, route.UpstreamModel, body, g.shouldStripHeader)
}
func (g *LocalGateway) handleProxy(upstreamSuffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, payload, route, upBase, ok := g.prepareGatewayRoute(w, r)
		if !ok {
			return
		}
		upURL, uErr := url.Parse(upBase + upstreamSuffix)
		if uErr != nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "invalid_upstream", "upstream service endpoint must be loopback HTTP")
			return
		}
		encModel, err1 := json.Marshal(route.UpstreamModel)
		payload["model"] = encModel
		fwdBody, err2 := json.Marshal(payload)
		if err1 != nil || err2 != nil {
			writeGatewayError(w, http.StatusInternalServerError, "server_error", "internal_error", "failed to encode forwarded request")
			return
		}
		(&httputil.ReverseProxy{
			Transport: g.transport, FlushInterval: -1,
			Director: func(req *http.Request) {
				req.URL, req.Host, req.Body, req.ContentLength = upURL, upURL.Host, io.NopCloser(bytes.NewReader(fwdBody)), int64(len(fwdBody))
				for k := range req.Header {
					if g.shouldStripHeader(http.CanonicalHeaderKey(k)) {
						req.Header.Del(k)
					}
				}
				req.Header.Set("Content-Type", "application/json")
			},
			ModifyResponse: func(resp *http.Response) error {
				return pick[error](resp.StatusCode >= 300 && resp.StatusCode < 400, errors.New("upstream redirects are not allowed"), nil)
			},
			ErrorHandler: func(rw http.ResponseWriter, req *http.Request, _ error) {
				if req.Context().Err() == nil {
					writeGatewayError(rw, http.StatusServiceUnavailable, "server_error", "service_unreachable", "upstream model service is unreachable")
				}
			},
		}).ServeHTTP(w, r)
	}
}
