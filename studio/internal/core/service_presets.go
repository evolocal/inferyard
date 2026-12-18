package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"inferyard/internal/preparation"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type ServicePreset struct {
	NodeID        string   `json:"node_id,omitempty"`
	PresetName    string   `json:"preset_name,omitempty"`
	Model         string   `json:"model"`
	Engine        string   `json:"engine"`
	Port          int      `json:"port,omitempty"`
	LANAccess     bool     `json:"lan_access,omitempty"`
	ContextSize   int64    `json:"context_size"`
	GPULayers     *int     `json:"gpu_layers,omitempty"`
	Threads       *int     `json:"threads,omitempty"`
	ExtraArgs     []string `json:"extra_args,omitempty"`
	Formal        bool     `json:"formal,omitempty"`
	LastStartedAt string   `json:"last_started_at,omitempty"`
}

type servicePresetStore struct {
	Version int             `json:"version"`
	Presets []ServicePreset `json:"presets"`
}

type ServicePresetKey struct {
	Model, Engine, PresetName string
}

func normalizePresetNodeID(nodeID string) string {
	trimmed := strings.TrimSpace(nodeID)
	if trimmed == "" || trimmed == LocalNodeID {
		return ""
	}
	return trimmed
}

func (s *Service) presetsPath() string {
	if w := workspaceRoot(s.userSettings()); w != nil && *w != "" {
		return filepath.Join(*w, "service-presets.json")
	}
	if s.settingsPath != "" {
		return filepath.Join(filepath.Dir(s.settingsPath), "service-presets.json")
	}
	return ""
}

func resolveServicePresetsPath(path string) (string, bool, error) {
	if path == "" {
		return "", false, Err("io_error")
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return path, false, nil
	}
	if err != nil {
		return "", false, Err("io_error")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := Resolve(filepath.Dir(path), path)
		if err != nil {
			return "", false, Err("io_error")
		}
		if targetInfo, err := os.Stat(resolved); err != nil || !targetInfo.Mode().IsRegular() {
			return "", false, Err("io_error")
		}
		return resolved, true, nil
	}
	if !info.Mode().IsRegular() {
		return "", false, Err("io_error")
	}
	return path, true, nil
}

func loadServicePresets(path string, strictEntries bool) (string, []ServicePreset, error) {
	targetPath, exists, err := resolveServicePresetsPath(path)
	if err != nil || !exists {
		return targetPath, []ServicePreset{}, err
	}
	raw, err := os.ReadFile(targetPath)
	if err != nil {
		return "", nil, Err("io_error")
	}
	var store servicePresetStore
	if strictEntries {
		var rawObj map[string]json.RawMessage
		if json.Unmarshal(raw, &rawObj) != nil || rawObj == nil {
			return "", nil, Err("io_error")
		}
		if rawPresets, ok := rawObj["presets"]; !ok || string(bytes.TrimSpace(rawPresets)) == "null" {
			return "", nil, Err("io_error")
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		var trailing any
		if dec.Decode(&store) != nil || dec.Decode(&trailing) != io.EOF || store.Version != 1 {
			return "", nil, Err("io_error")
		}
	} else if json.Unmarshal(raw, &store) != nil {
		return "", nil, Err("io_error")
	}
	out := make([]ServicePreset, 0, len(store.Presets))
	for _, p := range store.Presets {
		p.Model, p.Engine = strings.TrimSpace(p.Model), strings.TrimSpace(p.Engine)
		if p.Model == "" || p.Engine == "" {
			if strictEntries {
				return "", nil, Err("io_error")
			}
			continue
		}
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastStartedAt > out[j].LastStartedAt })
	return targetPath, out, nil
}

func readServicePresetsFile(path string) []ServicePreset {
	if _, out, err := loadServicePresets(path, false); err == nil {
		return out
	}
	return []ServicePreset{}
}

func writeServicePresetsFile(path string, presets []ServicePreset) error {
	if path == "" {
		return Err("io_error")
	}
	sort.SliceStable(presets, func(i, j int) bool { return presets[i].LastStartedAt > presets[j].LastStartedAt })
	raw, err := json.MarshalIndent(servicePresetStore{Version: 1, Presets: presets}, "", "  ")
	if err != nil {
		return Err("io_error")
	}
	if err := writeFileAtomicPath(path, raw, 0o700, 0); err != nil {
		return Err("io_error")
	}
	return nil
}

func (s *Service) RecentServices() []ServicePreset { return s.RecentNodeServices(LocalNodeID) }

func normalizeServicePreset(preset ServicePreset) (ServicePreset, error) {
	preset.NodeID, preset.PresetName = normalizePresetNodeID(preset.NodeID), strings.TrimSpace(preset.PresetName)
	if len([]rune(preset.PresetName)) > 64 || strings.ContainsRune(preset.PresetName, 0) {
		return ServicePreset{}, Err("invalid_input")
	}
	preset.Model, preset.Engine = strings.TrimSpace(preset.Model), strings.TrimSpace(preset.Engine)
	if preset.Model == "" || preset.Engine == "" {
		return ServicePreset{}, Err("invalid_input")
	}
	cleaned, apiErr := validateServiceLaunchParams(preset.Port, preset.GPULayers, preset.Threads, preset.ExtraArgs)
	if apiErr != nil {
		return ServicePreset{}, apiErr
	}
	if preset.Formal {
		cleaned = preparation.StripFormalMLXStandaloneArgs(cleaned)
	}
	preset.LastStartedAt = cmp.Or(preset.LastStartedAt, now())
	preset.GPULayers, preset.Threads, preset.ExtraArgs = cloneValPtr(preset.GPULayers), cloneValPtr(preset.Threads), cleaned
	return preset, nil
}

func (s *Service) SaveServicePreset(preset ServicePreset) error {
	return s.saveServicePreset(preset, true)
}

func (s *Service) SaveServicePresetChecked(preset ServicePreset, allowOverwrite bool) error {
	return s.saveServicePreset(preset, allowOverwrite)
}

func (s *Service) presetScopeKey() string {
	return normalizeStudioScopeKey(s.currentWorkspaceRoot())
}

func (s *Service) ensurePresetsMigratedLocked(ctx context.Context, sdb *studioDB, scopeKey string, strict bool) error {
	if sdb == nil {
		return nil
	}
	legacyPath := s.presetsPath()
	if legacyPath == "" {
		return nil
	}
	if _, err := os.Lstat(legacyPath); os.IsNotExist(err) {
		return nil
	}
	markerKey := "migrated:service_presets:" + scopeKey
	if done, ok, err := sdb.getMeta(ctx, markerKey); err == nil && ok && done == "1" {
		return nil
	}
	_, existing, err := loadServicePresets(legacyPath, strict)
	if err != nil {
		if strict {
			return err
		}
		return nil
	}
	return sdb.importServicePresetsIfAbsent(ctx, scopeKey, existing, markerKey)
}

func (s *Service) saveServicePreset(preset ServicePreset, allowOverwrite bool) error {
	normalized, err := normalizeServicePreset(preset)
	if err != nil {
		return err
	}
	s.presetsMu.Lock()
	defer s.presetsMu.Unlock()
	sdb, dbErr := s.studioDB(true)
	if dbErr != nil || sdb == nil {
		return Err("io_error")
	}
	scopeKey := s.presetScopeKey()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.ensurePresetsMigratedLocked(ctx, sdb, scopeKey, true); err != nil {
		return err
	}
	existed, err := sdb.saveServicePreset(ctx, scopeKey, normalized, allowOverwrite)
	if err != nil {
		return Err("io_error")
	}
	if existed && !allowOverwrite {
		return Conflict("preset_exists")
	}
	return nil
}

func (s *Service) deleteNodeServicePresets(nodeID string, keys []ServicePresetKey) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	wantNode := normalizePresetNodeID(nodeID)
	cleanKeys := make([]ServicePresetKey, 0, len(keys))
	seen := make(map[ServicePresetKey]bool, len(keys))
	for _, k := range keys {
		norm := ServicePresetKey{strings.TrimSpace(k.Model), strings.TrimSpace(k.Engine), strings.TrimSpace(k.PresetName)}
		if norm.Model != "" && norm.Engine != "" && !seen[norm] {
			seen[norm] = true
			cleanKeys = append(cleanKeys, norm)
		}
	}
	if len(cleanKeys) == 0 {
		return 0, nil
	}
	s.presetsMu.Lock()
	defer s.presetsMu.Unlock()
	legacyPath := s.presetsPath()
	hasLegacy := false
	if legacyPath != "" {
		if _, err := os.Lstat(legacyPath); err == nil {
			hasLegacy = true
		}
	}
	sdb, dbErr := s.studioDB(hasLegacy)
	if dbErr != nil {
		return 0, Err("io_error")
	}
	if sdb == nil {
		return 0, nil
	}
	scopeKey := s.presetScopeKey()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.ensurePresetsMigratedLocked(ctx, sdb, scopeKey, true); err != nil {
		return 0, err
	}
	removed, err := sdb.deleteServicePresets(ctx, scopeKey, wantNode, cleanKeys)
	if err != nil {
		return 0, Err("io_error")
	}
	return removed, nil
}
