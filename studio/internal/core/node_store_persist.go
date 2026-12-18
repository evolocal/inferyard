package core

import (
	"context"
	"os"
	"sort"
	"time"
)

const nodePersistDebounce = 150 * time.Millisecond

func loadNodeStoreFromStudioDB(s *Service, legacyPath string) (map[string]NodeRecord, string, error) {
	hasLegacy := false
	if legacyPath != "" {
		if info, err := os.Lstat(legacyPath); err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			hasLegacy = true
		}
	}
	sdb, err := s.studioDB(hasLegacy)
	if err != nil {
		if hasLegacy {
			return loadNodeStore(legacyPath)
		}
		return map[string]NodeRecord{}, "", nil
	}
	if sdb == nil {
		return map[string]NodeRecord{}, "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if hasLegacy {
		if done, ok, mErr := sdb.getMeta(ctx, "migrated:remote_nodes"); mErr == nil && (!ok || done != "1") {
			legacyRecs, legacyLocal, lErr := loadNodeStore(legacyPath)
			if lErr == nil {
				curRecs, curLocal, _ := sdb.loadRemoteNodes(ctx)
				for id, rec := range legacyRecs {
					if _, exists := curRecs[id]; !exists {
						curRecs[id] = rec
					}
				}
				if curLocal == "" {
					curLocal = legacyLocal
				}
				merged := make([]NodeRecord, 0, len(curRecs))
				for _, r := range curRecs {
					merged = append(merged, r)
				}
				sort.Slice(merged, func(i, j int) bool { return merged[i].NodeID < merged[j].NodeID })
				if sErr := sdb.saveRemoteNodes(ctx, merged, curLocal); sErr == nil {
					_ = sdb.setMeta(ctx, "migrated:remote_nodes", "1")
				}
			}
		}
	}
	return sdb.loadRemoteNodes(ctx)
}

func (m *NodeManager) snapshotNodesLocked() (uint64, []NodeRecord, string) {
	records := make([]NodeRecord, 0, len(m.records))
	for _, r := range m.records {
		records = append(records, r)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].NodeID < records[j].NodeID })
	m.persistGen++
	return m.persistGen, records, m.localDisplayName
}

func (m *NodeManager) writeNodesToDB(gen uint64, records []NodeRecord, localDisplayName string) error {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	if gen < m.writtenGen {
		return nil
	}
	sdb, err := m.service.studioDB(true)
	if err != nil {
		return err
	}
	if sdb == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sdb.saveRemoteNodes(ctx, records, localDisplayName); err != nil {
		return err
	}
	m.writtenGen = gen
	return nil
}

func (m *NodeManager) schedulePersistLocked() {
	m.persistDirty = true
	if m.persistWake != nil {
		select {
		case m.persistWake <- struct{}{}:
		default:
		}
	}
}

func (m *NodeManager) flushPendingPersist() {
	m.mu.Lock()
	if !m.persistDirty {
		m.mu.Unlock()
		return
	}
	gen, records, localName := m.snapshotNodesLocked()
	m.persistDirty = false
	m.mu.Unlock()
	_ = m.writeNodesToDB(gen, records, localName)
}

func (m *NodeManager) runPersistLoop() {
	var timer *time.Timer
	var timerCh <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
		m.flushPendingPersist()
	}()
	for {
		select {
		case <-m.done:
			return
		case <-m.service.ctx.Done():
			return
		case <-m.persistWake:
			if timer == nil {
				timer = time.NewTimer(nodePersistDebounce)
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(nodePersistDebounce)
			}
			timerCh = timer.C
		case <-timerCh:
			timerCh = nil
			m.flushPendingPersist()
		}
	}
}
