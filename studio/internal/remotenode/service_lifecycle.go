package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"inferyard/studio/internal/remote"
)

func buildInitialServiceRecord(spec serviceLaunchSpec, pid, startTicks int64) ServiceRecord {
	status := "starting"
	if startTicks <= 0 {
		status = "exited"
	}
	return ServiceRecord{
		ServiceID:     spec.parsed.serviceID,
		Status:        status,
		State:         status,
		PID:           pid,
		StartTicks:    startTicks,
		Port:          spec.port,
		RequestedPort: spec.parsed.requestedPort,
		LogPath:       spec.logPath,
		StartedAt:     time.Now().UTC().Format(time.RFC3339),
		EndpointURL:   spec.plan.EndpointURL,
		Endpoint:      spec.plan.EndpointURL,
		Model:         spec.plan.ModelPath,
		ModelName:     strings.TrimSpace(stringField(spec.params, "model_name")),
		Engine:        spec.plan.Engine,
		EngineName:    strings.TrimSpace(stringField(spec.params, "engine_name")),
		EnginePath:    spec.plan.EnginePath,
		Family:        spec.plan.Family,
		Adapter:       spec.plan.Adapter,
		ContextSize:   spec.plan.ContextSize,
		LanAccess:     spec.parsed.lanAccess,
		GPULayers:     spec.parsed.gpuLayers,
		Threads:       spec.parsed.threads,
		ExtraArgs:     spec.plan.ExtraArgs,
		Command:       spec.plan.Command,
		ReadyTimeout:  spec.parsed.readyTimeout.Seconds(),
		Crashed:       false,
	}
}

func mergeProcessEnv(base []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(extra))
	seen := make(map[string]int, len(base))
	for _, kv := range base {
		if k, _, ok := strings.Cut(kv, "="); ok {
			seen[k] = len(out)
		}
		out = append(out, kv)
	}
	for k, v := range extra {
		entry := k + "=" + v
		if idx, exists := seen[k]; exists {
			out[idx] = entry
		} else {
			out = append(out, entry)
		}
	}
	return out
}

func processExitCode(cmd *exec.Cmd) int {
	if cmd == nil || cmd.ProcessState == nil {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

func (m *ServiceManager) monitorManagedExit(ms *managedService) {
	if ms.monitorDone != nil {
		defer close(ms.monitorDone)
	}
	_ = ms.cmd.Wait()
	code := processExitCode(ms.cmd)
	close(ms.exited)

	ms.mu.Lock()
	ms.exitCode = &code
	ms.record.ExitCode = &code
	if ms.timingOut || ms.stopping || ms.record.Status == "exited" || ms.record.Status == "stopped" {
		if !ms.removed {
			_ = writeAtomicPrivateJSON(ms.receiptPath, ms.record)
		}
		ms.markSettledLocked()
		ms.mu.Unlock()
		return
	}
	cancelProbe := ms.probeCancel
	wasRunning := ms.record.Status == "running"
	now := time.Now().UTC().Format(time.RFC3339)
	ms.record.Status, ms.record.State, ms.record.Crashed = "exited", "exited", true
	if ms.record.Error == "" {
		if wasRunning {
			ms.record.Error = "engine_exited"
		} else {
			ms.record.Error = "engine_start_failed"
		}
	}
	ms.record.FinishedAt = &now
	ms.record.LogTail = sanitizedLogTail(ms.record.LogPath, 8)
	snap := ms.record
	_ = writeAtomicPrivateJSON(ms.receiptPath, snap)
	ms.markSettledLocked()
	ms.mu.Unlock()

	if cancelProbe != nil {
		cancelProbe()
	}
	m.emitServiceEvent(remote.EventServiceExited, snap)
}

func (m *ServiceManager) probeManagedLifecycle(ctx context.Context, ms *managedService, timeout time.Duration) {
	isAlive := func() bool {
		select {
		case <-ms.exited:
			return false
		default:
		}
		ms.mu.Lock()
		defer ms.mu.Unlock()
		return ms.record.Status == "starting" && !ms.stopping
	}
	ready, served, reason := waitForServiceReady(ctx, ms.record.Port, isAlive, timeout, defaultProbeInterval)
	if !ready {
		if reason == "timeout" {
			m.handleManagedStartupTimeout(ms)
		} else if detail, ok := strings.CutPrefix(reason, preloadFailureReasonPrefix); ok {
			m.handleManagedStartupFailure(ms, "model_preload_failed: "+detail)
		}
		return
	}
	if !m.transitionManagedRunning(ctx, ms, served) {
		return
	}
	m.sampleManagedRunningLoop(ctx, ms)
}

func (m *ServiceManager) transitionManagedRunning(ctx context.Context, ms *managedService, served string) bool {
	ms.mu.Lock()
	if ms.record.Status != "starting" || ms.stopping {
		ms.mu.Unlock()
		return false
	}
	pid, ticks := ms.record.PID, ms.record.StartTicks
	ms.record.Status, ms.record.State = "running", "running"
	if served != "" {
		ms.record.ServedModel = served
	}
	snap := ms.record
	_ = writeAtomicPrivateJSON(ms.receiptPath, snap)
	ms.markSettledLocked()
	ms.mu.Unlock()
	m.emitServiceEvent(remote.EventServiceUpdated, snap)

	if mem := sampleServiceTreeMemoryBytes(ctx, m.receipts.ops, pid, ticks, false); mem != nil {
		m.updateManagedRunningMemory(ms, *mem)
	}
	if hasNvidiaSMI() {
		if vramMem := sampleServiceTreeMemoryBytes(ctx, m.receipts.ops, pid, ticks, true); vramMem != nil {
			m.updateManagedRunningMemory(ms, *vramMem)
		}
	}
	return true
}

func (m *ServiceManager) updateManagedRunningMemory(ms *managedService, mem int64) {
	ms.mu.Lock()
	if ms.record.Status != "running" || ms.stopping || (ms.record.MemoryBytes != nil && *ms.record.MemoryBytes == mem) {
		ms.mu.Unlock()
		return
	}
	ms.record.MemoryBytes = &mem
	snap := ms.record
	_ = writeAtomicPrivateJSON(ms.receiptPath, snap)
	ms.mu.Unlock()
	m.emitServiceEvent(remote.EventServiceUpdated, snap)
}

func (m *ServiceManager) sampleManagedRunningLoop(ctx context.Context, ms *managedService) {
	ms.mu.Lock()
	var lastPushed *int64
	if ms.record.MemoryBytes != nil {
		v := *ms.record.MemoryBytes
		lastPushed = &v
	}
	pid, ticks, port := ms.record.PID, ms.record.StartTicks, ms.record.Port
	ms.mu.Unlock()

	for sleepWithContext(ctx, defaultMemoryInterval) {
		if !m.managedStillRunning(ms) {
			return
		}
		needModel := m.managedNeedsServedModel(ms)
		var served string
		if needModel {
			served = probeServedModelOnce(ctx, port, memoryCmdTimeout)
		}
		mem := sampleServiceTreeMemoryBytes(ctx, m.receipts.ops, pid, ticks, true)
		if mem == nil && !m.managedStillRunning(ms) {
			return
		}
		if snap, changed := m.applyManagedSample(ms, served, mem, &lastPushed); changed {
			m.emitServiceEvent(remote.EventServiceUpdated, snap)
		}
	}
}

func (m *ServiceManager) managedStillRunning(ms *managedService) bool {
	select {
	case <-ms.exited:
		return false
	default:
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.record.Status == "running" && !ms.stopping
}

func (m *ServiceManager) managedNeedsServedModel(ms *managedService) bool {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.record.Status == "running" && ms.record.ServedModel == ""
}

func (m *ServiceManager) applyManagedSample(
	ms *managedService, served string, mem *int64, lastPushed **int64,
) (ServiceRecord, bool) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.record.Status != "running" || ms.stopping {
		return ServiceRecord{}, false
	}
	changed := false
	if served != "" && ms.record.ServedModel == "" {
		ms.record.ServedModel = served
		changed = true
	}
	if mem != nil {
		v := *mem
		ms.record.MemoryBytes = &v
		if *lastPushed == nil || absInt64(v-**lastPushed) >= memoryDeltaThreshold {
			pushed := v
			*lastPushed = &pushed
			changed = true
		}
	}
	if !changed {
		return ServiceRecord{}, false
	}
	snap := ms.record
	_ = writeAtomicPrivateJSON(ms.receiptPath, snap)
	return snap, true
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func (m *ServiceManager) handleManagedStartupTimeout(ms *managedService) {
	m.failManagedStartup(ms, "startup_timeout")
}

func (m *ServiceManager) handleManagedStartupFailure(ms *managedService, errMsg string) {
	cleaned := sanitizeDiagnosticLine(errMsg, 512)
	if cleaned == "" {
		cleaned = "model_preload_failed"
	}
	m.failManagedStartup(ms, cleaned)
}

func (m *ServiceManager) failManagedStartup(ms *managedService, errMsg string) {
	ms.mu.Lock()
	if ms.record.Status != "starting" || ms.stopping {
		ms.mu.Unlock()
		return
	}
	ms.timingOut = true
	pid, ticks := ms.record.PID, ms.record.StartTicks
	ms.mu.Unlock()

	_ = m.receipts.terminateVerifiedProcessWithExit(context.Background(), pid, ticks, 2*time.Second, ms.exited)

	ms.mu.Lock()
	ms.timingOut = false
	if ms.stopping || ms.record.Status == "stopping" || ms.record.Status == "stopped" {
		ms.mu.Unlock()
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	ms.record.Status, ms.record.State, ms.record.Crashed = "exited", "exited", true
	ms.record.Error = errMsg
	ms.record.FinishedAt = &now
	ms.record.LogTail = sanitizedLogTail(ms.record.LogPath, 8)
	snap := ms.record
	_ = writeAtomicPrivateJSON(ms.receiptPath, snap)
	ms.markSettledLocked()
	ms.mu.Unlock()
	m.emitServiceEvent(remote.EventServiceExited, snap)
}

// Stop terminates either a managed or adopted standalone service safely by PID + StartTicks.
func (m *ServiceManager) Stop(ctx context.Context, serviceID string, timeout time.Duration) (ServiceRecord, error) {
	id := strings.TrimSpace(serviceID)
	m.mu.Lock()
	ms := m.managed[id]
	adoptedCancel := m.adopted[id]
	delete(m.adopted, id)
	m.mu.Unlock()
	if adoptedCancel != nil {
		adoptedCancel()
	}
	if ms == nil {
		rec, err := m.receipts.StopService(ctx, id, timeout)
		if err == nil {
			m.emitServiceEvent(remote.EventServiceUpdated, rec)
		}
		return rec, err
	}
	return m.stopManagedService(ctx, ms, timeout)
}

func (m *ServiceManager) stopManagedService(ctx context.Context, ms *managedService, timeout time.Duration) (ServiceRecord, error) {
	ms.mu.Lock()
	prevStatus := ms.record.Status
	family := ms.record.Family
	port := ms.record.Port
	ms.stopping = true
	ms.record.Status, ms.record.State = "stopping", "stopping"
	pid, ticks := ms.record.PID, ms.record.StartTicks
	cancelProbe := ms.probeCancel
	_ = writeAtomicPrivateJSON(ms.receiptPath, ms.record)
	ms.markSettledLocked()
	ms.mu.Unlock()
	if cancelProbe != nil {
		cancelProbe()
	}
	if timeout <= 0 {
		timeout = defaultStopTimeout
	}
	alreadyExited := false
	select {
	case <-ms.exited:
		alreadyExited = true
	default:
	}
	if !alreadyExited {
		if prevStatus == "running" && port > 0 && isStrataServiceFamily(family) && m.receipts.isLiveIdentity(pid, ticks) {
			unloadStrataService(ctx, port)
		}
		if err := m.receipts.terminateVerifiedProcessWithExit(ctx, pid, ticks, timeout, ms.exited); err != nil {
			return ServiceRecord{}, err
		}
		select {
		case <-ms.exited:
		case <-time.After(3 * time.Second):
			reason := "stop_wait_timeout"
			ms.mu.Lock()
			ms.record.ForcedTerminationReason = &reason
			_ = writeAtomicPrivateJSON(ms.receiptPath, ms.record)
			ms.mu.Unlock()
			return ServiceRecord{}, errors.New("service_stop_timeout")
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	ms.mu.Lock()
	ms.record.Status, ms.record.State, ms.record.Crashed = "stopped", "stopped", false
	ms.record.FinishedAt = &now
	ms.record.LogTail = sanitizedLogTail(ms.record.LogPath, 8)
	snap := ms.record
	_ = writeAtomicPrivateJSON(ms.receiptPath, snap)
	ms.mu.Unlock()
	m.emitServiceEvent(remote.EventServiceUpdated, snap)
	return snap, nil
}

// RemoveStopped deletes a stopped or exited service entry and removes its state directory.
func (m *ServiceManager) RemoveStopped(serviceID string) error {
	if m == nil {
		return nil
	}
	id := strings.TrimSpace(serviceID)
	if !validServiceID(id) {
		return errors.New("invalid service_id")
	}
	m.mu.Lock()
	ms := m.managed[id]
	m.mu.Unlock()
	if ms != nil {
		if err := m.detachStoppedManaged(id, ms); err != nil {
			return err
		}
	} else {
		if err := m.detachStoppedReceipt(id); err != nil {
			return err
		}
	}
	servicesRoot := filepath.Join(m.stateDir, servicesDirName)
	return removeDirectChildDir(servicesRoot, filepath.Join(servicesRoot, id))
}

func (m *ServiceManager) detachStoppedManaged(id string, ms *managedService) error {
	ms.mu.Lock()
	status, exited, monitorDone, cancelProbe := ms.record.Status, ms.exited, ms.monitorDone, ms.probeCancel
	ms.mu.Unlock()
	if status != "stopped" && status != "exited" {
		return errors.New("service_still_active")
	}
	if exited != nil {
		select {
		case <-exited:
		default:
			return errors.New("service_still_running")
		}
	}
	if cancelProbe != nil {
		cancelProbe()
	}
	if monitorDone != nil {
		select {
		case <-monitorDone:
		case <-time.After(time.Second):
			return errors.New("service_exit_pending")
		}
	}
	m.mu.Lock()
	if m.managed[id] == ms {
		ms.mu.Lock()
		if ms.record.Status != "stopped" && ms.record.Status != "exited" {
			ms.mu.Unlock()
			m.mu.Unlock()
			return errors.New("service_still_active")
		}
		ms.removed = true
		ms.mu.Unlock()
		delete(m.managed, id)
	}
	adoptedCancel := m.adopted[id]
	delete(m.adopted, id)
	m.mu.Unlock()
	if adoptedCancel != nil {
		adoptedCancel()
	}
	return nil
}

func (m *ServiceManager) detachStoppedReceipt(id string) error {
	if m.receipts != nil {
		if rec, err := m.receipts.GetService(id); err == nil {
			if (rec.Status != "stopped" && rec.Status != "exited") || m.receipts.isLiveIdentity(rec.PID, rec.StartTicks) {
				return errors.New("service_still_active")
			}
		}
	}
	m.mu.Lock()
	adoptedCancel := m.adopted[id]
	delete(m.adopted, id)
	m.mu.Unlock()
	if adoptedCancel != nil {
		adoptedCancel()
	}
	return nil
}

func (m *ServiceManager) emitServiceEvent(eventName string, rec ServiceRecord) {
	if m.onEvent == nil {
		return
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return
	}
	m.onEvent(remote.ControlV2Frame{
		Type:  remote.ControlV2FrameEvent,
		Event: eventName,
		Data:  raw,
	})
}
