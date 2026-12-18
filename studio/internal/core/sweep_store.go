package core

import (
	"context"
	"encoding/json"
	"errors"
	"inferyard/internal/store"
	"inferyard/internal/tuning"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"time"
)

const (
	sweepSchemaVersion    = 1
	SweepBundle           = "zh-core"
	SweepStateRunning     = "running"
	SweepStateInterrupted = "interrupted"
	SweepStateCompleted   = "completed"
	SweepStateCancelled   = "cancelled"
	SweepItemRunning      = "running"
	SweepItemDone         = "done"
	SweepItemFailed       = "failed"
	SweepItemSkipped      = "skipped"
	SweepItemSmokeBlocked = "smoke_blocked"
	SweepModeCombo        = "combo"
	sweepComboRound       = 1
)

type SweepHardware struct {
	Hardware       json.RawMessage   `json:"hardware"`
	CapturedAt     string            `json:"captured_at"`
	OS             string            `json:"os"`
	Arch           string            `json:"arch"`
	EngineVersion  string            `json:"engine_version,omitempty"`
	EngineVersions map[string]string `json:"engine_versions,omitempty"`
}

type SweepItem struct {
	SweepPlanItem
	Command       []string              `json:"command,omitempty"`
	Round         int                   `json:"round"`
	Parent        *int                  `json:"parent,omitempty"`
	ServiceID     string                `json:"service_id,omitempty"`
	TaskID        string                `json:"task_id,omitempty"`
	RunID         string                `json:"run_id,omitempty"`
	RunPath       string                `json:"run_path,omitempty"`
	PriorTaskIDs  []string              `json:"prior_task_ids,omitempty"`
	PriorRunIDs   []string              `json:"prior_run_ids,omitempty"`
	PriorRunPaths []string              `json:"prior_run_paths,omitempty"`
	ReportPath           string                `json:"report_path,omitempty"`
	Metrics              *ReportCompareMetrics `json:"metrics,omitempty"`
	SmokeTaskID          string                `json:"smoke_task_id,omitempty"`
	SmokeRunID           string                `json:"smoke_run_id,omitempty"`
	SmokeRunPath         string                `json:"smoke_run_path,omitempty"`
	SmokeReportPath      string                `json:"smoke_report_path,omitempty"`
	SmokeMetrics         *ReportCompareMetrics `json:"smoke_metrics,omitempty"`
	SmokePassed          bool                  `json:"smoke_passed,omitempty"`
	SmokeReason          string                `json:"smoke_reason,omitempty"`
	Exclusivity          string                `json:"exclusivity,omitempty"`
	Lossy                bool                  `json:"lossy,omitempty"`
	LossyReasons         []string              `json:"lossy_reasons,omitempty"`
	ParamMismatchCount   int                   `json:"param_mismatch_count,omitempty"`
	ParamUnverifiedCount int                   `json:"param_unverified_count,omitempty"`
	NoiseStatus          string                `json:"noise_status,omitempty"`
	NoiseReasons         []string              `json:"noise_reasons,omitempty"`
	PairedFlips          *tuning.PairedFlips   `json:"paired_flips,omitempty"`
	Error                *ApiError             `json:"error,omitempty"`
	LogTail       []string              `json:"log_tail,omitempty"`
	StartedAt     string                `json:"started_at,omitempty"`
	FinishedAt    string                `json:"finished_at,omitempty"`
}

type SweepRecord struct {
	SchemaVersion  int                    `json:"schema_version"`
	ID             string                 `json:"id"`
	NodeID         string                 `json:"node_id"`
	State          string                 `json:"state"`
	CreatedAt      string                 `json:"created_at"`
	UpdatedAt      string                 `json:"updated_at"`
	Family         string                 `json:"family"`
	Base           StandaloneStartRequest `json:"base"`
	Axes           []SweepAxis            `json:"axes"`
	Bundle           string                 `json:"bundle"`
	ReasoningMode    string                 `json:"reasoning_mode,omitempty"`
	SpeedFloorTPS    float64                `json:"speed_floor_tps"`
	SmokeEnabled     bool                   `json:"smoke_enabled,omitempty"`
	SmokeMinPassRate float64                `json:"smoke_min_pass_rate,omitempty"`
	Hardware         SweepHardware          `json:"hardware"`
	Items          []SweepItem            `json:"items"`
	Mode           string                 `json:"mode,omitempty"`
	Combo          *SweepCombo            `json:"combo,omitempty"`
	Recommendation *SweepRecommendation   `json:"recommendation,omitempty"`
}

type SweepCombo struct {
	Engines             []string          `json:"engines"`
	Models              []string          `json:"models"`
	ContextSize         int64             `json:"context_size"`
	PromoteK            int               `json:"promote_k"`
	TieQuestions        int               `json:"tie_questions"`
	Round2Axes          []SweepFamilyAxes `json:"round2_axes,omitempty"`
	Promoted            []int             `json:"promoted,omitempty"`
	PromotedAt          string            `json:"promoted_at,omitempty"`
	PromotedSpeedMetric string            `json:"promoted_speed_metric,omitempty"`
}

type SweepFamilyAxes struct {
	Family string      `json:"family"`
	Axes   []SweepAxis `json:"axes"`
}

func (rec SweepRecord) IsCombo() bool { return rec.Mode == SweepModeCombo && rec.Combo != nil }

func (c *SweepCombo) round2Axes(family string) []SweepAxis {
	for _, fa := range c.Round2Axes {
		if fa.Family == family {
			return fa.Axes
		}
	}
	return nil
}

func retryWindows(fn func() (stop bool, err error)) error {
	attempts := 1
	if runtime.GOOS == "windows" {
		attempts = 6
	}
	var err error
	for i := range attempts {
		var stop bool
		if stop, err = fn(); stop || err == nil {
			return err
		}
		if i+1 < attempts {
			time.Sleep(time.Duration(i+1) * 5 * time.Millisecond)
		}
	}
	return err
}

func renameRetryWindows(oldPath, newPath string) error {
	return retryWindows(func() (bool, error) {
		err := os.Rename(oldPath, newPath)
		return err == nil, err
	})
}

func readFileRetryWindows(path string) ([]byte, error) {
	var raw []byte
	err := retryWindows(func() (bool, error) {
		var e error
		raw, e = os.ReadFile(path)
		return e == nil || errors.Is(e, os.ErrNotExist), e
	})
	return raw, err
}

func (s *Service) writeSweepFile(dir, path string, raw []byte) *ApiError {
	s.sweepIOMu.Lock()
	defer s.sweepIOMu.Unlock()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Err("io_error")
	}
	if err := writeFileAtomic(dir, path, raw, 0o644); err != nil {
		return Err("io_error")
	}
	s.evictSweepCache(path)
	return nil
}

func (s *Service) readSweepRecord(path, id string) (SweepRecord, *ApiError) {
	return s.readSweepRecordCached(path, id)
}

func (s *Service) sweepsWorkspace() (string, *ApiError) {
	if root := workspaceRoot(s.userSettings()); root != nil && *root != "" {
		return *root, nil
	}
	return "", Conflict("settings_incomplete")
}

func (s *Service) sweepsRootDir() (string, string, *ApiError) {
	ws, apiErr := s.sweepsWorkspace()
	if apiErr != nil {
		return "", "", apiErr
	}
	canonWs, err := canonical(ws)
	if err != nil {
		return "", "", Err("invalid_input")
	}
	root := filepath.Join(canonWs, "sweeps")
	if !realEntry(root, true) {
		return "", "", Err("invalid_input")
	}
	return canonWs, root, nil
}

func (s *Service) sweepPath(id string) (string, *ApiError) {
	if !validSweepID(id) {
		return "", Err("invalid_input")
	}
	canonWs, root, apiErr := s.sweepsRootDir()
	if apiErr != nil {
		return "", apiErr
	}
	dir := filepath.Join(root, id)
	path := filepath.Join(dir, "sweep.json")
	if !realEntry(dir, true) || !realEntry(path, false) {
		return "", Err("invalid_input")
	}
	if resolved, err := Resolve(canonWs, filepath.Join("sweeps", id, "sweep.json")); err != nil || resolved != path {
		return "", Err("invalid_input")
	}
	return path, nil
}

func (rec SweepRecord) ItemByIndex(idx int) (SweepItem, bool) {
	for _, it := range rec.Items {
		if it.Index == idx {
			return it, true
		}
	}
	return SweepItem{}, false
}

func (s *Service) LoadSweep(id string) (SweepRecord, *ApiError) { return s.loadSweep(id, true) }

func (s *Service) loadSweep(id string, backfillMetrics bool) (SweepRecord, *ApiError) {
	return s.loadSweepInterleaved(id, backfillMetrics, nil)
}

func (s *Service) loadSweepInterleaved(id string, backfillMetrics bool, interleave func()) (SweepRecord, *ApiError) {
	if !validSweepID(id) {
		return SweepRecord{}, Err("invalid_input")
	}
	if _, _, apiErr := s.sweepsRootDir(); apiErr != nil {
		return SweepRecord{}, apiErr
	}
	wasActive := s.ActiveSweepID() == id
	rec, apiErr := s.readSweepByID(id)
	if apiErr != nil {
		return SweepRecord{}, apiErr
	}
	if interleave != nil {
		interleave()
	}
	if rec.State == SweepStateRunning && s.ActiveSweepID() != id {
		if wasActive {
			if reread, err := s.readSweepByID(id); err == nil {
				rec = reread
			}
		}
		if rec.State == SweepStateRunning && s.ActiveSweepID() != id {
			rec.State = SweepStateInterrupted
		}
	}
	if backfillMetrics {
		s.backfillSweepQualityComplete(&rec)
	}
	return rec, nil
}

func (s *Service) loadSweepAtPath(path, id string, backfillMetrics bool, interleave func()) (SweepRecord, *ApiError) {
	wasActive := s.ActiveSweepID() == id
	rec, apiErr := s.readSweepRecord(path, id)
	if apiErr != nil {
		return SweepRecord{}, apiErr
	}
	if interleave != nil {
		interleave()
	}
	if rec.State == SweepStateRunning && s.ActiveSweepID() != id {
		if wasActive {
			if reread, err := s.readSweepRecord(path, id); err == nil {
				rec = reread
			}
		}
		if rec.State == SweepStateRunning && s.ActiveSweepID() != id {
			rec.State = SweepStateInterrupted
		}
	}
	if backfillMetrics {
		s.backfillSweepQualityComplete(&rec)
	}
	return rec, nil
}

func (s *Service) ListSweepsStatus() ([]SweepRecord, int, *ApiError) {
	_, root, apiErr := s.sweepsRootDir()
	if apiErr != nil {
		return nil, 0, apiErr
	}
	type listedSweep struct {
		rec     SweepRecord
		created time.Time
	}
	seen := map[string]bool{}
	listed, skipped := make([]listedSweep, 0, 8), 0

	if wdb, _, err := s.workspaceDB(false); err == nil && wdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rows, qErr := wdb.ListSweeps(ctx, store.Budget{MaxRows: 10000})
		cancel()
		if qErr != nil {
			return nil, 0, Err("io_error")
		}
		for _, row := range rows {
			seen[row.Header.SweepID] = true
			rec, decErr := decodeSweepRows(row.Header, row.Items)
			if decErr != nil {
				skipped++
				log.Printf("sweep list: skip %s: %s", row.Header.SweepID, decErr.Code)
				continue
			}
			if rec.State == SweepStateRunning && s.ActiveSweepID() != rec.ID {
				rec.State = SweepStateInterrupted
			}
			t, _ := time.Parse(time.RFC3339Nano, rec.CreatedAt)
			listed = append(listed, listedSweep{rec: rec, created: t})
		}
	}

	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, 0, Err("io_error")
	}
	for _, e := range entries {
		if !e.IsDir() || !validSweepID(e.Name()) || seen[e.Name()] {
			continue
		}
		dir := filepath.Join(root, e.Name())
		path := filepath.Join(dir, "sweep.json")
		if !realEntry(dir, true) || !realEntry(path, false) {
			skipped++
			log.Printf("sweep list: skip %s: invalid_input", e.Name())
			continue
		}
		rec, apiErr := s.loadSweepAtPath(path, e.Name(), false, nil)
		if apiErr != nil {
			skipped++
			log.Printf("sweep list: skip %s: %s", e.Name(), apiErr.Code)
			continue
		}
		t, _ := time.Parse(time.RFC3339Nano, rec.CreatedAt)
		listed = append(listed, listedSweep{rec: rec, created: t})
	}
	sort.SliceStable(listed, func(i, j int) bool { return listed[i].created.After(listed[j].created) })
	out := make([]SweepRecord, len(listed))
	for i, item := range listed {
		out[i] = item.rec
	}
	return out, skipped, nil
}

func (s *Service) subscribeBusWake() (<-chan struct{}, func()) {
	if s != nil && s.Bus != nil {
		wake, unsub, _ := s.Bus.Subscribe()
		return wake, unsub
	}
	return nil, func() {}
}

func (s *Service) captureSweepHardware(ctx context.Context, engineNames []string, after time.Time) (SweepHardware, *ApiError) {
	if ctx.Err() != nil {
		return SweepHardware{}, sweepContextError(ctx)
	}
	versions, ok := sweepLocalEngineVersions(s.registry(), engineNames)
	if !ok {
		return SweepHardware{}, Err("not_found")
	}
	if _, apiErr := s.awaitDeviceRefresh(ctx); apiErr != nil {
		return SweepHardware{}, apiErr
	}
	if ctx.Err() != nil {
		return SweepHardware{}, sweepContextError(ctx)
	}
	if apiErr := s.RefreshDevice(); apiErr != nil && !isRefreshInProgress(apiErr) {
		return SweepHardware{}, apiErr
	}
	device, apiErr := s.awaitDeviceRefresh(ctx)
	if apiErr != nil {
		return SweepHardware{}, apiErr
	}
	if device.LastError != nil {
		return SweepHardware{}, device.LastError
	}
	hw := extractHardware(device.Snapshot)
	if hw == nil || device.CapturedAt == nil {
		return SweepHardware{}, Err("device_check_unavailable")
	}
	if at, err := time.Parse(time.RFC3339Nano, *device.CapturedAt); err != nil || at.Before(after) {
		return SweepHardware{}, Err("device_check_unavailable")
	}
	return buildSweepHardware(hw, *device.CapturedAt, runtime.GOOS, runtime.GOARCH, engineNames, versions), nil
}

func (s *Service) awaitDeviceRefresh(ctx context.Context) (DeviceResponse, *ApiError) {
	wake, unsub := s.subscribeBusWake()
	defer unsub()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return DeviceResponse{}, sweepContextError(ctx)
		}
		if device := s.Device(); !device.Refreshing {
			return device, nil
		}
		select {
		case <-ctx.Done():
			return DeviceResponse{}, sweepContextError(ctx)
		case <-wake:
		case <-ticker.C:
		}
	}
}
