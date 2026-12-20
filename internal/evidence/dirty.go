package evidence

import (
	"encoding/json"
	"errors"
	"strconv"

	"inferyard/internal/hostlock"
)

type DirtyProcess struct {
	PID        int64 `json:"pid"`
	StartTicks int64 `json:"start_ticks"`
}

type DirtyState struct {
	DirtyToken        string
	RunID             string
	Kind              string
	ServerPID         int64
	ProcessStartTicks int64
	LocalProcesses    []DirtyProcess
}

func ReadDirtyRunID(path string) (string, error) {
	state, err := ReadDirtyState(path)
	if err != nil || state == nil || state.Kind != "run" {
		return "", err
	}
	return state.RunID, nil
}

func ReadDirtyState(path string) (*DirtyState, error) {
	raw, err := hostlock.ReadStateBytes(path)
	if err != nil || raw == nil {
		return nil, err
	}
	if st, parseErr := hostlock.ParseState(raw); parseErr == nil {
		return dirtyStateFromHostlock(st), nil
	}
	return readCompatDirtyState(raw)
}

func dirtyStateFromHostlock(st *hostlock.State) *DirtyState {
	if st == nil || !st.Dirty {
		return nil
	}
	out := &DirtyState{
		DirtyToken:        st.DirtyToken,
		RunID:             st.RunID,
		Kind:              st.Kind,
		ServerPID:         st.ServerPID,
		ProcessStartTicks: st.ProcessStartTicks,
	}
	if st.LocalService != nil {
		svc := st.LocalService.Service
		out.LocalProcesses = make([]DirtyProcess, 0, 1+len(svc.Workers))
		out.LocalProcesses = append(out.LocalProcesses, DirtyProcess{PID: svc.PID, StartTicks: svc.StartTicks})
		for _, w := range svc.Workers {
			out.LocalProcesses = append(out.LocalProcesses, DirtyProcess{PID: w.PID, StartTicks: w.StartTicks})
		}
	}
	return out
}

// readCompatDirtyState preserves legacy partial dirty-marker reads while failing closed on
// unsupported future schema versions and still enforcing strict JSON and local_service checks.
func readCompatDirtyState(raw []byte) (*DirtyState, error) {
	obj, err := hostlock.DecodeRawState(raw)
	if err != nil {
		return nil, err
	}
	ver, ok := strictIntField(obj["schema_version"])
	if !ok || ver < 1 {
		return nil, errors.New("invalid host marker")
	}
	if ver > hostlock.SchemaVersion {
		return nil, errors.New("unsupported host marker schema_version")
	}
	dirty, ok := obj["dirty"].(bool)
	if !ok {
		return nil, errors.New("invalid host marker")
	}
	if !dirty {
		return nil, nil
	}
	runID, _ := obj["run_id"].(string)
	kind, _ := obj["kind"].(string)
	if runID == "" || kind == "" {
		return nil, errors.New("invalid host marker")
	}
	tok, _ := obj["dirty_token"].(string)
	pid, _ := strictIntField(obj["server_pid"])
	ticks, _ := strictIntField(obj["process_start_ticks"])
	out := &DirtyState{
		DirtyToken:        tok,
		RunID:             runID,
		Kind:              kind,
		ServerPID:         pid,
		ProcessStartTicks: ticks,
	}
	if rawLocal, exists := obj["local_service"]; exists && rawLocal != nil {
		procs, err := parseCompatLocalProcesses(rawLocal)
		if err != nil {
			return nil, err
		}
		out.LocalProcesses = procs
	}
	return out, nil
}

func parseCompatLocalProcesses(raw any) ([]DirtyProcess, error) {
	local, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("invalid local service marker")
	}
	svc, ok := local["service"].(map[string]any)
	if !ok {
		return nil, errors.New("invalid local service marker")
	}
	mainProc, ok := parseCompatProcess(svc)
	workers, okW := svc["workers"].([]any)
	if !ok || !okW {
		return nil, errors.New("invalid local service marker")
	}
	procs := make([]DirtyProcess, 0, 1+len(workers))
	procs = append(procs, mainProc)
	for _, item := range workers {
		wObj, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("invalid local worker marker")
		}
		wp, ok := parseCompatProcess(wObj)
		if !ok {
			return nil, errors.New("invalid local worker marker")
		}
		procs = append(procs, wp)
	}
	return procs, nil
}

func parseCompatProcess(obj map[string]any) (DirtyProcess, bool) {
	pid, okP := strictIntField(obj["pid"])
	ticks, okT := strictIntField(obj["start_ticks"])
	if !okP || !okT || pid <= 0 || ticks <= 0 {
		return DirtyProcess{}, false
	}
	return DirtyProcess{PID: pid, StartTicks: ticks}, true
}

func strictIntField(v any) (int64, bool) {
	num, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(string(num), 10, 64)
	return n, err == nil
}

func RunStatus(sealed bool, completeness, stopReason string, dirty bool) string {
	if dirty {
		return "dirty"
	}
	if stopReason == "user_cancelled" {
		return "cancelled"
	}
	if !sealed || completeness != "complete" {
		return "partial"
	}
	return "complete"
}
