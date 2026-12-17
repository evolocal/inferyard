package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"strings"
	"time"
)

func validSweepID(id string) bool {
	return id != "" && strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}

func realEntry(path string, wantDir bool) bool {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	return info.IsDir() == wantDir && (wantDir || info.Mode().IsRegular())
}

func validSweepSmokeMinPassRate(rate float64) bool {
	return !math.IsNaN(rate) && !math.IsInf(rate, 0) && rate >= 0 && rate <= 1
}

func validSweepItem(it SweepItem) bool {
	switch it.Status {
	case SweepItemPending, SweepItemExcluded, SweepItemRunning, SweepItemDone, SweepItemFailed, SweepItemSkipped, SweepItemSmokeBlocked:
	default:
		return false
	}
	r := it.Request
	return !r.LANAccess && r.Port == 0 && r.PresetName == "" &&
		validateStoredSweepRequest(r) == nil && validateEngineArgsCredentials(it.Params.ExtraArgs) == nil &&
		validateEngineArgsCredentials(it.Command) == nil
}

func validSweepRecord(rec SweepRecord, id string) bool {
	switch rec.State {
	case SweepStateRunning, SweepStateInterrupted, SweepStateCompleted, SweepStateCancelled:
	default:
		return false
	}
	if !validSweepSmokeMinPassRate(rec.SmokeMinPassRate) {
		return false
	}
	if !rec.SmokeEnabled && rec.SmokeMinPassRate != 0 {
		return false
	}
	_, createdErr := time.Parse(time.RFC3339Nano, rec.CreatedAt)
	hw := bytes.TrimSpace(rec.Hardware.Hardware)
	if rec.SchemaVersion != sweepSchemaVersion || rec.ID != id || createdErr != nil || len(rec.Items) == 0 ||
		validateStoredSweepRequest(rec.Base) != nil || len(hw) == 0 || hw[0] != '{' || !json.Valid(hw) {
		return false
	}
	switch rec.Mode {
	case "":
	case SweepModeCombo:
		if c := rec.Combo; c == nil || len(c.Engines) == 0 || len(c.Models) == 0 || c.PromoteK <= 0 {
			return false
		}
	default:
		return false
	}
	for _, it := range rec.Items {
		if !validSweepItem(it) {
			return false
		}
	}
	if r := rec.Recommendation; r != nil && r.Index != nil {
		if _, ok := rec.ItemByIndex(*r.Index); !ok {
			return false
		}
	}
	return true
}

func extractHardware(snapshot json.RawMessage) json.RawMessage {
	var doc struct {
		Hardware json.RawMessage `json:"hardware"`
	}
	if json.Unmarshal(snapshot, &doc) != nil || len(bytes.TrimSpace(doc.Hardware)) == 0 || bytes.Equal(bytes.TrimSpace(doc.Hardware), []byte("null")) {
		return nil
	}
	return doc.Hardware
}

func sweepContextError(ctx context.Context) *ApiError {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return Err("device_check_timeout")
	}
	return Err("cancelled")
}

func isRefreshInProgress(apiErr *ApiError) bool {
	return apiErr != nil && apiErr.Code == "conflict" && apiErr.Details["reason"] == "refresh_in_progress"
}
