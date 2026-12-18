package remotenode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	rt "inferyard/internal/runtime"
	"inferyard/studio/internal/core/proctree"
)

const dirtyRecoveryNote = "node_replaced_service_process"

type serviceStartupError struct {
	code     string
	exitCode *int
	logTail  string
}

func (e *serviceStartupError) Error() string { return e.code }

func (e *serviceStartupError) asErrorMap() map[string]any {
	out := map[string]any{
		"code":        e.code,
		"message":     e.code,
		"limitations": []string{e.code},
	}
	details := map[string]any{}
	if e.exitCode != nil {
		details["exit_code"] = *e.exitCode
	}
	if e.logTail != "" {
		details["log_tail"] = e.logTail
	}
	if len(details) > 0 {
		out["details"] = details
	}
	return out
}

func newServiceStartupError(rec ServiceRecord) *serviceStartupError {
	code := strings.TrimSpace(rec.Error)
	if code == "" {
		code = "engine_start_failed"
	}
	lines := rec.LogTail
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		if s := sanitizeDiagnosticLine(line, 512); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	tail := strings.Join(cleaned, "\n")
	if len(tail) > 2048 {
		tail = tail[:2048]
	}
	return &serviceStartupError{
		code:     code,
		exitCode: rec.ExitCode,
		logTail:  tail,
	}
}

func formatJobError(err error) map[string]any {
	if startup, ok := errors.AsType[*serviceStartupError](err); ok {
		return startup.asErrorMap()
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		msg = "job_failed"
	}
	return map[string]any{
		"code":        msg,
		"message":     msg,
		"limitations": []string{msg},
	}
}

func buildTempServicePlan(
	ctx context.Context, candidateTOML, defaultFamily, defaultAdapter string,
) (servicePlanResult, error) {
	desc, err := config.DescribeCandidateTyped(ctx, candidateTOML, config.DescribeOptions{})
	if err != nil {
		return servicePlanResult{}, err
	}
	if len(desc.Launch.Argv) == 0 {
		return servicePlanResult{}, errors.New("serve plan has invalid argv")
	}
	workDir := ""
	if desc.Launch.WorkingDirectory != nil {
		workDir = *desc.Launch.WorkingDirectory
	}
	env := make(map[string]string, len(desc.Launch.Environment))
	for k, v := range desc.Launch.Environment {
		env[k] = v
	}
	family := firstNonEmptyString(desc.Family, defaultFamily)
	adapter := firstNonEmptyString(desc.Adapter, defaultAdapter)
	return servicePlanResult{
		ServePlan: preparation.ServePlan{
			SchemaVersion:    preparation.SchemaVersion,
			Argv:             append([]string(nil), desc.Launch.Argv...),
			Endpoint:         desc.Endpoint.URL,
			WorkingDirectory: workDir,
			Environment:      env,
			Family:           family,
			Adapter:          adapter,
			ModelPath:        desc.Assets.Model.Path,
			ContextSize:      desc.Conditions.ContextSize,
		},
		ExtraArgs:  []string{},
		Command:    encodeDisplayCommand(desc.Launch.Argv),
		Engine:     family,
		EnginePath: desc.Launch.Argv[0],
	}, nil
}

func verifyJobServiceIdentity(ep jobServiceEndpoint) error {
	if ep.ServerPID == nil || ep.ProcessStartTicks == nil {
		return errors.New("service_identity_changed")
	}
	ticks, err := platforms.ProcessStartTicks(*ep.ServerPID)
	if err != nil || ticks != *ep.ProcessStartTicks {
		return errors.New("service_identity_changed")
	}
	return nil
}

func (m *JobManager) resolveServiceManager() (*ServiceManager, bool) {
	if m.services != nil {
		return m.services, false
	}
	receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: m.stateDir, Ops: proctree.Ops{}, DBRef: m.dbRef})
	return newServiceManager(m.stateDir, receipts, m.onEvent), true
}

type tempServiceLaunchReq struct {
	plan        servicePlanResult
	port        int
	modelName   string
	engineName  string
	isCancelled func() bool
}

func (m *JobManager) startTempService(
	ctx context.Context, svcMgr *ServiceManager, req tempServiceLaunchReq,
) (string, jobServiceEndpoint, error) {
	parsed := parsedServiceStart{
		serviceID:     randomHexID(),
		requestedPort: req.port,
		readyTimeout:  defaultReadyTimeout,
	}
	serviceDir, actualPort, rpcErr := svcMgr.reserveServiceSlot(parsed)
	if rpcErr != nil {
		return "", jobServiceEndpoint{}, errors.New(rpcErr.Message)
	}
	metaParams := map[string]any{
		"model_name":  req.modelName,
		"engine_name": req.engineName,
	}
	rec, rpcErr := svcMgr.launchPreparedService(parsed, metaParams, serviceDir, actualPort, req.plan)
	if rpcErr != nil {
		return "", jobServiceEndpoint{}, errors.New(rpcErr.Message)
	}
	if err := waitTempServiceReady(ctx, svcMgr, rec.ServiceID, req.isCancelled); err != nil {
		_ = stopTempService(svcMgr, rec.ServiceID, nil)
		return "", jobServiceEndpoint{}, err
	}
	ep, err := liveServiceEndpointByID(svcMgr, rec.ServiceID)
	if err != nil {
		_ = stopTempService(svcMgr, rec.ServiceID, nil)
		return "", jobServiceEndpoint{}, err
	}
	return rec.ServiceID, ep, nil
}

func liveServiceEndpointByID(svcMgr *ServiceManager, serviceID string) (jobServiceEndpoint, error) {
	rec, err := svcMgr.receipts.GetService(serviceID)
	if err != nil {
		return jobServiceEndpoint{}, errors.New("unknown service_id")
	}
	if rec.Status != "running" {
		return jobServiceEndpoint{}, errors.New("service_not_running")
	}
	pid := int(rec.PID)
	ticks := rec.StartTicks
	return jobServiceEndpoint{
		URL:               fmt.Sprintf("http://127.0.0.1:%d", rec.Port),
		ServerPID:         &pid,
		ProcessStartTicks: &ticks,
		ServedModel:       rec.ServedModel,
	}, nil
}

func waitTempServiceReady(ctx context.Context, svcMgr *ServiceManager, serviceID string, isCancelled func() bool) error {
	backoff := []time.Duration{
		5 * time.Millisecond,
		10 * time.Millisecond,
		25 * time.Millisecond,
		50 * time.Millisecond,
	}
	settledCh := managedServiceSettledChan(svcMgr, serviceID)
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil || (isCancelled != nil && isCancelled()) {
			return context.Canceled
		}
		rec, err := readManagedOrDiskService(svcMgr, serviceID)
		if err != nil {
			return newServiceStartupError(ServiceRecord{Error: "engine_start_failed"})
		}
		if rec.Status == "running" {
			return nil
		}
		if rec.Status != "starting" {
			return newServiceStartupError(rec)
		}
		step := backoff[min(attempt, len(backoff)-1)]
		timer := time.NewTimer(step)
		select {
		case <-ctx.Done():
			timer.Stop()
			return context.Canceled
		case <-settledCh:
			timer.Stop()
			settledCh = nil
		case <-timer.C:
		}
	}
}

func managedServiceSettledChan(svcMgr *ServiceManager, serviceID string) <-chan struct{} {
	if svcMgr == nil {
		return nil
	}
	svcMgr.mu.Lock()
	ms := svcMgr.managed[serviceID]
	svcMgr.mu.Unlock()
	if ms == nil {
		return nil
	}
	return ms.settled
}

func readManagedOrDiskService(svcMgr *ServiceManager, serviceID string) (ServiceRecord, error) {
	svcMgr.mu.Lock()
	ms := svcMgr.managed[serviceID]
	svcMgr.mu.Unlock()
	if ms != nil {
		ms.mu.Lock()
		rec := ms.record
		ms.mu.Unlock()
		return rec, nil
	}
	return svcMgr.receipts.GetService(serviceID)
}

func stopTempService(svcMgr *ServiceManager, serviceID string, record map[string]any) string {
	if svcMgr == nil || serviceID == "" {
		return ""
	}
	if rec, err := readManagedOrDiskService(svcMgr, serviceID); err == nil {
		if rec.Status == "exited" || rec.Status == "stopped" {
			return ""
		}
	}
	if _, err := svcMgr.Stop(context.Background(), serviceID, defaultStopTimeout); err != nil {
		reason := strings.TrimSpace(err.Error())
		if reason == "" {
			reason = "service_stop_failed"
		}
		if record != nil {
			record["temp_service_stop_error"] = reason
		}
		return reason
	}
	return ""
}

func cleanupTempService(svcMgr *ServiceManager, serviceID string, record map[string]any, removeStopped bool) string {
	reason := stopTempService(svcMgr, serviceID, record)
	if reason == "" && removeStopped && svcMgr != nil && serviceID != "" {
		_ = svcMgr.RemoveStopped(serviceID)
	}
	return reason
}

func removeDirectChildDir(parentDir, targetDir string) error {
	parent := strings.TrimSpace(parentDir)
	target := strings.TrimSpace(targetDir)
	if parent == "" || target == "" {
		return nil
	}
	cleanParent := filepath.Clean(parent)
	cleanTarget := filepath.Clean(target)
	base := filepath.Base(cleanTarget)
	if base == "" || base == "." || base == ".." || filepath.Dir(cleanTarget) != cleanParent {
		return errors.New("path_outside_parent")
	}
	if isSymlinkPath(cleanParent) || isSymlinkPath(cleanTarget) {
		return errors.New("symlink_refused")
	}
	info, err := os.Lstat(cleanTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return errors.New("not_a_directory")
	}
	return os.RemoveAll(cleanTarget)
}

func removeJobOpsDir(jobDir, opsDir string) {
	if strings.TrimSpace(opsDir) == "" || filepath.Base(filepath.Clean(opsDir)) != "ops" {
		return
	}
	_ = removeDirectChildDir(jobDir, opsDir)
}

func sameRecordedEndpoint(ep jobServiceEndpoint, state *hostlock.State) bool {
	return ep.ServerPID != nil && ep.ProcessStartTicks != nil &&
		state.ServerPID == int64(*ep.ServerPID) && state.ProcessStartTicks == *ep.ProcessStartTicks
}

func dirtyRecoveryFields(ep jobServiceEndpoint) (string, string) {
	statePath, err := rt.ResolveHostStatePath("")
	if err != nil {
		return "", ""
	}
	state, err := hostlock.ReadStateFile(statePath)
	if err != nil || state == nil || !state.Dirty || state.DirtyToken == "" || sameRecordedEndpoint(ep, state) {
		return "", ""
	}
	if !isRecordedProcessGone(state.ServerPID, state.ProcessStartTicks) {
		return "", ""
	}
	if state.LocalService != nil {
		if err := rt.RequireGone(state.LocalService.Service, platforms.ProcessStartTicks); err != nil {
			return "", ""
		}
	}
	return state.DirtyToken, dirtyRecoveryNote
}

func isRecordedProcessGone(pid, expectedTicks int64) bool {
	if pid <= 0 {
		return false
	}
	ticks, err := platforms.ProcessStartTicks(int(pid))
	if err == nil {
		return ticks != expectedTicks
	}
	var pfe *evidence.PreflightError
	if errors.As(err, &pfe) {
		return pfe.Code == "service_process_unavailable"
	}
	return errors.Is(err, os.ErrNotExist)
}
