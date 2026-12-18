package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/store"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (s *Service) ensureExclusivityMigratedLocked(ctx context.Context, wdb *store.WorkspaceDB, ws string) {
	if wdb == nil || ws == "" {
		return
	}
	legacyPath := filepath.Join(ws, exclusivitySidecarName)
	info, err := os.Lstat(legacyPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	if done, ok, err := wdb.GetMeta(ctx, "migrated:exclusivity"); err == nil && ok && done == "1" {
		return
	}
	legacy := readExclusivityStore(legacyPath)
	recs := make([]store.ExclusivityRecord, 0, len(legacy.Runs)+len(legacy.Reports))
	for id, st := range legacy.Runs {
		if !validExclusivityStatus(st) {
			continue
		}
		var detailsJSON string
		if st == ExclusivityExternal {
			if ev, ok := legacy.Details[id]; ok {
				if raw, err := json.Marshal(ev); err == nil {
					detailsJSON = string(raw)
				}
			}
		}
		recs = append(recs, store.ExclusivityRecord{Kind: "run", TargetID: id, Status: st, DetailsJSON: detailsJSON})
	}
	for id, st := range legacy.Reports {
		if !validExclusivityStatus(st) {
			continue
		}
		recs = append(recs, store.ExclusivityRecord{Kind: "report", TargetID: id, Status: st})
	}
	_ = wdb.ImportExclusivityIfAbsent(ctx, recs, "migrated:exclusivity")
}

func (s *Service) recordRunExclusivity(runID, status string) {
	s.recordRunExclusivityWithEvidence(runID, status, nil)
}

func (s *Service) recordRunExclusivityWithEvidence(runID, status string, evidence *ExclusivityEvidence) {
	id := strings.TrimSpace(runID)
	if id == "" || !validExclusivityStatus(status) {
		return
	}
	s.exclusivityMu.Lock()
	defer s.exclusivityMu.Unlock()
	wdb, ws, err := s.workspaceDB(true)
	if err != nil || wdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.ensureExclusivityMigratedLocked(ctx, wdb, ws)
	var detailsJSON string
	if status == ExclusivityExternal && evidence != nil {
		if raw, mErr := json.Marshal(cloneExclusivityEvidence(*evidence)); mErr == nil {
			detailsJSON = string(raw)
		}
	}
	_ = wdb.UpsertExclusivity(ctx, store.ExclusivityRecord{
		Kind:        "run",
		TargetID:    id,
		Status:      status,
		DetailsJSON: detailsJSON,
	})
	s.evictExclusivityCache()
}

func (s *Service) recordReportExclusivity(reportID string, runIDs []string) {
	id := strings.TrimSpace(reportID)
	if id == "" || len(runIDs) == 0 {
		return
	}
	cleaned := make([]string, 0, len(runIDs))
	for _, r := range runIDs {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	if len(cleaned) == 0 {
		return
	}
	s.exclusivityMu.Lock()
	defer s.exclusivityMu.Unlock()
	wdb, ws, err := s.workspaceDB(true)
	if err != nil || wdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.ensureExclusivityMigratedLocked(ctx, wdb, ws)
	runsMap, err := wdb.GetExclusivityStatuses(ctx, "run", cleaned)
	if err != nil {
		return
	}
	status := aggregateRunExclusivity(runsMap, cleaned)
	if status == ExclusivityUnknown {
		return
	}
	_ = wdb.UpsertExclusivity(ctx, store.ExclusivityRecord{
		Kind:     "report",
		TargetID: id,
		Status:   status,
	})
	s.evictExclusivityCache()
}

func (s *Service) loadExclusivityStore() exclusivityStore {
	s.exclusivityMu.Lock()
	defer s.exclusivityMu.Unlock()
	wdb, ws, err := s.workspaceDB(false)
	if err == nil && wdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.ensureExclusivityMigratedLocked(ctx, wdb, ws)
		recs, qErr := wdb.ListExclusivity(ctx, store.Budget{MaxRows: 100000})
		if qErr == nil {
			out := emptyExclusivityStore()
			for _, r := range recs {
				if !validExclusivityStatus(r.Status) {
					continue
				}
				switch r.Kind {
				case "run":
					out.Runs[r.TargetID] = r.Status
					if r.Status == ExclusivityExternal && r.DetailsJSON != "" {
						var ev ExclusivityEvidence
						if json.Unmarshal([]byte(r.DetailsJSON), &ev) == nil {
							out.Details[r.TargetID] = ev
						}
					}
				case "report":
					out.Reports[r.TargetID] = r.Status
				}
			}
			return out
		}
	}
	path := s.exclusivityFilePath()
	return s.readExclusivityStoreCachedLocked(path)
}
