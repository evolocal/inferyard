package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/internal/store"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/l10n"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

type engineOwner struct {
	ServiceID         string                  `json:"service_id,omitempty"`
	Local             bool                    `json:"local,omitempty"`
	Origin            string                  `json:"origin,omitempty"`
	Family            string                  `json:"family,omitempty"`
	Adapter           string                  `json:"adapter,omitempty"`
	Executable        string                  `json:"executable,omitempty"`
	Engine            string                  `json:"engine,omitempty"`
	Model             string                  `json:"model,omitempty"`
	ModelName         string                  `json:"model_name,omitempty"`
	ModelKind         string                  `json:"model_kind,omitempty"`
	ServedModel       string                  `json:"served_model,omitempty"`
	Port              int                     `json:"port,omitempty"`
	RequestedPort     int                     `json:"requested_port,omitempty"`
	LANAccess         bool                    `json:"lan_access,omitempty"`
	EstimatedMemoryGB float64                 `json:"estimated_memory_gb,omitempty"`
	ContextSize       int64                   `json:"context_size,omitempty"`
	GPULayers         *int                    `json:"gpu_layers,omitempty"`
	Threads           *int                    `json:"threads,omitempty"`
	ExtraArgs         []string                `json:"extra_args,omitempty"`
	WebURL            string                  `json:"web_url,omitempty"`
	StartedAt         string                  `json:"started_at,omitempty"`
	ProcessGroup      int64                   `json:"process_group,omitempty"`
	Workers           []engineProcessIdentity `json:"workers,omitempty"`
	PID               int64                   `json:"pid"`
	StartTicks        int64                   `json:"start_ticks"`
	Endpoint          string                  `json:"endpoint"`
	LogFile           string                  `json:"log_file"`
	Candidate         string                  `json:"candidate"`
}

// engineOwnerRef identifies where an engineOwner record is persisted:
// normally in <workspace>/workspace.db's service_owners table, with optional
// legacyPath set only during one-time migration/cleanup of historical JSON files.
type engineOwnerRef struct {
	workspace  string
	serviceID  string
	isPrimary  bool
	legacyPath string
}

func primaryOwnerRef(workspace string) engineOwnerRef {
	return engineOwnerRef{
		workspace: workspace,
		serviceID: store.PrimaryServiceOwnerID,
		isPrimary: true,
	}
}

func serviceOwnerRef(workspace, serviceID string) engineOwnerRef {
	return engineOwnerRef{
		workspace: workspace,
		serviceID: serviceID,
		isPrimary: false,
	}
}

func legacyOwnerRef(workspace, path, serviceID string, isPrimary bool) engineOwnerRef {
	sid := serviceID
	if isPrimary {
		sid = store.PrimaryServiceOwnerID
	}
	return engineOwnerRef{
		workspace:  workspace,
		serviceID:  sid,
		isPrimary:  isPrimary,
		legacyPath: path,
	}
}

func (r engineOwnerRef) empty() bool {
	return r.workspace == "" && r.legacyPath == ""
}

type orphanEngine struct {
	owner engineOwner
	ref   engineOwnerRef
	state EngineState
	done  chan struct{}
}

func ownerPath(workspace string) string        { return filepath.Join(workspace, "logs", "engine-owner.json") }
func serviceOwnersDir(workspace string) string { return filepath.Join(workspace, "engine-owners") }
func serviceOwnerPath(workspace, serviceID string) string {
	return filepath.Join(serviceOwnersDir(workspace), serviceID+".json")
}

func ownerToEngineState(owner engineOwner, state, origin, serviceID, logPath string, port int, adopted bool, failure *ApiError) EngineState {
	return EngineState{
		ServiceID: serviceID, State: state, Adopted: adopted, Local: owner.Local, Origin: origin,
		Family: owner.Family, Adapter: owner.Adapter, Executable: owner.Executable, EngineName: owner.Engine,
		Model: owner.Model, ModelName: owner.ModelName, ModelKind: owner.ModelKind, ServedModel: owner.ServedModel,
		Port: port, RequestedPort: owner.RequestedPort, LANAccess: owner.LANAccess,
		EstimatedMemoryGB: owner.EstimatedMemoryGB, ContextSize: owner.ContextSize,
		GPULayers: cloneValPtr(owner.GPULayers), Threads: cloneValPtr(owner.Threads),
		ExtraArgs: append([]string(nil), owner.ExtraArgs...), StartedAt: owner.StartedAt,
		Pid: owner.PID, StartTicks: owner.StartTicks, Endpoint: owner.Endpoint,
		LogPath: logPath, Candidate: owner.Candidate, Error: failure,
	}
}

func (s *Service) persistEngineOwner(e *engineEntry, ref engineOwnerRef) *ApiError {
	webURL := ""
	if !e.state.WebUIDisabled && e.state.Endpoint != "" {
		webURL = e.state.Endpoint
	}
	owner := engineOwner{
		ServiceID: e.state.ServiceID, PID: e.state.Pid, Local: e.state.Local,
		Origin: normalizeEngineOrigin(e.state.Origin), Family: e.state.Family, Adapter: e.state.Adapter,
		Executable: e.state.Executable, Engine: e.state.EngineName, Model: e.state.Model,
		ModelName: e.state.ModelName, ModelKind: e.state.ModelKind, ServedModel: e.state.ServedModel,
		Port: e.state.Port, RequestedPort: e.state.RequestedPort, LANAccess: e.state.LANAccess,
		EstimatedMemoryGB: e.state.EstimatedMemoryGB, ContextSize: e.state.ContextSize,
		GPULayers: cloneValPtr(e.state.GPULayers), Threads: cloneValPtr(e.state.Threads),
		ExtraArgs: append([]string(nil), e.state.ExtraArgs...), WebURL: webURL,
		StartedAt: e.state.StartedAt, Endpoint: e.state.Endpoint,
		LogFile: filepath.Base(e.state.LogPath), Candidate: filepath.Base(e.state.Candidate),
	}
	if owner.Local {
		owner.ProcessGroup = owner.PID
	}
	e.owner, e.ownerRef = owner, ref
	ticks, err := s.processTicks(e.state.Pid)
	if err != nil || ticks <= 0 {
		return &ApiError{Code: "service_identity_unreadable", Message: l10n.TR("core.engine.err.start_identity_unreadable")}
	}
	owner.StartTicks = ticks
	e.owner, e.state.StartTicks = owner, ticks
	if err := s.writeEngineOwnerRef(ref, owner); err != nil {
		return &ApiError{Code: "engine_owner_write_failed", Message: l10n.TR("core.engine.err.owner_write_failed")}
	}
	e.pidSnapshot = buildOwnerPIDSnapshot(e.state.Pid, owner)
	return nil
}

func matchEngineOwnerJSON(expected engineOwner) func(string) bool {
	return func(curJSON string) bool {
		var current engineOwner
		if json.Unmarshal([]byte(curJSON), &current) != nil {
			return false
		}
		return reflect.DeepEqual(current, expected)
	}
}

func (s *Service) writeEngineOwnerRef(ref engineOwnerRef, owner engineOwner) error {
	raw, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	if ref.workspace == "" || ref.serviceID == "" {
		return os.ErrInvalid
	}
	wdb, _, err := s.workspaceDBFor(ref.workspace, true)
	if err != nil {
		return err
	}
	if wdb == nil {
		return store.ErrClosed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return wdb.UpsertServiceOwner(ctx, store.ServiceOwnerRow{
		ServiceID: ref.serviceID,
		IsPrimary: ref.isPrimary,
		OwnerJSON: string(raw),
	})
}

func (s *Service) replaceEngineOwnerRef(ref engineOwnerRef, expected, next engineOwner) error {
	if ref.empty() {
		return nil
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if ref.workspace != "" && ref.serviceID != "" {
		wdb, _, dbErr := s.workspaceDBFor(ref.workspace, false)
		if dbErr != nil {
			return dbErr
		}
		if wdb != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			replaced, casErr := wdb.CompareAndReplaceServiceOwner(ctx, ref.serviceID, matchEngineOwnerJSON(expected), store.ServiceOwnerRow{
				ServiceID: ref.serviceID,
				IsPrimary: ref.isPrimary,
				OwnerJSON: string(raw),
			})
			cancel()
			if casErr != nil {
				return casErr
			}
			if replaced {
				return nil
			}
		}
	}
	if ref.legacyPath != "" {
		// One-time migration off legacy disk file into workspace.db (never write back legacy JSON/.lock).
		diskRaw, readErr := os.ReadFile(ref.legacyPath)
		if readErr != nil {
			return readErr
		}
		var current engineOwner
		if json.Unmarshal(diskRaw, &current) != nil || !reflect.DeepEqual(current, expected) {
			return os.ErrInvalid
		}
		if ref.workspace != "" && ref.serviceID != "" {
			if err := s.writeEngineOwnerRef(ref, next); err != nil {
				return err
			}
			removeLegacyOwnerAndLock(ref.legacyPath)
			return nil
		}
	}
	return os.ErrInvalid
}

func (s *Service) removeEngineOwnerRef(ref engineOwnerRef, expected engineOwner) error {
	if ref.empty() {
		return nil
	}
	if ref.workspace != "" && ref.serviceID != "" {
		wdb, _, err := s.workspaceDBFor(ref.workspace, false)
		if err != nil {
			return err
		}
		if wdb != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, delErr := wdb.CompareAndDeleteServiceOwner(ctx, ref.serviceID, matchEngineOwnerJSON(expected))
			cancel()
			if delErr != nil {
				return delErr
			}
		}
	}
	if ref.legacyPath != "" {
		return removeLegacyEngineOwnerFile(ref.legacyPath, expected)
	}
	return nil
}

func removeLegacyOwnerAndLock(path string) {
	if path == "" {
		return
	}
	_ = os.Remove(path)
	_ = os.Remove(path + ".lock")
}

func removeLegacyEngineOwnerFile(path string, expected engineOwner) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		_ = os.Remove(path + ".lock")
		return nil
	}
	if err != nil {
		return err
	}
	var current engineOwner
	if json.Unmarshal(raw, &current) != nil {
		return os.ErrInvalid
	}
	if !reflect.DeepEqual(current, expected) {
		return nil
	}
	if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(path + ".lock")
	return nil
}

// writeEngineOwner writes a legacy on-disk engine-owner JSON file (retained only for
// historical migration test fixtures; production writes exclusively to workspace.db).
func writeEngineOwner(path string, owner engineOwner) error {
	raw, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	return writeFileExclusive(path, raw, 0o700, 0)
}

func validOwner(owner engineOwner) bool {
	if owner.Origin != "" && !validEngineOrigin(owner.Origin) {
		return false
	}
	if owner.Local && owner.ProcessGroup != owner.PID || !owner.Local && (owner.ProcessGroup != 0 || len(owner.Workers) != 0) {
		return false
	}
	seen := map[int64]bool{owner.PID: true}
	for _, worker := range owner.Workers {
		if worker.PID <= 0 || worker.StartTicks < owner.StartTicks || seen[worker.PID] {
			return false
		}
		seen[worker.PID] = true
	}
	if owner.PID <= 0 || owner.StartTicks <= 0 || owner.LogFile == "" || owner.Candidate == "" {
		return false
	}
	for _, name := range []string{owner.LogFile, owner.Candidate} {
		if name == "." || name == ".." || filepath.Base(name) != name {
			return false
		}
	}
	u, err := url.Parse(owner.Endpoint)
	return err == nil && u.Scheme == "http" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Path == "" && u.Port() != "" && isAllowedBindHost(u.Hostname(), owner.LANAccess)
}

func (s *Service) detectEngineOwner() {
	s.mu.Lock()
	workspace := str(workspaceRoot(s.settings))
	if workspace == "" {
		s.mu.Unlock()
		return
	}
	skipIDs := make(map[string]bool, len(s.services)+len(s.orphanedServices))
	for id := range s.services {
		if id != primaryEngineServiceKey {
			skipIDs[id] = true
		}
	}
	for id := range s.orphanedServices {
		skipIDs[id] = true
	}
	hasPrimary := s.orphan != nil || s.primaryEngineLocked() != nil
	s.mu.Unlock()

	type serviceInspect struct {
		orphan  *orphanEngine
		adopted *engineEntry
	}
	var legacyOrphan *orphanEngine
	var legacyAdopted *engineEntry
	var results []serviceInspect
	seenPrimary := hasPrimary

	// 1. Primary source: workspace.db service_owners table.
	if wdb, _, err := s.workspaceDBFor(workspace, false); err == nil && wdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rows, lErr := wdb.ListServiceOwners(ctx)
		cancel()
		if lErr == nil {
			for _, row := range rows {
				if row.IsPrimary {
					if seenPrimary {
						continue
					}
					seenPrimary = true
					ref := primaryOwnerRef(workspace)
					legacyOrphan, legacyAdopted = s.inspectOwnerPayload(workspace, ref, []byte(row.OwnerJSON), "", true)
					continue
				}
				if row.ServiceID == "" || skipIDs[row.ServiceID] {
					continue
				}
				skipIDs[row.ServiceID] = true
				ref := serviceOwnerRef(workspace, row.ServiceID)
				orphan, adopted := s.inspectOwnerPayload(workspace, ref, []byte(row.OwnerJSON), row.ServiceID, false)
				if orphan != nil || adopted != nil {
					results = append(results, serviceInspect{orphan: orphan, adopted: adopted})
				}
			}
		}
	}

	// 2. One-time compatibility scan of historical disk files (logs/engine-owner.json & engine-owners/*.json).
	if !seenPrimary {
		if o, a := s.inspectLegacyOwnerFile(workspace, ownerPath(workspace), "", true); o != nil || a != nil {
			legacyOrphan, legacyAdopted = o, a
		}
	}
	var names []string
	dir := serviceOwnersDir(workspace)
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
				fileID := strings.TrimSuffix(entry.Name(), ".json")
				if fileID != "" && !skipIDs[fileID] {
					names = append(names, entry.Name())
				}
			}
		}
		sort.Strings(names)
	}
	for _, name := range names {
		fileID := strings.TrimSuffix(name, ".json")
		orphan, adopted := s.inspectLegacyOwnerFile(workspace, filepath.Join(dir, name), fileID, false)
		if orphan != nil || adopted != nil {
			results = append(results, serviceInspect{orphan: orphan, adopted: adopted})
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if str(workspaceRoot(s.settings)) != workspace {
		return
	}
	changed := false
	if legacyAdopted != nil {
		changed = s.installAdoptedStandaloneServiceLocked(legacyAdopted) || changed
	} else if legacyOrphan != nil && s.orphan == nil {
		s.orphan = legacyOrphan
		s.Bus.Publish("engine.state", map[string]any{"engine": clone(legacyOrphan.state)})
	}
	for _, res := range results {
		if res.adopted != nil {
			changed = s.installAdoptedStandaloneServiceLocked(res.adopted) || changed
		} else if res.orphan != nil && s.services[res.orphan.state.ServiceID] == nil && s.orphanedServices[res.orphan.state.ServiceID] == nil {
			s.orphanedServices[res.orphan.state.ServiceID] = res.orphan
			changed = true
		}
	}
	if changed {
		s.publishServicesStateLocked()
	}
}

func (s *Service) inspectLegacyOwnerFile(workspace, path, fallbackServiceID string, primary bool) (*orphanEngine, *engineEntry) {
	raw, readErr := os.ReadFile(path)
	if os.IsNotExist(readErr) {
		return nil, nil
	}
	ref := legacyOwnerRef(workspace, path, fallbackServiceID, primary)
	if readErr != nil {
		return s.inspectOwnerPayload(workspace, ref, nil, fallbackServiceID, primary)
	}
	return s.inspectOwnerPayload(workspace, ref, raw, fallbackServiceID, primary)
}

func (s *Service) inspectOwnerPayload(workspace string, ref engineOwnerRef, raw []byte, fallbackServiceID string, primary bool) (*orphanEngine, *engineEntry) {
	var owner engineOwner
	var failure *ApiError
	if len(raw) == 0 || json.Unmarshal(raw, &owner) != nil || !validOwner(owner) {
		failure = &ApiError{Code: "engine_owner_invalid", Message: l10n.TR("core.engine.err.owner_invalid")}
		if !primary {
			owner.ServiceID = fallbackServiceID
		}
	} else {
		if !primary {
			owner.ServiceID = cmp.Or(owner.ServiceID, fallbackServiceID)
		}
		isStandalone := !primary || normalizeEngineOrigin(owner.Origin) == EngineOriginStandalone
		same, idErr := s.ownedTreeAlive(&owner, ref)
		if idErr == nil && !same {
			if isStandalone && s.recordExitedWhileAway(workspace, owner) != nil {
				failure = &ApiError{Code: "service_exit_notice_write_failed", Message: l10n.TR("core.engine.err.exit_notice_write_failed")}
			}
			if failure == nil {
				if s.removeEngineOwnerRef(ref, owner) == nil {
					return nil, nil
				}
				failure = &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.owner_remove_failed")}
			}
		} else if idErr == nil && same && isStandalone {
			return nil, s.prepareAdoptedStandaloneService(workspace, ref, owner, primary || ref.legacyPath != "")
		} else if idErr != nil {
			failure = &ApiError{Code: "service_identity_unreadable", Message: l10n.TR("core.engine.err.orphan_identity_unreadable")}
		}
	}
	serviceID, origin := owner.ServiceID, normalizeEngineOrigin(owner.Origin)
	if !primary {
		origin, serviceID = EngineOriginStandalone, cmp.Or(serviceID, fallbackServiceID)
	}
	state := ownerToEngineState(owner, "orphaned", origin, serviceID, owner.LogFile, owner.Port, false, failure)
	state.Adapter, state.Executable, state.ModelKind, state.ServedModel = "", "", "", ""
	state.ContextSize, state.GPULayers, state.Threads, state.ExtraArgs, state.StartedAt = 0, nil, nil, nil, ""
	return &orphanEngine{owner: owner, ref: ref, state: state}, nil
}

func (s *Service) processTicks(pid int64) (int64, error) {
	if s.identityReader != nil {
		return s.identityReader(pid)
	}
	return proctree.StartTicks(pid)
}
