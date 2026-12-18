package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"inferyard/internal/engines"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultAdoptPollInterval = time.Second
	exitNoticeLogTailLines   = 12
	ExitHintOOM              = "oom"
	ExitHintPortInUse        = "port_in_use"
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

func (s *Service) adoptPollPeriod() time.Duration {
	return cmp.Or(s.adoptPollInterval, defaultAdoptPollInterval)
}

func ownerUsesMLXVLMServer(owner engineOwner) bool {
	if strings.TrimSpace(owner.Family) != "mlx-lm" {
		return false
	}
	if served := strings.TrimSpace(owner.ServedModel); served != "" && served != "default_model" &&
		owner.Model != "" && normalizedPath(served) == normalizedPath(owner.Model) {
		return true
	}
	return owner.Model != "" && engines.ResolveMLXStandaloneServer(owner.Model, owner.Executable).Module == "mlx_vlm.server"
}

func resolveAdoptedServiceID(owner engineOwner) string {
	if owner.ServiceID != "" {
		return owner.ServiceID
	}
	modelKey, engineKey := cmp.Or(owner.ModelName, owner.Model), cmp.Or(owner.Engine, owner.Family)
	if modelKey != "" && engineKey != "" {
		return ServiceIDFor(modelKey, engineKey)
	}
	return sanitizeSlugPart(owner.Candidate, 48)
}

func resolveAdoptedLogPath(workspace, logFile string) string {
	if logFile != "" && !filepath.IsAbs(logFile) {
		return filepath.Join(workspace, "logs", logFile)
	}
	return logFile
}

func (s *Service) prepareAdoptedStandaloneService(workspace string, ref engineOwnerRef, owner engineOwner, migrateToServiceRow bool) *engineEntry {
	serviceID := resolveAdoptedServiceID(owner)
	owner.ServiceID = serviceID
	activeRef := ref
	if migrateToServiceRow && workspace != "" && serviceID != "" {
		nextRef := serviceOwnerRef(workspace, serviceID)
		if s.writeEngineOwnerRef(nextRef, owner) == nil {
			if ref.isPrimary {
				_ = s.removeEngineOwnerRef(engineOwnerRef{workspace: workspace, serviceID: ref.serviceID, isPrimary: true}, owner)
			}
			if ref.legacyPath != "" {
				removeLegacyOwnerAndLock(ref.legacyPath)
			}
			activeRef = nextRef
		}
	}
	port := cmp.Or(owner.Port, portFromEndpoint(owner.Endpoint))
	logPath := resolveAdoptedLogPath(workspace, owner.LogFile)
	var probeRes engineHealthProbeResult
	if owner.Endpoint != "" {
		probeRes = probeEngineHealthContext(context.Background(), &http.Client{Timeout: 500 * time.Millisecond}, owner.Endpoint, owner.Local, owner.Family, ownerUsesMLXVLMServer(owner))
	}
	healthy := probeRes.ready
	initialState := pickStr(healthy, "running", "starting")
	state := ownerToEngineState(owner, initialState, EngineOriginStandalone, serviceID, logPath, port, true, nil)
	if healthy && probeRes.loadedModel != "" && strings.TrimSpace(state.ServedModel) != probeRes.loadedModel {
		state.ServedModel = probeRes.loadedModel
	}
	return &engineEntry{
		ownerRef: activeRef, owner: owner, pidSnapshot: buildOwnerPIDSnapshot(owner.PID, owner),
		family: owner.Family, wasHealthy: healthy, adopted: true,
		stop: make(chan struct{}), detach: make(chan struct{}), done: make(chan struct{}),
		state: state,
	}
}

func (s *Service) installAdoptedStandaloneServiceLocked(entry *engineEntry) bool {
	if entry == nil || entry.state.ServiceID == "" || entry.state.ServiceID == primaryEngineServiceKey || s.services[entry.state.ServiceID] != nil || s.orphanedServices[entry.state.ServiceID] != nil {
		return false
	}
	s.ensureServicesLocked()[entry.state.ServiceID] = entry
	s.publishEngineLocked(entry)
	go s.monitorAdoptedEngine(entry)
	return true
}

func exitNoticePath(workspace string) string {
	if workspace == "" {
		return ""
	}
	return filepath.Join(workspace, "service-exit-notices.json")
}

func (s *Service) exitNoticeFilePathLocked() string {
	return exitNoticePath(str(workspaceRoot(s.settings)))
}

func readExitNoticeLogAndHint(logPath string, maxLines int) ([]string, string) {
	if strings.TrimSpace(logPath) == "" {
		return nil, ""
	}
	rawTail, err := readLogTailWindow(logPath)
	if err != nil || strings.TrimSpace(rawTail) == "" {
		return nil, ""
	}
	cleanLines := extractCleanTailLines(rawTail, maxLines)
	if len(cleanLines) == 0 {
		return nil, ""
	}
	return summarizeLogTailLines(rawTail, maxLines), detectServiceExitHint(cleanLines)
}

func containsASCIIWord(lower, word string) bool {
	for start := 0; ; {
		idx := strings.Index(lower[start:], word)
		if idx < 0 {
			return false
		}
		pos, end := start+idx, start+idx+len(word)
		if (pos == 0 || lower[pos-1] < 'a' || lower[pos-1] > 'z') && (end == len(lower) || lower[end] < 'a' || lower[end] > 'z') {
			return true
		}
		start = pos + 1
	}
}

func isOOMLogLine(lower string) bool {
	if containsAnySub(lower, "out of memory", "outofmemory", "sigkill", "cudamalloc", "cudaerrormemoryallocation",
		"failed to allocate", "can't allocate", "cannot allocate", "insufficient memory", "vk_error_out_of_device_memory") ||
		containsASCIIWord(lower, "oom") {
		return true
	}
	return strings.Contains(lower, "metal") &&
		((strings.Contains(lower, "failed") && containsAnySub(lower, "buffer", "alloc", "memory")) ||
			(strings.Contains(lower, "attempting to allocate") && strings.Contains(lower, "maximum allowed")))
}

func isPortInUseLogLine(lower string) bool {
	return containsAnySub(lower, "address already in use", "only one usage of each socket address") ||
		containsASCIIWord(lower, "eaddrinuse") || containsASCIIWord(lower, "wsaeaddrinuse")
}

func detectServiceExitHint(lines []string) string {
	for _, line := range lines {
		if isOOMLogLine(strings.ToLower(line)) {
			return ExitHintOOM
		}
	}
	for _, line := range lines {
		if isPortInUseLogLine(strings.ToLower(line)) {
			return ExitHintPortInUse
		}
	}
	return ""
}

func writeExitNoticesFile(path string, notices []ServiceExitNotice) error {
	if path == "" {
		return nil
	}
	if len(notices) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	raw, err := json.MarshalIndent(notices, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomicPath(path, raw, 0o700, 0)
}

func parseExitNoticesBytes(raw []byte) []ServiceExitNotice {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var list []ServiceExitNotice
	if json.Unmarshal(trimmed, &list) != nil {
		return nil
	}
	out := make([]ServiceExitNotice, 0, len(list))
	for _, item := range list {
		if item.ID == "" || item.Dismissed {
			continue
		}
		if len(item.LogTail) > 0 {
			item.LogTail = summarizeLogTailLines(strings.Join(item.LogTail, "\n"), exitNoticeLogTailLines)
		}
		out = append(out, item)
	}
	return out
}

func (s *Service) exitNoticeScopeKeyLocked(workspace string) string {
	if strings.TrimSpace(workspace) == "" {
		workspace = str(workspaceRoot(s.settings))
	}
	return normalizeStudioScopeKey(workspace)
}

func (s *Service) ensureExitNoticesMigratedLocked(ctx context.Context, sdb *studioDB, workspace, scopeKey string) {
	if sdb == nil || workspace == "" {
		return
	}
	legacyPath := exitNoticePath(workspace)
	info, err := os.Lstat(legacyPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	markerKey := "migrated:service_exits:" + scopeKey
	if done, ok, err := sdb.getMeta(ctx, markerKey); err == nil && ok && done == "1" {
		return
	}
	if raw, err := os.ReadFile(legacyPath); err == nil {
		_ = sdb.importServiceExitsIfAbsent(ctx, scopeKey, parseExitNoticesBytes(raw), markerKey)
	}
}

func (s *Service) ensureExitNoticesLoadedLocked() {
	if s.exitNoticesLoaded {
		return
	}
	w := str(workspaceRoot(s.settings))
	scopeKey := s.exitNoticeScopeKeyLocked(w)
	hasLegacy := false
	if w != "" {
		if info, err := os.Lstat(exitNoticePath(w)); err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			hasLegacy = true
		}
	}
	if sdb, err := s.studioDB(hasLegacy); err == nil && sdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		s.ensureExitNoticesMigratedLocked(ctx, sdb, w, scopeKey)
		if notices, lErr := sdb.listServiceExits(ctx, scopeKey); lErr == nil {
			s.exitNotices = notices
		}
		cancel()
	} else if hasLegacy {
		if raw, err := os.ReadFile(exitNoticePath(w)); err == nil {
			s.exitNotices = parseExitNoticesBytes(raw)
		}
	}
	s.exitNoticesLoaded = true
}

func (s *Service) appendExitNoticeLocked(workspace string, notice ServiceExitNotice) error {
	s.ensureExitNoticesLoadedLocked()
	updated := make([]ServiceExitNotice, 0, len(s.exitNotices)+1)
	updated = append(updated, clone(notice))
	for _, existing := range s.exitNotices {
		if existing.ID != notice.ID {
			updated = append(updated, existing)
		}
	}
	s.exitNotices, s.exitNoticesLoaded = updated, true
	sdb, err := s.studioDB(true)
	if err != nil || sdb == nil {
		return err
	}
	scopeKey := s.exitNoticeScopeKeyLocked(workspace)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.ensureExitNoticesMigratedLocked(ctx, sdb, workspace, scopeKey)
	return sdb.upsertServiceExit(ctx, scopeKey, notice)
}

func newServiceExitNotice(n ServiceExitNotice, fallbackModel, fallbackEngine, endpoint string) ServiceExitNotice {
	n.ID, n.Model, n.Engine = uuid(), cmp.Or(n.Model, fallbackModel), cmp.Or(n.Engine, fallbackEngine)
	if n.Port <= 0 {
		n.Port = portFromEndpoint(endpoint)
	}
	n.GPULayers, n.Threads, n.ExtraArgs = cloneValPtr(n.GPULayers), cloneValPtr(n.Threads), append([]string(nil), n.ExtraArgs...)
	n.LogTail, n.Hint = readExitNoticeLogAndHint(n.LogPath, exitNoticeLogTailLines)
	return n
}

func (s *Service) recordExitedWhileAway(workspace string, owner engineOwner) error {
	logPath := ""
	if owner.LogFile != "" {
		logPath = filepath.Join(workspace, "logs", owner.LogFile)
	}
	notice := newServiceExitNotice(ServiceExitNotice{
		ServiceID: owner.ServiceID, Model: owner.ModelName, Engine: owner.Engine,
		Port: owner.Port, RequestedPort: owner.RequestedPort, LANAccess: owner.LANAccess,
		ContextSize: owner.ContextSize, GPULayers: owner.GPULayers, Threads: owner.Threads,
		ExtraArgs: owner.ExtraArgs, LogPath: logPath, DetectedAt: now(), WhileAway: true,
	}, owner.Model, owner.Family, owner.Endpoint)
	s.mu.Lock()
	err := s.appendExitNoticeLocked(workspace, notice)
	if err == nil {
		s.Bus.Publish("service.exited", map[string]any{"notice": clone(notice)})
	}
	s.mu.Unlock()
	return err
}

func (s *Service) recordUnexpectedStandaloneExit(e *engineEntry, exitCode *int) error {
	if normalizeEngineOrigin(e.state.Origin) != EngineOriginStandalone {
		return nil
	}
	notice := newServiceExitNotice(ServiceExitNotice{
		ServiceID: e.state.ServiceID, PresetName: e.state.PresetName, Model: e.state.ModelName, Engine: e.state.EngineName,
		Port: e.state.Port, RequestedPort: e.state.RequestedPort, LANAccess: e.state.LANAccess,
		ContextSize: e.state.ContextSize, GPULayers: e.state.GPULayers, Threads: e.state.Threads,
		ExtraArgs: e.state.ExtraArgs, LogPath: e.state.LogPath, ExitedAt: now(), ExitCode: cloneValPtr(exitCode),
	}, e.state.Model, e.state.Family, e.state.Endpoint)
	s.mu.Lock()
	persistErr := s.appendExitNoticeLocked(str(workspaceRoot(s.settings)), notice)
	s.Bus.Publish("service.exited", map[string]any{"notice": clone(notice)})
	s.mu.Unlock()
	return persistErr
}

func (s *Service) clearExitNoticesForServiceLocked(serviceID, model, engine string) {
	s.ensureExitNoticesLoadedLocked()
	if len(s.exitNotices) == 0 {
		return
	}
	remaining := make([]ServiceExitNotice, 0, len(s.exitNotices))
	for _, n := range s.exitNotices {
		if (serviceID != "" && n.ServiceID == serviceID) || (model != "" && engine != "" && n.Model == model && n.Engine == engine) {
			continue
		}
		remaining = append(remaining, n)
	}
	if len(remaining) == len(s.exitNotices) {
		return
	}
	s.exitNotices = remaining
	if sdb, err := s.studioDB(false); err == nil && sdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = sdb.deleteServiceExitsByService(ctx, s.exitNoticeScopeKeyLocked(""), serviceID, model, engine)
		cancel()
	}
}

func (s *Service) ExitedServiceNotices() []ServiceExitNotice {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureExitNoticesLoadedLocked()
	if len(s.exitNotices) == 0 {
		return []ServiceExitNotice{}
	}
	return clone(s.exitNotices)
}

func (s *Service) DismissExitedServiceNoticeByID(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureExitNoticesLoadedLocked()
	remaining := make([]ServiceExitNotice, 0, len(s.exitNotices))
	for _, n := range s.exitNotices {
		if n.ID != id {
			remaining = append(remaining, n)
		}
	}
	if sdb, err := s.studioDB(false); err == nil && sdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		delErr := sdb.deleteServiceExitByID(ctx, s.exitNoticeScopeKeyLocked(""), id)
		cancel()
		if delErr != nil {
			return delErr
		}
	}
	s.exitNotices = remaining
	s.Bus.Publish("service.exit_notice_cleared", map[string]any{"id": id})
	return nil
}

func (s *Service) DismissExitedServiceNotice() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exitNotices, s.exitNoticesLoaded = nil, true
	if sdb, err := s.studioDB(false); err == nil && sdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		clrErr := sdb.clearServiceExits(ctx, s.exitNoticeScopeKeyLocked(""))
		cancel()
		if clrErr != nil {
			return clrErr
		}
	}
	if path := s.exitNoticeFilePathLocked(); path != "" {
		_ = os.Remove(path)
	}
	s.Bus.Publish("service.exit_notice_cleared", map[string]any{})
	return nil
}
