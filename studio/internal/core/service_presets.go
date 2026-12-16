package core

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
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

func SanitizeExtraArgs(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	out := make([]string, 0, len(raw))
	for _, arg := range raw {
		if strings.ContainsRune(arg, 0) {
			return nil, false
		}
		if trimmed := strings.TrimSpace(arg); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil, true
	}
	return out, true
}

func sanitizeExtraArgs(raw []string) ([]string, bool) { return SanitizeExtraArgs(raw) }
func HasForbiddenStandaloneExtraArgs(args []string) bool {
	return hasForbiddenExtraArgs(args, true, true, false)
}
func HasForbiddenRemoteExtraArgs(args []string) bool {
	return hasForbiddenExtraArgs(args, true, true, true)
}

func normalizeLongFlagName(flagName string) string {
	if strings.HasPrefix(flagName, "--") {
		return strings.ReplaceAll(strings.ToLower(flagName), "_", "-")
	}
	return flagName
}

func hasForbiddenExtraArgs(args []string, blockHost, blockModel, remoteCLI bool) bool {
	for _, tok := range args {
		rawFlag, _, _ := strings.Cut(strings.TrimSpace(tok), "=")
		if remoteCLI && rawFlag == "-C" {
			return true
		}
		switch normalizeLongFlagName(rawFlag) {
		case "--port", "-p", "-c", "--ctx-size", "--context-length", "--max-model-len", "--max-context":
			return true
		case "--model", "-m", "--model-dir":
			if blockModel {
				return true
			}
		case "--host", "-H":
			if blockHost {
				return true
			}
		}
	}
	return false
}

func validateServiceLaunchParams(port int, gpuLayers, threads *int, extraArgs []string) ([]string, *ApiError) {
	if port < 0 || port > 65535 || (gpuLayers != nil && *gpuLayers < -1) || (threads != nil && *threads <= 0) {
		return nil, Err("invalid_input")
	}
	cleaned, ok := SanitizeExtraArgs(extraArgs)
	if !ok {
		return nil, Err("invalid_input")
	}
	if apiErr := validateEngineArgsCredentials(cleaned); apiErr != nil {
		return nil, apiErr
	}
	return cleaned, nil
}

func validateStoredSweepRequest(req StandaloneStartRequest) *ApiError {
	if strings.TrimSpace(req.Model) == "" || strings.TrimSpace(req.Engine) == "" || req.ContextSize <= 0 {
		return Err("invalid_input")
	}
	_, apiErr := validateServiceLaunchParams(req.Port, req.GPULayers, req.Threads, req.ExtraArgs)
	return apiErr
}

func validateStandaloneStartRequest(req StandaloneStartRequest) *ApiError {
	if apiErr := validateStoredSweepRequest(req); apiErr != nil {
		return apiErr
	}
	cleaned, _ := SanitizeExtraArgs(req.ExtraArgs)
	if hasForbiddenExtraArgs(cleaned, false, true, false) {
		return Err("invalid_input")
	}
	return nil
}

func isExtraValueToken(tok string) bool {
	return !strings.HasPrefix(tok, "-") || (len(tok) >= 2 && tok[1] >= '0' && tok[1] <= '9')
}

func replaceOrAppendFlag(args, names []string, flag, value string) []string {
	out := make([]string, 0, len(args)+2)
	replaced := false
	emit := func() {
		if !replaced {
			out, replaced = append(out, flag, value), true
		}
	}
	for i := 0; i < len(args); i++ {
		rawFlag, _, hasEq := strings.Cut(args[i], "=")
		if slices.Contains(names, canonicalParamFlag(rawFlag)) {
			emit()
			if !hasEq && i+1 < len(args) {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	emit()
	return out
}

func startupSupportsLlamaFlags(family string) bool {
	f := strings.TrimSpace(family)
	return f == "" || f == "llama-cpp"
}

func ensureBareFlag(args, names []string, flag string) []string {
	out := make([]string, 0, len(args)+1)
	emitted := false
	for _, arg := range args {
		rawFlag, _, _ := strings.Cut(arg, "=")
		if slices.Contains(names, canonicalParamFlag(rawFlag)) {
			if !emitted {
				out, emitted = append(out, flag), true
			}
			continue
		}
		out = append(out, arg)
	}
	if !emitted {
		out = append(out, flag)
	}
	return out
}

type replaceableExtraFlagSpec struct {
	names     []string
	canonical string
	flagOnly  bool
}

var llamaReplaceableSpecs = []replaceableExtraFlagSpec{
	{[]string{"--n-gpu-layers", "-ngl", "--gpu-layers"}, "--n-gpu-layers", false},
	{[]string{"--threads", "-t"}, "--threads", false},
	{[]string{"--flash-attn", "-fa"}, "-fa", false},
	{[]string{"--cache-type-k", "-ctk"}, "-ctk", false},
	{[]string{"--cache-type-v", "-ctv"}, "-ctv", false},
	{[]string{"--parallel", "-np"}, "-np", false},
	{[]string{"--ple", "--shard"}, "--ple", false},
}

var replaceableSpecsByFamily = map[string][]replaceableExtraFlagSpec{
	"":          llamaReplaceableSpecs,
	"llama-cpp": llamaReplaceableSpecs,
	"vllm": {
		{[]string{"--gpu-memory-utilization", "--device-memory-utilization"}, "--gpu-memory-utilization", false},
		{[]string{"--tensor-parallel-size", "-tp"}, "--tensor-parallel-size", false},
		{[]string{"--kv-cache-dtype"}, "--kv-cache-dtype", false},
		{[]string{"--max-num-seqs"}, "--max-num-seqs", false},
	},
	"mlx-lm": {{[]string{"--max-tokens"}, "--max-tokens", false}},
	"omlx": {
		{[]string{"--max-concurrent-requests"}, "--max-concurrent-requests", false},
		{[]string{"--memory-guard"}, "--memory-guard", false},
		{[]string{"--hot-cache-max-size"}, "--hot-cache-max-size", false},
		{[]string{"--paged-ssd-cache-max-size"}, "--paged-ssd-cache-max-size", false},
		{[]string{"--no-cache"}, "--no-cache", true},
	},
	"ninfer": {
		{[]string{"--kv-dtype"}, "--kv-dtype", false},
		{[]string{"--spec"}, "--spec", false},
		{[]string{"--draft-tokens"}, "--draft-tokens", false},
		{[]string{"--host-cache-mib"}, "--host-cache-mib", false},
		{[]string{"--max-concurrency"}, "--max-concurrency", false},
	},
}

func applyReplaceableExtraToken(args []string, specs []replaceableExtraFlagSpec, extra []string, idx int) ([]string, int, bool) {
	rawFlag, eqVal, hasEq := strings.Cut(extra[idx], "=")
	normFlag := canonicalParamFlag(rawFlag)
	for _, sp := range specs {
		if !slices.Contains(sp.names, normFlag) {
			continue
		}
		switch {
		case sp.flagOnly && !hasEq:
			return ensureBareFlag(args, sp.names, sp.canonical), idx, true
		case !sp.flagOnly && !hasEq && idx+1 < len(extra) && isExtraValueToken(extra[idx+1]):
			return replaceOrAppendFlag(args, sp.names, sp.canonical, extra[idx+1]), idx + 1, true
		case !sp.flagOnly && hasEq:
			return replaceOrAppendFlag(args, sp.names, sp.canonical, eqVal), idx, true
		}
	}
	return args, idx, false
}

func MergeExtraFlags(family string, args, extra []string) []string {
	specs := replaceableSpecsByFamily[strings.TrimSpace(family)]
	var passthrough []string
	for i := 0; i < len(extra); i++ {
		nextArgs, nextIdx, replaced := applyReplaceableExtraToken(args, specs, extra, i)
		if replaced {
			args, i = nextArgs, nextIdx
			continue
		}
		passthrough = append(passthrough, extra[i])
	}
	return append(args, passthrough...)
}

func applyStandaloneArgs(startup Startup, req StandaloneStartRequest) Startup {
	args := append([]string(nil), startup.Args...)
	if startupSupportsLlamaFlags(startup.Family) {
		if req.GPULayers != nil {
			args = replaceOrAppendFlag(args, []string{"--n-gpu-layers", "-ngl"}, "--n-gpu-layers", strconv.Itoa(*req.GPULayers))
		}
		if req.Threads != nil {
			args = replaceOrAppendFlag(args, []string{"--threads", "-t"}, "--threads", strconv.Itoa(*req.Threads))
		}
	}
	cleaned, ok := sanitizeExtraArgs(req.ExtraArgs)
	if ok && len(cleaned) > 0 {
		args = MergeExtraFlags(startup.Family, args, cleaned)
	}
	startup.Args, startup.EngineName, startup.ModelName = args, req.Engine, req.Model
	startup.PresetName, startup.RequestedPort = strings.TrimSpace(req.PresetName), req.Port
	startup.GPULayers, startup.Threads = cloneValPtr(req.GPULayers), cloneValPtr(req.Threads)
	if ok {
		startup.ExtraArgs = cleaned
	}
	startup.ServedModel = cmp.Or(defaultServedModelForFamily(startup.Family, startup.ModelPath, startup.Args), startup.ServedModel)
	return startup
}

func portFromEndpoint(endpoint string) int {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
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

func (s *Service) saveServicePreset(preset ServicePreset, allowOverwrite bool) error {
	normalized, err := normalizeServicePreset(preset)
	if err != nil {
		return err
	}
	s.presetsMu.Lock()
	defer s.presetsMu.Unlock()
	targetPath, existing, err := loadServicePresets(s.presetsPath(), true)
	if err != nil {
		return err
	}
	updated, replaced := make([]ServicePreset, 0, len(existing)+1), false
	for _, item := range existing {
		if normalizePresetNodeID(item.NodeID) == normalized.NodeID &&
			item.Model == normalized.Model && item.Engine == normalized.Engine &&
			strings.TrimSpace(item.PresetName) == normalized.PresetName {
			if !allowOverwrite {
				return Conflict("preset_exists")
			}
			updated, replaced = append(updated, normalized), true
		} else {
			updated = append(updated, item)
		}
	}
	if !replaced {
		updated = append(updated, normalized)
	}
	return writeServicePresetsFile(targetPath, updated)
}

func (s *Service) deleteNodeServicePresets(nodeID string, keys []ServicePresetKey) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	wantNode := normalizePresetNodeID(nodeID)
	targets := make(map[ServicePresetKey]bool, len(keys))
	for _, k := range keys {
		norm := ServicePresetKey{strings.TrimSpace(k.Model), strings.TrimSpace(k.Engine), strings.TrimSpace(k.PresetName)}
		if norm.Model != "" && norm.Engine != "" {
			targets[norm] = true
		}
	}
	if len(targets) == 0 {
		return 0, nil
	}
	s.presetsMu.Lock()
	defer s.presetsMu.Unlock()
	targetPath, exists, err := resolveServicePresetsPath(s.presetsPath())
	if err != nil || !exists {
		return 0, err
	}
	_, existing, err := loadServicePresets(targetPath, true)
	if err != nil {
		return 0, err
	}
	kept, removed := make([]ServicePreset, 0, len(existing)), 0
	for _, item := range existing {
		key := ServicePresetKey{strings.TrimSpace(item.Model), strings.TrimSpace(item.Engine), strings.TrimSpace(item.PresetName)}
		if normalizePresetNodeID(item.NodeID) == wantNode && targets[key] {
			removed++
			continue
		}
		kept = append(kept, item)
	}
	if removed == 0 {
		return 0, nil
	}
	return removed, writeServicePresetsFile(targetPath, kept)
}
