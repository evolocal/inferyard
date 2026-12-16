package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type cachedSpeedTask struct {
	size, modTime int64
	valid         bool
	task          RunTask
}

type cachedSpeedPlan struct {
	size, modTime int64
	plan          SpeedPlanRef
}

type cachedSpeedFrozenConfig struct {
	size, modTime int64
	valid         bool
	displayModel  string
	displayEngine string
	modelPath     string
	enginePath    string
	context       int
}

type speedRegistryIndex struct {
	loaded  bool
	models  map[string]string
	engines map[string]string
}

func (idx *speedRegistryIndex) ensure(s *Service) {
	if idx.loaded {
		return
	}
	idx.loaded = true
	reg := s.registry()
	idx.models = make(map[string]string, len(reg.models))
	for _, entry := range reg.models {
		if got, err := canonical(entry.path); err == nil {
			if _, exists := idx.models[got]; !exists {
				idx.models[got] = entry.model.Name
			}
		}
	}
	idx.engines = make(map[string]string, len(reg.engines))
	for _, entry := range reg.engines {
		if got, err := canonical(entry.path); err == nil {
			if _, exists := idx.engines[got]; !exists {
				idx.engines[got] = entry.engine.Name
			}
		}
	}
}

// resolveUnderCanonical validates that target resolves inside an already-canonical
// canonRoot, avoiding repeated EvalSymlinks calls on canonRoot.
func resolveUnderCanonical(canonRoot, target string) (string, error) {
	if canonRoot == "" || target == "" || strings.ContainsRune(target, 0) {
		return "", os.ErrInvalid
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(canonRoot, target)
	}
	resolved, err := canonical(target)
	if err != nil {
		return "", err
	}
	if rel, relErr := filepath.Rel(canonRoot, resolved); relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", os.ErrPermission
	}
	return resolved, nil
}

// resolveFrozenPlanFile resolves <canonBatch>/frozen-plan/<name> without EvalSymlinks
// when canonBatch is canonical and neither frozen-plan nor <name> is a symlink.
func resolveFrozenPlanFile(canonBatch, name string) (string, error) {
	frozenDir := filepath.Join(canonBatch, "frozen-plan")
	filePath := filepath.Join(frozenDir, name)
	if isNonSymlinkDir(frozenDir) {
		if st, err := os.Lstat(filePath); err == nil && st.Mode().IsRegular() {
			return filePath, nil
		}
	}
	return resolveUnderCanonical(canonBatch, filePath)
}

func (s *Service) speedFrozenIdentityWith(batch string, task *ContextSpeedTask, regIdx *speedRegistryIndex) {
	path, err := resolveFrozenPlanFile(batch, "config.json")
	if err != nil {
		return
	}
	cfg, ok := s.readSpeedFrozenConfigCached(path)
	if !ok {
		return
	}
	task.DisplayModel, task.DisplayEngine, task.Context = cfg.displayModel, cfg.displayEngine, cfg.context
	if cfg.modelPath == "" && cfg.enginePath == "" {
		return
	}
	if regIdx == nil {
		regIdx = &speedRegistryIndex{}
	}
	regIdx.ensure(s)
	if len(regIdx.models) > 0 && cfg.modelPath != "" {
		if wantModel, err := canonical(cfg.modelPath); err == nil {
			if name, ok := regIdx.models[wantModel]; ok {
				task.Model = name
			}
		}
	}
	if len(regIdx.engines) > 0 && cfg.enginePath != "" {
		if wantEngine, err := canonical(cfg.enginePath); err == nil {
			if name, ok := regIdx.engines[wantEngine]; ok {
				task.Engine = name
			}
		}
	}
}

func (s *Service) readSpeedTaskWireCached(path, id string) (RunTask, bool) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return RunTask{}, false
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	s.caches.mu.Lock()
	entry, hit := s.caches.speedTasks[path]
	s.caches.mu.Unlock()
	if hit && entry.size == size && entry.modTime == modTime {
		if !entry.valid || entry.task.TaskId != id {
			return RunTask{}, false
		}
		return cloneRunTask(entry.task), true
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return RunTask{}, false
	}
	var wire speedTaskWire
	valid := json.Unmarshal(raw, &wire) == nil && wire.Version == 1 && wire.Task.TaskId == id && wire.Task.Kind == "context_speed" && wire.Task.ContextSpeed != nil
	stored := cachedSpeedTask{size: size, modTime: modTime, valid: valid}
	if valid {
		stored.task = cloneRunTask(wire.Task)
	}
	s.caches.mu.Lock()
	if s.caches.speedTasks == nil {
		s.caches.speedTasks = map[string]cachedSpeedTask{}
	} else if len(s.caches.speedTasks) >= 512 {
		clear(s.caches.speedTasks)
	}
	s.caches.speedTasks[path] = stored
	s.caches.mu.Unlock()
	if !valid {
		return RunTask{}, false
	}
	return wire.Task, true
}

func (s *Service) readSpeedPlanCached(path string) (SpeedPlanRef, *ApiError) {
	st, err := os.Stat(path)
	if err != nil {
		return SpeedPlanRef{}, Err("plan_unreadable")
	}
	if !st.Mode().IsRegular() {
		return readSpeedPlan(path)
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	s.caches.mu.Lock()
	entry, hit := s.caches.speedPlans[path]
	s.caches.mu.Unlock()
	if hit && entry.size == size && entry.modTime == modTime {
		return cloneSpeedPlanRef(entry.plan), nil
	}
	plan, apiErr := readSpeedPlan(path)
	if apiErr != nil {
		return SpeedPlanRef{}, apiErr
	}
	stored := cachedSpeedPlan{size: size, modTime: modTime, plan: cloneSpeedPlanRef(plan)}
	s.caches.mu.Lock()
	if s.caches.speedPlans == nil {
		s.caches.speedPlans = map[string]cachedSpeedPlan{}
	} else if len(s.caches.speedPlans) >= 512 {
		clear(s.caches.speedPlans)
	}
	s.caches.speedPlans[path] = stored
	s.caches.mu.Unlock()
	return plan, nil
}

func (s *Service) readSpeedFrozenConfigCached(path string) (cachedSpeedFrozenConfig, bool) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return cachedSpeedFrozenConfig{}, false
	}
	size, modTime := st.Size(), st.ModTime().UnixNano()
	s.caches.mu.Lock()
	entry, hit := s.caches.speedFrozenConfigs[path]
	s.caches.mu.Unlock()
	if hit && entry.size == size && entry.modTime == modTime {
		return entry, entry.valid
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return cachedSpeedFrozenConfig{}, false
	}
	var cfg struct {
		Model struct {
			Name string `json:"display_name"`
			Path string `json:"local_path"`
		} `json:"model"`
		Engine struct {
			Release string `json:"release"`
			Path    string `json:"binary_path"`
		} `json:"engine"`
		Conditions struct {
			Context int `json:"context_size"`
		} `json:"conditions"`
	}
	entry = cachedSpeedFrozenConfig{size: size, modTime: modTime}
	if json.Unmarshal(raw, &cfg) == nil {
		entry.valid = true
		entry.displayModel = cfg.Model.Name
		entry.displayEngine = cfg.Engine.Release
		entry.modelPath = cfg.Model.Path
		entry.enginePath = cfg.Engine.Path
		entry.context = cfg.Conditions.Context
	}
	s.caches.mu.Lock()
	if s.caches.speedFrozenConfigs == nil {
		s.caches.speedFrozenConfigs = map[string]cachedSpeedFrozenConfig{}
	} else if len(s.caches.speedFrozenConfigs) >= 512 {
		clear(s.caches.speedFrozenConfigs)
	}
	s.caches.speedFrozenConfigs[path] = entry
	s.caches.mu.Unlock()
	return entry, entry.valid
}
