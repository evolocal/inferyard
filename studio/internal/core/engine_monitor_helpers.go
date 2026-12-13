package core

import (
	"context"
	"errors"
	"inferyard/studio/internal/l10n"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type engineMonitorLoop struct {
	service       *Service
	entry         *engineEntry
	endpoint      string
	releaseOnce   sync.Once
	waitCh        chan error
	health        *http.Client
	probeCtx      context.Context
	cancelProbe   context.CancelFunc
	probeCh       chan engineHealthProbeResult
	probeInFlight bool
	startedAt     time.Time
	deadline      time.Time
	probeInterval time.Duration
	ticker        *time.Ticker
	treeTicker    *time.Ticker
	lastMemSample time.Time
}

func newEngineMonitorLoop(s *Service, e *engineEntry, endpoint string) *engineMonitorLoop {
	waitCh := make(chan error, 1)
	go func() { waitCh <- e.cmd.Wait() }()
	probeCtx, cancelProbe := context.WithCancel(context.Background())
	startedAt := time.Now()
	probeInterval := time.Millisecond
	return &engineMonitorLoop{
		service:       s,
		entry:         e,
		endpoint:      endpoint,
		waitCh:        waitCh,
		health:        &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 2}},
		probeCtx:      probeCtx,
		cancelProbe:   cancelProbe,
		probeCh:       make(chan engineHealthProbeResult, 1),
		startedAt:     startedAt,
		deadline:      startedAt.Add(s.engineStartTimeout()),
		probeInterval: probeInterval,
		ticker:        time.NewTicker(probeInterval),
		treeTicker:    time.NewTicker(500 * time.Millisecond),
	}
}

func (m *engineMonitorLoop) close() {
	m.treeTicker.Stop()
	m.ticker.Stop()
	m.cancelProbe()
	m.health.CloseIdleConnections()
}

func (m *engineMonitorLoop) releasePort() {
	if m.entry.processPort > 0 {
		m.releaseOnce.Do(func() { releaseProcessPort(m.entry.processPort) })
	}
}

func (m *engineMonitorLoop) setProbeInterval(next time.Duration) {
	if m.probeInterval != next {
		m.probeInterval = next
		m.ticker.Reset(next)
	}
}

func (m *engineMonitorLoop) launchProbe(local bool, family string, useMLXVLM bool) {
	m.probeInFlight = true
	go func() {
		m.probeCh <- probeEngineHealthContext(m.probeCtx, m.health, m.endpoint, local, family, useMLXVLM)
	}()
}

func (m *engineMonitorLoop) finish(state string, err *ApiError) {
	treeErr := m.service.finishEngineTree(m.entry)
	var removeErr error
	if treeErr == nil {
		removeErr = removeEngineOwner(m.entry.ownerPath, m.entry.owner)
	}
	m.service.mu.Lock()
	defer m.service.mu.Unlock()
	if treeErr != nil {
		state, err = "failed", treeErr
		m.service.recordOrphanFromEntryLocked(m.entry, err)
	} else if removeErr != nil {
		state, err = "failed", &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.exited_owner_remove_failed")}
		m.service.recordOrphanFromEntryLocked(m.entry, err)
	}
	m.entry.state.State, m.entry.state.Error = state, err
	m.releasePort()
	m.service.publishEngineLocked(m.entry)
}

func (m *engineMonitorLoop) handlePreloadFailure(fatalErr string) bool {
	m.service.mu.Lock()
	if m.entry.state.State != "starting" {
		m.service.mu.Unlock()
		return false
	}
	logPath := m.entry.state.LogPath
	m.service.stopEngineLocked(m.entry)
	m.service.mu.Unlock()
	m.cancelProbe()
	m.service.terminateEngine(m.entry, m.waitCh)
	m.finish("failed", mlxVLMPreloadFailureError(fatalErr, logPath))
	return true
}

func engineStartTimeoutError(logPath string) *ApiError {
	timeoutErr := &ApiError{Code: "engine_start_timeout", Message: l10n.TR("core.engine.err.start_timeout")}
	if logPath == "" {
		return timeoutErr
	}
	if rawTail, tailErr := readLogTailWindow(logPath); tailErr == nil {
		if tail := summarizeLogTail(rawTail, 8); tail != "" {
			timeoutErr.Details = map[string]any{"log_tail": tail}
		}
	}
	return timeoutErr
}

func (m *engineMonitorLoop) handleTimeout() bool {
	m.service.mu.Lock()
	if m.entry.state.State != "starting" {
		m.service.mu.Unlock()
		return false
	}
	timedOut, logPath := time.Now().After(m.deadline) && !m.service.closing, m.entry.state.LogPath
	if timedOut {
		m.service.stopEngineLocked(m.entry)
	}
	m.service.mu.Unlock()
	if !timedOut {
		return false
	}
	m.cancelProbe()
	m.service.terminateEngine(m.entry, m.waitCh)
	m.finish("failed", engineStartTimeoutError(logPath))
	return true
}

func engineExitCode(cmd *exec.Cmd, waitErr error) *int {
	if cmd != nil && cmd.ProcessState != nil {
		return ptr(cmd.ProcessState.ExitCode())
	}
	if ee := (*exec.ExitError)(nil); errors.As(waitErr, &ee) {
		return ptr(ee.ExitCode())
	}
	return nil
}

func engineExitedError(logPath string) *ApiError {
	exitErr := &ApiError{Code: "engine_exited", Message: l10n.TR("core.engine.err.exited")}
	if logPath == "" {
		return exitErr
	}
	rawTail, tailErr := readLogTailWindow(logPath)
	if tailErr != nil {
		return exitErr
	}
	details := map[string]any{}
	if tail := summarizeLogTail(rawTail, 8); tail != "" {
		details["log_tail"] = tail
	}
	if hint := detectServiceExitHint(extractCleanTailLines(rawTail, exitNoticeLogTailLines)); hint != "" {
		details["exit_hint"] = hint
	}
	if len(details) > 0 {
		exitErr.Details = details
	}
	return exitErr
}

func (m *engineMonitorLoop) handleProcessExit(waitErr error) {
	m.cancelProbe()
	m.service.mu.Lock()
	stopping, logPath := m.entry.state.State == "stopping", m.entry.state.LogPath
	m.service.mu.Unlock()
	if stopping {
		m.finish("stopped", nil)
		return
	}
	exitCode := engineExitCode(m.entry.cmd, waitErr)
	_ = m.service.recordUnexpectedStandaloneExit(m.entry, exitCode)
	m.finish("failed", engineExitedError(logPath))
}

func (m *engineMonitorLoop) handleProbeResult(probeRes engineHealthProbeResult) bool {
	m.probeInFlight = false
	if probeRes.fatalErr != "" {
		return m.handlePreloadFailure(probeRes.fatalErr)
	}
	m.service.mu.Lock()
	if m.entry.state.State != "starting" {
		m.service.mu.Unlock()
		return false
	}
	if probeRes.ready {
		m.entry.wasHealthy, m.entry.state.State = true, "running"
		if probeRes.loadedModel != "" && strings.TrimSpace(m.entry.state.ServedModel) != probeRes.loadedModel {
			m.entry.state.ServedModel = probeRes.loadedModel
		}
		m.service.publishEngineLocked(m.entry)
		m.service.mu.Unlock()
		m.setProbeInterval(time.Second)
		m.service.maybeSampleRuntimeMemory(m.entry, &m.lastMemSample, true)
		return false
	}
	m.service.mu.Unlock()
	if m.handleTimeout() {
		return true
	}
	m.setProbeInterval(startingProbeInterval(time.Since(m.startedAt)))
	return false
}

func (m *engineMonitorLoop) handleTick() {
	m.service.mu.Lock()
	starting, local, family, useMLXVLM := m.entry.state.State == "starting", m.entry.state.Local, m.entry.family, entryUsesMLXVLMServer(m.entry)
	m.service.mu.Unlock()
	if !starting {
		m.setProbeInterval(time.Second)
		m.service.maybeSampleRuntimeMemory(m.entry, &m.lastMemSample, false)
		return
	}
	if !m.probeInFlight {
		m.launchProbe(local, family, useMLXVLM)
	}
}

func (m *engineMonitorLoop) run() {
	m.service.mu.Lock()
	if m.entry.state.State == "starting" {
		m.launchProbe(m.entry.state.Local, m.entry.family, entryUsesMLXVLMServer(m.entry))
	}
	m.service.mu.Unlock()
	for {
		select {
		case <-m.entry.detach:
			m.cancelProbe()
			return
		case <-m.entry.stop:
			m.cancelProbe()
			m.service.terminateEngine(m.entry, m.waitCh)
			m.finish("stopped", nil)
			return
		case waitErr := <-m.waitCh:
			m.handleProcessExit(waitErr)
			return
		case <-m.treeTicker.C:
			if m.entry.state.Local {
				_ = m.service.refreshEntryTree(m.entry)
			}
		case probeRes := <-m.probeCh:
			if m.handleProbeResult(probeRes) {
				return
			}
		case <-m.ticker.C:
			m.handleTick()
		}
	}
}
