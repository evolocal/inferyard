package progress

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"inferyard/internal/contracts/canonicaljson"
)

// WorkspaceProgress is the strongly typed progress_version=2 document returned by InspectWorkspaceTyped.
type WorkspaceProgress struct {
	Kind                 string            `json:"kind"`
	ProgressVersion      int               `json:"progress_version"`
	Workspace            string            `json:"workspace"`
	DevicePreflight      ProgressPreflight `json:"device_preflight"`
	Bundles              []BundleProgress  `json:"bundles"`
	Report               ProgressReport    `json:"report"`
	NextAction           string            `json:"next_action"`
	NextCommand          *string           `json:"next_command"`
	DefaultScopeComplete bool              `json:"default_scope_complete"`
}

type ProgressPreflight struct {
	Status string  `json:"status"`
	Path   *string `json:"path"`
}

type ProgressRun struct {
	Path     string `json:"path"`
	Complete bool   `json:"complete"`
	Sealed   bool   `json:"sealed"`
}

type BundleProgress struct {
	Bundle        string          `json:"bundle"`
	DisplayName   json.RawMessage `json:"display_name,omitempty"`
	Description   json.RawMessage `json:"description,omitempty"`
	Phase         string          `json:"phase"`
	CandidatePath *string         `json:"candidate_path"`
	BoundPath     *string         `json:"bound_path"`
	Runs          []ProgressRun   `json:"runs"`
	NextAction    string          `json:"next_action"`
	NextCommand   *string         `json:"next_command"`
	BlockedReason *string         `json:"blocked_reason"`
}

type ProgressReport struct {
	Status string   `json:"status"`
	Path   *string  `json:"path"`
	Runs   []string `json:"runs"`
}

// InspectWorkspaceTyped inspects an initialized workspace and returns a validated
// strongly typed WorkspaceProgress directly in-process with zero JSON round-trips.
func InspectWorkspaceTyped(ctx context.Context, opts InspectOptions) (WorkspaceProgress, error) {
	doc, err := InspectWorkspace(ctx, opts)
	if err != nil {
		return WorkspaceProgress{}, err
	}
	return workspaceProgressFromMap(doc)
}

func progressOptString(v any) (*string, bool) {
	if v == nil {
		return nil, true
	}
	s, ok := v.(string)
	if !ok {
		return nil, false
	}
	return &s, true
}

func progressStringSlice(v any) ([]string, bool) {
	switch items := v.(type) {
	case []string:
		if items == nil {
			return nil, false
		}
		return append([]string(nil), items...), true
	case []any:
		if items == nil {
			return nil, false
		}
		out := make([]string, 0, len(items))
		for _, item := range items {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func progressLocalizedRaw(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		return append(json.RawMessage(nil), raw...), nil
	}
	encoded, err := canonicaljson.Marshal(v, canonicaljson.Options{})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(encoded), nil
}

func workspaceProgressFromMap(doc map[string]any) (WorkspaceProgress, error) {
	if doc == nil {
		return WorkspaceProgress{}, errors.New("invalid progress document")
	}
	kind, _ := doc["kind"].(string)
	ws, _ := doc["workspace"].(string)
	action, _ := doc["next_action"].(string)
	nextCmd, okCmd := progressOptString(doc["next_command"])
	defComplete, okDef := doc["default_scope_complete"].(bool)
	var ver int
	switch v := doc["progress_version"].(type) {
	case int:
		ver = v
	case int64:
		ver = int(v)
	}
	if kind != "progress" || ver != ProgressVersion || ws == "" || !okCmd || !okDef ||
		!slices.Contains([]string{"device_check", "prepare_candidate", "bind", "freeze_plan", "run", "speed_results", "report", "done"}, action) {
		return WorkspaceProgress{}, errors.New("invalid progress header")
	}
	preMap, okPre := doc["device_preflight"].(map[string]any)
	repMap, okRep := doc["report"].(map[string]any)
	if !okPre || !okRep {
		return WorkspaceProgress{}, errors.New("invalid progress state")
	}
	preStatus, _ := preMap["status"].(string)
	prePath, okPrePath := progressOptString(preMap["path"])
	repStatus, _ := repMap["status"].(string)
	repPath, okRepPath := progressOptString(repMap["path"])
	repRuns, okRepRuns := progressStringSlice(repMap["runs"])
	if !okPrePath || !okRepPath || !okRepRuns ||
		!slices.Contains([]string{"ok", "missing"}, preStatus) ||
		!slices.Contains([]string{"missing", "present"}, repStatus) {
		return WorkspaceProgress{}, errors.New("invalid progress state")
	}
	out := WorkspaceProgress{
		Kind:                 kind,
		ProgressVersion:      ver,
		Workspace:            ws,
		DevicePreflight:      ProgressPreflight{Status: preStatus, Path: prePath},
		Report:               ProgressReport{Status: repStatus, Path: repPath, Runs: repRuns},
		NextAction:           action,
		NextCommand:          nextCmd,
		DefaultScopeComplete: defComplete,
	}
	switch out.NextAction {
	case "report":
		if out.Report.Status != "missing" || out.Report.Path != nil || len(out.Report.Runs) != 0 || out.DefaultScopeComplete {
			return WorkspaceProgress{}, errors.New("invalid progress state")
		}
	case "done":
		if out.Report.Status != "present" || out.Report.Path == nil || *out.Report.Path == "" || out.NextCommand != nil || !out.DefaultScopeComplete {
			return WorkspaceProgress{}, errors.New("invalid progress state")
		}
	default:
		if out.DefaultScopeComplete {
			return WorkspaceProgress{}, errors.New("invalid progress state")
		}
	}
	rawBundles, okB := doc["bundles"].([]map[string]any)
	if !okB || rawBundles == nil {
		return WorkspaceProgress{}, errors.New("bundles must be an array")
	}
	out.Bundles = make([]BundleProgress, 0, len(rawBundles))
	for _, bm := range rawBundles {
		bp, err := bundleProgressFromMap(bm)
		if err != nil {
			return WorkspaceProgress{}, err
		}
		out.Bundles = append(out.Bundles, bp)
	}
	return out, nil
}

func bundleProgressFromMap(m map[string]any) (BundleProgress, error) {
	bundleName, _ := m["bundle"].(string)
	phase, _ := m["phase"].(string)
	nextAction, _ := m["next_action"].(string)
	candPath, okCand := progressOptString(m["candidate_path"])
	boundPath, okBound := progressOptString(m["bound_path"])
	nextCmd, okCmd := progressOptString(m["next_command"])
	blocked, okBlk := progressOptString(m["blocked_reason"])
	rawRuns, okRuns := m["runs"].([]map[string]any)
	if bundleName == "" || !okCand || !okBound || !okCmd || !okBlk || !okRuns || rawRuns == nil ||
		!slices.Contains([]string{"preflight_missing", "candidate_missing", "bound_missing", "plan_missing", "run_missing", "run_incomplete", "run_complete", "results_available"}, phase) ||
		!slices.Contains([]string{"device_check", "prepare_candidate", "bind", "freeze_plan", "run", "resume", "speed_results", "none"}, nextAction) {
		return BundleProgress{}, errors.New("invalid bundle progress")
	}
	runs := make([]ProgressRun, 0, len(rawRuns))
	for _, rm := range rawRuns {
		rp, _ := rm["path"].(string)
		comp, okC := rm["complete"].(bool)
		sealed, okS := rm["sealed"].(bool)
		if rp == "" || !okC || !okS {
			return BundleProgress{}, errors.New("invalid run progress")
		}
		runs = append(runs, ProgressRun{Path: rp, Complete: comp, Sealed: sealed})
	}
	dispRaw, err := progressLocalizedRaw(m["display_name"])
	if err != nil {
		return BundleProgress{}, err
	}
	descRaw, err := progressLocalizedRaw(m["description"])
	if err != nil {
		return BundleProgress{}, err
	}
	return BundleProgress{
		Bundle:        bundleName,
		DisplayName:   dispRaw,
		Description:   descRaw,
		Phase:         phase,
		CandidatePath: candPath,
		BoundPath:     boundPath,
		Runs:          runs,
		NextAction:    nextAction,
		NextCommand:   nextCmd,
		BlockedReason: blocked,
	}, nil
}
