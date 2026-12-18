package runtime

import (
	"context"
	"slices"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
)

// LiveQueueFamilies lists local engine families whose live queue endpoint can clear a dirty lock.
var LiveQueueFamilies = []string{"llama-cpp"}

type queueReadyAdapter interface {
	QueueReady() bool
}

type nativeUncertainAdapter interface {
	NativeUncertain() bool
}

type prepareRequestAdapter interface {
	PrepareRequest(body map[string]any) (map[string]any, error)
}

type verifyServiceAdapter interface {
	VerifyService(ctx context.Context, timeout time.Duration) error
}

type seedBindingAdapter interface {
	SeedVerifiedBinding(cfg, serviceBinding map[string]any)
}

type cancellableAdapter interface {
	Cancel(ctx context.Context, requestID string) (map[string]any, error)
}

// IsNative reports whether adapter runs in native observation mode.
func IsNative(adapter adapters.Adapter) bool {
	return adapters.IsNative(adapter)
}

// ObserveService polls native readiness or verified engine idle and appends evidence events.
func ObserveService(
	ctx context.Context,
	adapter adapters.Adapter,
	seconds float64,
	store *evidence.TrialJournal,
	phase string,
	key string,
) (bool, error) {
	if phase == "" {
		phase = "probe"
	}
	timeout := durationFromSeconds(seconds)
	var emitErr error
	if IsNative(adapter) {
		ok, err := adapter.WaitReady(ctx, timeout, func(_ string, data any) {
			if emitErr != nil || store == nil {
				return
			}
			payload, _ := data.(map[string]any)
			if payload == nil {
				payload = map[string]any{}
			}
			emitErr = appendJournalEvent(store, "native_observed", phase, key, payload, nil)
		})
		if err != nil {
			return false, err
		}
		if emitErr != nil {
			return false, emitErr
		}
		return ok, nil
	}
	ok, err := adapter.WaitIdle(ctx, timeout, func(state string, data any) {
		if emitErr != nil || store == nil {
			return
		}
		emitErr = appendJournalEvent(store, "idle_observed", phase, key, adapters.IdleEvidence(adapter, state, data), nil)
	})
	if err != nil {
		return false, err
	}
	if emitErr != nil {
		return false, emitErr
	}
	return ok, nil
}

// CleanObserved clears the host lock dirty state according to native vs verified-idle rules,
// matching runtime/service_observation.py:clean_observed.
func CleanObserved(
	lock *hostlock.Lock,
	adapter adapters.Adapter,
	store *evidence.TrialJournal,
	runID string,
	key string,
	recovery map[string]any,
) (map[string]any, error) {
	return observeRequestClean(lock, adapter, store, runID, key, recovery, false)
}

func observeRequestClean(
	lock *hostlock.Lock,
	adapter adapters.Adapter,
	store *evidence.TrialJournal,
	runID string,
	key string,
	recovery map[string]any,
	deferMarkClean bool,
) (map[string]any, error) {
	if lock == nil {
		return nil, &evidence.PreflightError{Code: hostlock.ErrCodeLockNotHeld}
	}
	if !IsNative(adapter) {
		if deferMarkClean || !lock.State().Dirty {
			return nil, nil
		}
		return nil, lock.MarkClean()
	}
	st := lock.State()
	if !st.Dirty {
		return nil, nil
	}
	if recovery != nil && asBool(recovery["old_process_gone"]) {
		return nil, lock.MarkClean()
	}
	if runID == "" &&
		adapter.LocalProfile() &&
		adapterQueueReady(adapter) &&
		!adapterNativeUncertain(adapter) &&
		isLiveQueueFamily(adapter.CapabilityEvidence()) {
		cleared := map[string]any{
			"dirty_token":      st.DirtyToken,
			"old_run_id":       st.RunID,
			"old_process_gone": false,
			"completion_scope": "native_queue_idle",
		}
		if err := lock.MarkClean(); err != nil {
			return nil, err
		}
		return cleared, nil
	}
	state := adapter.LastState()
	reqMatch := st.RequestID == key || (deferMarkClean && key != "")
	if runID != "" &&
		st.RunID == runID &&
		reqMatch &&
		state != nil &&
		state.Done &&
		(state.FinishReason == "stop" || state.FinishReason == "length" || state.FinishReason == "tool_calls") &&
		!adapterNativeUncertain(adapter) &&
		(!adapter.LocalProfile() || adapterQueueReady(adapter)) {
		if store != nil {
			err := store.Observe("native_clean_receipt", "client_complete", key, map[string]any{
				"run_id":            runID,
				"request_id":        key,
				"client_request_id": state.RequestID,
				"dirty_token":       st.DirtyToken,
				"completion_scope":  "client_http",
				"basis":             "validated_http_response_and_closed_context",
				"finish_reason":     state.FinishReason,
				"missing_reason":    "native_lifecycle_unavailable",
			})
			if err != nil {
				return nil, err
			}
		}
		if deferMarkClean {
			return nil, nil
		}
		return nil, lock.MarkClean()
	}
	return nil, &evidence.PreflightError{Code: "native_dirty_requires_bound_recovery"}
}

// ObservationManifest returns manifest extras when the adapter provides capability evidence.
func ObservationManifest(adapter adapters.Adapter) map[string]any {
	if adapter == nil {
		return map[string]any{}
	}
	caps := adapter.CapabilityEvidence()
	if caps == nil {
		return map[string]any{}
	}
	cp, _ := deepCopyAny(caps).(map[string]any)
	return map[string]any{"engine_observation": cp}
}

func adapterQueueReady(adapter adapters.Adapter) bool {
	if q, ok := adapter.(queueReadyAdapter); ok {
		return q.QueueReady()
	}
	return false
}

func adapterNativeUncertain(adapter adapters.Adapter) bool {
	if u, ok := adapter.(nativeUncertainAdapter); ok {
		return u.NativeUncertain()
	}
	return false
}

func isLiveQueueFamily(caps map[string]any) bool {
	if caps == nil {
		return false
	}
	return slices.Contains(LiveQueueFamilies, asString(caps["family"]))
}

func appendJournalEvent(
	store *evidence.TrialJournal,
	eventType, phase, reqID string,
	data map[string]any,
	monoNS *int64,
) error {
	var reqVal any
	if reqID != "" {
		reqVal = reqID
	}
	ev := map[string]any{
		"event_type": eventType,
		"phase":      phase,
		"request_id": reqVal,
		"data":       data,
	}
	if monoNS != nil {
		ev["monotonic_ns"] = *monoNS
	}
	return store.AppendEvent(ev)
}

func durationFromSeconds(sec float64) time.Duration {
	if sec <= 0 {
		return 0
	}
	return time.Duration(sec * float64(time.Second))
}
