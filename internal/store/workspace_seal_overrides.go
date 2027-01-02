package store

import (
	"bytes"
	"maps"

	"inferyard/internal/contracts/canonicaljson"
)

func sameOrEnrichedSealedRun(existing, merged RunRecord) (bool, bool) {
	normalizeRunDefaults(&existing)
	normalizeRunDefaults(&merged)
	if existing.MemoryOverride && !merged.MemoryOverride {
		return false, false
	}
	memEnriched := !existing.MemoryOverride && merged.MemoryOverride
	cfgOK, cfgEnriched := sameOrMonotonicConfigOverrides(existing.ConfigSnapshotJSON, merged.ConfigSnapshotJSON)
	if !cfgOK {
		return false, false
	}
	a, b := existing, merged
	a.ConfigSnapshotJSON, b.ConfigSnapshotJSON = "", ""
	a.MemoryOverride, b.MemoryOverride = false, false
	if !sameRunContent(a, b) {
		return false, false
	}
	return true, memEnriched || cfgEnriched
}

func sameOrMonotonicConfigOverrides(existingJSON, mergedJSON string) (bool, bool) {
	if existingJSON == mergedJSON {
		return true, false
	}
	exMap, ok := parseCompactConfigMap(existingJSON)
	if !ok {
		return false, false
	}
	mgMap, ok := parseCompactConfigMap(mergedJSON)
	if !ok {
		return false, false
	}
	enriched := false
	for _, key := range []string{"security_override", "memory_override"} {
		exVal, exHas := exMap[key]
		mgVal, mgHas := mgMap[key]
		exTrue, exBool := exVal.(bool)
		mgTrue, mgBool := mgVal.(bool)
		if (exHas && (!exBool || !exTrue)) || (mgHas && (!mgBool || !mgTrue)) {
			return false, false
		}
		if exTrue && !mgTrue {
			return false, false
		}
		if !exTrue && mgTrue {
			enriched = true
		}
		delete(exMap, key)
		delete(mgMap, key)
	}
	exRest, err1 := canonicaljson.MarshalCompact(exMap)
	mgRest, err2 := canonicaljson.MarshalCompact(mgMap)
	if err1 != nil || err2 != nil || !bytes.Equal(exRest, mgRest) {
		return false, false
	}
	return true, enriched
}

func parseCompactConfigMap(raw string) (map[string]any, bool) {
	if raw == "" || raw == "{}" {
		return map[string]any{}, true
	}
	parsed, err := canonicaljson.ParseStrict([]byte(raw))
	if err != nil {
		return nil, false
	}
	m, ok := parsed.(map[string]any)
	if !ok {
		return nil, false
	}
	return maps.Clone(m), true
}
