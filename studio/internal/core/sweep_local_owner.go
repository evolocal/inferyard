package core

import (
	"cmp"
	"context"
	"strings"
	"time"

	"inferyard/studio/internal/localnode"
)

func hasLocalOwnerMeta(meta EngineState) bool {
	return meta.ServiceID != "" || meta.Model != "" || meta.ModelName != "" || meta.EngineName != "" || meta.Endpoint != "" || meta.LogPath != ""
}

func splitLogTailLines(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return strings.Split(strings.TrimRight(text, "\n"), "\n")
}

func (s *Service) refreshLocalOwner(ctx context.Context) {
	if s == nil || s.localOwner == nil {
		return
	}
	_ = s.localOwner.refreshIfChanged(cmp.Or[context.Context](ctx, s.ctx, context.Background()))
}

func (s *Service) lockForLocalNode(local bool) {
	if local {
		s.refreshLocalOwner(nil)
	}
	s.mu.Lock()
}

func (s *Service) withLocalOwnerLock(ctx context.Context, fn func() *ApiError) *ApiError {
	s.refreshLocalOwner(ctx)
	return withMu(&s.mu, fn)
}

func (s *Service) localSweepBusyServices(ctx context.Context, sweepID string) []string {
	s.refreshLocalOwner(ctx)
	return withMu(&s.mu, func() []string { return s.sweepBusyServicesLocked(sweepID) })
}

func (s *Service) localOwnerSweepWaitStatus(ctx context.Context, serviceID string) (EngineState, *ApiError, bool, bool) {
	rec, meta, found, checkErr := s.localOwnerRecordByID(ctx, serviceID)
	if checkErr != nil {
		return EngineState{}, checkErr, true, true
	}
	if !found {
		return EngineState{}, nil, false, false
	}
	st := localOwnedRecordToEngineState(rec, EngineState{}, false, meta, hasLocalOwnerMeta(meta))
	switch rec.State {
	case localnode.ServiceStateStarting:
		return st, nil, false, true
	case localnode.ServiceStateRunning:
		return st, nil, true, true
	case localnode.ServiceStateExited:
		failErr := cmp.Or(s.classifyLocalOwnerFailure(rec, meta), Err("engine_start_failed"))
		st.State, st.Error = "failed", failErr
		return st, failErr, true, true
	default:
		return st, cmp.Or(st.Error, Err("engine_start_failed")), true, true
	}
}

func (s *Service) localSweepWaitStep(ctx context.Context, serviceID string) (EngineState, *ApiError, bool) {
	if ctx != nil && ctx.Err() != nil {
		return EngineState{}, Err("cancelled"), true
	}
	st, found := s.ManagedService(serviceID)
	if found {
		switch st.State {
		case "running":
			return st, nil, true
		case "starting":
			return EngineState{}, nil, false
		case "failed":
			if s.localOwner != nil {
				if out, err, done, handled := s.localOwnerSweepWaitStatus(ctx, serviceID); handled {
					return out, err, done
				}
			}
			return st, cmp.Or(st.Error, Err("engine_start_failed")), true
		default:
			return st, cmp.Or(st.Error, Err("engine_start_failed")), true
		}
	}
	if s.localOwner != nil {
		if out, err, done, handled := s.localOwnerSweepWaitStatus(ctx, serviceID); handled {
			return out, err, done
		}
	}
	return EngineState{}, Err("engine_start_failed"), true
}

func (s *Service) waitLocalSweepServiceReady(ctx context.Context, serviceID string) (EngineState, *ApiError) {
	var out EngineState
	var outErr *ApiError
	if !s.pollUntil(ctx, 200*time.Millisecond, func() bool {
		st, err, done := s.localSweepWaitStep(ctx, serviceID)
		if done {
			out, outErr = st, err
			return true
		}
		return false
	}) {
		return out, Err("cancelled")
	}
	return out, outErr
}

func (s *Service) localSweepLogTail(ctx context.Context, serviceID string, lines int) []string {
	if tail, err := s.ServiceLogTail(serviceID, lines); err == nil {
		return splitLogTailLines(strings.Join(tail, "\n"))
	} else if err.Code != "not_found" || s.localOwner == nil {
		return nil
	}
	rec, meta, found, checkErr := s.localOwnerRecordByID(ctx, serviceID)
	if checkErr != nil || !found {
		return nil
	}
	logPath := strings.TrimSpace(cmp.Or(rec.LogFile, meta.LogPath))
	if logPath == "" {
		return nil
	}
	tail, err := s.EngineLogTail(logPath, lines)
	if err != nil {
		return nil
	}
	return splitLogTailLines(tail)
}

func (s *Service) isLocalOwnerEngineEntryActiveLocked(engineName string, entry registryEntry) bool {
	if s == nil || s.localOwner == nil {
		return false
	}
	exe := strings.TrimSpace(resolveEngineExecutablePath(entry))
	if s.localOwnerEngineActiveLocked(engineName, cmp.Or(exe, strings.TrimSpace(entry.path))) {
		return true
	}
	if p := strings.TrimSpace(entry.path); p != "" && p != exe && s.localOwnerEngineActiveLocked("", p) {
		return true
	}
	if inst := strings.TrimSpace(entry.installation); inst != "" && inst != exe && inst != strings.TrimSpace(entry.path) && s.localOwnerEngineActiveLocked("", inst) {
		return true
	}
	if venv := strings.TrimSpace(venvRootFromEntry(entry)); venv != "" && s.localOwnerEngineDirInUseLocked(venv) {
		return true
	}
	return false
}
