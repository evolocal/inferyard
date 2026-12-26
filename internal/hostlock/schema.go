package hostlock

import (
	"encoding/json"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

var (
	dirtyFieldKeys = []string{"dirty_token", "run_id", "kind", "endpoint", "server_pid", "process_start_ticks", "request_id"}

	allowedTopLevelKeys = map[string]bool{
		"schema_version":      true,
		"dirty":               true,
		"dirty_token":         true,
		"run_id":              true,
		"kind":                true,
		"endpoint":            true,
		"server_pid":          true,
		"process_start_ticks": true,
		"request_id":          true,
		"local_service":       true,
	}
)

// DecodeRawState strictly parses UTF-8 JSON into an object and strips legacy "migration".
func DecodeRawState(raw []byte) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, newError(ErrCodeInvalidHostState, "host state is not valid UTF-8", nil)
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, newError(ErrCodeInvalidHostState, "invalid host state JSON", err)
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return nil, newError(ErrCodeInvalidHostState, "host state must be a JSON object", nil)
	}
	delete(obj, "migration")
	return obj, nil
}

func exactInt64(v any) (int64, bool) {
	num, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	n, err := num.Int64()
	return n, err == nil
}

func exactString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func exactMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok && m != nil
}

func parseLocalServiceMap(raw any) (*LocalService, error) {
	lm, ok := exactMap(raw)
	if !ok || len(lm) != 3 {
		return nil, newError(ErrCodeInvalidHostState, "invalid local_service", nil)
	}
	def, ok1 := exactString(lm["definition"])
	scope, ok2 := exactString(lm["scope_sha256"])
	sm, ok3 := exactMap(lm["service"])
	if !ok1 || !ok2 || !ok3 || len(sm) != 3 {
		return nil, newError(ErrCodeInvalidHostState, "invalid local_service", nil)
	}
	pid, ok4 := exactInt64(sm["pid"])
	ticks, ok5 := exactInt64(sm["start_ticks"])
	rawWorkers, ok6 := sm["workers"].([]any)
	if !ok4 || !ok5 || !ok6 {
		return nil, newError(ErrCodeInvalidHostState, "invalid local_service", nil)
	}
	workers := make([]WorkerProcess, len(rawWorkers))
	for i, item := range rawWorkers {
		wm, ok := exactMap(item)
		if !ok || len(wm) != 2 {
			return nil, newError(ErrCodeInvalidHostState, "invalid local_service worker", nil)
		}
		wp, wpOk := exactInt64(wm["pid"])
		wt, wtOk := exactInt64(wm["start_ticks"])
		if !wpOk || !wtOk {
			return nil, newError(ErrCodeInvalidHostState, "invalid local_service worker", nil)
		}
		workers[i] = WorkerProcess{PID: wp, StartTicks: wt}
	}
	return &LocalService{
		Definition:  def,
		ScopeSHA256: scope,
		Service: ServiceProcess{
			PID:        pid,
			StartTicks: ticks,
			Workers:    workers,
		},
	}, nil
}

// ParseState strictly decodes and validates full-schema host state bytes.
func ParseState(raw []byte) (*State, error) {
	obj, err := DecodeRawState(raw)
	if err != nil {
		return nil, err
	}
	for k := range obj {
		if !allowedTopLevelKeys[k] {
			return nil, newError(ErrCodeInvalidHostState, "unexpected host state field", nil)
		}
	}
	ver, vOk := exactInt64(obj["schema_version"])
	dirty, dOk := obj["dirty"].(bool)
	if !vOk || ver != SchemaVersion || !dOk {
		return nil, newError(ErrCodeInvalidHostState, "invalid schema_version or dirty flag", nil)
	}
	st := &State{SchemaVersion: SchemaVersion, Dirty: dirty}
	hasAnyDirty := false
	for _, k := range dirtyFieldKeys {
		if _, exists := obj[k]; exists {
			hasAnyDirty = true
			break
		}
	}
	if st.Dirty || hasAnyDirty {
		dirtyToken, ok1 := exactString(obj["dirty_token"])
		runID, ok2 := exactString(obj["run_id"])
		kind, ok3 := exactString(obj["kind"])
		endpoint, ok4 := exactString(obj["endpoint"])
		requestID, ok5 := exactString(obj["request_id"])
		serverPID, ok6 := exactInt64(obj["server_pid"])
		startTicks, ok7 := exactInt64(obj["process_start_ticks"])
		if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 {
			return nil, newError(ErrCodeInvalidHostState, "missing or invalid required dirty field", nil)
		}
		st.DirtyToken, st.RunID, st.Kind, st.Endpoint, st.RequestID, st.ServerPID, st.ProcessStartTicks =
			dirtyToken, runID, kind, endpoint, requestID, serverPID, startTicks
	}
	if rawLocal, hasLocal := obj["local_service"]; hasLocal {
		ls, err := parseLocalServiceMap(rawLocal)
		if err != nil {
			return nil, err
		}
		st.LocalService = ls
	}
	return st, st.Validate()
}

// Validate verifies that a Go State struct satisfies the full host state schema.
func (s State) Validate() error {
	if s.SchemaVersion != SchemaVersion {
		return newError(ErrCodeInvalidHostState, "schema_version must be 1", nil)
	}
	if s.Dirty || s.DirtyToken != "" || s.RunID != "" || s.Kind != "" || s.Endpoint != "" || s.RequestID != "" || s.ServerPID != 0 || s.ProcessStartTicks != 0 {
		if s.DirtyToken == "" || s.RunID == "" || s.Kind == "" || s.Endpoint == "" || s.RequestID == "" || s.ServerPID <= 0 || s.ProcessStartTicks <= 0 {
			return newError(ErrCodeInvalidHostState, "invalid dirty host state fields", nil)
		}
	}
	if s.LocalService != nil {
		return validateLocalServiceStruct(s.LocalService)
	}
	return nil
}

func validateLocalServiceStruct(ls *LocalService) error {
	if ls.Definition != LocalServiceDefinition || !isLowerHex64(ls.ScopeSHA256) || ls.Service.PID <= 0 || ls.Service.StartTicks <= 0 || ls.Service.Workers == nil {
		return newError(ErrCodeInvalidHostState, "invalid local_service", nil)
	}
	for _, w := range ls.Service.Workers {
		if w.PID <= 0 || w.StartTicks <= 0 {
			return newError(ErrCodeInvalidHostState, "invalid local_service worker", nil)
		}
	}
	return nil
}

func (s State) MarshalCanonical() ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return canonicaljson.MarshalCompact(s)
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range 64 {
		if (s[i] < '0' || s[i] > '9') && (s[i] < 'a' || s[i] > 'f') {
			return false
		}
	}
	return true
}
