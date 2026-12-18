package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/store"
	"time"
)

func encodeSweepRows(rec SweepRecord) (store.SweepRow, []store.SweepItemRow, error) {
	hdrCopy := rec
	hdrCopy.Items = nil
	hdrRaw, err := json.Marshal(hdrCopy)
	if err != nil {
		return store.SweepRow{}, nil, err
	}
	hdrRow := store.SweepRow{
		SweepID:       rec.ID,
		SchemaVersion: rec.SchemaVersion,
		NodeID:        rec.NodeID,
		State:         rec.State,
		Mode:          rec.Mode,
		Family:        rec.Family,
		Bundle:        rec.Bundle,
		CreatedAt:     rec.CreatedAt,
		UpdatedAt:     rec.UpdatedAt,
		HeaderJSON:    string(hdrRaw),
	}
	itemRows := make([]store.SweepItemRow, len(rec.Items))
	for i, it := range rec.Items {
		raw, err := json.Marshal(it)
		if err != nil {
			return store.SweepRow{}, nil, err
		}
		itemRows[i] = store.SweepItemRow{
			SweepID:   rec.ID,
			ItemIndex: it.Index,
			Round:     it.Round,
			Status:    it.Status,
			RunID:     it.RunID,
			ItemJSON:  string(raw),
			UpdatedAt: rec.UpdatedAt,
		}
	}
	return hdrRow, itemRows, nil
}

func decodeSweepRows(hdr store.SweepRow, itemRows []store.SweepItemRow) (SweepRecord, *ApiError) {
	var rec SweepRecord
	if json.Unmarshal([]byte(hdr.HeaderJSON), &rec) != nil {
		return SweepRecord{}, Err("sweep_corrupt")
	}
	rec.Items = make([]SweepItem, 0, len(itemRows))
	for _, row := range itemRows {
		var it SweepItem
		if json.Unmarshal([]byte(row.ItemJSON), &it) != nil {
			return SweepRecord{}, Err("sweep_corrupt")
		}
		rec.Items = append(rec.Items, it)
	}
	if !validSweepRecord(rec, hdr.SweepID) {
		return SweepRecord{}, Err("sweep_corrupt")
	}
	if !rec.CanRecommend() {
		rec.Recommendation = nil
	}
	return rec, nil
}

func (s *Service) saveSweep(rec *SweepRecord) *ApiError {
	if rec == nil || !validSweepID(rec.ID) {
		return Err("invalid_input")
	}
	next := *rec
	next.SchemaVersion, next.UpdatedAt = sweepSchemaVersion, now()
	if !validSweepRecord(next, next.ID) {
		return Err("invalid_input")
	}
	if _, _, apiErr := s.sweepsRootDir(); apiErr != nil {
		return apiErr
	}
	hdrRow, itemRows, err := encodeSweepRows(next)
	if err != nil {
		return Err("internal_error")
	}
	s.sweepIOMu.Lock()
	wdb, _, dbErr := s.workspaceDB(true)
	if dbErr != nil || wdb == nil {
		s.sweepIOMu.Unlock()
		return Err("io_error")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	saveErr := wdb.SaveSweep(ctx, hdrRow, itemRows)
	cancel()
	s.sweepIOMu.Unlock()
	if saveErr != nil {
		return Err("io_error")
	}
	*rec = next
	if next.State == SweepStateCompleted {
		s.appendSweepLedger(next)
	}
	return nil
}

// saveSweepItem performs a single-row UPSERT in sweep_items without rewriting untouched items.
func (s *Service) saveSweepItem(rec *SweepRecord, it *SweepItem) *ApiError {
	if rec == nil || it == nil || !validSweepID(rec.ID) || !validSweepItem(*it) {
		return Err("invalid_input")
	}
	if _, _, apiErr := s.sweepsRootDir(); apiErr != nil {
		return apiErr
	}
	raw, err := json.Marshal(*it)
	if err != nil {
		return Err("internal_error")
	}
	updatedAt := now()
	itemRow := store.SweepItemRow{
		SweepID:   rec.ID,
		ItemIndex: it.Index,
		Round:     it.Round,
		Status:    it.Status,
		RunID:     it.RunID,
		ItemJSON:  string(raw),
		UpdatedAt: updatedAt,
	}
	s.sweepIOMu.Lock()
	wdb, _, dbErr := s.workspaceDB(true)
	if dbErr != nil || wdb == nil {
		s.sweepIOMu.Unlock()
		return Err("io_error")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	found, saveErr := wdb.UpsertSweepItem(ctx, rec.ID, updatedAt, itemRow)
	cancel()
	s.sweepIOMu.Unlock()
	if saveErr != nil {
		return Err("io_error")
	}
	if !found {
		return s.saveSweep(rec)
	}
	rec.UpdatedAt = updatedAt
	return nil
}

func (s *Service) readSweepByID(id string) (SweepRecord, *ApiError) {
	wdb, _, err := s.workspaceDB(false)
	if err == nil && wdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		hdr, items, found, qErr := wdb.GetSweep(ctx, id)
		cancel()
		if qErr != nil {
			return SweepRecord{}, Err("io_error")
		}
		if found {
			return decodeSweepRows(hdr, items)
		}
	}
	path, apiErr := s.sweepPath(id)
	if apiErr != nil {
		return SweepRecord{}, apiErr
	}
	return s.readSweepRecord(path, id)
}
