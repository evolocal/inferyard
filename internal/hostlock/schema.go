package hostlock

import (
	"encoding/json"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

var dirtyFieldKeys = []string{"dirty_token", "run_id", "kind", "endpoint", "server_pid", "process_start_ticks", "request_id"}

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

type wireState struct {
	SchemaVersion     *int             `json:"schema_version"`
	Dirty             *bool            `json:"dirty"`
	DirtyToken        *string          `json:"dirty_token"`
	RunID             *string          `json:"run_id"`
	Kind              *string          `json:"kind"`
	Endpoint          *string          `json:"endpoint"`
	ServerPID         *int64           `json:"server_pid"`
	ProcessStartTicks *int64           `json:"process_start_ticks"`
	RequestID         *string          `json:"request_id"`
	LocalService      *json.RawMessage `json:"local_service"`
}

// ParseState strictly decodes and validates full-schema host state bytes.
func ParseState(raw []byte) (*State, error) {
	obj, err := DecodeRawState(raw)
	if err != nil {
		return nil, err
	}
	var w wireState
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, newError(ErrCodeInvalidHostState, "invalid host state fields", err)
	}
	if w.SchemaVersion == nil || *w.SchemaVersion != SchemaVersion || w.Dirty == nil {
		return nil, newError(ErrCodeInvalidHostState, "invalid schema_version or dirty flag", nil)
	}
	st := &State{SchemaVersion: SchemaVersion, Dirty: *w.Dirty}
	hasAnyDirty := false
	for _, k := range dirtyFieldKeys {
		if _, exists := obj[k]; exists {
			hasAnyDirty = true
			break
		}
	}
	if st.Dirty || hasAnyDirty {
		if w.DirtyToken == nil || w.RunID == nil || w.Kind == nil || w.Endpoint == nil || w.RequestID == nil || w.ServerPID == nil || w.ProcessStartTicks == nil {
			return nil, newError(ErrCodeInvalidHostState, "missing or null required dirty field", nil)
		}
		st.DirtyToken, st.RunID, st.Kind, st.Endpoint, st.RequestID, st.ServerPID, st.ProcessStartTicks =
			*w.DirtyToken, *w.RunID, *w.Kind, *w.Endpoint, *w.RequestID, *w.ServerPID, *w.ProcessStartTicks
	}
	if _, hasLocal := obj["local_service"]; hasLocal {
		var ls LocalService
		if w.LocalService == nil || string(*w.LocalService) == "null" || json.Unmarshal(*w.LocalService, &ls) != nil {
			return nil, newError(ErrCodeInvalidHostState, "invalid local_service", nil)
		}
		st.LocalService = &ls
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
